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
	"github.com/baibeicha/trecta/internal/share"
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

func TestTrafficScreenUpdatesOpenEventInPlace(t *testing.T) {
	s := newTrafficScreen("test", nil)
	_, _ = s.Update(trafficEventMsg{ev: pipeline.TrafficEvent{
		Request:    pipeline.RequestMeta{ID: "c1", Protocol: "connect", Method: "CONNECT", Host: "example.com", Port: 443},
		Outbound:   "Proxy",
		StatusCode: 200,
		Duration:   5 * time.Millisecond,
		State:      pipeline.EventStateOpen,
	}})
	if got := s.activeEvents(); len(got) != 1 || formatEventStatus(got[0]) != "OPEN" {
		t.Fatalf("expected 1 OPEN event, got %+v", got)
	}

	_, _ = s.Update(trafficEventMsg{ev: pipeline.TrafficEvent{
		Request:    pipeline.RequestMeta{ID: "c1", Protocol: "connect", Method: "CONNECT", Host: "example.com", Port: 443},
		Outbound:   "Proxy",
		StatusCode: 200,
		Duration:   2 * time.Second,
		BytesIn:    1024,
		BytesOut:   256,
		State:      pipeline.EventStateClosed,
	}})
	got := s.activeEvents()
	if len(got) != 1 || formatEventStatus(got[0]) != "200" || got[0].BytesIn != 1024 {
		t.Fatalf("expected closed event to replace open event in place, got %+v", got)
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
	if !strings.Contains(text, "corp-chain") || !strings.Contains(text, "CHAIN") {
		t.Fatalf("expected rendered chain outbound card in Proxies view, got:\n%s", text)
	}
	if !strings.Contains(text, "dag-edge") || !strings.Contains(text, "GRAPH") {
		t.Fatalf("expected rendered graph outbound card in Proxies view, got:\n%s", text)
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

func renderRectText(buf *buffer.Buffer, w, h int) string {
	var rendered strings.Builder
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := buf.Cell(x, y)
			if c != nil && c.Rune != 0 {
				rendered.WriteRune(c.Rune)
			} else {
				rendered.WriteRune(' ')
			}
		}
		rendered.WriteRune('\n')
	}
	return rendered.String()
}

func TestBorderTitlesMouseDragAndModalUX(t *testing.T) {
	// 1. Traffic screen border titles and mouse panel focus.
	ts := newTrafficScreen("in-process", nil)
	buf := buffer.NewBuffer(140, 32)
	ts.View(&tea.Frame{Buffer: buf})
	tText := renderRectText(buf, 140, 32)
	for _, want := range []string{"Engine Status", "Selected & Layout", "Live Traffic [LIVE]"} {
		if !strings.Contains(tText, want) {
			t.Fatalf("expected border title %q on Traffic screen, got:\n%s", want, tText)
		}
	}

	// Click Status box -> focuses panel 0 cleanly.
	_, _ = ts.Update(tea.MouseMsg{Mouse: input.Mouse{
		X: ts.lastStatusArea.X + 2, Y: ts.lastStatusArea.Y + 2,
		Button: input.MouseLeft, Action: input.MousePress,
	}})
	if ts.focusedPanel != 0 {
		t.Fatalf("expected clicking Engine Status to focus panel 0, got %d", ts.focusedPanel)
	}

	// Drag column divider between Proto (w=9) and Method (w=10) via mouse.
	colX, colW := ts.table.table.ComputeColumnLayout(ts.lastTableArea.Width)
	div0X := ts.lastTableArea.X + colX[0] + colW[0]
	headerY := ts.lastTableArea.Y
	_, _ = ts.Update(tea.MouseMsg{Mouse: input.Mouse{
		X: div0X, Y: headerY, Button: input.MouseLeft, Action: input.MousePress,
	}})
	if !ts.table.IsDraggingCol() {
		t.Fatal("expected table column drag to start on divider press")
	}
	_, _ = ts.Update(tea.MouseMsg{Mouse: input.Mouse{
		X: div0X + 3, Y: headerY, Button: input.MouseLeft, Action: input.MouseDrag,
	}})
	if ts.table.cols[0].Width != 12 {
		t.Fatalf("expected col 0 width=12 after +3 drag, got %d", ts.table.cols[0].Width)
	}
	// MouseMotion with MouseNone simulates release lost outside terminal -> cleanly stops drag!
	_, _ = ts.Update(tea.MouseMsg{Mouse: input.Mouse{
		X: div0X + 5, Y: headerY, Button: input.MouseNone, Action: input.MouseMotion,
	}})
	if ts.table.IsDraggingCol() || ts.table.cols[0].Width != 12 {
		t.Fatalf("expected MouseMotion(MouseNone) to release drag cleanly without moving width (dragging=%v width=%d)", ts.table.IsDraggingCol(), ts.table.cols[0].Width)
	}

	// 2. Routes screen 3-mode header + Proxy Groups + SSRF status.
	rs := newRoutesScreen(nil, nil)
	_, _ = rs.Update(routesMsg{routes: daemon.RoutesSnapshot{DefaultOutbound: "direct"}})
	rbuf := buffer.NewBuffer(140, 32)
	rs.View(&tea.Frame{Buffer: rbuf})
	rText := renderRectText(rbuf, 140, 32)
	for _, want := range []string{"[1] Proxies", "[2] Rules", "[3] Diagram", "Proxy Groups", "SSRF:DenyPriv=OFF"} {
		if !strings.Contains(rText, want) {
			t.Fatalf("expected %q on Routes screen, got:\n%s", want, rText)
		}
	}

	// 3. formModal Ctrl+U clears text and clicking fieldSelect cycles option.
	fm := newFormModal(" Test Modal ", []formField{
		{key: "name", label: "Name", kind: fieldText, value: "hello"},
		{key: "mode", label: "Mode", kind: fieldSelect, value: "off", options: []string{"off", "record"}},
	}, nil)
	fbuf := buffer.NewBuffer(100, 24)
	fm.View(&tea.Frame{Buffer: fbuf})
	_, _ = fm.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: 'u', Mod: input.ModCtrl}})
	if fm.fields[0].value != "" {
		t.Fatalf("expected Ctrl+U to clear text field, got %q", fm.fields[0].value)
	}
	if fm.fieldY[1] < 0 {
		t.Fatalf("expected valid Y coordinate for field 1")
	}
	_, _ = fm.Update(tea.MouseMsg{Mouse: input.Mouse{
		X: 15, Y: fm.fieldY[1], Button: input.MouseLeft, Action: input.MousePress,
	}})
	if fm.fields[1].value != "record" {
		t.Fatalf("expected clicking fieldSelect row to cycle to record, got %q", fm.fields[1].value)
	}

	// 4. Share modal renders PAC/QR and switches links.
	sm := newShareModal(share.Bundle{
		Host:      "192.168.1.10",
		ProxyAddr: "192.168.1.10:8080",
		PACURL:    "http://192.168.1.10:9091/proxy.pac",
		Links: []share.LinkItem{
			{Name: "mixed-0", Kind: "http", URI: "http://192.168.1.10:8080"},
			{Name: "edge", Kind: "vless", URI: "vless://11111111-1111-1111-1111-111111111111@example.com:443#edge"},
		},
	})
	sbuf := buffer.NewBuffer(90, 32)
	sm.View(&tea.Frame{Buffer: sbuf})
	sText := renderRectText(sbuf, 90, 32)
	if !strings.Contains(sText, "Share Proxy / PAC & QR") || !strings.Contains(sText, "192.168.1.10:8080") {
		t.Fatalf("expected shareModal header and proxy URI, got:\n%s", sText)
	}
	_, _ = sm.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyDown}})
	if sm.index != 1 {
		t.Fatalf("expected KeyDown to switch shareModal link index to 1, got %d", sm.index)
	}

	// 5. Outbound edit modal supports new Phase 2 transport types and fields.
	var savedOb trectacore.OutboundConfig
	om := newOutboundEditModal(true, trectacore.OutboundConfig{
		Name:       "edge-wg",
		Type:       "wireguard",
		Endpoint:   "203.0.113.10:51820",
		PublicKey:  "pub==",
		PrivateKey: "***",
		LocalIPs:   []string{"10.0.0.2/32"},
	}, func(ob trectacore.OutboundConfig) error {
		savedOb = ob
		return nil
	})
	if om == nil || len(om.fields) < 12 {
		t.Fatalf("expected extended outbound edit modal fields")
	}
	if err := om.onSubmit(fieldsToMap(om.fields)); err != nil {
		t.Fatalf("outbound modal submit: %v", err)
	}
	if savedOb.Type != "wireguard" || savedOb.Endpoint != "203.0.113.10:51820" || len(savedOb.LocalIPs) != 1 {
		t.Fatalf("unexpected saved outbound from modal: %+v", savedOb)
	}

	// 6. Dedicated Share tab screen renders targets + QR, resizes panes, zooms, and never puts "..." in QR.
	sh := newShareScreen(func(host string) (share.Bundle, error) {
		if host == "" {
			host = "192.168.1.10"
		}
		cfg := trectacore.DefaultConfig()
		cfgURI, _ := share.ExportConfigURI(cfg, false)
		return share.Bundle{
			Host:      host,
			ProxyAddr: host + ":8080",
			PACURL:    "http://" + host + ":9091/proxy.pac",
			ConfigURI: cfgURI,
			Links: []share.LinkItem{
				{Name: "mixed (HTTP)", Kind: "http", Scope: "listener", URI: "http://" + host + ":8080"},
				{Name: "edge", Kind: "vless", Scope: "outbound", URI: "vless://11111111-1111-1111-1111-111111111111@example.com:443#edge"},
			},
		}, nil
	})
	shBuf := buffer.NewBuffer(120, 32)
	sh.View(&tea.Frame{Buffer: shBuf})
	shText := renderRectText(shBuf, 120, 32)
	if !strings.Contains(shText, "Share Targets") || !strings.Contains(shText, "PAC Auto-Config") {
		t.Fatalf("expected Share tab panes and PAC Auto-Config item, got:\n%s", shText)
	}
	prevPct := sh.leftPct
	_, _ = sh.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: ']'}})
	if sh.leftPct != prevPct+4 {
		t.Fatalf("expected ']' to widen leftPct from %d to %d, got %d", prevPct, prevPct+4, sh.leftPct)
	}
	_, _ = sh.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: 'z'}})
	if !sh.zoomQR {
		t.Fatalf("expected 'z' to enable QR zoom mode")
	}
	sh.View(&tea.Frame{Buffer: shBuf})
	_, _ = sh.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: '0'}})
	if sh.zoomQR || sh.leftPct != defaultShareLeftPct {
		t.Fatalf("expected '0' to reset Share layout, got zoom=%v leftPct=%d", sh.zoomQR, sh.leftPct)
	}
	_, _ = sh.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: 'o'}})
	if !sh.includeObs {
		t.Fatalf("expected 'o' key to toggle includeObs on shareScreen")
	}

	// 7. Traffic Engine Status shows live Proxy / Exit IP / Country / Ping from probeMsg.
	var probeTriggered bool
	ts.SetProbeHandler(func() { probeTriggered = true })
	_, _ = ts.Update(probeMsg{probe: daemon.ProbeOverview{
		Current: trectacore.ProbeResult{
			Outbound:    "my-pool",
			LatencyMS:   42,
			OK:          true,
			ExitIP:      "203.0.113.55",
			Country:     "Germany",
			CountryCode: "DE",
			CheckedAt:   time.Now(),
		},
	}})
	tBuf := buffer.NewBuffer(150, 32)
	ts.View(&tea.Frame{Buffer: tBuf})
	tOut := renderRectText(tBuf, 150, 32)
	for _, want := range []string{"my-pool", "203.0.113.55", "Germany (DE)", "42 ms"} {
		if !strings.Contains(tOut, want) {
			t.Fatalf("expected Traffic hero card to render %q, got:\n%s", want, tOut)
		}
	}
	_, _ = ts.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: 't'}})
	if !probeTriggered {
		t.Fatalf("expected 't' key on Traffic screen to trigger onProbe")
	}

	// 8. Routes Outbounds table displays Ping column and triggers Benchmark on 'b'.
	var benchTriggered bool
	rs.SetBenchmarkHandler(func() { benchTriggered = true })
	_, _ = rs.Update(routesMsg{routes: daemon.RoutesSnapshot{
		DefaultOutbound: "direct",
		Outbounds:       []trectacore.OutboundConfig{{Name: "direct", Type: "direct"}},
	}})
	_, _ = rs.Update(probeMsg{probe: daemon.ProbeOverview{
		Outbounds: map[string]trectacore.ProbeResult{
			"direct": {Outbound: "direct", OK: true, LatencyMS: 27, CheckedAt: time.Now()},
		},
	}})
	rbuf2 := buffer.NewBuffer(140, 32)
	rs.View(&tea.Frame{Buffer: rbuf2})
	rOut2 := renderRectText(rbuf2, 140, 32)
	if !strings.Contains(rOut2, "27ms") {
		t.Fatalf("expected 27ms latency badge in Routes Proxies view, got:\n%s", rOut2)
	}
	_, _ = rs.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: 'b'}})
	if !benchTriggered {
		t.Fatalf("expected 'b' key on Routes screen to trigger onBenchmark")
	}
}

func fieldsToMap(fields []formField) map[string]formField {
	m := make(map[string]formField, len(fields))
	for _, f := range fields {
		m[f.key] = f
	}
	return m
}
