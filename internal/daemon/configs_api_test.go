package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/trecta/internal/config"
)

func TestConfigsDiscoveryAndHotSwitchAPI(t *testing.T) {
	dir := t.TempDir()
	aPath := filepath.Join(dir, "a.yaml")
	bPath := filepath.Join(dir, "b.yaml")
	brokenPath := filepath.Join(dir, "broken.yaml")

	const aYAML = `trecta:
  version: 1
  mode: rule
  default_outbound: direct
  outbounds:
    - name: direct
      type: direct
    - name: out-a
      type: block
  routes:
    - match:
        domain_suffix:
          - alpha.example.com
      outbound: out-a
`
	const bYAML = `trecta:
  version: 1
  mode: rule
  default_outbound: direct
  outbounds:
    - name: direct
      type: direct
    - name: out-b
      type: block
  routes:
    - match:
        domain_suffix:
          - beta.example.com
      outbound: out-b
`
	const brokenYAML = `trecta:
  version: 1
  mode: [not-a-string
`

	if err := os.WriteFile(aPath, []byte(aYAML), 0o600); err != nil {
		t.Fatalf("write a.yaml: %v", err)
	}
	if err := os.WriteFile(bPath, []byte(bYAML), 0o600); err != nil {
		t.Fatalf("write b.yaml: %v", err)
	}
	if err := os.WriteFile(brokenPath, []byte(brokenYAML), 0o600); err != nil {
		t.Fatalf("write broken.yaml: %v", err)
	}

	cfgA, err := config.Load(aPath)
	if err != nil {
		t.Fatalf("config.Load(a.yaml): %v", err)
	}

	web.Enable()
	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(Options{
			ListenAddr: "127.0.0.1:0",
			ConfigPath: aPath,
			Config:     cfgA,
		}),
		flecta.Of(New),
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
	baseURL := "http://" + srv.Addr()

	// 1. GET /api/v1/configs lists both a.yaml and b.yaml with a.yaml active.
	resp, err := http.Get(baseURL + "/api/v1/configs")
	if err != nil {
		t.Fatalf("GET /api/v1/configs: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/configs status = %d, want 200", resp.StatusCode)
	}
	var listResp struct {
		Active  string               `json:"active"`
		Configs []config.ConfigEntry `json:"configs"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&listResp); err != nil {
		t.Fatalf("decode /api/v1/configs: %v", err)
	}
	if listResp.Active != aPath {
		t.Fatalf("active = %q, want %q", listResp.Active, aPath)
	}
	var foundA, foundB bool
	for _, entry := range listResp.Configs {
		if entry.Name == "a.yaml" {
			foundA = true
			if !entry.Active {
				t.Fatalf("expected a.yaml to be active")
			}
		}
		if entry.Name == "b.yaml" {
			foundB = true
			if entry.Active {
				t.Fatalf("expected b.yaml to be inactive")
			}
		}
	}
	if !foundA || !foundB {
		t.Fatalf("expected both a.yaml and b.yaml in configs, got %+v", listResp.Configs)
	}

	// 2. POST /api/v1/configs/switch to b.yaml updates SettingsSnapshot, routes, and ConfigVersion.
	verBefore := d.ConfigVersion()
	switchResp, err := http.Post(
		baseURL+"/api/v1/configs/switch",
		"application/json",
		bytes.NewReader([]byte(`{"path":"b.yaml"}`)),
	)
	if err != nil {
		t.Fatalf("POST /api/v1/configs/switch: %v", err)
	}
	defer switchResp.Body.Close()
	if switchResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/configs/switch status = %d, want 200", switchResp.StatusCode)
	}
	var snap SettingsSnapshot
	if err := json.NewDecoder(switchResp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode switch response: %v", err)
	}
	if snap.ConfigPath != bPath {
		t.Fatalf("SettingsSnapshot.ConfigPath = %q, want %q", snap.ConfigPath, bPath)
	}
	if d.ConfigVersion() <= verBefore {
		t.Fatalf("expected ConfigVersion to bump (before=%d, after=%d)", verBefore, d.ConfigVersion())
	}

	// Verify GET /api/v1/routes reflects b.yaml outbounds and routes.
	routesResp, err := http.Get(baseURL + "/api/v1/routes")
	if err != nil {
		t.Fatalf("GET /api/v1/routes: %v", err)
	}
	defer routesResp.Body.Close()
	if routesResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/routes status = %d, want 200", routesResp.StatusCode)
	}
	var routes RoutesSnapshot
	if err := json.NewDecoder(routesResp.Body).Decode(&routes); err != nil {
		t.Fatalf("decode /api/v1/routes: %v", err)
	}
	var hasOutB, hasOutA bool
	for _, ob := range routes.Outbounds {
		if ob.Name == "out-b" {
			hasOutB = true
		}
		if ob.Name == "out-a" {
			hasOutA = true
		}
	}
	if !hasOutB || hasOutA {
		t.Fatalf("expected out-b and not out-a after switch, got %+v", routes.Outbounds)
	}
	if len(routes.Routes) != 1 || len(routes.Routes[0].Match.DomainSuffix) != 1 || routes.Routes[0].Match.DomainSuffix[0] != "beta.example.com" {
		t.Fatalf("expected beta.example.com route after switch, got %+v", routes.Routes)
	}

	// 3. POST /api/v1/configs/switch to broken YAML returns 400 and keeps b.yaml active.
	badResp, err := http.Post(
		baseURL+"/api/v1/configs/switch",
		"application/json",
		bytes.NewReader([]byte(`{"path":"broken.yaml"}`)),
	)
	if err != nil {
		t.Fatalf("POST /api/v1/configs/switch (broken): %v", err)
	}
	defer badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST /api/v1/configs/switch (broken) status = %d, want 400", badResp.StatusCode)
	}
	if active, _ := d.ListConfigs(); active != bPath {
		t.Fatalf("expected active config to remain %q, got %q", bPath, active)
	}
}

func TestRemoteURLSwitchAndReloadAPI(t *testing.T) {
	t.Setenv("TRECTA_CACHE_DIR", t.TempDir())
	dir := t.TempDir()
	localPath := filepath.Join(dir, "local.yaml")
	if err := os.WriteFile(localPath, []byte("trecta:\n  version: 1\n  default_outbound: direct\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var remoteRev atomic.Int32
	remoteRev.Store(1)
	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/yaml")
		if remoteRev.Load() == 1 {
			_, _ = w.Write([]byte("trecta:\n  version: 1\n  outbounds:\n    - name: rem-one\n      type: direct\n  default_outbound: rem-one\n"))
		} else {
			_, _ = w.Write([]byte("trecta:\n  version: 1\n  outbounds:\n    - name: rem-two\n      type: direct\n  default_outbound: rem-two\n"))
		}
	}))
	defer remoteSrv.Close()

	cfg, err := config.Load(localPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.SSRF.AllowCIDRs = append(cfg.SSRF.AllowCIDRs, "127.0.0.1/32")
	web.Enable()
	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(Options{
			ListenAddr: "127.0.0.1:0",
			ConfigPath: localPath,
			Config:     cfg,
		}),
		flecta.Of(New),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() { _ = app.Close(context.Background()) }()

	d, err := app.Container().Resolve[*Daemon]()
	if err != nil {
		t.Fatal(err)
	}

	snap, err := d.SwitchConfig(remoteSrv.URL + "/remote.yaml")
	if err != nil {
		t.Fatalf("SwitchConfig remote URL: %v", err)
	}
	if snap.DefaultOutbound != "rem-one" {
		t.Fatalf("expected DefaultOutbound=rem-one, got %q", snap.DefaultOutbound)
	}

	remoteRev.Store(2)
	if err := d.ReloadFromFile(); err != nil {
		t.Fatalf("ReloadFromFile on cached remote URL failed: %v", err)
	}
	if got := d.Config().DefaultOutbound; got != "rem-two" {
		t.Fatalf("expected refreshed DefaultOutbound=rem-two, got %q", got)
	}
}

func TestSwitchConfigPathAndSSRFRejection(t *testing.T) {
	t.Setenv("TRECTA_CACHE_DIR", t.TempDir())
	allowedDir := t.TempDir()
	outsideDir := t.TempDir()

	localPath := filepath.Join(allowedDir, "active.yaml")
	outsidePath := filepath.Join(outsideDir, "secret.yaml")
	if err := os.WriteFile(localPath, []byte("trecta:\n  version: 1\n  default_outbound: direct\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outsidePath, []byte("trecta:\n  version: 1\n  default_outbound: direct\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/yaml")
		_, _ = w.Write([]byte("trecta:\n  version: 1\n  default_outbound: direct\n"))
	}))
	defer remoteSrv.Close()

	cfg, err := config.Load(localPath)
	if err != nil {
		t.Fatal(err)
	}
	web.Enable()
	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(Options{
			ListenAddr: "127.0.0.1:0",
			ConfigPath: localPath,
			Config:     cfg,
		}),
		flecta.Of(New),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() { _ = app.Close(context.Background()) }()

	d, err := app.Container().Resolve[*Daemon]()
	if err != nil {
		t.Fatal(err)
	}

	// 1. Path outside allowed directories must be rejected.
	if _, err := d.SwitchConfig(outsidePath); err == nil {
		t.Fatalf("expected SwitchConfig to reject path outside allowed dirs: %s", outsidePath)
	}
	// 2. Path traversal escaping allowed directory must be rejected.
	relTraversal, err := filepath.Rel(allowedDir, outsidePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SwitchConfig(relTraversal); err == nil {
		t.Fatalf("expected SwitchConfig to reject path traversal %q", relTraversal)
	}
	// 3. Loopback/private/metadata remote URLs must be rejected via SSRF guard.
	for _, blockedURL := range []string{
		remoteSrv.URL + "/remote.yaml",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/config.yaml",
	} {
		if _, err := d.SwitchConfig(blockedURL); err == nil {
			t.Fatalf("expected SwitchConfig to reject SSRF URL %q", blockedURL)
		}
	}
}
