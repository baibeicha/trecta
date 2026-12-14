package auditlog

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// ErrStopQuery can be returned from the Query callback to stop scanning cleanly.
var ErrStopQuery = errors.New("stop audit query")

// QueryFilter selects matching audit records using date directories, chunk time bounds, and Bloom filters.
type QueryFilter struct {
	From      time.Time
	To        time.Time
	User      string
	ClientIP  string
	TargetIP  string
	Host      string
	ExactHost bool
	Protocol  string
	Outcome   string
	Limit     int
}

// DirStats summarizes disk footprint, compression efficiency, and time span for an audit directory.
type DirStats struct {
	Dir              string  `json:"dir"`
	Files            int     `json:"files"`
	Chunks           uint64  `json:"chunks"`
	Records          uint64  `json:"records"`
	RawBytes         uint64  `json:"raw_bytes"`
	CompressedBytes  uint64  `json:"compressed_bytes"`
	DiskBytes        int64   `json:"disk_bytes"`
	CompressionRatio float64 `json:"compression_ratio"`
	BytesPerRecord   float64 `json:"bytes_per_record"`
	OldestMS         int64   `json:"oldest_ms,omitempty"`
	NewestMS         int64   `json:"newest_ms,omitempty"`
	WALBytes         int64   `json:"wal_bytes,omitempty"`
	UsersIndexed     int     `json:"users_indexed"`
}

type compiledFilter struct {
	raw        QueryFilter
	fromMS     int64
	hasFrom    bool
	toMS       int64
	hasTo      bool
	userLower  string
	userIDs    map[string]struct{}
	clientIP   netip.Addr
	hasClient  bool
	targetIP   netip.Addr
	hasTarget  bool
	hostKey    string
	protoLower string
	outcome    uint8
	hasOutcome bool
}

func compileFilter(f QueryFilter, usersIdx map[string]string) (compiledFilter, error) {
	cf := compiledFilter{
		raw:        f,
		userLower:  strings.ToLower(strings.TrimSpace(f.User)),
		hostKey:    normalizeHostKey(f.Host),
		protoLower: strings.ToLower(strings.TrimSpace(f.Protocol)),
	}
	if !f.From.IsZero() {
		cf.hasFrom = true
		cf.fromMS = f.From.UTC().UnixMilli()
	}
	if !f.To.IsZero() {
		cf.hasTo = true
		cf.toMS = f.To.UTC().UnixMilli()
	}
	if s := strings.TrimSpace(f.ClientIP); s != "" {
		ip, err := netip.ParseAddr(s)
		if err != nil {
			return cf, fmt.Errorf("invalid client_ip filter %q: %w", s, err)
		}
		cf.clientIP = ip.Unmap()
		cf.hasClient = true
	}
	if s := strings.TrimSpace(f.TargetIP); s != "" {
		ip, err := netip.ParseAddr(s)
		if err != nil {
			return cf, fmt.Errorf("invalid target_ip filter %q: %w", s, err)
		}
		cf.targetIP = ip.Unmap()
		cf.hasTarget = true
	}
	if s := strings.ToLower(strings.TrimSpace(f.Outcome)); s != "" {
		switch s {
		case "ok":
			cf.outcome = OutcomeOK
			cf.hasOutcome = true
		case "blocked":
			cf.outcome = OutcomeBlocked
			cf.hasOutcome = true
		case "error":
			cf.outcome = OutcomeError
			cf.hasOutcome = true
		default:
			return cf, fmt.Errorf("invalid outcome filter %q (expected ok|blocked|error)", s)
		}
	}
	if cf.userLower != "" && len(usersIdx) > 0 {
		for id, name := range usersIdx {
			if strings.EqualFold(id, cf.userLower) || strings.EqualFold(name, cf.userLower) {
				if cf.userIDs == nil {
					cf.userIDs = make(map[string]struct{})
				}
				cf.userIDs[strings.ToLower(id)] = struct{}{}
			}
		}
	}
	return cf, nil
}

func (cf compiledFilter) mayMatchChunk(hdr chunkHeader) bool {
	if cf.hasFrom && hdr.MaxTsMS < cf.fromMS {
		return false
	}
	if cf.hasTo && hdr.MinTsMS > cf.toMS {
		return false
	}
	if cf.userLower != "" {
		matched := bloomMayContain(&hdr.SrcBloom, "u:"+cf.userLower) ||
			bloomMayContain(&hdr.SrcBloom, "n:"+cf.userLower)
		if !matched {
			for uid := range cf.userIDs {
				if bloomMayContain(&hdr.SrcBloom, "u:"+uid) {
					matched = true
					break
				}
			}
		}
		if !matched {
			return false
		}
	}
	if cf.hasClient && !bloomMayContain(&hdr.SrcBloom, "c:"+cf.clientIP.String()) {
		return false
	}
	if cf.hasTarget && !bloomMayContain(&hdr.DstBloom, "t:"+cf.targetIP.String()) {
		return false
	}
	if cf.raw.ExactHost && cf.hostKey != "" && !bloomMayContain(&hdr.DstBloom, "h:"+cf.hostKey) {
		return false
	}
	return true
}

func (cf compiledFilter) matchRecord(r Record) bool {
	if cf.hasFrom && r.TimestampMS < cf.fromMS {
		return false
	}
	if cf.hasTo && r.TimestampMS > cf.toMS {
		return false
	}
	if cf.userLower != "" {
		if !strings.EqualFold(r.UserID, cf.userLower) && !strings.EqualFold(r.Username, cf.userLower) {
			if _, ok := cf.userIDs[strings.ToLower(r.UserID)]; !ok {
				return false
			}
		}
	}
	if cf.hasClient && r.ClientIP.Unmap() != cf.clientIP {
		return false
	}
	if cf.hasTarget && r.TargetIP.Unmap() != cf.targetIP {
		return false
	}
	if cf.hostKey != "" {
		recHost := normalizeHostKey(r.Host)
		if cf.raw.ExactHost {
			if recHost != cf.hostKey {
				return false
			}
		} else if recHost != cf.hostKey && !strings.HasSuffix(recHost, "."+cf.hostKey) {
			return false
		}
	}
	if cf.protoLower != "" && !strings.EqualFold(r.Protocol, cf.protoLower) {
		return false
	}
	if cf.hasOutcome && r.Outcome != cf.outcome {
		return false
	}
	return true
}

// Query scans compressed .tlog files (and unflushed current.wal) in dir and emits matching records.
func Query(dir string, f QueryFilter, emit func(Record) error) error {
	if emit == nil {
		return nil
	}
	if strings.TrimSpace(dir) == "" {
		dir = DefaultOptions("").Dir
	}

	usersIdx, _ := loadUsersIndex(filepath.Join(dir, usersIndexFileName))
	cf, err := compileFilter(f, usersIdx)
	if err != nil {
		return err
	}

	files, _, err := listTlogFiles(dir)
	if err != nil {
		return err
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].day.Before(files[j].day)
	})

	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return fmt.Errorf("create zstd decoder: %w", err)
	}
	defer dec.Close()

	var fromDay, toDay time.Time
	if cf.hasFrom {
		u := f.From.UTC()
		fromDay = time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	}
	if cf.hasTo {
		u := f.To.UTC()
		toDay = time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	}

	emitted := 0
	var hdrBuf [chunkHeaderSize]byte
	var rawBuf []byte

	for _, fm := range files {
		if cf.hasFrom && fm.day.Before(fromDay) {
			continue
		}
		if cf.hasTo && fm.day.After(toDay) {
			continue
		}

		file, openErr := os.Open(fm.path)
		if openErr != nil {
			return openErr
		}

		for {
			_, readErr := io.ReadFull(file, hdrBuf[:])
			if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
				break
			}
			if readErr != nil {
				_ = file.Close()
				return fmt.Errorf("read chunk header in %s: %w", fm.path, readErr)
			}

			hdr, hdrErr := unmarshalChunkHeader(hdrBuf[:])
			if hdrErr != nil {
				_ = file.Close()
				return fmt.Errorf("parse chunk header in %s: %w", fm.path, hdrErr)
			}

			if !cf.mayMatchChunk(hdr) {
				if _, seekErr := file.Seek(int64(hdr.CompressedLen), io.SeekCurrent); seekErr != nil {
					_ = file.Close()
					return fmt.Errorf("skip chunk in %s: %w", fm.path, seekErr)
				}
				continue
			}

			comp := make([]byte, hdr.CompressedLen)
			if _, bodyErr := io.ReadFull(file, comp); bodyErr != nil {
				_ = file.Close()
				return fmt.Errorf("read chunk payload in %s: %w", fm.path, bodyErr)
			}
			if crc32.Checksum(comp, castagnoliTable) != hdr.CRC32C {
				_ = file.Close()
				return fmt.Errorf("chunk CRC32C mismatch in %s", fm.path)
			}

			rawBuf, err = dec.DecodeAll(comp, rawBuf[:0])
			if err != nil {
				_ = file.Close()
				return fmt.Errorf("decompress chunk in %s: %w", fm.path, err)
			}

			recs, decErr := decodeChunkColumnar(rawBuf, hdr)
			if decErr != nil {
				_ = file.Close()
				return fmt.Errorf("decode chunk in %s: %w", fm.path, decErr)
			}

			for i := range recs {
				if recs[i].Username == "" && recs[i].UserID != "" && len(usersIdx) > 0 {
					recs[i].Username = usersIdx[recs[i].UserID]
				}
				if !cf.matchRecord(recs[i]) {
					continue
				}
				if emitErr := emit(recs[i]); emitErr != nil {
					_ = file.Close()
					if errors.Is(emitErr, ErrStopQuery) {
						return nil
					}
					return emitErr
				}
				emitted++
				if f.Limit > 0 && emitted >= f.Limit {
					_ = file.Close()
					return nil
				}
			}
		}
		_ = file.Close()
	}

	// Also scan unflushed current.wal so freshly closed connections are queryable immediately.
	if err := scanWAL(filepath.Join(dir, walFileName), usersIdx, func(rec Record) error {
		if !cf.matchRecord(rec) {
			return nil
		}
		if emitErr := emit(rec); emitErr != nil {
			return emitErr
		}
		emitted++
		if f.Limit > 0 && emitted >= f.Limit {
			return ErrStopQuery
		}
		return nil
	}); err != nil && !errors.Is(err, ErrStopQuery) {
		return err
	}

	return nil
}

// QueryAll collects matching records into a slice.
func QueryAll(dir string, f QueryFilter) ([]Record, error) {
	var out []Record
	err := Query(dir, f, func(rec Record) error {
		out = append(out, rec)
		return nil
	})
	return out, err
}

// ComputeStats reads only 304-byte chunk headers across all .tlog files to report storage metrics.
func ComputeStats(dir string) (DirStats, error) {
	if strings.TrimSpace(dir) == "" {
		dir = DefaultOptions("").Dir
	}
	stats := DirStats{Dir: dir}
	if usersIdx, err := loadUsersIndex(filepath.Join(dir, usersIndexFileName)); err == nil {
		stats.UsersIndexed = len(usersIdx)
	}
	if walInfo, err := os.Stat(filepath.Join(dir, walFileName)); err == nil {
		stats.WALBytes = walInfo.Size()
	}

	files, totalBytes, err := listTlogFiles(dir)
	if err != nil {
		return stats, err
	}
	stats.Files = len(files)
	stats.DiskBytes = totalBytes + stats.WALBytes

	var hdrBuf [chunkHeaderSize]byte
	for _, fm := range files {
		file, openErr := os.Open(fm.path)
		if openErr != nil {
			return stats, openErr
		}
		for {
			_, readErr := io.ReadFull(file, hdrBuf[:])
			if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
				break
			}
			if readErr != nil {
				_ = file.Close()
				return stats, fmt.Errorf("read chunk header in %s: %w", fm.path, readErr)
			}
			hdr, hdrErr := unmarshalChunkHeader(hdrBuf[:])
			if hdrErr != nil {
				_ = file.Close()
				return stats, fmt.Errorf("parse chunk header in %s: %w", fm.path, hdrErr)
			}
			stats.Chunks++
			stats.Records += uint64(hdr.RecordCount)
			stats.RawBytes += uint64(hdr.RawLen)
			stats.CompressedBytes += uint64(hdr.CompressedLen)
			if stats.OldestMS == 0 || hdr.MinTsMS < stats.OldestMS {
				stats.OldestMS = hdr.MinTsMS
			}
			if hdr.MaxTsMS > stats.NewestMS {
				stats.NewestMS = hdr.MaxTsMS
			}
			if _, seekErr := file.Seek(int64(hdr.CompressedLen), io.SeekCurrent); seekErr != nil {
				_ = file.Close()
				return stats, fmt.Errorf("seek chunk payload in %s: %w", fm.path, seekErr)
			}
		}
		_ = file.Close()
	}

	if stats.CompressedBytes > 0 {
		stats.CompressionRatio = float64(stats.RawBytes) / float64(stats.CompressedBytes)
	}
	if stats.Records > 0 {
		stats.BytesPerRecord = float64(stats.DiskBytes) / float64(stats.Records)
	}
	return stats, nil
}

func scanWAL(walPath string, usersIdx map[string]string, emit func(Record) error) error {
	f, err := os.Open(walPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()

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
		if rec.Username == "" && rec.UserID != "" && len(usersIdx) > 0 {
			rec.Username = usersIdx[rec.UserID]
		}
		if emitErr := emit(rec); emitErr != nil {
			return emitErr
		}
	}
	return nil
}
