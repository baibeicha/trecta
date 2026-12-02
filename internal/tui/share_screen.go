package tui

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/core/cell"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/layout"
	"github.com/baibeicha/goatui/pkg/style"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/window"
	"github.com/baibeicha/trecta/internal/share"
)

const defaultShareLeftPct = 36

type shareMsg struct {
	bundle share.Bundle
	err    error
}

type shareScreen struct {
	window.BaseScreen

	fetchBundle func(host string) (share.Bundle, error)
	bundle      share.Bundle
	customHost  string
	includeObs  bool
	loaded      bool
	loadErr     string
	statusNote  string

	selected     int
	focusedPanel int // 0: targets list, 1: QR preview
	leftPct      int
	zoomQR       bool
	panes        paneLayout

	leftArea    buffer.Rect
	rightArea   buffer.Rect
	rightDblClk doubleClickTracker
	rowStartY   int
	visibleRows int
	listScroll  int

	qrScrollX int
	qrScrollY int

	cachedQRURI   string
	cachedQRLines []string
	cachedQRW     int
	cachedQRErr   string
}

func newShareScreen(fetchBundle func(host string) (share.Bundle, error)) *shareScreen {
	return &shareScreen{
		fetchBundle: fetchBundle,
		leftPct:     defaultShareLeftPct,
		rightDblClk: newDoubleClickTracker(),
	}
}

func (s *shareScreen) Init() tea.Cmd {
	s.reload()
	return nil
}

func (s *shareScreen) reload() {
	if s.fetchBundle == nil {
		return
	}
	b, err := s.fetchBundle(s.customHost)
	if err != nil {
		s.loadErr = err.Error()
		return
	}
	s.bundle = b
	s.loaded = true
	s.loadErr = ""
	items := s.visibleItems()
	if s.selected >= len(items) {
		s.selected = max(0, len(items)-1)
	}
}

func (s *shareScreen) visibleItems() []share.LinkItem {
	var out []share.LinkItem
	if s.bundle.PACURL != "" {
		out = append(out, share.LinkItem{
			Name:  "PAC Auto-Config",
			Kind:  "pac",
			Scope: "pac",
			URI:   s.bundle.PACURL,
		})
	}
	for _, it := range s.bundle.Links {
		if it.Scope == "outbound" && !s.includeObs {
			continue
		}
		out = append(out, it)
	}
	if s.bundle.ConfigURI != "" {
		out = append(out, share.LinkItem{
			Name:  "Full Config (Routes/Outbounds/DNS)",
			Kind:  "config",
			Scope: "config",
			URI:   s.bundle.ConfigURI,
		})
	}
	return out
}

func (s *shareScreen) resetLayout() {
	s.leftPct = defaultShareLeftPct
	s.zoomQR = false
	s.qrScrollX = 0
	s.qrScrollY = 0
	s.statusNote = "Layout reset"
}

func (s *shareScreen) Update(msg tea.Msg) (window.Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case shareMsg:
		if msg.err != nil {
			s.loadErr = msg.err.Error()
		} else {
			s.bundle = msg.bundle
			s.loaded = true
			s.loadErr = ""
		}
		return s, nil

	case routesMsg:
		s.reload()
		return s, nil

	case tea.KeyMsg:
		if msg.Key.IsRelease() {
			return s, nil
		}
		items := s.visibleItems()
		switch msg.Key.Type {
		case input.KeyEsc:
			if s.zoomQR {
				s.zoomQR = false
				s.statusNote = "Exited QR zoom"
			}
		case input.KeyEnter:
			s.zoomQR = !s.zoomQR
		case input.KeyTab:
			s.focusedPanel = (s.focusedPanel + 1) % 2
		case input.KeyUp:
			if msg.Key.HasShift() || s.focusedPanel == 1 {
				s.qrScrollY = max(0, s.qrScrollY-1)
			} else {
				s.moveSel(-1, len(items))
			}
		case input.KeyDown:
			if msg.Key.HasShift() || s.focusedPanel == 1 {
				s.qrScrollY++
			} else {
				s.moveSel(1, len(items))
			}
		case input.KeyLeft:
			if msg.Key.HasShift() || s.focusedPanel == 1 {
				s.qrScrollX = max(0, s.qrScrollX-2)
			} else {
				s.moveSel(-1, len(items))
			}
		case input.KeyRight:
			if msg.Key.HasShift() || s.focusedPanel == 1 {
				s.qrScrollX += 2
			} else {
				s.moveSel(1, len(items))
			}
		case input.KeyPgUp:
			s.qrScrollY = max(0, s.qrScrollY-5)
		case input.KeyPgDown:
			s.qrScrollY += 5
		case input.KeyHome:
			s.qrScrollX = 0
			s.qrScrollY = 0
		case input.KeyRune:
			switch msg.Key.Rune {
			case 'k', 'K':
				if s.focusedPanel == 1 {
					s.qrScrollY = max(0, s.qrScrollY-1)
				} else {
					s.moveSel(-1, len(items))
				}
			case 'j', 'J':
				if s.focusedPanel == 1 {
					s.qrScrollY++
				} else {
					s.moveSel(1, len(items))
				}
			case 'z', 'Z':
				s.zoomQR = !s.zoomQR
			case '[', '{':
				s.zoomQR = false
				s.leftPct = clampInt(s.leftPct-4, 20, 75)
			case ']', '}':
				s.zoomQR = false
				s.leftPct = clampInt(s.leftPct+4, 20, 75)
			case '0':
				s.resetLayout()
			case 'o', 'O':
				s.includeObs = !s.includeObs
				if s.selected >= len(s.visibleItems()) {
					s.selected = max(0, len(s.visibleItems())-1)
				}
				s.qrScrollX = 0
				s.qrScrollY = 0
				if s.includeObs {
					s.statusNote = "Showing listeners + outbounds"
				} else {
					s.statusNote = "Showing listeners + PAC + Config"
				}
			case 'r', 'R':
				s.reload()
				s.statusNote = "Share bundle refreshed"
			case 'c', 'C':
				if len(items) > 0 && s.selected >= 0 && s.selected < len(items) {
					it := items[s.selected]
					if err := copyToClipboard(it.URI); err != nil {
						s.statusNote = "URI: " + it.URI
					} else {
						s.statusNote = "Copied " + it.Name
					}
				}
			case 'p', 'P':
				if s.bundle.PACURL != "" {
					if err := copyToClipboard(s.bundle.PACURL); err != nil {
						s.statusNote = "PAC: " + s.bundle.PACURL
					} else {
						s.statusNote = "Copied PAC URL"
					}
				}
			case 'h', 'H':
				return s, window.ShowModal(s.openHostModal())
			}
		}

	case tea.MouseMsg:
		if !s.zoomQR && s.panes.handleMouse(msg, func(d paneDivider, x, _ int) {
			if d.id == "share_split" && d.container.Width > 0 {
				s.leftPct = clampInt((x-d.container.X)*100/d.container.Width, 20, 75)
			}
		}) {
			return s, nil
		}

		if msg.Action == input.MousePress && msg.Button == input.MouseLeft {
			if !s.zoomQR && rectContains(s.leftArea, msg.X, msg.Y) {
				s.focusedPanel = 0
				if msg.Y >= s.rowStartY && msg.Y < s.rowStartY+s.visibleRows {
					idx := s.listScroll + (msg.Y - s.rowStartY)
					items := s.visibleItems()
					if idx >= 0 && idx < len(items) {
						if idx != s.selected {
							s.selected = idx
							s.qrScrollX = 0
							s.qrScrollY = 0
						}
						s.statusNote = ""
					}
				}
				return s, nil
			}
			if rectContains(s.rightArea, msg.X, msg.Y) {
				s.focusedPanel = 1
				if s.rightDblClk.click(1) {
					s.zoomQR = !s.zoomQR
				}
				return s, nil
			}
		} else if msg.Button == input.MouseWheelUp {
			if s.zoomQR || rectContains(s.rightArea, msg.X, msg.Y) {
				s.qrScrollY = max(0, s.qrScrollY-2)
			} else {
				s.moveSel(-1, len(s.visibleItems()))
			}
		} else if msg.Button == input.MouseWheelDown {
			if s.zoomQR || rectContains(s.rightArea, msg.X, msg.Y) {
				s.qrScrollY += 2
			} else {
				s.moveSel(1, len(s.visibleItems()))
			}
		}
	}
	return s, nil
}

func rectContains(r buffer.Rect, x, y int) bool {
	return x >= r.X && x < r.Right() && y >= r.Y && y < r.Bottom()
}

func (s *shareScreen) moveSel(delta, n int) {
	if n <= 0 {
		s.selected = 0
		return
	}
	next := (s.selected + delta + n) % n
	if next != s.selected {
		s.selected = next
		s.qrScrollX = 0
		s.qrScrollY = 0
	}
	s.statusNote = ""
}

func (s *shareScreen) openHostModal() window.Modal {
	fields := []formField{
		{key: "host", label: "External Host", kind: fieldText, value: s.customHost, hint: "LAN IP or domain (empty = auto)"},
	}
	return newFormModal(" Share Target Host ", fields, func(vals map[string]formField) error {
		s.customHost = strings.TrimSpace(vals["host"].value)
		s.qrScrollX = 0
		s.qrScrollY = 0
		s.reload()
		if s.customHost == "" {
			s.statusNote = "Host reset to auto-detect"
		} else {
			s.statusNote = "Host set to " + s.customHost
		}
		return nil
	})
}

func (s *shareScreen) View(f *tea.Frame) {
	area := frameArea(f)
	if area.IsEmpty() || area.Width < 20 || area.Height < 8 {
		return
	}
	if !s.loaded && s.loadErr == "" {
		s.reload()
	}

	if s.leftPct < 20 || s.leftPct > 75 {
		s.leftPct = defaultShareLeftPct
	}

	rows := layout.SplitVertical(area, layout.Flex(1), layout.Fixed(1))
	mainArea := rows[0]
	footerRect := rows[1]

	s.panes.resetDividers()
	items := s.visibleItems()

	var rightRect buffer.Rect
	var div paneDivider
	hasDiv := false

	if s.zoomQR {
		s.leftArea = buffer.Rect{}
		rightRect = mainArea
	} else {
		cols := layout.SplitHorizontal(mainArea, layout.Percent(s.leftPct), layout.Flex(1))
		leftRect := cols[0]
		rightRect = cols[1]
		s.leftArea = leftRect
		div = paneDivider{
			id:          "share_split",
			orientation: dividerVertical,
			rect:        buffer.NewRect(cols[1].X, cols[0].Y, 1, cols[0].Height),
			container:   mainArea,
		}
		s.panes.addDivider(div)
		hasDiv = true

		lColor := cell.ColorHex("#4A4B68")
		if s.focusedPanel == 0 {
			lColor = cell.ColorHex("#00FFAA")
		}
		lBox := style.NewStyle().Border(style.BorderRounded).BorderForeground(lColor)
		lBox.Draw(f.Buffer, leftRect, "")
		drawBorderTitle(f.Buffer, leftRect, fmt.Sprintf(" Share Targets (%d%%) ", s.leftPct), lColor)
		lInner := leftRect.Inset(1, 1)

		if !lInner.IsEmpty() {
			y := lInner.Y
			w := max(1, lInner.Width-2)
			x := lInner.X + 1
			hostLabel := emptyDash(s.bundle.Host)
			drawClippedLine(f.Buffer, x, y, w, fmt.Sprintf("Host: %s  |  Proxy: %s", hostLabel, emptyDash(s.bundle.ProxyAddr)), cell.ColorHex("#00D2FF"), cell.DefaultColor(), cell.AttrBold)
			y++
			if s.bundle.PACURL != "" && y < lInner.Bottom() {
				drawClippedLine(f.Buffer, x, y, w, "PAC:  "+s.bundle.PACURL, cell.ColorHex("#00FFAA"), cell.DefaultColor(), 0)
				y++
			}
			if s.bundle.LoopbackOnly && y < lInner.Bottom() {
				drawClippedLine(f.Buffer, x, y, w, "Loopback bind (set 0.0.0.0 or press H)", cell.ColorHex("#FFB86C"), cell.DefaultColor(), 0)
				y++
			}
			if s.loadErr != "" && y < lInner.Bottom() {
				drawClippedLine(f.Buffer, x, y, w, "Err: "+s.loadErr, cell.ColorHex("#FF5555"), cell.DefaultColor(), 0)
				y++
			}
			if y < lInner.Bottom() {
				y++
			}

			s.rowStartY = y
			s.visibleRows = max(0, lInner.Bottom()-y)
			if s.selected < s.listScroll {
				s.listScroll = s.selected
			}
			if s.visibleRows > 0 && s.selected >= s.listScroll+s.visibleRows {
				s.listScroll = s.selected - s.visibleRows + 1
			}

			for row := 0; row < s.visibleRows; row++ {
				idx := s.listScroll + row
				if idx >= len(items) {
					break
				}
				it := items[idx]
				prefix := "  "
				fg := cell.ColorHex("#D0D0E0")
				bg := cell.DefaultColor()
				attr := cell.AttrNone
				if idx == s.selected {
					prefix = "> "
					fg = cell.ColorHex("#00FFAA")
					bg = cell.Color256(236)
					attr = cell.AttrBold
				}
				line := fmt.Sprintf("%s[%s] %s", prefix, it.Kind, it.Name)
				drawClippedLine(f.Buffer, lInner.X, y+row, lInner.Width, line, fg, bg, attr)
			}
		}
	}

	s.rightArea = rightRect
	rColor := cell.ColorHex("#00D2FF")
	if s.focusedPanel == 1 || s.zoomQR {
		rColor = cell.ColorHex("#7D56F4")
	}
	rBox := style.NewStyle().Border(style.BorderRounded).BorderForeground(rColor)
	rBox.Draw(f.Buffer, rightRect, "")
	rInner := rightRect.Inset(1, 1)

	qrTitle := " QR Code & Details "
	if !rInner.IsEmpty() {
		x := rInner.X + 1
		w := max(1, rInner.Width-2)
		y := rInner.Y
		if len(items) == 0 || s.selected < 0 || s.selected >= len(items) {
			s.clearQRCache()
			drawClippedLine(f.Buffer, x, y, w, "No shareable endpoints available.", cell.ColorHex("#A0A0B0"), cell.DefaultColor(), 0)
		} else {
			it := items[s.selected]
			header := fmt.Sprintf("[%d/%d] [%s] %s (%d chars)", s.selected+1, len(items), it.Kind, it.Name, len(it.URI))
			drawClippedLine(f.Buffer, x, y, w, header, cell.ColorHex("#FFB86C"), cell.DefaultColor(), cell.AttrBold)
			y++
			if !s.zoomQR && y < rInner.Bottom() {
				drawClippedLine(f.Buffer, x, y, w, it.URI, cell.ColorHex("#F0F0F5"), cell.DefaultColor(), 0)
				y++
			}
			if y < rInner.Bottom() {
				y++
			}

			s.ensureQR(it.URI)
			if s.cachedQRErr != "" {
				if y < rInner.Bottom() {
					drawClippedLine(f.Buffer, x, y, w, "QR unavailable: "+s.cachedQRErr, cell.ColorHex("#FF5555"), cell.DefaultColor(), 0)
				}
			} else {
				qrLines := s.cachedQRLines
				qrH := len(qrLines)
				qrW := s.cachedQRW
				availH := max(0, rInner.Bottom()-y)
				maxScrollY := max(0, qrH-availH)
				maxScrollX := max(0, qrW-w)
				s.qrScrollY = clampInt(s.qrScrollY, 0, maxScrollY)
				s.qrScrollX = clampInt(s.qrScrollX, 0, maxScrollX)

				xOffset := 0
				if qrW < w {
					xOffset = (w - qrW) / 2
				}

				// Render QR rows cleanly WITHOUT "..." truncation!
				for row := 0; row < availH; row++ {
					srcY := s.qrScrollY + row
					if srcY >= qrH {
						break
					}
					seg := sliceRunesRaw(qrLines[srcY], s.qrScrollX, w)
					f.Buffer.SetString(x+xOffset, y+row, seg, cell.ColorHex("#FFFFFF"), cell.DefaultColor(), cell.AttrNone)
				}

				if qrH <= availH && qrW <= w {
					qrTitle = fmt.Sprintf(" QR Code (%dx%d | Ready to scan) ", qrW, qrH)
				} else {
					qrTitle = fmt.Sprintf(" QR (%dx%d > %dx%d | Z:Zoom | PgUp/Dn/Wheel:Scroll) ", qrW, qrH, w, availH)
				}
			}
		}
	}
	drawBorderTitle(f.Buffer, rightRect, qrTitle, rColor)

	if hasDiv && s.panes.isDragging("share_split") {
		drawDividerHighlight(f.Buffer, div)
	}

	obLabel := "O:Outbounds(off)"
	if s.includeObs {
		obLabel = "O:Outbounds(on)"
	}
	zoomLabel := "Z:Zoom"
	if s.zoomQR {
		zoomLabel = "Z:Unzoom"
	}
	footer := fmt.Sprintf("Up/Dn:Item | [/]:Resize | %s | %s | H:Host | C:Copy | P:PAC | 0:Reset | /:Omni", obLabel, zoomLabel)
	if s.statusNote != "" {
		footer = s.statusNote + " | " + footer
	}
	drawFooterBar(f.Buffer, footerRect, footer)
}

func (s *shareScreen) ensureQR(uri string) {
	if uri == s.cachedQRURI && (len(s.cachedQRLines) > 0 || s.cachedQRErr != "") {
		return
	}
	s.cachedQRURI = uri
	s.cachedQRLines, s.cachedQRW, s.cachedQRErr = qrArtLines(uri)
}

func (s *shareScreen) clearQRCache() {
	s.cachedQRURI = ""
	s.cachedQRLines = nil
	s.cachedQRW = 0
	s.cachedQRErr = ""
}

// qrArtLines encodes uri into cached Unicode half-block QR rows and rune width.
func qrArtLines(uri string) (lines []string, width int, errMsg string) {
	qrArt, err := share.RenderQRUnicode(uri)
	if err != nil {
		return nil, 0, err.Error()
	}
	trimmed := strings.TrimRight(qrArt, "\n")
	if trimmed == "" {
		return nil, 0, "empty QR output"
	}
	lines = strings.Split(trimmed, "\n")
	return lines, utf8.RuneCountInString(lines[0]), ""
}

func sliceRunesRaw(s string, offset, maxW int) string {
	if maxW <= 0 || s == "" {
		return ""
	}
	if offset < 0 {
		offset = 0
	}
	if offset == 0 && len(s) <= maxW {
		return s
	}
	startByte := 0
	if offset > 0 {
		skipped := 0
		for startByte < len(s) && skipped < offset {
			_, size := utf8.DecodeRuneInString(s[startByte:])
			startByte += size
			skipped++
		}
		if startByte >= len(s) {
			return ""
		}
	}
	if len(s)-startByte <= maxW {
		return s[startByte:]
	}
	endByte := startByte
	taken := 0
	for endByte < len(s) && taken < maxW {
		_, size := utf8.DecodeRuneInString(s[endByte:])
		endByte += size
		taken++
	}
	return s[startByte:endByte]
}
