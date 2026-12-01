package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/baibeicha/trectacore"
)

func TestRoutesOverridePreservesYAMLAndSecrets(t *testing.T) {
	t.Setenv("TEST_PROXY_PASS", "super-secret-pass")
	t.Setenv("TEST_PROXY_TOKEN", "secret-bearer-token")

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "trecta.yaml")
	originalYAML := `# Keep my comment intact
trecta:
  listeners:
    - name: proxy
      type: mixed
      listen: "127.0.0.1:8080"
  default_outbound: direct
  ssrf:
    deny_private_networks: true
  outbounds:
    - name: corp-http
      type: http
      addr: "10.0.0.2:3128"
      username: alice
      password: "${TEST_PROXY_PASS}"
      bearer: "${TEST_PROXY_TOKEN}"
    - name: direct
      type: direct
`
	if err := os.WriteFile(cfgPath, []byte(originalYAML), 0o600); err != nil {
		t.Fatalf("write trecta.yaml: %v", err)
	}

	ov := RoutesOverride{
		DefaultOutbound: "corp-http",
		SSRF: &trectacore.SSRFConfig{
			DenyPrivateNetworks: false,
			AllowCIDRs:          []string{"127.0.0.1/32"},
		},
		Routes: []trectacore.RouteConfig{
			{
				Match: trectacore.MatchRule{
					ProcessNames: []string{"curl.exe"},
					URLRegex:     []string{`^https://httpbin\.org/.*`},
				},
				Outbound: "corp-http",
			},
		},
		Outbounds: []trectacore.OutboundConfig{
			{
				Name:     "corp-http",
				Type:     "http",
				Addr:     "10.0.0.2:3128",
				Username: "alice",
				Password: "should-be-stripped-on-disk",
				Bearer:   "should-also-be-stripped",
			},
			{
				Name: "direct",
				Type: "direct",
			},
		},
	}

	if err := SaveRoutesOverride(cfgPath, ov); err != nil {
		t.Fatalf("SaveRoutesOverride: %v", err)
	}

	ovRaw, err := os.ReadFile(OverridePath(cfgPath))
	if err != nil {
		t.Fatalf("read override json: %v", err)
	}
	if strings.Contains(string(ovRaw), "should-be-stripped") || strings.Contains(string(ovRaw), "super-secret") {
		t.Fatalf("expected override file to strip secrets, got:\n%s", string(ovRaw))
	}

	yamlAfter, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("re-read trecta.yaml: %v", err)
	}
	if string(yamlAfter) != originalYAML {
		t.Fatalf("expected original YAML to stay untouched")
	}

	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load merged config: %v", err)
	}
	if loaded.DefaultOutbound != "corp-http" {
		t.Fatalf("DefaultOutbound = %q, want corp-http", loaded.DefaultOutbound)
	}
	if loaded.SSRF.DenyPrivateNetworks {
		t.Fatalf("expected SSRF.DenyPrivateNetworks=false from override")
	}
	if len(loaded.Routes) != 1 || len(loaded.Routes[0].Match.ProcessNames) != 1 || loaded.Routes[0].Match.ProcessNames[0] != "curl.exe" {
		t.Fatalf("unexpected merged routes: %+v", loaded.Routes)
	}

	var corp *trectacore.OutboundConfig
	for i := range loaded.Outbounds {
		if loaded.Outbounds[i].Name == "corp-http" {
			corp = &loaded.Outbounds[i]
			break
		}
	}
	if corp == nil {
		t.Fatalf("corp-http outbound missing after merge")
	}
	if corp.Password != "super-secret-pass" || corp.Bearer != "secret-bearer-token" {
		t.Fatalf("expected YAML secrets preserved across merge, got password=%q bearer=%q", corp.Password, corp.Bearer)
	}
}
