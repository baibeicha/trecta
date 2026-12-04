package tui

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/core/cell"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/layout"
	"github.com/baibeicha/goatui/pkg/style"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/widgets"
	"github.com/baibeicha/goatui/pkg/window"
	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/pipeline"
	"github.com/baibeicha/trectacore/process"
	"github.com/baibeicha/trectacore/router"
)

const (
	defaultSSRFHeight   = 5
	defaultOutboundsPct = 42

	routesViewProxies = 0
	routesViewRules   = 1
	routesViewDiagram = 2
)

type diagToolbarBtn struct {
	id   string
	rect buffer.Rect
}

type routesScreen struct {
	window.BaseScreen

	onRefresh             func()
	onUpdate              func(daemon.RoutesSnapshot) error
	onSave                func() (string, error)
	onBenchmark           func()
	onSetMode             func(string) error
	onExplainRoute        func(router.Input) (trectacore.RouteExplanation, error)
	onSelectMember        func(group, member string) error
	onBenchmarkGroup      func(group string) (trectacore.GroupBenchmarkResult, error)
	onSaveDiagram         func(map[string]config.DiagramNodePos) error
	onToggleRuleGroup     func(name string, enabled bool, outbound string) error
	onActivateRuleProfile func(profile string) error
	appPickerFn           func(selected []string, onPick func([]string)) window.Modal

	snapshot     daemon.RoutesSnapshot
	stats        trectacore.StatsSnapshot
	latencies    map[string]trectacore.ProbeResult
	loadErr      string
	statusNote   string
	outboundsTbl *resizableTable
	routesTbl    *resizableTable

	viewMode           int
	prevNonDiagramView int
	proxies            proxiesViewState
	rules              rulesViewState

	diagram         *diagramView
	lastDiagramArea buffer.Rect
	diagButtons     []diagToolbarBtn
	pendingModal    window.Modal

	focusedPanel int // 0: SSRF, 1: Outbounds, 2: Routes (legacy compat)
	ssrfHeight   int
	outboundsPct int
	panes        paneLayout

	lastSSRFArea    buffer.Rect
	lastObArea      buffer.Rect
	lastRtArea      buffer.Rect
	tableModeBtn    buffer.Rect
	tableDiagramBtn buffer.Rect
	hdrProxiesBtn   buffer.Rect
	hdrRulesBtn     buffer.Rect
	hdrDiagramBtn   buffer.Rect
	hdrProfileBtn   buffer.Rect
	hdrSaveBtn      buffer.Rect
	hdrSSRFBtn      buffer.Rect
	ssrfDblClick    doubleClickTracker
	obDblClick      doubleClickTracker
	rtDblClick      doubleClickTracker
}

func newRoutesScreen(onRefresh func(), onUpdate ...func(daemon.RoutesSnapshot) error) *routesScreen {
	var upd func(daemon.RoutesSnapshot) error
	if len(onUpdate) > 0 {
		upd = onUpdate[0]
	}
	s := &routesScreen{
		onRefresh:    onRefresh,
		onUpdate:     upd,
		viewMode:     routesViewProxies,
		proxies:      newProxiesViewState(),
		rules:        newRulesViewState(),
		focusedPanel: 2,
		ssrfHeight:   defaultSSRFHeight,
		outboundsPct: defaultOutboundsPct,
		ssrfDblClick: newDoubleClickTracker(),
		obDblClick:   newDoubleClickTracker(),
		rtDblClick:   newDoubleClickTracker(),
		diagram:      newDiagramView(),
	}
	s.diagram.SetCallbacks(
		func(layout map[string]config.DiagramNodePos) {
			s.snapshot.Diagram = cloneDiagramLayoutMap(layout)
			if s.onSaveDiagram != nil {
				if err := s.onSaveDiagram(layout); err != nil {
					s.loadErr = err.Error()
				} else {
					s.loadErr = ""
					s.statusNote = "Saved"
				}
			}
		},
		s.handleDiagramConnect,
		func(groupName, memberName string) {
			if s.onSelectMember == nil {
				return
			}
			if err := s.onSelectMember(groupName, memberName); err != nil {
				s.loadErr = err.Error()
				s.statusNote = ""
			} else {
				s.loadErr = ""
				s.statusNote = fmt.Sprintf("Selected %s -> %s", groupName, memberName)
			}
		},
		func(nodeID string) {
			s.pendingModal = s.modalForDiagramNode(nodeID)
		},
		func(groupName string) {
			s.benchmarkGroup(groupName)
		},
	)

	obCols := []widgets.TableColumn{
		{Title: "Outbound", Width: 16, Align: widgets.AlignLeft},
		{Title: "Type", Width: 10, Align: widgets.AlignCenter},
		{Title: "Target / Strategy", Flex: 1, MinWidth: 16, Align: widgets.AlignLeft},
		{Title: "Pool / Members", Flex: 1, MinWidth: 16, Align: widgets.AlignLeft},
		{Title: "Ping", Width: 9, Align: widgets.AlignRight},
	}
	s.outboundsTbl = newResizableTable(obCols).
		SetTotalRows(0).
		SetBorder(widgets.TableBorderClean).
		SetBorderStyle(style.NewStyle().Foreground(cell.ColorHex("#4A4B68"))).
		SetHeaderStyle(style.NewStyle().Bold(true).Foreground(cell.ColorHex("#00D2FF"))).
		SetRowStyle(style.NewStyle().Foreground(cell.ColorHex("#D0D0E0"))).
		SetSelectedStyle(style.NewStyle().Bold(true).Foreground(cell.ColorHex("#00FFAA")).Background(cell.Color256(236))).
		SetSelectionPrefix("> ").
		SetPadding(1)
	s.outboundsTbl.SetRowProvider(func(row int) []string {
		if row < 0 || row >= len(s.snapshot.Outbounds) {
			return []string{"", "", "", "", ""}
		}
		ob := s.snapshot.Outbounds[row]
		target := ob.Addr
		poolInfo := "-"
		switch {
		case len(ob.Chain) > 0:
			if target == "" {
				target = fmt.Sprintf("%d hops", len(ob.Chain))
			}
			poolInfo = "chain: [" + strings.Join(ob.Chain, " -> ") + "]"
		case ob.Graph != nil:
			if target == "" {
				target = "entry:" + emptyDash(ob.Graph.Entry)
			}
			poolInfo = fmt.Sprintf("graph: %s (%d nodes)", emptyDash(ob.Graph.Entry), len(ob.Graph.Nodes))
		case ob.Pool != nil:
			target = ob.Pool.Strategy
			if target == "" {
				target = "round-robin"
			}
			mems := ob.Pool.Members
			if st, ok := s.snapshot.GroupStatuses[ob.Name]; ok && (st.Leader != "" || len(st.Members) > 0) {
				alive := 0
				for _, mh := range st.Members {
					if mh.Healthy {
						alive++
					}
				}
				lead := emptyDash(st.Leader)
				if len(st.Members) > 0 {
					poolInfo = fmt.Sprintf("lead:%s · %d/%d alive", lead, alive, len(st.Members))
				} else {
					poolInfo = fmt.Sprintf("lead:%s · [%s]", lead, strings.Join(mems, ","))
				}
			} else {
				poolInfo = fmt.Sprintf("[%s] fail=%d cd=%s", strings.Join(mems, ", "), ob.Pool.FailThreshold, ob.Pool.Cooldown)
			}
		case ob.LocalAddr != "":
			poolInfo = "local=" + ob.LocalAddr
		case ob.Transport != "":
			poolInfo = "transport=" + ob.Transport
		case ob.Method != "":
			poolInfo = "method=" + ob.Method
		}
		if target == "" && ob.Endpoint != "" {
			target = ob.Endpoint
		}
		if target == "" {
			target = "-"
		}
		name := ob.Name
		if name == s.snapshot.DefaultOutbound {
			name += " *"
		}
		return []string{name, ob.Type, target, poolInfo, s.formatPing(ob.Name)}
	})
	s.outboundsTbl.SetCellRenderer(func(buf *buffer.Buffer, col widgets.TableColumn, cellRect buffer.Rect, rowIndex int, colIndex int, selected bool) bool {
		if rowIndex < 0 || rowIndex >= len(s.snapshot.Outbounds) {
			return false
		}
		ob := s.snapshot.Outbounds[rowIndex]
		bg := cell.DefaultColor()
		mod := cell.AttrNone
		if selected {
			bg = cell.Color256(236)
			mod = cell.AttrBold
		}
		switch colIndex {
		case 0:
			fg := cell.ColorHex("#D0D0E0")
			isDef := ob.Name == s.snapshot.DefaultOutbound
			if isDef {
				fg = cell.ColorHex("#00FFAA")
				mod |= cell.AttrBold
			} else if ob.Type == "block" {
				fg = cell.ColorHex("#FF5555")
			} else if selected {
				fg = cell.ColorHex("#00FFAA")
			}
			name := ob.Name
			if isDef {
				name += " *"
			}
			if selected {
				name = "> " + name
			}
			widgets.RenderCellText(buf, cellRect, name, col.Align, 1, fg, bg, mod)
			return true
		case 1:
			fg := outboundTypeColor(ob.Type)
			widgets.RenderCellText(buf, cellRect, ob.Type, col.Align, 1, fg, bg, mod)
			return true
		case 4:
			pingText, fg := s.pingBadge(ob.Name)
			widgets.RenderCellText(buf, cellRect, pingText, col.Align, 1, fg, bg, mod)
			return true
		default:
			return false
		}
	})

	rtCols := []widgets.TableColumn{
		{Title: "#", Width: 4, Align: widgets.AlignRight},
		{Title: "Subjects", Width: 14, Align: widgets.AlignLeft},
		{Title: "Domains", Flex: 1, MinWidth: 22, Align: widgets.AlignLeft},
		{Title: "Ports / Methods", Width: 18, Align: widgets.AlignLeft},
		{Title: "Outbound", Width: 16, Align: widgets.AlignLeft},
	}
	s.routesTbl = newResizableTable(rtCols).
		SetTotalRows(0).
		SetBorder(widgets.TableBorderClean).
		SetBorderStyle(style.NewStyle().Foreground(cell.ColorHex("#4A4B68"))).
		SetHeaderStyle(style.NewStyle().Bold(true).Foreground(cell.ColorHex("#00D2FF"))).
		SetRowStyle(style.NewStyle().Foreground(cell.ColorHex("#D0D0E0"))).
		SetSelectedStyle(style.NewStyle().Bold(true).Foreground(cell.ColorHex("#00FFAA")).Background(cell.Color256(236))).
		SetSelectionPrefix("> ").
		SetPadding(1)
	s.routesTbl.SetRowProvider(func(row int) []string {
		if row < 0 || row >= len(s.snapshot.Routes) {
			return []string{"", "", "", "", ""}
		}
		r := s.snapshot.Routes[row]
		return []string{
			fmt.Sprintf("%d", row+1),
			formatSubjectOrProcess(r.Match),
			formatMatchSummary(r.Match),
			formatPortsMethods(r.Match),
			r.Outbound,
		}
	})
	s.routesTbl.SetCellRenderer(func(buf *buffer.Buffer, col widgets.TableColumn, cellRect buffer.Rect, rowIndex int, colIndex int, selected bool) bool {
		if rowIndex < 0 || rowIndex >= len(s.snapshot.Routes) || colIndex != 4 {
			return false
		}
		r := s.snapshot.Routes[rowIndex]
		bg := cell.DefaultColor()
		mod := cell.AttrNone
		if selected {
			bg = cell.Color256(236)
			mod = cell.AttrBold
		}
		fg := cell.ColorHex("#00FFAA")
		obType := s.lookupOutboundType(r.Outbound)
		if r.Outbound == "block" || obType == "block" {
			fg = cell.ColorHex("#FF5555")
		} else if obType == "graph" || obType == "chain" || obType == "pool" {
			fg = cell.ColorHex("#00D2FF")
		}
		widgets.RenderCellText(buf, cellRect, emptyDash(r.Outbound), col.Align, 1, fg, bg, mod)
		return true
	})

	return s
}

func outboundTypeColor(kind string) cell.Color {
	switch kind {
	case "block":
		return cell.ColorHex("#FF5555")
	case "graph", "chain", "pool":
		return cell.ColorHex("#00D2FF")
	case "direct":
		return cell.ColorHex("#00FF88")
	case "http", "https", "socks5":
		return cell.ColorHex("#FFB86C")
	case "trojan", "vless", "vless-reality", "shadowsocks", "ss2022", "ssh", "wireguard", "masque":
		return cell.ColorHex("#BD93F9")
	default:
		return cell.ColorHex("#D0D0E0")
	}
}

func (s *routesScreen) lookupOutboundType(name string) string {
	for _, ob := range s.snapshot.Outbounds {
		if ob.Name == name {
			return ob.Type
		}
	}
	return ""
}

func (s *routesScreen) SetSaveHandler(fn func() (string, error)) {
	s.onSave = fn
}

func (s *routesScreen) SetBenchmarkHandler(fn func()) {
	s.onBenchmark = fn
}

func (s *routesScreen) SetPhase3Handlers(
	onSetMode func(string) error,
	onExplainRoute func(router.Input) (trectacore.RouteExplanation, error),
	onSelectMember func(group, member string) error,
	onBenchmarkGroup func(group string) (trectacore.GroupBenchmarkResult, error),
	onSaveDiagram func(map[string]config.DiagramNodePos) error,
	appPickerFn func(selected []string, onPick func([]string)) window.Modal,
) {
	s.onSetMode = onSetMode
	s.onExplainRoute = onExplainRoute
	s.onSelectMember = onSelectMember
	s.onBenchmarkGroup = onBenchmarkGroup
	s.onSaveDiagram = onSaveDiagram
	s.appPickerFn = appPickerFn
}

func (s *routesScreen) SetRuleGroupHandlers(
	onToggleRuleGroup func(name string, enabled bool, outbound string) error,
	onActivateRuleProfile func(profile string) error,
) {
	s.onToggleRuleGroup = onToggleRuleGroup
	s.onActivateRuleProfile = onActivateRuleProfile
}

func (s *routesScreen) setViewMode(mode int) {
	if mode != routesViewDiagram {
		s.prevNonDiagramView = mode
	}
	s.viewMode = mode
	s.proxies.filterActive = false
	if mode == routesViewDiagram {
		s.syncDiagram()
	}
}

func (s *routesScreen) toggleDiagramMode() {
	if s.viewMode == routesViewDiagram {
		target := s.prevNonDiagramView
		if target == routesViewDiagram {
			target = routesViewProxies
		}
		s.setViewMode(target)
		return
	}
	s.setViewMode(routesViewDiagram)
}

func (s *routesScreen) isDiagramMode() bool {
	return s.viewMode == routesViewDiagram
}

func (s *routesScreen) syncDiagram() {
	if s.diagram != nil {
		s.diagram.SetData(s.snapshot, s.stats, s.latencies, s.snapshot.Diagram)
	}
}

func (s *routesScreen) subNames() []string {
	seen := make(map[string]struct{})
	var names []string
	for _, ob := range s.snapshot.Outbounds {
		if strings.HasPrefix(ob.Name, "sub:") {
			rest := strings.TrimPrefix(ob.Name, "sub:")
			if idx := strings.IndexByte(rest, ':'); idx > 0 {
				subName := rest[:idx]
				if _, ok := seen[subName]; !ok {
					seen[subName] = struct{}{}
					names = append(names, subName)
				}
			}
		}
	}
	return names
}

func (s *routesScreen) cycleMode() {
	if s.onSetMode == nil {
		return
	}
	cur := strings.ToLower(strings.TrimSpace(s.snapshot.Mode))
	nextMode := trectacore.ModeGlobal
	switch cur {
	case "", trectacore.ModeRule:
		nextMode = trectacore.ModeGlobal
	case trectacore.ModeGlobal:
		nextMode = trectacore.ModeDirect
	case trectacore.ModeDirect:
		nextMode = trectacore.ModeRule
	}
	if err := s.onSetMode(nextMode); err != nil {
		s.loadErr = err.Error()
		s.statusNote = ""
	} else {
		s.loadErr = ""
		s.snapshot.Mode = nextMode
		s.statusNote = "Mode -> " + strings.ToUpper(nextMode)
		s.syncDiagram()
	}
}

func (s *routesScreen) benchmarkGroup(groupName string) {
	if s.onBenchmarkGroup == nil || groupName == "" {
		return
	}
	res, err := s.onBenchmarkGroup(groupName)
	if err != nil {
		s.loadErr = err.Error()
		s.statusNote = ""
		return
	}
	s.loadErr = ""
	if res.Leader != "" {
		s.statusNote = fmt.Sprintf("Group %s leader: %s (%d tested)", groupName, res.Leader, len(res.Results))
	} else {
		s.statusNote = fmt.Sprintf("Group %s benchmarked (%d tested)", groupName, len(res.Results))
	}
}

func (s *routesScreen) handleDiagramConnect(srcID, dstID string) {
	switch {
	case srcID == "default:policy" && (strings.HasPrefix(dstID, "group:") || strings.HasPrefix(dstID, "outbound:")):
		target := strings.TrimPrefix(strings.TrimPrefix(dstID, "group:"), "outbound:")
		next := cloneSnapshot(s.snapshot)
		next.DefaultOutbound = target
		_ = s.applyPatch(next)
	case strings.HasPrefix(srcID, "rule:") && (strings.HasPrefix(dstID, "group:") || strings.HasPrefix(dstID, "outbound:")):
		idx, err := strconv.Atoi(strings.TrimPrefix(srcID, "rule:"))
		if err != nil || idx < 0 || idx >= len(s.snapshot.Routes) {
			return
		}
		target := strings.TrimPrefix(strings.TrimPrefix(dstID, "group:"), "outbound:")
		next := cloneSnapshot(s.snapshot)
		next.Routes[idx].Outbound = target
		_ = s.applyPatch(next)
	case strings.HasPrefix(srcID, "group:") && strings.HasPrefix(dstID, "outbound:"):
		groupName := strings.TrimPrefix(srcID, "group:")
		obName := strings.TrimPrefix(dstID, "outbound:")
		next := cloneSnapshot(s.snapshot)
		for i := range next.Outbounds {
			if next.Outbounds[i].Name != groupName || next.Outbounds[i].Pool == nil {
				continue
			}
			mems := append([]string(nil), next.Outbounds[i].Pool.Members...)
			found := false
			for j, m := range mems {
				if m == obName {
					mems = append(mems[:j], mems[j+1:]...)
					found = true
					break
				}
			}
			if !found {
				mems = append(mems, obName)
			}
			next.Outbounds[i].Pool.Members = mems
			_ = s.applyPatch(next)
			return
		}
	}
}

func (s *routesScreen) modalForDiagramNode(nodeID string) window.Modal {
	switch {
	case nodeID == "default:policy":
		return newSSRFEditModal(cloneSnapshot(s.snapshot), s.applyPatch)
	case nodeID == "placeholder:group":
		return s.openAddGroupModal()
	case strings.HasPrefix(nodeID, "rule:"):
		idx, err := strconv.Atoi(strings.TrimPrefix(nodeID, "rule:"))
		if err != nil || idx < 0 || idx >= len(s.snapshot.Routes) {
			return nil
		}
		r := s.snapshot.Routes[idx]
		return newRouteEditModalWithApps(false, r, collectOutboundChoices(s.snapshot), s.appPickerFn, func(updated trectacore.RouteConfig) error {
			next := cloneSnapshot(s.snapshot)
			next.Routes[idx] = updated
			return s.applyPatch(next)
		})
	case strings.HasPrefix(nodeID, "group:"), strings.HasPrefix(nodeID, "outbound:"):
		name := strings.TrimPrefix(strings.TrimPrefix(nodeID, "group:"), "outbound:")
		for idx, ob := range s.snapshot.Outbounds {
			if ob.Name == name {
				return s.openOutboundOrGroupEditModal(idx)
			}
		}
	}
	return nil
}

func (s *routesScreen) formatPing(name string) string {
	txt, _ := s.pingBadge(name)
	return txt
}

func (s *routesScreen) pingBadge(name string) (string, cell.Color) {
	var pr trectacore.ProbeResult
	var ok bool
	if s.latencies != nil {
		pr, ok = s.latencies[name]
	}
	if !ok && s.snapshot.Latencies != nil {
		pr, ok = s.snapshot.Latencies[name]
	}
	if !ok || pr.CheckedAt.IsZero() {
		return "-", cell.ColorHex("#8892B0")
	}
	if !pr.OK {
		return "ERR", cell.ColorHex("#FF5555")
	}
	txt := fmt.Sprintf("%dms", pr.LatencyMS)
	switch {
	case pr.LatencyMS < 120:
		return txt, cell.ColorHex("#00FF88")
	case pr.LatencyMS < 350:
		return txt, cell.ColorHex("#FFB86C")
	default:
		return txt, cell.ColorHex("#FF5555")
	}
}

func (s *routesScreen) resetLayout() {
	s.ssrfHeight = defaultSSRFHeight
	s.outboundsPct = defaultOutboundsPct
	s.proxies.leftPct = defaultProxiesLeftPct
	s.rules.leftPct = defaultRulesLeftPct
	s.outboundsTbl.ResetCols()
	s.routesTbl.ResetCols()
}

func (s *routesScreen) openAddRuleModal() window.Modal {
	return newRouteEditModalWithApps(true, trectacore.RouteConfig{}, collectOutboundChoices(s.snapshot), s.appPickerFn, func(created trectacore.RouteConfig) error {
		next := cloneSnapshot(s.snapshot)
		next.Routes = append(next.Routes, created)
		return s.applyPatch(next)
	})
}

func (s *routesScreen) openAddGroupModal() window.Modal {
	def := trectacore.OutboundConfig{
		Type: "pool",
		Pool: &trectacore.PoolConfig{Strategy: "url-test"},
	}
	return newGroupEditModal(true, def, s.snapshot.Outbounds, s.subNames(), func(created trectacore.OutboundConfig) error {
		next := cloneSnapshot(s.snapshot)
		next.Outbounds = append(next.Outbounds, created)
		return s.applyPatch(next)
	})
}

func (s *routesScreen) openExplainRouteModal() window.Modal {
	fields := []formField{
		{key: "host", label: "Host / Domain", value: "api.openai.com", kind: fieldText},
		{key: "port", label: "Port", value: "443", kind: fieldText},
		{key: "process", label: "Process Name", value: "", kind: fieldText},
		{key: "subject", label: "Subject", value: "", kind: fieldText},
		{key: "method", label: "Method", value: "CONNECT", kind: fieldText},
	}
	return newFormModal(" Explain Route (What-If) ", fields, func(m map[string]formField) error {
		if s.onExplainRoute == nil {
			return fmt.Errorf("route explainer unavailable")
		}
		port := uint16(443)
		if p, err := strconv.Atoi(strings.TrimSpace(m["port"].value)); err == nil && p > 0 && p <= 65535 {
			port = uint16(p)
		}
		in := router.Input{
			Host:    strings.TrimSpace(m["host"].value),
			Port:    port,
			Process: process.Info{Name: strings.TrimSpace(m["process"].value)},
			Subject: pipeline.Subject{ID: strings.TrimSpace(m["subject"].value)},
			Method:  strings.TrimSpace(m["method"].value),
		}
		exp, err := s.onExplainRoute(in)
		if err != nil {
			return err
		}
		if s.diagram != nil {
			s.diagram.SetHighlight(&exp)
		}
		s.loadErr = ""
		var meta []string
		meta = append(meta, fmt.Sprintf("mode=%s", exp.Mode))
		meta = append(meta, fmt.Sprintf("rule=%d", exp.MatchedRuleIndex))
		if exp.MatchedRuleGroup != "" {
			meta = append(meta, fmt.Sprintf("group=%s", exp.MatchedRuleGroup))
		}
		if exp.DestIP != "" {
			meta = append(meta, fmt.Sprintf("ip=%s", exp.DestIP))
		}
		meta = append(meta, fmt.Sprintf("leader=%s", emptyDash(exp.ResolvedLeader)))
		s.statusNote = fmt.Sprintf("What-If %s -> %s (%s)",
			in.Host, exp.TargetOutbound, strings.Join(meta, ", "))
		return nil
	})
}

func (s *routesScreen) openOutboundOrGroupEditModal(idx int) window.Modal {
	if idx < 0 || idx >= len(s.snapshot.Outbounds) {
		return nil
	}
	ob := s.snapshot.Outbounds[idx]
	oldName := ob.Name
	saveFn := func(updated trectacore.OutboundConfig) error {
		next := cloneSnapshot(s.snapshot)
		next.Outbounds[idx] = updated
		if next.DefaultOutbound == oldName {
			next.DefaultOutbound = updated.Name
		}
		for i := range next.Routes {
			if next.Routes[i].Outbound == oldName {
				next.Routes[i].Outbound = updated.Name
			}
		}
		return s.applyPatch(next)
	}
	if strings.EqualFold(ob.Type, "pool") || ob.Pool != nil {
		return newGroupEditModal(false, ob, s.snapshot.Outbounds, s.subNames(), saveFn)
	}
	return newOutboundEditModal(false, ob, saveFn)
}

func (s *routesScreen) openAddOutboundModal() window.Modal {
	return newOutboundEditModal(true, trectacore.OutboundConfig{Type: "http"}, func(created trectacore.OutboundConfig) error {
		next := cloneSnapshot(s.snapshot)
		next.Outbounds = append(next.Outbounds, created)
		return s.applyPatch(next)
	})
}

func (s *routesScreen) openSSRFModal() window.Modal {
	return newSSRFEditModal(cloneSnapshot(s.snapshot), s.applyPatch)
}

func (s *routesScreen) activeTable() *resizableTable {
	if s.focusedPanel == 1 {
		return s.outboundsTbl
	}
	return s.routesTbl
}

func (s *routesScreen) applyPatch(next daemon.RoutesSnapshot) error {
	if s.onUpdate == nil {
		s.snapshot = next
		s.outboundsTbl.SetTotalRows(len(next.Outbounds))
		s.routesTbl.SetTotalRows(len(next.Routes))
		return nil
	}
	if err := s.onUpdate(next); err != nil {
		s.loadErr = err.Error()
		s.statusNote = ""
		return err
	}
	s.loadErr = ""
	s.statusNote = "Applied live (press W to save override)"
	s.snapshot = next
	s.outboundsTbl.SetTotalRows(len(next.Outbounds))
	s.routesTbl.SetTotalRows(len(next.Routes))
	s.syncDiagram()
	return nil
}

func cloneSnapshot(snap daemon.RoutesSnapshot) daemon.RoutesSnapshot {
	cp := snap
	cp.SSRF.AllowCIDRs = slices.Clone(snap.SSRF.AllowCIDRs)
	cp.SSRF.DenyCIDRs = slices.Clone(snap.SSRF.DenyCIDRs)
	cp.Routes = cloneRouteConfigs(snap.Routes)
	if len(snap.RouteGroups) > 0 {
		cp.RouteGroups = make([]trectacore.RouteGroupConfig, len(snap.RouteGroups))
		for i, g := range snap.RouteGroups {
			g.Routes = cloneRouteConfigs(g.Routes)
			cp.RouteGroups[i] = g
		}
	}
	if len(snap.RuleProfiles) > 0 {
		cp.RuleProfiles = make([]trectacore.RuleProfileConfig, len(snap.RuleProfiles))
		for i, p := range snap.RuleProfiles {
			p.EnabledGroups = slices.Clone(p.EnabledGroups)
			p.GroupOutbounds = maps.Clone(p.GroupOutbounds)
			cp.RuleProfiles[i] = p
		}
	}
	cp.Outbounds = slices.Clone(snap.Outbounds)
	cp.Subjects = slices.Clone(snap.Subjects)
	return cp
}

func cloneRouteConfigs(src []trectacore.RouteConfig) []trectacore.RouteConfig {
	if src == nil {
		return nil
	}
	out := make([]trectacore.RouteConfig, len(src))
	for i, r := range src {
		r.Match = cloneMatchRule(r.Match)
		out[i] = r
	}
	return out
}

func cloneMatchRule(m trectacore.MatchRule) trectacore.MatchRule {
	cp := m
	cp.Subjects = slices.Clone(m.Subjects)
	cp.SubjectTags = maps.Clone(m.SubjectTags)
	cp.Protocols = slices.Clone(m.Protocols)
	cp.Networks = slices.Clone(m.Networks)
	cp.ExactDomains = slices.Clone(m.ExactDomains)
	cp.DomainSuffix = slices.Clone(m.DomainSuffix)
	cp.DomainKeywords = slices.Clone(m.DomainKeywords)
	cp.DomainRegex = slices.Clone(m.DomainRegex)
	cp.GeoIP = slices.Clone(m.GeoIP)
	cp.GeoSite = slices.Clone(m.GeoSite)
	cp.DestCIDRs = slices.Clone(m.DestCIDRs)
	cp.ClientCIDRs = slices.Clone(m.ClientCIDRs)
	cp.Ports = slices.Clone(m.Ports)
	cp.PortRanges = slices.Clone(m.PortRanges)
	cp.Methods = slices.Clone(m.Methods)
	cp.URLRegex = slices.Clone(m.URLRegex)
	cp.PathPrefixes = slices.Clone(m.PathPrefixes)
	cp.Headers = maps.Clone(m.Headers)
	cp.QueryParams = maps.Clone(m.QueryParams)
	cp.ProcessNames = slices.Clone(m.ProcessNames)
	cp.ProcessPaths = slices.Clone(m.ProcessPaths)
	if len(m.AllOf) > 0 {
		cp.AllOf = make([]trectacore.MatchRule, len(m.AllOf))
		for i, sub := range m.AllOf {
			cp.AllOf[i] = cloneMatchRule(sub)
		}
	}
	if len(m.AnyOf) > 0 {
		cp.AnyOf = make([]trectacore.MatchRule, len(m.AnyOf))
		for i, sub := range m.AnyOf {
			cp.AnyOf[i] = cloneMatchRule(sub)
		}
	}
	if m.Not != nil {
		notCp := cloneMatchRule(*m.Not)
		cp.Not = &notCp
	}
	return cp
}

func (s *routesScreen) openEditorForFocused() window.Modal {
	switch s.focusedPanel {
	case 0:
		return newSSRFEditModal(cloneSnapshot(s.snapshot), s.applyPatch)
	case 1:
		return s.openOutboundOrGroupEditModal(s.outboundsTbl.Selected())
	default:
		idx := s.routesTbl.Selected()
		if idx < 0 || idx >= len(s.snapshot.Routes) {
			return nil
		}
		r := s.snapshot.Routes[idx]
		return newRouteEditModalWithApps(false, r, collectOutboundChoices(s.snapshot), s.appPickerFn, func(updated trectacore.RouteConfig) error {
			next := cloneSnapshot(s.snapshot)
			next.Routes[idx] = updated
			return s.applyPatch(next)
		})
	}
}

func (s *routesScreen) openAddModal() window.Modal {
	if s.focusedPanel == 1 {
		return newOutboundEditModal(true, trectacore.OutboundConfig{Type: "http"}, func(created trectacore.OutboundConfig) error {
			next := cloneSnapshot(s.snapshot)
			next.Outbounds = append(next.Outbounds, created)
			return s.applyPatch(next)
		})
	}
	return s.openAddRuleModal()
}

func (s *routesScreen) deleteFocused() {
	switch s.focusedPanel {
	case 1:
		idx := s.outboundsTbl.Selected()
		if idx < 0 || idx >= len(s.snapshot.Outbounds) {
			return
		}
		next := cloneSnapshot(s.snapshot)
		next.Outbounds = append(next.Outbounds[:idx], next.Outbounds[idx+1:]...)
		_ = s.applyPatch(next)
	case 2:
		idx := s.routesTbl.Selected()
		if idx < 0 || idx >= len(s.snapshot.Routes) {
			return
		}
		next := cloneSnapshot(s.snapshot)
		next.Routes = append(next.Routes[:idx], next.Routes[idx+1:]...)
		_ = s.applyPatch(next)
	}
}

func (s *routesScreen) moveFocusedRoute(delta int) {
	if s.focusedPanel != 2 {
		return
	}
	idx := s.routesTbl.Selected()
	target := idx + delta
	if idx < 0 || idx >= len(s.snapshot.Routes) || target < 0 || target >= len(s.snapshot.Routes) {
		return
	}
	next := cloneSnapshot(s.snapshot)
	next.Routes[idx], next.Routes[target] = next.Routes[target], next.Routes[idx]
	if err := s.applyPatch(next); err == nil {
		s.routesTbl.Select(target)
	}
}

func (s *routesScreen) setDefaultSelectedOutbound() {
	if s.focusedPanel != 1 {
		return
	}
	idx := s.outboundsTbl.Selected()
	if idx < 0 || idx >= len(s.snapshot.Outbounds) {
		return
	}
	next := cloneSnapshot(s.snapshot)
	next.DefaultOutbound = s.snapshot.Outbounds[idx].Name
	_ = s.applyPatch(next)
}

func (s *routesScreen) toggleSSRFPrivate() {
	next := cloneSnapshot(s.snapshot)
	next.SSRF.DenyPrivateNetworks = !next.SSRF.DenyPrivateNetworks
	_ = s.applyPatch(next)
}

func (s *routesScreen) openSelectedDetail() tea.Cmd {
	if s.focusedPanel == 0 {
		return window.ShowModal(newSSRFEditModal(cloneSnapshot(s.snapshot), s.applyPatch))
	}
	if s.focusedPanel == 1 {
		idx := s.outboundsTbl.Selected()
		if idx >= 0 && idx < len(s.snapshot.Outbounds) {
			ob := s.snapshot.Outbounds[idx]
			return window.ShowModal(newOutboundDetailModal(ob, ob.Name == s.snapshot.DefaultOutbound, func() window.Modal {
				return s.openOutboundOrGroupEditModal(idx)
			}))
		}
		return nil
	}
	idx := s.routesTbl.Selected()
	if idx >= 0 && idx < len(s.snapshot.Routes) {
		r := s.snapshot.Routes[idx]
		return window.ShowModal(newRouteDetailModal(idx, r, func() window.Modal {
			return newRouteEditModalWithApps(false, r, collectOutboundChoices(s.snapshot), s.appPickerFn, func(updated trectacore.RouteConfig) error {
				next := cloneSnapshot(s.snapshot)
				next.Routes[idx] = updated
				return s.applyPatch(next)
			})
		}))
	}
	return nil
}

func (s *routesScreen) Init() tea.Cmd { return nil }

func (s *routesScreen) Update(msg tea.Msg) (window.Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case statusMsg:
		if msg.err == "" {
			s.stats = msg.snap
			if s.diagram != nil {
				s.diagram.SetStats(s.stats)
			}
		}
		return s, nil

	case routesMsg:
		if msg.err != "" {
			s.loadErr = msg.err
		} else {
			s.loadErr = ""
			s.snapshot = msg.routes
			if len(msg.routes.Latencies) > 0 {
				s.latencies = msg.routes.Latencies
			}
			s.outboundsTbl.SetTotalRows(len(s.snapshot.Outbounds))
			s.routesTbl.SetTotalRows(len(s.snapshot.Routes))
			s.syncDiagram()
		}
		return s, nil

	case probeMsg:
		if msg.err == "" && len(msg.probe.Outbounds) > 0 {
			s.latencies = msg.probe.Outbounds
			s.syncDiagram()
		}
		return s, nil
	}

	if s.viewMode == routesViewDiagram && s.diagram != nil {
		if mMsg, ok := msg.(tea.MouseMsg); ok && mMsg.Action == input.MousePress && mMsg.Button == input.MouseLeft {
			for _, btn := range s.diagButtons {
				if btn.rect.Contains(mMsg.X, mMsg.Y) {
					switch btn.id {
					case "mode":
						s.cycleMode()
					case "proxies":
						s.setViewMode(routesViewProxies)
					case "rules":
						s.setViewMode(routesViewRules)
					case "view":
						s.toggleDiagramMode()
					case "add_rule":
						if m := s.openAddRuleModal(); m != nil {
							return s, window.ShowModal(m)
						}
					case "add_group":
						if m := s.openAddGroupModal(); m != nil {
							return s, window.ShowModal(m)
						}
					case "explain":
						if m := s.openExplainRouteModal(); m != nil {
							return s, window.ShowModal(m)
						}
					case "auto":
						s.diagram.AutoLayout()
						s.snapshot.Diagram = cloneDiagramLayoutMap(s.diagram.cloneLayout())
						if s.onSaveDiagram != nil {
							_ = s.onSaveDiagram(s.snapshot.Diagram)
						}
					case "hidedead":
						s.diagram.ToggleHideDead()
					case "wirestyle":
						s.diagram.ToggleWireStyle()
					}
					return s, nil
				}
			}
		}
		if k, ok := msg.(tea.KeyMsg); ok && !k.Key.IsRelease() && k.Key.Type == input.KeyRune {
			switch k.Key.Rune {
			case '1':
				s.setViewMode(routesViewProxies)
				return s, nil
			case '2':
				s.setViewMode(routesViewRules)
				return s, nil
			case '3', 'v', 'V':
				s.toggleDiagramMode()
				return s, nil
			case 'm', 'M':
				s.cycleMode()
				return s, nil
			case 'n', 'N':
				if m := s.openAddRuleModal(); m != nil {
					return s, window.ShowModal(m)
				}
			case 'g', 'G':
				if m := s.openAddGroupModal(); m != nil {
					return s, window.ShowModal(m)
				}
			case 'E':
				if m := s.openExplainRouteModal(); m != nil {
					return s, window.ShowModal(m)
				}
			case 'w', 'W':
				s.saveRoutesOverride()
				return s, nil
			}
		}
		s.diagram.Update(msg, s.lastDiagramArea)
		if s.pendingModal != nil {
			m := s.pendingModal
			s.pendingModal = nil
			return s, window.ShowModal(m)
		}
		return s, nil
	}

	// Global header clicks & hotkeys for Proxies / Rules modes (when not typing in filter).
	if mMsg, ok := msg.(tea.MouseMsg); ok && mMsg.Action == input.MousePress && mMsg.Button == input.MouseLeft {
		if !s.hdrProxiesBtn.IsEmpty() && s.hdrProxiesBtn.Contains(mMsg.X, mMsg.Y) {
			s.setViewMode(routesViewProxies)
			return s, nil
		}
		if !s.hdrRulesBtn.IsEmpty() && s.hdrRulesBtn.Contains(mMsg.X, mMsg.Y) {
			s.setViewMode(routesViewRules)
			return s, nil
		}
		if !s.hdrDiagramBtn.IsEmpty() && s.hdrDiagramBtn.Contains(mMsg.X, mMsg.Y) {
			s.setViewMode(routesViewDiagram)
			return s, nil
		}
		if !s.tableModeBtn.IsEmpty() && s.tableModeBtn.Contains(mMsg.X, mMsg.Y) {
			s.cycleMode()
			return s, nil
		}
		if !s.hdrProfileBtn.IsEmpty() && s.hdrProfileBtn.Contains(mMsg.X, mMsg.Y) {
			s.setViewMode(routesViewRules)
			return s, nil
		}
		if !s.hdrSaveBtn.IsEmpty() && s.hdrSaveBtn.Contains(mMsg.X, mMsg.Y) {
			s.saveRoutesOverride()
			return s, nil
		}
		if !s.hdrSSRFBtn.IsEmpty() && s.hdrSSRFBtn.Contains(mMsg.X, mMsg.Y) {
			return s, window.ShowModal(s.openSSRFModal())
		}
	}

	if k, ok := msg.(tea.KeyMsg); ok && !k.Key.IsRelease() && k.Key.Type == input.KeyRune && !(s.viewMode == routesViewProxies && s.proxies.filterActive) {
		switch k.Key.Rune {
		case '1':
			s.setViewMode(routesViewProxies)
			return s, nil
		case '2':
			s.setViewMode(routesViewRules)
			return s, nil
		case '3', 'v', 'V':
			s.setViewMode(routesViewDiagram)
			return s, nil
		case 'm', 'M':
			s.cycleMode()
			return s, nil
		case 'g', 'G':
			if m := s.openAddGroupModal(); m != nil {
				return s, window.ShowModal(m)
			}
			return s, nil
		case 'E':
			if m := s.openExplainRouteModal(); m != nil {
				return s, window.ShowModal(m)
			}
			return s, nil
		case 'S':
			return s, window.ShowModal(s.openSSRFModal())
		case 'r':
			if s.onRefresh != nil {
				s.onRefresh()
			}
			return s, nil
		case 'w', 'W':
			s.saveRoutesOverride()
			return s, nil
		}
	}

	if s.viewMode == routesViewRules {
		return s.updateRulesView(msg)
	}
	return s.updateProxiesView(msg)
}

func (s *routesScreen) saveRoutesOverride() {
	if s.onSave == nil {
		return
	}
	path, err := s.onSave()
	if err != nil {
		s.loadErr = err.Error()
		s.statusNote = ""
		return
	}
	s.loadErr = ""
	if path != "" {
		s.statusNote = "Saved: " + path
	} else {
		s.statusNote = "Saved routes override"
	}
}

func (s *routesScreen) View(f *tea.Frame) {
	area := frameArea(f)
	if area.IsEmpty() {
		return
	}

	if s.viewMode == routesViewDiagram && s.diagram != nil {
		rows := layout.SplitVertical(area,
			layout.Fixed(2),
			layout.Flex(1),
			layout.Fixed(1),
		)
		s.drawDiagramHeader(f.Buffer, rows[0])
		s.lastDiagramArea = rows[1]
		if !s.lastDiagramArea.IsEmpty() {
			s.diagram.View(f.Buffer, s.lastDiagramArea)
		}
		drawFooterBar(f.Buffer, rows[2], " 1:Proxies | 2:Rules | 3/V:Toggle | Drag Card/Wire | C:Wire | Arrows:Nav | Wheel/HJKL:Pan | A:Auto | D:HideDead | P:Metro/Braille | N:+Rule | G:+Group | E:Explain | W:Save")
		return
	}

	s.panes.resetDividers()
	rows := layout.SplitVertical(area,
		layout.Fixed(2),
		layout.Flex(1),
		layout.Fixed(1),
	)
	s.drawTopHeader(f.Buffer, rows[0])

	if s.viewMode == routesViewRules {
		s.drawRulesView(f.Buffer, rows[1])
		footerText := " 1:Proxies | 2:Rules | 3/V:Diagram | M:Mode | [/]:Profile | Space:Toggle | o:Outbound | n:+Rule | e:Edit | J/K:Move | x:Del | E:What-If | w:Save"
		drawFooterBar(f.Buffer, rows[2], footerText)
		return
	}

	s.drawProxiesView(f.Buffer, rows[1])
	footerText := " 1:Proxies | 2:Rules | 3/V:Diagram | M:Mode | Tab:Pane | Enter/Space:Select | /:Filter | B:TestGrp | b:Ping | G:+Group | a:+Node | e:Edit | *:Default | S:SSRF | w:Save"
	drawFooterBar(f.Buffer, rows[2], footerText)
}

func (s *routesScreen) drawTopHeader(buf *buffer.Buffer, area buffer.Rect) {
	if buf == nil || area.IsEmpty() {
		return
	}
	s.hdrProxiesBtn = buffer.Rect{}
	s.hdrRulesBtn = buffer.Rect{}
	s.hdrDiagramBtn = buffer.Rect{}
	s.tableDiagramBtn = buffer.Rect{}
	s.tableModeBtn = buffer.Rect{}
	s.hdrProfileBtn = buffer.Rect{}
	s.hdrSaveBtn = buffer.Rect{}
	s.hdrSSRFBtn = buffer.Rect{}

	modeStr := strings.ToUpper(emptyDash(s.snapshot.Mode))
	if modeStr == "-" {
		modeStr = "RULE"
	}
	modeCol := cell.ColorHex("#00FF88")
	switch modeStr {
	case "GLOBAL":
		modeCol = cell.ColorHex("#00D2FF")
	case "DIRECT":
		modeCol = cell.ColorHex("#FFB86C")
	}

	type hdrItem struct {
		label string
		fg    cell.Color
		bg    cell.Color
		dst   *buffer.Rect
		dst2  *buffer.Rect
	}

	pxFg, pxBg := cell.ColorHex("#D0D0E0"), cell.Color256(236)
	if s.viewMode == routesViewProxies {
		pxFg, pxBg = cell.Color256(16), cell.ColorHex("#00FFAA")
	}
	rlFg, rlBg := cell.ColorHex("#D0D0E0"), cell.Color256(236)
	if s.viewMode == routesViewRules {
		rlFg, rlBg = cell.Color256(16), cell.ColorHex("#00FFAA")
	}
	dgFg, dgBg := cell.ColorHex("#00D2FF"), cell.Color256(236)
	if s.viewMode == routesViewDiagram {
		dgFg, dgBg = cell.Color256(16), cell.ColorHex("#00D2FF")
	}

	profName := emptyDash(s.snapshot.ActiveRuleProfile)
	defName := emptyDash(s.snapshot.DefaultOutbound)

	items := []hdrItem{
		{" [1] Proxies ", pxFg, pxBg, &s.hdrProxiesBtn, nil},
		{" [2] Rules ", rlFg, rlBg, &s.hdrRulesBtn, nil},
		{" [3] Diagram [V] ", dgFg, dgBg, &s.hdrDiagramBtn, &s.tableDiagramBtn},
		{" MODE:" + modeStr + " ", cell.Color256(16), modeCol, &s.tableModeBtn, nil},
		{" Profile:" + profName + " ", cell.ColorHex("#BD93F9"), cell.Color256(236), &s.hdrProfileBtn, nil},
		{" [w] Save ", cell.ColorHex("#00FF88"), cell.Color256(236), &s.hdrSaveBtn, nil},
	}

	x := area.X + 1
	y := area.Y
	for _, it := range items {
		w := len([]rune(it.label))
		if x+w > area.Right() {
			break
		}
		buf.SetString(x, y, it.label, it.fg, it.bg, cell.AttrBold)
		r := buffer.NewRect(x, y, w, 1)
		if it.dst != nil {
			*it.dst = r
		}
		if it.dst2 != nil {
			*it.dst2 = r
		}
		x += w + 1
	}

	if x < area.Right()-4 {
		defTxt := "Default: " + defName
		drawClippedLine(buf, x, y, area.Right()-x-1, defTxt, cell.ColorHex("#8892B0"), cell.DefaultColor(), cell.AttrNone)
	}

	if area.Height < 2 {
		return
	}
	y2 := area.Y + 1
	buf.SetString(area.X, y2, strings.Repeat("─", area.Width), cell.ColorHex("#3A3B52"), cell.DefaultColor(), cell.AttrNone)

	ssrfState := "OFF"
	ssrfCol := cell.ColorHex("#FFB86C")
	if s.snapshot.SSRF.DenyPrivateNetworks {
		ssrfState = "ON"
		ssrfCol = cell.ColorHex("#00FF88")
	}
	ssrfLbl := " [S] SSRF:DenyPriv=" + ssrfState + " "
	ssrfW := len([]rune(ssrfLbl))
	if area.Width > ssrfW+4 {
		buf.SetString(area.X+1, y2, ssrfLbl, ssrfCol, cell.DefaultColor(), cell.AttrBold)
		s.hdrSSRFBtn = buffer.NewRect(area.X+1, y2, ssrfW, 1)
	}

	note := ""
	noteCol := cell.ColorHex("#00FF88")
	if s.loadErr != "" {
		note = "Err: " + s.loadErr
		noteCol = cell.ColorHex("#FF5555")
	} else if s.statusNote != "" {
		note = s.statusNote
	}
	if note != "" && area.Width > ssrfW+8 {
		nx := area.X + ssrfW + 3
		drawClippedLine(buf, nx, y2, area.Right()-nx-1, " "+note+" ", noteCol, cell.DefaultColor(), cell.AttrNone)
	}
}

func formatSubjectOrProcess(m trectacore.MatchRule) string {
	var parts []string
	if len(m.Subjects) > 0 {
		parts = append(parts, strings.Join(m.Subjects, ","))
	}
	if len(m.ProcessNames) > 0 {
		parts = append(parts, "proc:"+strings.Join(m.ProcessNames, ","))
	}
	if len(parts) == 0 {
		return "*"
	}
	return strings.Join(parts, " ")
}

func joinOrAny(items []string) string {
	if len(items) == 0 {
		return "*"
	}
	return strings.Join(items, ",")
}

func formatMatchSummary(m trectacore.MatchRule) string {
	var parts []string
	if dom := formatDomains(m); dom != "*" {
		parts = append(parts, dom)
	}
	if len(m.GeoIP) > 0 {
		parts = append(parts, "geoip:"+strings.Join(m.GeoIP, ","))
	}
	if len(m.DestCIDRs) > 0 {
		parts = append(parts, "cidr:"+strings.Join(m.DestCIDRs, ","))
	}
	if len(parts) == 0 {
		return "*"
	}
	return strings.Join(parts, " ")
}

func formatDomains(m trectacore.MatchRule) string {
	var parts []string
	if len(m.ExactDomains) > 0 {
		parts = append(parts, "="+strings.Join(m.ExactDomains, ","))
	}
	if len(m.DomainSuffix) > 0 {
		parts = append(parts, "*"+strings.Join(m.DomainSuffix, ","))
	}
	if len(m.GeoSite) > 0 {
		parts = append(parts, "geosite:"+strings.Join(m.GeoSite, ","))
	}
	if len(m.DomainRegex) > 0 {
		parts = append(parts, "re:"+strings.Join(m.DomainRegex, ","))
	}
	if len(m.URLRegex) > 0 {
		parts = append(parts, "url:"+strings.Join(m.URLRegex, ","))
	}
	if len(parts) == 0 {
		return "*"
	}
	return strings.Join(parts, " ")
}

func formatPortsMethods(m trectacore.MatchRule) string {
	var parts []string
	if len(m.Ports) > 0 {
		ps := make([]string, 0, len(m.Ports))
		for _, p := range m.Ports {
			ps = append(ps, fmt.Sprintf("%d", p))
		}
		parts = append(parts, strings.Join(ps, ","))
	}
	if len(m.Methods) > 0 {
		parts = append(parts, strings.Join(m.Methods, ","))
	}
	if len(parts) == 0 {
		return "*"
	}
	return strings.Join(parts, " ")
}

func emptyDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func (s *routesScreen) drawDiagramHeader(buf *buffer.Buffer, area buffer.Rect) {
	if buf == nil || area.IsEmpty() {
		return
	}
	s.diagButtons = s.diagButtons[:0]

	modeStr := strings.ToUpper(emptyDash(s.snapshot.Mode))
	if modeStr == "-" {
		modeStr = "RULE"
	}
	modeColor := cell.ColorHex("#00FF88")
	switch modeStr {
	case "GLOBAL":
		modeColor = cell.ColorHex("#00D2FF")
	case "DIRECT":
		modeColor = cell.ColorHex("#FFB86C")
	}

	hideDeadTxt := "OFF"
	if s.diagram.hideDead {
		hideDeadTxt = "ON"
	}
	wireTxt := s.diagram.WireStyleLabel()

	pills := []struct {
		id    string
		label string
		fg    cell.Color
		bg    cell.Color
	}{
		{"mode", " [M] MODE:" + modeStr + " ", cell.Color256(16), modeColor},
		{"proxies", " [1] Proxies ", cell.ColorHex("#D0D0E0"), cell.Color256(236)},
		{"rules", " [2] Rules ", cell.ColorHex("#D0D0E0"), cell.Color256(236)},
		{"add_rule", " [N] +Rule ", cell.ColorHex("#00FFAA"), cell.Color256(236)},
		{"add_group", " [G] +Group ", cell.ColorHex("#00D2FF"), cell.Color256(236)},
		{"explain", " [E] What-If ", cell.ColorHex("#BD93F9"), cell.Color256(236)},
		{"auto", " [A] Auto ", cell.ColorHex("#D0D0E0"), cell.Color256(236)},
		{"hidedead", " [D] Dead:" + hideDeadTxt + " ", cell.ColorHex("#FFB86C"), cell.Color256(236)},
		{"wirestyle", " [P] " + wireTxt + " ", cell.ColorHex("#00D2FF"), cell.Color256(236)},
	}

	x := area.X + 1
	y := area.Y
	for _, p := range pills {
		w := len([]rune(p.label))
		if x+w > area.Right() {
			break
		}
		buf.SetString(x, y, p.label, p.fg, p.bg, cell.AttrBold)
		s.diagButtons = append(s.diagButtons, diagToolbarBtn{
			id:   p.id,
			rect: buffer.NewRect(x, y, w, 1),
		})
		x += w + 1
	}

	if x < area.Right()-4 {
		note := ""
		noteCol := cell.ColorHex("#00FF88")
		if s.loadErr != "" {
			note = "Err: " + s.loadErr
			noteCol = cell.ColorHex("#FF5555")
		} else if s.statusNote != "" {
			note = s.statusNote
		} else if s.snapshot.ActiveRuleProfile != "" || len(s.snapshot.RouteGroups) > 0 {
			enabled := 0
			for _, g := range s.snapshot.RouteGroups {
				if g.Enabled {
					enabled++
				}
			}
			note = fmt.Sprintf("Profile:%s Groups:%d/%d", emptyDash(s.snapshot.ActiveRuleProfile), enabled, len(s.snapshot.RouteGroups))
			noteCol = cell.ColorHex("#BD93F9")
		}
		if note != "" {
			drawClippedLine(buf, x+1, y, area.Right()-x-2, note, noteCol, cell.DefaultColor(), 0)
		}
	}

	if area.Height < 2 {
		return
	}
	y2 := area.Y + 1
	cols := s.diagram.columnGeoms(area.Width)
	stageTitles := []struct {
		x   int
		txt string
		col cell.Color
	}{
		{cols[0].X - s.diagram.panX, "[1] ROUTING RULES (top-down)", cell.ColorHex("#00FFAA")},
		{cols[1].X - s.diagram.panX, "[2] PROXY GROUPS (pool/select)", cell.ColorHex("#00D2FF")},
		{cols[2].X - s.diagram.panX, "[3] OUTBOUNDS (exit & stats)", cell.ColorHex("#BD93F9")},
	}
	buf.SetString(area.X, y2, strings.Repeat("─", area.Width), cell.ColorHex("#3A3B52"), cell.DefaultColor(), cell.AttrNone)
	for _, st := range stageTitles {
		px := area.X + st.x
		if px >= area.X && px < area.Right()-4 {
			drawClippedLine(buf, px, y2, area.Right()-px-1, " "+st.txt+" ", st.col, cell.DefaultColor(), cell.AttrBold)
		}
	}
}
