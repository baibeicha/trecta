package auditlog

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/trectacore/pipeline"
)

func TestAuditLogRoundTripAndQueryFilters(t *testing.T) {
	dir := t.TempDir()
	w, err := NewWriter(Options{
		Enabled:       true,
		Dir:           dir,
		RetentionDays: 365,
		FlushInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	defer func() { _ = w.Close(context.Background()) }()

	w.UpdateUsers([]UserMapping{
		{ID: "11111111-1111-1111-1111-111111111111", Username: "alice"},
		{ID: "22222222-2222-2222-2222-222222222222", Username: "bob"},
	})

	base := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

	w.Submit(pipeline.TrafficEvent{
		Duration: 250 * time.Millisecond,
		State:    pipeline.EventStateClosed,
		TargetIP: "142.250.185.78",
		Request: pipeline.RequestMeta{
			StartedAt:  base,
			Subject:    pipeline.Subject{ID: "11111111-1111-1111-1111-111111111111"},
			Host:       "rr1.sn-4g5e6n7k.googlevideo.com",
			Port:       443,
			ClientAddr: "198.51.100.10:51234",
			Protocol:   "vless-reality",
		},
		BytesIn:  4096,
		BytesOut: 1024,
	})

	w.Submit(pipeline.TrafficEvent{
		Duration:      3 * time.Millisecond,
		BlockedReason: "rule:ads",
		TargetIP:      "2001:db8::42",
		Request: pipeline.RequestMeta{
			StartedAt:  base.Add(5 * time.Second),
			Subject:    pipeline.Subject{ID: "22222222-2222-2222-2222-222222222222"},
			Host:       "ads.tracker.example",
			Port:       80,
			ClientAddr: "[2001:db8:1::9]:60001",
			Protocol:   "trojan",
		},
	})

	// Non-terminal open event must NOT be recorded.
	w.Submit(pipeline.TrafficEvent{
		State:    pipeline.EventStateOpen,
		TargetIP: "1.1.1.1",
		Request: pipeline.RequestMeta{
			StartedAt: base.Add(6 * time.Second),
			Subject:   pipeline.Subject{ID: "11111111-1111-1111-1111-111111111111"},
			Host:      "ignored-open.example",
			Protocol:  "vless-reality",
		},
	})

	w.Submit(pipeline.TrafficEvent{
		Error:    "dial tcp: connection refused",
		TargetIP: "127.0.0.1",
		Request: pipeline.RequestMeta{
			StartedAt:  base.Add(10 * time.Second),
			Host:       "down.service.local",
			Port:       9999,
			ClientAddr: "203.0.113.5:40123",
			Protocol:   "ss2022",
		},
	})

	if err := w.Flush(context.Background()); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	all, err := QueryAll(dir, QueryFilter{})
	if err != nil {
		t.Fatalf("QueryAll: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 records, got %d", len(all))
	}

	// Query by mapped username (case-insensitive)
	byUser, err := QueryAll(dir, QueryFilter{User: "ALICE"})
	if err != nil {
		t.Fatalf("QueryAll(User=ALICE): %v", err)
	}
	if len(byUser) != 1 || byUser[0].Host != "rr1.sn-4g5e6n7k.googlevideo.com" || byUser[0].ClientPort != 51234 || byUser[0].BytesIn != 4096 {
		t.Fatalf("unexpected Alice record: %+v", byUser)
	}

	// Query by UserID
	byUID, err := QueryAll(dir, QueryFilter{User: "22222222-2222-2222-2222-222222222222"})
	if err != nil {
		t.Fatalf("QueryAll(User=UID): %v", err)
	}
	if len(byUID) != 1 || byUID[0].Outcome != OutcomeBlocked || byUID[0].Username != "bob" {
		t.Fatalf("unexpected Bob record: %+v", byUID)
	}

	// Query by IPv6 ClientIP & TargetIP
	byV6, err := QueryAll(dir, QueryFilter{ClientIP: "2001:db8:1::9", TargetIP: "2001:db8::42"})
	if err != nil {
		t.Fatalf("QueryAll(IPv6): %v", err)
	}
	if len(byV6) != 1 || byV6[0].ClientPort != 60001 || byV6[0].TargetPort != 80 {
		t.Fatalf("unexpected IPv6 record: %+v", byV6)
	}

	// Suffix domain match
	bySuffix, err := QueryAll(dir, QueryFilter{Host: "googlevideo.com"})
	if err != nil {
		t.Fatalf("QueryAll(Host suffix): %v", err)
	}
	if len(bySuffix) != 1 || bySuffix[0].Username != "alice" {
		t.Fatalf("unexpected suffix match: %+v", bySuffix)
	}

	// Exact host filter
	byExactMiss, err := QueryAll(dir, QueryFilter{Host: "googlevideo.com", ExactHost: true})
	if err != nil {
		t.Fatalf("QueryAll(ExactHost miss): %v", err)
	}
	if len(byExactMiss) != 0 {
		t.Fatalf("expected 0 exact-host matches, got %d", len(byExactMiss))
	}

	// Outcome error & protocol filter
	byErr, err := QueryAll(dir, QueryFilter{Outcome: "error", Protocol: "SS2022"})
	if err != nil {
		t.Fatalf("QueryAll(Outcome=error): %v", err)
	}
	if len(byErr) != 1 || byErr[0].Host != "down.service.local" {
		t.Fatalf("unexpected error record: %+v", byErr)
	}

	// Limit and time range
	byLimit, err := QueryAll(dir, QueryFilter{From: base.Add(1 * time.Second), Limit: 1})
	if err != nil {
		t.Fatalf("QueryAll(Limit=1): %v", err)
	}
	if len(byLimit) != 1 || byLimit[0].Username != "bob" {
		t.Fatalf("unexpected limited record: %+v", byLimit)
	}

	stats, err := ComputeStats(dir)
	if err != nil {
		t.Fatalf("ComputeStats: %v", err)
	}
	if stats.Files != 1 || stats.Chunks != 1 || stats.Records != 3 || stats.UsersIndexed != 2 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestAuditLogBloomPruningSkipsNonMatchingChunk(t *testing.T) {
	dir := t.TempDir()
	w, err := NewWriter(Options{
		Enabled:       true,
		Dir:           dir,
		RetentionDays: 365,
		FlushInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}

	ts := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	// Chunk 1: only alpha / alice
	w.SubmitRecord(Record{
		TimestampMS: ts.UnixMilli(),
		UserID:      "u-alpha",
		Username:    "alpha",
		ClientIP:    netip.MustParseAddr("10.10.0.1"),
		TargetIP:    netip.MustParseAddr("1.1.1.1"),
		TargetPort:  443,
		Host:        "alpha.internal",
		Protocol:    "vless-reality",
		Outcome:     OutcomeOK,
	})
	if err := w.Flush(context.Background()); err != nil {
		t.Fatalf("Flush chunk 1: %v", err)
	}

	tlogPath := filepath.Join(dir, "2026", "12", "2026-12-14.tlog")
	chunk1EndInfo, err := os.Stat(tlogPath)
	if err != nil {
		t.Fatalf("stat after chunk 1: %v", err)
	}
	chunk1End := chunk1EndInfo.Size()

	// Chunk 2: only beta / bob
	w.SubmitRecord(Record{
		TimestampMS: ts.Add(time.Minute).UnixMilli(),
		UserID:      "u-beta",
		Username:    "beta",
		ClientIP:    netip.MustParseAddr("10.20.0.2"),
		TargetIP:    netip.MustParseAddr("8.8.8.8"),
		TargetPort:  443,
		Host:        "beta.internal",
		Protocol:    "trojan",
		Outcome:     OutcomeOK,
	})
	if err := w.Flush(context.Background()); err != nil {
		t.Fatalf("Flush chunk 2: %v", err)
	}
	_ = w.Close(context.Background())

	// Corrupt the compressed body of chunk 1 (keeping its 304B header intact).
	// Any query that fails to prune chunk 1 via Bloom filter will trip the CRC32C check.
	data, err := os.ReadFile(tlogPath)
	if err != nil {
		t.Fatalf("read tlog: %v", err)
	}
	if chunk1End <= chunkHeaderSize {
		t.Fatalf("unexpected chunk1 size %d", chunk1End)
	}
	data[chunkHeaderSize] ^= 0xff
	if err := os.WriteFile(tlogPath, data, 0o600); err != nil {
		t.Fatalf("write corrupted tlog: %v", err)
	}

	recs, err := QueryAll(dir, QueryFilter{
		User:      "beta",
		ClientIP:  "10.20.0.2",
		TargetIP:  "8.8.8.8",
		Host:      "beta.internal",
		ExactHost: true,
	})
	if err != nil {
		t.Fatalf("QueryAll expected Bloom skip on chunk 1, got error: %v", err)
	}
	if len(recs) != 1 || recs[0].Username != "beta" {
		t.Fatalf("unexpected records after Bloom skip: %+v", recs)
	}
}

func TestAuditLogWALRecovery(t *testing.T) {
	dir := t.TempDir()
	w1, err := NewWriter(Options{
		Enabled:       true,
		Dir:           dir,
		RetentionDays: 365,
		FlushInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("NewWriter 1: %v", err)
	}

	ts := time.Date(2026, 12, 14, 14, 0, 0, 0, time.UTC)
	rec := Record{
		TimestampMS: ts.UnixMilli(),
		DurationMS:  75,
		UserID:      "u-wal",
		Username:    "waluser",
		ClientIP:    netip.MustParseAddr("192.0.2.55"),
		ClientPort:  44444,
		TargetIP:    netip.MustParseAddr("93.184.216.34"),
		TargetPort:  443,
		Host:        "example.org",
		Protocol:    "vless-reality",
		Outcome:     OutcomeOK,
		BytesIn:     1234,
		BytesOut:    567,
	}
	if err := w1.appendWAL(rec); err != nil {
		t.Fatalf("appendWAL: %v", err)
	}
	// Simulate partial crash frame at EOF.
	if _, err := w1.walFile.Write([]byte{0x10, 0x00, 0x00, 0x00, 0xde, 0xad, 0xbe}); err != nil {
		t.Fatalf("append partial WAL tail: %v", err)
	}
	_ = w1.walFile.Close()
	w1.walFile = nil
	w1.closed.Store(true)
	close(w1.stopCh)
	<-w1.doneCh
	_ = w1.enc.Close()

	// Reopening must recover valid WAL record into .tlog and truncate WAL.
	w2, err := NewWriter(Options{
		Enabled:       true,
		Dir:           dir,
		RetentionDays: 365,
		FlushInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("NewWriter 2: %v", err)
	}
	defer func() { _ = w2.Close(context.Background()) }()

	walInfo, err := os.Stat(filepath.Join(dir, walFileName))
	if err != nil {
		t.Fatalf("stat WAL: %v", err)
	}
	if walInfo.Size() != 0 {
		t.Fatalf("expected truncated WAL size 0 after recovery, got %d", walInfo.Size())
	}

	recs, err := QueryAll(dir, QueryFilter{User: "waluser"})
	if err != nil {
		t.Fatalf("QueryAll after WAL recovery: %v", err)
	}
	if len(recs) != 1 || recs[0].Host != "example.org" || recs[0].BytesIn != 1234 {
		t.Fatalf("unexpected recovered record: %+v", recs)
	}
}

func TestAuditLogRetention365DaysAndMaxBytes(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	tooOld := now.AddDate(0, 0, -370)
	withinRetention := now.AddDate(0, 0, -360)

	w, err := NewWriter(Options{
		Enabled:       true,
		Dir:           dir,
		RetentionDays: 365,
		FlushInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}

	for _, ts := range []time.Time{tooOld, withinRetention, now} {
		w.SubmitRecord(Record{
			TimestampMS: ts.UnixMilli(),
			UserID:      "u-ret",
			Username:    "retuser",
			ClientIP:    netip.MustParseAddr("198.51.100.1"),
			TargetIP:    netip.MustParseAddr("1.1.1.1"),
			TargetPort:  443,
			Host:        "keep.example",
			Protocol:    "vless-reality",
			Outcome:     OutcomeOK,
		})
	}
	if err := w.Flush(context.Background()); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if err := w.pruneOldFiles(now); err != nil {
		t.Fatalf("pruneOldFiles(retention): %v", err)
	}

	oldPath := filepath.Join(dir, tooOld.Format("2006"), tooOld.Format("01"), tooOld.Format("2006-01-02")+".tlog")
	keepPath := filepath.Join(dir, withinRetention.Format("2006"), withinRetention.Format("01"), withinRetention.Format("2006-01-02")+".tlog")
	todayPath := filepath.Join(dir, now.Format("2006"), now.Format("01"), now.Format("2006-01-02")+".tlog")

	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("expected >365d file %s to be pruned, err=%v", oldPath, err)
	}
	if _, err := os.Stat(keepPath); err != nil {
		t.Fatalf("expected 360d file %s to remain: %v", keepPath, err)
	}
	if _, err := os.Stat(todayPath); err != nil {
		t.Fatalf("expected today file %s to remain: %v", todayPath, err)
	}

	// Test MaxBytes cap eviction (oldest remaining deleted first).
	todayInfo, err := os.Stat(todayPath)
	if err != nil {
		t.Fatalf("stat today: %v", err)
	}
	w.opts.MaxBytes = todayInfo.Size() + 10
	if err := w.pruneOldFiles(now); err != nil {
		t.Fatalf("pruneOldFiles(MaxBytes): %v", err)
	}
	if _, err := os.Stat(keepPath); !os.IsNotExist(err) {
		t.Fatalf("expected older file %s evicted by MaxBytes cap", keepPath)
	}
	if _, err := os.Stat(todayPath); err != nil {
		t.Fatalf("expected newest file %s kept under MaxBytes cap: %v", todayPath, err)
	}
	_ = w.Close(context.Background())
}

func TestAuditLogConcurrentSubmitRace(t *testing.T) {
	dir := t.TempDir()
	w, err := NewWriter(Options{
		Enabled:         true,
		Dir:             dir,
		RetentionDays:   365,
		MaxChunkRecords: 256,
		FlushInterval:   50 * time.Millisecond,
		QueueSize:       4096,
	})
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}

	const workers = 8
	const perWorker = 200
	var wg sync.WaitGroup
	wg.Add(workers)
	for g := 0; g < workers; g++ {
		go func(id int) {
			defer wg.Done()
			w.UpdateUsers([]UserMapping{
				{ID: fmt.Sprintf("uid-%d", id), Username: fmt.Sprintf("user-%d", id)},
			})
			for i := 0; i < perWorker; i++ {
				w.Submit(pipeline.TrafficEvent{
					Duration: time.Duration(i+1) * time.Millisecond,
					State:    pipeline.EventStateClosed,
					TargetIP: fmt.Sprintf("104.16.0.%d", (i%50)+1),
					Request: pipeline.RequestMeta{
						StartedAt:  time.Now().UTC(),
						Subject:    pipeline.Subject{ID: fmt.Sprintf("uid-%d", id)},
						Host:       fmt.Sprintf("api-%d.service.example", i%20),
						Port:       443,
						ClientAddr: fmt.Sprintf("198.51.100.%d:%d", id+1, 30000+i),
						Protocol:   "vless-reality",
					},
					BytesIn:  int64(512 + i),
					BytesOut: int64(256 + i),
				})
			}
		}(g)
	}
	wg.Wait()

	if err := w.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}

	stats, err := ComputeStats(dir)
	if err != nil {
		t.Fatalf("ComputeStats: %v", err)
	}
	ws := w.Stats()
	if ws.DroppedRecords != 0 {
		t.Fatalf("unexpected dropped records: %d", ws.DroppedRecords)
	}
	if stats.Records != workers*perWorker {
		t.Fatalf("expected %d records on disk, got %d", workers*perWorker, stats.Records)
	}
}

func TestAuditLogCompressionRatio(t *testing.T) {
	dir := t.TempDir()
	w, err := NewWriter(Options{
		Enabled:         true,
		Dir:             dir,
		RetentionDays:   365,
		MaxChunkRecords: 4096,
		FlushInterval:   time.Hour,
		QueueSize:       16384,
	})
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}

	hosts := []string{
		"www.google.com", "youtubei.googleapis.com", "rr2.sn-4g5e6n7k.googlevideo.com",
		"api.telegram.org", "cdn.discordapp.com", "github.com", "api.github.com",
		"cloudflare.com", "fonts.googleapis.com", "static.whatsapp.net",
	}
	targets := []netip.Addr{
		netip.MustParseAddr("142.250.185.78"),
		netip.MustParseAddr("149.154.167.99"),
		netip.MustParseAddr("104.16.132.229"),
		netip.MustParseAddr("140.82.121.4"),
		netip.MustParseAddr("162.159.130.233"),
	}
	clients := []netip.Addr{
		netip.MustParseAddr("198.51.100.10"),
		netip.MustParseAddr("198.51.100.11"),
		netip.MustParseAddr("203.0.113.42"),
		netip.MustParseAddr("192.0.2.88"),
	}

	const total = 10000
	base := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	for i := 0; i < total; i++ {
		u := i % 25
		w.SubmitRecord(Record{
			TimestampMS: base.Add(time.Duration(i*50) * time.Millisecond).UnixMilli(),
			DurationMS:  uint64(20 + (i % 800)),
			UserID:      fmt.Sprintf("user-uuid-%04d", u),
			Username:    fmt.Sprintf("member_%02d", u),
			ClientIP:    clients[i%len(clients)],
			ClientPort:  uint16(35000 + (i % 20000)),
			TargetIP:    targets[i%len(targets)],
			TargetPort:  443,
			Host:        hosts[i%len(hosts)],
			Protocol:    "vless-reality",
			Outcome:     OutcomeOK,
			BytesIn:     uint64(2048 + (i%64)*512),
			BytesOut:    uint64(512 + (i%32)*128),
		})
	}
	if err := w.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}

	stats, err := ComputeStats(dir)
	if err != nil {
		t.Fatalf("ComputeStats: %v", err)
	}
	t.Logf("auditlog 10k realistic records: disk=%dB raw=%dB comp=%dB ratio=%.2fx bytes/rec=%.2f",
		stats.DiskBytes, stats.RawBytes, stats.CompressedBytes, stats.CompressionRatio, stats.BytesPerRecord)

	if stats.Records != total {
		t.Fatalf("expected %d records, got %d", total, stats.Records)
	}
	if stats.BytesPerRecord > 30 {
		t.Fatalf("expected <= 30 bytes/record compressed, got %.2f", stats.BytesPerRecord)
	}
}

func BenchmarkAuditLogEncodeChunk4096(b *testing.B) {
	dir := b.TempDir()
	w, err := NewWriter(Options{
		Enabled:         true,
		Dir:             dir,
		RetentionDays:   365,
		MaxChunkRecords: 4096,
		FlushInterval:   time.Hour,
	})
	if err != nil {
		b.Fatalf("NewWriter: %v", err)
	}
	defer func() { _ = w.Close(context.Background()) }()

	recs := make([]Record, 4096)
	base := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	for i := range recs {
		recs[i] = Record{
			TimestampMS: base.Add(time.Duration(i*10) * time.Millisecond).UnixMilli(),
			DurationMS:  uint64(50 + i%500),
			UserID:      fmt.Sprintf("uid-%02d", i%30),
			Username:    fmt.Sprintf("user-%02d", i%30),
			ClientIP:    netip.MustParseAddr(fmt.Sprintf("198.51.100.%d", (i%10)+1)),
			ClientPort:  uint16(40000 + i),
			TargetIP:    netip.MustParseAddr(fmt.Sprintf("142.250.185.%d", (i%8)+1)),
			TargetPort:  443,
			Host:        fmt.Sprintf("cdn-%02d.example.com", i%25),
			Protocol:    "vless-reality",
			Outcome:     OutcomeOK,
			BytesIn:     uint64(4096 + i*16),
			BytesOut:    uint64(1024 + i*8),
		}
	}

	b.ResetTimer()
	var raw []byte
	var comp []byte
	for i := 0; i < b.N; i++ {
		var hdr chunkHeader
		raw, hdr, err = encodeChunkColumnar(recs, raw[:0])
		if err != nil {
			b.Fatal(err)
		}
		comp = w.enc.EncodeAll(raw, comp[:0])
		_ = hdr
	}
	b.ReportMetric(float64(len(comp))/float64(len(recs)), "B/rec")
}
