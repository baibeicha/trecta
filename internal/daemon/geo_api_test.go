package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trecta/internal/geomgr"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/router"
)

func TestDaemonGeoStatusUpdateAndPersistence(t *testing.T) {
	geoDir := filepath.Join(t.TempDir(), "geo-cache")
	t.Setenv("TRECTA_GEO_DIR", geoDir)

	var rev atomic.Int32
	rev.Store(1)

	srvGeo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/geoip.dat":
			if rev.Load() == 1 {
				_, _ = w.Write(buildTestGeoIPDat(
					daemonProtoGeoIP{code: "BY", cidrs: []netip.Prefix{netip.MustParsePrefix("178.124.0.0/16")}},
				))
				return
			}
			_, _ = w.Write(buildTestGeoIPDat(
				daemonProtoGeoIP{code: "BY", cidrs: []netip.Prefix{netip.MustParsePrefix("178.124.0.0/16")}},
				daemonProtoGeoIP{code: "JP", cidrs: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}},
			))
		case "/geosite.dat":
			if rev.Load() == 1 {
				_, _ = w.Write(buildTestGeoSiteDat(
					daemonProtoGeoSite{code: "GOOGLE", domains: []string{"google.com"}},
				))
				return
			}
			_, _ = w.Write(buildTestGeoSiteDat(
				daemonProtoGeoSite{code: "GOOGLE", domains: []string{"google.com"}},
				daemonProtoGeoSite{code: "STREAM", domains: []string{"stream.example"}},
			))
		case "/bad.dat":
			_, _ = w.Write([]byte("corrupt-data"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvGeo.Close()

	// Seed pre-existing cache before New() to verify ApplyDefaultGeoPaths picks it up automatically.
	if err := os.MkdirAll(geoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cachedIP := filepath.Join(geoDir, "geoip.dat")
	cachedSite := filepath.Join(geoDir, "geosite.dat")
	if err := os.WriteFile(cachedIP, buildTestGeoIPDat(
		daemonProtoGeoIP{code: "BY", cidrs: []netip.Prefix{netip.MustParsePrefix("178.124.0.0/16")}},
	), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachedSite, buildTestGeoSiteDat(
		daemonProtoGeoSite{code: "GOOGLE", domains: []string{"google.com"}},
	), 0o600); err != nil {
		t.Fatal(err)
	}

	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "trecta.yaml")
	if err := os.WriteFile(cfgPath, []byte(`trecta:
  version: 1
  mode: rule
  default_outbound: direct
  outbounds:
    - name: direct
      type: direct
    - name: proxy-out
      type: block
`), 0o600); err != nil {
		t.Fatal(err)
	}

	falseVal := false
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Geo = trectacore.GeoConfig{
		GeoIPURL:        srvGeo.URL + "/geoip.dat",
		GeoSiteURL:      srvGeo.URL + "/geosite.dat",
		ResolveForGeoIP: &falseVal,
	}
	cfg.Routes = []trectacore.RouteConfig{
		{Match: trectacore.MatchRule{GeoSite: []string{"stream"}}, Outbound: "proxy-out"},
		{Match: trectacore.MatchRule{GeoIP: []string{"jp"}}, Outbound: "proxy-out"},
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
	defer func() { _ = app.Close(context.Background()) }()

	d, err := app.Container().Resolve[*Daemon]()
	if err != nil {
		t.Fatal(err)
	}
	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatal(err)
	}
	baseURL := "http://" + srv.Addr()

	// 1. Auto-picked cached paths appear in RoutesSnapshot, SettingsSnapshot, and GET /api/v1/geo/status.
	routesSnap := d.RoutesInfo()
	if routesSnap.Geo.GeoIPPath != cachedIP || routesSnap.Geo.GeoSitePath != cachedSite {
		t.Fatalf("expected cached geo paths on RoutesSnapshot, got %+v", routesSnap.Geo)
	}
	if routesSnap.GeoStats == nil || routesSnap.GeoStats.GeoIPFormat != "dat" || routesSnap.GeoStats.GeoSiteFormat != "dat" {
		t.Fatalf("expected GeoStats on RoutesSnapshot, got %+v", routesSnap.GeoStats)
	}

	settingsSnap := d.SettingsInfo()
	if settingsSnap.Geo.GeoIPPath != cachedIP || settingsSnap.GeoStats == nil || settingsSnap.GeoStats.GeoIPFormat != "dat" {
		t.Fatalf("expected Geo and GeoStats on SettingsSnapshot, got geo=%+v stats=%+v", settingsSnap.Geo, settingsSnap.GeoStats)
	}

	statusResp, err := http.Get(baseURL + "/api/v1/geo/status")
	if err != nil {
		t.Fatalf("GET /api/v1/geo/status: %v", err)
	}
	defer statusResp.Body.Close()
	if statusResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/geo/status status = %d, want 200", statusResp.StatusCode)
	}
	var geoStatus GeoStatusResponse
	if err := json.NewDecoder(statusResp.Body).Decode(&geoStatus); err != nil {
		t.Fatalf("decode /api/v1/geo/status: %v", err)
	}
	if !geoStatus.GeoIPExists || !geoStatus.GeoSiteExists || geoStatus.LiveStats == nil || geoStatus.LiveStats.GeoIPFormat != "dat" {
		t.Fatalf("unexpected /api/v1/geo/status response: %+v", geoStatus)
	}

	// Before update, stream.example does not match proxy-out.
	beforeExp := d.ExplainRoute(router.Input{Host: "cdn.stream.example", Port: 443, Network: "tcp", Protocol: "https"})
	if beforeExp.TargetOutbound != "direct" {
		t.Fatalf("expected direct before geo update, got %+v", beforeExp)
	}

	// 2. POST /api/v1/geo/update pulls revision 2, updates paths, and hot-reloads the engine.
	rev.Store(2)
	verBefore := d.ConfigVersion()
	updResp, err := http.Post(baseURL+"/api/v1/geo/update", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /api/v1/geo/update: %v", err)
	}
	defer updResp.Body.Close()
	if updResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/geo/update status = %d, want 200", updResp.StatusCode)
	}
	var updPayload GeoUpdateResponse
	if err := json.NewDecoder(updResp.Body).Decode(&updPayload); err != nil {
		t.Fatalf("decode /api/v1/geo/update: %v", err)
	}
	if updPayload.Update.GeoIPPath != cachedIP || updPayload.Update.GeoSitePath != cachedSite {
		t.Fatalf("unexpected update paths: %+v", updPayload.Update)
	}
	if updPayload.LiveStats == nil || updPayload.LiveStats.GeoIPPrefixes < 2 {
		t.Fatalf("expected refreshed live stats after geo update, got %+v", updPayload.LiveStats)
	}
	if d.ConfigVersion() <= verBefore {
		t.Fatalf("expected ConfigVersion bump after /api/v1/geo/update")
	}

	// Verify live routing reflects updated geosite.dat and geoip.dat immediately.
	afterSiteExp := d.ExplainRoute(router.Input{Host: "cdn.stream.example", Port: 443, Network: "tcp", Protocol: "https"})
	if afterSiteExp.TargetOutbound != "proxy-out" {
		t.Fatalf("expected proxy-out via updated geosite, got %+v", afterSiteExp)
	}
	afterIPExp := d.ExplainRoute(router.Input{Host: "203.0.113.42", Port: 443, Network: "tcp", Protocol: "https"})
	if afterIPExp.TargetOutbound != "proxy-out" {
		t.Fatalf("expected proxy-out via updated geoip, got %+v", afterIPExp)
	}

	// 3. Invalid POST /api/v1/geo/update returns 400 and preserves working engine state.
	badOpts, _ := json.Marshal(geomgr.UpdateOptions{GeoIPURL: srvGeo.URL + "/bad.dat", SkipGeoSite: true})
	badResp, err := http.Post(baseURL+"/api/v1/geo/update", "application/json", bytes.NewReader(badOpts))
	if err != nil {
		t.Fatalf("POST bad /api/v1/geo/update: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for corrupt geo update, got %d", badResp.StatusCode)
	}
	if got := d.ExplainRoute(router.Input{Host: "203.0.113.42", Port: 443, Network: "tcp", Protocol: "https"}); got.TargetOutbound != "proxy-out" {
		t.Fatalf("expected previous valid geoip DB preserved after failed update, got %+v", got)
	}

	// 4. ApplyRoutesUpdate without Geo preserves Geo, and SaveRoutesOverride round-trips Geo through config.Load.
	if err := d.ApplyRoutesUpdate(RoutesSnapshot{
		DefaultOutbound: "direct",
		SSRF:            cfg.SSRF,
		Routes:          cfg.Routes,
		Outbounds:       cfg.Outbounds,
	}); err != nil {
		t.Fatalf("ApplyRoutesUpdate: %v", err)
	}
	if curGeo := d.RoutesInfo().Geo; curGeo.GeoIPPath != cachedIP || curGeo.GeoIPURL != cfg.Geo.GeoIPURL || curGeo.ResolveForGeoIP == nil || *curGeo.ResolveForGeoIP {
		t.Fatalf("ApplyRoutesUpdate did not preserve Geo: %+v", curGeo)
	}

	ovPath, err := d.SaveRoutesOverride()
	if err != nil {
		t.Fatalf("SaveRoutesOverride: %v", err)
	}
	ovRaw, err := os.ReadFile(ovPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ovRaw), "geoip_url") {
		t.Fatalf("expected geo fields in override file:\n%s", string(ovRaw))
	}

	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load after SaveRoutesOverride: %v", err)
	}
	if reloaded.Geo.GeoIPPath != cachedIP || reloaded.Geo.GeoSitePath != cachedSite || reloaded.Geo.GeoIPURL != srvGeo.URL+"/geoip.dat" {
		t.Fatalf("unexpected reloaded Geo config: %+v", reloaded.Geo)
	}
	if reloaded.Geo.ResolveForGeoIP == nil || *reloaded.Geo.ResolveForGeoIP {
		t.Fatalf("expected ResolveForGeoIP=false preserved across override round-trip, got %+v", reloaded.Geo.ResolveForGeoIP)
	}
}

type daemonProtoGeoIP struct {
	code  string
	cidrs []netip.Prefix
}

type daemonProtoGeoSite struct {
	code    string
	domains []string
}

func appendDaemonVarint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func appendDaemonBytes(b []byte, field uint64, val []byte) []byte {
	b = appendDaemonVarint(b, (field<<3)|2)
	b = appendDaemonVarint(b, uint64(len(val)))
	return append(b, val...)
}

func appendDaemonFieldVarint(b []byte, field uint64, val uint64) []byte {
	b = appendDaemonVarint(b, field<<3)
	return appendDaemonVarint(b, val)
}

func buildTestGeoIPDat(entries ...daemonProtoGeoIP) []byte {
	var list []byte
	for _, e := range entries {
		var msg []byte
		msg = appendDaemonBytes(msg, 1, []byte(e.code))
		for _, pfx := range e.cidrs {
			var cm []byte
			addr := pfx.Addr()
			if addr.Is4() {
				a := addr.As4()
				cm = appendDaemonBytes(cm, 1, a[:])
			} else {
				a := addr.As16()
				cm = appendDaemonBytes(cm, 1, a[:])
			}
			cm = appendDaemonFieldVarint(cm, 2, uint64(pfx.Bits()))
			msg = appendDaemonBytes(msg, 2, cm)
		}
		list = appendDaemonBytes(list, 1, msg)
	}
	return list
}

func buildTestGeoSiteDat(entries ...daemonProtoGeoSite) []byte {
	var list []byte
	for _, e := range entries {
		var msg []byte
		msg = appendDaemonBytes(msg, 1, []byte(e.code))
		for _, dom := range e.domains {
			var dm []byte
			dm = appendDaemonFieldVarint(dm, 1, 2) // RootDomain
			dm = appendDaemonBytes(dm, 2, []byte(dom))
			msg = appendDaemonBytes(msg, 2, dm)
		}
		list = appendDaemonBytes(list, 1, msg)
	}
	return list
}
