package tui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/core/cell"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/style"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/window"
	"github.com/baibeicha/trectacore/process"
)

type appPickerEntry struct {
	name    string
	path    string
	active  bool
	checked bool
}

// appPickerModal lets the user search and multi-select process names from
// observed traffic apps and currently running OS processes.
type appPickerModal struct {
	window.BaseScreen

	entries   []appPickerEntry
	filtered  []int // indices into entries
	filter    string
	cursor    int
	scroll    int
	onPick    func(selected []string)
	rowY      []int // screen Y -> filtered index (-1 if not visible)
	rowStartY int
	confirmBx buffer.Rect
	cancelBx  buffer.Rect
}

func newAppPickerModal(observed []string, running []process.Info, selected []string, onPick func(selected []string)) *appPickerModal {
	selectedSet := make(map[string]bool, len(selected))
	for _, s := range selected {
		if k := strings.ToLower(strings.TrimSpace(s)); k != "" {
			selectedSet[k] = true
		}
	}

	byKey := make(map[string]*appPickerEntry)
	order := make([]string, 0, len(observed)+len(running)+len(selected))

	ensure := func(name string) *appPickerEntry {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			return nil
		}
		key := strings.ToLower(trimmed)
		if e, ok := byKey[key]; ok {
			return e
		}
		e := &appPickerEntry{
			name:    trimmed,
			checked: selectedSet[key],
		}
		byKey[key] = e
		order = append(order, key)
		return e
	}

	for _, name := range observed {
		if e := ensure(name); e != nil {
			e.active = true
		}
	}
	for _, p := range running {
		if e := ensure(p.Name); e != nil && e.path == "" && p.Path != "" {
			e.path = strings.TrimSpace(p.Path)
		}
	}
	for _, s := range selected {
		if e := ensure(s); e != nil {
			e.checked = true
		}
	}

	entries := make([]appPickerEntry, 0, len(order))
	for _, key := range order {
		entries = append(entries, *byKey[key])
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].active != entries[j].active {
			return entries[i].active
		}
		if entries[i].checked != entries[j].checked {
			return entries[i].checked
		}
		return strings.ToLower(entries[i].name) < strings.ToLower(entries[j].name)
	})

	m := &appPickerModal{
		entries: entries,
		onPick:  onPick,
	}
	m.applyFilter()
	return m
}

func (m *appPickerModal) applyFilter() {
	q := strings.ToLower(strings.TrimSpace(m.filter))
	m.filtered = m.filtered[:0]
	for i, e := range m.entries {
		if q == "" ||
			strings.Contains(strings.ToLower(e.name), q) ||
			strings.Contains(strings.ToLower(e.path), q) {
			m.filtered = append(m.filtered, i)
		}
	}
	if len(m.filtered) == 0 {
		m.cursor = 0
		m.scroll = 0
		return
	}
	m.cursor = clampInt(m.cursor, 0, len(m.filtered)-1)
	if m.scroll > m.cursor {
		m.scroll = m.cursor
	}
}

func (m *appPickerModal) Bounds(area buffer.Rect) buffer.Rect {
	if area.IsEmpty() {
		return buffer.Rect{}
	}
	w := clampInt(area.Width*78/100, min(50, area.Width), max(1, area.Width-4))
	h := clampInt(area.Height*80/100, min(14, area.Height), max(1, area.Height-2))
	x := area.X + (area.Width-w)/2
	y := area.Y + (area.Height-h)/2
	return buffer.NewRect(x, y, w, h)
}

func (m *appPickerModal) BackdropDim() bool { return true }

func (m *appPickerModal) Update(msg tea.Msg) (window.Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		if msg.Key.IsRelease() {
			return m, nil
		}
		switch msg.Key.Type {
		case input.KeyEsc:
			if m.filter != "" {
				m.filter = ""
				m.applyFilter()
				return m, nil
			}
			return m, window.CloseModal
		case input.KeyEnter:
			return m.confirm()
		case input.KeyUp:
			m.moveCursor(-1)
		case input.KeyDown:
			m.moveCursor(1)
		case input.KeyPgUp:
			m.moveCursor(-8)
		case input.KeyPgDown:
			m.moveCursor(8)
		case input.KeyHome:
			m.cursor = 0
			m.scroll = 0
		case input.KeyEnd:
			if len(m.filtered) > 0 {
				m.cursor = len(m.filtered) - 1
			}
		case input.KeySpace:
			m.toggleAt(m.cursor)
		case input.KeyBackspace:
			rs := []rune(m.filter)
			if len(rs) > 0 {
				m.filter = string(rs[:len(rs)-1])
				m.applyFilter()
			}
		case input.KeyRune:
			if msg.Key.HasCtrl() {
				if msg.Key.Rune == 'u' {
					m.filter = ""
					m.applyFilter()
				}
				return m, nil
			}
			if msg.Key.HasAlt() || msg.Key.Rune == 0 {
				return m, nil
			}
			if msg.Key.Rune == ' ' {
				m.toggleAt(m.cursor)
				return m, nil
			}
			m.filter += string(msg.Key.Rune)
			m.applyFilter()
		}

	case tea.MouseMsg:
		if msg.Action == input.MousePress && msg.Button == input.MouseLeft {
			if !m.confirmBx.IsEmpty() && m.confirmBx.Contains(msg.X, msg.Y) {
				return m.confirm()
			}
			if !m.cancelBx.IsEmpty() && m.cancelBx.Contains(msg.X, msg.Y) {
				return m, window.CloseModal
			}
			relY := msg.Y - m.rowStartY
			if relY >= 0 && relY < len(m.rowY) && m.rowY[relY] >= 0 {
				idx := m.rowY[relY]
				m.cursor = idx
				m.toggleAt(idx)
			}
		} else if msg.Button == input.MouseWheelUp {
			m.moveCursor(-1)
		} else if msg.Button == input.MouseWheelDown {
			m.moveCursor(1)
		}
	}
	return m, nil
}

func (m *appPickerModal) moveCursor(delta int) {
	if len(m.filtered) == 0 {
		m.cursor = 0
		return
	}
	m.cursor = clampInt(m.cursor+delta, 0, len(m.filtered)-1)
}

func (m *appPickerModal) toggleAt(filteredIdx int) {
	if filteredIdx < 0 || filteredIdx >= len(m.filtered) {
		return
	}
	entryIdx := m.filtered[filteredIdx]
	m.entries[entryIdx].checked = !m.entries[entryIdx].checked
}

func (m *appPickerModal) confirm() (window.Screen, tea.Cmd) {
	var picked []string
	for _, e := range m.entries {
		if e.checked {
			picked = append(picked, e.name)
		}
	}
	if m.onPick != nil {
		m.onPick(picked)
	}
	return m, window.CloseModal
}

func (m *appPickerModal) checkedCount() int {
	n := 0
	for _, e := range m.entries {
		if e.checked {
			n++
		}
	}
	return n
}

func (m *appPickerModal) View(f *tea.Frame) {
	area := frameArea(f)
	if area.IsEmpty() {
		return
	}

	blankRow := strings.Repeat(" ", area.Width)
	for y := area.Y; y < area.Bottom(); y++ {
		f.Buffer.SetString(area.X, y, blankRow, cell.ColorHex("#D0D0E0"), cell.Color256(235), 0)
	}

	box := style.NewStyle().
		Border(style.BorderRounded).
		BorderForeground(cell.ColorHex("#00D2FF"))
	box.Draw(f.Buffer, area, "")
	drawBorderTitle(f.Buffer, area, " Select Applications / Processes ", cell.ColorHex("#00D2FF"), cell.Color256(235))

	inner := area.Inset(1, 1)
	if inner.IsEmpty() {
		return
	}

	// Row 0: Search filter bar.
	filterDisp := m.filter + "|"
	if m.filter == "" {
		filterDisp = "| (type to filter processes...)"
	}
	f.Buffer.SetString(inner.X+1, inner.Y, "Filter: ", cell.ColorHex("#00FFAA"), cell.Color256(235), cell.AttrBold)
	drawClippedLine(f.Buffer, inner.X+9, inner.Y, max(1, inner.Width-10), filterDisp, cell.ColorHex("#D0D0E0"), cell.Color256(235), 0)

	// Row 1: Summary counts.
	if inner.Height >= 4 {
		summary := fmt.Sprintf("Selected: %d  |  Showing %d / %d", m.checkedCount(), len(m.filtered), len(m.entries))
		drawClippedLine(f.Buffer, inner.X+1, inner.Y+1, max(1, inner.Width-2), summary, cell.Color256(245), cell.Color256(235), 0)
	}

	listY := inner.Y + 2
	reserveBottom := 2
	listH := max(1, inner.Height-2-reserveBottom)
	if m.cursor < m.scroll {
		m.scroll = m.cursor
	}
	if m.cursor >= m.scroll+listH {
		m.scroll = m.cursor - listH + 1
	}

	m.rowStartY = listY
	m.rowY = make([]int, listH)
	for i := range m.rowY {
		m.rowY[i] = -1
	}

	if len(m.filtered) == 0 {
		drawClippedLine(f.Buffer, inner.X+2, listY, max(1, inner.Width-3), "No matching processes found.", cell.Color256(245), cell.Color256(235), 0)
	} else {
		for row := 0; row < listH; row++ {
			idx := m.scroll + row
			if idx >= len(m.filtered) {
				break
			}
			y := listY + row
			if y >= inner.Bottom()-reserveBottom {
				break
			}
			m.rowY[row] = idx
			e := m.entries[m.filtered[idx]]

			isFocused := idx == m.cursor
			bg := cell.Color256(235)
			fg := cell.ColorHex("#D0D0E0")
			prefix := "  "
			if isFocused {
				bg = cell.Color256(236)
				prefix = "> "
				f.Buffer.SetString(inner.X, y, strings.Repeat(" ", inner.Width), fg, bg, 0)
			}

			mark := "[ ]"
			markColor := cell.Color256(245)
			if e.checked {
				mark = "[x]"
				markColor = cell.ColorHex("#00FFAA")
			}

			line := fmt.Sprintf("%s%s %s", prefix, mark, e.name)
			if e.active {
				line += " [active]"
			}
			if e.path != "" {
				line += "  " + e.path
			}
			nameColor := fg
			if e.checked {
				nameColor = cell.ColorHex("#00FFAA")
			} else if e.active {
				nameColor = cell.ColorHex("#00D2FF")
			}
			// Draw prefix + mark, then rest clipped.
			f.Buffer.SetString(inner.X, y, prefix+mark, markColor, bg, cell.AttrBold)
			restStart := inner.X + len(prefix) + len(mark)
			rest := " " + e.name
			if e.active {
				rest += " [active]"
			}
			if e.path != "" {
				rest += "  " + e.path
			}
			_ = line
			drawClippedLine(f.Buffer, restStart, y, max(1, inner.Right()-restStart-1), rest, nameColor, bg, 0)
		}
	}

	btnY := inner.Bottom() - 2
	if btnY >= inner.Y {
		confirmText := "[ Confirm ]"
		cancelText := "[ Cancel ]"
		m.confirmBx = buffer.NewRect(inner.X+2, btnY, len(confirmText), 1)
		m.cancelBx = buffer.NewRect(inner.X+4+len(confirmText), btnY, len(cancelText), 1)
		f.Buffer.SetString(m.confirmBx.X, btnY, confirmText, cell.ColorHex("#00FFAA"), cell.Color256(236), cell.AttrBold)
		f.Buffer.SetString(m.cancelBx.X, btnY, cancelText, cell.ColorHex("#FFB86C"), cell.Color256(236), 0)
	}

	hintY := inner.Bottom() - 1
	hint := " [Type] Filter | [Up/Down] Move | [Space/Click] Toggle | [Enter] Confirm | [Esc] Clear/Close"
	drawFooterBar(f.Buffer, buffer.NewRect(inner.X, hintY, inner.Width, 1), hint)
}
