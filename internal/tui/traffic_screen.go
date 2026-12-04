package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/core/cell"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/layout"
	"github.com/baibeicha/goatui/pkg/style"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/widgets"
	"github.com/baibeicha/goatui/pkg/window"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/pipeline"
)

const (
	defaultMaxTrafficEvents = 500
	defaultLeftWidthPct     = 28
	defaultTopLeftHeightPct = 54
)

type trafficScreen struct {
	window.BaseScreen

	label           string
	onRefresh       func()
	onProbe         func()
	onSetMode       func(string) error
	onQuickAddRoute func(trectacore.RouteConfig) error
	onCheckLeaks    func()
	table     *resizableTable
	events    []pipeline.TrafficEvent
	filtered  []pipeline.TrafficEvent
	snap      trectacore.StatsSnapshot
	modes     daemon.RoutesSnapshot
	probe     daemon.ProbeOverview
	connErr   string
	maxEvents int

	filterMode bool
	filterText string
	paused     bool

	leftWidthPct     int
	topLeftHeightPct int
	focusedPanel     int // 0: Engine Status, 1: Selected / Mode, 2: Live Traffic
	panes            paneLayout
	lastStatusArea   buffer.Rect
	lastModeRow      buffer.Rect
	lastSelArea      buffer.Rect
	lastTableArea    buffer.Rect
	dblClick         doubleClickTracker
}

func newTrafficScreen(label string, onRefresh func()) *trafficScreen {
	s := &trafficScreen{
		label:            label,
		onRefresh:        onRefresh,
		maxEvents:        defaultMaxTrafficEvents,
		leftWidthPct:     defaultLeftWidthPct,
		topLeftHeightPct: defaultTopLeftHeightPct,
		focusedPanel:     2,
		dblClick:         newDoubleClickTracker(),
	}

	cols := []widgets.TableColumn{
		{Title: "Proto", Width: 9, Align: widgets.AlignCenter},
		{Title: "Method", Width: 10, Align: widgets.AlignCenter},
		{Title: "Target Host", Flex: 1, MinWidth: 22, Align: widgets.AlignLeft},
		{Title: "Outbound", Width: 14, Align: widgets.AlignLeft},
		{Title: "Status", Width: 8, Align: widgets.AlignRight},
		{Title: "Latency", Width: 10, Align: widgets.AlignRight},
	}

	table := newResizableTable(cols).
		SetTotalRows(0).
		SetBorder(widgets.TableBorderClean).
		SetBorderStyle(style.NewStyle().Foreground(cell.ColorHex("#4A4B68"))).
		SetHeaderStyle(style.NewStyle().Bold(true).Foreground(cell.ColorHex("#00D2FF"))).
		SetHeaderBorderStyle(style.NewStyle().Foreground(cell.ColorHex("#7D56F4"))).
		SetRowStyle(style.NewStyle().Foreground(cell.ColorHex("#D0D0E0"))).
		SetAlternateRowStyle(style.NewStyle().Foreground(cell.ColorHex("#D0D0E0")).Background(cell.Color256(234))).
		SetSelectedStyle(style.NewStyle().Bold(true).Foreground(cell.ColorHex("#00FFAA")).Background(cell.Color256(236))).
		SetZebra(true).
		SetSelectionPrefix("> ").
		SetPadding(1)

	table.SetRowProvider(func(row int) []string {
		ev, ok := s.eventAtDisplayRow(row)
		if !ok {
			return []string{"", "", "", "", "", ""}
		}
		return []string{
			ev.Request.Protocol,
			ev.Request.Method,
			fmt.Sprintf("%s:%d", ev.Request.Host, ev.Request.Port),
			ev.Outbound,
			formatEventStatus(ev),
			ev.Duration.Round(time.Millisecond).String(),
		}
	})
	table.SetCellRenderer(func(buf *buffer.Buffer, col widgets.TableColumn, rect buffer.Rect, rowIdx int, colIdx int, selected bool) bool {
		ev, ok := s.eventAtDisplayRow(rowIdx)
		if !ok {
			return false
		}
		var text string
		var fg cell.Color
		switch colIdx {
		case 0:
			text = ev.Request.Protocol
			switch strings.ToLower(text) {
			case "connect":
				fg = cell.ColorHex("#00D2FF")
			case "http":
				fg = cell.ColorHex("#00FF88")
			case "socks5", "socks4":
				fg = cell.ColorHex("#BD93F9")
			default:
				fg = cell.ColorHex("#D0D0E0")
			}
		case 3:
			text = ev.Outbound
			fg = cell.ColorHex("#00FFAA")
			if strings.Contains(strings.ToLower(text), "block") {
				fg = cell.ColorHex("#FF5555")
			}
		case 4:
			text = formatEventStatus(ev)
			switch {
			case text == "OPEN":
				fg = cell.ColorHex("#00D2FF")
			case text == "BLOCK" || ev.StatusCode >= 400 && ev.StatusCode < 500:
				fg = cell.ColorHex("#FFB86C")
			case text == "ERR" || ev.StatusCode >= 500:
				fg = cell.ColorHex("#FF5555")
			case ev.StatusCode >= 300 && ev.StatusCode < 400:
				fg = cell.ColorHex("#00D2FF")
			case ev.StatusCode >= 200 && ev.StatusCode < 300:
				fg = cell.ColorHex("#00FF88")
			default:
				fg = cell.Color256(245)
			}
		default:
			return false
		}
		bg := cell.DefaultColor()
		var mod cell.Modifier
		if selected {
			bg = cell.Color256(236)
			mod = cell.AttrBold
		} else if rowIdx%2 == 1 {
			bg = cell.Color256(234)
		}
		widgets.RenderCellText(buf, rect, text, col.Align, 1, fg, bg, mod)
		return true
	})

	s.table = table
	return s
}

func (s *trafficScreen) ConsumesKey(_ input.Key) bool {
	return s.filterMode
}

func (s *trafficScreen) eventAtDisplayRow(row int) (pipeline.TrafficEvent, bool) {
	src := s.activeEvents()
	if row < 0 || row >= len(src) {
		return pipeline.TrafficEvent{}, false
	}
	return src[len(src)-1-row], true // newest first
}

func (s *trafficScreen) activeEvents() []pipeline.TrafficEvent {
	if s.filterText != "" {
		return s.filtered
	}
	return s.events
}

func (s *trafficScreen) rebuildFiltered() {
	if s.filterText == "" {
		s.filtered = nil
		s.table.SetTotalRows(len(s.events))
		return
	}
	q := strings.ToLower(strings.TrimSpace(s.filterText))
	out := make([]pipeline.TrafficEvent, 0, len(s.events))
	for _, ev := range s.events {
		if matchesTrafficFilter(ev, q) {
			out = append(out, ev)
		}
	}
	s.filtered = out
	s.table.SetTotalRows(len(s.filtered))
}

func matchesTrafficFilter(ev pipeline.TrafficEvent, q string) bool {
	if q == "" {
		return true
	}
	hay := strings.ToLower(fmt.Sprintf("%s %s %s %s %s %s %s %s",
		ev.Request.Protocol,
		ev.Request.Method,
		ev.Request.Host,
		ev.Request.Path,
		ev.Request.ProcessName,
		ev.Outbound,
		formatEventStatus(ev),
		ev.Error,
	))
	return strings.Contains(hay, q)
}

func (s *trafficScreen) selectedEvent() (pipeline.TrafficEvent, bool) {
	return s.eventAtDisplayRow(s.table.Selected())
}

func formatEventStatus(ev pipeline.TrafficEvent) string {
	if strings.EqualFold(ev.State, pipeline.EventStateOpen) && ev.Error == "" && ev.BlockedReason == "" {
		return "OPEN"
	}
	if ev.StatusCode > 0 {
		return strconv.Itoa(ev.StatusCode)
	}
	if ev.BlockedReason != "" {
		return "BLOCK"
	}
	if ev.Error != "" {
		return "ERR"
	}
	return "-"
}

func (s *trafficScreen) SetProbeHandler(fn func()) {
	s.onProbe = fn
}

func (s *trafficScreen) Init() tea.Cmd {
	return nil
}

func (s *trafficScreen) Update(msg tea.Msg) (window.Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		if msg.Key.IsRelease() {
			return s, nil
		}
		if s.filterMode {
			switch msg.Key.Type {
			case input.KeyEsc:
				s.filterMode = false
				s.filterText = ""
				s.rebuildFiltered()
			case input.KeyEnter:
				s.filterMode = false
			case input.KeyBackspace:
				if len(s.filterText) > 0 {
					rs := []rune(s.filterText)
					s.filterText = string(rs[:len(rs)-1])
					s.rebuildFiltered()
				}
			case input.KeySpace:
				s.filterText += " "
				s.rebuildFiltered()
			case input.KeyRune:
				if !msg.Key.HasCtrl() && !msg.Key.HasAlt() && msg.Key.Rune != 0 {
					s.filterText += string(msg.Key.Rune)
					s.rebuildFiltered()
				}
			}
			return s, nil
		}
		switch msg.Key.Type {
		case input.KeyEsc:
			if s.filterText != "" {
				s.filterText = ""
				s.rebuildFiltered()
				return s, nil
			}
		case input.KeySpace:
			s.paused = !s.paused
			return s, nil
		case input.KeyEnter:
			if ev, ok := s.selectedEvent(); ok {
				return s, window.ShowModal(newTrafficDetailModal(ev))
			}
		case input.KeyUp:
			s.table.ScrollUp(1)
		case input.KeyDown:
			s.table.ScrollDown(1)
		case input.KeyPgUp:
			s.table.ScrollUp(10)
		case input.KeyPgDown:
			s.table.ScrollDown(10)
		case input.KeyRune:
			switch msg.Key.Rune {
			case 'k':
				s.table.ScrollUp(1)
			case 'j':
				s.table.ScrollDown(1)
			case 'f':
				s.filterMode = true
			case 'c':
				s.clear()
			case 'r':
				if s.onRefresh != nil {
					s.onRefresh()
				}
			case 't', 'T':
				if s.onProbe != nil {
					s.onProbe()
				}
			case 'm', 'M':
				s.cycleMode()
			case 'L':
				if s.onCheckLeaks != nil {
					s.onCheckLeaks()
				}
			case 'R':
				if ev, ok := s.selectedEvent(); ok && s.onQuickAddRoute != nil {
					m := newQuickRuleFromEventModal(ev, collectOutboundChoices(s.modes), "", s.onQuickAddRoute)
					return s, window.ShowModal(m)
				}
			case 'X':
				if ev, ok := s.selectedEvent(); ok && s.onQuickAddRoute != nil {
					m := newQuickRuleFromEventModal(ev, collectOutboundChoices(s.modes), "block", s.onQuickAddRoute)
					return s, window.ShowModal(m)
				}
			case 'p':
				s.focusedPanel = (s.focusedPanel + 1) % 3
			case '[':
				if s.focusedPanel == 2 {
					s.leftWidthPct = clampInt(s.leftWidthPct+3, 15, 75)
				} else {
					s.leftWidthPct = clampInt(s.leftWidthPct-3, 15, 75)
				}
			case ']':
				if s.focusedPanel == 2 {
					s.leftWidthPct = clampInt(s.leftWidthPct-3, 15, 75)
				} else {
					s.leftWidthPct = clampInt(s.leftWidthPct+3, 15, 75)
				}
			case '{':
				if s.focusedPanel == 1 {
					s.topLeftHeightPct = clampInt(s.topLeftHeightPct+4, 20, 80)
				} else {
					s.topLeftHeightPct = clampInt(s.topLeftHeightPct-4, 20, 80)
				}
			case '}':
				if s.focusedPanel == 1 {
					s.topLeftHeightPct = clampInt(s.topLeftHeightPct-4, 20, 80)
				} else {
					s.topLeftHeightPct = clampInt(s.topLeftHeightPct+4, 20, 80)
				}
			case '0':
				s.leftWidthPct = defaultLeftWidthPct
				s.topLeftHeightPct = defaultTopLeftHeightPct
				s.table.ResetCols()
			case ',':
				s.table.PrevCol()
			case '.':
				s.table.NextCol()
			case '<':
				s.table.ResizeActiveCol(-2)
			case '>':
				s.table.ResizeActiveCol(2)
			case '=':
				s.table.ResetCols()
			}
		}

	case tea.MouseMsg:
		if s.table.IsDraggingCol() {
			s.table.HandleMouse(msg, s.lastTableArea)
			return s, nil
		}
		if s.panes.handleMouse(msg, func(d paneDivider, x, y int) {
			switch d.id {
			case "lr":
				if d.container.Width > 0 {
					pct := (x - d.container.X) * 100 / d.container.Width
					s.leftWidthPct = clampInt(pct, 15, 75)
				}
			case "tb":
				if d.container.Height > 0 {
					pct := (y - d.container.Y) * 100 / d.container.Height
					s.topLeftHeightPct = clampInt(pct, 20, 80)
				}
			}
		}) {
			return s, nil
		}

		if handled, clickedRow := s.table.HandleMouse(msg, s.lastTableArea); handled {
			s.focusedPanel = 2
			if clickedRow >= 0 && s.dblClick.click(clickedRow) {
				if ev, ok := s.eventAtDisplayRow(clickedRow); ok {
					return s, window.ShowModal(newTrafficDetailModal(ev))
				}
			}
			return s, nil
		}
		if msg.Action == input.MousePress && msg.Button == input.MouseLeft {
			switch {
			case s.lastStatusArea.Contains(msg.X, msg.Y):
				s.focusedPanel = 0
				if !s.lastModeRow.IsEmpty() && s.lastModeRow.Contains(msg.X, msg.Y) {
					s.cycleMode()
					return s, nil
				}
			case s.lastSelArea.Contains(msg.X, msg.Y):
				s.focusedPanel = 1
			case s.lastTableArea.Contains(msg.X, msg.Y):
				s.focusedPanel = 2
			}
		}

	case trafficEventMsg:
		if !s.paused {
			s.appendEvent(msg.ev)
		}

	case trafficSnapshotMsg:
		if !s.paused {
			s.replaceEvents(msg.events)
		}

	case routesMsg:
		if msg.err == "" {
			s.modes = msg.routes
		}

	case probeMsg:
		if msg.err == "" {
			s.probe = msg.probe
		}

	case statusMsg:
		if msg.err != "" {
			s.connErr = msg.err
		} else {
			s.connErr = ""
			s.snap = msg.snap
		}

	case clearTrafficMsg:
		s.clear()
	}

	return s, nil
}

func (s *trafficScreen) appendEvent(ev pipeline.TrafficEvent) {
	if ev.Request.ID != "" {
		for i := len(s.events) - 1; i >= 0; i-- {
			if s.events[i].Request.ID == ev.Request.ID {
				s.events[i] = ev
				s.rebuildFiltered()
				return
			}
		}
	}
	s.events = append(s.events, ev)
	if len(s.events) > s.maxEvents {
		s.events = append([]pipeline.TrafficEvent(nil), s.events[len(s.events)-s.maxEvents:]...)
	}
	s.rebuildFiltered()
}

func (s *trafficScreen) replaceEvents(events []pipeline.TrafficEvent) {
	if len(events) > s.maxEvents {
		events = events[len(events)-s.maxEvents:]
	}
	s.events = append([]pipeline.TrafficEvent(nil), events...)
	s.rebuildFiltered()
}

func (s *trafficScreen) clear() {
	s.events = nil
	s.filtered = nil
	s.table.SetTotalRows(0)
}

func (s *trafficScreen) SetPhase3Handlers(onSetMode func(string) error, onQuickAddRoute func(trectacore.RouteConfig) error, onCheckLeaks func()) {
	s.onSetMode = onSetMode
	s.onQuickAddRoute = onQuickAddRoute
	s.onCheckLeaks = onCheckLeaks
}

func (s *trafficScreen) cycleMode() {
	if s.onSetMode == nil {
		return
	}
	cur := strings.ToLower(strings.TrimSpace(s.modes.Mode))
	next := trectacore.ModeGlobal
	switch cur {
	case "", trectacore.ModeRule:
		next = trectacore.ModeGlobal
	case trectacore.ModeGlobal:
		next = trectacore.ModeDirect
	case trectacore.ModeDirect:
		next = trectacore.ModeRule
	}
	if err := s.onSetMode(next); err != nil {
		s.connErr = err.Error()
	} else {
		s.connErr = ""
		s.modes.Mode = next
	}
}

func (s *trafficScreen) observedProcesses() []string {
	seen := make(map[string]struct{})
	var out []string
	for _, ev := range s.events {
		name := strings.TrimSpace(ev.Request.ProcessName)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, name)
	}
	return out
}

func frameArea(f *tea.Frame) buffer.Rect {
	if f == nil {
		return buffer.Rect{}
	}
	if f.Buffer != nil {
		if clip := f.Buffer.ClipRect(); clip != nil {
			return *clip
		}
	}
	return f.Area()
}

func (s *trafficScreen) panelBorderColor(idx int, baseHex string) cell.Color {
	if s.focusedPanel == idx {
		return cell.ColorHex("#00FFAA")
	}
	return cell.ColorHex(baseHex)
}

func (s *trafficScreen) focusedPanelName() string {
	switch s.focusedPanel {
	case 0:
		return "Status"
	case 1:
		return "Selected"
	default:
		return "Traffic"
	}
}

func (s *trafficScreen) View(f *tea.Frame) {
	area := frameArea(f)
	if area.IsEmpty() {
		return
	}

	rows := layout.SplitVertical(area,
		layout.Flex(1),
		layout.Fixed(1),
	)

	cols := layout.SplitHorizontal(rows[0],
		layout.Percent(s.leftWidthPct),
		layout.Flex(1),
	)

	leftRows := layout.SplitVertical(cols[0],
		layout.Percent(s.topLeftHeightPct),
		layout.Flex(1),
	)

	s.panes.resetDividers()
	lrDiv := paneDivider{
		id:          "lr",
		orientation: dividerVertical,
		rect:        buffer.NewRect(cols[1].X, rows[0].Y, 1, rows[0].Height),
		container:   rows[0],
	}
	tbDiv := paneDivider{
		id:          "tb",
		orientation: dividerHorizontal,
		rect:        buffer.NewRect(cols[0].X, leftRows[1].Y, cols[0].Width, 1),
		container:   cols[0],
	}
	s.panes.addDivider(lrDiv)
	s.panes.addDivider(tbDiv)

	// Top-left: Engine Status
	s.lastStatusArea = leftRows[0]
	statusColor := s.panelBorderColor(0, "#00FF88")
	if s.connErr != "" && s.focusedPanel != 0 {
		statusColor = cell.ColorHex("#FF5555")
	}
	sideBox := style.NewStyle().
		Border(style.BorderRounded).
		BorderForeground(statusColor)
	sideBox.Draw(f.Buffer, leftRows[0], "")
	drawBorderTitle(f.Buffer, leftRows[0], " Engine Status ", statusColor)

	sideInner := leftRows[0].Inset(1, 1)
	if !sideInner.IsEmpty() {
		stateLine := "Status: ONLINE"
		stateColor := cell.ColorHex("#00FF88")
		if s.connErr != "" {
			stateLine = "Status: OFFLINE"
			stateColor = cell.ColorHex("#FF5555")
		}
		lines := []struct {
			text  string
			color cell.Color
			mod   cell.Modifier
		}{
			{stateLine, stateColor, cell.AttrBold},
		}

		activeProxy := s.modes.DefaultOutbound
		if activeProxy == "" {
			activeProxy = s.probe.Current.Outbound
		}
		if activeProxy == "" {
			activeProxy = "-"
		}
		proxyDisp := activeProxy
		if st, ok := s.modes.GroupStatuses[activeProxy]; ok && st.Leader != "" {
			proxyDisp = activeProxy + " -> " + st.Leader
		}
		lines = append(lines, struct {
			text  string
			color cell.Color
			mod   cell.Modifier
		}{"Proxy:        " + proxyDisp, cell.ColorHex("#00FFAA"), cell.AttrBold})

		exitIP := s.probe.Current.ExitIP
		if exitIP == "" {
			if s.probe.Current.Error != "" {
				exitIP = "probe err"
			} else {
				exitIP = "..."
			}
		}
		country := s.probe.Current.Country
		if cc := s.probe.Current.CountryCode; cc != "" {
			if country != "" {
				country = fmt.Sprintf("%s (%s)", country, cc)
			} else {
				country = cc
			}
		}
		if country == "" {
			country = "-"
		}
		pingStr := "-"
		pingColor := cell.ColorHex("#8892B0")
		if s.probe.Current.CheckedAt != (time.Time{}) {
			if s.probe.Current.OK {
				pingStr = fmt.Sprintf("%d ms", s.probe.Current.LatencyMS)
				switch {
				case s.probe.Current.LatencyMS < 120:
					pingColor = cell.ColorHex("#00FF88")
				case s.probe.Current.LatencyMS < 350:
					pingColor = cell.ColorHex("#FFB86C")
				default:
					pingColor = cell.ColorHex("#FF5555")
				}
			} else {
				pingStr = "ERR"
				pingColor = cell.ColorHex("#FF5555")
			}
		}

		modeLabel := strings.ToUpper(emptyOrOff(s.modes.Mode))
		if modeLabel == "OFF" {
			modeLabel = "RULE"
		}
		lines = append(lines,
			struct {
				text  string
				color cell.Color
				mod   cell.Modifier
			}{"Mode:         " + modeLabel, cell.ColorHex("#00FFAA"), cell.AttrBold},
			struct {
				text  string
				color cell.Color
				mod   cell.Modifier
			}{"Exit IP:      " + exitIP, cell.ColorHex("#00D2FF"), 0},
			struct {
				text  string
				color cell.Color
				mod   cell.Modifier
			}{"Country:      " + country, cell.ColorHex("#D0D0E0"), 0},
			struct {
				text  string
				color cell.Color
				mod   cell.Modifier
			}{"Ping:         " + pingStr, pingColor, cell.AttrBold},
			struct {
				text  string
				color cell.Color
				mod   cell.Modifier
			}{fmt.Sprintf("Conns:%d  Req:%d  Blk:%d", s.snap.ActiveConns, s.snap.TotalRequests, s.snap.BlockedRequests), cell.ColorHex("#D0D0E0"), 0},
			struct {
				text  string
				color cell.Color
				mod   cell.Modifier
			}{fmt.Sprintf("SysProxy:%-3s  TUN:%-3s", onOff(s.modes.SysProxy), onOff(s.modes.TUN)), cell.ColorHex("#00D2FF"), 0},
			struct {
				text  string
				color cell.Color
				mod   cell.Modifier
			}{fmt.Sprintf("MITM:%-3s      VCR:%s", onOff(s.modes.MITM), emptyOrOff(s.modes.VCRMode)), cell.ColorHex("#00D2FF"), 0},
		)
		if len(s.modes.Listeners) > 0 {
			lines = append(lines, struct {
				text  string
				color cell.Color
				mod   cell.Modifier
			}{"Listen: " + strings.Join(s.modes.Listeners, ","), cell.Color256(245), 0})
		}
		if s.connErr != "" {
			lines = append(lines, struct {
				text  string
				color cell.Color
				mod   cell.Modifier
			}{"Err: " + s.connErr, cell.ColorHex("#FF5555"), 0})
		}
		maxLineW := max(1, sideInner.Width-2)
		s.lastModeRow = buffer.Rect{}
		for i, ln := range lines {
			if i >= sideInner.Height {
				break
			}
			rowY := sideInner.Y + i
			if strings.HasPrefix(ln.text, "Mode:") {
				s.lastModeRow = buffer.NewRect(sideInner.X+1, rowY, maxLineW, 1)
			}
			drawClippedLine(f.Buffer, sideInner.X+1, rowY, maxLineW, ln.text, ln.color, cell.DefaultColor(), ln.mod)
		}
	}

	// Bottom-left: Selected / Mode
	s.lastSelArea = leftRows[1]
	selColor := s.panelBorderColor(1, "#4A4B68")
	selBox := style.NewStyle().
		Border(style.BorderRounded).
		BorderForeground(selColor)
	selBox.Draw(f.Buffer, leftRows[1], "")
	drawBorderTitle(f.Buffer, leftRows[1], " Selected & Layout ", selColor)

	selInner := leftRows[1].Inset(1, 1)
	if !selInner.IsEmpty() {
		var selLines []struct {
			text  string
			color cell.Color
		}
		selLines = append(selLines,
			struct {
				text  string
				color cell.Color
			}{fmt.Sprintf("Pane: %s (%d%%/%d%%)", s.focusedPanelName(), s.leftWidthPct, s.topLeftHeightPct), cell.ColorHex("#00D2FF")},
			struct {
				text  string
				color cell.Color
			}{fmt.Sprintf("Col:  %s (w=%d)", s.table.ActiveColTitle(), s.table.ActiveColWidth()), cell.Color256(245)},
		)
		if ev, ok := s.selectedEvent(); ok {
			selLines = append(selLines,
				struct {
					text  string
					color cell.Color
				}{fmt.Sprintf("%s %s:%d", emptyDash(ev.Request.Method), ev.Request.Host, ev.Request.Port), cell.ColorHex("#D0D0E0")},
				struct {
					text  string
					color cell.Color
				}{fmt.Sprintf("Out: %s | %s | %s", emptyDash(ev.Outbound), formatEventStatus(ev), ev.Duration.Round(time.Millisecond)), cell.ColorHex("#00FFAA")},
				struct {
					text  string
					color cell.Color
				}{fmt.Sprintf("Subj: %s | Proc: %s", emptyDash(ev.Request.Subject.ID), emptyDash(ev.Request.ProcessName)), cell.Color256(245)},
			)
			if ev.BlockedReason != "" {
				selLines = append(selLines, struct {
					text  string
					color cell.Color
				}{"Blk: " + ev.BlockedReason, cell.ColorHex("#FFB86C")})
			} else if ev.Error != "" {
				selLines = append(selLines, struct {
					text  string
					color cell.Color
				}{"Err: " + ev.Error, cell.ColorHex("#FF5555")})
			}
		} else {
			selLines = append(selLines, struct {
				text  string
				color cell.Color
			}{"No event selected", cell.Color256(245)})
		}
		maxSelW := max(1, selInner.Width-2)
		for i, ln := range selLines {
			if i >= selInner.Height {
				break
			}
			drawClippedLine(f.Buffer, selInner.X+1, selInner.Y+i, maxSelW, ln.text, ln.color, cell.DefaultColor(), 0)
		}
	}

	// Right: Live Traffic
	tableTitle := " Live Traffic [LIVE] "
	if s.paused {
		tableTitle = " Live Traffic [PAUSED] "
	}
	if s.filterText != "" {
		tableTitle = fmt.Sprintf(" Live Traffic (%d/%d) [FILTER] ", len(s.filtered), len(s.events))
	}
	tblColor := s.panelBorderColor(2, "#7D56F4")
	tableBox := style.NewStyle().
		Border(style.BorderRounded).
		BorderForeground(tblColor)
	tableBox.Draw(f.Buffer, cols[1], "")
	drawBorderTitle(f.Buffer, cols[1], tableTitle, tblColor)
	tableInner := cols[1].Inset(1, 1)
	if !tableInner.IsEmpty() && (s.filterMode || s.filterText != "") && tableInner.Height > 3 {
		filterRect := buffer.NewRect(tableInner.X, tableInner.Y, tableInner.Width, 1)
		f.Buffer.SetString(filterRect.X, filterRect.Y, strings.Repeat(" ", filterRect.Width), cell.ColorHex("#D0D0E0"), cell.Color256(235), 0)
		cursor := ""
		if s.filterMode {
			cursor = "|"
		}
		drawClippedLine(f.Buffer, filterRect.X+1, filterRect.Y, max(1, filterRect.Width-2), fmt.Sprintf("Filter: %s%s  (Enter:Keep | Esc:Clear)", s.filterText, cursor), cell.ColorHex("#00FFAA"), cell.Color256(235), cell.AttrBold)
		tableInner = buffer.NewRect(tableInner.X, tableInner.Y+1, tableInner.Width, tableInner.Height-1)
	}
	s.lastTableArea = tableInner
	if !tableInner.IsEmpty() {
		s.table.Draw(f.Buffer, tableInner)
	}

	if s.panes.isDragging("lr") {
		drawDividerHighlight(f.Buffer, lrDiv)
	}
	if s.panes.isDragging("tb") {
		drawDividerHighlight(f.Buffer, tbDiv)
	}

	footerText := " Enter:Details | R:Route | X:Block | M:Mode | L:LeakTest | T:Probe | F:Filter | Space:Pause | C:Clear | /:Omni"
	drawFooterBar(f.Buffer, rows[1], footerText)
}

func onOff(b bool) string {
	if b {
		return "ON"
	}
	return "off"
}

func emptyOrOff(s string) string {
	if s == "" {
		return "off"
	}
	return s
}
