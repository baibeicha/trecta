package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadYAMLAndEnvExpansion(t *testing.T) {
	t.Setenv("TRECTA_TEST_LISTEN", "127.0.0.1:18080")

	dir := t.TempDir()
	path := filepath.Join(dir, "trecta.yaml")
	body := `
trecta:
  version: 1
  listeners:
    - name: main
      type: mixed
      listen: ${TRECTA_TEST_LISTEN}
  ssrf:
    deny_private_networks: false
    allow_cidrs:
      - 127.0.0.1/32
  dial_timeout: 5s
  outbounds:
    - name: direct
      type: direct
    - name: pool-main
      type: pool
      pool:
        strategy: round-robin
        members: [direct]
  routes:
    - match:
        domain_suffix: [".example.com"]
      outbound: pool-main
  default_outbound: direct

flecta:
  http:
    addr: 127.0.0.1:19091
  goatui:
    title: trecta-test
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if len(cfg.Listeners) != 1 || cfg.Listeners[0].Listen != "127.0.0.1:18080" {
		t.Fatalf("unexpected listeners: %+v", cfg.Listeners)
	}
	if cfg.SSRF.DenyPrivateNetworks {
		t.Fatalf("expected deny_private_networks=false")
	}
	if cfg.DialTimeout != 5*time.Second {
		t.Fatalf("expected dial_timeout=5s, got %s", cfg.DialTimeout)
	}
	if len(cfg.Routes) != 1 || cfg.Routes[0].Outbound != "pool-main" {
		t.Fatalf("unexpected routes: %+v", cfg.Routes)
	}
}

func TestLoadEmptyReturnsDefault(t *testing.T) {
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load empty: %v", err)
	}
	if cfg.DefaultOutbound != "direct" {
		t.Fatalf("expected default_outbound=direct, got %q", cfg.DefaultOutbound)
	}
}

func TestResolvePath(t *testing.T) {
	if p, ok := ResolvePath("/custom/path.yaml"); !ok || p != "/custom/path.yaml" {
		t.Fatalf("expected explicit path, got %q, %v", p, ok)
	}

	dir := t.TempDir()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	if _, ok := ResolvePath(""); ok {
		t.Fatalf("expected no config in empty dir")
	}
	if err := os.WriteFile(filepath.Join(dir, "trecta.yaml"), []byte("trecta: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, ok := ResolvePath(""); !ok || p != "trecta.yaml" {
		t.Fatalf("expected trecta.yaml, got %q, %v", p, ok)
	}
}

func TestLoadYAMLWithDNSAndExtendedOutbounds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "trecta.yaml")
	body := `
trecta:
  version: 1
  dns:
    default_upstreams: ["udp://1.1.1.1:53"]
    min_ttl: 5s
    max_ttl: 10m
    query_timeout: 3s
    doh_use_get: true
    rules:
      - domain_suffix: ".internal"
        upstreams: ["tls://10.0.0.53:853"]
  outbounds:
    - name: up-http
      type: https
      addr: "proxy.example.com:443"
      username: alice
      password: secret
      tls: true
      server_name: proxy.example.com
    - name: up-socks
      type: socks5
      addr: "127.0.0.1:1080"
      username: bob
      password: pw
    - name: hop-chain
      type: chain
      chain: [up-socks, up-http]
  default_outbound: hop-chain
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if len(cfg.DNS.DefaultUpstreams) != 1 || cfg.DNS.DefaultUpstreams[0] != "udp://1.1.1.1:53" {
		t.Fatalf("unexpected dns default_upstreams: %+v", cfg.DNS.DefaultUpstreams)
	}
	if len(cfg.DNS.Rules) != 1 || cfg.DNS.Rules[0].DomainSuffix != ".internal" {
		t.Fatalf("unexpected dns rules: %+v", cfg.DNS.Rules)
	}
	if !cfg.DNS.DoHUseGET || cfg.DNS.MinTTL != 5*time.Second || cfg.DNS.MaxTTL != 10*time.Minute {
		t.Fatalf("unexpected dns options: %+v", cfg.DNS)
	}
	if len(cfg.Outbounds) != 3 {
		t.Fatalf("expected 3 outbounds, got %d", len(cfg.Outbounds))
	}
	if cfg.Outbounds[0].Username != "alice" || !cfg.Outbounds[0].TLS || cfg.Outbounds[0].ServerName != "proxy.example.com" {
		t.Fatalf("unexpected http outbound: %+v", cfg.Outbounds[0])
	}
	if len(cfg.Outbounds[2].Chain) != 2 || cfg.Outbounds[2].Chain[0] != "up-socks" {
		t.Fatalf("unexpected chain outbound: %+v", cfg.Outbounds[2])
	}
}
