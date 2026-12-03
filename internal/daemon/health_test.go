package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/health"
	"github.com/baibeicha/trectacore"
)

func TestDaemonHealthStatusAndRegisterChecks(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	web.Enable()
	health.Enable()

	cfg := trectacore.DefaultConfig()
	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(Options{
			ListenAddr:     "127.0.0.1:0",
			ListenOverride: true,
			Config:         cfg,
		}),
		flecta.Of(New),
		flecta.Of(func(d *Daemon, r *health.Registry) *struct{} {
			d.RegisterHealthChecks(r)
			return &struct{}{}
		}),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() { _ = app.Close(context.Background()) }()

	d, err := app.Container().Resolve[*Daemon]()
	if err != nil {
		t.Fatalf("Resolve Daemon: %v", err)
	}
	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("Resolve web.Server: %v", err)
	}
	hReg, err := app.Container().Resolve[*health.Registry]()
	if err != nil {
		t.Fatalf("Resolve health.Registry: %v", err)
	}

	results := hReg.Results(ctx)
	if len(results) != 4 {
		t.Fatalf("expected 4 health checks, got %d: %+v", len(results), results)
	}
	for _, r := range results {
		if r.Err != nil {
			t.Fatalf("check %q unexpectedly failed: %v", r.Name, r.Err)
		}
	}

	// Simulate failed SysProxy and TUN errors and verify /api/v1/health & /readyz surface them cleanly.
	d.mu.Lock()
	d.cfg.SysProxy.Enabled = true
	d.lastSysProxyErr = "gnome schema not writable"
	d.cfg.TUN.Enabled = true
	d.lastTUNErr = "permission denied on /dev/net/tun"
	d.mu.Unlock()

	resp, err := http.Get("http://" + srv.Addr() + "/api/v1/health")
	if err != nil {
		t.Fatalf("GET /api/v1/health: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/health status = %d", resp.StatusCode)
	}

	var status BackendHealthStatus
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		t.Fatalf("unmarshal health json: %v", err)
	}
	if status.Healthy {
		t.Fatalf("expected Healthy=false when SysProxy and TUN failed, got %+v", status)
	}
	if status.SysProxyError != "gnome schema not writable" || status.TUNError != "permission denied on /dev/net/tun" {
		t.Fatalf("unexpected error fields in health payload: %+v", status)
	}

	readyResp, err := http.Get("http://" + srv.Addr() + "/readyz")
	if err != nil {
		t.Fatalf("GET /readyz: %v", err)
	}
	_ = readyResp.Body.Close()
	if readyResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GET /readyz when degraded = %d, want 503", readyResp.StatusCode)
	}

	if err := d.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := hReg.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "shutting down") {
		t.Fatalf("expected shutting down failure after Shutdown, got %v", err)
	}
}
