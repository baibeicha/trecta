package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/core/cell"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/spatial"
	"github.com/baibeicha/goatui/pkg/style"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/widgets"
	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trectacore"
)

var (
	colCyan      = cell.ColorHex("#00D2FF")
	colGreen     = cell.ColorHex("#00FF88")
	colMint      = cell.ColorHex("#00FFAA")
	colYellow    = cell.ColorHex("#FFB86C")
	colRed       = cell.ColorHex("#FF5555")
	colViolet    = cell.ColorHex("#BD93F9")
	colMuted     = cell.Color256(243)
	colWireDim   = cell.ColorHex("#565B7A")
	colWireByp   = cell.ColorHex("#3E4259")
	colBorder    = cell.ColorHex("#4A4B68")
	colText      = cell.ColorHex("#D0D0E0")
)

const (
	diagramRuleW     = 28
	diagramGroupW    = 30
	diagramOutboundW = 26
	diagramMaxMems   = 6
)

type diagramNodeKind uint8

const (
	nodeRule diagramNodeKind = iota
	nodeDefault
	nodeGroup
	nodeGroupPlaceholder
	nodeOutbound
)

type wireStyle uint8

const (
	wireStyleMetro wireStyle = iota
	wireStyleBraille
)

type diagramNode struct {
	id         string
	kind       diagramNodeKind
	col        int
	title      string
	subtitle   string
	target     string
	strategy   string
	leader     string
	members    []string
	deadHidden int
	ruleIdx    int
	obType     string
	width      int
	height     int
	autoPos    config.DiagramNodePos
}

type diagramEdge struct {
	srcID     string
	dstID     string
	srcRowOff int // >= 0 specifies exit row inside source card (e.g. group member row)
	active    bool
	dead      bool
	bypassed  bool
	highlight bool
	dashed    bool
}

const (
	dirN uint8 = 1 << 0
	dirE uint8 = 1 << 1
	dirS uint8 = 1 << 2
	dirW uint8 = 1 << 3
)

const (
	prioNone      uint8 = 0
	prioBypassed  uint8 = 1
	prioDead      uint8 = 2
	prioDim       uint8 = 3
	prioActive    uint8 = 4
	prioHover     uint8 = 5
	prioHighlight uint8 = 6
)

type metroCell struct {
	dirs      uint8
	prio      uint8
	fg        cell.Color
	bold      bool
	arrowRune rune
}

type columnGeom struct {
	X int
	W int
}

// diagramView renders an interactive 3-column flow topology (Rules -> Proxy Groups -> Outbounds).
type diagramView struct {
	routes    daemon.RoutesSnapshot
	stats     trectacore.StatsSnapshot
	latencies map[string]trectacore.ProbeResult
	layout    map[string]config.DiagramNodePos
	lastRemoteLayout map[string]config.DiagramNodePos
	highlight *trectacore.RouteExplanation

	onLayoutSave     func(map[string]config.DiagramNodePos)
	onConnect        func(srcNodeID, dstNodeID string)
	onSelectMember   func(groupName, memberName string)
	onEditNode       func(nodeID string)
	onBenchmarkGroup func(groupName string)

	nodes []diagramNode
	edges []diagramEdge

	spatial    *spatial.SpatialMap
	dblClick   doubleClickTracker
	selectedID string
	hoverID    string
	hoverPort  string
	hideDead   bool
	wireMode   wireStyle
	layoutDirty bool
	lastAreaW   int

	panX int
	panY int

	cardDragging bool
	dragNodeID   string
	dragOffX     int
	dragOffY     int
	dragOrigPos  config.DiagramNodePos
	dragMoved    bool

	wireDragging bool
	wireSrc      string
	wireCurX     int
	wireCurY     int
	wireSnapID   string

	panDragging bool
	panLastX    int
	panLastY    int

	connectMode bool
	connectSrc  string

	metroBuf      []metroCell
	brailleCanvas *widgets.BrailleCanvas
	braillePrio   []uint8
	brailleColors []cell.Color
	scratchBuf    *buffer.Buffer
}

func newDiagramView() *diagramView {
	return &diagramView{
		layout:           make(map[string]config.DiagramNodePos),
		lastRemoteLayout: make(map[string]config.DiagramNodePos),
		latencies:        make(map[string]trectacore.ProbeResult),
		spatial:          spatial.NewSpatialMap(),
		dblClick:         newDoubleClickTracker(),
		brailleCanvas:    widgets.NewBrailleCanvas(1, 1),
	}
}

func (v *diagramView) SetCallbacks(
	onLayoutSave func(map[string]config.DiagramNodePos),
	onConnect func(srcNodeID, dstNodeID string),
	onSelectMember func(groupName, memberName string),
	onEditNode func(nodeID string),
	onBenchmarkGroup func(groupName string),
) {
	v.onLayoutSave = onLayoutSave
	v.onConnect = onConnect
	v.onSelectMember = onSelectMember
	v.onEditNode = onEditNode
	v.onBenchmarkGroup = onBenchmarkGroup
}

// SetStats updates live outbound counters without touching positions or rebuilding the graph.
func (v *diagramView) SetStats(stats trectacore.StatsSnapshot) {
	v.stats = stats
}

func (v *diagramView) SetData(
	routes daemon.RoutesSnapshot,
	stats trectacore.StatsSnapshot,
	latencies map[string]trectacore.ProbeResult,
	layout map[string]config.DiagramNodePos,
) {
	v.routes = routes
	v.stats = stats

	mergedLat := make(map[string]trectacore.ProbeResult, len(routes.Latencies)+len(latencies))
	for k, res := range routes.Latencies {
		mergedLat[k] = res
	}
	for _, gs := range routes.GroupStatuses {
		for _, mh := range gs.Members {
			if _, ok := mergedLat[mh.Name]; !ok && (mh.LatencyMS > 0 || !mh.Healthy) {
				mergedLat[mh.Name] = trectacore.ProbeResult{
					Outbound:  mh.Name,
					OK:        mh.Healthy,
					LatencyMS: mh.LatencyMS,
				}
			}
		}
	}
	for k, res := range latencies {
		mergedLat[k] = res
	}
	v.latencies = mergedLat

	// Never overwrite layout mid-drag or clobber local edits when remote echoes unchanged positions.
	if layout != nil && !v.cardDragging && !v.wireDragging && !v.panDragging {
		if !v.layoutDirty || !diagramLayoutsEqual(layout, v.lastRemoteLayout) {
			v.layout = cloneDiagramLayoutMap(layout)
			v.lastRemoteLayout = cloneDiagramLayoutMap(layout)
			v.layoutDirty = false
		}
	} else if v.layout == nil {
		v.layout = make(map[string]config.DiagramNodePos)
	}

	v.rebuildNodes()
}

func (v *diagramView) SetHighlight(exp *trectacore.RouteExplanation) {
	v.highlight = exp
	v.rebuildEdges()
}

func (v *diagramView) AutoLayout() {
	v.panX = 0
	v.panY = 0
	v.layoutDirty = true
	v.rebuildNodes()
	next := make(map[string]config.DiagramNodePos, len(v.nodes))
	for _, n := range v.nodes {
		if n.kind == nodeGroupPlaceholder {
			continue
		}
		next[n.id] = n.autoPos
	}
	v.layout = next
}

func (v *diagramView) ToggleHideDead() bool {
	v.hideDead = !v.hideDead
	v.rebuildNodes()
	return v.hideDead
}

func (v *diagramView) ToggleWireStyle() wireStyle {
	if v.wireMode == wireStyleMetro {
		v.wireMode = wireStyleBraille
	} else {
		v.wireMode = wireStyleMetro
	}
	return v.wireMode
}

func (v *diagramView) WireStyleLabel() string {
	if v.wireMode == wireStyleBraille {
		return "Braille"
	}
	return "Metro"
}

func (v *diagramView) StatusHint() string {
	if v.wireDragging {
		if v.wireSnapID != "" {
			return fmt.Sprintf("Drop to connect %s -> %s", v.wireSrc, v.wireSnapID)
		}
		return fmt.Sprintf("Dragging wire from %s -> drop onto a highlighted Group or Outbound card", v.wireSrc)
	}
	if v.connectMode {
		return fmt.Sprintf("Wire Connect (%s): use Arrows/Tab to pick target, Enter/C to bind, Esc to cancel", v.connectSrc)
	}
	focusID := v.hoverID
	if focusID == "" {
		focusID = v.selectedID
	}
	if n, ok := v.findNode(focusID); ok {
		switch n.kind {
		case nodeRule:
			return fmt.Sprintf("%s -> %s | Drag card to move | Drag ● port to rewire | DblClick/Enter: Edit", n.title, emptyDash(n.target))
		case nodeDefault:
			return fmt.Sprintf("Catch-All Default -> %s | Drag ● port to change DefaultOutbound | DblClick/Enter: Policy", emptyDash(n.target))
		case nodeGroup:
			action := "T/B: Benchmark"
			if n.strategy == "select" {
				action = "Click member to switch | " + action
			}
			return fmt.Sprintf("Group %q (%s, leader=%s) | %s | Drag ● port to toggle outbound | Enter: Edit", n.title, n.strategy, emptyDash(n.leader), action)
		case nodeGroupPlaceholder:
			return "No proxy groups configured yet — Click / press [G] to create an auto-fastest or select pool"
		case nodeOutbound:
			st := v.stats.Outbounds[n.title]
			return fmt.Sprintf("Outbound %q [%s] | Req:%d Act:%d Err:%d | DblClick/Enter: Edit", n.title, n.obType, st.Requests, st.Active, st.Errors)
		}
	}
	return "Drag cards freely | Drag ● port to wire | Wheel/HJKL: Pan | Arrows: Navigate | Shift+Arrows: Nudge | A: AutoLayout"
}

func (v *diagramView) columnGeoms(areaW int) [3]columnGeom {
	if areaW <= 126 {
		return [3]columnGeom{
			{X: 2, W: diagramRuleW},
			{X: 38, W: diagramGroupW},
			{X: 76, W: diagramOutboundW},
		}
	}
	margin := 3
	avail := areaW - margin*2
	w0 := clampInt(avail*23/100, diagramRuleW, 34)
	w1 := clampInt(avail*27/100, diagramGroupW, 38)
	w2 := clampInt(avail*22/100, diagramOutboundW, 32)
	gap := max(10, (avail-w0-w1-w2)/2)
	x0 := margin
	x1 := x0 + w0 + gap
	x2 := x1 + w1 + gap
	return [3]columnGeom{
		{X: x0, W: w0},
		{X: x1, W: w1},
		{X: x2, W: w2},
	}
}

func (v *diagramView) nodePos(id string) config.DiagramNodePos {
	if pos, ok := v.layout[id]; ok {
		return pos
	}
	for _, n := range v.nodes {
		if n.id == id {
			return n.autoPos
		}
	}
	return config.DiagramNodePos{}
}

func (v *diagramView) cloneLayout() map[string]config.DiagramNodePos {
	out := make(map[string]config.DiagramNodePos, len(v.nodes)+len(v.layout))
	for _, n := range v.nodes {
		if n.kind == nodeGroupPlaceholder {
			continue
		}
		out[n.id] = v.nodePos(n.id)
	}
	for k, pos := range v.layout {
		if _, exists := out[k]; !exists && k != "placeholder:group" {
			out[k] = pos
		}
	}
	return out
}

func cloneDiagramLayoutMap(src map[string]config.DiagramNodePos) map[string]config.DiagramNodePos {
	if src == nil {
		return make(map[string]config.DiagramNodePos)
	}
	cp := make(map[string]config.DiagramNodePos, len(src))
	for k, v := range src {
		cp[k] = v
	}
	return cp
}

func diagramLayoutsEqual(a, b map[string]config.DiagramNodePos) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		if vb, ok := b[k]; !ok || va != vb {
			return false
		}
	}
	return true
}

func (v *diagramView) isDeadMember(name string) bool {
	res, ok := v.latencies[name]
	return ok && !res.OK
}

func (v *diagramView) effectiveMode() string {
	m := strings.ToLower(strings.TrimSpace(v.routes.Mode))
	if m == "" {
		return trectacore.ModeRule
	}
	return m
}

func (v *diagramView) rebuildNodes() {
	v.nodes = v.nodes[:0]
	cols := v.columnGeoms(v.lastAreaW)

	// Column 0: Routing Rules + Catch-All Default policy
	y0 := 1
	for i, r := range v.routes.Routes {
		id := fmt.Sprintf("rule:%d", i)
		node := diagramNode{
			id:       id,
			kind:     nodeRule,
			col:      0,
			title:    fmt.Sprintf("#%d · %s", i+1, ruleKindLabel(r.Match)),
			target:   r.Outbound,
			ruleIdx:  i,
			width:    cols[0].W,
			height:   4,
			autoPos:  config.DiagramNodePos{X: cols[0].X, Y: y0},
		}
		v.nodes = append(v.nodes, node)
		y0 += node.height + 1
	}

	defTarget := strings.TrimSpace(v.routes.DefaultOutbound)
	if defTarget == "" {
		defTarget = "direct"
	}
	defNode := diagramNode{
		id:      "default:policy",
		kind:    nodeDefault,
		col:     0,
		title:   "* Catch-All (Default)",
		target:  defTarget,
		ruleIdx: -1,
		width:   cols[0].W,
		height:  4,
		autoPos: config.DiagramNodePos{X: cols[0].X, Y: y0},
	}
	v.nodes = append(v.nodes, defNode)

	// Column 1: Proxy Groups (type == "pool" or Pool != nil)
	// Column 2: Outbounds
	y1 := 1
	y2 := 1
	groupCount := 0
	seenOutbounds := make(map[string]bool)

	for _, ob := range v.routes.Outbounds {
		if ob.Type == "pool" || ob.Pool != nil {
			groupCount++
			strat := "pool"
			var leader string
			var rawMembers []string
			if ob.Pool != nil {
				if ob.Pool.Strategy != "" {
					strat = ob.Pool.Strategy
				}
				leader = ob.Pool.Selected
				rawMembers = append(rawMembers, ob.Pool.Members...)
			}
			// Prefer live resolved GroupStatus (contains url-test/fallback leader & filter-expanded members).
			if v.routes.GroupStatuses != nil {
				if st, ok := v.routes.GroupStatuses[ob.Name]; ok {
					if st.Strategy != "" {
						strat = st.Strategy
					}
					if st.Leader != "" {
						leader = st.Leader
					}
					if len(st.Members) > 0 {
						rawMembers = rawMembers[:0]
						for _, mh := range st.Members {
							rawMembers = append(rawMembers, mh.Name)
						}
					}
				}
			}

			var members []string
			deadHidden := 0
			for _, m := range rawMembers {
				if v.hideDead && v.isDeadMember(m) {
					deadHidden++
					continue
				}
				members = append(members, m)
			}

			shown := min(len(members), diagramMaxMems)
			extraRow := 0
			if len(members) > diagramMaxMems || deadHidden > 0 {
				extraRow = 1
			}
			h := max(4, 3+shown+extraRow)
			node := diagramNode{
				id:         "group:" + ob.Name,
				kind:       nodeGroup,
				col:        1,
				title:      ob.Name,
				strategy:   strat,
				leader:     leader,
				members:    members,
				deadHidden: deadHidden,
				width:      cols[1].W,
				height:     h,
				autoPos:    config.DiagramNodePos{X: cols[1].X, Y: y1},
			}
			v.nodes = append(v.nodes, node)
			y1 += node.height + 1
			seenOutbounds[ob.Name] = true
			continue
		}

		node := diagramNode{
			id:      "outbound:" + ob.Name,
			kind:    nodeOutbound,
			col:     2,
			title:   ob.Name,
			obType:  ob.Type,
			width:   cols[2].W,
			height:  4,
			autoPos: config.DiagramNodePos{X: cols[2].X, Y: y2},
		}
		v.nodes = append(v.nodes, node)
		y2 += node.height + 1
		seenOutbounds[ob.Name] = true
	}

	if groupCount == 0 {
		v.nodes = append(v.nodes, diagramNode{
			id:      "placeholder:group",
			kind:    nodeGroupPlaceholder,
			col:     1,
			title:   "+ Proxy Group",
			width:   cols[1].W,
			height:  4,
			autoPos: config.DiagramNodePos{X: cols[1].X, Y: y1},
		})
	}

	// Ensure referenced implicit outbounds (e.g. direct/block) exist in column 2 if not in Outbounds.
	ensureOutbound := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || seenOutbounds[name] {
			return
		}
		seenOutbounds[name] = true
		node := diagramNode{
			id:      "outbound:" + name,
			kind:    nodeOutbound,
			col:     2,
			title:   name,
			obType:  name,
			width:   cols[2].W,
			height:  4,
			autoPos: config.DiagramNodePos{X: cols[2].X, Y: y2},
		}
		v.nodes = append(v.nodes, node)
		y2 += node.height + 1
	}

	ensureOutbound(v.routes.DefaultOutbound)
	if v.effectiveMode() == trectacore.ModeDirect {
		ensureOutbound("direct")
	}
	for _, r := range v.routes.Routes {
		ensureOutbound(r.Outbound)
	}
	for _, ob := range v.routes.Outbounds {
		if ob.Pool != nil {
			for _, m := range ob.Pool.Members {
				ensureOutbound(m)
			}
		}
	}

	if v.selectedID == "" || v.nodeIndex(v.selectedID) < 0 {
		if len(v.nodes) > 0 {
			v.selectedID = v.nodes[0].id
		} else {
			v.selectedID = ""
		}
	}

	v.rebuildEdges()
}

func (v *diagramView) findNode(id string) (diagramNode, bool) {
	for _, n := range v.nodes {
		if n.id == id {
			return n, true
		}
	}
	return diagramNode{}, false
}

func (v *diagramView) nodeIndex(id string) int {
	for i, n := range v.nodes {
		if n.id == id {
			return i
		}
	}
	return -1
}

func (v *diagramView) resolveTargetNodeID(targetName string) string {
	if _, ok := v.findNode("group:" + targetName); ok {
		return "group:" + targetName
	}
	if _, ok := v.findNode("outbound:" + targetName); ok {
		return "outbound:" + targetName
	}
	return ""
}

func (v *diagramView) rebuildEdges() {
	v.edges = v.edges[:0]
	mode := v.effectiveMode()

	for _, n := range v.nodes {
		switch n.kind {
		case nodeRule:
			dst := v.resolveTargetNodeID(n.target)
			if dst == "" {
				continue
			}
			bypassed := mode != trectacore.ModeRule
			hi := v.highlight != nil &&
				v.highlight.MatchedRuleIndex == n.ruleIdx &&
				(v.highlight.TargetOutbound == n.target || dst == "group:"+v.highlight.TargetOutbound || dst == "outbound:"+v.highlight.TargetOutbound)
			dead := n.target == "block" || (strings.HasPrefix(dst, "outbound:") && v.isDeadMember(n.target))
			v.edges = append(v.edges, diagramEdge{
				srcID:     n.id,
				dstID:     dst,
				srcRowOff: -1,
				active:    !bypassed && !dead,
				dead:      dead,
				bypassed:  bypassed,
				highlight: hi,
			})

		case nodeDefault:
			targetName := n.target
			if mode == trectacore.ModeDirect {
				targetName = "direct"
			}
			dst := v.resolveTargetNodeID(targetName)
			if dst == "" {
				continue
			}
			hi := v.highlight != nil && (v.highlight.MatchedRuleIndex < 0 || v.highlight.MatchedSource == "default")
			v.edges = append(v.edges, diagramEdge{
				srcID:     n.id,
				dstID:     dst,
				srcRowOff: -1,
				active:    mode == trectacore.ModeGlobal || mode == trectacore.ModeDirect || (v.highlight == nil && len(v.routes.Routes) == 0),
				highlight: hi,
				dashed:    mode == trectacore.ModeRule,
			})

		case nodeGroup:
			for i, m := range n.members {
				dst := v.resolveTargetNodeID(m)
				if dst == "" {
					continue
				}
				dead := v.isDeadMember(m)
				isLeader := n.leader != "" && n.leader == m
				bypassed := mode == trectacore.ModeDirect
				hi := v.highlight != nil &&
					(v.highlight.TargetOutbound == n.title || slices.Contains(v.highlight.GraphHops, n.title)) &&
					(v.highlight.ResolvedLeader == m || v.highlight.TargetOutbound == m || slices.Contains(v.highlight.GraphHops, m))
				rowOff := -1
				if i < diagramMaxMems {
					rowOff = 2 + i
				}
				v.edges = append(v.edges, diagramEdge{
					srcID:     n.id,
					dstID:     dst,
					srcRowOff: rowOff,
					active:    !bypassed && isLeader && !dead,
					dead:      dead,
					bypassed:  bypassed,
					highlight: hi,
				})
			}
		}
	}
}

func (v *diagramView) View(buf *buffer.Buffer, area buffer.Rect) {
	if buf == nil || area.IsEmpty() {
		return
	}
	if area.Width != v.lastAreaW {
		v.lastAreaW = area.Width
		v.rebuildNodes()
	}
	v.spatial.Reset()

	// Reserve bottom 1 line inside diagram area for crisp contextual hint strip.
	hintH := 0
	if area.Height >= 6 {
		hintH = 1
	}
	canvasArea := buffer.NewRect(area.X, area.Y, area.Width, area.Height-hintH)

	// Subtle grid dots on empty canvas background give immediate spatial depth cues.
	v.drawBackgroundGrid(buf, canvasArea)

	// Draw wires first so cards cleanly occlude ports/endpoints.
	if v.wireMode == wireStyleBraille {
		v.drawBrailleWires(buf, canvasArea)
	} else {
		v.drawMetroWires(buf, canvasArea)
	}

	// If actively dragging a wire with mouse, draw glowing live Braille cursor wire on top of static wires.
	if v.wireDragging && v.wireSrc != "" {
		v.drawDragWireOverlay(buf, canvasArea)
	}

	// Draw all node cards and register spatial hit targets.
	for _, n := range v.nodes {
		v.drawNodeCard(buf, canvasArea, n)
	}

	if hintH > 0 {
		hintRow := buffer.NewRect(area.X, area.Bottom()-1, area.Width, 1)
		drawFooterBar(buf, hintRow, " "+v.StatusHint())
	}
}

func (v *diagramView) drawBackgroundGrid(buf *buffer.Buffer, area buffer.Rect) {
	dotFg := cell.Color256(236)
	bg := cell.DefaultColor()
	for y := area.Y; y < area.Bottom(); y++ {
		worldY := y - area.Y + v.panY
		if worldY%4 != 0 {
			continue
		}
		for x := area.X; x < area.Right(); x++ {
			worldX := x - area.X + v.panX
			if worldX%8 == 0 {
				buf.SetRune(x, y, '·', dotFg, bg, cell.AttrNone)
			}
		}
	}
}

func (v *diagramView) edgePriority(e diagramEdge) (prio uint8, fg cell.Color, bold bool) {
	focusID := v.hoverID
	if focusID == "" {
		focusID = v.selectedID
	}
	connectedToFocus := focusID != "" && (e.srcID == focusID || e.dstID == focusID)

	switch {
	case e.highlight:
		return prioHighlight, colCyan, true
	case e.bypassed:
		return prioBypassed, colWireByp, false
	case e.dead:
		return prioDead, colRed, false
	case connectedToFocus:
		if e.active {
			return prioHover, colGreen, true
		}
		return prioHover, colCyan, false
	case e.active:
		return prioActive, colGreen, true
	default:
		return prioDim, colWireDim, false
	}
}

func (v *diagramView) edgeEndpoints(e diagramEdge, area buffer.Rect) (sx, sy, dx, dy int, ok bool) {
	srcNode, ok1 := v.findNode(e.srcID)
	dstNode, ok2 := v.findNode(e.dstID)
	if !ok1 || !ok2 {
		return 0, 0, 0, 0, false
	}
	sr := v.cardRect(srcNode, area)
	dr := v.cardRect(dstNode, area)
	sx = sr.Right() - 1
	sy = sr.Y + sr.Height/2
	if e.srcRowOff >= 0 && e.srcRowOff < sr.Height-1 {
		sy = sr.Y + e.srcRowOff
	}
	dx = dr.X
	dy = dr.Y + dr.Height/2
	return sx, sy, dx, dy, true
}

func (v *diagramView) drawMetroWires(buf *buffer.Buffer, area buffer.Rect) {
	if area.IsEmpty() || len(v.edges) == 0 {
		return
	}
	need := area.Width * area.Height
	if cap(v.metroBuf) < need {
		v.metroBuf = make([]metroCell, need)
	} else {
		v.metroBuf = v.metroBuf[:need]
		clear(v.metroBuf)
	}

	setGrid := func(gx, gy int, dirs uint8, prio uint8, fg cell.Color, bold bool, arrow rune) {
		lx, ly := gx-area.X, gy-area.Y
		if lx < 0 || lx >= area.Width || ly < 0 || ly >= area.Height {
			return
		}
		c := &v.metroBuf[ly*area.Width+lx]
		c.dirs |= dirs
		if prio >= c.prio {
			c.prio = prio
			c.fg = fg
			c.bold = bold
			if arrow != 0 {
				c.arrowRune = arrow
			}
		}
	}

	drawH := func(x0, x1, y int, prio uint8, fg cell.Color, bold bool) {
		if x0 > x1 {
			x0, x1 = x1, x0
		}
		for x := x0; x <= x1; x++ {
			var d uint8
			if x > x0 {
				d |= dirW
			}
			if x < x1 {
				d |= dirE
			}
			setGrid(x, y, d, prio, fg, bold, 0)
		}
	}

	drawV := func(x, y0, y1 int, prio uint8, fg cell.Color, bold bool) {
		if y0 > y1 {
			y0, y1 = y1, y0
		}
		for y := y0; y <= y1; y++ {
			var d uint8
			if y > y0 {
				d |= dirN
			}
			if y < y1 {
				d |= dirS
			}
			setGrid(x, y, d, prio, fg, bold, 0)
		}
	}

	// Track vertical trunk lanes per corridor so parallel bending wires sit neatly centered and spaced.
	type resolvedEdge struct {
		edge   diagramEdge
		sx     int
		sy     int
		dx     int
		dy     int
		srcCol int
		dstCol int
		prio   uint8
		fg     cell.Color
		bold   bool
	}
	resolved := make([]resolvedEdge, 0, len(v.edges))
	for _, e := range v.edges {
		sx, sy, dx, dy, ok := v.edgeEndpoints(e, area)
		if !ok {
			continue
		}
		srcNode, _ := v.findNode(e.srcID)
		dstNode, _ := v.findNode(e.dstID)
		prio, fg, bold := v.edgePriority(e)
		resolved = append(resolved, resolvedEdge{
			edge: e, sx: sx + 1, sy: sy, dx: dx - 1, dy: dy,
			srcCol: srcNode.col, dstCol: dstNode.col,
			prio: prio, fg: fg, bold: bold,
		})
	}
	// Draw low-priority wires before high-priority wires.
	slices.SortStableFunc(resolved, func(a, b resolvedEdge) int {
		if a.prio != b.prio {
			return int(a.prio) - int(b.prio)
		}
		return a.sy - b.sy
	})

	corridorLaneCount := make(map[int]int)
	for _, re := range resolved {
		sx, sy, dx, dy := re.sx, re.sy, re.dx, re.dy
		if sx <= dx {
			if sy == dy {
				setGrid(sx, sy, dirE, re.prio, re.fg, re.bold, 0)
				drawH(sx, dx, sy, re.prio, re.fg, re.bold)
				setGrid(dx, dy, dirW, re.prio, re.fg, re.bold, '▸')
				continue
			}
			span := dx - sx
			var trunkX int
			if span <= 1 {
				trunkX = sx
			} else {
				corridorKey := re.srcCol*10 + re.dstCol
				lane := corridorLaneCount[corridorKey]
				corridorLaneCount[corridorKey] = lane + 1
				mid := sx + span/2
				// Center the first bending wire in the corridor, alternating -2/+2 outwards for subsequent lanes.
				delta := 0
				if lane > 0 {
					step := ((lane + 1) / 2) * 2
					if lane%2 == 1 {
						delta = -step
					} else {
						delta = step
					}
				}
				trunkX = clampInt(mid+delta, sx+1, dx-1)
			}
			setGrid(sx, sy, dirE, re.prio, re.fg, re.bold, 0)
			drawH(sx, trunkX, sy, re.prio, re.fg, re.bold)
			drawV(trunkX, sy, dy, re.prio, re.fg, re.bold)
			drawH(trunkX, dx, dy, re.prio, re.fg, re.bold)
			setGrid(dx, dy, dirW, re.prio, re.fg, re.bold, '▸')
		} else {
			// Reverse flow (user dragged dst card to the left of src card): clean U-detour around middle Y.
			lane := corridorLaneCount[99]
			corridorLaneCount[99] = lane + 1
			exitX := sx + 2 + (lane%3)*2
			enterX := dx - 2 - (lane%3)*2
			midY := (sy + dy) / 2
			if midY == sy {
				midY = sy + 3
			}
			setGrid(sx, sy, dirE, re.prio, re.fg, re.bold, 0)
			drawH(sx, exitX, sy, re.prio, re.fg, re.bold)
			drawV(exitX, sy, midY, re.prio, re.fg, re.bold)
			drawH(enterX, exitX, midY, re.prio, re.fg, re.bold)
			drawV(enterX, midY, dy, re.prio, re.fg, re.bold)
			drawH(enterX, dx, dy, re.prio, re.fg, re.bold)
			setGrid(dx, dy, dirW, re.prio, re.fg, re.bold, '▸')
		}
	}

	bg := cell.DefaultColor()
	for ly := 0; ly < area.Height; ly++ {
		for lx := 0; lx < area.Width; lx++ {
			c := v.metroBuf[ly*area.Width+lx]
			if c.prio == prioNone {
				continue
			}
			rn := c.arrowRune
			if rn == 0 {
				rn = metroBoxRune(c.dirs)
			}
			if rn == 0 || rn == ' ' {
				continue
			}
			mod := cell.AttrNone
			if c.bold {
				mod = cell.AttrBold
			}
			buf.SetRune(area.X+lx, area.Y+ly, rn, c.fg, bg, mod)
		}
	}
}

func metroBoxRune(dirs uint8) rune {
	switch dirs {
	case dirE | dirW, dirE, dirW:
		return '─'
	case dirN | dirS, dirN, dirS:
		return '│'
	case dirS | dirE:
		return '╭'
	case dirS | dirW:
		return '╮'
	case dirN | dirE:
		return '╰'
	case dirN | dirW:
		return '╯'
	case dirN | dirS | dirE:
		return '├'
	case dirN | dirS | dirW:
		return '┤'
	case dirE | dirW | dirS:
		return '┬'
	case dirE | dirW | dirN:
		return '┴'
	case dirN | dirS | dirE | dirW:
		return '┼'
	default:
		return '·'
	}
}

func (v *diagramView) drawBrailleWires(buf *buffer.Buffer, area buffer.Rect) {
	if area.IsEmpty() {
		return
	}
	v.brailleCanvas.Resize(area.Width, area.Height)
	v.brailleCanvas.Reset()
	need := area.Width * area.Height
	if cap(v.braillePrio) < need {
		v.braillePrio = make([]uint8, need)
		v.brailleColors = make([]cell.Color, need)
	} else {
		v.braillePrio = v.braillePrio[:need]
		v.brailleColors = v.brailleColors[:need]
		clear(v.braillePrio)
	}

	// Single unified Braille pixel grid with per-cell priority coloring prevents crossing holes.
	for _, e := range v.edges {
		sx, sy, dx, dy, ok := v.edgeEndpoints(e, area)
		if !ok {
			continue
		}
		prio, fg, _ := v.edgePriority(e)
		v.paintBrailleBezier(area, sx, sy, dx, dy, prio, fg)
		// Crisp arrowhead right before destination input port.
		ax, ay := dx-1-area.X, dy-area.Y
		if ax >= 0 && ax < area.Width && ay >= 0 && ay < area.Height {
			mod := cell.AttrNone
			if prio >= prioActive {
				mod = cell.AttrBold
			}
			buf.SetRune(dx-1, dy, '▸', fg, cell.DefaultColor(), mod)
		}
	}

	v.flushBrailleGrid(buf, area)
}

func (v *diagramView) paintBrailleBezier(area buffer.Rect, x0, y0, x1, y1 int, prio uint8, fg cell.Color) {
	sx0 := float64((x0-area.X)*2 + 1)
	sy0 := float64((y0-area.Y)*4 + 2)
	sx1 := float64((x1-area.X)*2 + 1)
	sy1 := float64((y1-area.Y)*4 + 2)

	span := sx1 - sx0
	if span < 0 {
		span = -span
	}
	offset := max(8.0, span*0.5)
	cx0 := sx0 + offset
	cy0 := sy0
	cx1 := sx1 - offset
	cy1 := sy1

	setDot := func(px, py int) {
		v.brailleCanvas.SetPixel(px, py)
		cx, cy := px/2, py/4
		if cx >= 0 && cx < area.Width && cy >= 0 && cy < area.Height {
			idx := cy*area.Width + cx
			if prio >= v.braillePrio[idx] {
				v.braillePrio[idx] = prio
				v.brailleColors[idx] = fg
			}
		}
	}

	drawSubLine := func(ax, ay, bx, by int) {
		dx := absInt(bx - ax)
		dy := absInt(by - ay)
		stepX := 1
		if ax >= bx {
			stepX = -1
		}
		stepY := 1
		if ay >= by {
			stepY = -1
		}
		err := dx - dy
		for {
			setDot(ax, ay)
			if ax == bx && ay == by {
				break
			}
			e2 := 2 * err
			if e2 > -dy {
				err -= dy
				ax += stepX
			}
			if e2 < dx {
				err += dx
				ay += stepY
			}
		}
	}

	const steps = 32
	prevX, prevY := int(sx0+0.5), int(sy0+0.5)
	for i := 1; i <= steps; i++ {
		t := float64(i) / float64(steps)
		u := 1.0 - t
		fx := u*u*u*sx0 + 3*u*u*t*cx0 + 3*u*t*t*cx1 + t*t*t*sx1
		fy := u*u*u*sy0 + 3*u*u*t*cy0 + 3*u*t*t*cy1 + t*t*t*sy1
		nx, ny := int(fx+0.5), int(fy+0.5)
		drawSubLine(prevX, prevY, nx, ny)
		prevX, prevY = nx, ny
	}
}

func (v *diagramView) flushBrailleGrid(buf *buffer.Buffer, area buffer.Rect) {
	local := buffer.NewRect(0, 0, area.Width, area.Height)
	if v.scratchBuf == nil || v.scratchBuf.Width() != area.Width || v.scratchBuf.Height() != area.Height {
		v.scratchBuf = buffer.NewBuffer(area.Width, area.Height)
	} else {
		v.scratchBuf.Clear(local)
	}
	v.brailleCanvas.Draw(v.scratchBuf, local)
	for ly := 0; ly < area.Height; ly++ {
		for lx := 0; lx < area.Width; lx++ {
			idx := ly*area.Width + lx
			if v.braillePrio[idx] == prioNone {
				continue
			}
			c := v.scratchBuf.Cell(lx, ly)
			if c == nil || c.Rune == 0 || c.Rune == ' ' {
				continue
			}
			mod := cell.AttrNone
			if v.braillePrio[idx] >= prioActive {
				mod = cell.AttrBold
			}
			buf.SetRune(area.X+lx, area.Y+ly, c.Rune, v.brailleColors[idx], cell.DefaultColor(), mod)
		}
	}
}

func (v *diagramView) drawDragWireOverlay(buf *buffer.Buffer, area buffer.Rect) {
	srcNode, ok := v.findNode(v.wireSrc)
	if !ok || area.IsEmpty() {
		return
	}
	v.brailleCanvas.Resize(area.Width, area.Height)
	v.brailleCanvas.Reset()
	need := area.Width * area.Height
	if cap(v.braillePrio) < need {
		v.braillePrio = make([]uint8, need)
		v.brailleColors = make([]cell.Color, need)
	} else {
		v.braillePrio = v.braillePrio[:need]
		v.brailleColors = v.brailleColors[:need]
		clear(v.braillePrio)
	}
	sx, sy := v.outputPortScreen(srcNode, area)
	v.paintBrailleBezier(area, sx, sy, v.wireCurX, v.wireCurY, prioHighlight, colCyan)
	v.flushBrailleGrid(buf, area)
}

func (v *diagramView) cardRect(n diagramNode, area buffer.Rect) buffer.Rect {
	pos := v.nodePos(n.id)
	return buffer.NewRect(area.X+pos.X-v.panX, area.Y+pos.Y-v.panY, n.width, n.height)
}

func (v *diagramView) outputPortScreen(n diagramNode, area buffer.Rect) (int, int) {
	r := v.cardRect(n, area)
	return r.Right() - 1, r.Y + r.Height/2
}

func (v *diagramView) inputPortScreen(n diagramNode, area buffer.Rect) (int, int) {
	r := v.cardRect(n, area)
	return r.X, r.Y + r.Height/2
}

func (v *diagramView) isNodeHighlighted(n diagramNode) bool {
	if v.highlight == nil {
		return false
	}
	switch n.kind {
	case nodeRule:
		return v.highlight.MatchedRuleIndex == n.ruleIdx
	case nodeDefault:
		return v.highlight.MatchedRuleIndex < 0 || v.highlight.MatchedSource == "default"
	case nodeGroup:
		return v.highlight.TargetOutbound == n.title || slices.Contains(v.highlight.GraphHops, n.title)
	case nodeOutbound:
		return v.highlight.TargetOutbound == n.title ||
			v.highlight.ResolvedLeader == n.title ||
			slices.Contains(v.highlight.GraphHops, n.title)
	}
	return false
}

func (v *diagramView) drawNodeCard(buf *buffer.Buffer, area buffer.Rect, n diagramNode) {
	r := v.cardRect(n, area)
	vis := r.Intersection(area)
	if vis.IsEmpty() {
		return
	}

	selected := v.selectedID == n.id
	hovered := v.hoverID == n.id
	hi := v.isNodeHighlighted(n)
	isConnectSrc := (v.connectMode && v.connectSrc == n.id) || (v.wireDragging && v.wireSrc == n.id)
	isValidDrop := (v.wireDragging && isValidConnection(v.wireSrc, n.id)) || (v.connectMode && isValidConnection(v.connectSrc, n.id))
	isSnap := v.wireDragging && v.wireSnapID == n.id

	bg := cell.DefaultColor()

	borderFg := colBorder
	titleFg := colText
	switch {
	case isConnectSrc:
		borderFg = colYellow
		titleFg = colYellow
	case isSnap:
		borderFg = colGreen
		titleFg = colGreen
	case hi:
		borderFg = colGreen
		titleFg = colGreen
	case isValidDrop:
		borderFg = colMint
		titleFg = colMint
	case selected:
		borderFg = colCyan
		titleFg = colCyan
	case hovered:
		borderFg = colViolet
		titleFg = colCyan
	}

	blank := strings.Repeat(" ", vis.Width)
	for y := vis.Y; y < vis.Bottom(); y++ {
		buf.SetString(vis.X, y, blank, colText, bg, cell.AttrNone)
	}

	titleLabel := " " + n.title + " "
	if hi {
		titleLabel = " * " + n.title + " "
	} else if isSnap {
		titleLabel = " ▸ DROP: " + n.title + " "
	} else if selected {
		titleLabel = " > " + n.title + " "
	}

	if r.X >= area.X && r.Y >= area.Y && r.Right() <= area.Right() && r.Bottom() <= area.Bottom() {
		box := style.NewStyle().
			Border(style.BorderRounded).
			BorderForeground(borderFg)
		box.Draw(buf, r, "")
		drawBorderTitle(buf, r, titleLabel, titleFg, bg)
	} else {
		drawClippedLine(buf, vis.X, vis.Y, vis.Width, "["+n.title+"]", titleFg, bg, cell.AttrBold)
	}

	v.spatial.Register("card:"+n.id, vis, 10, n.id)

	textX := r.X + 2
	innerW := r.Width - 4
	mode := v.effectiveMode()
	if innerW > 0 {
		switch n.kind {
		case nodeRule:
			var summary string
			if n.ruleIdx >= 0 && n.ruleIdx < len(v.routes.Routes) {
				summary = summarizeRuleMatch(v.routes.Routes[n.ruleIdx].Match)
			}
			v.drawCardLine(buf, area, textX, r.Y+1, innerW, summary, colText, bg, cell.AttrNone)
			targetStr := "▸ " + emptyDash(n.target)
			targetCol := colMint
			switch {
			case mode != trectacore.ModeRule:
				targetStr += " (bypassed)"
				targetCol = colMuted
			case n.target == "block":
				targetCol = colRed
			case n.target == "direct":
				targetCol = colGreen
			}
			v.drawCardLine(buf, area, textX, r.Y+2, innerW, targetStr, targetCol, bg, cell.AttrBold)

		case nodeDefault:
			desc := "Unmatched traffic"
			dest := n.target
			destCol := colMint
			if mode == trectacore.ModeGlobal {
				desc = "GLOBAL active override"
				destCol = colCyan
			} else if mode == trectacore.ModeDirect {
				desc = "DIRECT bypass active"
				dest = "direct"
				destCol = colYellow
			}
			v.drawCardLine(buf, area, textX, r.Y+1, innerW, desc, colText, bg, cell.AttrNone)
			v.drawCardLine(buf, area, textX, r.Y+2, innerW, "▸ "+emptyDash(dest), destCol, bg, cell.AttrBold)

		case nodeGroup:
			leaderDisp := emptyDash(n.leader)
			hdr := fmt.Sprintf("[%s] ▸ %s", n.strategy, leaderDisp)
			v.drawCardLine(buf, area, textX, r.Y+1, innerW, hdr, colCyan, bg, cell.AttrBold)

			shown := min(len(n.members), diagramMaxMems)
			nameCap := max(8, innerW-9)
			for i := 0; i < shown; i++ {
				m := n.members[i]
				rowY := r.Y + 2 + i
				if rowY < area.Y || rowY >= area.Bottom() {
					continue
				}
				prefix := "○ "
				fg := colText
				mod := cell.AttrNone
				pinFg := colWireDim
				pinRune := '◦'
				if m == n.leader {
					prefix = "◉ "
					fg = colGreen
					mod = cell.AttrBold
					pinFg = colGreen
					pinRune = '●'
				}
				rttStr := "--"
				if res, ok := v.latencies[m]; ok {
					if !res.OK {
						prefix = "× "
						rttStr = "DEAD"
						fg = colRed
						pinFg = colRed
					} else {
						rttStr = fmt.Sprintf("%dms", res.LatencyMS)
					}
				}
				fmtStr := fmt.Sprintf("%%s%%-%ds %%6s", nameCap)
				line := fmt.Sprintf(fmtStr, prefix, clipRunes(m, nameCap), rttStr)
				v.drawCardLine(buf, area, textX, rowY, innerW, line, fg, bg, mod)
				if px := r.Right() - 1; px >= area.X && px < area.Right() {
					buf.SetRune(px, rowY, pinRune, pinFg, bg, mod)
				}

				// Register clickable member hit region ONLY for select groups so url-test/fallback cards stay draggable from anywhere inside!
				if n.strategy == "select" {
					memRect := buffer.NewRect(r.X+1, rowY, max(1, r.Width-2), 1).Intersection(area)
					v.spatial.Register("member:"+n.title+":"+m, memRect, 15, m)
				}
			}
			if len(n.members) > diagramMaxMems || n.deadHidden > 0 {
				extraY := r.Y + 2 + shown
				var parts []string
				if len(n.members) > diagramMaxMems {
					parts = append(parts, fmt.Sprintf("+%d more", len(n.members)-diagramMaxMems))
				}
				if n.deadHidden > 0 {
					parts = append(parts, fmt.Sprintf("%d dead hidden", n.deadHidden))
				}
				v.drawCardLine(buf, area, textX, extraY, innerW, strings.Join(parts, " · "), colMuted, bg, cell.AttrNone)
			}

		case nodeGroupPlaceholder:
			v.drawCardLine(buf, area, textX, r.Y+1, innerW, "Auto-fastest / Failover", colMuted, bg, cell.AttrNone)
			v.drawCardLine(buf, area, textX, r.Y+2, innerW, "Click / [G] to create", colCyan, bg, cell.AttrBold)

		case nodeOutbound:
			rttStr := "--"
			rttCol := colMuted
			dot := "○"
			if n.obType == "block" {
				dot = "×"
				rttStr = "DROP"
				rttCol = colRed
			} else if res, ok := v.latencies[n.title]; ok {
				if !res.OK {
					dot = "×"
					rttStr = "ERR"
					rttCol = colRed
				} else {
					dot = "●"
					rttStr = fmt.Sprintf("%dms", res.LatencyMS)
					if res.CountryCode != "" {
						rttStr += " " + res.CountryCode
					}
					switch {
					case res.LatencyMS < 120:
						rttCol = colGreen
					case res.LatencyMS < 350:
						rttCol = colYellow
					default:
						rttCol = colRed
					}
				}
			}
			typeLine := fmt.Sprintf("%s [%s] %s", dot, strings.ToUpper(emptyDash(n.obType)), rttStr)
			v.drawCardLine(buf, area, textX, r.Y+1, innerW, typeLine, rttCol, bg, cell.AttrBold)

			st := v.stats.Outbounds[n.title]
			statLine := fmt.Sprintf("Req:%d · Act:%d · Err:%d", st.Requests, st.Active, st.Errors)
			statCol := colText
			if st.Errors > 0 {
				statCol = colYellow
			}
			v.drawCardLine(buf, area, textX, r.Y+2, innerW, statLine, statCol, bg, cell.AttrNone)
		}
	}

	// Input / Output ports (tight, unambiguous hit boxes so they don't steal interior card drags!)
	if n.kind == nodeGroup || n.kind == nodeOutbound {
		px, py := v.inputPortScreen(n, area)
		if area.Contains(px, py) {
			portRune := '●'
			portFg := colCyan
			if isSnap {
				portRune = '◈'
				portFg = colGreen
			}
			buf.SetRune(px, py, portRune, portFg, bg, cell.AttrBold)
			portRect := buffer.NewRect(px-1, py, 2, 1).Intersection(area)
			v.spatial.Register("port_in:"+n.id, portRect, 20, n.id)
		}
	}
	if n.kind == nodeRule || n.kind == nodeDefault || n.kind == nodeGroup {
		px, py := v.outputPortScreen(n, area)
		if area.Contains(px, py) {
			portRune := '●'
			portFg := colMint
			if v.hoverPort == "port_out:"+n.id || (v.wireDragging && v.wireSrc == n.id) {
				portRune = '◈'
				portFg = colYellow
			}
			buf.SetRune(px, py, portRune, portFg, bg, cell.AttrBold)
			// Keep output port hit zone right on the port glyph (+1 col outside right border) so card body clicks always drag cleanly.
			portRect := buffer.NewRect(px, py-1, 2, 3).Intersection(area)
			v.spatial.Register("port_out:"+n.id, portRect, 20, n.id)
		}
	}
}

func strategyIcon(strat string) string {
	switch strings.ToLower(strat) {
	case "url-test", "least-latency":
		return ">>"
	case "select":
		return "::"
	case "fallback":
		return "<>"
	default:
		return "=="
	}
}

func ruleKindLabel(m trectacore.MatchRule) string {
	switch {
	case len(m.ProcessNames) > 0 || len(m.ProcessPaths) > 0:
		return "App"
	case len(m.ExactDomains) > 0 || len(m.DomainSuffix) > 0 || len(m.DomainKeywords) > 0 || len(m.DomainRegex) > 0 || len(m.URLRegex) > 0:
		return "Domain"
	case len(m.GeoSite) > 0 || len(m.GeoIP) > 0:
		return "Geo"
	case len(m.DestCIDRs) > 0 || len(m.ClientCIDRs) > 0:
		return "CIDR"
	case len(m.Ports) > 0 || len(m.PortRanges) > 0:
		return "Port"
	case len(m.Subjects) > 0:
		return "Subj"
	default:
		return "Rule"
	}
}

func (v *diagramView) drawCardLine(buf *buffer.Buffer, area buffer.Rect, x, y, maxW int, text string, fg, bg cell.Color, mod cell.Modifier) {
	if y < area.Y || y >= area.Bottom() || maxW <= 0 {
		return
	}
	if x < area.X {
		shift := area.X - x
		rs := []rune(text)
		if shift >= len(rs) {
			return
		}
		text = string(rs[shift:])
		maxW -= shift
		x = area.X
	}
	if x >= area.Right() {
		return
	}
	if x+maxW > area.Right() {
		maxW = area.Right() - x
	}
	drawClippedLine(buf, x, y, maxW, text, fg, bg, mod)
}

func summarizeRuleMatch(m trectacore.MatchRule) string {
	var parts []string
	extra := 0
	if len(m.ExactDomains) > 0 {
		parts = append(parts, m.ExactDomains[0])
		extra += len(m.ExactDomains) - 1
	} else if len(m.DomainSuffix) > 0 {
		parts = append(parts, "*"+m.DomainSuffix[0])
		extra += len(m.DomainSuffix) - 1
	} else if len(m.DomainKeywords) > 0 {
		parts = append(parts, "~"+m.DomainKeywords[0])
		extra += len(m.DomainKeywords) - 1
	}
	if len(m.GeoSite) > 0 {
		parts = append(parts, "geosite:"+m.GeoSite[0])
		extra += len(m.GeoSite) - 1
	}
	if len(m.GeoIP) > 0 {
		parts = append(parts, "geoip:"+m.GeoIP[0])
		extra += len(m.GeoIP) - 1
	}
	if len(m.ProcessNames) > 0 {
		parts = append(parts, m.ProcessNames[0])
		extra += len(m.ProcessNames) - 1
	}
	if len(m.DestCIDRs) > 0 {
		parts = append(parts, m.DestCIDRs[0])
		extra += len(m.DestCIDRs) - 1
	}
	if len(m.Ports) > 0 {
		parts = append(parts, fmt.Sprintf(":%d", m.Ports[0]))
		extra += len(m.Ports) - 1
	}
	if len(parts) == 0 {
		return "* (any traffic)"
	}
	s := strings.Join(parts, ", ")
	if extra > 0 {
		s += fmt.Sprintf(" (+%d)", extra)
	}
	return s
}

func isValidConnection(srcID, dstID string) bool {
	if srcID == "" || dstID == "" || srcID == dstID || dstID == "placeholder:group" || srcID == "placeholder:group" {
		return false
	}
	if strings.HasPrefix(srcID, "rule:") || srcID == "default:policy" {
		return strings.HasPrefix(dstID, "group:") || strings.HasPrefix(dstID, "outbound:")
	}
	if strings.HasPrefix(srcID, "group:") {
		return strings.HasPrefix(dstID, "outbound:")
	}
	return false
}

func (v *diagramView) Update(msg tea.Msg, area buffer.Rect) bool {
	switch msg := msg.(type) {
	case tea.MouseMsg:
		return v.handleMouse(msg, area)
	case tea.KeyMsg:
		return v.handleKey(msg)
	}
	return false
}

func (v *diagramView) finishStuckDragIfNeeded() bool {
	changed := false
	if v.cardDragging {
		v.cardDragging = false
		v.dragNodeID = ""
		if v.dragMoved && v.onLayoutSave != nil {
			v.layoutDirty = true
			v.onLayoutSave(v.cloneLayout())
		}
		v.dragMoved = false
		changed = true
	}
	if v.wireDragging {
		v.wireDragging = false
		v.wireSrc = ""
		v.wireSnapID = ""
		changed = true
	}
	if v.panDragging {
		v.panDragging = false
		changed = true
	}
	return changed
}

func (v *diagramView) handleMouse(msg tea.MouseMsg, area buffer.Rect) bool {
	// Mouse wheel scrolling on canvas
	switch msg.Button {
	case input.MouseWheelUp:
		if area.Contains(msg.X, msg.Y) {
			if msg.HasShift() {
				v.panX = max(0, v.panX-4)
			} else {
				v.panY = max(0, v.panY-2)
			}
			return true
		}
	case input.MouseWheelDown:
		if area.Contains(msg.X, msg.Y) {
			if msg.HasShift() {
				v.panX += 4
			} else {
				v.panY += 2
			}
			return true
		}
	}

	switch msg.Action {
	case input.MousePress:
		if msg.Button != input.MouseLeft {
			return false
		}
		hit, ok := v.spatial.HitTest(msg.X, msg.Y)
		if !ok {
			if area.Contains(msg.X, msg.Y) {
				v.panDragging = true
				v.panLastX = msg.X
				v.panLastY = msg.Y
				return true
			}
			return false
		}

		switch {
		case strings.HasPrefix(hit.ID, "port_out:"):
			id := strings.TrimPrefix(hit.ID, "port_out:")
			v.selectedID = id
			v.wireDragging = true
			v.wireSrc = id
			v.wireCurX = msg.X
			v.wireCurY = msg.Y
			v.wireSnapID = ""
			return true

		case strings.HasPrefix(hit.ID, "member:"):
			rest := strings.TrimPrefix(hit.ID, "member:")
			if idx := strings.IndexByte(rest, ':'); idx > 0 {
				grp := rest[:idx]
				mem := rest[idx+1:]
				v.selectedID = "group:" + grp
				if gNode, found := v.findNode("group:" + grp); found && gNode.strategy == "select" {
					if v.onSelectMember != nil {
						v.onSelectMember(grp, mem)
					}
				}
				return true
			}

		case strings.HasPrefix(hit.ID, "card:"):
			id := strings.TrimPrefix(hit.ID, "card:")
			v.selectedID = id
			if id == "placeholder:group" {
				if v.onEditNode != nil {
					v.onEditNode(id)
				}
				return true
			}
			if v.dblClick.click(v.nodeIndex(id)) {
				v.cardDragging = false
				v.dragMoved = false
				if v.onEditNode != nil {
					v.onEditNode(id)
				}
				return true
			}
			pos := v.nodePos(id)
			v.cardDragging = true
			v.dragNodeID = id
			v.dragOrigPos = pos
			v.dragMoved = false
			v.dragOffX = msg.X - (area.X + pos.X - v.panX)
			v.dragOffY = msg.Y - (area.Y + pos.Y - v.panY)
			return true
		}

	case input.MouseMotion:
		// If no button is pressed during MouseMotion, clear any stuck drag and update hover highlights.
		if msg.Button == input.MouseNone {
			dirty := v.finishStuckDragIfNeeded()
			prevHover := v.hoverID
			prevPort := v.hoverPort
			v.hoverID = ""
			v.hoverPort = ""
			if hit, ok := v.spatial.HitTest(msg.X, msg.Y); ok {
				switch {
				case strings.HasPrefix(hit.ID, "port_out:"):
					v.hoverPort = hit.ID
					v.hoverID = strings.TrimPrefix(hit.ID, "port_out:")
				case strings.HasPrefix(hit.ID, "port_in:"):
					v.hoverID = strings.TrimPrefix(hit.ID, "port_in:")
				case strings.HasPrefix(hit.ID, "member:"):
					rest := strings.TrimPrefix(hit.ID, "member:")
					if idx := strings.IndexByte(rest, ':'); idx > 0 {
						v.hoverID = "group:" + rest[:idx]
					}
				case strings.HasPrefix(hit.ID, "card:"):
					v.hoverID = strings.TrimPrefix(hit.ID, "card:")
				}
			}
			return dirty || prevHover != v.hoverID || prevPort != v.hoverPort
		}
		fallthrough

	case input.MouseDrag:
		if v.wireDragging {
			v.wireCurX = msg.X
			v.wireCurY = msg.Y
			v.wireSnapID = ""
			for _, h := range v.spatial.HitTestAll(msg.X, msg.Y) {
				var dst string
				if strings.HasPrefix(h.ID, "port_in:") {
					dst = strings.TrimPrefix(h.ID, "port_in:")
				} else if strings.HasPrefix(h.ID, "card:") {
					dst = strings.TrimPrefix(h.ID, "card:")
				}
				if isValidConnection(v.wireSrc, dst) {
					v.wireSnapID = dst
					break
				}
			}
			return true
		}
		if v.cardDragging && v.dragNodeID != "" {
			nx := max(0, msg.X-area.X+v.panX-v.dragOffX)
			ny := max(0, msg.Y-area.Y+v.panY-v.dragOffY)
			if v.layout[v.dragNodeID].X == nx && v.layout[v.dragNodeID].Y == ny && v.dragMoved {
				return false
			}
			if nx != v.dragOrigPos.X || ny != v.dragOrigPos.Y {
				v.dragMoved = true
				v.layoutDirty = true
			}
			v.layout[v.dragNodeID] = config.DiagramNodePos{X: nx, Y: ny}
			return true
		}
		if v.panDragging {
			dx := msg.X - v.panLastX
			dy := msg.Y - v.panLastY
			if dx == 0 && dy == 0 {
				return false
			}
			v.panX = max(0, v.panX-dx)
			v.panY = max(0, v.panY-dy)
			v.panLastX = msg.X
			v.panLastY = msg.Y
			return true
		}

	case input.MouseRelease:
		if v.cardDragging {
			moved := v.dragMoved
			v.cardDragging = false
			v.dragNodeID = ""
			v.dragMoved = false
			if moved && v.onLayoutSave != nil {
				v.onLayoutSave(v.cloneLayout())
			}
			return true
		}
		if v.wireDragging {
			src := v.wireSrc
			v.wireDragging = false
			v.wireSrc = ""
			v.wireSnapID = ""
			for _, h := range v.spatial.HitTestAll(msg.X, msg.Y) {
				var dst string
				if strings.HasPrefix(h.ID, "port_in:") {
					dst = strings.TrimPrefix(h.ID, "port_in:")
				} else if strings.HasPrefix(h.ID, "card:") {
					dst = strings.TrimPrefix(h.ID, "card:")
				}
				if isValidConnection(src, dst) {
					if v.onConnect != nil {
						v.onConnect(src, dst)
					}
					break
				}
			}
			return true
		}
		if v.panDragging {
			v.panDragging = false
			return true
		}
	}
	return false
}

func (v *diagramView) handleKey(msg tea.KeyMsg) bool {
	if msg.Key.HasShift() {
		switch msg.Key.Type {
		case input.KeyLeft:
			return v.nudgeSelected(-2, 0)
		case input.KeyRight:
			return v.nudgeSelected(2, 0)
		case input.KeyUp:
			return v.nudgeSelected(0, -1)
		case input.KeyDown:
			return v.nudgeSelected(0, 1)
		}
	}

	switch msg.Key.Type {
	case input.KeyTab:
		v.cycleSelection(1)
		return true
	case input.KeyBacktab:
		v.cycleSelection(-1)
		return true
	case input.KeyUp:
		v.moveSpatial(0, -1)
		return true
	case input.KeyDown:
		v.moveSpatial(0, 1)
		return true
	case input.KeyLeft:
		v.moveSpatial(-1, 0)
		return true
	case input.KeyRight:
		v.moveSpatial(1, 0)
		return true
	case input.KeyEsc:
		if v.connectMode {
			v.connectMode = false
			v.connectSrc = ""
			return true
		}
		if v.highlight != nil {
			v.SetHighlight(nil)
			return true
		}
		return false
	case input.KeyEnter:
		if v.connectMode {
			if isValidConnection(v.connectSrc, v.selectedID) && v.onConnect != nil {
				v.onConnect(v.connectSrc, v.selectedID)
			}
			v.connectMode = false
			v.connectSrc = ""
			return true
		}
		if v.selectedID != "" && v.onEditNode != nil {
			v.onEditNode(v.selectedID)
			return true
		}
	case input.KeyRune:
		switch msg.Key.Rune {
		case 'c', 'C':
			if !v.connectMode {
				if strings.HasPrefix(v.selectedID, "rule:") || v.selectedID == "default:policy" || strings.HasPrefix(v.selectedID, "group:") {
					v.connectMode = true
					v.connectSrc = v.selectedID
					return true
				}
				return false
			}
			if isValidConnection(v.connectSrc, v.selectedID) && v.onConnect != nil {
				v.onConnect(v.connectSrc, v.selectedID)
			}
			v.connectMode = false
			v.connectSrc = ""
			return true
		case 'a', 'A':
			v.AutoLayout()
			if v.onLayoutSave != nil {
				v.onLayoutSave(v.cloneLayout())
			}
			return true
		case 'd', 'D':
			v.ToggleHideDead()
			return true
		case 'p', 'P':
			v.ToggleWireStyle()
			return true
		case 't', 'T', 'b', 'B':
			if strings.HasPrefix(v.selectedID, "group:") && v.onBenchmarkGroup != nil {
				v.onBenchmarkGroup(strings.TrimPrefix(v.selectedID, "group:"))
				return true
			}
		case '0':
			v.panX = 0
			v.panY = 0
			return true
		case 'h', 'H':
			v.panX = max(0, v.panX-4)
			return true
		case 'l', 'L':
			v.panX += 4
			return true
		case 'k', 'K':
			v.panY = max(0, v.panY-2)
			return true
		case 'j', 'J':
			v.panY += 2
			return true
		}
	}
	return false
}

func (v *diagramView) nudgeSelected(dx, dy int) bool {
	if v.selectedID == "" || v.selectedID == "placeholder:group" {
		return false
	}
	cur := v.nodePos(v.selectedID)
	next := config.DiagramNodePos{
		X: max(0, cur.X+dx),
		Y: max(0, cur.Y+dy),
	}
	if next == cur {
		return false
	}
	v.layout[v.selectedID] = next
	v.layoutDirty = true
	if v.onLayoutSave != nil {
		v.onLayoutSave(v.cloneLayout())
	}
	return true
}

func (v *diagramView) moveSpatial(dxCol, dy int) {
	if len(v.nodes) == 0 {
		v.selectedID = ""
		return
	}
	cur, ok := v.findNode(v.selectedID)
	if !ok {
		v.selectedID = v.nodes[0].id
		return
	}
	curPos := v.nodePos(cur.id)

	if dxCol != 0 {
		targetCol := cur.col + dxCol
		var bestID string
		bestDist := 1 << 30
		for _, n := range v.nodes {
			if n.col != targetCol {
				continue
			}
			p := v.nodePos(n.id)
			dist := absInt(p.Y - curPos.Y)
			if dist < bestDist {
				bestDist = dist
				bestID = n.id
			}
		}
		// If column 1 has no nodes, skip directly to column 0/2.
		if bestID == "" && targetCol == 1 {
			targetCol += dxCol
			for _, n := range v.nodes {
				if n.col != targetCol {
					continue
				}
				p := v.nodePos(n.id)
				dist := absInt(p.Y - curPos.Y)
				if dist < bestDist {
					bestDist = dist
					bestID = n.id
				}
			}
		}
		if bestID != "" {
			v.selectedID = bestID
		}
		return
	}

	// Vertical navigation within same column (wraps neatly inside column).
	var colNodes []diagramNode
	for _, n := range v.nodes {
		if n.col == cur.col {
			colNodes = append(colNodes, n)
		}
	}
	if len(colNodes) == 0 {
		return
	}
	slices.SortStableFunc(colNodes, func(a, b diagramNode) int {
		pa, pb := v.nodePos(a.id), v.nodePos(b.id)
		if pa.Y != pb.Y {
			return pa.Y - pb.Y
		}
		return strings.Compare(a.id, b.id)
	})
	idx := 0
	for i, n := range colNodes {
		if n.id == cur.id {
			idx = i
			break
		}
	}
	next := (idx + dy + len(colNodes)) % len(colNodes)
	v.selectedID = colNodes[next].id
}

func (v *diagramView) cycleSelection(delta int) {
	if len(v.nodes) == 0 {
		v.selectedID = ""
		return
	}
	idx := v.nodeIndex(v.selectedID)
	if idx < 0 {
		v.selectedID = v.nodes[0].id
		return
	}
	next := (idx + delta + len(v.nodes)) % len(v.nodes)
	v.selectedID = v.nodes[next].id
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
