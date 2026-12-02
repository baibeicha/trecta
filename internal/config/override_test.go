package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestRoutesOverrideSettingsFields(t *testing.T) {
	t.Setenv("TEST_SETTINGS_SECRET", "keep-me-yaml")

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "trecta.yaml")
	rawYAML := `trecta:
  listeners:
    - name: proxy
      type: mixed
      listen: "127.0.0.1:8080"
  default_outbound: direct
  outbounds:
    - name: corp
      type: http
      addr: "10.1.0.2:3128"
      password: "${TEST_SETTINGS_SECRET}"
    - name: direct
      type: direct
`
	if err := os.WriteFile(cfgPath, []byte(rawYAML), 0o600); err != nil {
		t.Fatalf("write trecta.yaml: %v", err)
	}

	chaosDisabled := true
	dialTimeout := 7 * time.Second
	idleTimeout := 45 * time.Second
	ringSize := 512

	ov := RoutesOverride{
		DefaultOutbound: "corp",
		DNS: &trectacore.DNSConfig{
			DefaultUpstreams: []string{"https://1.1.1.1/dns-query"},
			DoHUseGET:        true,
			QueryTimeout:     3 * time.Second,
		},
		MITM: &trectacore.MITMConfig{
			Enabled:         true,
			CertPath:        "ca.crt",
			KeyPath:         "ca.key",
			MaxCaptureBytes: 65536,
			BypassDomains:   []string{"example.com"},
		},
		VCR: &trectacore.VCRConfig{
			Mode:   "replay",
			DBPath: "vcr.sqlite",
		},
		TUN: &trectacore.TUNConfig{
			Enabled:      true,
			Name:         "trecta9",
			MTU:          1400,
			Addr:         "10.66.0.1/24",
			DNS:          "10.66.0.2",
			FakeIPPrefix: "198.18.0.0/15",
		},
		SysProxy: &trectacore.SysProxyConfig{
			Enabled: true,
			Bypass:  []string{"localhost", "<local>"},
		},
		ChaosDisabled:  &chaosDisabled,
		DialTimeout:    &dialTimeout,
		IdleTimeout:    &idleTimeout,
		RingBufferSize: &ringSize,
		Listeners: []trectacore.ListenerConfig{
			{Name: "edge", Type: "mixed", Listen: "127.0.0.1:18080"},
		},
	}

	if err := SaveRoutesOverride(cfgPath, ov); err != nil {
		t.Fatalf("SaveRoutesOverride: %v", err)
	}

	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load merged config: %v", err)
	}
	if loaded.DefaultOutbound != "corp" {
		t.Fatalf("DefaultOutbound = %q, want corp", loaded.DefaultOutbound)
	}
	if !loaded.MITM.Enabled || loaded.MITM.MaxCaptureBytes != 65536 || len(loaded.MITM.BypassDomains) != 1 || loaded.MITM.BypassDomains[0] != "example.com" {
		t.Fatalf("unexpected merged MITM: %+v", loaded.MITM)
	}
	if loaded.VCR.Mode != "replay" || loaded.VCR.DBPath != "vcr.sqlite" {
		t.Fatalf("unexpected merged VCR: %+v", loaded.VCR)
	}
	if !loaded.TUN.Enabled || loaded.TUN.Name != "trecta9" || loaded.TUN.MTU != 1400 {
		t.Fatalf("unexpected merged TUN: %+v", loaded.TUN)
	}
	if !loaded.SysProxy.Enabled || len(loaded.SysProxy.Bypass) != 2 {
		t.Fatalf("unexpected merged SysProxy: %+v", loaded.SysProxy)
	}
	if !loaded.Chaos.Disabled {
		t.Fatalf("expected Chaos.Disabled=true")
	}
	if !loaded.DNS.DoHUseGET || len(loaded.DNS.DefaultUpstreams) != 1 || loaded.DNS.DefaultUpstreams[0] != "https://1.1.1.1/dns-query" {
		t.Fatalf("unexpected merged DNS: %+v", loaded.DNS)
	}
	if loaded.DialTimeout != 7*time.Second || loaded.IdleTimeout != 45*time.Second || loaded.RingBufferSize != 512 {
		t.Fatalf("unexpected engine tuning: dial=%v idle=%v ring=%d", loaded.DialTimeout, loaded.IdleTimeout, loaded.RingBufferSize)
	}
	if len(loaded.Listeners) != 1 || loaded.Listeners[0].Listen != "127.0.0.1:18080" {
		t.Fatalf("unexpected merged Listeners: %+v", loaded.Listeners)
	}
	if len(loaded.Outbounds) < 1 || loaded.Outbounds[0].Password != "keep-me-yaml" {
		t.Fatalf("expected YAML secret preserved, got %+v", loaded.Outbounds)
	}
}
