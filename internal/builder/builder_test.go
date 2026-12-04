package builder

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/baibeicha/trecta/internal/sub"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/router"
)

func TestCanonicalKeyAndDeduplicate(t *testing.T) {
	cands := []sub.LoadedCandidate{
		{
			SourceName: "feed1",
			Tag:        "US-empty-fp",
			Outbound: trectacore.OutboundConfig{
				Name:        "US-empty-fp",
				Type:        "vless",
				Addr:        "38.145.220.193:443",
				UUID:        "11111111-1111-1111-1111-111111111111",
				Transport:   "raw",
				ServerName:  "yahoo.com",
				PublicKey:   "PUBKEY",
				ShortID:     "01",
				Fingerprint: "",
			},
		},
		{
			SourceName: "feed1",
			Tag:        "US-random-fp",
			Outbound: trectacore.OutboundConfig{
				Name:        "US-random-fp",
				Type:        "vless",
				Addr:        "38.145.220.193:443",
				UUID:        "11111111-1111-1111-1111-111111111111",
				Transport:   "tcp",
				ServerName:  "yahoo.com",
				PublicKey:   "PUBKEY",
				ShortID:     "01",
				Fingerprint: "random",
			},
		},
		{
			SourceName: "feed2",
			Tag:        "US-chrome-fp",
			Outbound: trectacore.OutboundConfig{
				Name:        "US-chrome-fp",
				Type:        "vless",
				Addr:        "38.145.220.193:443",
				UUID:        "11111111-1111-1111-1111-111111111111",
				Transport:   "tcp",
				ServerName:  "yahoo.com",
				PublicKey:   "PUBKEY",
				ShortID:     "01",
				Fingerprint: "chrome",
			},
		},
		{
			SourceName: "feed2",
			Tag:        "SS-1",
			Outbound: trectacore.OutboundConfig{
				Name:     "SS-1",
				Type:     "shadowsocks",
				Addr:     "198.51.100.10:8388",
				Method:   "aes-256-gcm",
				Password: "secret",
			},
		},
		{
			SourceName: "feed2",
			Tag:        "SS-1-dup",
			Outbound: trectacore.OutboundConfig{
				Name:     "SS-1-dup",
				Type:     "ss",
				Addr:     "198.51.100.10:8388",
				Method:   "AES-256-GCM",
				Password: "secret",
			},
		},
	}

	kept, dropped := Deduplicate(cands)
	if dropped != 3 {
		t.Fatalf("expected 3 dropped duplicates, got %d", dropped)
	}
	if len(kept) != 2 {
		t.Fatalf("expected 2 kept candidates, got %d", len(kept))
	}
	if kept[0].Outbound.Fingerprint != "chrome" {
		t.Fatalf("expected best VLESS duplicate with fingerprint=chrome, got %q", kept[0].Outbound.Fingerprint)
	}
}

func startMockHTTPProxy(t *testing.T, delay time.Duration) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delay > 0 {
			time.Sleep(delay)
		}
		if r.Method == http.MethodConnect {
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "hijack unsupported", http.StatusInternalServerError)
				return
			}
			dest, err := net.DialTimeout("tcp", r.Host, 2*time.Second)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				_ = dest.Close()
				return
			}
			_, _ = conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
			go func() {
				defer conn.Close()
				defer dest.Close()
				_, _ = io.Copy(dest, conn)
			}()
			go func() {
				defer conn.Close()
				defer dest.Close()
				_, _ = io.Copy(conn, dest)
			}()
			return
		}

		resp, err := http.Get(r.URL.String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vv := range resp.Header {
			for _, v := range vv {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

func TestProbeCandidatesWithMockHTTPProxies(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()

	fastAddr := startMockHTTPProxy(t, 0)
	slowAddr := startMockHTTPProxy(t, 250*time.Millisecond)

	// Closed port for failure test
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := ln.Addr().String()
	_ = ln.Close()

	cands := []sub.LoadedCandidate{
		{SourceName: "local", Tag: "fast", Outbound: trectacore.OutboundConfig{Name: "fast", Type: "http", Addr: fastAddr}},
		{SourceName: "local", Tag: "slow", Outbound: trectacore.OutboundConfig{Name: "slow", Type: "http", Addr: slowAddr}},
		{SourceName: "local", Tag: "dead", Outbound: trectacore.OutboundConfig{Name: "dead", Type: "http", Addr: deadAddr}},
	}

	summary := ProbeCandidates(context.Background(), cands, ProbeOptions{
		Concurrency: 4,
		Timeout:     2 * time.Second,
		TestURL:     target.URL,
		MaxLatency:  120 * time.Millisecond,
		PrecheckTCP: true,
	})

	if summary.TotalParsed != 3 {
		t.Fatalf("expected TotalParsed=3, got %d", summary.TotalParsed)
	}
	if summary.ProbeFailed != 1 {
		t.Fatalf("expected ProbeFailed=1, got %d", summary.ProbeFailed)
	}
	if summary.SlowRemoved != 1 {
		t.Fatalf("expected SlowRemoved=1, got %d", summary.SlowRemoved)
	}
	if len(summary.Kept) != 1 || summary.Kept[0].Candidate.Tag != "fast" {
		t.Fatalf("expected only 'fast' to survive, got %+v", summary.Kept)
	}

	// Verify SkipCheck mode with TopN
	skipSummary := ProbeCandidates(context.Background(), cands, ProbeOptions{
		SkipCheck: true,
		TopN:      2,
	})
	if len(skipSummary.Kept) != 2 || skipSummary.TruncatedByTop != 1 {
		t.Fatalf("unexpected SkipCheck summary: %+v", skipSummary)
	}
}

func TestBuildGroupsPreservesManualAndSeedsRules(t *testing.T) {
	existing := &trectacore.Config{
		Version:         1,
		DefaultOutbound: "direct",
		Outbounds: []trectacore.OutboundConfig{
			{Name: "direct", Type: "direct"},
			{Name: "block", Type: "block"},
			{Name: "my-http", Type: "http", Addr: "127.0.0.1:8888"},
			{Name: "my-pool", Type: "pool", Pool: &trectacore.PoolConfig{Strategy: "least-latency", Members: []string{"my-http"}}},
		},
	}

	kept := []TestedCandidate{
		{
			Candidate: sub.LoadedCandidate{
				SourceName: "tg",
				Tag:        "DE-1",
				Outbound:   trectacore.OutboundConfig{Name: "DE-1", Type: "vless", Addr: "1.1.1.1:443"},
			},
			LatencyMS: 45,
		},
		{
			Candidate: sub.LoadedCandidate{
				SourceName: "tg",
				Tag:        "NL-1",
				Outbound:   trectacore.OutboundConfig{Name: "NL-1", Type: "shadowsocks", Addr: "2.2.2.2:8388"},
			},
			LatencyMS: 75,
		},
	}

	res := Build(existing, kept, GroupOptions{
		Prefix:         "pub:",
		GroupBy:        "both",
		WithRules:      true,
		DefaultToProxy: true,
	})

	if len(res.PublicNodes) != 2 {
		t.Fatalf("expected 2 public nodes, got %d", len(res.PublicNodes))
	}
	if res.PublicNodes[0].Candidate.Outbound.Name != "pub:DE-1" {
		t.Fatalf("expected pub:DE-1, got %q", res.PublicNodes[0].Candidate.Outbound.Name)
	}
	if res.GeneratedPersonal {
		t.Fatalf("expected GeneratedPersonal=false because my-pool already exists")
	}
	if !res.SeededRules || len(res.RouteGroups) < 5 || len(res.RuleProfiles) < 4 {
		t.Fatalf("expected seeded route groups and profiles, got groups=%d profiles=%d", len(res.RouteGroups), len(res.RuleProfiles))
	}
	if res.DefaultOutbound != "Proxy" {
		t.Fatalf("expected DefaultOutbound=Proxy, got %q", res.DefaultOutbound)
	}

	var proxyPool *trectacore.OutboundConfig
	for i := range res.Pools {
		if res.Pools[i].Name == "Proxy" {
			proxyPool = &res.Pools[i]
			break
		}
	}
	if proxyPool == nil || proxyPool.Pool == nil {
		t.Fatalf("expected Proxy pool to be created")
	}
	if proxyPool.Pool.Selected != "Auto-Best" {
		t.Fatalf("expected Proxy.Selected=Auto-Best, got %q", proxyPool.Pool.Selected)
	}
	if !containsString(proxyPool.Pool.Members, "my-pool") || !containsString(proxyPool.Pool.Members, "Public-VLESS") || !containsString(proxyPool.Pool.Members, "Public-SS") || !containsString(proxyPool.Pool.Members, "Src-tg") {
		t.Fatalf("unexpected Proxy members: %v", proxyPool.Pool.Members)
	}
}

func TestDefaultRouteGroupsSeparateGeoAndDomainRules(t *testing.T) {
	groups := defaultRouteGroups("Proxy", "Personal")
	byName := make(map[string]trectacore.RouteGroupConfig, len(groups))
	for _, g := range groups {
		byName[g.Name] = g
		for i, rc := range g.Routes {
			m := rc.Match
			predicates := 0
			if len(m.DestCIDRs) > 0 {
				predicates++
			}
			if len(m.DomainSuffix) > 0 {
				predicates++
			}
			if len(m.GeoIP) > 0 {
				predicates++
			}
			if len(m.GeoSite) > 0 {
				predicates++
			}
			if predicates != 1 {
				t.Fatalf("group %q rule[%d] must have exactly 1 match predicate (so OR semantics apply), got %d: %+v", g.Name, i, predicates, m)
			}
		}
	}

	if len(byName["Private-Local"].Routes) != 4 {
		t.Fatalf("expected 4 Private-Local rules, got %d", len(byName["Private-Local"].Routes))
	}
	for _, name := range []string{"RU-Direct", "Telegram"} {
		if len(byName[name].Routes) != 3 {
			t.Fatalf("expected 3 rules in %s, got %d", name, len(byName[name].Routes))
		}
	}
	for _, name := range []string{"AI-Services", "Dev-Tools", "Ads-Block"} {
		if len(byName[name].Routes) != 2 {
			t.Fatalf("expected 2 rules in %s, got %d", name, len(byName[name].Routes))
		}
	}

	// Verify independent matching inside trectacore.Engine (domain OR geosite OR geoip).
	cfg := trectacore.DefaultConfig()
	falseVal := false
	cfg.Geo.ResolveForGeoIP = &falseVal
	cfg.SSRF.AllowCIDRs = []string{"127.0.0.1/32"}
	cfg.Outbounds = []trectacore.OutboundConfig{
		{Name: "direct", Type: "direct"},
		{Name: "block", Type: "block"},
		{Name: "Proxy", Type: "direct"},
		{Name: "Personal", Type: "direct"},
		{Name: "Fallback", Type: "direct"},
	}
	cfg.RouteGroups = groups
	for i := range cfg.RouteGroups {
		cfg.RouteGroups[i].Enabled = true
	}
	cfg.DefaultOutbound = "Fallback"

	eng, err := trectacore.New(cfg)
	if err != nil {
		t.Fatalf("trectacore.New: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	cases := []struct {
		host      string
		wantOut   string
		wantGroup string
	}{
		{"api.openai.com", "Proxy", "AI-Services"},
		{"oaistatic.com", "Proxy", "AI-Services"},
		{"api.telegram.org", "Proxy", "Telegram"},
		{"telegra.ph", "Proxy", "Telegram"},
		{"vk.com", "direct", "RU-Direct"},
		{"app.internal", "direct", "Private-Local"},
		{"127.0.0.1", "direct", "Private-Local"},
		{"raw.githubusercontent.com", "Personal", "Dev-Tools"},
		{"ghcr.io", "Personal", "Dev-Tools"},
		{"pagead2.googlesyndication.com", "block", "Ads-Block"},
		{"static.criteo.com", "block", "Ads-Block"},
		{"unmatched.notreal.xyz", "Fallback", ""},
	}
	for _, tc := range cases {
		exp := eng.ExplainRoute(router.Input{Host: tc.host, Port: 443, Network: "tcp", Protocol: "https"})
		if exp.TargetOutbound != tc.wantOut || exp.MatchedRuleGroup != tc.wantGroup {
			t.Errorf("ExplainRoute(%q) = (out=%q, group=%q), want (out=%q, group=%q)", tc.host, exp.TargetOutbound, exp.MatchedRuleGroup, tc.wantOut, tc.wantGroup)
		}
	}
}
