// Package vcr provides a zero-CGO SQLite implementation of trectacore/vcr.Store
// backed by flecta/db and flecta/db/sqlite (modernc.org/sqlite).
package vcr

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/db/sqlite"
	corevcr "github.com/baibeicha/trectacore/vcr"
)

const createTableSQL = `
CREATE TABLE IF NOT EXISTS vcr_interactions (
	id TEXT PRIMARY KEY,
	method TEXT NOT NULL,
	url TEXT NOT NULL,
	host TEXT NOT NULL,
	path TEXT NOT NULL,
	subject TEXT NOT NULL DEFAULT '',
	req_body_hash TEXT NOT NULL DEFAULT '',
	req_headers_json TEXT NOT NULL DEFAULT '{}',
	req_body BLOB,
	status_code INTEGER NOT NULL,
	resp_headers_json TEXT NOT NULL DEFAULT '{}',
	resp_body BLOB,
	latency_ns INTEGER NOT NULL DEFAULT 0,
	recorded_at_ns INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_vcr_lookup ON vcr_interactions(method, url, subject, req_body_hash, recorded_at_ns DESC);
`

// SQLiteStore persists VCR interactions in a SQLite database without CGO.
type SQLiteStore struct {
	mu sync.RWMutex
	d  *db.DB
}

// OpenSQLite opens (or creates) a SQLite VCR database at dsn (file path or :memory:).
func OpenSQLite(ctx context.Context, dsn string) (*SQLiteStore, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		dsn = "trecta-vcr.sqlite"
	}
	if !strings.Contains(dsn, ":") && !strings.HasPrefix(dsn, "file:") {
		if dir := filepath.Dir(dsn); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("vcr/sqlite: mkdir %q: %w", dir, err)
			}
		}
	}

	sqlite.Enable()
	cfg := &db.Section{
		Driver:  "sqlite",
		DSN:     config.Secret(dsn),
		MaxOpen: 1,
		MaxIdle: 1,
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	handle, err := db.Open(ctx, cfg, log)
	if err != nil {
		return nil, fmt.Errorf("vcr/sqlite: open %q: %w", dsn, err)
	}
	if _, err := handle.Exec(ctx, createTableSQL); err != nil {
		_ = handle.Close()
		return nil, fmt.Errorf("vcr/sqlite: init schema: %w", err)
	}
	return &SQLiteStore{d: handle}, nil
}

// Save stores or updates an Interaction in SQLite.
func (s *SQLiteStore) Save(ctx context.Context, item corevcr.Interaction) error {
	if s == nil || s.d == nil {
		return errors.New("vcr/sqlite: store closed")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if item.RecordedAt.IsZero() {
		item.RecordedAt = time.Now().UTC()
	}
	reqHdr, err := json.Marshal(item.ReqHeaders)
	if err != nil {
		return err
	}
	respHdr, err := json.Marshal(item.RespHeaders)
	if err != nil {
		return err
	}
	bodyHash := corevcr.ComputeBodyHash(item.ReqBody)

	s.mu.Lock()
	defer s.mu.Unlock()
	_, err = s.d.Exec(ctx, `
		INSERT OR REPLACE INTO vcr_interactions (
			id, method, url, host, path, subject, req_body_hash,
			req_headers_json, req_body, status_code, resp_headers_json, resp_body,
			latency_ns, recorded_at_ns
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		item.ID,
		strings.ToUpper(item.Method),
		item.URL,
		item.Host,
		item.Path,
		item.Subject,
		bodyHash,
		string(reqHdr),
		item.ReqBody,
		item.StatusCode,
		string(respHdr),
		item.RespBody,
		item.Latency.Nanoseconds(),
		item.RecordedAt.UnixNano(),
	)
	return err
}

// Find returns the most recent Interaction matching key, or corevcr.ErrNotFound.
func (s *SQLiteStore) Find(ctx context.Context, key corevcr.MatchKey) (*corevcr.Interaction, error) {
	if s == nil || s.d == nil {
		return nil, corevcr.ErrNotFound
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	row := s.d.QueryRowContext(ctx, `
		SELECT id, method, url, host, path, subject, req_headers_json, req_body,
		       status_code, resp_headers_json, resp_body, latency_ns, recorded_at_ns
		FROM vcr_interactions
		WHERE method = ? AND url = ?
		  AND (? = '' OR subject = ?)
		  AND (? = '' OR req_body_hash = ?)
		ORDER BY recorded_at_ns DESC
		LIMIT 1`,
		strings.ToUpper(key.Method),
		key.URL,
		key.Subject, key.Subject,
		key.ReqBodyHash, key.ReqBodyHash,
	)

	item, err := scanInteraction(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, corevcr.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

// List returns up to limit most recent interactions in chronological order.
func (s *SQLiteStore) List(ctx context.Context, limit int) ([]corevcr.Interaction, error) {
	if s == nil || s.d == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		limit = 100
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.d.QueryContext(ctx, `
		SELECT id, method, url, host, path, subject, req_headers_json, req_body,
		       status_code, resp_headers_json, resp_body, latency_ns, recorded_at_ns
		FROM vcr_interactions
		ORDER BY recorded_at_ns DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []corevcr.Interaction
	for rows.Next() {
		item, err := scanInteraction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Reverse to chronological order.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// Clear deletes all stored interactions.
func (s *SQLiteStore) Clear(ctx context.Context) error {
	if s == nil || s.d == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.d.Exec(ctx, `DELETE FROM vcr_interactions`)
	return err
}

// Close closes the underlying SQLite database.
func (s *SQLiteStore) Close() error {
	if s == nil || s.d == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.d.Close()
	s.d = nil
	return err
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanInteraction(rs rowScanner) (corevcr.Interaction, error) {
	var (
		item       corevcr.Interaction
		reqHdrStr  string
		respHdrStr string
		latNS      int64
		recNS      int64
	)
	if err := rs.Scan(
		&item.ID,
		&item.Method,
		&item.URL,
		&item.Host,
		&item.Path,
		&item.Subject,
		&reqHdrStr,
		&item.ReqBody,
		&item.StatusCode,
		&respHdrStr,
		&item.RespBody,
		&latNS,
		&recNS,
	); err != nil {
		return corevcr.Interaction{}, err
	}
	item.Latency = time.Duration(latNS)
	item.RecordedAt = time.Unix(0, recNS).UTC()
	if reqHdrStr != "" && reqHdrStr != "null" {
		_ = json.Unmarshal([]byte(reqHdrStr), &item.ReqHeaders)
	}
	if item.ReqHeaders == nil {
		item.ReqHeaders = make(http.Header)
	}
	if respHdrStr != "" && respHdrStr != "null" {
		_ = json.Unmarshal([]byte(respHdrStr), &item.RespHeaders)
	}
	if item.RespHeaders == nil {
		item.RespHeaders = make(http.Header)
	}
	return item, nil
}
