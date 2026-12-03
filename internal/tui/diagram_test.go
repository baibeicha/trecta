package tui

import (
	"strings"
	"testing"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/pool"
)

func sampleDiagramData() (daemon.RoutesSnapshot, trectacore.StatsSnapshot, map[string]trectacore.ProbeResult) {
	routes := daemon.RoutesSnapshot{
		DefaultOutbound: "direct",
		Routes: []trectacore.RouteConfig{
			{
				Match:    trectacore.MatchRule{DomainSuffix: []string{".google.com"}},
				Outbound: "proxy",
			},
			{
				Match:    trectacore.MatchRule{ProcessNames: []string{"curl"}},
				Outbound: "direct",
			},
		},
		Outbounds: []trectacore.OutboundConfig{
			{
				Name: "proxy",
				Type: "pool",
				Pool: &trectacore.PoolConfig{
					Strategy: "select",
					Selected: "us-1",
					Members:  []string{"us-1", "de-dead"},
				},
			},
			{Name: "us-1", Type: "vless"},
			{Name: "de-dead", Type: "trojan"},
			{Name: "direct", Type: "direct"},
		},
	}

	stats := trectacore.StatsSnapshot{
		Outbounds: map[string]trectacore.OutboundStats{
			"us-1":    {Requests: 42, Active: 2, Errors: 0},
			"de-dead": {Requests: 5, Active: 0, Errors: 5},
			"direct":  {Requests: 100, Active: 1, Errors: 0},
		},
	}

	latencies := map[string]trectacore.ProbeResult{
		"us-1":    {Outbound: "us-1", OK: true, LatencyMS: 38},
		"de-dead": {Outbound: "de-dead", OK: false, Error: "timeout"},
		"direct":  {Outbound: "direct", OK: true, LatencyMS: 4},
	}

	return routes, stats, latencies
}

func TestDiagramViewRenderAndWhatIfHighlight(t *testing.T) {
	dv := newDiagramView()
	routes, stats, lat := sampleDiagramData()
	dv.SetData(routes, stats, lat, nil)
	dv.SetHighlight(&trectacore.RouteExplanation{
		Allowed:          true,
		MatchedRuleIndex: 0,
		TargetOutbound:   "proxy",
		ResolvedLeader:   "us-1",
	})

	buf := buffer.NewBuffer(120, 36)
	area := buffer.NewRect(0, 0, 120, 36)
	dv.View(buf, area)

	if len(dv.nodes) < 5 {
		t.Fatalf("expected at least 5 nodes, got %d", len(dv.nodes))
	}
	if _, ok := dv.spatial.HitTest(5, 2); !ok {
		t.Fatalf("expected rule:0 card hit target at (5,2)")
	}
}

func TestDiagramViewCardDragAndSaveLayout(t *testing.T) {
	dv := newDiagramView()
	routes, stats, lat := sampleDiagramData()

	var savedLayout map[string]config.DiagramNodePos
	dv.SetCallbacks(func(l map[string]config.DiagramNodePos) {
		savedLayout = l
	}, nil, nil, nil, nil)
	dv.SetData(routes, stats, lat, nil)

	buf := buffer.NewBuffer(120, 36)
	area := buffer.NewRect(0, 0, 120, 36)
	dv.View(buf, area)

	// rule:0 autoPos is (2, 1) with width 28, height 4. Click inside at (10, 2).
	if !dv.Update(tea.MouseMsg{Mouse: input.Mouse{X: 10, Y: 2, Button: input.MouseLeft, Action: input.MousePress}}, area) {
		t.Fatalf("expected MousePress on rule:0 to be handled")
	}
	if !dv.Update(tea.MouseMsg{Mouse: input.Mouse{X: 20, Y: 7, Button: input.MouseLeft, Action: input.MouseDrag}}, area) {
		t.Fatalf("expected MouseDrag on rule:0 to be handled")
	}
	if !dv.Update(tea.MouseMsg{Mouse: input.Mouse{X: 20, Y: 7, Button: input.MouseLeft, Action: input.MouseRelease}}, area) {
		t.Fatalf("expected MouseRelease on rule:0 to be handled")
	}

	if savedLayout == nil {
		t.Fatalf("expected onLayoutSave to be called on MouseRelease")
	}
	pos := savedLayout["rule:0"]
	if pos.X != 12 || pos.Y != 6 {
		t.Fatalf("expected rule:0 moved to (12, 6), got (%d, %d)", pos.X, pos.Y)
	}
}

func TestDiagramViewWireDragConnect(t *testing.T) {
	dv := newDiagramView()
	routes, stats, lat := sampleDiagramData()

	var gotSrc, gotDst string
	dv.SetCallbacks(nil, func(src, dst string) {
		gotSrc = src
		gotDst = dst
	}, nil, nil, nil)
	dv.SetData(routes, stats, lat, nil)

	buf := buffer.NewBuffer(120, 36)
	area := buffer.NewRect(0, 0, 120, 36)
	dv.View(buf, area)

	ruleNode, ok := dv.findNode("rule:0")
	if !ok {
		t.Fatal("missing rule:0")
	}
	groupNode, ok := dv.findNode("group:proxy")
	if !ok {
		t.Fatal("missing group:proxy")
	}

	sx, sy := dv.outputPortScreen(ruleNode, area)
	dx, dy := dv.inputPortScreen(groupNode, area)

	if !dv.Update(tea.MouseMsg{Mouse: input.Mouse{X: sx, Y: sy, Button: input.MouseLeft, Action: input.MousePress}}, area) {
		t.Fatalf("expected MousePress on rule:0 output port to be handled")
	}
	if !dv.wireDragging {
		t.Fatalf("expected wireDragging=true after clicking output port")
	}
	_ = dv.Update(tea.MouseMsg{Mouse: input.Mouse{X: dx, Y: dy, Button: input.MouseLeft, Action: input.MouseDrag}}, area)
	_ = dv.Update(tea.MouseMsg{Mouse: input.Mouse{X: dx, Y: dy, Button: input.MouseLeft, Action: input.MouseRelease}}, area)

	if gotSrc != "rule:0" || gotDst != "group:proxy" {
		t.Fatalf("expected onConnect(rule:0, group:proxy), got (%q, %q)", gotSrc, gotDst)
	}
}

func TestDiagramViewSelectMember(t *testing.T) {
	dv := newDiagramView()
	routes, stats, lat := sampleDiagramData()

	var selGroup, selMember string
	dv.SetCallbacks(nil, nil, func(g, m string) {
		selGroup = g
		selMember = m
	}, nil, nil)
	dv.SetData(routes, stats, lat, nil)

	buf := buffer.NewBuffer(120, 36)
	area := buffer.NewRect(0, 0, 120, 36)
	dv.View(buf, area)

	groupNode, ok := dv.findNode("group:proxy")
	if !ok {
		t.Fatal("missing group:proxy")
	}
	r := dv.cardRect(groupNode, area)
	// First member row ("us-1") is at r.Y + 2
	if !dv.Update(tea.MouseMsg{Mouse: input.Mouse{X: r.X + 4, Y: r.Y + 2, Button: input.MouseLeft, Action: input.MousePress}}, area) {
		t.Fatalf("expected click on member row to be handled")
	}
	if selGroup != "proxy" || selMember != "us-1" {
		t.Fatalf("expected onSelectMember(proxy, us-1), got (%q, %q)", selGroup, selMember)
	}
}

func TestDiagramViewAutoLayoutAndHideDead(t *testing.T) {
	dv := newDiagramView()
	routes, stats, lat := sampleDiagramData()

	var saved map[string]config.DiagramNodePos
	dv.SetCallbacks(func(l map[string]config.DiagramNodePos) {
		saved = l
	}, nil, nil, nil, nil)
	dv.SetData(routes, stats, lat, map[string]config.DiagramNodePos{
		"rule:0": {X: 50, Y: 20},
	})
	dv.panX = 12
	dv.panY = 4

	area := buffer.NewRect(0, 0, 120, 36)
	if !dv.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: 'a'}}, area) {
		t.Fatalf("expected 'a' key to trigger AutoLayout")
	}
	if dv.panX != 0 || dv.panY != 0 {
		t.Fatalf("expected pan reset to (0,0), got (%d,%d)", dv.panX, dv.panY)
	}
	if saved == nil || saved["rule:0"].X != 2 || saved["rule:0"].Y != 1 {
		t.Fatalf("expected AutoLayout to reset rule:0 to (2,1), got %+v", saved["rule:0"])
	}

	if !dv.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: 'd'}}, area) {
		t.Fatalf("expected 'd' key to toggle hideDead")
	}
	if !dv.hideDead {
		t.Fatalf("expected hideDead=true")
	}
	grp, ok := dv.findNode("group:proxy")
	if !ok {
		t.Fatal("missing group:proxy")
	}
	if len(grp.members) != 1 || grp.members[0] != "us-1" {
		t.Fatalf("expected only healthy member [us-1], got %v", grp.members)
	}
}

func TestDiagramViewNoJitterMidDragAndGroupStatuses(t *testing.T) {
	dv := newDiagramView()
	routes, stats, lat := sampleDiagramData()
	routes.GroupStatuses = map[string]pool.PoolStatus{
		"proxy": {
			Strategy: "url-test",
			Leader:   "us-1",
			Members: []pool.MemberHealth{
				{Name: "us-1", Healthy: true, LatencyMS: 20},
				{Name: "de-dead", Healthy: false},
			},
		},
	}

	dv.SetData(routes, stats, lat, map[string]config.DiagramNodePos{
		"rule:0": {X: 2, Y: 1},
	})
	area := buffer.NewRect(0, 0, 140, 40)
	buf := buffer.NewBuffer(140, 40)
	dv.View(buf, area)

	// Start dragging rule:0
	dv.Update(tea.MouseMsg{Mouse: input.Mouse{X: 10, Y: 2, Button: input.MouseLeft, Action: input.MousePress}}, area)
	dv.Update(tea.MouseMsg{Mouse: input.Mouse{X: 18, Y: 8, Button: input.MouseLeft, Action: input.MouseDrag}}, area)
	// Simulate 500ms telemetry tick + routes update arriving mid-drag: position must NOT snap back!
	stats.TotalRequests = 999
	dv.SetStats(stats)
	dv.SetData(routes, stats, lat, map[string]config.DiagramNodePos{
		"rule:0": {X: 2, Y: 1},
	})
	pos := dv.nodePos("rule:0")
	if pos.X != 10 || pos.Y != 7 {
		t.Fatalf("expected mid-drag position (10,7) preserved despite SetData/SetStats, got (%d,%d)", pos.X, pos.Y)
	}
	// Release with MouseMotion(MouseNone) safety net (as if released outside window)
	dv.Update(tea.MouseMsg{Mouse: input.Mouse{X: 18, Y: 8, Button: input.MouseNone, Action: input.MouseMotion}}, area)
	if dv.cardDragging {
		t.Fatalf("expected cardDragging cleared on MouseMotion with MouseNone")
	}

	// Default catch-all node + wire style toggle + spatial nav + wheel pan
	if _, ok := dv.findNode("default:policy"); !ok {
		t.Fatalf("expected default:policy node to exist")
	}
	if !dv.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: 'p'}}, area) || dv.wireMode != wireStyleBraille {
		t.Fatalf("expected 'p' to switch to wireStyleBraille")
	}
	dv.View(buf, area)
	if !dv.Update(tea.MouseMsg{Mouse: input.Mouse{X: 50, Y: 10, Button: input.MouseWheelDown}}, area) || dv.panY != 2 {
		t.Fatalf("expected MouseWheelDown to panY=2, got %d", dv.panY)
	}
	dv.selectedID = "rule:0"
	dv.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRight}}, area)
	if dv.selectedID != "group:proxy" {
		t.Fatalf("expected KeyRight from rule:0 to select group:proxy, got %q", dv.selectedID)
	}
}

func TestDiagramViewRoutesScreenToolbarAndMetro(t *testing.T) {
	routes, stats, lat := sampleDiagramData()
	routes.Mode = trectacore.ModeRule
	routes.GroupStatuses = map[string]pool.PoolStatus{
		"proxy": {
			Strategy: "url-test",
			Leader:   "us-1",
			Members: []pool.MemberHealth{
				{Name: "us-1", Healthy: true, LatencyMS: 38},
				{Name: "de-dead", Healthy: false},
			},
		},
	}

	var modeSet string
	rs := newRoutesScreen(nil, nil)
	rs.SetPhase3Handlers(func(m string) error {
		modeSet = m
		return nil
	}, nil, nil, nil, nil, nil)
	_, _ = rs.Update(routesMsg{routes: routes})
	_, _ = rs.Update(statusMsg{snap: stats})
	_, _ = rs.Update(probeMsg{probe: daemon.ProbeOverview{Outbounds: lat}})

	// Render Table mode and click [V] Diagram pill
	tbuf := buffer.NewBuffer(140, 32)
	rs.View(&tea.Frame{Buffer: tbuf})
	if rs.tableDiagramBtn.IsEmpty() {
		t.Fatalf("expected clickable Diagram button in table header")
	}
	_, _ = rs.Update(tea.MouseMsg{Mouse: input.Mouse{
		X: rs.tableDiagramBtn.X + 1, Y: rs.tableDiagramBtn.Y,
		Button: input.MouseLeft, Action: input.MousePress,
	}})
	if !rs.isDiagramMode() {
		t.Fatalf("expected clicking [V] Diagram pill to switch to diagramMode")
	}

	// Render Diagram mode at 140x32
	dbuf := buffer.NewBuffer(140, 32)
	rs.View(&tea.Frame{Buffer: dbuf})
	txt := renderRectText(dbuf, 140, 32)
	t.Logf("\n%s", txt)

	for _, want := range []string{"ROUTING RULES", "PROXY GROUPS", "OUTBOUNDS", "Catch-All (Default)", "url-test", "38ms"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("expected diagram output to contain %q\n%s", want, txt)
		}
	}

	// Click [M] MODE pill in diagram toolbar
	_, _ = rs.Update(tea.MouseMsg{Mouse: input.Mouse{
		X: rs.diagButtons[0].rect.X + 1, Y: rs.diagButtons[0].rect.Y,
		Button: input.MouseLeft, Action: input.MousePress,
	}})
	if modeSet != trectacore.ModeGlobal {
		t.Fatalf("expected clicking mode pill to cycle to global, got %q", modeSet)
	}
}

func TestDiagramViewUserRoutesRepro(t *testing.T) {
	routes := daemon.RoutesSnapshot{
		Mode:            trectacore.ModeGlobal,
		DefaultOutbound: "my-pool",
		Routes: []trectacore.RouteConfig{
			{Match: trectacore.MatchRule{Subjects: []string{"socks"}}, Outbound: "my-socks"},
			{Match: trectacore.MatchRule{Subjects: []string{"http"}}, Outbound: "my-http"},
			{Match: trectacore.MatchRule{Subjects: []string{"pool"}}, Outbound: "my-pool"},
		},
		Outbounds: []trectacore.OutboundConfig{
			{Name: "my-http", Type: "http"},
			{Name: "my-socks", Type: "socks5"},
			{
				Name: "my-pool",
				Type: "pool",
				Pool: &trectacore.PoolConfig{
					Strategy: "least-latency",
					Members:  []string{"my-socks"},
				},
			},
		},
		Latencies: map[string]trectacore.ProbeResult{
			"my-socks": {Outbound: "my-socks", OK: false, Error: "err"},
		},
		Diagram: map[string]config.DiagramNodePos{
			"default:policy":    {X: 3, Y: 16},
			"group:my-pool":     {X: 37, Y: 18},
			"outbound:my-http":  {X: 87, Y: 6},
			"outbound:my-socks": {X: 86, Y: 1},
			"rule:0":            {X: 2, Y: 1},
			"rule:1":            {X: 2, Y: 6},
			"rule:2":            {X: 2, Y: 11},
		},
	}

	rs := newRoutesScreen(nil, nil)
	rs.setViewMode(routesViewDiagram)
	_, _ = rs.Update(routesMsg{routes: routes})
	rs.diagram.selectedID = "group:my-pool"
	buf := buffer.NewBuffer(118, 28)
	rs.View(&tea.Frame{Buffer: buf})
	txt := renderRectText(buf, 118, 28)
	t.Logf("\n%s", txt)
	for _, want := range []string{"MODE:GLOBAL", "Catch-All (Default)", "least-latency", "my-socks", "my-http", "my-pool"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("expected user routes diagram to contain %q\n%s", want, txt)
		}
	}
}
