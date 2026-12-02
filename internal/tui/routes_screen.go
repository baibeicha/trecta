package tui

import (
	"fmt"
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
)

type diagToolbarBtn struct {
	id   string
	rect buffer.Rect
}

type routesScreen struct {
	window.BaseScreen

	onRefresh        func()
	onUpdate         func(daemon.RoutesSnapshot) error
	onSave           func() (string, error)
	onBenchmark      func()
	onSetMode        func(string) error
	onExplainRoute   func(router.Input) (trectacore.RouteExplanation, error)
	onSelectMember   func(group, member string) error
	onBenchmarkGroup func(group string) (trectacore.GroupBenchmarkResult, error)
	onSaveDiagram    func(map[string]config.DiagramNodePos) error
	appPickerFn      func(selected []string, onPick func([]string)) window.Modal

	snapshot     daemon.RoutesSnapshot
	stats        trectacore.StatsSnapshot
	latencies    map[string]trectacore.ProbeResult
	loadErr      string
	statusNote   string
	outboundsTbl *resizableTable
	routesTbl    *resizableTable

	diagramMode     bool
	diagram         *diagramView
	lastDiagramArea buffer.Rect
	diagButtons     []diagToolbarBtn
	pendingModal    window.Modal

	focusedPanel int // 0: SSRF, 1: Outbounds, 2: Routes
	ssrfHeight   int
	outboundsPct int
	panes        paneLayout

	lastSSRFArea    buffer.Rect
	lastObArea      buffer.Rect
	lastRtArea      buffer.Rect
	tableModeBtn    buffer.Rect
	tableDiagramBtn buffer.Rect
	ssrfDblClick    doubleClickTracker
	obDblClick   doubleClickTracker
	rtDblClick   doubleClickTracker
}

func newRoutesScreen(onRefresh func(), onUpdate ...func(daemon.RoutesSnapshot) error) *routesScreen {
	var upd func(daemon.RoutesSnapshot) error
	if len(onUpdate) > 0 {
		upd = onUpdate[0]
	}
	s := &routesScreen{
		onRefresh:    onRefresh,
		onUpdate:     upd,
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
					s.statusNote = "Layout saved"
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
			formatDomains(r.Match),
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
		s.statusNote = fmt.Sprintf("What-If %s -> %s (mode=%s, rule=%d, leader=%s)",
			in.Host, exp.TargetOutbound, exp.Mode, exp.MatchedRuleIndex, emptyDash(exp.ResolvedLeader))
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
	cp.SSRF.AllowCIDRs = append([]string(nil), snap.SSRF.AllowCIDRs...)
	cp.SSRF.DenyCIDRs = append([]string(nil), snap.SSRF.DenyCIDRs...)
	cp.Routes = append([]trectacore.RouteConfig(nil), snap.Routes...)
	cp.Outbounds = append([]trectacore.OutboundConfig(nil), snap.Outbounds...)
	cp.Subjects = append([]trectacore.SubjectConfig(nil), snap.Subjects...)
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

	if s.diagramMode && s.diagram != nil {
		if mMsg, ok := msg.(tea.MouseMsg); ok && mMsg.Action == input.MousePress && mMsg.Button == input.MouseLeft {
			for _, btn := range s.diagButtons {
				if btn.rect.Contains(mMsg.X, mMsg.Y) {
					switch btn.id {
					case "mode":
						s.cycleMode()
					case "view":
						s.diagramMode = false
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
			case 'v', 'V':
				s.diagramMode = false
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
				if s.onSave != nil {
					path, err := s.onSave()
					if err != nil {
						s.loadErr = err.Error()
						s.statusNote = ""
					} else {
						s.loadErr = ""
						if path != "" {
							s.statusNote = "Saved: " + path
						} else {
							s.statusNote = "Saved routes override"
						}
					}
					return s, nil
				}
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

	switch msg := msg.(type) {
	case tea.KeyMsg:
		if msg.Key.IsRelease() {
			return s, nil
		}
		tbl := s.activeTable()
		switch msg.Key.Type {
		case input.KeyEnter:
			if cmd := s.openSelectedDetail(); cmd != nil {
				return s, cmd
			}
		case input.KeyDelete:
			s.deleteFocused()
		case input.KeySpace:
			if s.focusedPanel == 0 {
				s.toggleSSRFPrivate()
			} else {
				s.setDefaultSelectedOutbound()
			}
		case input.KeyUp:
			if msg.Key.HasShift() && s.focusedPanel == 2 {
				s.moveFocusedRoute(-1)
			} else {
				tbl.ScrollUp(1)
			}
		case input.KeyDown:
			if msg.Key.HasShift() && s.focusedPanel == 2 {
				s.moveFocusedRoute(1)
			} else {
				tbl.ScrollDown(1)
			}
		case input.KeyPgUp:
			tbl.ScrollUp(10)
		case input.KeyPgDown:
			tbl.ScrollDown(10)
		case input.KeyRune:
			switch msg.Key.Rune {
			case 'v', 'V':
				s.diagramMode = !s.diagramMode
				s.syncDiagram()
			case 'm', 'M':
				s.cycleMode()
			case 'g', 'G':
				if m := s.openAddGroupModal(); m != nil {
					return s, window.ShowModal(m)
				}
			case 'E':
				if m := s.openExplainRouteModal(); m != nil {
					return s, window.ShowModal(m)
				}
			case 'k':
				tbl.ScrollUp(1)
			case 'j':
				tbl.ScrollDown(1)
			case 'K':
				s.moveFocusedRoute(-1)
			case 'J':
				s.moveFocusedRoute(1)
			case 'e':
				if m := s.openEditorForFocused(); m != nil {
					return s, window.ShowModal(m)
				}
			case 'a', 'n':
				if m := s.openAddModal(); m != nil {
					return s, window.ShowModal(m)
				}
			case 'x':
				s.deleteFocused()
			case '*':
				s.setDefaultSelectedOutbound()
			case 't':
				if s.focusedPanel == 0 {
					s.toggleSSRFPrivate()
				} else if s.onBenchmark != nil {
					s.onBenchmark()
				}
	case 'T', 'b', 'B':
				if s.focusedPanel == 1 {
					idx := s.outboundsTbl.Selected()
					if idx >= 0 && idx < len(s.snapshot.Outbounds) &&
						(strings.EqualFold(s.snapshot.Outbounds[idx].Type, "pool") || s.snapshot.Outbounds[idx].Pool != nil) &&
						s.onBenchmarkGroup != nil {
						s.benchmarkGroup(s.snapshot.Outbounds[idx].Name)
						break
					}
				}
				if s.onBenchmark != nil {
					s.onBenchmark()
				}
			case 'o':
				if s.focusedPanel == 1 {
					s.focusedPanel = 2
				} else {
					s.focusedPanel = 1
				}
			case 'p':
				s.focusedPanel = (s.focusedPanel + 1) % 3
			case 'r':
				if s.onRefresh != nil {
					s.onRefresh()
				}
			case 'w':
				if s.onSave != nil {
					path, err := s.onSave()
					if err != nil {
						s.loadErr = err.Error()
						s.statusNote = ""
					} else {
						s.loadErr = ""
						if path != "" {
							s.statusNote = "Saved: " + path
						} else {
							s.statusNote = "Saved routes override"
						}
					}
				}
			case '{':
				switch s.focusedPanel {
				case 0:
					s.ssrfHeight = clampInt(s.ssrfHeight-1, 3, 15)
				case 1:
					s.outboundsPct = clampInt(s.outboundsPct-4, 15, 80)
				case 2:
					s.outboundsPct = clampInt(s.outboundsPct+4, 15, 80)
				}
			case '}':
				switch s.focusedPanel {
				case 0:
					s.ssrfHeight = clampInt(s.ssrfHeight+1, 3, 15)
				case 1:
					s.outboundsPct = clampInt(s.outboundsPct+4, 15, 80)
				case 2:
					s.outboundsPct = clampInt(s.outboundsPct-4, 15, 80)
				}
			case '0':
				s.resetLayout()
			case ',':
				tbl.PrevCol()
			case '.':
				tbl.NextCol()
			case '<':
				tbl.ResizeActiveCol(-2)
			case '>':
				tbl.ResizeActiveCol(2)
			case '=':
				tbl.ResetCols()
			}
		}

	case tea.MouseMsg:
		if s.outboundsTbl.IsDraggingCol() {
			s.outboundsTbl.HandleMouse(msg, s.lastObArea)
			return s, nil
		}
		if s.routesTbl.IsDraggingCol() {
			s.routesTbl.HandleMouse(msg, s.lastRtArea)
			return s, nil
		}
		if s.panes.handleMouse(msg, func(d paneDivider, x, y int) {
			switch d.id {
			case "ssrf_ob":
				s.ssrfHeight = clampInt(y-d.container.Y, 3, 15)
			case "ob_rt":
				remH := d.container.Height - s.ssrfHeight - 1
				if remH > 0 {
					pct := (y - (d.container.Y + s.ssrfHeight)) * 100 / remH
					s.outboundsPct = clampInt(pct, 15, 80)
				}
			}
		}) {
			return s, nil
		}

		if handled, clickedRow := s.outboundsTbl.HandleMouse(msg, s.lastObArea); handled {
			s.focusedPanel = 1
			if clickedRow >= 0 && s.obDblClick.click(clickedRow) {
				if cmd := s.openSelectedDetail(); cmd != nil {
					return s, cmd
				}
			}
			return s, nil
		}

		if handled, clickedRow := s.routesTbl.HandleMouse(msg, s.lastRtArea); handled {
			s.focusedPanel = 2
			if clickedRow >= 0 && s.rtDblClick.click(clickedRow) {
				if cmd := s.openSelectedDetail(); cmd != nil {
					return s, cmd
				}
			}
			return s, nil
		}

		if msg.Action == input.MousePress && msg.Button == input.MouseLeft && s.lastSSRFArea.Contains(msg.X, msg.Y) {
			if !s.tableDiagramBtn.IsEmpty() && s.tableDiagramBtn.Contains(msg.X, msg.Y) {
				s.diagramMode = true
				s.syncDiagram()
				return s, nil
			}
			if !s.tableModeBtn.IsEmpty() && s.tableModeBtn.Contains(msg.X, msg.Y) {
				s.cycleMode()
				return s, nil
			}
			s.focusedPanel = 0
			if s.ssrfDblClick.click(0) {
				if cmd := s.openSelectedDetail(); cmd != nil {
					return s, cmd
				}
			}
			return s, nil
		}
	}

	return s, nil
}

func (s *routesScreen) View(f *tea.Frame) {
	area := frameArea(f)
	if area.IsEmpty() {
		return
	}

	if s.diagramMode && s.diagram != nil {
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
		drawFooterBar(f.Buffer, rows[2], " V:Table | Drag Card/Wire | C:Wire | Arrows:Nav | Shift+Arrows:Nudge | Wheel/HJKL:Pan | A:Auto | D:HideDead | P:Metro/Braille | N:+Rule | G:+Group | E:Explain | W:Save")
		return
	}

	rows := layout.SplitVertical(area,
		layout.Fixed(s.ssrfHeight),
		layout.Percent(s.outboundsPct),
		layout.Flex(1),
		layout.Fixed(1),
	)

	s.panes.resetDividers()
	div1 := paneDivider{
		id:          "ssrf_ob",
		orientation: dividerHorizontal,
		rect:        buffer.NewRect(area.X, rows[1].Y, area.Width, 1),
		container:   area,
	}
	div2 := paneDivider{
		id:          "ob_rt",
		orientation: dividerHorizontal,
		rect:        buffer.NewRect(area.X, rows[2].Y, area.Width, 1),
		container:   area,
	}
	s.panes.addDivider(div1)
	s.panes.addDivider(div2)

	// SSRF summary box
	s.lastSSRFArea = rows[0]
	ssrfBorder := cell.ColorHex("#00FF88")
	if s.focusedPanel == 0 {
		ssrfBorder = cell.ColorHex("#00FFAA")
	}
	ssrfBox := style.NewStyle().
		Border(style.BorderRounded).
		BorderForeground(ssrfBorder)
	ssrfBox.Draw(f.Buffer, rows[0], "")
	drawBorderTitle(f.Buffer, rows[0], " SSRF & Policy (Space:Toggle, Enter:Edit) ", ssrfBorder)
	ssrfInner := rows[0].Inset(1, 1)
	if !ssrfInner.IsEmpty() {
		maxSSRFW := max(1, ssrfInner.Width-2)
		denyPriv := "disabled"
		denyColor := cell.ColorHex("#FFB86C")
		if s.snapshot.SSRF.DenyPrivateNetworks {
			denyPriv = "enabled"
			denyColor = cell.ColorHex("#00FF88")
		}
		modeStr := strings.ToUpper(emptyDash(s.snapshot.Mode))
		if modeStr == "-" {
			modeStr = "RULE"
		}
		line1 := fmt.Sprintf("Mode: %s  |  DenyPrivateNetworks: %s  |  Default: %s", modeStr, denyPriv, emptyDash(s.snapshot.DefaultOutbound))
		drawClippedLine(f.Buffer, ssrfInner.X+1, ssrfInner.Y, maxSSRFW, line1, denyColor, cell.DefaultColor(), 0)
		s.tableModeBtn = buffer.Rect{}
		s.tableDiagramBtn = buffer.Rect{}
		diagLabel := " [V] Diagram ◈ "
		modeBtnLabel := " [M] " + modeStr + " "
		diagW := len([]rune(diagLabel))
		modeW := len([]rune(modeBtnLabel))
		line1Len := len([]rune(line1))
		if ssrfInner.Width >= line1Len+diagW+modeW+5 {
			diagX := ssrfInner.Right() - diagW - 1
			modeX := diagX - modeW - 1
			modeCol := cell.ColorHex("#00FF88")
			switch modeStr {
			case "GLOBAL":
				modeCol = cell.ColorHex("#00D2FF")
			case "DIRECT":
				modeCol = cell.ColorHex("#FFB86C")
			}
			f.Buffer.SetString(modeX, ssrfInner.Y, modeBtnLabel, cell.Color256(16), modeCol, cell.AttrBold)
			f.Buffer.SetString(diagX, ssrfInner.Y, diagLabel, cell.Color256(16), cell.ColorHex("#00D2FF"), cell.AttrBold)
			s.tableModeBtn = buffer.NewRect(modeX, ssrfInner.Y, modeW, 1)
			s.tableDiagramBtn = buffer.NewRect(diagX, ssrfInner.Y, diagW, 1)
		}
		if ssrfInner.Height > 1 {
			line2 := fmt.Sprintf("AllowCIDRs: [%s]  |  DenyCIDRs: [%s]",
				strings.Join(s.snapshot.SSRF.AllowCIDRs, ", "),
				strings.Join(s.snapshot.SSRF.DenyCIDRs, ", "))
			drawClippedLine(f.Buffer, ssrfInner.X+1, ssrfInner.Y+1, maxSSRFW, line2, cell.ColorHex("#D0D0E0"), cell.DefaultColor(), 0)
		}
		if s.loadErr != "" && ssrfInner.Height > 2 {
			drawClippedLine(f.Buffer, ssrfInner.X+1, ssrfInner.Y+2, maxSSRFW, "Err: "+s.loadErr, cell.ColorHex("#FF5555"), cell.DefaultColor(), 0)
		} else if s.statusNote != "" && ssrfInner.Height > 2 {
			drawClippedLine(f.Buffer, ssrfInner.X+1, ssrfInner.Y+2, maxSSRFW, s.statusNote, cell.ColorHex("#00FF88"), cell.DefaultColor(), 0)
		}
	}

	// Outbounds & Pools
	obBorder := cell.ColorHex("#7D56F4")
	if s.focusedPanel == 1 {
		obBorder = cell.ColorHex("#00FFAA")
	}
	obBox := style.NewStyle().Border(style.BorderRounded).BorderForeground(obBorder)
	obBox.Draw(f.Buffer, rows[1], "")
	drawBorderTitle(f.Buffer, rows[1], " Outbounds & Pools (* = default) ", obBorder)
	s.lastObArea = rows[1].Inset(1, 1)
	if !s.lastObArea.IsEmpty() {
		s.outboundsTbl.Draw(f.Buffer, s.lastObArea)
	}

	// Routes
	rtBorder := cell.ColorHex("#7D56F4")
	if s.focusedPanel == 2 {
		rtBorder = cell.ColorHex("#00FFAA")
	}
	rtBox := style.NewStyle().Border(style.BorderRounded).BorderForeground(rtBorder)
	rtBox.Draw(f.Buffer, rows[2], "")
	drawBorderTitle(f.Buffer, rows[2], " Routing Rules ", rtBorder)
	s.lastRtArea = rows[2].Inset(1, 1)
	if !s.lastRtArea.IsEmpty() {
		s.routesTbl.Draw(f.Buffer, s.lastRtArea)
	}

	if s.panes.isDragging("ssrf_ob") {
		drawDividerHighlight(f.Buffer, div1)
	}
	if s.panes.isDragging("ob_rt") {
		drawDividerHighlight(f.Buffer, div2)
	}

	footerText := " V:Diagram | M:Mode | G:Group | E:Explain | B/T:Ping | Enter:Info | e:Edit | a:Add | x:Del | w:Save | /:Omni"
	drawFooterBar(f.Buffer, rows[3], footerText)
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

func formatDomains(m trectacore.MatchRule) string {
	var parts []string
	if len(m.ExactDomains) > 0 {
		parts = append(parts, "="+strings.Join(m.ExactDomains, ","))
	}
	if len(m.DomainSuffix) > 0 {
		parts = append(parts, "*"+strings.Join(m.DomainSuffix, ","))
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
		{"view", " [V] Table ", cell.ColorHex("#D0D0E0"), cell.Color256(236)},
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
		{cols[0].X - s.diagram.panX, "① ROUTING RULES (top-down)", cell.ColorHex("#00FFAA")},
		{cols[1].X - s.diagram.panX, "② PROXY GROUPS (pool/select)", cell.ColorHex("#00D2FF")},
		{cols[2].X - s.diagram.panX, "③ OUTBOUNDS (exit & stats)", cell.ColorHex("#BD93F9")},
	}
	buf.SetString(area.X, y2, strings.Repeat("─", area.Width), cell.ColorHex("#3A3B52"), cell.DefaultColor(), cell.AttrNone)
	for _, st := range stageTitles {
		px := area.X + st.x
		if px >= area.X && px < area.Right()-4 {
			drawClippedLine(buf, px, y2, area.Right()-px-1, " "+st.txt+" ", st.col, cell.DefaultColor(), cell.AttrBold)
		}
	}
}
