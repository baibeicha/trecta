package servercli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/trecta/internal/auditlog"
)

func TestParseServeFlagsAuditDefaultsAndOverrides(t *testing.T) {
	opts, err := parseServeFlags([]string{"--panel-state-dir", "/tmp/node-state"})
	if err != nil {
		t.Fatalf("parseServeFlags defaults: %v", err)
	}
	if opts.AuditDisabled {
		t.Fatal("expected audit to be enabled by default")
	}
	if opts.AuditDir != filepath.Join("/tmp/node-state", "audit") {
		t.Fatalf("AuditDir = %q, want %q", opts.AuditDir, filepath.Join("/tmp/node-state", "audit"))
	}
	if opts.AuditRetentionDays != 365 {
		t.Fatalf("AuditRetentionDays = %d, want 365", opts.AuditRetentionDays)
	}
	if opts.AuditMaxBytes != 20<<30 {
		t.Fatalf("AuditMaxBytes = %d, want %d", opts.AuditMaxBytes, int64(20<<30))
	}

	optsOff, err := parseServeFlags([]string{"--audit=false", "--audit-retention", "180", "--audit-max-bytes", "500MiB"})
	if err != nil {
		t.Fatalf("parseServeFlags override: %v", err)
	}
	if !optsOff.AuditDisabled {
		t.Fatal("expected AuditDisabled=true with --audit=false")
	}

	optsCustom, err := parseServeFlags([]string{"--audit-dir", "/var/log/custom-audit", "--audit-retention", "400", "--audit-max-bytes", "50GiB"})
	if err != nil {
		t.Fatalf("parseServeFlags custom: %v", err)
	}
	if optsCustom.AuditDisabled || optsCustom.AuditDir != "/var/log/custom-audit" || optsCustom.AuditRetentionDays != 400 || optsCustom.AuditMaxBytes != 50<<30 {
		t.Fatalf("unexpected custom audit opts: %+v", optsCustom)
	}
}

func TestRunAuditQueryAndStatsCLI(t *testing.T) {
	dir := t.TempDir()
	w, err := auditlog.NewWriter(auditlog.Options{
		Enabled:       true,
		Dir:           dir,
		RetentionDays: 365,
		FlushInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	ts := time.Now().UTC().Add(-2 * time.Hour)
	w.SubmitRecord(auditlog.Record{
		TimestampMS: ts.UnixMilli(),
		DurationMS:  42,
		UserID:      "u-cli-1",
		Username:    "alice",
		ClientIP:    netip.MustParseAddr("198.51.100.77"),
		ClientPort:  51000,
		TargetIP:    netip.MustParseAddr("1.1.1.1"),
		TargetPort:  443,
		Host:        "one.one.one.one",
		Protocol:    "vless-reality",
		Outcome:     auditlog.OutcomeOK,
		BytesIn:     2048,
		BytesOut:    512,
	})
	if err := w.Close(context.Background()); err != nil {
		t.Fatalf("Close writer: %v", err)
	}

	var stdout, stderr bytes.Buffer
	if err := runAudit([]string{"query", "--dir", dir, "--from", "24h", "--user", "alice", "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("runAudit query: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 JSON line, got %d (%q)", len(lines), stdout.String())
	}
	var item map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &item); err != nil {
		t.Fatalf("unmarshal query JSON: %v", err)
	}
	if item["username"] != "alice" || item["host"] != "one.one.one.one" || item["client_addr"] != "198.51.100.77:51000" {
		t.Fatalf("unexpected CLI JSON record: %+v", item)
	}

	stdout.Reset()
	stderr.Reset()
	if err := runAudit([]string{"stats", "--dir", dir, "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("runAudit stats: %v", err)
	}
	var st auditlog.DirStats
	if err := json.Unmarshal(stdout.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal stats JSON: %v", err)
	}
	if st.Records != 1 || st.Chunks != 1 {
		t.Fatalf("unexpected stats: %+v", st)
	}
}
