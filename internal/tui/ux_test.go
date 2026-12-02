package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/pipeline"
)

func runeKey(r rune) tea.KeyMsg {
	return tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: r}}
}

func typeText(s *trafficScreen, text string) {
	for _, r := range text {
		_, _ = s.Update(runeKey(r))
	}
}

func TestTrafficScreenFilterAndPause(t *testing.T) {
	s := newTrafficScreen("test", nil)

	ev1 := pipeline.TrafficEvent{
		Request: pipeline.RequestMeta{
			ID:       "1",
			Protocol: "https",
			Method:   "GET",
			Host:     "api.ipify.org",
			Port:     443,
		},
		Outbound:   "my-http",
		StatusCode: 200,
		Duration:   15 * time.Millisecond,
	}
	ev2 := pipeline.TrafficEvent{
		Request: pipeline.RequestMeta{
			ID:          "2",
			Protocol:    "http",
			Method:      "POST",
			Host:        "example.com",
			Port:        80,
			ProcessName: "curl.exe",
		},
		Outbound:   "direct",
		StatusCode: 502,
		Duration:   42 * time.Millisecond,
	}

	_, _ = s.Update(trafficEventMsg{ev: ev1})
	_, _ = s.Update(trafficEventMsg{ev: ev2})
	if len(s.activeEvents()) != 2 {
		t.Fatalf("activeEvents len = %d, want 2", len(s.activeEvents()))
	}

	// Activate live filter with 'f'
	_, _ = s.Update(runeKey('f'))
	if !s.filterMode || !s.ConsumesKey(input.Key{Type: input.KeyRune, Rune: 'a'}) {
		t.Fatalf("expected filterMode=true and ConsumesKey=true after pressing 'f'")
	}

	typeText(s, "ipify")
	if s.filterText != "ipify" {
		t.Fatalf("filterText = %q, want ipify", s.filterText)
	}
	if len(s.activeEvents()) != 1 || s.activeEvents()[0].Request.Host != "api.ipify.org" {
		t.Fatalf("unexpected filtered events: %+v", s.activeEvents())
	}

	// Enter commits the filter text and exits typing mode while keeping filter active.
	_, _ = s.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyEnter}})
	if s.filterMode {
		t.Fatalf("expected filterMode=false after Enter")
	}
	if len(s.activeEvents()) != 1 {
		t.Fatalf("expected kept filter after Enter, got %d rows", len(s.activeEvents()))
	}

	// Pause toggle with Space
	_, _ = s.Update(tea.KeyMsg{Key: input.Key{Type: input.KeySpace}})
	if !s.paused {
		t.Fatalf("expected paused=true after Space")
	}
	_, _ = s.Update(tea.KeyMsg{Key: input.Key{Type: input.KeySpace}})
	if s.paused {
		t.Fatalf("expected paused=false after second Space")
	}

	// Re-open filter and press Esc to clear filter completely.
	_, _ = s.Update(runeKey('f'))
	_, _ = s.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyEsc}})
	if s.filterMode || s.filterText != "" || len(s.activeEvents()) != 2 {
		t.Fatalf("expected filter cleared on Esc, got mode=%v text=%q len=%d", s.filterMode, s.filterText, len(s.activeEvents()))
	}
}

func TestBuildEventCURL(t *testing.T) {
	got := buildEventCURL(pipeline.TrafficEvent{
		Request: pipeline.RequestMeta{
			Protocol: "https",
			Method:   "POST",
			Host:     "api.example.com",
			Port:     443,
			Path:     "/v1/items?q=a'b",
		},
	})
	if !strings.Contains(got, "https://api.example.com/v1/items?q=a") || !strings.Contains(got, "POST") {
		t.Fatalf("unexpected cURL command: %s", got)
	}

	gotHTTP := buildEventCURL(pipeline.TrafficEvent{
		Request: pipeline.RequestMeta{
			Protocol: "http",
			Host:     "127.0.0.1",
			Port:     8081,
			Path:     "/health",
		},
	})
	if !strings.Contains(gotHTTP, "http://127.0.0.1:8081/health") {
		t.Fatalf("unexpected custom-port HTTP cURL command: %s", gotHTTP)
	}
}

func TestRoutesScreenChainGraphRenderAndSave(t *testing.T) {
	s := newRoutesScreen(nil, nil)
	savedCalls := 0
	s.SetSaveHandler(func() (string, error) {
		savedCalls++
		return "trecta.yaml.routes.json", nil
	})

	snap := daemon.RoutesSnapshot{
		DefaultOutbound: "corp-chain",
		Outbounds: []trectacore.OutboundConfig{
			{
				Name:  "corp-chain",
				Type:  "chain",
				Chain: []string{"hop1", "hop2"},
			},
			{
				Name: "dag-edge",
				Type: "graph",
				Graph: &trectacore.GraphConfig{
					Entry: "edge1",
					Nodes: map[string]trectacore.GraphNodeConfig{
						"edge1": {Default: "direct"},
					},
				},
			},
		},
		Routes: []trectacore.RouteConfig{
			{
				Match:    trectacore.MatchRule{ProcessNames: []string{"chrome.exe"}, URLRegex: []string{"^https://"}},
				Outbound: "dag-edge",
			},
		},
	}

	_, _ = s.Update(routesMsg{routes: snap})

	buf := buffer.NewBuffer(160, 32)
	s.View(&tea.Frame{Buffer: buf})

	var rendered strings.Builder
	for y := 0; y < 32; y++ {
		for x := 0; x < 160; x++ {
			c := buf.Cell(x, y)
			if c != nil && c.Rune != 0 {
				rendered.WriteRune(c.Rune)
			} else {
				rendered.WriteRune(' ')
			}
		}
		rendered.WriteRune('\n')
	}
	text := rendered.String()
	if !strings.Contains(text, "chain: [hop1 -> hop2]") {
		t.Fatalf("expected rendered chain summary in Outbounds table, got:\n%s", text)
	}
	if !strings.Contains(text, "graph: edge1 (1 nodes)") {
		t.Fatalf("expected rendered graph summary in Outbounds table, got:\n%s", text)
	}

	_, _ = s.Update(runeKey('w'))
	if savedCalls != 1 || s.statusNote != "Saved: trecta.yaml.routes.json" {
		t.Fatalf("unexpected save state: calls=%d note=%q err=%q", savedCalls, s.statusNote, s.loadErr)
	}

	s.SetSaveHandler(func() (string, error) {
		return "", errors.New("disk full")
	})
	_, _ = s.Update(runeKey('w'))
	if s.loadErr != "disk full" || s.statusNote != "" {
		t.Fatalf("expected error state after failed save, got err=%q note=%q", s.loadErr, s.statusNote)
	}
}

func TestSettingsScreenToggleCycleAndResize(t *testing.T) {
	if TabSettings != "settings" {
		t.Fatalf("TabSettings = %q, want settings", TabSettings)
	}

	var applied []daemon.SettingsSnapshot
	var saves, caInstalls, reloads int

	s := newSettingsScreen(
		nil,
		func(next daemon.SettingsSnapshot) error {
			applied = append(applied, next)
			return nil
		},
		func() (string, error) {
			saves++
			return "trecta.routes.json", nil
		},
		func() (string, error) {
			caInstalls++
			return "trecta-ca.crt", nil
		},
		func() error {
			reloads++
			return nil
		},
	)

	_, _ = s.Update(settingsMsg{settings: daemon.SettingsSnapshot{
		DefaultOutbound: "direct",
		VCR:             trectacore.VCRConfig{Mode: "off"},
		Listeners:       []trectacore.ListenerConfig{{Name: "proxy", Type: "mixed", Listen: "127.0.0.1:8080"}},
		DialTimeout:     5 * time.Second,
		IdleTimeout:     60 * time.Second,
		RingBufferSize:  1024,
	}})

	buf := buffer.NewBuffer(150, 32)
	s.View(&tea.Frame{Buffer: buf})

	var rendered strings.Builder
	for y := 0; y < 32; y++ {
		for x := 0; x < 150; x++ {
			c := buf.Cell(x, y)
			if c != nil && c.Rune != 0 {
				rendered.WriteRune(c.Rune)
			} else {
				rendered.WriteRune(' ')
			}
		}
		rendered.WriteRune('\n')
	}
	text := rendered.String()
	for _, want := range []string{"Settings & Operating Modes", "Inspector & Live Summary", "Windows System Proxy", "TUN Virtual Interface", "MITM TLS Inspection", "VCR Record / Replay Mode"} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in rendered settings screen, got:\n%s", want, text)
		}
	}

	// Row 0 is SysProxy -> Space toggles SysProxy.Enabled to true.
	_, cmd := s.Update(tea.KeyMsg{Key: input.Key{Type: input.KeySpace}})
	if cmd != nil {
		msg := cmd()
		_, _ = s.Update(msg)
	}
	if len(applied) != 1 || !applied[0].SysProxy.Enabled {
		t.Fatalf("expected Space on row 0 to toggle SysProxy ON, got %+v", applied)
	}

	// Move down 3 rows to VCR Record / Replay Mode and cycle with Space ("off" -> "record").
	for i := 0; i < 3; i++ {
		_, _ = s.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyDown}})
	}
	_, cmd = s.Update(tea.KeyMsg{Key: input.Key{Type: input.KeySpace}})
	if cmd != nil {
		msg := cmd()
		_, _ = s.Update(msg)
	}
	if len(applied) != 2 || applied[1].VCR.Mode != "record" {
		t.Fatalf("expected Space on VCR row to cycle mode to record, got %+v", applied)
	}

	// Trigger Save ('w'), Install CA ('i'), Reload ('r').
	for _, r := range []rune{'w', 'i', 'r'} {
		_, c := s.Update(runeKey(r))
		if c != nil {
			msg := c()
			_, _ = s.Update(msg)
		}
	}
	if saves != 1 || caInstalls != 1 || reloads != 1 {
		t.Fatalf("unexpected action counts: saves=%d caInstalls=%d reloads=%d", saves, caInstalls, reloads)
	}

	// Split resize hotkeys ']', '[', '0'.
	_, _ = s.Update(runeKey(']'))
	if s.leftPct != defaultSettingsLeftPct+3 {
		t.Fatalf("leftPct after ']' = %d, want %d", s.leftPct, defaultSettingsLeftPct+3)
	}
	_, _ = s.Update(runeKey('['))
	_, _ = s.Update(runeKey('['))
	if s.leftPct != defaultSettingsLeftPct-3 {
		t.Fatalf("leftPct after 2x'[' = %d, want %d", s.leftPct, defaultSettingsLeftPct-3)
	}
	_, _ = s.Update(runeKey('0'))
	if s.leftPct != defaultSettingsLeftPct {
		t.Fatalf("leftPct after '0' = %d, want %d", s.leftPct, defaultSettingsLeftPct)
	}
}
