package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trectacore"
)

func TestRuleGroupsAndProfilesControlAPIAndPersistence(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "trecta.yaml")
	const yamlCfg = `trecta:
  version: 1
  mode: rule
  default_outbound: direct
`
	if err := os.WriteFile(cfgPath, []byte(yamlCfg), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	cfg.RouteGroups = []trectacore.RouteGroupConfig{
		{
			Name:        "ads",
			Description: "Block ad domains",
			Enabled:     false,
			Outbound:    "block",
			Routes: []trectacore.RouteConfig{
				{Match: trectacore.MatchRule{DomainSuffix: []string{"ads.example.com"}}},
			},
		},
		{
			Name:        "work",
			Description: "Work domains",
			Enabled:     true,
			Outbound:    "direct",
			Routes: []trectacore.RouteConfig{
				{Match: trectacore.MatchRule{DomainSuffix: []string{"corp.example.com"}}},
			},
		},
	}
	cfg.RuleProfiles = []trectacore.RuleProfileConfig{
		{
			Name:            "strict",
			Description:     "Enable ads blocking",
			EnabledGroups:   []string{"ads", "work"},
			GroupOutbounds:  map[string]string{"ads": "block", "work": "direct"},
			DefaultOutbound: "direct",
			Mode:            trectacore.ModeRule,
		},
		{
			Name:            "open",
			Description:     "Disable all groups",
			EnabledGroups:   nil,
			DefaultOutbound: "direct",
			Mode:            trectacore.ModeDirect,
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

	// 1. GET /api/v1/routes returns route_groups and rule_profiles.
	resp, err := http.Get(baseURL + "/api/v1/routes")
	if err != nil {
		t.Fatalf("GET /api/v1/routes: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/routes status = %d, want 200", resp.StatusCode)
	}
	var snap RoutesSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode /api/v1/routes: %v", err)
	}
	if len(snap.RouteGroups) != 2 || len(snap.RuleProfiles) != 2 {
		t.Fatalf("expected 2 route_groups and 2 rule_profiles, got %d / %d", len(snap.RouteGroups), len(snap.RuleProfiles))
	}

	// 2. POST /api/v1/rule-groups/{name}/toggle enables group and updates outbound.
	verBefore := d.ConfigVersion()
	toggleBody := []byte(`{"enabled":true,"outbound":"direct"}`)
	toggleResp, err := http.Post(baseURL+"/api/v1/rule-groups/ads/toggle", "application/json", bytes.NewReader(toggleBody))
	if err != nil {
		t.Fatalf("POST toggle: %v", err)
	}
	defer toggleResp.Body.Close()
	if toggleResp.StatusCode != http.StatusOK {
		t.Fatalf("POST toggle status = %d, want 200", toggleResp.StatusCode)
	}
	var toggledSnap RoutesSnapshot
	if err := json.NewDecoder(toggleResp.Body).Decode(&toggledSnap); err != nil {
		t.Fatalf("decode toggle response: %v", err)
	}
	if !toggledSnap.RouteGroups[0].Enabled || toggledSnap.RouteGroups[0].Outbound != "direct" {
		t.Fatalf("expected ads group enabled=true outbound=direct, got %+v", toggledSnap.RouteGroups[0])
	}
	if d.ConfigVersion() <= verBefore {
		t.Fatalf("expected ConfigVersion to bump after ToggleRuleGroup")
	}

	// Unknown group returns 400.
	badToggleResp, err := http.Post(baseURL+"/api/v1/rule-groups/missing/toggle", "application/json", bytes.NewReader(toggleBody))
	if err != nil {
		t.Fatalf("POST toggle missing: %v", err)
	}
	_ = badToggleResp.Body.Close()
	if badToggleResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing group, got %d", badToggleResp.StatusCode)
	}

	// 3. POST /api/v1/rule-profiles/activate applies profile and bumps ConfigVersion.
	verBefore = d.ConfigVersion()
	profBody := []byte(`{"profile":"strict"}`)
	profResp, err := http.Post(baseURL+"/api/v1/rule-profiles/activate", "application/json", bytes.NewReader(profBody))
	if err != nil {
		t.Fatalf("POST activate profile: %v", err)
	}
	defer profResp.Body.Close()
	if profResp.StatusCode != http.StatusOK {
		t.Fatalf("POST activate profile status = %d, want 200", profResp.StatusCode)
	}
	var profSnap RoutesSnapshot
	if err := json.NewDecoder(profResp.Body).Decode(&profSnap); err != nil {
		t.Fatalf("decode activate profile response: %v", err)
	}
	if profSnap.ActiveRuleProfile != "strict" {
		t.Fatalf("expected active_rule_profile=strict, got %q", profSnap.ActiveRuleProfile)
	}
	if !profSnap.RouteGroups[0].Enabled || profSnap.RouteGroups[0].Outbound != "block" {
		t.Fatalf("expected strict profile to set ads enabled=true outbound=block, got %+v", profSnap.RouteGroups[0])
	}
	if d.ConfigVersion() <= verBefore {
		t.Fatalf("expected ConfigVersion to bump after ActivateRuleProfile")
	}

	// Unknown profile returns 400.
	badProfResp, err := http.Post(baseURL+"/api/v1/rule-profiles/activate", "application/json", bytes.NewReader([]byte(`{"profile":"nope"}`)))
	if err != nil {
		t.Fatalf("POST activate missing profile: %v", err)
	}
	_ = badProfResp.Body.Close()
	if badProfResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing profile, got %d", badProfResp.StatusCode)
	}

	// 4. ApplyRoutesUpdate without RouteGroups/RuleProfiles/ActiveRuleProfile preserves them.
	patch := RoutesSnapshot{
		DefaultOutbound: profSnap.DefaultOutbound,
		SSRF:            profSnap.SSRF,
		Routes:          profSnap.Routes,
		Outbounds:       profSnap.Outbounds,
	}
	if err := d.ApplyRoutesUpdate(patch); err != nil {
		t.Fatalf("ApplyRoutesUpdate: %v", err)
	}
	afterPatch := d.RoutesInfo()
	if afterPatch.ActiveRuleProfile != "strict" || len(afterPatch.RouteGroups) != 2 || len(afterPatch.RuleProfiles) != 2 {
		t.Fatalf("ApplyRoutesUpdate did not preserve groups/profiles: %+v", afterPatch)
	}

	// 5. SaveRoutesOverride round-trip via config.Load.
	ovPath, err := d.SaveRoutesOverride()
	if err != nil {
		t.Fatalf("SaveRoutesOverride: %v", err)
	}
	if _, err := os.Stat(ovPath); err != nil {
		t.Fatalf("expected override file at %q: %v", ovPath, err)
	}

	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load after SaveRoutesOverride: %v", err)
	}
	if reloaded.ActiveRuleProfile != "strict" {
		t.Fatalf("reloaded ActiveRuleProfile = %q, want strict", reloaded.ActiveRuleProfile)
	}
	if len(reloaded.RouteGroups) != 2 || !reloaded.RouteGroups[0].Enabled || reloaded.RouteGroups[0].Outbound != "block" {
		t.Fatalf("reloaded RouteGroups mismatch: %+v", reloaded.RouteGroups)
	}
	if len(reloaded.RuleProfiles) != 2 || reloaded.RuleProfiles[0].Name != "strict" {
		t.Fatalf("reloaded RuleProfiles mismatch: %+v", reloaded.RuleProfiles)
	}
}
