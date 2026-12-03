package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/trecta/internal/autostart"
	"github.com/baibeicha/trectacore"
)

type fakeAutostartBackend struct {
	mu      sync.Mutex
	enabled bool
	opts    autostart.Options
}

func (f *fakeAutostartBackend) Enable(opts autostart.Options) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enabled = true
	f.opts = opts
	return nil
}

func (f *fakeAutostartBackend) Disable() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enabled = false
	return nil
}

func (f *fakeAutostartBackend) Status() (autostart.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return autostart.Status{
		Enabled: f.enabled,
		Backend: "windows-run",
		Target:  `HKCU\...\Run\trecta`,
		Command: autostart.FormatWindowsRunCommand(f.opts),
	}, nil
}

func TestDaemonAutostartEndpointAndSnapshot(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	web.Enable()
	fake := &fakeAutostartBackend{}
	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(Options{
			ListenAddr:       "127.0.0.1:0",
			ListenOverride:   true,
			AdminAddr:        "127.0.0.1:9944",
			Config:           trectacore.DefaultConfig(),
			AutostartManager: autostart.NewManagerWithBackend(fake),
		}),
		flecta.Of(New),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() { _ = app.Close(context.Background()) }()

	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("Resolve web.Server: %v", err)
	}

	base := "http://" + srv.Addr()
	resp, err := http.Post(base+"/api/v1/autostart", "application/json", bytes.NewBufferString(`{"enabled":true}`))
	if err != nil {
		t.Fatalf("POST /api/v1/autostart true: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/autostart status = %d", resp.StatusCode)
	}
	var snap SettingsSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !snap.AutostartEnabled || snap.AutostartBackend != "windows-run" {
		t.Fatalf("expected enabled autostart snapshot, got %+v", snap)
	}
	fake.mu.Lock()
	adminOpt := fake.opts.AdminAddr
	fake.mu.Unlock()
	if adminOpt != "127.0.0.1:9944" {
		t.Fatalf("expected AdminAddr forwarded to autostart options, got %q", adminOpt)
	}

	sResp, err := http.Get(base + "/api/v1/settings")
	if err != nil {
		t.Fatalf("GET /api/v1/settings: %v", err)
	}
	defer sResp.Body.Close()
	var sSnap SettingsSnapshot
	_ = json.NewDecoder(sResp.Body).Decode(&sSnap)
	if !sSnap.AutostartEnabled || !strings.Contains(sSnap.AutostartTarget, "Run") {
		t.Fatalf("settings snapshot missing autostart info: %+v", sSnap)
	}

	respOff, err := http.Post(base+"/api/v1/autostart", "application/json", bytes.NewBufferString(`{"enabled":false}`))
	if err != nil {
		t.Fatalf("POST /api/v1/autostart false: %v", err)
	}
	defer respOff.Body.Close()
	var offSnap SettingsSnapshot
	_ = json.NewDecoder(respOff.Body).Decode(&offSnap)
	if offSnap.AutostartEnabled {
		t.Fatalf("expected autostart disabled, got %+v", offSnap)
	}
}
