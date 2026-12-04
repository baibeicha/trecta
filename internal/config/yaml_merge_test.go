package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/baibeicha/trecta/internal/builder"
	"github.com/baibeicha/trecta/internal/sub"
	"github.com/baibeicha/trectacore"
)

func TestMergeAndWriteYAMLPreservesEnvAndComments(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "trecta.yaml")

	initial := `# Main trecta configuration
trecta:
  version: 1
  listeners:
    - name: mixed-local
      type: mixed
      listen: 127.0.0.1:8080
  dns:
    default_upstreams:
      - 1.1.1.1:53
  ssrf:
    deny_private_networks: true
  outbounds:
    # Builtin direct
    - name: direct
      type: direct
    - name: block
      type: block
    # Personal proxy with env vars
    - name: my-http
      type: http
      addr: ${MY_HTTP_ADDR}
      username: ${MY_HTTP_USER}
      password: ${MY_HTTP_PASS}
    - name: my-pool
      type: pool
      pool:
        strategy: least-latency
        members:
          - my-http
    - name: pub:old-node
      type: vless
      addr: 9.9.9.9:443
    - name: Auto-Best
      type: pool
      pool:
        strategy: url-test
        members:
          - pub:old-node
  default_outbound: direct

flecta:
  http:
    addr: 127.0.0.1:9091
`
	if err := os.WriteFile(cfgPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	res := &builder.BuildResult{
		Prefix: "pub:",
		PublicNodes: []builder.TestedCandidate{
			{
				Candidate: sub.LoadedCandidate{
					SourceName: "tg",
					Tag:        "new-node",
					Outbound: trectacore.OutboundConfig{
						Name: "pub:new-node",
						Type: "vless",
						Addr: "38.145.220.193:443",
						UUID: "11111111-1111-1111-1111-111111111111",
					},
				},
				LatencyMS: 32,
			},
		},
		Pools: []trectacore.OutboundConfig{
			{
				Name: "Auto-Best",
				Type: "pool",
				Pool: &trectacore.PoolConfig{
					Strategy: "url-test",
					Members:  []string{"pub:new-node"},
				},
			},
			{
				Name: "Proxy",
				Type: "pool",
				Pool: &trectacore.PoolConfig{
					Strategy: "select",
					Selected: "Auto-Best",
					Members:  []string{"Auto-Best", "my-pool", "pub:new-node"},
				},
			},
		},
		DefaultOutbound: "Proxy",
		SeededRules:     true,
		RouteGroups: []trectacore.RouteGroupConfig{
			{
				Name:     "Private-Local",
				Enabled:  true,
				Outbound: "direct",
				Routes: []trectacore.RouteConfig{
					{Match: trectacore.MatchRule{DomainSuffix: []string{".local"}}, Outbound: "direct"},
				},
			},
		},
		RuleProfiles: []trectacore.RuleProfileConfig{
			{Name: "Balanced", EnabledGroups: []string{"Private-Local"}, DefaultOutbound: "Proxy", Mode: "rule"},
		},
		ActiveRuleProfile: "Balanced",
	}

	if err := MergeAndWriteYAML(cfgPath, res, MergeOptions{}); err != nil {
		t.Fatalf("MergeAndWriteYAML failed: %v", err)
	}

	bakData, err := os.ReadFile(cfgPath + ".bak")
	if err != nil {
		t.Fatalf("expected backup file: %v", err)
	}
	if string(bakData) != initial {
		t.Fatalf("backup content mismatch")
	}

	mergedRaw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	merged := string(mergedRaw)

	for _, mustKeep := range []string{
		"${MY_HTTP_ADDR}",
		"${MY_HTTP_USER}",
		"${MY_HTTP_PASS}",
		"# Main trecta configuration",
		"# Personal proxy with env vars",
		"flecta:",
		"127.0.0.1:9091",
		"pub:new-node",
		"Auto-Best",
		"Proxy",
		"Private-Local",
		"active_rule_profile: Balanced",
	} {
		if !strings.Contains(merged, mustKeep) {
			t.Fatalf("merged YAML missing %q\n---\n%s", mustKeep, merged)
		}
	}

	if strings.Contains(merged, "pub:old-node") {
		t.Fatalf("expected pub:old-node to be replaced, still found in:\n%s", merged)
	}
}

func TestMergeAndWriteYAMLFreshStandalone(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "fresh.yaml")

	res := builder.Build(nil, []builder.TestedCandidate{
		{
			Candidate: sub.LoadedCandidate{
				SourceName: "feed",
				Tag:        "node1",
				Outbound: trectacore.OutboundConfig{
					Name: "node1",
					Type: "socks5",
					Addr: "198.51.100.1:1080",
				},
			},
			LatencyMS: 40,
		},
	}, builder.GroupOptions{WithRules: true, DefaultToProxy: true})

	if err := MergeAndWriteYAML(cfgPath, res, MergeOptions{Fresh: true}); err != nil {
		t.Fatalf("MergeAndWriteYAML fresh failed: %v", err)
	}

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load on fresh YAML failed: %v", err)
	}
	if cfg.DefaultOutbound != "Proxy" {
		t.Fatalf("expected DefaultOutbound=Proxy, got %q", cfg.DefaultOutbound)
	}
	if len(cfg.RouteGroups) < 5 {
		t.Fatalf("expected seeded route groups, got %d", len(cfg.RouteGroups))
	}
}

func TestMergeAndWriteYAMLFromSourcePathToNewOut(t *testing.T) {
	t.Setenv("MY_HTTP_ADDR", "127.0.0.1:8888")
	dir := t.TempDir()
	basePath := filepath.Join(dir, "base.yaml")
	outPath := filepath.Join(dir, "out.yaml")

	baseYAML := `trecta:
  version: 1
  listeners:
    - name: mixed-v4
      type: mixed
      listen: 127.0.0.1:8080
  dns:
    default_upstreams:
      - udp://1.1.1.1:53
  ssrf:
    deny_private_networks: true
  outbounds:
    - name: direct
      type: direct
    - name: my-http
      type: http
      addr: "${MY_HTTP_ADDR}"
    - name: my-pool
      type: pool
      pool:
        strategy: least-latency
        members: [my-http]
  default_outbound: my-http
flecta:
  http:
    addr: 127.0.0.1:9091
`
	if err := os.WriteFile(basePath, []byte(baseYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	baseCfg, err := Load(basePath)
	if err != nil {
		t.Fatalf("Load base failed: %v", err)
	}

	res := builder.Build(baseCfg, []builder.TestedCandidate{
		{
			Candidate: sub.LoadedCandidate{
				SourceName: "ru_white_part1",
				Tag:        "node1",
				Outbound: trectacore.OutboundConfig{
					Name: "node1",
					Type: "socks5",
					Addr: "198.51.100.2:1080",
				},
			},
			LatencyMS: 35,
		},
	}, builder.GroupOptions{WithRules: true, DefaultToProxy: true})

	if err := MergeAndWriteYAML(outPath, res, MergeOptions{SourcePath: basePath}); err != nil {
		t.Fatalf("MergeAndWriteYAML failed: %v", err)
	}

	rawOut, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawOut), "${MY_HTTP_ADDR}") || !strings.Contains(string(rawOut), "my-pool") || !strings.Contains(string(rawOut), "mixed-v4") {
		t.Fatalf("expected out.yaml to preserve base config sections & env placeholders:\n%s", string(rawOut))
	}

	loadedOut, err := Load(outPath)
	if err != nil {
		t.Fatalf("Load derived out.yaml failed: %v", err)
	}
	if loadedOut.DefaultOutbound != "Proxy" {
		t.Fatalf("expected DefaultOutbound=Proxy, got %q", loadedOut.DefaultOutbound)
	}
}

func TestLoadRulesTemplateAndBuild(t *testing.T) {
	dir := t.TempDir()
	rulesPath := filepath.Join(dir, "rules.yaml")
	outPath := filepath.Join(dir, "out.yaml")

	rulesYAML := `route_groups:
  - name: BY-RU-Direct
    enabled: true
    outbound: direct
    routes:
      - match:
          domain_suffix: [".by", ".ru"]
        outbound: direct
      - match:
          geosite: ["by", "ru"]
        outbound: direct
      - match:
          geoip: ["by", "ru"]
        outbound: direct
  - name: Apps-Direct
    enabled: true
    outbound: direct
    routes:
      - match:
          process_names: ["dsh", "opencode"]
        outbound: direct
rule_profiles:
  - name: Custom
    enabled_groups: ["BY-RU-Direct", "Apps-Direct"]
    default_outbound: Proxy
    mode: rule
active_rule_profile: Custom
`
	if err := os.WriteFile(rulesPath, []byte(rulesYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	tpl, err := LoadRulesTemplate(rulesPath)
	if err != nil {
		t.Fatalf("LoadRulesTemplate failed: %v", err)
	}

	res := builder.Build(nil, []builder.TestedCandidate{
		{
			Candidate: sub.LoadedCandidate{
				SourceName: "feed",
				Tag:        "node1",
				Outbound: trectacore.OutboundConfig{
					Name: "node1",
					Type: "socks5",
					Addr: "198.51.100.3:1080",
				},
			},
			LatencyMS: 30,
		},
	}, builder.GroupOptions{
		DefaultToProxy: true,
		CustomRules:    tpl,
	})

	if err := MergeAndWriteYAML(outPath, res, MergeOptions{Fresh: true}); err != nil {
		t.Fatalf("MergeAndWriteYAML failed: %v", err)
	}
	cfg, err := Load(outPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.ActiveRuleProfile != "Custom" || len(cfg.RouteGroups) != 2 || cfg.RouteGroups[0].Name != "BY-RU-Direct" {
		t.Fatalf("unexpected loaded custom rules: profile=%q groups=%+v", cfg.ActiveRuleProfile, cfg.RouteGroups)
	}
	routes := cfg.RouteGroups[0].Routes
	if len(routes) != 3 || len(routes[1].Match.GeoSite) != 2 || routes[1].Match.GeoSite[0] != "by" || len(routes[2].Match.GeoIP) != 2 || routes[2].Match.GeoIP[1] != "ru" {
		t.Fatalf("expected geosite/geoip YAML round-trip in BY-RU-Direct routes, got %+v", routes)
	}
}
