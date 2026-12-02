package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/events"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trecta/internal/sub"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/pipeline"
	"github.com/baibeicha/trectacore/process"
	"github.com/baibeicha/trectacore/router"
)

func TestDaemonFlectaLifecycleAndControlAPI(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "pong")
	}))
	defer target.Close()

	cfg := trectacore.DefaultConfig()
	cfg.SSRF.AllowCIDRs = []string{"127.0.0.1/32"}

	web.Enable()
	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(Options{
			ListenAddr: "127.0.0.1:0",
			Config:     cfg,
		}),
		flecta.Of(New),
	)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() {
		_ = app.Close(context.Background())
	}()

	d, err := app.Container().Resolve[*Daemon]()
	if err != nil {
		t.Fatalf("Resolve Daemon: %v", err)
	}
	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("Resolve web.Server: %v", err)
	}
	bus, err := app.Container().Resolve[*events.Bus]()
	if err != nil {
		t.Fatalf("Resolve events.Bus: %v", err)
	}

	var received atomic.Int64
	if _, err := bus.Subscribe(func(_ context.Context, ev pipeline.TrafficEvent) error {
		if ev.StatusCode == http.StatusOK {
			received.Add(1)
		}
		return nil
	}); err != nil {
		t.Fatalf("bus.Subscribe: %v", err)
	}

	proxyURL, _ := url.Parse("http://profile~dev@" + d.Addr())
	proxyClient := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
	}
	resp, err := proxyClient.Get(target.URL)
	if err != nil {
		t.Fatalf("proxied request failed: %v", err)
	}
	_ = resp.Body.Close()

	// Verify Control API reports the proxied request.
	apiResp, err := http.Get("http://" + srv.Addr() + "/api/v1/status")
	if err != nil {
		t.Fatalf("Control API status failed: %v", err)
	}
	defer apiResp.Body.Close()
	if apiResp.StatusCode != http.StatusOK {
		t.Fatalf("unexpected Control API status: %d", apiResp.StatusCode)
	}

	var snap trectacore.StatsSnapshot
	if err := json.NewDecoder(apiResp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snap.TotalRequests != 1 {
		t.Fatalf("expected TotalRequests=1, got %+v", snap)
	}

	deadline := time.Now().Add(time.Second)
	for received.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if received.Load() == 0 {
		t.Fatal("expected TrafficEvent to be bridged into flecta/events bus")
	}

	// Verify GET /api/v1/routes returns SSRF and outbound settings.
	routesResp, err := http.Get("http://" + srv.Addr() + "/api/v1/routes")
	if err != nil {
		t.Fatalf("GET /api/v1/routes failed: %v", err)
	}
	defer routesResp.Body.Close()
	if routesResp.StatusCode != http.StatusOK {
		t.Fatalf("unexpected /api/v1/routes status: %d", routesResp.StatusCode)
	}
	var routesSnap RoutesSnapshot
	if err := json.NewDecoder(routesResp.Body).Decode(&routesSnap); err != nil {
		t.Fatalf("decode routes snapshot: %v", err)
	}
	if routesSnap.DefaultOutbound != "direct" || len(routesSnap.SSRF.AllowCIDRs) != 1 {
		t.Fatalf("unexpected routes snapshot: %+v", routesSnap)
	}

	// Verify GET /api/v1/connections returns serialized TrafficEvents (including time.Duration).
	connResp, err := http.Get("http://" + srv.Addr() + "/api/v1/connections?limit=10")
	if err != nil {
		t.Fatalf("GET /api/v1/connections failed: %v", err)
	}
	defer connResp.Body.Close()
	if connResp.StatusCode != http.StatusOK {
		t.Fatalf("unexpected /api/v1/connections status: %d", connResp.StatusCode)
	}
	var connSnap struct {
		Count  int                     `json:"count"`
		Events []pipeline.TrafficEvent `json:"events"`
	}
	if err := json.NewDecoder(connResp.Body).Decode(&connSnap); err != nil {
		t.Fatalf("decode /api/v1/connections: %v", err)
	}
	if connSnap.Count < 1 || len(connSnap.Events) < 1 {
		t.Fatalf("expected >=1 traffic event in /api/v1/connections, got %+v", connSnap)
	}

	// Verify ReloadConfig and POST /api/v1/reload with time.Duration pool fields.
	nextCfg := trectacore.DefaultConfig()
	nextCfg.SSRF.AllowCIDRs = []string{"127.0.0.1/32"}
	nextCfg.Outbounds = append(nextCfg.Outbounds, trectacore.OutboundConfig{
		Name: "fast-pool",
		Type: "pool",
		Pool: &trectacore.PoolConfig{
			Strategy:      "round-robin",
			FailThreshold: 2,
			Cooldown:      5 * time.Second,
			Members:       []string{"direct"},
		},
	})
	nextCfg.Routes = []trectacore.RouteConfig{
		{
			Match:    trectacore.MatchRule{DomainSuffix: []string{".example.com"}},
			Outbound: "fast-pool",
		},
	}
	payload, err := json.Marshal(nextCfg)
	if err != nil {
		t.Fatalf("marshal nextCfg: %v", err)
	}
	reloadResp, err := http.Post("http://"+srv.Addr()+"/api/v1/reload", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("POST /api/v1/reload failed: %v", err)
	}
	defer reloadResp.Body.Close()
	if reloadResp.StatusCode != http.StatusOK {
		t.Fatalf("unexpected /api/v1/reload status: %d", reloadResp.StatusCode)
	}
	if d.Snapshot().ReloadCount != 1 {
		t.Fatalf("expected ReloadCount=1, got %d", d.Snapshot().ReloadCount)
	}
	routesAfter, err := http.Get("http://" + srv.Addr() + "/api/v1/routes")
	if err != nil {
		t.Fatalf("GET /api/v1/routes after reload failed: %v", err)
	}
	defer routesAfter.Body.Close()
	if routesAfter.StatusCode != http.StatusOK {
		t.Fatalf("unexpected /api/v1/routes status after pool reload: %d", routesAfter.StatusCode)
	}
	if got := d.RoutesInfo(); len(got.Routes) != 1 {
		t.Fatalf("expected 1 route after reload, got %+v", got.Routes)
	}
}

func TestCollectTUNExcludeCIDRs(t *testing.T) {
	cfg := trectacore.DefaultConfig()
	cfg.TUN.ExcludeCIDRs = []string{"203.0.113.10/32"}
	cfg.Outbounds = append(cfg.Outbounds, trectacore.OutboundConfig{
		Name: "edge-http",
		Type: "http",
		Addr: "80.96.119.224:3128",
	})
	cfg.DNS.DefaultUpstreams = []string{"udp://1.1.1.1:53", "udp://127.0.0.1:5353"}

	got := collectTUNExcludeCIDRs(context.Background(), cfg)
	wantPresent := map[string]bool{
		"203.0.113.10/32":  false,
		"80.96.119.224/32": false,
		"1.1.1.1/32":       false,
	}
	for _, c := range got {
		if _, ok := wantPresent[c]; ok {
			wantPresent[c] = true
		}
		if c == "127.0.0.1/32" {
			t.Fatalf("loopback must not be added automatically to ExcludeCIDRs: %v", got)
		}
	}
	for cidr, seen := range wantPresent {
		if !seen {
			t.Fatalf("missing expected excluded CIDR %s in %v", cidr, got)
		}
	}
}

func TestDaemonSettingsAPIAndSave(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "trecta.yaml")
	if err := os.WriteFile(cfgPath, []byte(`trecta:
  default_outbound: direct
  outbounds:
    - name: direct
      type: direct
    - name: blocked
      type: block
`), 0o600); err != nil {
		t.Fatalf("write trecta.yaml: %v", err)
	}

	cfg := trectacore.DefaultConfig()
	cfg.Listeners = []trectacore.ListenerConfig{{Name: "proxy", Type: "mixed", Listen: "127.0.0.1:0"}}
	cfg.Outbounds = append(cfg.Outbounds, trectacore.OutboundConfig{Name: "blocked", Type: "block"})

	web.Enable()
	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(Options{
			ListenAddr: "127.0.0.1:0",
			ConfigPath: cfgPath,
			Config:     cfg,
		}),
		flecta.Of(New),
	)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() {
		_ = app.Close(context.Background())
	}()

	d, err := app.Container().Resolve[*Daemon]()
	if err != nil {
		t.Fatalf("Resolve Daemon: %v", err)
	}
	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("Resolve web.Server: %v", err)
	}

	baseURL := "http://" + srv.Addr()

	resp, err := http.Get(baseURL + "/api/v1/settings")
	if err != nil {
		t.Fatalf("GET /api/v1/settings: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/settings status = %d", resp.StatusCode)
	}
	var snap SettingsSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode /api/v1/settings: %v", err)
	}
	if snap.DefaultOutbound != "direct" || snap.MITM.Enabled || snap.ChaosDisabled {
		t.Fatalf("unexpected initial settings snapshot: %+v", snap)
	}

	snap.DefaultOutbound = "blocked"
	snap.ChaosDisabled = true
	snap.MITM.Enabled = true
	snap.MITM.CertPath = filepath.Join(dir, "ca.crt")
	snap.MITM.KeyPath = filepath.Join(dir, "ca.key")
	snap.VCR = trectacore.VCRConfig{
		Mode:   "replay",
		DBPath: filepath.Join(dir, "vcr.sqlite"),
	}
	snap.DNS.DefaultUpstreams = []string{"udp://1.1.1.1:53"}
	snap.DNS.DoHUseGET = true
	snap.SysProxy.Bypass = []string{"localhost", "10.*"}
	snap.Listeners = nil // Keep existing ephemeral test listener bound cleanly.

	body, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal settings update: %v", err)
	}
	postResp, err := http.Post(baseURL+"/api/v1/settings", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /api/v1/settings: %v", err)
	}
	defer postResp.Body.Close()
	if postResp.StatusCode != http.StatusOK {
		rawErr, _ := io.ReadAll(postResp.Body)
		t.Fatalf("POST /api/v1/settings status = %d: %s", postResp.StatusCode, string(rawErr))
	}

	after := d.SettingsInfo()
	if after.DefaultOutbound != "blocked" || !after.MITM.Enabled || !after.ChaosDisabled || after.VCR.Mode != "replay" || !after.DNS.DoHUseGET {
		t.Fatalf("expected live settings updated, got %+v", after)
	}

	saveResp, err := http.Post(baseURL+"/api/v1/settings/save", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("POST /api/v1/settings/save: %v", err)
	}
	defer saveResp.Body.Close()
	if saveResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/settings/save status = %d", saveResp.StatusCode)
	}

	ovBytes, err := os.ReadFile(filepath.Join(dir, "trecta.routes.json"))
	if err != nil {
		t.Fatalf("expected override file written alongside temp config: %v", err)
	}
	ovText := string(ovBytes)
	if !strings.Contains(ovText, `"blocked"`) || !strings.Contains(ovText, `"replay"`) {
		t.Fatalf("expected persisted settings in override json, got:\n%s", ovText)
	}
	if d.ConfigVersion() < 1 {
		t.Fatalf("expected ConfigVersion incremented after live settings update, got %d", d.ConfigVersion())
	}
}

func TestDaemonShareEndpointsAndTUNExcludeEndpoint(t *testing.T) {
	cfg := trectacore.DefaultConfig()
	cfg.Outbounds = append(cfg.Outbounds, trectacore.OutboundConfig{
		Name:       "wg-edge",
		Type:       "wireguard",
		Endpoint:   "198.51.100.42:51820",
		PrivateKey: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
		PublicKey:  "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=",
		LocalIPs:   []string{"10.0.0.2/32"},
	})
	cidrs := collectTUNExcludeCIDRs(context.Background(), cfg)
	foundEndpoint := false
	for _, c := range cidrs {
		if c == "198.51.100.42/32" {
			foundEndpoint = true
			break
		}
	}
	if !foundEndpoint {
		t.Fatalf("expected WireGuard Endpoint 198.51.100.42/32 in TUN exclude CIDRs, got %v", cidrs)
	}

	web.Enable()
	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(Options{
			ListenAddr: "127.0.0.1:0",
			Config:     cfg,
		}),
		flecta.Of(New),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() {
		_ = app.Close(context.Background())
	}()

	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("Resolve web.Server: %v", err)
	}
	baseURL := "http://" + srv.Addr()

	pacResp, err := http.Get(baseURL + "/proxy.pac?host=192.168.1.50")
	if err != nil {
		t.Fatalf("GET /proxy.pac: %v", err)
	}
	defer pacResp.Body.Close()
	pacBody, _ := io.ReadAll(pacResp.Body)
	if pacResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /proxy.pac status = %d: %s", pacResp.StatusCode, string(pacBody))
	}
	if ct := pacResp.Header.Get("Content-Type"); !strings.Contains(ct, "x-ns-proxy-autoconfig") {
		t.Fatalf("unexpected PAC Content-Type: %q", ct)
	}
	if !strings.Contains(string(pacBody), "FindProxyForURL") || !strings.Contains(string(pacBody), "192.168.1.50") {
		t.Fatalf("unexpected PAC script:\n%s", string(pacBody))
	}

	shareResp, err := http.Get(baseURL + "/api/v1/share?host=192.168.1.50")
	if err != nil {
		t.Fatalf("GET /api/v1/share: %v", err)
	}
	defer shareResp.Body.Close()
	if shareResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/share status = %d", shareResp.StatusCode)
	}
	shareBody, _ := io.ReadAll(shareResp.Body)
	if !strings.Contains(string(shareBody), `"host":"192.168.1.50"`) || !strings.Contains(string(shareBody), `"pac_url":"`) {
		t.Fatalf("unexpected /api/v1/share JSON:\n%s", string(shareBody))
	}
}

func TestDaemonProbeBenchmarkAndSubscriptions(t *testing.T) {
	probeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/generate_204":
			w.WriteHeader(http.StatusNoContent)
		case "/geo":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"success","country":"Germany","countryCode":"DE","query":"203.0.113.55","isp":"TestISP"}`)
		case "/sub":
			lines := "socks5://198.51.100.10:1080#de-socks\n" +
				"http://198.51.100.11:8080#nl-http\n"
			_, _ = io.WriteString(w, base64.StdEncoding.EncodeToString([]byte(lines)))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer probeSrv.Close()

	cfg := trectacore.DefaultConfig()
	cfg.Listeners = []trectacore.ListenerConfig{{Name: "proxy", Type: "mixed", Listen: "127.0.0.1:0"}}
	cfg.SSRF.AllowCIDRs = []string{"127.0.0.1/32"}
	cfg.LatencyTest = trectacore.LatencyConfig{
		URL:      probeSrv.URL + "/generate_204",
		GeoURL:   probeSrv.URL + "/geo",
		Interval: 30 * time.Second,
		Timeout:  3 * time.Second,
	}

	web.Enable()
	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(Options{
			ListenAddr: "127.0.0.1:0",
			Config:     cfg,
		}),
		flecta.Of(New),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() {
		_ = app.Close(context.Background())
	}()

	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("Resolve web.Server: %v", err)
	}
	baseURL := "http://" + srv.Addr()

	// 1. Trigger active probe (RTT + Geo/IP).
	prResp, err := http.Post(baseURL+"/api/v1/probe", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /api/v1/probe: %v", err)
	}
	defer prResp.Body.Close()
	if prResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(prResp.Body)
		t.Fatalf("POST /api/v1/probe status=%d: %s", prResp.StatusCode, string(raw))
	}
	var ov ProbeOverview
	if err := json.NewDecoder(prResp.Body).Decode(&ov); err != nil {
		t.Fatalf("decode /api/v1/probe: %v", err)
	}
	if !ov.Current.OK || ov.Current.LatencyMS < 1 || ov.Current.ExitIP != "203.0.113.55" || ov.Current.CountryCode != "DE" {
		t.Fatalf("unexpected probe result: %+v", ov.Current)
	}

	// 2. Benchmark all outbounds.
	bmResp, err := http.Post(baseURL+"/api/v1/outbounds/test", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /api/v1/outbounds/test: %v", err)
	}
	defer bmResp.Body.Close()
	var bm []trectacore.ProbeResult
	if err := json.NewDecoder(bmResp.Body).Decode(&bm); err != nil {
		t.Fatalf("decode benchmark: %v", err)
	}
	if len(bm) == 0 || !bm[0].OK {
		t.Fatalf("expected OK benchmark results, got %+v", bm)
	}

	// 3. Configure and update subscription feed via /api/v1/subscriptions?update=1.
	subs := []trectacore.SubscriptionConfig{{
		Name:           "corp",
		URL:            probeSrv.URL + "/sub",
		Enabled:        true,
		UpdateInterval: time.Hour,
	}}
	subBody, _ := json.Marshal(subs)
	subResp, err := http.Post(baseURL+"/api/v1/subscriptions?update=1", "application/json", bytes.NewReader(subBody))
	if err != nil {
		t.Fatalf("POST /api/v1/subscriptions: %v", err)
	}
	defer subResp.Body.Close()
	if subResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(subResp.Body)
		t.Fatalf("POST /api/v1/subscriptions status=%d: %s", subResp.StatusCode, string(raw))
	}
	var statuses []sub.Status
	if err := json.NewDecoder(subResp.Body).Decode(&statuses); err != nil {
		t.Fatalf("decode subscriptions response: %v", err)
	}
	if len(statuses) != 1 || statuses[0].NodeCount != 2 || statuses[0].LastError != "" {
		t.Fatalf("unexpected subscription status: %+v", statuses)
	}

	// Verify imported outbounds appear in GET /api/v1/routes.
	rtResp, err := http.Get(baseURL + "/api/v1/routes")
	if err != nil {
		t.Fatalf("GET /api/v1/routes: %v", err)
	}
	defer rtResp.Body.Close()
	var rSnap RoutesSnapshot
	if err := json.NewDecoder(rtResp.Body).Decode(&rSnap); err != nil {
		t.Fatalf("decode routes snapshot: %v", err)
	}
	if len(rSnap.Outbounds) < 3 {
		t.Fatalf("expected merged subscription outbounds in routes snapshot, got %+v", rSnap.Outbounds)
	}
}

func TestDaemonPhase3ControlPlane(t *testing.T) {
	probeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/generate_204":
			w.WriteHeader(http.StatusNoContent)
		case "/geo":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"success","country":"Germany","countryCode":"DE","query":"203.0.113.55","isp":"TestISP"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer probeSrv.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "trecta.yaml")
	if err := os.WriteFile(cfgPath, []byte(`trecta:
  mode: rule
  default_outbound: auto-group
  outbounds:
    - name: direct
      type: direct
    - name: blocked
      type: block
    - name: auto-group
      type: pool
      pool:
        strategy: select
        selected: direct
        members:
          - direct
          - blocked
`), 0o600); err != nil {
		t.Fatalf("write trecta.yaml: %v", err)
	}

	cfg := trectacore.DefaultConfig()
	cfg.Mode = trectacore.ModeRule
	cfg.Listeners = []trectacore.ListenerConfig{{Name: "proxy", Type: "mixed", Listen: "127.0.0.1:0"}}
	cfg.SSRF.AllowCIDRs = []string{"127.0.0.1/32"}
	cfg.LatencyTest = trectacore.LatencyConfig{
		URL:     probeSrv.URL + "/generate_204",
		GeoURL:  probeSrv.URL + "/geo",
		Timeout: 3 * time.Second,
	}
	cfg.Outbounds = append(cfg.Outbounds,
		trectacore.OutboundConfig{Name: "blocked", Type: "block"},
		trectacore.OutboundConfig{
			Name: "auto-group",
			Type: "pool",
			Pool: &trectacore.PoolConfig{
				Strategy: "select",
				Selected: "direct",
				Members:  []string{"direct", "blocked"},
			},
		},
	)
	cfg.DefaultOutbound = "auto-group"
	cfg.Routes = []trectacore.RouteConfig{
		{
			Match:    trectacore.MatchRule{DomainSuffix: []string{".blocked.test"}},
			Outbound: "blocked",
		},
	}

	web.Enable()
	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(Options{
			ListenAddr: "127.0.0.1:0",
			ConfigPath: cfgPath,
			Config:     cfg,
		}),
		flecta.Of(New),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() {
		_ = app.Close(context.Background())
	}()

	d, err := app.Container().Resolve[*Daemon]()
	if err != nil {
		t.Fatalf("Resolve Daemon: %v", err)
	}
	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("Resolve web.Server: %v", err)
	}
	baseURL := "http://" + srv.Addr()

	// 1. GET /api/v1/mode and PUT /api/v1/mode + persistence
	modeResp, err := http.Get(baseURL + "/api/v1/mode")
	if err != nil {
		t.Fatalf("GET /api/v1/mode: %v", err)
	}
	defer modeResp.Body.Close()
	if modeResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/mode status = %d", modeResp.StatusCode)
	}
	var modeBody map[string]string
	if err := json.NewDecoder(modeResp.Body).Decode(&modeBody); err != nil {
		t.Fatalf("decode mode: %v", err)
	}
	if modeBody["mode"] != trectacore.ModeRule {
		t.Fatalf("expected mode=rule, got %v", modeBody)
	}

	putModeReq, _ := http.NewRequest(http.MethodPut, baseURL+"/api/v1/mode", strings.NewReader(`{"mode":"global"}`))
	putModeReq.Header.Set("Content-Type", "application/json")
	putModeResp, err := http.DefaultClient.Do(putModeReq)
	if err != nil {
		t.Fatalf("PUT /api/v1/mode: %v", err)
	}
	defer putModeResp.Body.Close()
	if putModeResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(putModeResp.Body)
		t.Fatalf("PUT /api/v1/mode status = %d: %s", putModeResp.StatusCode, string(raw))
	}
	if got := d.SettingsInfo().Mode; got != trectacore.ModeGlobal {
		t.Fatalf("expected SettingsInfo().Mode=global, got %q", got)
	}
	if got := d.RoutesInfo().Mode; got != trectacore.ModeGlobal {
		t.Fatalf("expected RoutesInfo().Mode=global, got %q", got)
	}

	// 2. PUT /api/v1/diagram + persistence (and ensure it doesn't clobber mode)
	putDiagReq, _ := http.NewRequest(http.MethodPut, baseURL+"/api/v1/diagram", strings.NewReader(`{"auto-group":{"x":12,"y":34}}`))
	putDiagReq.Header.Set("Content-Type", "application/json")
	putDiagResp, err := http.DefaultClient.Do(putDiagReq)
	if err != nil {
		t.Fatalf("PUT /api/v1/diagram: %v", err)
	}
	defer putDiagResp.Body.Close()
	if putDiagResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(putDiagResp.Body)
		t.Fatalf("PUT /api/v1/diagram status = %d: %s", putDiagResp.StatusCode, string(raw))
	}
	if pos, ok := d.RoutesInfo().Diagram["auto-group"]; !ok || pos.X != 12 || pos.Y != 34 {
		t.Fatalf("expected diagram node auto-group at (12,34), got %+v", d.RoutesInfo().Diagram)
	}
	loadedDiag := config.LoadDiagramLayout(cfgPath)
	if pos, ok := loadedDiag["auto-group"]; !ok || pos.X != 12 || pos.Y != 34 {
		t.Fatalf("expected persisted diagram layout (12,34), got %+v", loadedDiag)
	}

	// 3. POST /api/v1/groups/{name}/select + persistence
	selResp, err := http.Post(baseURL+"/api/v1/groups/auto-group/select", "application/json", strings.NewReader(`{"selected":"blocked"}`))
	if err != nil {
		t.Fatalf("POST /api/v1/groups/auto-group/select: %v", err)
	}
	defer selResp.Body.Close()
	if selResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(selResp.Body)
		t.Fatalf("POST /api/v1/groups/auto-group/select status = %d: %s", selResp.StatusCode, string(raw))
	}
	gs := d.RoutesInfo().GroupStatuses
	if st, ok := gs["auto-group"]; !ok || st.Selected != "blocked" {
		t.Fatalf("expected auto-group selected=blocked, got %+v", gs)
	}

	ovBytes, err := os.ReadFile(config.OverridePath(cfgPath))
	if err != nil {
		t.Fatalf("read override file: %v", err)
	}
	ovText := string(ovBytes)
	if !strings.Contains(ovText, `"mode": "global"`) && !strings.Contains(ovText, `"mode":"global"`) {
		t.Fatalf("expected persisted mode global in override:\n%s", ovText)
	}
	if !strings.Contains(ovText, `"selected": "blocked"`) && !strings.Contains(ovText, `"selected":"blocked"`) {
		t.Fatalf("expected persisted selected blocked in override:\n%s", ovText)
	}
	if !strings.Contains(ovText, `"auto-group"`) {
		t.Fatalf("expected persisted diagram in override:\n%s", ovText)
	}

	// Switch back to rule mode for ExplainRoute test.
	if err := d.SetMode(trectacore.ModeRule); err != nil {
		t.Fatalf("SetMode(rule): %v", err)
	}

	// 4. POST /api/v1/routes/explain
	expInput, _ := json.Marshal(router.Input{
		Host:     "foo.blocked.test",
		Port:     443,
		Protocol: "https",
		Network:  "tcp",
	})
	expResp, err := http.Post(baseURL+"/api/v1/routes/explain", "application/json", bytes.NewReader(expInput))
	if err != nil {
		t.Fatalf("POST /api/v1/routes/explain: %v", err)
	}
	defer expResp.Body.Close()
	if expResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(expResp.Body)
		t.Fatalf("POST /api/v1/routes/explain status = %d: %s", expResp.StatusCode, string(raw))
	}
	var exp trectacore.RouteExplanation
	if err := json.NewDecoder(expResp.Body).Decode(&exp); err != nil {
		t.Fatalf("decode explain: %v", err)
	}
	if exp.TargetOutbound != "blocked" || exp.MatchedRuleIndex != 0 {
		t.Fatalf("expected target=blocked matched_rule_index=0, got %+v", exp)
	}

	// 5. POST /api/v1/groups/{name}/test
	testResp, err := http.Post(baseURL+"/api/v1/groups/auto-group/test", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /api/v1/groups/auto-group/test: %v", err)
	}
	defer testResp.Body.Close()
	if testResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(testResp.Body)
		t.Fatalf("POST /api/v1/groups/auto-group/test status = %d: %s", testResp.StatusCode, string(raw))
	}
	var bench trectacore.GroupBenchmarkResult
	if err := json.NewDecoder(testResp.Body).Decode(&bench); err != nil {
		t.Fatalf("decode group test: %v", err)
	}
	if bench.Group != "auto-group" || len(bench.Results) == 0 {
		t.Fatalf("unexpected group benchmark result: %+v", bench)
	}

	// 6. POST /api/v1/probe/leak
	leakResp, err := http.Post(baseURL+"/api/v1/probe/leak", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("POST /api/v1/probe/leak: %v", err)
	}
	defer leakResp.Body.Close()
	if leakResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(leakResp.Body)
		t.Fatalf("POST /api/v1/probe/leak status = %d: %s", leakResp.StatusCode, string(raw))
	}
	var leak trectacore.LeakCheckResult
	if err := json.NewDecoder(leakResp.Body).Decode(&leak); err != nil {
		t.Fatalf("decode leak check: %v", err)
	}
	if leak.CheckedAt.IsZero() {
		t.Fatalf("expected non-zero CheckedAt in leak check: %+v", leak)
	}

	// 7. GET /api/v1/processes
	procResp, err := http.Get(baseURL + "/api/v1/processes")
	if err != nil {
		t.Fatalf("GET /api/v1/processes: %v", err)
	}
	defer procResp.Body.Close()
	if procResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(procResp.Body)
		t.Fatalf("GET /api/v1/processes status = %d: %s", procResp.StatusCode, string(raw))
	}
	var procs []process.Info
	if err := json.NewDecoder(procResp.Body).Decode(&procs); err != nil {
		t.Fatalf("decode processes: %v", err)
	}
	if len(procs) == 0 {
		t.Fatalf("expected at least 1 running process, got 0")
	}
}
