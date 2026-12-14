package servercli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/baibeicha/trecta/internal/auditlog"
)

func defaultAuditDirFromEnv() string {
	if v := strings.TrimSpace(os.Getenv("TRECTA_AUDIT_DIR")); v != "" {
		return v
	}
	if sd := strings.TrimSpace(os.Getenv("TRECTA_PANEL_STATE_DIR")); sd != "" {
		return filepath.Join(sd, "audit")
	}
	return "/var/lib/trecta/audit"
}

func resolveServeAuditOptions(stateDir string, auditFlagSet bool, auditEnabled bool, auditDir string, retentionDays int, maxBytesRaw string) (disabled bool, resolvedDir string, retDays int, maxBytes int64, err error) {
	enabled := true
	if env := strings.TrimSpace(os.Getenv("TRECTA_AUDIT_ENABLED")); env != "" {
		b, parseErr := strconv.ParseBool(env)
		if parseErr != nil {
			return false, "", 0, 0, fmt.Errorf("invalid TRECTA_AUDIT_ENABLED %q: %w", env, parseErr)
		}
		enabled = b
	}
	if auditFlagSet {
		enabled = auditEnabled
	}
	if !enabled {
		return true, "", 0, 0, nil
	}

	dir := strings.TrimSpace(auditDir)
	if dir == "" {
		dir = strings.TrimSpace(os.Getenv("TRECTA_AUDIT_DIR"))
	}
	if dir == "" {
		sd := strings.TrimSpace(stateDir)
		if sd == "" {
			sd = "/var/lib/trecta"
		}
		dir = filepath.Join(sd, "audit")
	}

	days := retentionDays
	if days <= 0 {
		if env := strings.TrimSpace(os.Getenv("TRECTA_AUDIT_RETENTION_DAYS")); env != "" {
			n, parseErr := strconv.Atoi(env)
			if parseErr != nil || n <= 0 {
				return false, "", 0, 0, fmt.Errorf("invalid TRECTA_AUDIT_RETENTION_DAYS %q", env)
			}
			days = n
		}
	}
	if days <= 0 {
		days = auditlog.DefaultRetentionDays
	}

	rawSize := strings.TrimSpace(maxBytesRaw)
	if rawSize == "" {
		rawSize = strings.TrimSpace(os.Getenv("TRECTA_AUDIT_MAX_BYTES"))
	}
	var capBytes int64 = auditlog.DefaultMaxBytes
	if rawSize != "" {
		parsed, parseErr := parseByteSize(rawSize)
		if parseErr != nil {
			return false, "", 0, 0, fmt.Errorf("invalid audit max bytes %q: %w", rawSize, parseErr)
		}
		capBytes = parsed
	}

	return false, dir, days, capBytes, nil
}

func parseByteSize(raw string) (int64, error) {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if s == "" {
		return 0, nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n < 0 {
			return 0, fmt.Errorf("must be non-negative")
		}
		return n, nil
	}
	suffixes := []struct {
		suffix string
		mult   int64
	}{
		{"TIB", 1 << 40},
		{"GIB", 1 << 30},
		{"MIB", 1 << 20},
		{"KIB", 1 << 10},
		{"TB", 1000 * 1000 * 1000 * 1000},
		{"GB", 1000 * 1000 * 1000},
		{"MB", 1000 * 1000},
		{"KB", 1000},
		{"T", 1 << 40},
		{"G", 1 << 30},
		{"M", 1 << 20},
		{"K", 1 << 10},
		{"B", 1},
	}
	for _, entry := range suffixes {
		if strings.HasSuffix(s, entry.suffix) {
			numStr := strings.TrimSpace(strings.TrimSuffix(s, entry.suffix))
			n, err := strconv.ParseInt(numStr, 10, 64)
			if err != nil || n < 0 {
				return 0, fmt.Errorf("invalid size %q", raw)
			}
			return n * entry.mult, nil
		}
	}
	return 0, fmt.Errorf("unrecognized size %q", raw)
}

func runAudit(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("audit subcommand required: query | stats")
	}
	switch args[0] {
	case "query":
		return runAuditQuery(args[1:], stdout, stderr)
	case "stats":
		return runAuditStats(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		_, _ = fmt.Fprintln(stdout, `Usage:
  trecta-server audit query [flags]
  trecta-server audit stats [--dir /var/lib/trecta/audit] [--json]`)
		return nil
	default:
		return fmt.Errorf("unknown audit subcommand %q (expected query or stats)", args[0])
	}
}

func runAuditQuery(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("audit query", flag.ContinueOnError)
	fs.SetOutput(stderr)

	dirFlag := fs.String("dir", defaultAuditDirFromEnv(), "audit directory path")
	fromFlag := fs.String("from", "", "start time (RFC3339, YYYY-MM-DD, or duration e.g. 24h, 7d)")
	toFlag := fs.String("to", "", "end time (RFC3339 or YYYY-MM-DD)")
	userFlag := fs.String("user", "", "filter by username or user UUID")
	clientFlag := fs.String("client-ip", "", "filter by client source IP")
	targetFlag := fs.String("target-ip", "", "filter by resolved target IP")
	hostFlag := fs.String("host", "", "filter by target domain or suffix (e.g. youtube.com)")
	exactHostFlag := fs.Bool("exact-host", false, "require exact host match (enables Bloom acceleration)")
	protoFlag := fs.String("protocol", "", "filter by protocol (vless-reality, trojan, ss2022, socks5, ...)")
	outcomeFlag := fs.String("outcome", "", "filter by outcome (ok, blocked, error)")
	limitFlag := fs.Int("limit", 500, "maximum records to output (0 = unlimited)")
	jsonFlag := fs.Bool("json", false, "output matching records as JSON lines")

	if err := fs.Parse(args); err != nil {
		return err
	}

	now := time.Now().UTC()
	var fromTime, toTime time.Time
	var err error
	if strings.TrimSpace(*fromFlag) != "" {
		fromTime, err = parseAuditTime(*fromFlag, now, false)
		if err != nil {
			return fmt.Errorf("invalid --from: %w", err)
		}
	}
	if strings.TrimSpace(*toFlag) != "" {
		toTime, err = parseAuditTime(*toFlag, now, true)
		if err != nil {
			return fmt.Errorf("invalid --to: %w", err)
		}
	}

	filter := auditlog.QueryFilter{
		From:      fromTime,
		To:        toTime,
		User:      *userFlag,
		ClientIP:  *clientFlag,
		TargetIP:  *targetFlag,
		Host:      *hostFlag,
		ExactHost: *exactHostFlag,
		Protocol:  *protoFlag,
		Outcome:   *outcomeFlag,
		Limit:     *limitFlag,
	}

	count := 0
	enc := json.NewEncoder(stdout)
	err = auditlog.Query(*dirFlag, filter, func(r auditlog.Record) error {
		count++
		if *jsonFlag {
			return enc.Encode(struct {
				Timestamp  string `json:"timestamp"`
				DurationMS uint64 `json:"duration_ms"`
				UserID     string `json:"user_id,omitempty"`
				Username   string `json:"username,omitempty"`
				ClientAddr string `json:"client_addr"`
				Host       string `json:"host"`
				TargetAddr string `json:"target_addr"`
				Protocol   string `json:"protocol"`
				Outcome    string `json:"outcome"`
				BytesIn    uint64 `json:"bytes_in"`
				BytesOut   uint64 `json:"bytes_out"`
			}{
				Timestamp:  time.UnixMilli(r.TimestampMS).UTC().Format(time.RFC3339Nano),
				DurationMS: r.DurationMS,
				UserID:     r.UserID,
				Username:   r.Username,
				ClientAddr: r.ClientAddrString(),
				Host:       r.Host,
				TargetAddr: r.TargetAddrString(),
				Protocol:   r.Protocol,
				Outcome:    r.OutcomeString(),
				BytesIn:    r.BytesIn,
				BytesOut:   r.BytesOut,
			})
		}

		userLabel := r.Username
		if userLabel == "" {
			userLabel = r.UserID
		}
		if userLabel == "" {
			userLabel = "-"
		}
		hostLabel := r.Host
		if hostLabel == "" {
			hostLabel = "-"
		}
		_, writeErr := fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\t%s\t%s\t%s\tin=%d\tout=%d\tdur=%dms\n",
			time.UnixMilli(r.TimestampMS).UTC().Format(time.RFC3339),
			userLabel,
			emptyDash(r.ClientAddrString()),
			hostLabel,
			emptyDash(r.TargetAddrString()),
			emptyDash(r.Protocol),
			r.OutcomeString(),
			r.BytesIn,
			r.BytesOut,
			r.DurationMS,
		)
		return writeErr
	})
	if err != nil {
		return err
	}
	if !*jsonFlag {
		_, _ = fmt.Fprintf(stderr, "matched %d record(s)\n", count)
	}
	return nil
}

func runAuditStats(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("audit stats", flag.ContinueOnError)
	fs.SetOutput(stderr)

	dirFlag := fs.String("dir", defaultAuditDirFromEnv(), "audit directory path")
	jsonFlag := fs.Bool("json", false, "output stats as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}

	stats, err := auditlog.ComputeStats(*dirFlag)
	if err != nil {
		return err
	}
	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(stats)
	}

	oldest := "-"
	newest := "-"
	if stats.OldestMS > 0 {
		oldest = time.UnixMilli(stats.OldestMS).UTC().Format(time.RFC3339)
	}
	if stats.NewestMS > 0 {
		newest = time.UnixMilli(stats.NewestMS).UTC().Format(time.RFC3339)
	}
	_, err = fmt.Fprintf(stdout,
		"dir: %s\nfiles: %d\nchunks: %d\nrecords: %d\ndisk_bytes: %d\nraw_bytes: %d\ncompressed_bytes: %d\ncompression_ratio: %.2fx\nbytes_per_record: %.2f\nwal_bytes: %d\nusers_indexed: %d\noldest: %s\nnewest: %s\n",
		stats.Dir,
		stats.Files,
		stats.Chunks,
		stats.Records,
		stats.DiskBytes,
		stats.RawBytes,
		stats.CompressedBytes,
		stats.CompressionRatio,
		stats.BytesPerRecord,
		stats.WALBytes,
		stats.UsersIndexed,
		oldest,
		newest,
	)
	return err
}

func parseAuditTime(raw string, now time.Time, endOfDay bool) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, nil
	}
	if strings.HasSuffix(s, "d") && len(s) > 1 {
		days, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err == nil && days >= 0 {
			return now.AddDate(0, 0, -days), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil {
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		if endOfDay {
			return t.UTC().Add(24*time.Hour - time.Nanosecond), nil
		}
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("expected RFC3339, YYYY-MM-DD, or duration (e.g. 24h, 7d), got %q", raw)
}

func emptyDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
