package tui

import (
	"strings"
	"time"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/core/cell"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/style"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/widgets"
)

const minTableColWidth = 4

type dividerOrientation uint8

const (
	dividerVertical dividerOrientation = iota
	dividerHorizontal
)

type paneDivider struct {
	id          string
	orientation dividerOrientation
	rect        buffer.Rect
	container   buffer.Rect
}

// paneLayout tracks panel dividers for mouse drag resizing and active drag highlighting.
type paneLayout struct {
	dividers   []paneDivider
	activeDrag string
}

func (p *paneLayout) resetDividers() {
	p.dividers = p.dividers[:0]
}

func (p *paneLayout) addDivider(d paneDivider) {
	p.dividers = append(p.dividers, d)
}

func (p *paneLayout) isDragging(id string) bool {
	return p.activeDrag != "" && p.activeDrag == id
}

func (p *paneLayout) handleMouse(msg tea.MouseMsg, onDrag func(d paneDivider, x, y int)) bool {
	if p.activeDrag != "" {
		switch msg.Action {
		case input.MouseRelease:
			p.activeDrag = ""
			return true
		case input.MouseMotion:
			if msg.Button == input.MouseNone {
				// Release happened outside terminal bounds or without release sequence.
				p.activeDrag = ""
				break
			}
			fallthrough
		case input.MouseDrag:
			for _, d := range p.dividers {
				if d.id == p.activeDrag {
					if onDrag != nil {
						onDrag(d, msg.X, msg.Y)
					}
					return true
				}
			}
			return true
		case input.MousePress:
			p.activeDrag = ""
		}
	}

	if msg.Button == input.MouseLeft && msg.Action == input.MousePress {
		for _, d := range p.dividers {
			if dividerHit(d, msg.X, msg.Y) {
				p.activeDrag = d.id
				return true
			}
		}
	}
	return false
}

func dividerHit(d paneDivider, x, y int) bool {
	if d.rect.IsEmpty() {
		return false
	}
	switch d.orientation {
	case dividerVertical:
		return x >= d.rect.X-1 && x <= d.rect.X+1 && y >= d.rect.Y && y < d.rect.Bottom()
	case dividerHorizontal:
		// Keep hit zone strictly on the border row and the row above it so we
		// never steal clicks on the table header row immediately below (d.rect.Y+1).
		return (y == d.rect.Y || y == d.rect.Y-1) && x >= d.rect.X && x < d.rect.Right()
	default:
		return false
	}
}

func drawDividerHighlight(buf *buffer.Buffer, d paneDivider) {
	if buf == nil || d.rect.IsEmpty() {
		return
	}
	fg := cell.ColorHex("#00D2FF")
	bg := cell.DefaultColor()
	switch d.orientation {
	case dividerVertical:
		for y := d.rect.Y; y < d.rect.Bottom(); y++ {
			buf.SetRune(d.rect.X, y, '┃', fg, bg, cell.AttrBold)
		}
	case dividerHorizontal:
		for x := d.rect.X; x < d.rect.Right(); x++ {
			buf.SetRune(x, d.rect.Y, '━', fg, bg, cell.AttrBold)
		}
	}
}

func drawBorderTitle(buf *buffer.Buffer, box buffer.Rect, title string, fg cell.Color, bgOpt ...cell.Color) {
	if buf == nil || title == "" || box.Width <= 4 {
		return
	}
	bg := cell.DefaultColor()
	if len(bgOpt) > 0 {
		bg = bgOpt[0]
	}
	clipped := clipRunes(title, box.Width-4)
	if clipped != "" {
		buf.SetString(box.X+2, box.Y, clipped, fg, bg, cell.AttrBold)
	}
}

func drawClippedLine(buf *buffer.Buffer, x, y, maxW int, text string, fg, bg cell.Color, mod cell.Modifier) {
	if buf == nil || maxW <= 0 {
		return
	}
	buf.SetString(x, y, clipRunes(text, maxW), fg, bg, mod)
}

func drawFooterBar(buf *buffer.Buffer, row buffer.Rect, text string) {
	if buf == nil || row.IsEmpty() {
		return
	}
	bg := cell.Color256(234)
	fg := cell.Color256(245)
	buf.SetString(row.X, row.Y, strings.Repeat(" ", row.Width), fg, bg, 0)
	buf.SetString(row.X, row.Y, clipRunes(text, row.Width), fg, bg, 0)
}

func clipRunes(s string, maxW int) string {
	if maxW <= 0 || s == "" {
		return ""
	}
	rs := []rune(s)
	if len(rs) <= maxW {
		return s
	}
	if maxW <= 3 {
		return string(rs[:maxW])
	}
	return string(rs[:maxW-1]) + "…"
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

type doubleClickTracker struct {
	lastRow  int
	lastTime time.Time
}

func newDoubleClickTracker() doubleClickTracker {
	return doubleClickTracker{lastRow: -1}
}

func (d *doubleClickTracker) click(row int) bool {
	if row < 0 {
		d.lastRow = -1
		return false
	}
	now := time.Now()
	if row == d.lastRow && now.Sub(d.lastTime) <= 450*time.Millisecond {
		d.lastRow = -1
		return true
	}
	d.lastRow = row
	d.lastTime = now
	return false
}

// resizableTable wraps *widgets.VirtualTable with mutable column widths,
// keyboard column selection/resizing, and mouse header divider drag support.
type resizableTable struct {
	cols        []widgets.TableColumn
	defaultCols []widgets.TableColumn
	table       *widgets.VirtualTable

	activeCol    int
	focused      bool
	totalRows    int
	rowProvider  func(int) []string
	cellRenderer widgets.TableCellRenderer

	border            widgets.TableBorder
	borderStyle       style.Style
	headerStyle       style.Style
	headerBorderStyle style.Style
	rowStyle          style.Style
	altRowStyle       style.Style
	selectedStyle     style.Style
	selectionPrefix   string
	zebra             bool
	padding           int

	lastArea    buffer.Rect
	draggingCol int
	hoverCol    int
	dragLastX   int
}

func newResizableTable(cols []widgets.TableColumn) *resizableTable {
	copied := append([]widgets.TableColumn(nil), cols...)
	defaults := append([]widgets.TableColumn(nil), cols...)
	rt := &resizableTable{
		cols:              copied,
		defaultCols:       defaults,
		border:            widgets.TableBorderClean,
		borderStyle:       style.NewStyle().Foreground(cell.ColorHex("#4A4B68")),
		headerStyle:       style.NewStyle().Bold(true).Foreground(cell.ColorHex("#00D2FF")),
		headerBorderStyle: style.NewStyle().Foreground(cell.ColorHex("#7D56F4")),
		rowStyle:          style.NewStyle().Foreground(cell.ColorHex("#D0D0E0")),
		altRowStyle:       style.NewStyle().Foreground(cell.ColorHex("#D0D0E0")).Background(cell.Color256(234)),
		selectedStyle:     style.NewStyle().Bold(true).Foreground(cell.ColorHex("#00FFAA")).Background(cell.Color256(236)),
		selectionPrefix:   "> ",
		padding:           1,
		draggingCol:       -1,
		hoverCol:          -1,
	}
	rt.rebuild()
	return rt
}

func (rt *resizableTable) rebuild() {
	prevSel := 0
	if rt.table != nil {
		prevSel = rt.table.Selected()
	}

	cols := append([]widgets.TableColumn(nil), rt.cols...)
	vt := widgets.NewTable(cols).
		SetTotalRows(rt.totalRows).
		SetBorder(rt.border).
		SetBorderStyle(rt.borderStyle).
		SetHeaderStyle(rt.headerStyle).
		SetHeaderBorderStyle(rt.headerBorderStyle).
		SetRowStyle(rt.rowStyle).
		SetAlternateRowStyle(rt.altRowStyle).
		SetSelectedStyle(rt.selectedStyle).
		SetZebra(rt.zebra).
		SetSelectionPrefix(rt.selectionPrefix).
		SetPadding(rt.padding)

	if rt.rowProvider != nil {
		vt.SetRowProvider(rt.rowProvider)
	}
	if rt.cellRenderer != nil {
		vt.SetCellRenderer(rt.cellRenderer)
	}
	if rt.totalRows > 0 {
		vt.Select(clampInt(prevSel, 0, rt.totalRows-1))
	}
	if rt.focused {
		vt.Focus()
	} else {
		vt.Blur()
	}
	rt.table = vt
}

func (rt *resizableTable) SetBorder(b widgets.TableBorder) *resizableTable {
	rt.border = b
	rt.table.SetBorder(b)
	return rt
}

func (rt *resizableTable) SetBorderStyle(s style.Style) *resizableTable {
	rt.borderStyle = s
	rt.table.SetBorderStyle(s)
	return rt
}

func (rt *resizableTable) SetHeaderStyle(s style.Style) *resizableTable {
	rt.headerStyle = s
	rt.table.SetHeaderStyle(s)
	return rt
}

func (rt *resizableTable) SetHeaderBorderStyle(s style.Style) *resizableTable {
	rt.headerBorderStyle = s
	rt.table.SetHeaderBorderStyle(s)
	return rt
}

func (rt *resizableTable) SetRowStyle(s style.Style) *resizableTable {
	rt.rowStyle = s
	rt.table.SetRowStyle(s)
	return rt
}

func (rt *resizableTable) SetAlternateRowStyle(s style.Style) *resizableTable {
	rt.altRowStyle = s
	rt.table.SetAlternateRowStyle(s)
	return rt
}

func (rt *resizableTable) SetSelectedStyle(s style.Style) *resizableTable {
	rt.selectedStyle = s
	rt.table.SetSelectedStyle(s)
	return rt
}

func (rt *resizableTable) SetZebra(enable bool) *resizableTable {
	rt.zebra = enable
	rt.table.SetZebra(enable)
	return rt
}

func (rt *resizableTable) SetSelectionPrefix(prefix string) *resizableTable {
	rt.selectionPrefix = prefix
	rt.table.SetSelectionPrefix(prefix)
	return rt
}

func (rt *resizableTable) SetPadding(p int) *resizableTable {
	rt.padding = p
	rt.table.SetPadding(p)
	return rt
}

func (rt *resizableTable) SetRowProvider(provider func(rowIndex int) []string) *resizableTable {
	rt.rowProvider = provider
	rt.table.SetRowProvider(provider)
	return rt
}

func (rt *resizableTable) SetCellRenderer(renderer widgets.TableCellRenderer) *resizableTable {
	rt.cellRenderer = renderer
	rt.table.SetCellRenderer(renderer)
	return rt
}

func (rt *resizableTable) SetTotalRows(n int) *resizableTable {
	rt.totalRows = n
	rt.table.SetTotalRows(n)
	return rt
}

func (rt *resizableTable) Focus() {
	rt.focused = true
	rt.table.Focus()
}

func (rt *resizableTable) Blur() {
	rt.focused = false
	rt.table.Blur()
}

func (rt *resizableTable) ScrollUp(n int)   { rt.table.ScrollUp(n) }
func (rt *resizableTable) ScrollDown(n int) { rt.table.ScrollDown(n) }
func (rt *resizableTable) Select(row int)   { rt.table.Select(row) }
func (rt *resizableTable) Selected() int    { return rt.table.Selected() }
func (rt *resizableTable) TotalRows() int   { return rt.totalRows }

func (rt *resizableTable) ActiveCol() int { return rt.activeCol }

func (rt *resizableTable) ActiveColTitle() string {
	if rt.activeCol < 0 || rt.activeCol >= len(rt.cols) {
		return ""
	}
	return rt.cols[rt.activeCol].Title
}

func (rt *resizableTable) ActiveColWidth() int {
	if rt.activeCol < 0 || rt.activeCol >= len(rt.cols) {
		return 0
	}
	if rt.cols[rt.activeCol].Width > 0 {
		return rt.cols[rt.activeCol].Width
	}
	if rt.lastArea.Width > 0 {
		_, colW := rt.table.ComputeColumnLayout(rt.lastArea.Width)
		if rt.activeCol < len(colW) {
			return colW[rt.activeCol]
		}
	}
	if rt.cols[rt.activeCol].MinWidth > 0 {
		return rt.cols[rt.activeCol].MinWidth
	}
	return minTableColWidth
}

func (rt *resizableTable) NextCol() {
	if len(rt.cols) == 0 {
		return
	}
	rt.activeCol = (rt.activeCol + 1) % len(rt.cols)
}

func (rt *resizableTable) PrevCol() {
	if len(rt.cols) == 0 {
		return
	}
	rt.activeCol = (rt.activeCol - 1 + len(rt.cols)) % len(rt.cols)
}

func (rt *resizableTable) materializeCol(idx int) {
	if idx < 0 || idx >= len(rt.cols) {
		return
	}
	if rt.cols[idx].Width > 0 && rt.cols[idx].Flex == 0 {
		return
	}
	w := rt.cols[idx].MinWidth
	if rt.lastArea.Width > 0 {
		_, colW := rt.table.ComputeColumnLayout(rt.lastArea.Width)
		if idx < len(colW) && colW[idx] > 0 {
			w = colW[idx]
		}
	}
	if w < minTableColWidth {
		w = minTableColWidth
	}
	rt.cols[idx].Flex = 0
	rt.cols[idx].Width = w
}

func (rt *resizableTable) ResizeActiveCol(delta int) {
	if rt.activeCol < 0 || rt.activeCol >= len(rt.cols) {
		return
	}
	rt.materializeCol(rt.activeCol)
	rt.cols[rt.activeCol].Width = max(minTableColWidth, rt.cols[rt.activeCol].Width+delta)
	rt.rebuild()
}

func (rt *resizableTable) resizeDivider(leftIdx, delta int) {
	if leftIdx < 0 || leftIdx >= len(rt.cols)-1 || delta == 0 {
		return
	}
	leftFlex := rt.cols[leftIdx].Flex > 0
	rightFlex := rt.cols[leftIdx+1].Flex > 0

	switch {
	case !leftFlex && rightFlex:
		// Left is fixed, right is Flex: adjust left width and let right absorb naturally.
		rt.materializeCol(leftIdx)
		oldW := rt.cols[leftIdx].Width
		newW := max(minTableColWidth, oldW+delta)
		if newW == oldW {
			return
		}
		rt.cols[leftIdx].Width = newW

	case leftFlex && !rightFlex:
		// Left is Flex, right is fixed: adjust right width by -delta and keep left Flex!
		rt.materializeCol(leftIdx + 1)
		oldW := rt.cols[leftIdx+1].Width
		newW := max(minTableColWidth, oldW-delta)
		if newW == oldW {
			return
		}
		rt.cols[leftIdx+1].Width = newW

	case !leftFlex && !rightFlex:
		rt.materializeCol(leftIdx)
		rt.materializeCol(leftIdx + 1)
		maxGrow := max(0, rt.cols[leftIdx+1].Width-minTableColWidth)
		maxShrink := max(0, rt.cols[leftIdx].Width-minTableColWidth)
		d := clampInt(delta, -maxShrink, maxGrow)
		if d == 0 {
			return
		}
		rt.cols[leftIdx].Width += d
		rt.cols[leftIdx+1].Width -= d

	default:
		// Both Flex: materialize left only, keep right Flex.
		rt.materializeCol(leftIdx)
		rt.cols[leftIdx].Width = max(minTableColWidth, rt.cols[leftIdx].Width+delta)
	}
	rt.rebuild()
}

func (rt *resizableTable) ResetCols() {
	rt.cols = append([]widgets.TableColumn(nil), rt.defaultCols...)
	rt.activeCol = 0
	rt.rebuild()
}

func (rt *resizableTable) IsDraggingCol() bool {
	return rt.draggingCol >= 0
}

func (rt *resizableTable) Draw(buf *buffer.Buffer, area buffer.Rect) {
	rt.lastArea = area
	rt.table.Draw(buf, area)
	hiCol := rt.draggingCol
	if hiCol < 0 {
		hiCol = rt.hoverCol
	}
	if hiCol >= 0 && !area.IsEmpty() {
		colX, colW := rt.table.ComputeColumnLayout(area.Width)
		if hiCol < len(colX)-1 && colW[hiCol] > 0 {
			divX := area.X + colX[hiCol] + colW[hiCol]
			headerY := area.Y
			if rt.border.HasOuter {
				headerY++
			}
			colColor := cell.ColorHex("#00D2FF")
			if rt.draggingCol >= 0 {
				colColor = cell.ColorHex("#00FFAA")
			}
			if divX >= area.X && divX < area.Right() {
				if headerY < area.Bottom() {
					buf.SetRune(divX, headerY, '┃', colColor, cell.DefaultColor(), cell.AttrBold)
				}
				bodyStart := headerY + 1
				if rt.border.HasHeaderSep && headerY+1 < area.Bottom() {
					buf.SetRune(divX, headerY+1, '╋', colColor, cell.DefaultColor(), cell.AttrBold)
					bodyStart = headerY + 2
				}
				if rt.draggingCol >= 0 {
					endY := area.Bottom()
					if rt.border.HasOuter && endY > bodyStart {
						endY--
					}
					for y := bodyStart; y < endY; y++ {
						buf.SetRune(divX, y, '┃', colColor, cell.DefaultColor(), cell.AttrBold)
					}
				}
			}
		}
	}
}

func (rt *resizableTable) colDividerAt(area buffer.Rect, x, y int) int {
	if area.IsEmpty() || !area.Contains(x, y) {
		return -1
	}
	headerY := area.Y
	if rt.border.HasOuter {
		headerY++
	}
	inHeaderBand := y == headerY || (rt.border.HasHeaderSep && y == headerY+1)
	colX, colW := rt.table.ComputeColumnLayout(area.Width)
	for i := 0; i < len(colX)-1; i++ {
		if colW[i] <= 0 {
			continue
		}
		divX := area.X + colX[i] + colW[i]
		if inHeaderBand {
			if x >= divX-1 && x <= divX+1 {
				return i
			}
		} else if x == divX {
			return i
		}
	}
	return -1
}

// HandleMouse handles header/body column divider dragging as well as table scrolling/selection.
// Returns (handled, clickedRow). clickedRow is >= 0 when a data row was left-clicked.
func (rt *resizableTable) HandleMouse(msg tea.MouseMsg, area buffer.Rect) (bool, int) {
	if rt.draggingCol >= 0 {
		switch msg.Action {
		case input.MouseRelease:
			rt.draggingCol = -1
			rt.hoverCol = rt.colDividerAt(area, msg.X, msg.Y)
			return true, -1
		case input.MouseMotion:
			if msg.Button == input.MouseNone {
				rt.draggingCol = -1
				rt.hoverCol = rt.colDividerAt(area, msg.X, msg.Y)
				break
			}
			fallthrough
		case input.MouseDrag:
			delta := msg.X - rt.dragLastX
			if delta != 0 {
				rt.resizeDivider(rt.draggingCol, delta)
				rt.dragLastX = msg.X
			}
			return true, -1
		case input.MousePress:
			rt.draggingCol = -1
		}
	}

	if msg.Action == input.MouseMotion {
		rt.hoverCol = rt.colDividerAt(area, msg.X, msg.Y)
		return false, -1
	}

	if area.IsEmpty() || !area.Contains(msg.X, msg.Y) {
		rt.hoverCol = -1
		return false, -1
	}

	if msg.Button == input.MouseLeft && msg.Action == input.MousePress {
		if divIdx := rt.colDividerAt(area, msg.X, msg.Y); divIdx >= 0 {
			rt.draggingCol = divIdx
			rt.hoverCol = divIdx
			rt.dragLastX = msg.X
			rt.activeCol = divIdx
			return true, -1
		}
	}

	clickedRow := -1
	if msg.Button == input.MouseLeft && msg.Action == input.MousePress {
		clickedRow = rt.table.RowAt(area, msg.Y)
	}
	return rt.table.HandleMouse(msg, area), clickedRow
}
