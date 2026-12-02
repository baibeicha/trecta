package tui

import (
	"testing"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trectacore"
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
