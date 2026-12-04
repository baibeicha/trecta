package tui

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	fgui "github.com/baibeicha/flecta/goatui"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/metrics"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trectacore"
)

func TestRemoteSourceInspectorAndLogsBridge(t *testing.T) {
	t.Setenv("TRECTA_GEO_DIR", t.TempDir())

	daemonLogBuf := fgui.NewLogBuffer(100)
	daemonLogBuf.Record(fgui.LogRecord{
		Time:    time.Now(),
		Level:   slog.LevelInfo,
		Module:  "trecta",
		Message: "daemon listener ready",
		Attrs:   []slog.Attr{slog.String("addr", "127.0.0.1:8080")},
	})

	web.Enable()
	metrics.Enable()
	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(daemon.Options{
			ListenAddr: "127.0.0.1:0",
			Config:     trectacore.DefaultConfig(),
			LogBuffer:  daemonLogBuf,
		}),
		flecta.Of(daemon.New),
	)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() { _ = app.Close(context.Background()) }()

	d, err := app.Container().Resolve[*daemon.Daemon]()
	if err != nil {
		t.Fatal(err)
	}
	mreg, err := app.Container().Resolve[*metrics.Registry]()
	if err != nil {
		t.Fatal(err)
	}
	d.SetMetricsRegistry(mreg)

	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatal(err)
	}

	src := NewRemoteSource("http://" + srv.Addr())
	tuiLogBuf := fgui.NewLogBuffer(100)
	src.SetLogBuffer(tuiLogBuf)

	snap, err := src.InspectorSnapshot(ctx)
	if err != nil {
		t.Fatalf("InspectorSnapshot: %v", err)
	}
	if snap.Goroutines <= 0 || snap.AllocBytes == 0 {
		t.Fatalf("expected daemon runtime stats, got %+v", snap)
	}
	var sawProxyMetric bool
	for _, s := range snap.Samples {
		if s.Name == "trecta_requests_total" {
			sawProxyMetric = true
			break
		}
	}
	if !sawProxyMetric {
		t.Fatalf("expected trecta_requests_total in remote inspector snapshot, got %+v", snap.Samples)
	}

	src.pollLogs(ctx)
	if tuiLogBuf.Len() != 1 {
		t.Fatalf("expected 1 bridged log record, got %d", tuiLogBuf.Len())
	}

	// Polling again with no new logs must not duplicate, while a new record arrives incrementally.
	src.pollLogs(ctx)
	if tuiLogBuf.Len() != 1 {
		t.Fatalf("expected deduplicated 1 log record, got %d", tuiLogBuf.Len())
	}

	daemonLogBuf.Record(fgui.LogRecord{
		Time:    time.Now(),
		Level:   slog.LevelWarn,
		Module:  "router",
		Message: "second remote log",
	})
	src.pollLogs(ctx)
	gotLogs := tuiLogBuf.Snapshot()
	if len(gotLogs) != 2 || gotLogs[1].Message != "second remote log" || gotLogs[0].Module != "trecta" {
		t.Fatalf("unexpected bridged logs: %+v", gotLogs)
	}
}
