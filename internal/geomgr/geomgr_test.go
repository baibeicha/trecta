package geomgr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/geo"
)

func TestGeoCacheDirAndApplyDefaultGeoPaths(t *testing.T) {
	ApplyDefaultGeoPaths(nil) // must not panic

	cacheDir := filepath.Join(t.TempDir(), "geo-cache")
	t.Setenv("TRECTA_GEO_DIR", cacheDir)
	if got := GeoCacheDir(); got != cacheDir {
		t.Fatalf("GeoCacheDir() = %q, want %q", got, cacheDir)
	}

	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Empty config with no files leaves paths empty.
	cfgEmpty := trectacore.DefaultConfig()
	ApplyDefaultGeoPaths(cfgEmpty)
	if cfgEmpty.Geo.GeoIPPath != "" || cfgEmpty.Geo.GeoSitePath != "" {
		t.Fatalf("expected empty paths when cache has no files, got %+v", cfgEmpty.Geo)
	}

	// Empty 0-byte file must be ignored.
	zeroIP := filepath.Join(cacheDir, "geoip.dat")
	if err := os.WriteFile(zeroIP, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ApplyDefaultGeoPaths(cfgEmpty)
	if cfgEmpty.Geo.GeoIPPath != "" {
		t.Fatalf("expected 0-byte geoip.dat to be ignored, got %q", cfgEmpty.Geo.GeoIPPath)
	}
	_ = os.Remove(zeroIP)

	// Country.mmdb is picked up when geoip.dat is absent.
	mmdbPath := filepath.Join(cacheDir, "Country.mmdb")
	if err := os.WriteFile(mmdbPath, []byte("mmdb-placeholder"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgMMDB := trectacore.DefaultConfig()
	ApplyDefaultGeoPaths(cfgMMDB)
	if cfgMMDB.Geo.GeoIPPath != mmdbPath {
		t.Fatalf("expected Country.mmdb fallback %q, got %q", mmdbPath, cfgMMDB.Geo.GeoIPPath)
	}

	// geoip.dat takes priority over Country.mmdb and geosite.dat is picked up.
	ipDatPath := filepath.Join(cacheDir, "geoip.dat")
	siteDatPath := filepath.Join(cacheDir, "geosite.dat")
	if err := os.WriteFile(ipDatPath, sampleGeoIPDat(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(siteDatPath, sampleGeoSiteDat(), 0o600); err != nil {
		t.Fatal(err)
	}

	cfgAuto := trectacore.DefaultConfig()
	ApplyDefaultGeoPaths(cfgAuto)
	if cfgAuto.Geo.GeoIPPath != ipDatPath {
		t.Fatalf("expected geoip.dat %q, got %q", ipDatPath, cfgAuto.Geo.GeoIPPath)
	}
	if cfgAuto.Geo.GeoSitePath != siteDatPath {
		t.Fatalf("expected geosite.dat %q, got %q", siteDatPath, cfgAuto.Geo.GeoSitePath)
	}

	// Explicit paths must not be overwritten.
	cfgExplicit := trectacore.DefaultConfig()
	cfgExplicit.Geo.GeoIPPath = "/custom/my-geoip.dat"
	cfgExplicit.Geo.GeoSitePath = "/custom/my-geosite.dat"
	ApplyDefaultGeoPaths(cfgExplicit)
	if cfgExplicit.Geo.GeoIPPath != "/custom/my-geoip.dat" || cfgExplicit.Geo.GeoSitePath != "/custom/my-geosite.dat" {
		t.Fatalf("expected explicit paths preserved, got %+v", cfgExplicit.Geo)
	}
}

func TestUpdateDownloadsValidatesAndAtomicallyInstalls(t *testing.T) {
	cacheDir := filepath.Join(t.TempDir(), "geo")
	t.Setenv("TRECTA_GEO_DIR", cacheDir)
	// Ensure direct transport ignores any proxy env vars.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")

	ipBytes := sampleGeoIPDat()
	siteBytes := sampleGeoSiteDat()

	var corruptSite atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/geoip.dat":
			_, _ = w.Write(ipBytes)
		case "/geosite.dat":
			if corruptSite.Load() {
				_, _ = w.Write([]byte("not-a-valid-protobuf-file"))
				return
			}
			_, _ = w.Write(siteBytes)
		case "/html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html><body>oops</body></html>"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := trectacore.DefaultConfig()
	res, err := Update(context.Background(), cfg, UpdateOptions{
		GeoIPURL:   srv.URL + "/geoip.dat",
		GeoSiteURL: srv.URL + "/geosite.dat",
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}

	wantIPPath := filepath.Join(cacheDir, "geoip.dat")
	wantSitePath := filepath.Join(cacheDir, "geosite.dat")
	if res.GeoIPPath != wantIPPath || res.GeoSitePath != wantSitePath {
		t.Fatalf("unexpected paths: %+v", res)
	}
	if res.GeoIPBytes != int64(len(ipBytes)) || res.GeoSiteBytes != int64(len(siteBytes)) {
		t.Fatalf("unexpected byte counts: ip=%d/%d site=%d/%d", res.GeoIPBytes, len(ipBytes), res.GeoSiteBytes, len(siteBytes))
	}
	if res.Stats.GeoIPFormat != "dat" || res.Stats.GeoSiteFormat != "dat" {
		t.Fatalf("unexpected stats formats: %+v", res.Stats)
	}
	if res.Stats.GeoIPCodes < 4 || res.Stats.GeoSiteCategories < 2 {
		t.Fatalf("unexpected stats counts: %+v", res.Stats)
	}

	// Corrupt update must fail validation BEFORE replacing existing files or leaving .tmp files.
	corruptSite.Store(true)
	if _, err := Update(context.Background(), cfg, UpdateOptions{
		GeoIPURL:   srv.URL + "/geoip.dat",
		GeoSiteURL: srv.URL + "/geosite.dat",
	}); err == nil {
		t.Fatal("expected Update to fail on corrupt geosite.dat")
	}

	gotSite, err := os.ReadFile(wantSitePath)
	if err != nil {
		t.Fatalf("read existing geosite.dat: %v", err)
	}
	if string(gotSite) != string(siteBytes) {
		t.Fatal("existing geosite.dat was overwritten despite failed validation")
	}

	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range entries {
		if strings.HasPrefix(de.Name(), ".trecta-geo-") {
			t.Fatalf("leftover temp file in cache dir: %s", de.Name())
		}
	}

	// SkipGeoSite & cfg.Geo.GeoIPURL + explicit GeoIPPath test.
	corruptSite.Store(false)
	customDir := t.TempDir()
	customIP := filepath.Join(customDir, "custom-geoip.dat")
	cfgCustom := trectacore.DefaultConfig()
	cfgCustom.Geo.GeoIPPath = customIP
	cfgCustom.Geo.GeoIPURL = srv.URL + "/geoip.dat"
	resSkip, err := Update(context.Background(), cfgCustom, UpdateOptions{SkipGeoSite: true})
	if err != nil {
		t.Fatalf("Update SkipGeoSite: %v", err)
	}
	if resSkip.GeoIPPath != customIP || resSkip.GeoSitePath != "" || resSkip.GeoSiteBytes != 0 {
		t.Fatalf("unexpected SkipGeoSite result: %+v", resSkip)
	}
	if _, err := os.Stat(customIP); err != nil {
		t.Fatalf("expected custom geoip file %q: %v", customIP, err)
	}

	// Both skipped or HTML error.
	if _, err := Update(context.Background(), cfg, UpdateOptions{SkipGeoIP: true, SkipGeoSite: true}); err == nil {
		t.Fatal("expected error when both SkipGeoIP and SkipGeoSite are true")
	}
	if _, err := Update(context.Background(), cfg, UpdateOptions{GeoIPURL: srv.URL + "/html", SkipGeoSite: true}); err == nil {
		t.Fatal("expected error on HTML response")
	}
}

func TestInspectStatusAndTestLookup(t *testing.T) {
	cacheDir := filepath.Join(t.TempDir(), "geo")
	t.Setenv("TRECTA_GEO_DIR", cacheDir)

	// Without downloaded files, InspectStatus reports builtin fallback stats.
	cfg := trectacore.DefaultConfig()
	stEmpty := InspectStatus(cfg)
	if stEmpty.CacheDir != cacheDir || stEmpty.GeoIPExists || stEmpty.GeoSiteExists {
		t.Fatalf("unexpected uncached status: %+v", stEmpty)
	}
	if stEmpty.Stats == nil || !stEmpty.Stats.BuiltinFallback || stEmpty.Stats.GeoSiteCategories < 12 {
		t.Fatalf("expected builtin fallback stats, got %+v", stEmpty.Stats)
	}
	if stEmpty.GeoIPURL != DefaultGeoIPURL || stEmpty.GeoSiteURL != DefaultGeoSiteURL {
		t.Fatalf("unexpected default URLs: %+v", stEmpty)
	}

	// Write valid synthetic .dat files via httptest Update.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/geoip.dat":
			_, _ = w.Write(sampleGeoIPDat())
		case "/geosite.dat":
			_, _ = w.Write(sampleGeoSiteDat())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	if _, err := Update(context.Background(), cfg, UpdateOptions{
		GeoIPURL:   srv.URL + "/geoip.dat",
		GeoSiteURL: srv.URL + "/geosite.dat",
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	stLoaded := InspectStatus(cfg)
	if !stLoaded.GeoIPExists || !stLoaded.GeoSiteExists || stLoaded.LoadError != "" {
		t.Fatalf("expected cached files to be detected and loaded: %+v", stLoaded)
	}
	if stLoaded.Stats == nil || stLoaded.Stats.GeoIPFormat != "dat" || stLoaded.Stats.GeoSiteFormat != "dat" {
		t.Fatalf("expected dat formats in InspectStatus, got %+v", stLoaded.Stats)
	}

	// TestLookup for IPs (private, by, ru, cn, us).
	falseVal := false
	cfg.Geo.ResolveForGeoIP = &falseVal

	ipCases := []struct {
		target string
		want   string
	}{
		{"127.0.0.1", "private"},
		{"178.124.10.20", "by"},
		{"5.255.255.77:443", "ru"},
		{"1.2.3.4", "cn"},
		{"8.8.8.8", "us"},
		{"186.2.163.218", "nl"},
	}
	for _, tc := range ipCases {
		tr, err := TestLookup(cfg, tc.target)
		if err != nil {
			t.Fatalf("TestLookup(%q): %v", tc.target, err)
		}
		if !tr.IsIP || !slices.Contains(tr.GeoIPMatches, tc.want) {
			t.Errorf("TestLookup(%q) = %+v, want GeoIP match %q", tc.target, tr, tc.want)
		}
	}

	// TestLookup for hostnames (from geosite.dat and builtin fallback).
	hostCases := []struct {
		target string
		want   string
	}{
		{"https://mail.google.com/mail", "google"},
		{"example.cn:443", "cn"},
		{"api.openai.com", "openai"},
		{"www.youtube.com", "youtube"},
		{"github.com", "github"},
		{"t.me", "telegram"},
		{"pagead2.googlesyndication.com", "ads"},
		{"nas.local", "private"},
		{"launchermeta.mojang.com", "minecraft"},
		{"opencode.ai", "opencode"},
		{"tut.by", "by"},
		{"yandex.ru", "ru"},
		{"ozon.ru", "category-ru"},
	}
	for _, tc := range hostCases {
		tr, err := TestLookup(cfg, tc.target)
		if err != nil {
			t.Fatalf("TestLookup(%q): %v", tc.target, err)
		}
		if tr.IsIP || !slices.Contains(tr.GeoSiteMatches, tc.want) {
			t.Errorf("TestLookup(%q) = %+v, want GeoSite match %q", tc.target, tr, tc.want)
		}
	}

	if _, err := TestLookup(cfg, "   "); err == nil {
		t.Fatal("expected error for empty lookup target")
	}

	// Invalid explicit path sets LoadError in InspectStatus.
	badCfg := trectacore.DefaultConfig()
	badCfg.Geo.GeoIPPath = filepath.Join(t.TempDir(), "missing.dat")
	badStatus := InspectStatus(badCfg)
	if badStatus.LoadError == "" || badStatus.Stats != nil {
		t.Fatalf("expected LoadError for missing explicit geoip_path, got %+v", badStatus)
	}
}

// --- Synthetic V2Ray/Xray protobuf encoders for self-contained tests ---

func sampleGeoIPDat() []byte {
	return encodeTestGeoIPList(
		testProtoGeoIP{code: "BY", cidrs: []netip.Prefix{netip.MustParsePrefix("178.124.0.0/16")}},
		testProtoGeoIP{code: "RU", cidrs: []netip.Prefix{netip.MustParsePrefix("5.255.255.0/24")}},
		testProtoGeoIP{code: "CN", cidrs: []netip.Prefix{netip.MustParsePrefix("1.2.3.0/24")}},
		testProtoGeoIP{code: "US", cidrs: []netip.Prefix{netip.MustParsePrefix("8.8.8.0/24")}},
		testProtoGeoIP{code: "NL", cidrs: []netip.Prefix{netip.MustParsePrefix("186.2.163.0/24")}},
	)
}

func sampleGeoSiteDat() []byte {
	// Include google, cn, and category-ru (plus builtin categories are still available
	// when DisableBuiltinFallback=false).
	return encodeTestGeoSiteList(
		testProtoGeoSite{
			code: "GOOGLE",
			domains: []testProtoDomain{
				{typ: 2, value: "google.com"},
			},
		},
		testProtoGeoSite{
			code: "CN",
			domains: []testProtoDomain{
				{typ: 2, value: "cn"},
			},
		},
		testProtoGeoSite{
			code: "CATEGORY-RU",
			domains: []testProtoDomain{
				{typ: 2, value: "ozon.ru"},
			},
		},
	)
}

type testProtoGeoIP struct {
	code  string
	cidrs []netip.Prefix
}

type testProtoDomain struct {
	typ   uint64
	value string
}

type testProtoGeoSite struct {
	code    string
	domains []testProtoDomain
}

func appendTestVarint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func appendTestProtoBytes(b []byte, field uint64, val []byte) []byte {
	b = appendTestVarint(b, (field<<3)|2)
	b = appendTestVarint(b, uint64(len(val)))
	return append(b, val...)
}

func appendTestProtoVarint(b []byte, field uint64, val uint64) []byte {
	b = appendTestVarint(b, field<<3)
	return appendTestVarint(b, val)
}

func encodeTestGeoIPList(entries ...testProtoGeoIP) []byte {
	var list []byte
	for _, e := range entries {
		var msg []byte
		msg = appendTestProtoBytes(msg, 1, []byte(e.code))
		for _, pfx := range e.cidrs {
			var cm []byte
			addr := pfx.Addr()
			if addr.Is4() {
				a := addr.As4()
				cm = appendTestProtoBytes(cm, 1, a[:])
			} else {
				a := addr.As16()
				cm = appendTestProtoBytes(cm, 1, a[:])
			}
			cm = appendTestProtoVarint(cm, 2, uint64(pfx.Bits()))
			msg = appendTestProtoBytes(msg, 2, cm)
		}
		list = appendTestProtoBytes(list, 1, msg)
	}
	return list
}

func encodeTestGeoSiteList(entries ...testProtoGeoSite) []byte {
	var list []byte
	for _, e := range entries {
		var msg []byte
		msg = appendTestProtoBytes(msg, 1, []byte(e.code))
		for _, d := range e.domains {
			var dm []byte
			dm = appendTestProtoVarint(dm, 1, d.typ)
			dm = appendTestProtoBytes(dm, 2, []byte(d.value))
			msg = appendTestProtoBytes(msg, 2, dm)
		}
		list = appendTestProtoBytes(list, 1, msg)
	}
	return list
}

// Compile-time check that geo.Stats is usable cleanly.
var _ = geo.Stats{}
