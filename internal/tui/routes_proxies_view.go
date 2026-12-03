package tui

import (
	"fmt"
	"strings"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/core/cell"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/layout"
	"github.com/baibeicha/goatui/pkg/style"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/window"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/pool"
)

const defaultProxiesLeftPct = 30

type proxyGroupItem struct {
	name      string
	strategy  string
	leader    string
	members   []string
	alive     int
	total     int
	isVirtual bool
	outbound  trectacore.OutboundConfig
}

type proxyCardHit struct {
	rect        buffer.Rect
	memberName  string
	outboundIdx int
	isPool      bool
}

type proxiesViewState struct {
	leftPct      int
	focusPane    int // 0: left group list, 1: right node card grid
	groupIdx     int
	cardIdx      int
	scrollRow    int
	groupScroll  int
	filterActive bool
	filterText   string

	lastLeftArea  buffer.Rect
	lastRightArea buffer.Rect
	groupRects    []buffer.Rect
	cardRects     []proxyCardHit
	cardCols      int
	testGroupBtn  buffer.Rect
	filterBtn     buffer.Rect
	addGroupBtn   buffer.Rect
	addNodeBtn    buffer.Rect
	cardDblClick  doubleClickTracker
}

func newProxiesViewState() proxiesViewState {
	return proxiesViewState{
		leftPct:      defaultProxiesLeftPct,
		focusPane:    1,
		cardCols:     2,
		cardDblClick: newDoubleClickTracker(),
	}
}

func (s *routesScreen) proxyGroupsList() []proxyGroupItem {
	var groups []proxyGroupItem
	allMembers := make([]string, 0, len(s.snapshot.Outbounds))
	for _, ob := range s.snapshot.Outbounds {
		allMembers = append(allMembers, ob.Name)
		if !strings.EqualFold(ob.Type, "pool") && ob.Pool == nil {
			continue
		}
		strategy := "round-robin"
		var members []string
		if ob.Pool != nil {
			if ob.Pool.Strategy != "" {
				strategy = ob.Pool.Strategy
			}
			members = append(members, ob.Pool.Members...)
		}
		leader := ""
		alive := 0
		total := len(members)
		if st, ok := s.snapshot.GroupStatuses[ob.Name]; ok {
			leader = st.Leader
			if len(st.Members) > 0 {
				total = len(st.Members)
				for _, mh := range st.Members {
					if mh.Healthy {
						alive++
					}
				}
			}
		}
		if alive == 0 && total > 0 {
			for _, m := range members {
				if pr, ok := s.lookupProbeResult(m); ok && pr.OK {
					alive++
				}
			}
		}
		groups = append(groups, proxyGroupItem{
			name:     ob.Name,
			strategy: strategy,
			leader:   leader,
			members:  members,
			alive:    alive,
			total:    total,
			outbound: ob,
		})
	}

	allAlive := 0
	for _, m := range allMembers {
		if pr, ok := s.lookupProbeResult(m); ok && pr.OK {
			allAlive++
		}
	}
	groups = append(groups, proxyGroupItem{
		name:      "All Outbounds",
		strategy:  "all",
		leader:    s.snapshot.DefaultOutbound,
		members:   allMembers,
		alive:     allAlive,
		total:     len(allMembers),
		isVirtual: true,
	})
	return groups
}

func (s *routesScreen) lookupProbeResult(name string) (trectacore.ProbeResult, bool) {
	if s.latencies != nil {
		if pr, ok := s.latencies[name]; ok && !pr.CheckedAt.IsZero() {
			return pr, true
		}
	}
	if s.snapshot.Latencies != nil {
		if pr, ok := s.snapshot.Latencies[name]; ok && !pr.CheckedAt.IsZero() {
			return pr, true
		}
	}
	return trectacore.ProbeResult{}, false
}

func (s *routesScreen) lookupOutbound(name string) (trectacore.OutboundConfig, int) {
	for i, ob := range s.snapshot.Outbounds {
		if ob.Name == name {
			return ob, i
		}
	}
	return trectacore.OutboundConfig{}, -1
}

func (s *routesScreen) filteredGroupMembers(grp proxyGroupItem) []string {
	q := strings.ToLower(strings.TrimSpace(s.proxies.filterText))
	if q == "" {
		return grp.members
	}
	out := make([]string, 0, len(grp.members))
	for _, m := range grp.members {
		if strings.Contains(strings.ToLower(m), q) {
			out = append(out, m)
		}
	}
	return out
}

func (s *routesScreen) currentProxyGroup(groups []proxyGroupItem) (proxyGroupItem, int) {
	if len(groups) == 0 {
		return proxyGroupItem{}, -1
	}
	idx := clampInt(s.proxies.groupIdx, 0, len(groups)-1)
	s.proxies.groupIdx = idx
	return groups[idx], idx
}

func (s *routesScreen) updateProxiesView(msg tea.Msg) (window.Screen, tea.Cmd) {
	groups := s.proxyGroupsList()
	grp, _ := s.currentProxyGroup(groups)
	members := s.filteredGroupMembers(grp)
	if len(members) == 0 {
		s.proxies.cardIdx = 0
	} else {
		s.proxies.cardIdx = clampInt(s.proxies.cardIdx, 0, len(members)-1)
	}
	cols := max(1, s.proxies.cardCols)

	switch msg := msg.(type) {
	case tea.KeyMsg:
		if msg.Key.IsRelease() {
			return s, nil
		}
		if s.proxies.filterActive {
			switch msg.Key.Type {
			case input.KeyEsc, input.KeyEnter:
				s.proxies.filterActive = false
				return s, nil
			case input.KeyBackspace:
				r := []rune(s.proxies.filterText)
				if len(r) > 0 {
					s.proxies.filterText = string(r[:len(r)-1])
					s.proxies.cardIdx = 0
					s.proxies.scrollRow = 0
				}
				return s, nil
			case input.KeyRune:
				if msg.Key.HasCtrl() && (msg.Key.Rune == 'u' || msg.Key.Rune == 'U') {
					s.proxies.filterText = ""
					s.proxies.cardIdx = 0
					s.proxies.scrollRow = 0
					return s, nil
				}
				s.proxies.filterText += string(msg.Key.Rune)
				s.proxies.cardIdx = 0
				s.proxies.scrollRow = 0
				return s, nil
			}
			return s, nil
		}

		switch msg.Key.Type {
		case input.KeyTab:
			s.proxies.focusPane = (s.proxies.focusPane + 1) % 2
			return s, nil
		case input.KeyUp:
			s.moveProxyCursor(-1, -cols, len(groups), len(members), cols)
			return s, nil
		case input.KeyDown:
			s.moveProxyCursor(1, cols, len(groups), len(members), cols)
			return s, nil
		case input.KeyLeft:
			if s.proxies.focusPane == 1 {
				if s.proxies.cardIdx > 0 {
					s.proxies.cardIdx--
					s.ensureProxyCardVisible(cols)
				} else {
					s.proxies.focusPane = 0
				}
			}
			return s, nil
		case input.KeyRight:
			if s.proxies.focusPane == 0 {
				s.proxies.focusPane = 1
			} else if len(members) > 0 && s.proxies.cardIdx < len(members)-1 {
				s.proxies.cardIdx++
				s.ensureProxyCardVisible(cols)
			}
			return s, nil
		case input.KeyPgUp:
			if s.proxies.focusPane == 1 && len(members) > 0 {
				s.proxies.cardIdx = max(0, s.proxies.cardIdx-cols*3)
				s.ensureProxyCardVisible(cols)
			}
			return s, nil
		case input.KeyPgDown:
			if s.proxies.focusPane == 1 && len(members) > 0 {
				s.proxies.cardIdx = min(len(members)-1, s.proxies.cardIdx+cols*3)
				s.ensureProxyCardVisible(cols)
			}
			return s, nil
		case input.KeyEnter:
			if s.proxies.focusPane == 0 {
				if !grp.isVirtual {
					if _, obIdx := s.lookupOutbound(grp.name); obIdx >= 0 {
						ob := s.snapshot.Outbounds[obIdx]
						return s, window.ShowModal(newOutboundDetailModal(ob, ob.Name == s.snapshot.DefaultOutbound, func() window.Modal {
							return s.openOutboundOrGroupEditModal(obIdx)
						}))
					}
				}
				s.proxies.focusPane = 1
				return s, nil
			}
			if len(members) > 0 {
				memberName := members[s.proxies.cardIdx]
				if !grp.isVirtual && strings.EqualFold(grp.strategy, "select") && s.onSelectMember != nil {
					s.selectProxyMember(grp.name, memberName)
					return s, nil
				}
				if ob, obIdx := s.lookupOutbound(memberName); obIdx >= 0 {
					return s, window.ShowModal(newOutboundDetailModal(ob, ob.Name == s.snapshot.DefaultOutbound, func() window.Modal {
						return s.openOutboundOrGroupEditModal(obIdx)
					}))
				}
			}
			return s, nil
		case input.KeySpace:
			if s.proxies.focusPane == 1 && len(members) > 0 {
				memberName := members[s.proxies.cardIdx]
				if !grp.isVirtual && strings.EqualFold(grp.strategy, "select") && s.onSelectMember != nil {
					s.selectProxyMember(grp.name, memberName)
				} else {
					s.setDefaultOutboundName(memberName)
				}
			} else if !grp.isVirtual {
				s.setDefaultOutboundName(grp.name)
			}
			return s, nil
		case input.KeyDelete:
			s.deleteSelectedProxy(grp, members)
			return s, nil
		case input.KeyRune:
			switch msg.Key.Rune {
			case '/':
				s.proxies.filterActive = true
				s.proxies.focusPane = 1
				return s, nil
			case 'k':
				s.moveProxyCursor(-1, -cols, len(groups), len(members), cols)
			case 'j':
				s.moveProxyCursor(1, cols, len(groups), len(members), cols)
			case 'h':
				if s.proxies.focusPane == 1 {
					if s.proxies.cardIdx > 0 {
						s.proxies.cardIdx--
						s.ensureProxyCardVisible(cols)
					} else {
						s.proxies.focusPane = 0
					}
				}
			case 'l':
				if s.proxies.focusPane == 0 {
					s.proxies.focusPane = 1
				} else if len(members) > 0 && s.proxies.cardIdx < len(members)-1 {
					s.proxies.cardIdx++
					s.ensureProxyCardVisible(cols)
				}
			case 'i':
				if s.proxies.focusPane == 1 && len(members) > 0 {
					if ob, obIdx := s.lookupOutbound(members[s.proxies.cardIdx]); obIdx >= 0 {
						return s, window.ShowModal(newOutboundDetailModal(ob, ob.Name == s.snapshot.DefaultOutbound, func() window.Modal {
							return s.openOutboundOrGroupEditModal(obIdx)
						}))
					}
				}
			case 'e':
				if s.proxies.focusPane == 0 && !grp.isVirtual {
					if _, obIdx := s.lookupOutbound(grp.name); obIdx >= 0 {
						if m := s.openOutboundOrGroupEditModal(obIdx); m != nil {
							return s, window.ShowModal(m)
						}
					}
				} else if s.proxies.focusPane == 1 && len(members) > 0 {
					if _, obIdx := s.lookupOutbound(members[s.proxies.cardIdx]); obIdx >= 0 {
						if m := s.openOutboundOrGroupEditModal(obIdx); m != nil {
							return s, window.ShowModal(m)
						}
					}
				}
			case 'a', 'n':
				if m := s.openAddOutboundModal(); m != nil {
					return s, window.ShowModal(m)
				}
			case 'x':
				s.deleteSelectedProxy(grp, members)
			case '*':
				if s.proxies.focusPane == 1 && len(members) > 0 {
					s.setDefaultOutboundName(members[s.proxies.cardIdx])
				} else if !grp.isVirtual {
					s.setDefaultOutboundName(grp.name)
				}
			case 'b':
				if s.onBenchmark != nil {
					s.onBenchmark()
				} else if !grp.isVirtual && s.onBenchmarkGroup != nil {
					s.benchmarkGroup(grp.name)
				}
			case 'B':
				if !grp.isVirtual && s.onBenchmarkGroup != nil {
					s.benchmarkGroup(grp.name)
				} else if s.onBenchmark != nil {
					s.onBenchmark()
				}
			case 't', 'T':
				if s.onBenchmark != nil {
					s.onBenchmark()
				} else if !grp.isVirtual && s.onBenchmarkGroup != nil {
					s.benchmarkGroup(grp.name)
				}
			case '{':
				s.proxies.leftPct = clampInt(s.proxies.leftPct-4, 20, 50)
			case '}':
				s.proxies.leftPct = clampInt(s.proxies.leftPct+4, 20, 50)
			case '0':
				s.resetLayout()
			}
		}

	case tea.MouseMsg:
		if s.panes.handleMouse(msg, func(d paneDivider, x, _ int) {
			if d.id == "proxies_split" && d.container.Width > 0 {
				pct := (x - d.container.X) * 100 / d.container.Width
				s.proxies.leftPct = clampInt(pct, 20, 50)
			}
		}) {
			return s, nil
		}

		if msg.Action == input.MousePress && msg.Button == input.MouseWheelUp {
			if s.proxies.lastRightArea.Contains(msg.X, msg.Y) {
				s.proxies.scrollRow = max(0, s.proxies.scrollRow-1)
				return s, nil
			}
			if s.proxies.lastLeftArea.Contains(msg.X, msg.Y) {
				s.proxies.groupScroll = max(0, s.proxies.groupScroll-1)
				return s, nil
			}
		}
		if msg.Action == input.MousePress && msg.Button == input.MouseWheelDown {
			if s.proxies.lastRightArea.Contains(msg.X, msg.Y) {
				s.proxies.scrollRow++
				return s, nil
			}
			if s.proxies.lastLeftArea.Contains(msg.X, msg.Y) {
				s.proxies.groupScroll++
				return s, nil
			}
		}

		if msg.Action == input.MousePress && msg.Button == input.MouseLeft {
			if !s.proxies.testGroupBtn.IsEmpty() && s.proxies.testGroupBtn.Contains(msg.X, msg.Y) {
				if !grp.isVirtual && s.onBenchmarkGroup != nil {
					s.benchmarkGroup(grp.name)
				} else if s.onBenchmark != nil {
					s.onBenchmark()
				}
				return s, nil
			}
			if !s.proxies.filterBtn.IsEmpty() && s.proxies.filterBtn.Contains(msg.X, msg.Y) {
				s.proxies.filterActive = !s.proxies.filterActive
				s.proxies.focusPane = 1
				return s, nil
			}
			if !s.proxies.addGroupBtn.IsEmpty() && s.proxies.addGroupBtn.Contains(msg.X, msg.Y) {
				if m := s.openAddGroupModal(); m != nil {
					return s, window.ShowModal(m)
				}
				return s, nil
			}
			if !s.proxies.addNodeBtn.IsEmpty() && s.proxies.addNodeBtn.Contains(msg.X, msg.Y) {
				if m := s.openAddOutboundModal(); m != nil {
					return s, window.ShowModal(m)
				}
				return s, nil
			}
			for i, r := range s.proxies.groupRects {
				if r.Contains(msg.X, msg.Y) {
					s.proxies.focusPane = 0
					s.proxies.groupIdx = i
					s.proxies.cardIdx = 0
					s.proxies.scrollRow = 0
					return s, nil
				}
			}
			for i, hit := range s.proxies.cardRects {
				if hit.rect.Contains(msg.X, msg.Y) {
					s.proxies.focusPane = 1
					s.proxies.cardIdx = i
					if !grp.isVirtual && strings.EqualFold(grp.strategy, "select") && s.onSelectMember != nil {
						s.selectProxyMember(grp.name, hit.memberName)
						return s, nil
					}
					if s.proxies.cardDblClick.click(i) && hit.outboundIdx >= 0 && hit.outboundIdx < len(s.snapshot.Outbounds) {
						ob := s.snapshot.Outbounds[hit.outboundIdx]
						return s, window.ShowModal(newOutboundDetailModal(ob, ob.Name == s.snapshot.DefaultOutbound, func() window.Modal {
							return s.openOutboundOrGroupEditModal(hit.outboundIdx)
						}))
					}
					return s, nil
				}
			}
		}
	}

	return s, nil
}

func (s *routesScreen) moveProxyCursor(groupDelta, cardDelta, groupCount, memberCount, cols int) {
	if s.proxies.focusPane == 0 {
		if groupCount > 0 {
			s.proxies.groupIdx = clampInt(s.proxies.groupIdx+groupDelta, 0, groupCount-1)
			s.proxies.cardIdx = 0
			s.proxies.scrollRow = 0
		}
		return
	}
	if memberCount > 0 {
		s.proxies.cardIdx = clampInt(s.proxies.cardIdx+cardDelta, 0, memberCount-1)
		s.ensureProxyCardVisible(cols)
	}
}

func (s *routesScreen) ensureProxyCardVisible(cols int) {
	if cols <= 0 {
		cols = 1
	}
	row := s.proxies.cardIdx / cols
	if row < s.proxies.scrollRow {
		s.proxies.scrollRow = row
	}
	visRows := max(1, (s.proxies.lastRightArea.Height-4)/4)
	if row >= s.proxies.scrollRow+visRows {
		s.proxies.scrollRow = row - visRows + 1
	}
}

func (s *routesScreen) selectProxyMember(groupName, memberName string) {
	if s.onSelectMember == nil {
		return
	}
	if err := s.onSelectMember(groupName, memberName); err != nil {
		s.loadErr = err.Error()
		s.statusNote = ""
		return
	}
	s.loadErr = ""
	s.statusNote = fmt.Sprintf("Selected %s -> %s", groupName, memberName)
	if s.snapshot.GroupStatuses == nil {
		s.snapshot.GroupStatuses = make(map[string]pool.PoolStatus)
	}
	st := s.snapshot.GroupStatuses[groupName]
	st.Leader = memberName
	s.snapshot.GroupStatuses[groupName] = st
}

func (s *routesScreen) setDefaultOutboundName(name string) {
	if name == "" {
		return
	}
	next := cloneSnapshot(s.snapshot)
	next.DefaultOutbound = name
	_ = s.applyPatch(next)
}

func (s *routesScreen) deleteSelectedProxy(grp proxyGroupItem, members []string) {
	targetName := ""
	if s.proxies.focusPane == 0 {
		if grp.isVirtual {
			return
		}
		targetName = grp.name
	} else if len(members) > 0 && s.proxies.cardIdx >= 0 && s.proxies.cardIdx < len(members) {
		targetName = members[s.proxies.cardIdx]
	}
	if targetName == "" {
		return
	}
	_, idx := s.lookupOutbound(targetName)
	if idx < 0 || idx >= len(s.snapshot.Outbounds) {
		return
	}
	next := cloneSnapshot(s.snapshot)
	next.Outbounds = append(next.Outbounds[:idx], next.Outbounds[idx+1:]...)
	_ = s.applyPatch(next)
}

func (s *routesScreen) drawProxiesView(buf *buffer.Buffer, area buffer.Rect) {
	if buf == nil || area.IsEmpty() {
		return
	}
	leftPct := clampInt(s.proxies.leftPct, 20, 50)
	cols := layout.SplitHorizontal(area, layout.Percent(leftPct), layout.Flex(1))
	leftArea := cols[0]
	rightArea := cols[1]

	div := paneDivider{
		id:          "proxies_split",
		orientation: dividerVertical,
		rect:        buffer.NewRect(rightArea.X, area.Y, 1, area.Height),
		container:   area,
	}
	s.panes.addDivider(div)

	groups := s.proxyGroupsList()
	grp, grpIdx := s.currentProxyGroup(groups)

	// Left Pane: Proxy Groups
	leftBorder := cell.ColorHex("#7D56F4")
	if s.proxies.focusPane == 0 {
		leftBorder = cell.ColorHex("#00FFAA")
	}
	style.NewStyle().Border(style.BorderRounded).BorderForeground(leftBorder).Draw(buf, leftArea, "")
	drawBorderTitle(buf, leftArea, " Proxy Groups ", leftBorder)
	leftInner := leftArea.Inset(1, 1)
	s.proxies.lastLeftArea = leftInner
	s.proxies.groupRects = s.proxies.groupRects[:0]

	if !leftInner.IsEmpty() {
		itemH := 2
		maxVisible := max(1, leftInner.Height/itemH)
		if grpIdx < s.proxies.groupScroll {
			s.proxies.groupScroll = grpIdx
		}
		if grpIdx >= s.proxies.groupScroll+maxVisible {
			s.proxies.groupScroll = grpIdx - maxVisible + 1
		}
		s.proxies.groupScroll = clampInt(s.proxies.groupScroll, 0, max(0, len(groups)-maxVisible))

		y := leftInner.Y
		for i := s.proxies.groupScroll; i < len(groups) && y+1 <= leftInner.Bottom(); i++ {
			g := groups[i]
			selected := i == grpIdx
			rowRect := buffer.NewRect(leftInner.X, y, leftInner.Width, min(itemH, leftInner.Bottom()-y))
			s.proxies.groupRects = append(s.proxies.groupRects, rowRect)

			bg := cell.DefaultColor()
			prefix := "  "
			nameFg := cell.ColorHex("#D0D0E0")
			if selected {
				bg = cell.Color256(236)
				prefix = "> "
				nameFg = cell.ColorHex("#00FFAA")
				for ry := rowRect.Y; ry < rowRect.Bottom(); ry++ {
					buf.SetString(rowRect.X, ry, strings.Repeat(" ", rowRect.Width), nameFg, bg, cell.AttrNone)
				}
			}

			stratBadge := "[" + g.strategy + "]"
			line1 := prefix + g.name + " " + stratBadge
			drawClippedLine(buf, leftInner.X, y, leftInner.Width, line1, nameFg, bg, cell.AttrBold)

			if y+1 < leftInner.Bottom() {
				leaderDisp := emptyDash(g.leader)
				pingTxt, pingCol := s.pingBadge(g.leader)
				if g.isVirtual {
					pingTxt = fmt.Sprintf("%d/%d", g.alive, g.total)
					pingCol = cell.ColorHex("#00D2FF")
				}
				metaLeft := fmt.Sprintf("  %s (%d/%d)", leaderDisp, g.alive, g.total)
				pingW := len([]rune(pingTxt))
				availLeft := max(1, leftInner.Width-pingW-1)
				drawClippedLine(buf, leftInner.X, y+1, availLeft, metaLeft, cell.ColorHex("#8892B0"), bg, cell.AttrNone)
				if leftInner.Width > pingW+1 {
					buf.SetString(leftInner.Right()-pingW-1, y+1, pingTxt, pingCol, bg, cell.AttrBold)
				}
			}
			y += itemH
		}
	}

	// Right Pane: Group Header + Responsive Node Cards Grid
	rightBorder := cell.ColorHex("#7D56F4")
	if s.proxies.focusPane == 1 {
		rightBorder = cell.ColorHex("#00FFAA")
	}
	style.NewStyle().Border(style.BorderRounded).BorderForeground(rightBorder).Draw(buf, rightArea, "")
	title := fmt.Sprintf(" %s [%s] ", grp.name, grp.strategy)
	if grp.isVirtual {
		title = " All Outbounds (* = default) "
	}
	drawBorderTitle(buf, rightArea, title, rightBorder)
	rightInner := rightArea.Inset(1, 1)
	s.proxies.lastRightArea = rightInner
	s.proxies.testGroupBtn = buffer.Rect{}
	s.proxies.filterBtn = buffer.Rect{}
	s.proxies.addGroupBtn = buffer.Rect{}
	s.proxies.addNodeBtn = buffer.Rect{}
	s.proxies.cardRects = s.proxies.cardRects[:0]

	if !rightInner.IsEmpty() {
		// Header line 1: action buttons
		hx := rightInner.X
		hy := rightInner.Y
		infoTxt := fmt.Sprintf("%d/%d alive", grp.alive, grp.total)
		if grp.leader != "" {
			infoTxt = fmt.Sprintf("active:%s | %s", grp.leader, infoTxt)
		}
		drawClippedLine(buf, hx, hy, max(1, rightInner.Width/2), infoTxt, cell.ColorHex("#8892B0"), cell.DefaultColor(), cell.AttrNone)

		btns := []struct {
			label string
			fg    cell.Color
			bg    cell.Color
			dst   *buffer.Rect
		}{
			{" [Test Group (B)] ", cell.Color256(16), cell.ColorHex("#00D2FF"), &s.proxies.testGroupBtn},
			{" [+Group (G)] ", cell.ColorHex("#00FFAA"), cell.Color256(236), &s.proxies.addGroupBtn},
			{" [+Node (a)] ", cell.ColorHex("#FFB86C"), cell.Color256(236), &s.proxies.addNodeBtn},
		}
		bx := rightInner.Right()
		for i := len(btns) - 1; i >= 0; i-- {
			w := len([]rune(btns[i].label))
			if bx-w-1 > rightInner.X+12 {
				bx -= w + 1
				buf.SetString(bx, hy, btns[i].label, btns[i].fg, btns[i].bg, cell.AttrBold)
				*btns[i].dst = buffer.NewRect(bx, hy, w, 1)
			}
		}

		// Header line 2: Filter box
		if rightInner.Height > 1 {
			fy := hy + 1
			filterPrompt := "[/ Filter]"
			if s.proxies.filterActive {
				filterPrompt = fmt.Sprintf("[/ Filter: %s_ ] (Esc/Enter)", s.proxies.filterText)
			} else if s.proxies.filterText != "" {
				filterPrompt = fmt.Sprintf("[/ Filter: %s] (click or /)", s.proxies.filterText)
			}
			fCol := cell.ColorHex("#8892B0")
			fBg := cell.Color256(236)
			if s.proxies.filterActive {
				fCol = cell.ColorHex("#00FFAA")
			}
			fw := min(rightInner.Width, len([]rune(filterPrompt))+2)
			drawClippedLine(buf, rightInner.X, fy, fw, " "+filterPrompt+" ", fCol, fBg, cell.AttrBold)
			s.proxies.filterBtn = buffer.NewRect(rightInner.X, fy, fw, 1)
		}

		// Node Cards Grid
		gridArea := buffer.NewRect(rightInner.X, rightInner.Y+2, rightInner.Width, max(0, rightInner.Height-2))
		if !gridArea.IsEmpty() {
			members := s.filteredGroupMembers(grp)
			if len(members) == 0 {
				drawClippedLine(buf, gridArea.X+1, gridArea.Y+1, max(1, gridArea.Width-2),
					"No matching nodes. Press [a] to add an outbound or clear filter.", cell.ColorHex("#8892B0"), cell.DefaultColor(), cell.AttrNone)
			} else {
				cardCols := 1
				if gridArea.Width >= 78 {
					cardCols = 3
				} else if gridArea.Width >= 44 {
					cardCols = 2
				}
				s.proxies.cardCols = cardCols
				s.proxies.cardIdx = clampInt(s.proxies.cardIdx, 0, len(members)-1)

				cardH := 4
				gapX := 1
				cardW := (gridArea.Width - (cardCols-1)*gapX) / cardCols
				if cardW < 18 {
					cardCols = 1
					s.proxies.cardCols = 1
					cardW = gridArea.Width
				}
				totalRows := (len(members) + cardCols - 1) / cardCols
				visRows := max(1, gridArea.Height/cardH)
				s.proxies.scrollRow = clampInt(s.proxies.scrollRow, 0, max(0, totalRows-visRows))

				// Pre-size cardRects to match member indices for hit-testing
				s.proxies.cardRects = make([]proxyCardHit, len(members))
				for idx, memberName := range members {
					rIdx := idx / cardCols
					cIdx := idx % cardCols
					if rIdx < s.proxies.scrollRow {
						continue
					}
					cy := gridArea.Y + (rIdx-s.proxies.scrollRow)*cardH
					if cy+cardH > gridArea.Bottom() {
						continue
					}
					cx := gridArea.X + cIdx*(cardW+gapX)
					cardRect := buffer.NewRect(cx, cy, cardW, cardH)

					ob, obIdx := s.lookupOutbound(memberName)
					isPool := strings.EqualFold(ob.Type, "pool") || ob.Pool != nil
					s.proxies.cardRects[idx] = proxyCardHit{
						rect:        cardRect,
						memberName:  memberName,
						outboundIdx: obIdx,
						isPool:      isPool,
					}

					isFocused := s.proxies.focusPane == 1 && idx == s.proxies.cardIdx
					isLeader := memberName == grp.leader || (grp.isVirtual && memberName == s.snapshot.DefaultOutbound)
					isDef := memberName == s.snapshot.DefaultOutbound

					cardBorder := cell.ColorHex("#4A4B68")
					if isLeader {
						cardBorder = cell.ColorHex("#00D2FF")
					}
					if isFocused {
						cardBorder = cell.ColorHex("#00FFAA")
					}
					style.NewStyle().Border(style.BorderRounded).BorderForeground(cardBorder).Draw(buf, cardRect, "")

					inner := cardRect.Inset(1, 1)
					if inner.IsEmpty() {
						continue
					}
					marker := "[ ] "
					titleFg := cell.ColorHex("#D0D0E0")
					if isLeader {
						marker = "[*] "
						titleFg = cell.ColorHex("#00D2FF")
					}
					if isFocused {
						titleFg = cell.ColorHex("#00FFAA")
					}
					nameLabel := marker + memberName
					if isDef {
						nameLabel += "*"
					}
					drawClippedLine(buf, inner.X, inner.Y, inner.Width, nameLabel, titleFg, cell.DefaultColor(), cell.AttrBold)

					if inner.Height > 1 {
						proto := strings.ToUpper(emptyDash(ob.Type))
						protoCol := outboundTypeColor(ob.Type)
						pingTxt, pingCol := s.pingBadge(memberName)
						pingW := len([]rune(pingTxt))
						drawClippedLine(buf, inner.X, inner.Y+1, max(1, inner.Width-pingW-1), proto, protoCol, cell.DefaultColor(), cell.AttrNone)
						if inner.Width > pingW {
							buf.SetString(inner.Right()-pingW, inner.Y+1, pingTxt, pingCol, cell.DefaultColor(), cell.AttrBold)
						}
					}
				}
			}
		}
	}

	if s.panes.isDragging("proxies_split") {
		drawDividerHighlight(buf, div)
	}
}
