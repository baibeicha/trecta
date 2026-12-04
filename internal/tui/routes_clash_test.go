package tui

import (
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/pool"
	"github.com/baibeicha/trectacore/router"
)

func sampleClashSnapshot() daemon.RoutesSnapshot {
	return daemon.RoutesSnapshot{
		Mode:              trectacore.ModeRule,
		DefaultOutbound:   "Proxy",
		ActiveRuleProfile: "Balanced",
		Outbounds: []trectacore.OutboundConfig{
			{
				Name: "Proxy",
				Type: "pool",
				Pool: &trectacore.PoolConfig{
					Strategy: "select",
					Members:  []string{"Public-VLESS", "Public-SS"},
				},
			},
			{
				Name: "Auto-Best",
				Type: "pool",
				Pool: &trectacore.PoolConfig{
					Strategy: "url-test",
					Members:  []string{"Public-VLESS", "Public-SS"},
				},
			},
			{Name: "Public-VLESS", Type: "vless", Addr: "1.2.3.4:443"},
			{Name: "Public-SS", Type: "shadowsocks", Addr: "5.6.7.8:8388"},
			{Name: "direct", Type: "direct"},
			{Name: "block", Type: "block"},
		},
		GroupStatuses: map[string]pool.PoolStatus{
			"Proxy": {
				Leader: "Public-VLESS",
				Members: []pool.MemberHealth{
					{Name: "Public-VLESS", Healthy: true},
					{Name: "Public-SS", Healthy: true},
				},
			},
			"Auto-Best": {
				Leader: "Public-SS",
				Members: []pool.MemberHealth{
					{Name: "Public-VLESS", Healthy: true},
					{Name: "Public-SS", Healthy: true},
				},
			},
		},
		RouteGroups: []trectacore.RouteGroupConfig{
			{
				Name:     "Ads-Block",
				Enabled:  true,
				Outbound: "block",
				Routes: []trectacore.RouteConfig{
					{Match: trectacore.MatchRule{DomainSuffix: []string{".doubleclick.net"}}},
					{Match: trectacore.MatchRule{DomainSuffix: []string{".googlesyndication.com"}}},
				},
			},
			{
				Name:     "AI-Tools",
				Enabled:  false,
				Outbound: "Proxy",
				Routes: []trectacore.RouteConfig{
					{Match: trectacore.MatchRule{ExactDomains: []string{"api.openai.com"}}},
				},
			},
		},
		RuleProfiles: []trectacore.RuleProfileConfig{
			{Name: "Balanced", Description: "Default balanced profile"},
			{Name: "All-Proxy", Description: "Route all traffic via Proxy"},
			{Name: "Direct-Bypass", Description: "Bypass proxy"},
		},
		Routes: []trectacore.RouteConfig{
			{Match: trectacore.MatchRule{DomainSuffix: []string{".example.org"}}, Outbound: "direct"},
		},
		Latencies: map[string]trectacore.ProbeResult{
			"Public-VLESS": {Outbound: "Public-VLESS", OK: true, LatencyMS: 38, CheckedAt: time.Now()},
			"Public-SS":    {Outbound: "Public-SS", OK: true, LatencyMS: 185, CheckedAt: time.Now()},
		},
	}
}

func assertNoEmoji(t *testing.T, s string) {
	t.Helper()
	for _, r := range s {
		if (r >= 0x1F300 && r <= 0x1FAFF) || (r >= 0x2600 && r <= 0x27BF) || unicode.Is(unicode.So, r) {
			// Allow standard geometric/box symbols used by diagram_view (like ▸ ● ○ ◉ ◈) only if not emoji,
			// but strictly reject all emoji blocks.
			if (r >= 0x1F300 && r <= 0x1FAFF) || (r >= 0x2600 && r <= 0x27BF) {
				t.Fatalf("unexpected emoji rune %q (U+%04X) in rendered TUI output", r, r)
			}
		}
	}
}

func TestRoutesClashThreeModeSwitching(t *testing.T) {
	rs := newRoutesScreen(nil, nil)
	_, _ = rs.Update(routesMsg{routes: sampleClashSnapshot()})

	if rs.viewMode != routesViewProxies {
		t.Fatalf("expected default viewMode to be routesViewProxies (0), got %d", rs.viewMode)
	}

	buf := buffer.NewBuffer(120, 32)
	rs.View(&tea.Frame{Buffer: buf})
	if rs.hdrRulesBtn.IsEmpty() || rs.hdrDiagramBtn.IsEmpty() || rs.hdrProxiesBtn.IsEmpty() {
		t.Fatalf("expected header sub-view pills to have non-empty hit rects")
	}

	// Click [2] Rules pill
	_, _ = rs.Update(tea.MouseMsg{Mouse: input.Mouse{
		X: rs.hdrRulesBtn.X + 1, Y: rs.hdrRulesBtn.Y,
		Button: input.MouseLeft, Action: input.MousePress,
	}})
	if rs.viewMode != routesViewRules {
		t.Fatalf("expected clicking [2] Rules pill to switch to routesViewRules, got %d", rs.viewMode)
	}

	// Click [3] Diagram pill
	rs.View(&tea.Frame{Buffer: buf})
	_, _ = rs.Update(tea.MouseMsg{Mouse: input.Mouse{
		X: rs.hdrDiagramBtn.X + 1, Y: rs.hdrDiagramBtn.Y,
		Button: input.MouseLeft, Action: input.MousePress,
	}})
	if rs.viewMode != routesViewDiagram {
		t.Fatalf("expected clicking [3] Diagram pill to switch to routesViewDiagram, got %d", rs.viewMode)
	}

	// Press '1' to return to Proxies, '2' to Rules, '3' to Diagram
	_, _ = rs.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: '1'}})
	if rs.viewMode != routesViewProxies {
		t.Fatalf("expected '1' to switch to routesViewProxies, got %d", rs.viewMode)
	}
	_, _ = rs.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: '2'}})
	if rs.viewMode != routesViewRules {
		t.Fatalf("expected '2' to switch to routesViewRules, got %d", rs.viewMode)
	}
	_, _ = rs.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: '3'}})
	if rs.viewMode != routesViewDiagram {
		t.Fatalf("expected '3' to switch to routesViewDiagram, got %d", rs.viewMode)
	}
}

func TestRoutesClashProxiesSelectMemberCard(t *testing.T) {
	var selectedGroup, selectedMember string
	rs := newRoutesScreen(nil, nil)
	rs.SetPhase3Handlers(nil, nil, func(group, member string) error {
		selectedGroup = group
		selectedMember = member
		return nil
	}, nil, nil, nil)
	_, _ = rs.Update(routesMsg{routes: sampleClashSnapshot()})

	buf := buffer.NewBuffer(120, 32)
	rs.View(&tea.Frame{Buffer: buf})

	if len(rs.proxies.cardRects) < 2 {
		t.Fatalf("expected at least 2 node cards in select group, got %d", len(rs.proxies.cardRects))
	}
	secondCard := rs.proxies.cardRects[1]
	if secondCard.rect.IsEmpty() {
		t.Fatalf("expected non-empty rect for second card")
	}

	// Click second card ("Public-SS") inside "Proxy" (strategy=select)
	_, _ = rs.Update(tea.MouseMsg{Mouse: input.Mouse{
		X: secondCard.rect.X + 1, Y: secondCard.rect.Y + 1,
		Button: input.MouseLeft, Action: input.MousePress,
	}})
	if selectedGroup != "Proxy" || selectedMember != "Public-SS" {
		t.Fatalf("expected onSelectMember(Proxy, Public-SS), got (%q, %q)", selectedGroup, selectedMember)
	}
}

func TestRoutesClashRulesGroupToggleOutboundAndProfile(t *testing.T) {
	var toggledName, toggledOutbound string
	var toggledEnabled bool
	var activatedProfile string

	rs := newRoutesScreen(nil, nil)
	rs.SetRuleGroupHandlers(
		func(name string, enabled bool, outbound string) error {
			toggledName = name
			toggledEnabled = enabled
			toggledOutbound = outbound
			return nil
		},
		func(profile string) error {
			activatedProfile = profile
			return nil
		},
	)
	_, _ = rs.Update(routesMsg{routes: sampleClashSnapshot()})
	rs.setViewMode(routesViewRules)

	buf := buffer.NewBuffer(120, 32)
	rs.View(&tea.Frame{Buffer: buf})

	// Space toggles first RouteGroup ("Ads-Block", currently enabled=true -> false)
	_, _ = rs.Update(tea.KeyMsg{Key: input.Key{Type: input.KeySpace}})
	if toggledName != "Ads-Block" || toggledEnabled != false || toggledOutbound != "block" {
		t.Fatalf("expected Space to toggle Ads-Block to disabled, got (%q, %v, %q)", toggledName, toggledEnabled, toggledOutbound)
	}

	// 'o' cycles outbound of first RouteGroup
	_, _ = rs.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: 'o'}})
	if toggledName != "Ads-Block" || toggledOutbound == "block" || toggledOutbound == "" {
		t.Fatalf("expected 'o' to cycle Ads-Block outbound away from 'block', got %q", toggledOutbound)
	}

	// Click second profile pill ("All-Proxy")
	if len(rs.rules.profilePills) < 2 {
		t.Fatalf("expected at least 2 profile pills, got %d", len(rs.rules.profilePills))
	}
	p2 := rs.rules.profilePills[1]
	_, _ = rs.Update(tea.MouseMsg{Mouse: input.Mouse{
		X: p2.rect.X + 1, Y: p2.rect.Y,
		Button: input.MouseLeft, Action: input.MousePress,
	}})
	if activatedProfile != "All-Proxy" {
		t.Fatalf("expected clicking profile pill to activate All-Proxy, got %q", activatedProfile)
	}

	// ']' steps to next profile
	_, _ = rs.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: ']'}})
	if activatedProfile != "Direct-Bypass" {
		t.Fatalf("expected ']' to step to Direct-Bypass, got %q", activatedProfile)
	}
}

func TestRoutesClashRenderResponsiveAndNoEmoji(t *testing.T) {
	rs := newRoutesScreen(nil, nil)
	_, _ = rs.Update(routesMsg{routes: sampleClashSnapshot()})

	sizes := [][2]int{{80, 24}, {140, 40}}
	modes := []int{routesViewProxies, routesViewRules, routesViewDiagram}
	for _, sz := range sizes {
		for _, mode := range modes {
			rs.setViewMode(mode)
			buf := buffer.NewBuffer(sz[0], sz[1])
			rs.View(&tea.Frame{Buffer: buf})
			txt := renderRectText(buf, sz[0], sz[1])
			assertNoEmoji(t, txt)
			if mode == routesViewProxies && !strings.Contains(txt, "Proxy Groups") {
				t.Fatalf("expected Proxy Groups in %dx%d Proxies view", sz[0], sz[1])
			}
			if mode == routesViewRules && !strings.Contains(txt, "Rule Groups") {
				t.Fatalf("expected Rule Groups in %dx%d Rules view", sz[0], sz[1])
			}
		}
	}
}

func TestRoutesClashGeoIPAndGeoSiteRulesView(t *testing.T) {
	snap := sampleClashSnapshot()
	snap.RouteGroups = append(snap.RouteGroups, trectacore.RouteGroupConfig{
		Name:     "Geo-Services",
		Enabled:  true,
		Outbound: "Proxy",
		Routes: []trectacore.RouteConfig{
			{Match: trectacore.MatchRule{GeoSite: []string{"youtube"}}},
			{Match: trectacore.MatchRule{GeoIP: []string{"private"}}, Outbound: "direct"},
		},
	})
	snap.Routes = []trectacore.RouteConfig{
		{
			Match: trectacore.MatchRule{
				GeoSite: []string{"github"},
				GeoIP:   []string{"by", "ru"},
			},
			Outbound: "direct",
		},
	}

	rs := newRoutesScreen(nil, nil)
	_, _ = rs.Update(routesMsg{routes: snap})
	rs.setViewMode(routesViewRules)

	// Select "Geo-Services" group (index 2).
	_, _ = rs.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyDown}})
	_, _ = rs.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyDown}})
	buf := buffer.NewBuffer(140, 36)
	rs.View(&tea.Frame{Buffer: buf})
	txt := renderRectText(buf, 140, 36)
	assertNoEmoji(t, txt)

	for _, want := range []string{"geosite:github | geoip:by,ru -> direct", "geosite:youtube", "geoip:private"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("expected Rules view to contain %q, got:\n%s", want, txt)
		}
	}

	// Move down to custom route #1 and verify Rules Inspector displays GeoSite and GeoIP lines.
	_, _ = rs.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyDown}})
	buf = buffer.NewBuffer(140, 36)
	rs.View(&tea.Frame{Buffer: buf})
	txt = renderRectText(buf, 140, 36)
	assertNoEmoji(t, txt)
	for _, want := range []string{"GeoSite: github", "GeoIP: by, ru"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("expected Rules Inspector to contain %q, got:\n%s", want, txt)
		}
	}

	// Verify Detail Modal renders GeoIP & GeoSite rows cleanly.
	dm := newRouteDetailModal(0, snap.Routes[0])
	dbuf := buffer.NewBuffer(100, 32)
	dm.View(&tea.Frame{Buffer: dbuf})
	dtxt := renderRectText(dbuf, 100, 32)
	assertNoEmoji(t, dtxt)
	if !strings.Contains(dtxt, "GeoIP:") || !strings.Contains(dtxt, "by, ru") || !strings.Contains(dtxt, "GeoSite:") || !strings.Contains(dtxt, "github") {
		t.Fatalf("expected Route Detail Modal to render GeoIP and GeoSite fields, got:\n%s", dtxt)
	}

	// Verify Diagram View renders Geo card title and match summary.
	rs.setViewMode(routesViewDiagram)
	gbuf := buffer.NewBuffer(140, 36)
	rs.View(&tea.Frame{Buffer: gbuf})
	gtxt := renderRectText(gbuf, 140, 36)
	assertNoEmoji(t, gtxt)
	for _, want := range []string{"#1 · Geo", "geosite:github, geoip:by"} {
		if !strings.Contains(gtxt, want) {
			t.Fatalf("expected Diagram view to contain %q, got:\n%s", want, gtxt)
		}
	}

	// Verify formatMatchSummary helper.
	summary := formatMatchSummary(trectacore.MatchRule{GeoSite: []string{"openai"}, GeoIP: []string{"us"}})
	if !strings.Contains(summary, "geosite:openai") || !strings.Contains(summary, "geoip:us") {
		t.Fatalf("expected formatMatchSummary to include geosite and geoip, got %q", summary)
	}
}

func TestRouteEditModalGeoIPAndGeoSiteRoundTrip(t *testing.T) {
	// Verify every preset keeps predicates cleanly separated (never mixes ANDed domain/geo fields).
	for _, p := range routePresets {
		nonEmptyKinds := 0
		if len(p.exactDomains) > 0 {
			nonEmptyKinds++
		}
		if len(p.domainSuffix) > 0 {
			nonEmptyKinds++
		}
		if len(p.geoIP) > 0 {
			nonEmptyKinds++
		}
		if len(p.geoSite) > 0 {
			nonEmptyKinds++
		}
		if nonEmptyKinds > 1 {
			t.Fatalf("preset %q mixes %d ANDed predicate kinds; presets must not AND incompatible criteria", p.name, nonEmptyKinds)
		}
	}

	// 1. Round-trip edit of an existing route with GeoIP and GeoSite.
	orig := trectacore.RouteConfig{
		Outbound: "Proxy",
		Match: trectacore.MatchRule{
			GeoIP:   []string{"by", "ru"},
			GeoSite: []string{"youtube", "github"},
		},
	}
	var saved trectacore.RouteConfig
	m := newRouteEditModal(false, orig, []string{"direct", "Proxy", "block"}, func(r trectacore.RouteConfig) error {
		saved = r
		return nil
	})
	mbuf := buffer.NewBuffer(100, 30)
	m.View(&tea.Frame{Buffer: mbuf})
	mtxt := renderRectText(mbuf, 100, 30)
	assertNoEmoji(t, mtxt)
	for _, want := range []string{"GeoIP (CSV)", "GeoSite (CSV)", "by, ru", "youtube, github"} {
		if !strings.Contains(mtxt, want) {
			t.Fatalf("expected editor modal to render %q, got:\n%s", want, mtxt)
		}
	}

	geoIPIdx := -1
	geoSiteIdx := -1
	for i, f := range m.fields {
		switch f.key {
		case "geoip":
			geoIPIdx = i
		case "geosite":
			geoSiteIdx = i
		}
	}
	if geoIPIdx < 0 || geoSiteIdx < 0 {
		t.Fatalf("expected geoip and geosite fields in route editor modal")
	}

	// Navigate to geoip field, clear with Ctrl+U, type "private".
	for m.focused != geoIPIdx {
		_, _ = m.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyDown}})
	}
	_, _ = m.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: 'u', Mod: input.ModCtrl}})
	for _, r := range "private" {
		_, _ = m.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: r}})
	}

	// Navigate to geosite field, clear with Ctrl+U, type "telegram, openai".
	for m.focused != geoSiteIdx {
		_, _ = m.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyDown}})
	}
	_, _ = m.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: 'u', Mod: input.ModCtrl}})
	for _, r := range "telegram, openai" {
		if r == ' ' {
			_, _ = m.Update(tea.KeyMsg{Key: input.Key{Type: input.KeySpace}})
		} else {
			_, _ = m.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: r}})
		}
	}

	_, _ = m.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyEnter}})
	if !slices.Equal(saved.Match.GeoIP, []string{"private"}) {
		t.Fatalf("expected saved GeoIP [private], got %v", saved.Match.GeoIP)
	}
	if !slices.Equal(saved.Match.GeoSite, []string{"telegram", "openai"}) {
		t.Fatalf("expected saved GeoSite [telegram openai], got %v", saved.Match.GeoSite)
	}

	// 2. Preset cycling: custom -> BY + RU (GeoSite) -> BY + RU (GeoIP), verifying clean field replacement.
	var savedPreset trectacore.RouteConfig
	m2 := newRouteEditModal(true, trectacore.RouteConfig{}, []string{"direct", "Proxy"}, func(r trectacore.RouteConfig) error {
		savedPreset = r
		return nil
	})
	_, _ = m2.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyDown}}) // focus "preset"
	_, _ = m2.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRight}})
	fmap := fieldsToMap(m2.fields)
	if fmap["preset"].value != "BY + RU (GeoSite)" || fmap["geosite"].value != "by, ru" || fmap["geoip"].value != "" {
		t.Fatalf("unexpected fields after GeoSite preset: preset=%q geosite=%q geoip=%q", fmap["preset"].value, fmap["geosite"].value, fmap["geoip"].value)
	}

	_, _ = m2.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRight}})
	fmap = fieldsToMap(m2.fields)
	if fmap["preset"].value != "BY + RU (GeoIP)" || fmap["geoip"].value != "by, ru" || fmap["geosite"].value != "" {
		t.Fatalf("unexpected fields after GeoIP preset switch: preset=%q geoip=%q geosite=%q", fmap["preset"].value, fmap["geoip"].value, fmap["geosite"].value)
	}

	_, _ = m2.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyEnter}})
	if !slices.Equal(savedPreset.Match.GeoIP, []string{"by", "ru"}) || len(savedPreset.Match.GeoSite) != 0 || len(savedPreset.Match.DomainSuffix) != 0 {
		t.Fatalf("unexpected saved preset route: %+v", savedPreset.Match)
	}
}

func TestRoutesScreenExplainDestIPGroupAndCloneSnapshot(t *testing.T) {
	rs := newRoutesScreen(nil, nil)
	rs.SetPhase3Handlers(nil, func(in router.Input) (trectacore.RouteExplanation, error) {
		return trectacore.RouteExplanation{
			Mode:             trectacore.ModeRule,
			Allowed:          true,
			MatchedRuleIndex: 2,
			MatchedRuleGroup: "BY-RU-Direct",
			TargetOutbound:   "direct",
			DestIP:           "178.124.128.1",
		}, nil
	}, nil, nil, nil, nil)

	modal := rs.openExplainRouteModal()
	if modal == nil {
		t.Fatal("expected non-nil explain modal")
	}
	_, _ = modal.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyEnter}})
	if !strings.Contains(rs.statusNote, "group=BY-RU-Direct") || !strings.Contains(rs.statusNote, "ip=178.124.128.1") {
		t.Fatalf("expected Explain statusNote to include MatchedRuleGroup and DestIP, got %q", rs.statusNote)
	}

	orig := daemon.RoutesSnapshot{
		Routes: []trectacore.RouteConfig{
			{Match: trectacore.MatchRule{GeoIP: []string{"ru"}, GeoSite: []string{"youtube"}}, Outbound: "direct"},
		},
		RouteGroups: []trectacore.RouteGroupConfig{
			{
				Name: "Geo",
				Routes: []trectacore.RouteConfig{
					{Match: trectacore.MatchRule{GeoIP: []string{"by"}, GeoSite: []string{"github"}}},
				},
			},
		},
	}
	cp := cloneSnapshot(orig)
	cp.Routes[0].Match.GeoIP[0] = "us"
	cp.Routes[0].Match.GeoSite[0] = "openai"
	cp.RouteGroups[0].Routes[0].Match.GeoIP[0] = "de"
	cp.RouteGroups[0].Routes[0].Match.GeoSite[0] = "ads"

	if orig.Routes[0].Match.GeoIP[0] != "ru" || orig.Routes[0].Match.GeoSite[0] != "youtube" {
		t.Fatalf("cloneSnapshot mutated orig.Routes match slices: %+v", orig.Routes[0].Match)
	}
	if orig.RouteGroups[0].Routes[0].Match.GeoIP[0] != "by" || orig.RouteGroups[0].Routes[0].Match.GeoSite[0] != "github" {
		t.Fatalf("cloneSnapshot mutated orig.RouteGroups match slices: %+v", orig.RouteGroups[0].Routes[0].Match)
	}
}
