package tui

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/di"
	fgui "github.com/baibeicha/flecta/goatui"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/health"
	"github.com/baibeicha/flecta/web/metrics"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/testkit"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trectacore"
)

func TestRemoteBackendHealthcheckTransitionsInInspector(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	// Backend app (`trecta serve`) в изолированном контейнере web.Module.
	cfg := trectacore.DefaultConfig()
	backendApp := flecta.New(
		web.Module(),
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(daemon.Options{
			ListenAddr:     "127.0.0.1:0",
			ListenOverride: true,
			Config:         cfg,
		}),
		flecta.Of(daemon.New),
	)
	if err := backendApp.Build(context.Background()); err != nil {
		t.Fatalf("backendApp.Build: %v", err)
	}
	defer func() { _ = backendApp.Close(context.Background()) }()

	srv, err := di.Resolve[*web.Server](backendApp.Container())
	if err != nil {
		t.Fatalf("resolve backend web.Server: %v", err)
	}

	// Standalone `trecta tui` подключается по HTTP к Control API отдельного бэкенда.
	src := NewRemoteSource("http://" + srv.Addr())
	mock, w := newScreenWatcher(126, 34)

	health.Enable()
	metrics.Enable()
	fgui.Enable(fgui.WithProgramOptions(tea.WithDriver(mock)))
	fgui.EnableInspector(fgui.WithInspectorInterval(30 * time.Millisecond))

	app := flecta.New(
		flecta.Set("flecta.goatui.title", "trecta"),
		flecta.Set("flecta.goatui.mode", fgui.ModeApp),
		flecta.Value[DataSource](src),
		flecta.Of(NewBackendHealthRegistrar),
		flecta.Of(NewDashboard),
	)

	errCh := make(chan error, 1)
	go func() {
		errCh <- fgui.Run(app)
	}()

	w.waitText(t, errCh, "Inspector")
	// Переключаемся на вкладку Inspector (5-я вкладка: Traffic, Routes, Settings, Share, Inspector).
	mock.SendRune('5')
	eventuallyScreen(t, w, errCh, func(h *testkit.ScreenHarness) bool {
		return h.Contains("HEALTH: 4/4 OK") &&
			h.Contains("trecta") &&
			h.Contains("listeners") &&
			h.Contains("sysproxy") &&
			h.Contains("tun")
	}, "remote backend healthy in Inspector")

	// Останавливаем отдельный backend-процесс при открытом TUI.
	_ = backendApp.Close(context.Background())

	// По истечении короткого TTL-кэша Inspector сразу показывает падение backend.
	eventuallyScreen(t, w, errCh, func(h *testkit.ScreenHarness) bool {
		return h.Contains("DEGRADED") &&
			h.Contains("[FAIL]") &&
			h.Contains("backend")
	}, "remote backend offline detected as DEGRADED in Inspector")

	host, err := app.Container().Resolve[*fgui.Host]()
	if err == nil && host != nil {
		host.Quit()
	}
	if runErr := <-errCh; runErr != nil && runErr != http.ErrServerClosed {
		t.Fatalf("fgui.Run: %v", runErr)
	}
}

func eventuallyScreen(t *testing.T, w *screenWatcher, errCh <-chan error, pred func(*testkit.ScreenHarness) bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-errCh:
			t.Fatalf("%s: unexpected Run termination: %v", desc, err)
		default:
		}
		w.feed()
		if pred(w.harness) {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	w.feed()
	t.Fatalf("%s timed out;\nscreen:\n%s", desc, w.harness.String())
}
