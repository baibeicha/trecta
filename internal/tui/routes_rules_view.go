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
)

const defaultRulesLeftPct = 55

type profilePillHit struct {
	name string
	rect buffer.Rect
}

type ruleGroupHit struct {
	groupIdx     int
	checkRect    buffer.Rect
	outboundRect buffer.Rect
	rowRect      buffer.Rect
}

type customRouteHit struct {
	routeIdx int
	rowRect  buffer.Rect
}

type rulesViewState struct {
	leftPct         int
	focusPane       int // 0: groups+routes list, 1: rules inspector
	selectedIdx     int // [0..len(RouteGroups)-1] then custom routes
	listScroll      int
	inspectorScroll int

	lastLeftArea    buffer.Rect
	lastRightArea   buffer.Rect
	profilePills    []profilePillHit
	explainBtn      buffer.Rect
	ruleGroupHits   []ruleGroupHit
	customRouteHits []customRouteHit
	listDblClick    doubleClickTracker
}

func newRulesViewState() rulesViewState {
	return rulesViewState{
		leftPct:      defaultRulesLeftPct,
		listDblClick: newDoubleClickTracker(),
	}
}

func (s *routesScreen) rulesTotalItems() int {
	return len(s.snapshot.RouteGroups) + len(s.snapshot.Routes)
}

func (s *routesScreen) selectedRuleGroupIndex() (int, bool) {
	if s.rules.selectedIdx >= 0 && s.rules.selectedIdx < len(s.snapshot.RouteGroups) {
		return s.rules.selectedIdx, true
	}
	return -1, false
}

func (s *routesScreen) selectedCustomRouteIndex() (int, bool) {
	idx := s.rules.selectedIdx - len(s.snapshot.RouteGroups)
	if idx >= 0 && idx < len(s.snapshot.Routes) {
		return idx, true
	}
	return -1, false
}

func (s *routesScreen) updateRulesView(msg tea.Msg) (window.Screen, tea.Cmd) {
	total := s.rulesTotalItems()
	if total == 0 {
		s.rules.selectedIdx = 0
	} else {
		s.rules.selectedIdx = clampInt(s.rules.selectedIdx, 0, total-1)
	}

	switch msg := msg.(type) {
	case tea.KeyMsg:
		if msg.Key.IsRelease() {
			return s, nil
		}
		switch msg.Key.Type {
		case input.KeyTab:
			s.rules.focusPane = (s.rules.focusPane + 1) % 2
			return s, nil
		case input.KeyUp:
			if msg.Key.HasShift() {
				s.moveSelectedCustomRoute(-1)
			} else if s.rules.focusPane == 1 {
				s.rules.inspectorScroll = max(0, s.rules.inspectorScroll-1)
			} else if total > 0 {
				s.rules.selectedIdx = max(0, s.rules.selectedIdx-1)
				s.rules.inspectorScroll = 0
			}
			return s, nil
		case input.KeyDown:
			if msg.Key.HasShift() {
				s.moveSelectedCustomRoute(1)
			} else if s.rules.focusPane == 1 {
				s.rules.inspectorScroll++
			} else if total > 0 {
				s.rules.selectedIdx = min(total-1, s.rules.selectedIdx+1)
				s.rules.inspectorScroll = 0
			}
			return s, nil
		case input.KeyPgUp:
			if s.rules.focusPane == 1 {
				s.rules.inspectorScroll = max(0, s.rules.inspectorScroll-8)
			} else if total > 0 {
				s.rules.selectedIdx = max(0, s.rules.selectedIdx-8)
				s.rules.inspectorScroll = 0
			}
			return s, nil
		case input.KeyPgDown:
			if s.rules.focusPane == 1 {
				s.rules.inspectorScroll += 8
			} else if total > 0 {
				s.rules.selectedIdx = min(total-1, s.rules.selectedIdx+8)
				s.rules.inspectorScroll = 0
			}
			return s, nil
		case input.KeySpace:
			if gIdx, ok := s.selectedRuleGroupIndex(); ok {
				s.toggleRuleGroupEnabled(gIdx)
			}
			return s, nil
		case input.KeyEnter:
			if rIdx, ok := s.selectedCustomRouteIndex(); ok {
				r := s.snapshot.Routes[rIdx]
				return s, window.ShowModal(newRouteDetailModal(rIdx, r, func() window.Modal {
					return newRouteEditModalWithApps(false, r, collectOutboundChoices(s.snapshot), s.appPickerFn, func(updated trectacore.RouteConfig) error {
						next := cloneSnapshot(s.snapshot)
						next.Routes[rIdx] = updated
						return s.applyPatch(next)
					})
				}))
			}
			return s, nil
		case input.KeyDelete:
			s.deleteSelectedCustomRoute()
			return s, nil
		case input.KeyRune:
			switch msg.Key.Rune {
			case 'k':
				if s.rules.focusPane == 1 {
					s.rules.inspectorScroll = max(0, s.rules.inspectorScroll-1)
				} else if total > 0 {
					s.rules.selectedIdx = max(0, s.rules.selectedIdx-1)
					s.rules.inspectorScroll = 0
				}
			case 'j':
				if s.rules.focusPane == 1 {
					s.rules.inspectorScroll++
				} else if total > 0 {
					s.rules.selectedIdx = min(total-1, s.rules.selectedIdx+1)
					s.rules.inspectorScroll = 0
				}
			case 'K':
				s.moveSelectedCustomRoute(-1)
			case 'J':
				s.moveSelectedCustomRoute(1)
			case 'o':
				if gIdx, ok := s.selectedRuleGroupIndex(); ok {
					s.cycleRuleGroupOutbound(gIdx)
				}
			case '[':
				s.stepRuleProfile(-1)
			case ']':
				s.stepRuleProfile(1)
			case 'n', 'a':
				if m := s.openAddRuleModal(); m != nil {
					return s, window.ShowModal(m)
				}
			case 'e':
				if rIdx, ok := s.selectedCustomRouteIndex(); ok {
					r := s.snapshot.Routes[rIdx]
					m := newRouteEditModalWithApps(false, r, collectOutboundChoices(s.snapshot), s.appPickerFn, func(updated trectacore.RouteConfig) error {
						next := cloneSnapshot(s.snapshot)
						next.Routes[rIdx] = updated
						return s.applyPatch(next)
					})
					return s, window.ShowModal(m)
				}
			case 'x':
				s.deleteSelectedCustomRoute()
			case '{':
				s.rules.leftPct = clampInt(s.rules.leftPct-4, 35, 75)
			case '}':
				s.rules.leftPct = clampInt(s.rules.leftPct+4, 35, 75)
			case '0':
				s.resetLayout()
			}
		}

	case tea.MouseMsg:
		if s.panes.handleMouse(msg, func(d paneDivider, x, _ int) {
			if d.id == "rules_split" && d.container.Width > 0 {
				pct := (x - d.container.X) * 100 / d.container.Width
				s.rules.leftPct = clampInt(pct, 35, 75)
			}
		}) {
			return s, nil
		}

		if msg.Action == input.MousePress && msg.Button == input.MouseWheelUp {
			if s.rules.lastRightArea.Contains(msg.X, msg.Y) {
				s.rules.inspectorScroll = max(0, s.rules.inspectorScroll-1)
				return s, nil
			}
			if s.rules.lastLeftArea.Contains(msg.X, msg.Y) {
				s.rules.listScroll = max(0, s.rules.listScroll-1)
				return s, nil
			}
		}
		if msg.Action == input.MousePress && msg.Button == input.MouseWheelDown {
			if s.rules.lastRightArea.Contains(msg.X, msg.Y) {
				s.rules.inspectorScroll++
				return s, nil
			}
			if s.rules.lastLeftArea.Contains(msg.X, msg.Y) {
				s.rules.listScroll++
				return s, nil
			}
		}

		if msg.Action == input.MousePress && msg.Button == input.MouseLeft {
			if !s.rules.explainBtn.IsEmpty() && s.rules.explainBtn.Contains(msg.X, msg.Y) {
				if m := s.openExplainRouteModal(); m != nil {
					return s, window.ShowModal(m)
				}
				return s, nil
			}
			for _, pill := range s.rules.profilePills {
				if pill.rect.Contains(msg.X, msg.Y) {
					s.activateRuleProfile(pill.name)
					return s, nil
				}
			}
			for _, hit := range s.rules.ruleGroupHits {
				if hit.checkRect.Contains(msg.X, msg.Y) {
					s.rules.focusPane = 0
					s.rules.selectedIdx = hit.groupIdx
					s.toggleRuleGroupEnabled(hit.groupIdx)
					return s, nil
				}
				if hit.outboundRect.Contains(msg.X, msg.Y) {
					s.rules.focusPane = 0
					s.rules.selectedIdx = hit.groupIdx
					s.cycleRuleGroupOutbound(hit.groupIdx)
					return s, nil
				}
				if hit.rowRect.Contains(msg.X, msg.Y) {
					s.rules.focusPane = 0
					s.rules.selectedIdx = hit.groupIdx
					s.rules.inspectorScroll = 0
					return s, nil
				}
			}
			for _, hit := range s.rules.customRouteHits {
				if hit.rowRect.Contains(msg.X, msg.Y) {
					s.rules.focusPane = 0
					s.rules.selectedIdx = len(s.snapshot.RouteGroups) + hit.routeIdx
					s.rules.inspectorScroll = 0
					if s.rules.listDblClick.click(s.rules.selectedIdx) {
						r := s.snapshot.Routes[hit.routeIdx]
						return s, window.ShowModal(newRouteDetailModal(hit.routeIdx, r, func() window.Modal {
							return newRouteEditModalWithApps(false, r, collectOutboundChoices(s.snapshot), s.appPickerFn, func(updated trectacore.RouteConfig) error {
								next := cloneSnapshot(s.snapshot)
								next.Routes[hit.routeIdx] = updated
								return s.applyPatch(next)
							})
						}))
					}
					return s, nil
				}
			}
		}
	}

	return s, nil
}

func (s *routesScreen) toggleRuleGroupEnabled(idx int) {
	if idx < 0 || idx >= len(s.snapshot.RouteGroups) {
		return
	}
	g := s.snapshot.RouteGroups[idx]
	nextEnabled := !g.Enabled
	if s.onToggleRuleGroup != nil {
		if err := s.onToggleRuleGroup(g.Name, nextEnabled, g.Outbound); err != nil {
			s.loadErr = err.Error()
			s.statusNote = ""
			return
		}
	}
	s.loadErr = ""
	s.snapshot.RouteGroups[idx].Enabled = nextEnabled
	s.statusNote = fmt.Sprintf("RuleGroup %s enabled=%v", g.Name, nextEnabled)
	s.syncDiagram()
}

func (s *routesScreen) cycleRuleGroupOutbound(idx int) {
	if idx < 0 || idx >= len(s.snapshot.RouteGroups) {
		return
	}
	g := s.snapshot.RouteGroups[idx]
	choices := collectOutboundChoices(s.snapshot)
	if len(choices) == 0 {
		return
	}
	nextOb := choices[0]
	for i, c := range choices {
		if c == g.Outbound {
			nextOb = choices[(i+1)%len(choices)]
			break
		}
	}
	if s.onToggleRuleGroup != nil {
		if err := s.onToggleRuleGroup(g.Name, g.Enabled, nextOb); err != nil {
			s.loadErr = err.Error()
			s.statusNote = ""
			return
		}
	}
	s.loadErr = ""
	s.snapshot.RouteGroups[idx].Outbound = nextOb
	s.statusNote = fmt.Sprintf("RuleGroup %s -> %s", g.Name, nextOb)
	s.syncDiagram()
}

func (s *routesScreen) stepRuleProfile(delta int) {
	if len(s.snapshot.RuleProfiles) == 0 {
		return
	}
	cur := 0
	for i, p := range s.snapshot.RuleProfiles {
		if p.Name == s.snapshot.ActiveRuleProfile {
			cur = i
			break
		}
	}
	next := (cur + delta + len(s.snapshot.RuleProfiles)) % len(s.snapshot.RuleProfiles)
	s.activateRuleProfile(s.snapshot.RuleProfiles[next].Name)
}

func (s *routesScreen) activateRuleProfile(name string) {
	if name == "" {
		return
	}
	if s.onActivateRuleProfile != nil {
		if err := s.onActivateRuleProfile(name); err != nil {
			s.loadErr = err.Error()
			s.statusNote = ""
			return
		}
	}
	s.loadErr = ""
	s.snapshot.ActiveRuleProfile = name
	s.statusNote = fmt.Sprintf("Profile %s activated", name)
	s.syncDiagram()
}

func (s *routesScreen) moveSelectedCustomRoute(delta int) {
	rIdx, ok := s.selectedCustomRouteIndex()
	if !ok {
		return
	}
	target := rIdx + delta
	if target < 0 || target >= len(s.snapshot.Routes) {
		return
	}
	next := cloneSnapshot(s.snapshot)
	next.Routes[rIdx], next.Routes[target] = next.Routes[target], next.Routes[rIdx]
	if err := s.applyPatch(next); err == nil {
		s.rules.selectedIdx = len(s.snapshot.RouteGroups) + target
	}
}

func (s *routesScreen) deleteSelectedCustomRoute() {
	rIdx, ok := s.selectedCustomRouteIndex()
	if !ok {
		return
	}
	next := cloneSnapshot(s.snapshot)
	next.Routes = append(next.Routes[:rIdx], next.Routes[rIdx+1:]...)
	_ = s.applyPatch(next)
}

func (s *routesScreen) drawRulesView(buf *buffer.Buffer, area buffer.Rect) {
	if buf == nil || area.IsEmpty() {
		return
	}
	rows := layout.SplitVertical(area, layout.Fixed(3), layout.Flex(1))
	profileArea := rows[0]
	bodyArea := rows[1]

	// Top Profile Bar
	style.NewStyle().Border(style.BorderRounded).BorderForeground(cell.ColorHex("#4A4B68")).Draw(buf, profileArea, "")
	drawBorderTitle(buf, profileArea, " Rule Profiles ([ / ] or click) ", cell.ColorHex("#00D2FF"))
	pInner := profileArea.Inset(1, 1)
	s.rules.profilePills = s.rules.profilePills[:0]
	s.rules.explainBtn = buffer.Rect{}
	if !pInner.IsEmpty() {
		btnLbl := " [E] What-If "
		btnW := len([]rune(btnLbl))
		if pInner.Width > btnW+4 {
			bx := pInner.Right() - btnW
			buf.SetString(bx, pInner.Y, btnLbl, cell.ColorHex("#BD93F9"), cell.Color256(236), cell.AttrBold)
			s.rules.explainBtn = buffer.NewRect(bx, pInner.Y, btnW, 1)
		}

		x := pInner.X
		maxRight := pInner.Right() - btnW - 2
		if len(s.snapshot.RuleProfiles) == 0 {
			drawClippedLine(buf, x, pInner.Y, max(1, maxRight-x), "No rule profiles configured", cell.ColorHex("#8892B0"), cell.DefaultColor(), cell.AttrNone)
		} else {
			for _, prof := range s.snapshot.RuleProfiles {
				active := prof.Name == s.snapshot.ActiveRuleProfile
				prefix := "[ ] "
				fg := cell.ColorHex("#D0D0E0")
				bg := cell.Color256(236)
				if active {
					prefix = "[*] "
					fg = cell.Color256(16)
					bg = cell.ColorHex("#00FFAA")
				}
				lbl := " " + prefix + prof.Name + " "
				w := len([]rune(lbl))
				if x+w > maxRight {
					break
				}
				buf.SetString(x, pInner.Y, lbl, fg, bg, cell.AttrBold)
				s.rules.profilePills = append(s.rules.profilePills, profilePillHit{
					name: prof.Name,
					rect: buffer.NewRect(x, pInner.Y, w, 1),
				})
				x += w + 1
			}
		}
	}

	// Body: Left (Rule Groups + Custom Single Routes) | Right (Rules Inspector)
	leftPct := clampInt(s.rules.leftPct, 35, 75)
	cols := layout.SplitHorizontal(bodyArea, layout.Percent(leftPct), layout.Flex(1))
	leftArea := cols[0]
	rightArea := cols[1]

	div := paneDivider{
		id:          "rules_split",
		orientation: dividerVertical,
		rect:        buffer.NewRect(rightArea.X, bodyArea.Y, 1, bodyArea.Height),
		container:   bodyArea,
	}
	s.panes.addDivider(div)

	// Left Pane
	leftBorder := cell.ColorHex("#7D56F4")
	if s.rules.focusPane == 0 {
		leftBorder = cell.ColorHex("#00FFAA")
	}
	style.NewStyle().Border(style.BorderRounded).BorderForeground(leftBorder).Draw(buf, leftArea, "")
	drawBorderTitle(buf, leftArea, " Rule Groups & Custom Routes ", leftBorder)
	leftInner := leftArea.Inset(1, 1)
	s.rules.lastLeftArea = leftInner
	s.rules.ruleGroupHits = s.rules.ruleGroupHits[:0]
	s.rules.customRouteHits = s.rules.customRouteHits[:0]

	if !leftInner.IsEmpty() {
		type listRow struct {
			kind     int // 0: group, 1: separator, 2: route, 3: empty hint
			itemIdx  int
			groupIdx int
			routeIdx int
		}
		var rowsList []listRow
		for gi := range s.snapshot.RouteGroups {
			rowsList = append(rowsList, listRow{kind: 0, itemIdx: gi, groupIdx: gi})
		}
		rowsList = append(rowsList, listRow{kind: 1})
		if len(s.snapshot.Routes) == 0 {
			rowsList = append(rowsList, listRow{kind: 3})
		} else {
			for ri := range s.snapshot.Routes {
				rowsList = append(rowsList, listRow{kind: 2, itemIdx: len(s.snapshot.RouteGroups) + ri, routeIdx: ri})
			}
		}

		// Keep selected item visible
		selRowPos := 0
		for pos, lr := range rowsList {
			if (lr.kind == 0 || lr.kind == 2) && lr.itemIdx == s.rules.selectedIdx {
				selRowPos = pos
				break
			}
		}
		if selRowPos < s.rules.listScroll {
			s.rules.listScroll = selRowPos
		}
		if selRowPos >= s.rules.listScroll+leftInner.Height {
			s.rules.listScroll = selRowPos - leftInner.Height + 1
		}
		s.rules.listScroll = clampInt(s.rules.listScroll, 0, max(0, len(rowsList)-leftInner.Height))

		y := leftInner.Y
		for pos := s.rules.listScroll; pos < len(rowsList) && y < leftInner.Bottom(); pos++ {
			lr := rowsList[pos]
			switch lr.kind {
			case 0:
				g := s.snapshot.RouteGroups[lr.groupIdx]
				selected := lr.itemIdx == s.rules.selectedIdx
				bg := cell.DefaultColor()
				if selected {
					bg = cell.Color256(236)
					buf.SetString(leftInner.X, y, strings.Repeat(" ", leftInner.Width), cell.ColorHex("#00FFAA"), bg, cell.AttrNone)
				}
				prefix := "  "
				if selected {
					prefix = "> "
				}
				chk := "[ ] "
				chkCol := cell.ColorHex("#8892B0")
				if g.Enabled {
					chk = "[x] "
					chkCol = cell.ColorHex("#00FF88")
				}
				buf.SetString(leftInner.X, y, prefix, cell.ColorHex("#00FFAA"), bg, cell.AttrBold)
				chkX := leftInner.X + 2
				buf.SetString(chkX, y, chk, chkCol, bg, cell.AttrBold)
				checkRect := buffer.NewRect(chkX, y, 3, 1)

				obLabel := fmt.Sprintf(" -> %s ", emptyDash(g.Outbound))
				obW := len([]rune(obLabel))
				obX := leftInner.Right() - obW
				obRect := buffer.Rect{}
				if obX > chkX+10 {
					obCol := cell.ColorHex("#00D2FF")
					if g.Outbound == "block" {
						obCol = cell.ColorHex("#FF5555")
					} else if g.Outbound == "direct" {
						obCol = cell.ColorHex("#00FF88")
					}
					buf.SetString(obX, y, obLabel, obCol, cell.Color256(237), cell.AttrBold)
					obRect = buffer.NewRect(obX, y, obW, 1)
				}

				nameStr := fmt.Sprintf("%s (%d)", g.Name, len(g.Routes))
				nameFg := cell.ColorHex("#D0D0E0")
				if !g.Enabled {
					nameFg = cell.ColorHex("#8892B0")
				} else if selected {
					nameFg = cell.ColorHex("#00FFAA")
				}
				nameX := chkX + 4
				nameMaxW := max(1, obX-nameX-1)
				if obRect.IsEmpty() {
					nameMaxW = max(1, leftInner.Right()-nameX)
				}
				drawClippedLine(buf, nameX, y, nameMaxW, nameStr, nameFg, bg, cell.AttrBold)

				s.rules.ruleGroupHits = append(s.rules.ruleGroupHits, ruleGroupHit{
					groupIdx:     lr.groupIdx,
					checkRect:    checkRect,
					outboundRect: obRect,
					rowRect:      buffer.NewRect(leftInner.X, y, leftInner.Width, 1),
				})

			case 1:
				sep := "--- Custom Single Routes ---"
				drawClippedLine(buf, leftInner.X, y, leftInner.Width, sep, cell.ColorHex("#6272A4"), cell.DefaultColor(), cell.AttrBold)

			case 2:
				r := s.snapshot.Routes[lr.routeIdx]
				selected := lr.itemIdx == s.rules.selectedIdx
				bg := cell.DefaultColor()
				fg := cell.ColorHex("#D0D0E0")
				prefix := "  "
				if selected {
					bg = cell.Color256(236)
					fg = cell.ColorHex("#00FFAA")
					prefix = "> "
					buf.SetString(leftInner.X, y, strings.Repeat(" ", leftInner.Width), fg, bg, cell.AttrNone)
				}
				matchSummary := summarizeRouteMatch(r.Match)
				line := fmt.Sprintf("%s#%d %s -> %s", prefix, lr.routeIdx+1, matchSummary, emptyDash(r.Outbound))
				drawClippedLine(buf, leftInner.X, y, leftInner.Width, line, fg, bg, cell.AttrNone)
				s.rules.customRouteHits = append(s.rules.customRouteHits, customRouteHit{
					routeIdx: lr.routeIdx,
					rowRect:  buffer.NewRect(leftInner.X, y, leftInner.Width, 1),
				})

			case 3:
				drawClippedLine(buf, leftInner.X+2, y, max(1, leftInner.Width-2), "(no custom single routes - press [n] to add)", cell.ColorHex("#8892B0"), cell.DefaultColor(), cell.AttrNone)
			}
			y++
		}
	}

	// Right Pane: Rules Inspector
	rightBorder := cell.ColorHex("#7D56F4")
	if s.rules.focusPane == 1 {
		rightBorder = cell.ColorHex("#00FFAA")
	}
	style.NewStyle().Border(style.BorderRounded).BorderForeground(rightBorder).Draw(buf, rightArea, "")
	drawBorderTitle(buf, rightArea, " Rules Inspector ", rightBorder)
	rightInner := rightArea.Inset(1, 1)
	s.rules.lastRightArea = rightInner

	if !rightInner.IsEmpty() {
		lines := s.buildInspectorLines()
		s.rules.inspectorScroll = clampInt(s.rules.inspectorScroll, 0, max(0, len(lines)-rightInner.Height))
		y := rightInner.Y
		for i := s.rules.inspectorScroll; i < len(lines) && y < rightInner.Bottom(); i++ {
			drawClippedLine(buf, rightInner.X, y, rightInner.Width, lines[i].text, lines[i].fg, cell.DefaultColor(), lines[i].mod)
			y++
		}
	}

	if s.panes.isDragging("rules_split") {
		drawDividerHighlight(buf, div)
	}
}

type inspectorLine struct {
	text string
	fg   cell.Color
	mod  cell.Modifier
}

func (s *routesScreen) buildInspectorLines() []inspectorLine {
	if gIdx, ok := s.selectedRuleGroupIndex(); ok {
		g := s.snapshot.RouteGroups[gIdx]
		state := "DISABLED"
		stateCol := cell.ColorHex("#FFB86C")
		if g.Enabled {
			state = "ENABLED"
			stateCol = cell.ColorHex("#00FF88")
		}
		out := []inspectorLine{
			{text: fmt.Sprintf("Group: %s [%s]", g.Name, state), fg: stateCol, mod: cell.AttrBold},
			{text: fmt.Sprintf("Default Outbound: -> %s", emptyDash(g.Outbound)), fg: cell.ColorHex("#00D2FF"), mod: cell.AttrBold},
		}
		if g.Description != "" {
			out = append(out, inspectorLine{text: g.Description, fg: cell.ColorHex("#8892B0")})
		}
		out = append(out, inspectorLine{text: "Keys: Space=Toggle | o=Cycle Outbound | [/]=Profile", fg: cell.ColorHex("#6272A4")})
		out = append(out, inspectorLine{text: "--- Rules (" + fmt.Sprintf("%d", len(g.Routes)) + ") ---", fg: cell.ColorHex("#BD93F9"), mod: cell.AttrBold})
		if len(g.Routes) == 0 {
			out = append(out, inspectorLine{text: "(empty group)", fg: cell.ColorHex("#8892B0")})
			return out
		}
		for i, r := range g.Routes {
			ob := r.Outbound
			if strings.TrimSpace(ob) == "" {
				ob = g.Outbound + " (inherited)"
			}
			out = append(out, inspectorLine{
				text: fmt.Sprintf("#%d %s -> %s", i+1, summarizeRouteMatch(r.Match), ob),
				fg:   cell.ColorHex("#D0D0E0"),
			})
		}
		return out
	}

	if rIdx, ok := s.selectedCustomRouteIndex(); ok {
		r := s.snapshot.Routes[rIdx]
		out := []inspectorLine{
			{text: fmt.Sprintf("Custom Rule #%d -> %s", rIdx+1, emptyDash(r.Outbound)), fg: cell.ColorHex("#00FFAA"), mod: cell.AttrBold},
			{text: "Keys: Enter=Detail | e=Edit | n=Add | J/K=Move | x=Del", fg: cell.ColorHex("#6272A4")},
			{text: "--- Match Criteria ---", fg: cell.ColorHex("#BD93F9"), mod: cell.AttrBold},
		}
		if len(r.Match.ExactDomains) > 0 {
			out = append(out, inspectorLine{text: "ExactDomains: " + strings.Join(r.Match.ExactDomains, ", "), fg: cell.ColorHex("#D0D0E0")})
		}
		if len(r.Match.DomainSuffix) > 0 {
			out = append(out, inspectorLine{text: "DomainSuffix: " + strings.Join(r.Match.DomainSuffix, ", "), fg: cell.ColorHex("#D0D0E0")})
		}
		if len(r.Match.GeoSite) > 0 {
			out = append(out, inspectorLine{text: "GeoSite: " + strings.Join(r.Match.GeoSite, ", "), fg: cell.ColorHex("#00D2FF")})
		}
		if len(r.Match.GeoIP) > 0 {
			out = append(out, inspectorLine{text: "GeoIP: " + strings.Join(r.Match.GeoIP, ", "), fg: cell.ColorHex("#00D2FF")})
		}
		if len(r.Match.DomainRegex) > 0 {
			out = append(out, inspectorLine{text: "DomainRegex: " + strings.Join(r.Match.DomainRegex, ", "), fg: cell.ColorHex("#D0D0E0")})
		}
		if len(r.Match.URLRegex) > 0 {
			out = append(out, inspectorLine{text: "URLRegex: " + strings.Join(r.Match.URLRegex, ", "), fg: cell.ColorHex("#D0D0E0")})
		}
		if len(r.Match.ProcessNames) > 0 {
			out = append(out, inspectorLine{text: "Processes: " + strings.Join(r.Match.ProcessNames, ", "), fg: cell.ColorHex("#D0D0E0")})
		}
		if len(r.Match.Subjects) > 0 {
			out = append(out, inspectorLine{text: "Subjects: " + strings.Join(r.Match.Subjects, ", "), fg: cell.ColorHex("#D0D0E0")})
		}
		if len(r.Match.DestCIDRs) > 0 {
			out = append(out, inspectorLine{text: "DestCIDRs: " + strings.Join(r.Match.DestCIDRs, ", "), fg: cell.ColorHex("#D0D0E0")})
		}
		if len(r.Match.ClientCIDRs) > 0 {
			out = append(out, inspectorLine{text: "ClientCIDRs: " + strings.Join(r.Match.ClientCIDRs, ", "), fg: cell.ColorHex("#D0D0E0")})
		}
		if len(r.Match.Ports) > 0 || len(r.Match.Methods) > 0 {
			out = append(out, inspectorLine{text: "Ports/Methods: " + formatPortsMethods(r.Match), fg: cell.ColorHex("#D0D0E0")})
		}
		if r.Next != "" {
			out = append(out, inspectorLine{text: "Next: " + r.Next, fg: cell.ColorHex("#00D2FF")})
		}
		return out
	}

	return []inspectorLine{
		{text: "Select a Rule Group or Custom Route to inspect.", fg: cell.ColorHex("#8892B0")},
		{text: "Press [n] to add a custom single route, or [E] for What-If.", fg: cell.ColorHex("#6272A4")},
	}
}

func summarizeRouteMatch(m trectacore.MatchRule) string {
	var parts []string
	if dom := formatDomains(m); dom != "*" {
		parts = append(parts, dom)
	}
	if len(m.GeoIP) > 0 {
		parts = append(parts, "geoip:"+strings.Join(m.GeoIP, ","))
	}
	if sub := formatSubjectOrProcess(m); sub != "*" {
		parts = append(parts, sub)
	}
	if len(m.DestCIDRs) > 0 {
		parts = append(parts, "cidr:"+strings.Join(m.DestCIDRs, ","))
	}
	if pm := formatPortsMethods(m); pm != "*" {
		parts = append(parts, pm)
	}
	if len(parts) == 0 {
		return "* (any)"
	}
	return strings.Join(parts, " | ")
}
