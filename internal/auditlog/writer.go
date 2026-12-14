package auditlog

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/baibeicha/trectacore/pipeline"
	"github.com/klauspost/compress/zstd"
)

const (
	DefaultRetentionDays   = 365
	DefaultMaxBytes        = int64(20) << 30 // 20 GiB safety cap per node
	DefaultMaxChunkRecords = 4096
	DefaultFlushInterval   = 15 * time.Second
	DefaultQueueSize       = 8192
	walFileName            = "current.wal"
	usersIndexFileName     = "users.idx"
)

// Options configures the local unencrypted node audit log.
type Options struct {
	Enabled         bool
	Dir             string
	RetentionDays   int
	MaxBytes        int64
	MaxChunkRecords int
	FlushInterval   time.Duration
	QueueSize       int
	Logger          *slog.Logger
}

// DefaultOptions returns production audit defaults (enabled, 365-day retention).
func DefaultOptions(stateDir string) Options {
	dir := "/var/lib/trecta/audit"
	if strings.TrimSpace(stateDir) != "" {
		dir = filepath.Join(strings.TrimSpace(stateDir), "audit")
	}
	return Options{
		Enabled:         true,
		Dir:             dir,
		RetentionDays:   DefaultRetentionDays,
		MaxBytes:        DefaultMaxBytes,
		MaxChunkRecords: DefaultMaxChunkRecords,
		FlushInterval:   DefaultFlushInterval,
		QueueSize:       DefaultQueueSize,
	}
}

// UserMapping links a panel user UUID to a human-readable username for audit queries.
type UserMapping struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

// WriterStats exposes live counters for monitoring and CLI diagnostics.
type WriterStats struct {
	Enabled         bool   `json:"enabled"`
	Dir             string `json:"dir"`
	EnqueuedRecords uint64 `json:"enqueued_records"`
	FlushedRecords  uint64 `json:"flushed_records"`
	DroppedRecords  uint64 `json:"dropped_records"`
	FlushedChunks   uint64 `json:"flushed_chunks"`
	FlushErrors     uint64 `json:"flush_errors"`
}

type flushReq struct {
	done chan error
}

// Writer batches terminal connection events into daily compressed .tlog files.
type Writer struct {
	opts Options
	log  *slog.Logger

	usersMu     sync.RWMutex
	usersFileMu sync.Mutex
	users       map[string]string

	queue   chan Record
	flushCh chan flushReq
	stopCh  chan struct{}
	doneCh  chan struct{}

	enc     *zstd.Encoder
	walFile *os.File

	closeOnce sync.Once
	closed    atomic.Bool

	enqueued uint64
	flushed  uint64
	dropped  uint64
	chunks   uint64
	errs     uint64
}

// NewWriter initializes the audit directory, recovers any pending WAL entries, and starts the background writer.
func NewWriter(opts Options) (*Writer, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if !opts.Enabled {
		return &Writer{
			opts:  opts,
			log:   opts.Logger,
			users: make(map[string]string),
		}, nil
	}
	if strings.TrimSpace(opts.Dir) == "" {
		opts.Dir = DefaultOptions("").Dir
	}
	if opts.RetentionDays <= 0 {
		opts.RetentionDays = DefaultRetentionDays
	}
	if opts.MaxBytes < 0 {
		opts.MaxBytes = DefaultMaxBytes
	}
	if opts.MaxChunkRecords <= 0 {
		opts.MaxChunkRecords = DefaultMaxChunkRecords
	}
	if opts.FlushInterval <= 0 {
		opts.FlushInterval = DefaultFlushInterval
	}
	if opts.QueueSize <= 0 {
		opts.QueueSize = DefaultQueueSize
	}

	if err := os.MkdirAll(opts.Dir, 0o755); err != nil {
		return nil, fmt.Errorf("create audit dir %s: %w", opts.Dir, err)
	}

	enc, err := zstd.NewWriter(nil,
		zstd.WithEncoderLevel(zstd.SpeedDefault),
		zstd.WithEncoderConcurrency(1),
	)
	if err != nil {
		return nil, fmt.Errorf("create zstd encoder: %w", err)
	}

	w := &Writer{
		opts:    opts,
		log:     opts.Logger,
		users:   make(map[string]string),
		queue:   make(chan Record, opts.QueueSize),
		flushCh: make(chan flushReq),
		stopCh:  make(chan struct{}),
		doneCh:  make(chan struct{}),
		enc:     enc,
	}

	if loaded, loadErr := loadUsersIndex(filepath.Join(opts.Dir, usersIndexFileName)); loadErr == nil {
		w.users = loaded
	}

	if err := w.recoverWAL(); err != nil {
		w.log.Warn("auditlog: WAL recovery encountered errors", "err", err)
	}

	if err := w.openWAL(); err != nil {
		_ = enc.Close()
		return nil, err
	}

	if err := w.pruneOldFiles(time.Now().UTC()); err != nil {
		w.log.Warn("auditlog: initial retention prune failed", "err", err)
	}

	go w.loop()
	return w, nil
}

// Submit converts a trectacore traffic event into an audit Record and queues it without blocking callers.
func (w *Writer) Submit(ev pipeline.TrafficEvent) {
	if w == nil || !w.opts.Enabled || w.closed.Load() {
		return
	}
	if !isTerminalEvent(ev) {
		return
	}
	rec := w.recordFromEvent(ev)
	w.SubmitRecord(rec)
}

// SubmitRecord queues a pre-built Record without blocking.
func (w *Writer) SubmitRecord(rec Record) {
	if w == nil || !w.opts.Enabled || w.closed.Load() {
		return
	}
	if rec.TimestampMS <= 0 {
		rec.TimestampMS = time.Now().UTC().UnixMilli()
	}
	rec.UserID = strings.TrimSpace(rec.UserID)
	rec.Username = strings.TrimSpace(rec.Username)
	if rec.Username == "" && rec.UserID != "" {
		rec.Username = w.lookupUsername(rec.UserID)
	}
	rec.Host = strings.TrimSpace(rec.Host)
	rec.Protocol = strings.TrimSpace(rec.Protocol)

	select {
	case w.queue <- rec:
		atomic.AddUint64(&w.enqueued, 1)
	default:
		atomic.AddUint64(&w.dropped, 1)
	}
}

// UpdateUsers refreshes the local UserID -> Username map and persists users.idx.
func (w *Writer) UpdateUsers(mappings []UserMapping) {
	if w == nil {
		return
	}
	next := make(map[string]string, len(mappings))
	for _, m := range mappings {
		id := strings.TrimSpace(m.ID)
		if id == "" {
			continue
		}
		name := strings.TrimSpace(m.Username)
		if name == "" {
			name = id
		}
		next[id] = name
	}

	w.usersMu.Lock()
	w.users = next
	w.usersMu.Unlock()

	if w.opts.Enabled && strings.TrimSpace(w.opts.Dir) != "" {
		w.usersFileMu.Lock()
		err := saveUsersIndex(filepath.Join(w.opts.Dir, usersIndexFileName), next)
		w.usersFileMu.Unlock()
		if err != nil && w.log != nil {
			w.log.Warn("auditlog: failed to persist users index", "err", err)
		}
	}
}

func (w *Writer) lookupUsername(userID string) string {
	w.usersMu.RLock()
	name := w.users[userID]
	w.usersMu.RUnlock()
	return name
}

// Flush synchronously writes queued and WAL-buffered records into .tlog chunks.
func (w *Writer) Flush(ctx context.Context) error {
	if w == nil || !w.opts.Enabled || w.closed.Load() {
		return nil
	}
	req := flushReq{done: make(chan error, 1)}
	select {
	case w.flushCh <- req:
	case <-w.doneCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-req.done:
		return err
	case <-w.doneCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close drains queued records, flushes remaining chunks, truncates the WAL, and releases resources.
func (w *Writer) Close(ctx context.Context) error {
	if w == nil || !w.opts.Enabled {
		return nil
	}
	var closeErr error
	w.closeOnce.Do(func() {
		w.closed.Store(true)
		close(w.stopCh)

		select {
		case <-w.doneCh:
		case <-ctx.Done():
			closeErr = ctx.Err()
		}

		if w.walFile != nil {
			_ = w.walFile.Close()
			w.walFile = nil
		}
		if w.enc != nil {
			_ = w.enc.Close()
		}
	})
	return closeErr
}

// Stats returns a snapshot of writer throughput and drop counters.
func (w *Writer) Stats() WriterStats {
	if w == nil {
		return WriterStats{}
	}
	return WriterStats{
		Enabled:         w.opts.Enabled,
		Dir:             w.opts.Dir,
		EnqueuedRecords: atomic.LoadUint64(&w.enqueued),
		FlushedRecords:  atomic.LoadUint64(&w.flushed),
		DroppedRecords:  atomic.LoadUint64(&w.dropped),
		FlushedChunks:   atomic.LoadUint64(&w.chunks),
		FlushErrors:     atomic.LoadUint64(&w.errs),
	}
}

func isTerminalEvent(ev pipeline.TrafficEvent) bool {
	if ev.State == pipeline.EventStateClosed {
		return true
	}
	// Blocked or failed dial events have no subsequent EventStateClosed event.
	return ev.State == "" && (ev.BlockedReason != "" || ev.Error != "")
}

func (w *Writer) recordFromEvent(ev pipeline.TrafficEvent) Record {
	ts := ev.Request.StartedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	var durMS uint64
	if ev.Duration > 0 {
		durMS = uint64(ev.Duration.Milliseconds())
		ts = ts.Add(ev.Duration)
	}

	outcome := OutcomeOK
	if ev.BlockedReason != "" {
		outcome = OutcomeBlocked
	} else if ev.Error != "" {
		outcome = OutcomeError
	}

	userID := strings.TrimSpace(ev.Request.Subject.ID)
	username := ""
	if userID != "" {
		username = w.lookupUsername(userID)
	}
	if username == "" {
		if prof := strings.TrimSpace(ev.Request.Subject.Profile); prof != "" && prof != userID {
			username = prof
		}
	}

	clientIP, clientPort := parseAddrPort(ev.Request.ClientAddr)
	targetIP, targetPort := parseAddrPort(ev.TargetIP)
	if targetPort == 0 && ev.Request.Port > 0 {
		targetPort = ev.Request.Port
	}

	host := strings.TrimSpace(ev.Request.Host)
	if host == "" && targetIP.IsValid() {
		host = targetIP.String()
	}

	var bytesIn, bytesOut uint64
	if ev.BytesIn > 0 {
		bytesIn = uint64(ev.BytesIn)
	}
	if ev.BytesOut > 0 {
		bytesOut = uint64(ev.BytesOut)
	}

	return Record{
		TimestampMS: ts.UTC().UnixMilli(),
		DurationMS:  durMS,
		UserID:      userID,
		Username:    username,
		ClientIP:    clientIP,
		ClientPort:  clientPort,
		TargetIP:    targetIP,
		TargetPort:  targetPort,
		Host:        host,
		Protocol:    strings.TrimSpace(ev.Request.Protocol),
		Outcome:     outcome,
		BytesIn:     bytesIn,
		BytesOut:    bytesOut,
	}
}

func parseAddrPort(raw string) (netip.Addr, uint16) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Addr{}, 0
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap(), ap.Port()
	}
	if addr, err := netip.ParseAddr(s); err == nil {
		return addr.Unmap(), 0
	}
	host, portStr, err := net.SplitHostPort(s)
	if err == nil {
		addr, _ := netip.ParseAddr(host)
		p, _ := strconv.Atoi(portStr)
		if p < 0 || p > 65535 {
			p = 0
		}
		return addr.Unmap(), uint16(p)
	}
	return netip.Addr{}, 0
}

func (w *Writer) loop() {
	defer close(w.doneCh)

	flushTicker := time.NewTicker(w.opts.FlushInterval)
	defer flushTicker.Stop()

	pruneTicker := time.NewTicker(time.Hour)
	defer pruneTicker.Stop()

	pending := make([]Record, 0, minInt(w.opts.MaxChunkRecords, 1024))
	var currentDay string

	appendRec := func(rec Record) {
		day := time.UnixMilli(rec.TimestampMS).UTC().Format("2006-01-02")
		if currentDay != "" && day != currentDay && len(pending) > 0 {
			if err := w.flushPending(&pending); err != nil {
				atomic.AddUint64(&w.errs, 1)
				w.log.Warn("auditlog: day-roll flush failed", "err", err)
			}
		}
		currentDay = day
		_ = w.appendWAL(rec)
		pending = append(pending, rec)
		if len(pending) >= w.opts.MaxChunkRecords {
			if err := w.flushPending(&pending); err != nil {
				atomic.AddUint64(&w.errs, 1)
				w.log.Warn("auditlog: batch flush failed", "err", err)
			}
		}
	}

	for {
		select {
		case rec := <-w.queue:
			appendRec(rec)
		DrainQueue:
			for len(pending) < w.opts.MaxChunkRecords {
				select {
				case next := <-w.queue:
					appendRec(next)
				default:
					break DrainQueue
				}
			}

		case <-flushTicker.C:
			if len(pending) > 0 {
				if err := w.flushPending(&pending); err != nil {
					atomic.AddUint64(&w.errs, 1)
					w.log.Warn("auditlog: periodic flush failed", "err", err)
				}
			}

		case <-pruneTicker.C:
			if err := w.pruneOldFiles(time.Now().UTC()); err != nil {
				w.log.Warn("auditlog: retention prune failed", "err", err)
			}

		case req := <-w.flushCh:
			var firstErr error
		DrainForFlush:
			for {
				select {
				case next := <-w.queue:
					_ = w.appendWAL(next)
					pending = append(pending, next)
					if len(pending) >= w.opts.MaxChunkRecords {
						if err := w.flushPending(&pending); err != nil {
							atomic.AddUint64(&w.errs, 1)
							if firstErr == nil {
								firstErr = err
							}
						}
					}
				default:
					break DrainForFlush
				}
			}
			if len(pending) > 0 {
				if err := w.flushPending(&pending); err != nil {
					atomic.AddUint64(&w.errs, 1)
					if firstErr == nil {
						firstErr = err
					}
				}
			}
			req.done <- firstErr

		case <-w.stopCh:
			for {
				select {
				case next := <-w.queue:
					_ = w.appendWAL(next)
					pending = append(pending, next)
					if len(pending) >= w.opts.MaxChunkRecords {
						if err := w.flushPending(&pending); err != nil {
							atomic.AddUint64(&w.errs, 1)
						}
					}
				default:
					if len(pending) > 0 {
						if err := w.flushPending(&pending); err != nil {
							atomic.AddUint64(&w.errs, 1)
						}
					}
					return
				}
			}
		}
	}
}

func (w *Writer) openWAL() error {
	walPath := filepath.Join(w.opts.Dir, walFileName)
	f, err := os.OpenFile(walPath, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open audit wal %s: %w", walPath, err)
	}
	w.walFile = f
	return nil
}

func (w *Writer) appendWAL(rec Record) error {
	if w.walFile == nil {
		return nil
	}
	payload := encodeWALRecord(rec)
	var frame [8]byte
	binary.LittleEndian.PutUint32(frame[0:4], uint32(len(payload)))
	binary.LittleEndian.PutUint32(frame[4:8], crc32.Checksum(payload, castagnoliTable))
	if _, err := w.walFile.Write(frame[:]); err != nil {
		return err
	}
	_, err := w.walFile.Write(payload)
	return err
}

func (w *Writer) truncateWAL() error {
	if w.walFile == nil {
		return nil
	}
	if err := w.walFile.Close(); err != nil {
		w.walFile = nil
		return err
	}
	walPath := filepath.Join(w.opts.Dir, walFileName)
	f, err := os.OpenFile(walPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	w.walFile = f
	return nil
}

func (w *Writer) recoverWAL() error {
	walPath := filepath.Join(w.opts.Dir, walFileName)
	f, err := os.Open(walPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}

	var recovered []Record
	r := bufio.NewReaderSize(f, 64*1024)
	var hdr [8]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			break
		}
		length := binary.LittleEndian.Uint32(hdr[0:4])
		wantCRC := binary.LittleEndian.Uint32(hdr[4:8])
		if length == 0 || length > 1<<20 {
			break
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(r, payload); err != nil {
			break
		}
		if crc32.Checksum(payload, castagnoliTable) != wantCRC {
			break
		}
		rec, decErr := decodeWALRecord(payload)
		if decErr != nil {
			break
		}
		recovered = append(recovered, rec)
	}
	_ = f.Close()

	if len(recovered) > 0 {
		for i := 0; i < len(recovered); i += w.opts.MaxChunkRecords {
			end := minInt(i+w.opts.MaxChunkRecords, len(recovered))
			batch := recovered[i:end]
			if err := w.writeGroupedChunks(batch); err != nil {
				return err
			}
			atomic.AddUint64(&w.flushed, uint64(len(batch)))
		}
	}

	return os.Truncate(walPath, 0)
}

func (w *Writer) flushPending(pending *[]Record) error {
	recs := *pending
	if len(recs) == 0 {
		return nil
	}
	if err := w.writeGroupedChunks(recs); err != nil {
		return err
	}
	atomic.AddUint64(&w.flushed, uint64(len(recs)))
	*pending = recs[:0]
	if err := w.truncateWAL(); err != nil {
		return err
	}
	return nil
}

func (w *Writer) writeGroupedChunks(recs []Record) error {
	if len(recs) == 0 {
		return nil
	}
	byDay := make(map[string][]Record, 2)
	dayOrder := make([]string, 0, 2)
	for _, r := range recs {
		day := time.UnixMilli(r.TimestampMS).UTC().Format("2006-01-02")
		if _, ok := byDay[day]; !ok {
			dayOrder = append(dayOrder, day)
		}
		byDay[day] = append(byDay[day], r)
	}
	sort.Strings(dayOrder)

	var rawBuf []byte
	for _, day := range dayOrder {
		group := byDay[day]
		var hdr chunkHeader
		var err error
		rawBuf, hdr, err = encodeChunkColumnar(group, rawBuf[:0])
		if err != nil {
			return err
		}
		comp := w.enc.EncodeAll(rawBuf, make([]byte, 0, len(rawBuf)/3+64))
		hdr.CompressedLen = uint32(len(comp))
		hdr.CRC32C = crc32.Checksum(comp, castagnoliTable)
		hdrBytes := hdr.marshal()

		t, parseErr := time.Parse("2006-01-02", day)
		if parseErr != nil {
			t = time.UnixMilli(group[0].TimestampMS).UTC()
		}
		dayDir := filepath.Join(w.opts.Dir, fmt.Sprintf("%04d", t.Year()), fmt.Sprintf("%02d", t.Month()))
		if err := os.MkdirAll(dayDir, 0o755); err != nil {
			return err
		}
		filePath := filepath.Join(dayDir, day+".tlog")
		f, err := os.OpenFile(filePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		_, writeHdrErr := f.Write(hdrBytes[:])
		var writeBodyErr error
		if writeHdrErr == nil {
			_, writeBodyErr = f.Write(comp)
		}
		syncErr := f.Sync()
		closeErr := f.Close()
		if writeHdrErr != nil {
			return writeHdrErr
		}
		if writeBodyErr != nil {
			return writeBodyErr
		}
		if syncErr != nil {
			return syncErr
		}
		if closeErr != nil {
			return closeErr
		}
		atomic.AddUint64(&w.chunks, 1)
	}
	return nil
}

type tlogFileMeta struct {
	path    string
	day     time.Time
	size    int64
	modTime time.Time
}

func (w *Writer) pruneOldFiles(now time.Time) error {
	files, totalBytes, err := listTlogFiles(w.opts.Dir)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return nil
	}

	cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).
		AddDate(0, 0, -(w.opts.RetentionDays - 1))

	kept := make([]tlogFileMeta, 0, len(files))
	for _, fm := range files {
		if w.opts.RetentionDays > 0 && fm.day.Before(cutoff) {
			if rmErr := os.Remove(fm.path); rmErr == nil {
				totalBytes -= fm.size
				pruneEmptyParents(filepath.Dir(fm.path), w.opts.Dir)
			}
			continue
		}
		kept = append(kept, fm)
	}

	if w.opts.MaxBytes > 0 && totalBytes > w.opts.MaxBytes {
		sort.Slice(kept, func(i, j int) bool {
			if !kept[i].day.Equal(kept[j].day) {
				return kept[i].day.Before(kept[j].day)
			}
			return kept[i].modTime.Before(kept[j].modTime)
		})
		for _, fm := range kept {
			if totalBytes <= w.opts.MaxBytes {
				break
			}
			if rmErr := os.Remove(fm.path); rmErr == nil {
				totalBytes -= fm.size
				pruneEmptyParents(filepath.Dir(fm.path), w.opts.Dir)
			}
		}
	}
	return nil
}

func listTlogFiles(root string) ([]tlogFileMeta, int64, error) {
	var files []tlogFileMeta
	var total int64
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".tlog") {
			return nil
		}
		dayStr := strings.TrimSuffix(d.Name(), ".tlog")
		day, err := time.Parse("2006-01-02", dayStr)
		if err != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		sz := info.Size()
		total += sz
		files = append(files, tlogFileMeta{
			path:    p,
			day:     day,
			size:    sz,
			modTime: info.ModTime(),
		})
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	return files, total, err
}

func pruneEmptyParents(dir, stopAt string) {
	cleanStop := filepath.Clean(stopAt)
	for {
		cleanDir := filepath.Clean(dir)
		if cleanDir == cleanStop || cleanDir == "." || cleanDir == string(filepath.Separator) {
			break
		}
		entries, err := os.ReadDir(cleanDir)
		if err != nil || len(entries) > 0 {
			break
		}
		if err := os.Remove(cleanDir); err != nil {
			break
		}
		dir = filepath.Dir(cleanDir)
	}
}

func encodeWALRecord(r Record) []byte {
	var buf []byte
	buf = binary.AppendVarint(buf, r.TimestampMS)
	buf = binary.AppendUvarint(buf, r.DurationMS)
	buf = appendWALString(buf, r.UserID)
	buf = appendWALString(buf, r.Username)
	buf = appendWALAddr(buf, r.ClientIP)
	buf = binary.LittleEndian.AppendUint16(buf, r.ClientPort)
	buf = appendWALAddr(buf, r.TargetIP)
	buf = binary.LittleEndian.AppendUint16(buf, r.TargetPort)
	buf = appendWALString(buf, r.Host)
	buf = appendWALString(buf, r.Protocol)
	buf = append(buf, r.Outcome)
	buf = binary.AppendUvarint(buf, r.BytesIn)
	buf = binary.AppendUvarint(buf, r.BytesOut)
	return buf
}

func decodeWALRecord(b []byte) (Record, error) {
	var r Record
	off := 0
	var err error
	r.TimestampMS, off, err = readVarint(b, off)
	if err != nil {
		return r, err
	}
	r.DurationMS, off, err = readUvarint(b, off)
	if err != nil {
		return r, err
	}
	r.UserID, off, err = readWALString(b, off)
	if err != nil {
		return r, err
	}
	r.Username, off, err = readWALString(b, off)
	if err != nil {
		return r, err
	}
	r.ClientIP, off, err = readWALAddr(b, off)
	if err != nil {
		return r, err
	}
	if off+2 > len(b) {
		return r, io.ErrUnexpectedEOF
	}
	r.ClientPort = binary.LittleEndian.Uint16(b[off : off+2])
	off += 2
	r.TargetIP, off, err = readWALAddr(b, off)
	if err != nil {
		return r, err
	}
	if off+2 > len(b) {
		return r, io.ErrUnexpectedEOF
	}
	r.TargetPort = binary.LittleEndian.Uint16(b[off : off+2])
	off += 2
	r.Host, off, err = readWALString(b, off)
	if err != nil {
		return r, err
	}
	r.Protocol, off, err = readWALString(b, off)
	if err != nil {
		return r, err
	}
	if off >= len(b) {
		return r, io.ErrUnexpectedEOF
	}
	r.Outcome = b[off]
	off++
	r.BytesIn, off, err = readUvarint(b, off)
	if err != nil {
		return r, err
	}
	r.BytesOut, off, err = readUvarint(b, off)
	if err != nil {
		return r, err
	}
	return r, nil
}

func readVarint(b []byte, off int) (int64, int, error) {
	v, n := binary.Varint(b[off:])
	if n <= 0 {
		return 0, off, io.ErrUnexpectedEOF
	}
	return v, off + n, nil
}

func readUvarint(b []byte, off int) (uint64, int, error) {
	v, n := binary.Uvarint(b[off:])
	if n <= 0 {
		return 0, off, io.ErrUnexpectedEOF
	}
	return v, off + n, nil
}

func appendWALString(dst []byte, s string) []byte {
	dst = binary.AppendUvarint(dst, uint64(len(s)))
	return append(dst, s...)
}

func readWALString(b []byte, off int) (string, int, error) {
	n, next, err := readUvarint(b, off)
	if err != nil {
		return "", off, err
	}
	if uint64(len(b)-next) < n {
		return "", off, io.ErrUnexpectedEOF
	}
	end := next + int(n)
	return string(b[next:end]), end, nil
}

func appendWALAddr(dst []byte, addr netip.Addr) []byte {
	a := addr.Unmap()
	if !a.IsValid() {
		return append(dst, 0)
	}
	if a.Is4() {
		b4 := a.As4()
		dst = append(dst, 4)
		return append(dst, b4[:]...)
	}
	b16 := a.As16()
	dst = append(dst, 16)
	return append(dst, b16[:]...)
}

func readWALAddr(b []byte, off int) (netip.Addr, int, error) {
	if off >= len(b) {
		return netip.Addr{}, off, io.ErrUnexpectedEOF
	}
	sz := b[off]
	off++
	switch sz {
	case 0:
		return netip.Addr{}, off, nil
	case 4:
		if off+4 > len(b) {
			return netip.Addr{}, off, io.ErrUnexpectedEOF
		}
		var b4 [4]byte
		copy(b4[:], b[off:off+4])
		return netip.AddrFrom4(b4), off + 4, nil
	case 16:
		if off+16 > len(b) {
			return netip.Addr{}, off, io.ErrUnexpectedEOF
		}
		var b16 [16]byte
		copy(b16[:], b[off:off+16])
		return netip.AddrFrom16(b16), off + 16, nil
	default:
		return netip.Addr{}, off, fmt.Errorf("invalid WAL address length %d", sz)
	}
}

func saveUsersIndex(path string, users map[string]string) error {
	data, err := json.Marshal(users)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func loadUsersIndex(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string)
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
