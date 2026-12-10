package cli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trectacore"
)

func TestRunSyncAndImportDelegation(t *testing.T) {
	dir := t.TempDir()
	feedPath := filepath.Join(dir, "nodes.txt")
	feedContent := `# test feed
vless://11111111-1111-1111-1111-111111111111@38.145.220.193:443?type=raw&security=reality&pbk=PK1&fp=&sni=yahoo.com&sid=01#US-1
vless://11111111-1111-1111-1111-111111111111@38.145.220.193:443?type=tcp&security=reality&pbk=PK1&fp=chrome&sni=yahoo.com&sid=01#US-1-chrome
ss://YWVzLTI1Ni1nY206c2VjcmV0cGFzcw@198.51.100.10:8388#SS-1
`
	if err := os.WriteFile(feedPath, []byte(feedContent), 0o600); err != nil {
		t.Fatal(err)
	}

	outYAML := filepath.Join(dir, "trecta.yaml")
	initialYAML := `trecta:
  version: 1
  outbounds:
    - name: direct
      type: direct
    - name: my-http
      type: http
      addr: ${MY_HTTP_ADDR}
  default_outbound: direct
flecta:
  http:
    addr: 127.0.0.1:9091
`
	if err := os.WriteFile(outYAML, []byte(initialYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("MY_HTTP_ADDR", "127.0.0.1:8888")

	var buf bytes.Buffer
	err := runSyncToWriter([]string{
		"--config", outYAML,
		"--no-check",
		"--group-by", "both",
		feedPath,
	}, &buf)
	if err != nil {
		t.Fatalf("runSyncToWriter failed: %v", err)
	}

	outStr := buf.String()
	for _, want := range []string{
		"Parsed=3",
		"Deduped=1",
		"Kept=2",
		"Groups built:",
		"Auto-Best",
		"Personal",
		"Public-VLESS",
		"Public-SS",
		"Src-nodes",
		"Proxy",
	} {
		if !strings.Contains(outStr, want) {
			t.Fatalf("sync output missing %q:\n%s", want, outStr)
		}
	}

	merged, err := os.ReadFile(outYAML)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(merged), "${MY_HTTP_ADDR}") {
		t.Fatalf("expected ${MY_HTTP_ADDR} preserved in %s", outYAML)
	}

	cfg, err := config.Load(outYAML)
	if err != nil {
		t.Fatalf("config.Load after sync failed: %v", err)
	}
	if cfg.DefaultOutbound != "Proxy" {
		t.Fatalf("expected DefaultOutbound=Proxy, got %q", cfg.DefaultOutbound)
	}

	// Verify runImport delegates cleanly to sync when --out and --no-check are passed.
	dryOut := filepath.Join(dir, "import_delegated.yaml")
	if err := runImport([]string{"--check", "--no-check", "--dry-run", "--out", dryOut, feedPath}); err != nil {
		t.Fatalf("runImport delegation failed: %v", err)
	}
	if _, err := os.Stat(dryOut); !os.IsNotExist(err) {
		t.Fatalf("expected --dry-run not to create %s", dryOut)
	}

	// Verify --fresh + --rules ignores an existing config with placeholders and builds a standalone YAML.
	freshOut := filepath.Join(dir, "free-proxies.yaml")
	if err := os.WriteFile(freshOut, []byte(initialYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	rulesFile := filepath.Join(dir, "my-rules.yaml")
	rulesYAML := `route_groups:
  - name: BY-RU-Direct
    enabled: true
    outbound: direct
    routes:
      - match:
          geoip: ["by", "ru"]
        outbound: direct
rule_profiles:
  - name: Balanced
    enabled_groups: ["BY-RU-Direct"]
    default_outbound: Proxy
    mode: rule
active_rule_profile: Balanced
default_outbound: Proxy
`
	if err := os.WriteFile(rulesFile, []byte(rulesYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	var freshBuf bytes.Buffer
	if err := runSyncToWriter([]string{
		"--fresh",
		"--no-check",
		"--rules", rulesFile,
		"--out", freshOut,
		feedPath,
	}, &freshBuf); err != nil {
		t.Fatalf("runSyncToWriter --fresh failed: %v", err)
	}
	freshRaw, err := os.ReadFile(freshOut)
	if err != nil {
		t.Fatal(err)
	}
	freshText := string(freshRaw)
	if strings.Contains(freshText, "MY_HTTP_ADDR") || strings.Contains(freshText, "my-http") {
		t.Fatalf("expected --fresh output to exclude existing personal outbounds/placeholders:\n%s", freshText)
	}
	if !strings.Contains(freshText, "udp://1.1.1.1:53") || !strings.Contains(freshText, "BY-RU-Direct") {
		t.Fatalf("expected standalone DNS upstream and custom rules in --fresh output:\n%s", freshText)
	}
	freshCfg, err := config.Load(freshOut)
	if err != nil {
		t.Fatalf("config.Load on --fresh output failed: %v", err)
	}
	if freshCfg.DefaultOutbound != "Proxy" {
		t.Fatalf("expected DefaultOutbound=Proxy, got %q", freshCfg.DefaultOutbound)
	}
}

func TestRunValidateRemoteConfigURL(t *testing.T) {
	t.Setenv("TRECTA_CACHE_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/yaml")
		_, _ = w.Write([]byte("trecta:\n  version: 1\n  outbounds:\n    - name: remote-node\n      type: direct\n  default_outbound: remote-node\n"))
	}))
	defer srv.Close()

	if err := runValidate([]string{"--config", srv.URL + "/cfg.yaml"}); err != nil {
		t.Fatalf("runValidate remote URL failed: %v", err)
	}
}

func TestRunGeoStatusUpdateAndTest(t *testing.T) {
	geoDir := filepath.Join(t.TempDir(), "geo")
	t.Setenv("TRECTA_GEO_DIR", geoDir)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/geoip.dat":
			_, _ = w.Write(cliTestGeoIPDat(netip.MustParsePrefix("178.124.0.0/16"), "BY"))
		case "/geosite.dat":
			_, _ = w.Write(cliTestGeoSiteDat("GOOGLE", "google.com"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfgPath := filepath.Join(t.TempDir(), "trecta.yaml")
	if err := os.WriteFile(cfgPath, []byte(`trecta:
  version: 1
  default_outbound: direct
  geo:
    resolve_for_geoip: false
`), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. status before update
	var statusBefore bytes.Buffer
	if err := runGeoToWriter([]string{"status", "--config", cfgPath}, &statusBefore); err != nil {
		t.Fatalf("geo status before update: %v", err)
	}
	if !strings.Contains(statusBefore.String(), "not downloaded") {
		t.Fatalf("expected 'not downloaded' in status output:\n%s", statusBefore.String())
	}

	// 2. update from mock server
	var updOut bytes.Buffer
	if err := runGeoToWriter([]string{
		"update",
		"--config", cfgPath,
		"--geoip-url", srv.URL + "/geoip.dat",
		"--geosite-url", srv.URL + "/geosite.dat",
	}, &updOut); err != nil {
		t.Fatalf("geo update: %v", err)
	}
	for _, want := range []string{"GeoIP Updated:", "GeoSite Updated:", "format=dat"} {
		if !strings.Contains(updOut.String(), want) {
			t.Fatalf("geo update output missing %q:\n%s", want, updOut.String())
		}
	}

	// 3. status after update
	var statusAfter bytes.Buffer
	if err := runGeoToWriter([]string{"status", "--config", cfgPath}, &statusAfter); err != nil {
		t.Fatalf("geo status after update: %v", err)
	}
	if !strings.Contains(statusAfter.String(), "present") || !strings.Contains(statusAfter.String(), "format=dat") {
		t.Fatalf("expected updated status output:\n%s", statusAfter.String())
	}

	// 4. test IP and host
	var testIPOut bytes.Buffer
	if err := runGeoToWriter([]string{"test", "--config", cfgPath, "178.124.128.1"}, &testIPOut); err != nil {
		t.Fatalf("geo test IP: %v", err)
	}
	if !strings.Contains(testIPOut.String(), "GeoIP Matches:     by") {
		t.Fatalf("expected GeoIP match 'by' in:\n%s", testIPOut.String())
	}

	var testHostOut bytes.Buffer
	if err := runGeoToWriter([]string{"test", "--config", cfgPath, "mail.google.com"}, &testHostOut); err != nil {
		t.Fatalf("geo test host: %v", err)
	}
	if !strings.Contains(testHostOut.String(), "GeoSite Matches:   google") {
		t.Fatalf("expected GeoSite match 'google' in:\n%s", testHostOut.String())
	}

	// 5. validate still succeeds cleanly even if a broken cache file were present
	if err := os.WriteFile(filepath.Join(geoDir, "geoip.dat"), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runValidate([]string{"--config", cfgPath}); err != nil {
		t.Fatalf("runValidate should not fail with broken cache file: %v", err)
	}
}

func TestRunSyncReconcilesRoutesOverrideAndValidateCatchesEmptySecret(t *testing.T) {
	dir := t.TempDir()
	feedPath := filepath.Join(dir, "nodes.txt")
	if err := os.WriteFile(feedPath, []byte("ss://YWVzLTI1Ni1nY206ZnJlc2hwYXNz@198.51.100.11:8388#SS-New\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(dir, "trecta-best.yaml")
	baseYAML := `trecta:
  version: 1
  outbounds:
    - name: direct
      type: direct
  default_outbound: direct
`
	if err := os.WriteFile(cfgPath, []byte(baseYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	staleOv := config.RoutesOverride{
		Outbounds: []trectacore.OutboundConfig{
			{Name: "pub:stale-ss", Type: "shadowsocks", Addr: "198.51.100.99:8388", Method: "aes-256-gcm", Password: "stripped"},
		},
		TUN: &trectacore.TUNConfig{Enabled: true},
	}
	if err := config.SaveRoutesOverride(cfgPath, staleOv); err != nil {
		t.Fatalf("SaveRoutesOverride: %v", err)
	}

	var buf bytes.Buffer
	if err := runSyncToWriter([]string{"--config", cfgPath, "--no-check", feedPath}, &buf); err != nil {
		t.Fatalf("merge sync failed: %v", err)
	}

	loadedMerge, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load after merge sync: %v", err)
	}
	if !loadedMerge.TUN.Enabled {
		t.Fatalf("expected TUN.Enabled=true preserved after non-fresh sync")
	}
	if err := validateEngineConfig(loadedMerge); err != nil {
		t.Fatalf("validateEngineConfig after merge sync failed: %v", err)
	}

	// Verify --fresh removes the sidecar .routes.json completely.
	var freshBuf bytes.Buffer
	if err := runSyncToWriter([]string{"--fresh", "--no-check", "--out", cfgPath, feedPath}, &freshBuf); err != nil {
		t.Fatalf("fresh sync failed: %v", err)
	}
	if _, err := os.Stat(config.OverridePath(cfgPath)); !os.IsNotExist(err) {
		t.Fatalf("expected --fresh sync to remove stale %s, stat err=%v", config.OverridePath(cfgPath), err)
	}

	// Verify runValidate rejects broken outbounds (e.g. shadowsocks empty password).
	badCfgPath := filepath.Join(dir, "bad.yaml")
	badYAML := `trecta:
  version: 1
  default_outbound: bad-ss
  outbounds:
    - name: bad-ss
      type: shadowsocks
      addr: "198.51.100.11:8388"
      method: aes-256-gcm
`
	if err := os.WriteFile(badCfgPath, []byte(badYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	err = runValidate([]string{"--config", badCfgPath})
	if err == nil || !strings.Contains(err.Error(), "empty password") {
		t.Fatalf("expected runValidate to fail with empty password, got %v", err)
	}
}

func appendCLIVarint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func appendCLIBytes(b []byte, field uint64, val []byte) []byte {
	b = appendCLIVarint(b, (field<<3)|2)
	b = appendCLIVarint(b, uint64(len(val)))
	return append(b, val...)
}

func appendCLIFieldVarint(b []byte, field uint64, val uint64) []byte {
	b = appendCLIVarint(b, field<<3)
	return appendCLIVarint(b, val)
}

func cliTestGeoIPDat(pfx netip.Prefix, code string) []byte {
	var cm []byte
	a := pfx.Addr().As4()
	cm = appendCLIBytes(cm, 1, a[:])
	cm = appendCLIFieldVarint(cm, 2, uint64(pfx.Bits()))
	var msg []byte
	msg = appendCLIBytes(msg, 1, []byte(code))
	msg = appendCLIBytes(msg, 2, cm)
	return appendCLIBytes(nil, 1, msg)
}

func cliTestGeoSiteDat(code, domain string) []byte {
	var dm []byte
	dm = appendCLIFieldVarint(dm, 1, 2)
	dm = appendCLIBytes(dm, 2, []byte(domain))
	var msg []byte
	msg = appendCLIBytes(msg, 1, []byte(code))
	msg = appendCLIBytes(msg, 2, dm)
	return appendCLIBytes(nil, 1, msg)
}
