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
	colMuted     = cell.Color256(243)
	colBorder    = cell.ColorHex("#4A4B68")
	colText      = cell.ColorHex("#D0D0E0")
	colCardBg    = cell.Color256(235)
	colCardSelBg = cell.Color256(236)
)

const (
	diagramRuleW     = 28
	diagramGroupW    = 30
	diagramOutboundW = 26
	diagramMaxMems   = 5
)

type diagramNodeKind uint8

const (
	nodeRule diagramNodeKind = iota
	nodeGroup
	nodeOutbound
)

type diagramNode struct {
	id       string
	kind     diagramNodeKind
	col      int
	title    string
	target   string
	strategy string
	leader   string
	members  []string
	ruleIdx  int
	obType   string
	width    int
	height   int
	autoPos  config.DiagramNodePos
}

type diagramEdge struct {
	srcID     string
	dstID     string
	active    bool
	dead      bool
	highlight bool
}

// diagramView renders an interactive 3-column flow topology (Rules -> Proxy Groups -> Outbounds).
type diagramView struct {
	routes    daemon.RoutesSnapshot
	stats     trectacore.StatsSnapshot
	latencies map[string]trectacore.ProbeResult
	layout    map[string]config.DiagramNodePos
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
	hideDead   bool

	panX int
	panY int

	cardDragging bool
	dragNodeID   string
	dragOffX     int
	dragOffY     int

	wireDragging bool
	wireSrc      string
	wireCurX     int
	wireCurY     int

	panDragging bool
	panLastX    int
	panLastY    int

	connectMode bool
	connectSrc  string

	canvasDim    *widgets.BrailleCanvas
	canvasActive *widgets.BrailleCanvas
	canvasHi     *widgets.BrailleCanvas
	scratchBuf   *buffer.Buffer
}

func newDiagramView() *diagramView {
	return &diagramView{
		layout:       make(map[string]config.DiagramNodePos),
		latencies:    make(map[string]trectacore.ProbeResult),
		spatial:      spatial.NewSpatialMap(),
		dblClick:     newDoubleClickTracker(),
		canvasDim:    widgets.NewBrailleCanvas(1, 1),
		canvasActive: widgets.NewBrailleCanvas(1, 1),
		canvasHi:     widgets.NewBrailleCanvas(1, 1),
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
	for k, res := range latencies {
		mergedLat[k] = res
	}
	v.latencies = mergedLat

	if layout != nil {
		copied := make(map[string]config.DiagramNodePos, len(layout))
		for k, pos := range layout {
			copied[k] = pos
		}
		v.layout = copied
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
	v.rebuildNodes()
	next := make(map[string]config.DiagramNodePos, len(v.nodes))
	for _, n := range v.nodes {
		next[n.id] = n.autoPos
	}
	v.layout = next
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
		out[n.id] = v.nodePos(n.id)
	}
	for k, pos := range v.layout {
		if _, exists := out[k]; !exists {
			out[k] = pos
		}
	}
	return out
}

func (v *diagramView) isDeadMember(name string) bool {
	res, ok := v.latencies[name]
	return ok && !res.OK
}

func (v *diagramView) rebuildNodes() {
	v.nodes = v.nodes[:0]

	// Column 0: Rules
	y0 := 1
	for i, r := range v.routes.Routes {
		id := fmt.Sprintf("rule:%d", i)
		node := diagramNode{
			id:      id,
			kind:    nodeRule,
			col:     0,
			title:   fmt.Sprintf("Rule #%d", i+1),
			target:  r.Outbound,
			ruleIdx: i,
			width:   diagramRuleW,
			height:  4,
			autoPos: config.DiagramNodePos{X: 2, Y: y0},
		}
		v.nodes = append(v.nodes, node)
		y0 += node.height + 1
	}

	// Column 1: Proxy Groups (type == "pool" or Pool != nil)
	// Column 2: Outbounds
	y1 := 1
	y2 := 1
	seenOutbounds := make(map[string]bool)

	for _, ob := range v.routes.Outbounds {
		if ob.Type == "pool" || ob.Pool != nil {
			var strat, leader string
			var members []string
			if ob.Pool != nil {
				strat = ob.Pool.Strategy
				leader = ob.Pool.Selected
				for _, m := range ob.Pool.Members {
					if v.hideDead && v.isDeadMember(m) {
						continue
					}
					members = append(members, m)
				}
			}
			if strat == "" {
				strat = "pool"
			}
			shown := min(len(members), diagramMaxMems)
			h := max(4, 3+shown)
			node := diagramNode{
				id:       "group:" + ob.Name,
				kind:     nodeGroup,
				col:      1,
				title:    ob.Name,
				strategy: strat,
				leader:   leader,
				members:  members,
				width:    diagramGroupW,
				height:   h,
				autoPos:  config.DiagramNodePos{X: 38, Y: y1},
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
			width:   diagramOutboundW,
			height:  4,
			autoPos: config.DiagramNodePos{X: 76, Y: y2},
		}
		v.nodes = append(v.nodes, node)
		y2 += node.height + 1
		seenOutbounds[ob.Name] = true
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
			width:   diagramOutboundW,
			height:  4,
			autoPos: config.DiagramNodePos{X: 76, Y: y2},
		}
		v.nodes = append(v.nodes, node)
		y2 += node.height + 1
	}

	ensureOutbound(v.routes.DefaultOutbound)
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

	if v.selectedID == "" && len(v.nodes) > 0 {
		v.selectedID = v.nodes[0].id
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

	for _, n := range v.nodes {
		switch n.kind {
		case nodeRule:
			dst := v.resolveTargetNodeID(n.target)
			if dst == "" {
				continue
			}
			hi := v.highlight != nil &&
				v.highlight.MatchedRuleIndex == n.ruleIdx &&
				(v.highlight.TargetOutbound == n.target || dst == "group:"+v.highlight.TargetOutbound || dst == "outbound:"+v.highlight.TargetOutbound)
			v.edges = append(v.edges, diagramEdge{
				srcID:     n.id,
				dstID:     dst,
				active:    true,
				highlight: hi,
			})
		case nodeGroup:
			for _, m := range n.members {
				dst := v.resolveTargetNodeID(m)
				if dst == "" {
					continue
				}
				dead := v.isDeadMember(m)
				isLeader := n.leader != "" && n.leader == m
				hi := v.highlight != nil &&
					(v.highlight.TargetOutbound == n.title || slices.Contains(v.highlight.GraphHops, n.title)) &&
					(v.highlight.ResolvedLeader == m || v.highlight.TargetOutbound == m || slices.Contains(v.highlight.GraphHops, m))
				v.edges = append(v.edges, diagramEdge{
					srcID:     n.id,
					dstID:     dst,
					active:    isLeader && !dead,
					dead:      dead,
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
	v.spatial.Reset()

	// 1. Draw wires onto BrailleCanvases first so cards occlude them cleanly.
	v.canvasDim.Resize(area.Width, area.Height)
	v.canvasDim.Reset()
	v.canvasDim.SetColor(colMuted, cell.DefaultColor())

	v.canvasActive.Resize(area.Width, area.Height)
	v.canvasActive.Reset()
	v.canvasActive.SetColor(colGreen, cell.DefaultColor())

	v.canvasHi.Resize(area.Width, area.Height)
	v.canvasHi.Reset()
	v.canvasHi.SetColor(colCyan, cell.DefaultColor())

	for _, e := range v.edges {
		srcNode, ok1 := v.findNode(e.srcID)
		dstNode, ok2 := v.findNode(e.dstID)
		if !ok1 || !ok2 {
			continue
		}
		sx, sy := v.outputPortScreen(srcNode, area)
		dx, dy := v.inputPortScreen(dstNode, area)

		target := v.canvasDim
		if e.highlight {
			target = v.canvasHi
		} else if e.active && !e.dead {
			target = v.canvasActive
		}
		drawBrailleBezier(target, area, sx, sy, dx, dy)
	}

	// Rubber-band drag wire.
	if v.wireDragging && v.wireSrc != "" {
		if srcNode, ok := v.findNode(v.wireSrc); ok {
			sx, sy := v.outputPortScreen(srcNode, area)
			drawBrailleBezier(v.canvasHi, area, sx, sy, v.wireCurX, v.wireCurY)
		}
	}

	v.canvasDim.Draw(buf, area)
	v.overlayBraille(buf, area, v.canvasActive, colGreen, cell.AttrNone)
	v.overlayBraille(buf, area, v.canvasHi, colCyan, cell.AttrBold)

	// 2. Draw node cards on top and register hit regions.
	for _, n := range v.nodes {
		v.drawNodeCard(buf, area, n)
	}
}

func (v *diagramView) overlayBraille(buf *buffer.Buffer, area buffer.Rect, bc *widgets.BrailleCanvas, fg cell.Color, mod cell.Modifier) {
	if area.IsEmpty() {
		return
	}
	local := buffer.NewRect(0, 0, area.Width, area.Height)
	if v.scratchBuf == nil || v.scratchBuf.Width() != area.Width || v.scratchBuf.Height() != area.Height {
		v.scratchBuf = buffer.NewBuffer(area.Width, area.Height)
	} else {
		v.scratchBuf.Clear(local)
	}
	bc.Draw(v.scratchBuf, local)
	for y := 0; y < area.Height; y++ {
		for x := 0; x < area.Width; x++ {
			c := v.scratchBuf.Cell(x, y)
			if c != nil && c.Rune != 0 && c.Rune != ' ' {
				buf.SetRune(area.X+x, area.Y+y, c.Rune, fg, cell.DefaultColor(), mod)
			}
		}
	}
}

func drawBrailleBezier(bc *widgets.BrailleCanvas, area buffer.Rect, x0, y0, x1, y1 int) {
	sx0 := float64((x0-area.X)*2 + 1)
	sy0 := float64((y0-area.Y)*4 + 2)
	sx1 := float64((x1-area.X)*2 + 1)
	sy1 := float64((y1-area.Y)*4 + 2)

	dx := sx1 - sx0
	if dx < 0 {
		dx = -dx
	}
	offset := dx * 0.5
	if offset < 6 {
		offset = 6
	}
	cx0 := sx0 + offset
	cy0 := sy0
	cx1 := sx1 - offset
	cy1 := sy1

	const steps = 24
	prevX, prevY := int(sx0+0.5), int(sy0+0.5)
	for i := 1; i <= steps; i++ {
		t := float64(i) / float64(steps)
		u := 1.0 - t
		fx := u*u*u*sx0 + 3*u*u*t*cx0 + 3*u*t*t*cx1 + t*t*t*sx1
		fy := u*u*u*sy0 + 3*u*u*t*cy0 + 3*u*t*t*cy1 + t*t*t*sy1
		nx, ny := int(fx+0.5), int(fy+0.5)
		bc.DrawLine(prevX, prevY, nx, ny)
		prevX, prevY = nx, ny
	}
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
	hi := v.isNodeHighlighted(n)
	isConnectSrc := v.connectMode && v.connectSrc == n.id

	bg := colCardBg
	if selected {
		bg = colCardSelBg
	}

	borderFg := colBorder
	titleFg := colText
	if isConnectSrc {
		borderFg = colYellow
		titleFg = colYellow
	} else if hi {
		borderFg = colGreen
		titleFg = colGreen
	} else if selected {
		borderFg = colCyan
		titleFg = colCyan
	}

	blank := strings.Repeat(" ", vis.Width)
	for y := vis.Y; y < vis.Bottom(); y++ {
		buf.SetString(vis.X, y, blank, colText, bg, cell.AttrNone)
	}

	if r.X >= area.X && r.Y >= area.Y && r.Right() <= area.Right() && r.Bottom() <= area.Bottom() {
		box := style.NewStyle().
			Border(style.BorderRounded).
			BorderForeground(borderFg)
		box.Draw(buf, r, "")
		drawBorderTitle(buf, r, " "+n.title+" ", titleFg, bg)
	} else {
		// Partially clipped card: draw simple title on top visible row.
		drawClippedLine(buf, vis.X, vis.Y, vis.Width, "["+n.title+"]", titleFg, bg, cell.AttrBold)
	}

	v.spatial.Register("card:"+n.id, vis, 10, n.id)

	innerW := r.Width - 2
	if innerW > 0 {
		switch n.kind {
		case nodeRule:
			summary := summarizeRuleMatch(v.routes.Routes[n.ruleIdx].Match)
			v.drawCardLine(buf, area, r.X+1, r.Y+1, innerW, summary, colText, bg, cell.AttrNone)
			v.drawCardLine(buf, area, r.X+1, r.Y+2, innerW, "-> "+n.target, colMint, bg, cell.AttrBold)

		case nodeGroup:
			leaderDisp := n.leader
			if leaderDisp == "" {
				leaderDisp = "-"
			}
			hdr := fmt.Sprintf("[%s] %s", n.strategy, leaderDisp)
			v.drawCardLine(buf, area, r.X+1, r.Y+1, innerW, hdr, colCyan, bg, cell.AttrBold)

			shown := min(len(n.members), diagramMaxMems)
			for i := 0; i < shown; i++ {
				m := n.members[i]
				rowY := r.Y + 2 + i
				if rowY < area.Y || rowY >= area.Bottom() {
					continue
				}
				prefix := "  "
				fg := colText
				if m == n.leader {
					prefix = "* "
					fg = colGreen
				}
				rttStr := "--"
				if res, ok := v.latencies[m]; ok {
					if !res.OK {
						rttStr = "DEAD"
						fg = colRed
					} else {
						rttStr = fmt.Sprintf("%dms", res.LatencyMS)
					}
				}
				line := fmt.Sprintf("%s%-14s %6s", prefix, clipRunes(m, 14), rttStr)
				v.drawCardLine(buf, area, r.X+1, rowY, innerW, line, fg, bg, cell.AttrNone)

				memRect := buffer.NewRect(r.X+1, rowY, innerW, 1).Intersection(area)
				v.spatial.Register("member:"+n.title+":"+m, memRect, 15, m)
			}

		case nodeOutbound:
			rttStr := "--"
			rttCol := colMuted
			if res, ok := v.latencies[n.title]; ok {
				if !res.OK {
					rttStr = "ERR"
					rttCol = colRed
				} else {
					rttStr = fmt.Sprintf("%dms", res.LatencyMS)
					rttCol = colGreen
				}
			}
			typeLine := fmt.Sprintf("%s · %s", n.obType, rttStr)
			v.drawCardLine(buf, area, r.X+1, r.Y+1, innerW, typeLine, rttCol, bg, cell.AttrNone)

			st := v.stats.Outbounds[n.title]
			statLine := fmt.Sprintf("Req %d · Act %d · Err %d", st.Requests, st.Active, st.Errors)
			statCol := colText
			if st.Errors > 0 {
				statCol = colYellow
			}
			v.drawCardLine(buf, area, r.X+1, r.Y+2, innerW, statLine, statCol, bg, cell.AttrNone)
		}
	}

	// Ports
	if n.kind == nodeGroup || n.kind == nodeOutbound {
		px, py := v.inputPortScreen(n, area)
		if area.Contains(px, py) {
			buf.SetRune(px, py, '●', colCyan, bg, cell.AttrBold)
			portRect := buffer.NewRect(px-1, py-1, 3, 3).Intersection(area)
			v.spatial.Register("port_in:"+n.id, portRect, 20, n.id)
		}
	}
	if n.kind == nodeRule || n.kind == nodeGroup {
		px, py := v.outputPortScreen(n, area)
		if area.Contains(px, py) {
			buf.SetRune(px, py, '●', colMint, bg, cell.AttrBold)
			portRect := buffer.NewRect(px-1, py-1, 3, 3).Intersection(area)
			v.spatial.Register("port_out:"+n.id, portRect, 20, n.id)
		}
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
	if len(m.ExactDomains) > 0 {
		parts = append(parts, m.ExactDomains[0])
	} else if len(m.DomainSuffix) > 0 {
		parts = append(parts, "*"+m.DomainSuffix[0])
	} else if len(m.DomainKeywords) > 0 {
		parts = append(parts, "~"+m.DomainKeywords[0])
	}
	if len(m.ProcessNames) > 0 {
		parts = append(parts, "proc:"+m.ProcessNames[0])
	}
	if len(m.DestCIDRs) > 0 {
		parts = append(parts, m.DestCIDRs[0])
	}
	if len(m.Ports) > 0 {
		parts = append(parts, fmt.Sprintf(":%d", m.Ports[0]))
	}
	if len(parts) == 0 {
		return "* (any)"
	}
	return strings.Join(parts, " ")
}

func isValidConnection(srcID, dstID string) bool {
	if srcID == "" || dstID == "" || srcID == dstID {
		return false
	}
	if strings.HasPrefix(srcID, "rule:") {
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

func (v *diagramView) handleMouse(msg tea.MouseMsg, area buffer.Rect) bool {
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
			if v.dblClick.click(v.nodeIndex(id)) {
				if v.onEditNode != nil {
					v.onEditNode(id)
				}
				return true
			}
			pos := v.nodePos(id)
			v.cardDragging = true
			v.dragNodeID = id
			v.dragOffX = msg.X - (area.X + pos.X - v.panX)
			v.dragOffY = msg.Y - (area.Y + pos.Y - v.panY)
			return true
		}

	case input.MouseMotion, input.MouseDrag:
		if v.wireDragging {
			v.wireCurX = msg.X
			v.wireCurY = msg.Y
			return true
		}
		if v.cardDragging && v.dragNodeID != "" {
			nx := max(0, msg.X-area.X+v.panX-v.dragOffX)
			ny := max(0, msg.Y-area.Y+v.panY-v.dragOffY)
			v.layout[v.dragNodeID] = config.DiagramNodePos{X: nx, Y: ny}
			return true
		}
		if v.panDragging {
			dx := msg.X - v.panLastX
			dy := msg.Y - v.panLastY
			v.panX = max(0, v.panX-dx)
			v.panY = max(0, v.panY-dy)
			v.panLastX = msg.X
			v.panLastY = msg.Y
			return true
		}

	case input.MouseRelease:
		if v.cardDragging {
			v.cardDragging = false
			v.dragNodeID = ""
			if v.onLayoutSave != nil {
				v.onLayoutSave(v.cloneLayout())
			}
			return true
		}
		if v.wireDragging {
			src := v.wireSrc
			v.wireDragging = false
			v.wireSrc = ""
			hits := v.spatial.HitTestAll(msg.X, msg.Y)
			for _, h := range hits {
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
	switch msg.Key.Type {
	case input.KeyTab, input.KeyDown, input.KeyRight:
		v.cycleSelection(1)
		return true
	case input.KeyBacktab, input.KeyUp, input.KeyLeft:
		v.cycleSelection(-1)
		return true
	case input.KeyEsc:
		if v.connectMode {
			v.connectMode = false
			v.connectSrc = ""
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
				if strings.HasPrefix(v.selectedID, "rule:") || strings.HasPrefix(v.selectedID, "group:") {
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
			v.hideDead = !v.hideDead
			v.rebuildNodes()
			return true
		case 't', 'T', 'b', 'B':
			if strings.HasPrefix(v.selectedID, "group:") && v.onBenchmarkGroup != nil {
				v.onBenchmarkGroup(strings.TrimPrefix(v.selectedID, "group:"))
				return true
			}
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
