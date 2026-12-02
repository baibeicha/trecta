package tui

import (
	"fmt"
	"strings"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/core/cell"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/style"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/window"
	"github.com/baibeicha/trecta/internal/share"
)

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

	selected    int
	leftArea    buffer.Rect
	rowStartY   int
	visibleRows int
	scroll      int
}

func newShareScreen(fetchBundle func(host string) (share.Bundle, error)) *shareScreen {
	return &shareScreen{
		fetchBundle: fetchBundle,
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
	if s.bundle.ConfigURI != "" {
		out = append(out, share.LinkItem{
			Name:  "Full Config (Routes/Outbounds/DNS)",
			Kind:  "config",
			Scope: "config",
			URI:   s.bundle.ConfigURI,
		})
	}
	for _, it := range s.bundle.Links {
		if it.Scope == "outbound" && !s.includeObs {
			continue
		}
		out = append(out, it)
	}
	return out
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
		// Routes/listeners may have changed; refresh bundle lazily.
		s.reload()
		return s, nil

	case tea.KeyMsg:
		if msg.Key.IsRelease() {
			return s, nil
		}
		items := s.visibleItems()
		switch msg.Key.Type {
		case input.KeyUp:
			s.moveSel(-1, len(items))
		case input.KeyDown:
			s.moveSel(1, len(items))
		case input.KeyRune:
			switch msg.Key.Rune {
			case 'k', 'K':
				s.moveSel(-1, len(items))
			case 'j', 'J':
				s.moveSel(1, len(items))
			case 'o', 'O':
				s.includeObs = !s.includeObs
				if s.selected >= len(s.visibleItems()) {
					s.selected = max(0, len(s.visibleItems())-1)
				}
				if s.includeObs {
					s.statusNote = "Showing listener + outbound URIs"
				} else {
					s.statusNote = "Showing listener + PAC + Config URIs"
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
						s.statusNote = "Copied " + it.Name + " URI"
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
		if msg.Action == input.MousePress && msg.Button == input.MouseLeft {
			if msg.X >= s.leftArea.X && msg.X < s.leftArea.Right() &&
				msg.Y >= s.rowStartY && msg.Y < s.rowStartY+s.visibleRows {
				idx := s.scroll + (msg.Y - s.rowStartY)
				items := s.visibleItems()
				if idx >= 0 && idx < len(items) {
					s.selected = idx
					s.statusNote = ""
				}
			}
		} else if msg.Button == input.MouseWheelUp {
			s.moveSel(-1, len(s.visibleItems()))
		} else if msg.Button == input.MouseWheelDown {
			s.moveSel(1, len(s.visibleItems()))
		}
	}
	return s, nil
}

func (s *shareScreen) moveSel(delta, n int) {
	if n <= 0 {
		s.selected = 0
		return
	}
	s.selected = (s.selected + delta + n) % n
	s.statusNote = ""
}

func (s *shareScreen) openHostModal() window.Modal {
	fields := []formField{
		{key: "host", label: "External Host", kind: fieldText, value: s.customHost, hint: "LAN IP or domain (empty = auto)"},
	}
	return newFormModal(" Share Target Host ", fields, func(vals map[string]formField) error {
		s.customHost = strings.TrimSpace(vals["host"].value)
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

	contentH := max(1, area.Height-1)
	leftW := clampInt(area.Width*42/100, 30, max(30, area.Width-24))
	rightW := max(10, area.Width-leftW)

	leftRect := buffer.NewRect(area.X, area.Y, leftW, contentH)
	rightRect := buffer.NewRect(area.X+leftW, area.Y, rightW, contentH)
	s.leftArea = leftRect

	// Left Pane: Summary + Selectable Links
	lBox := style.NewStyle().Border(style.BorderRounded).BorderForeground(cell.ColorHex("#00FFAA"))
	lBox.Draw(f.Buffer, leftRect, "")
	drawBorderTitle(f.Buffer, leftRect, " Share Targets ", cell.ColorHex("#00FFAA"), cell.Color{})
	lInner := leftRect.Inset(1, 1)

	items := s.visibleItems()
	if !lInner.IsEmpty() {
		y := lInner.Y
		w := max(1, lInner.Width-1)
		hostLabel := s.bundle.Host
		if hostLabel == "" {
			hostLabel = "-"
		}
		drawClippedLine(f.Buffer, lInner.X+1, y, w, fmt.Sprintf("Host: %s  |  Proxy: %s", hostLabel, emptyDash(s.bundle.ProxyAddr)), cell.ColorHex("#00D2FF"), cell.Color{}, cell.AttrBold)
		y++
		if s.bundle.PACURL != "" && y < lInner.Bottom() {
			drawClippedLine(f.Buffer, lInner.X+1, y, w, "PAC:  "+s.bundle.PACURL, cell.ColorHex("#D0D0E0"), cell.Color{}, 0)
			y++
		}
		if s.bundle.LoopbackOnly && y < lInner.Bottom() {
			drawClippedLine(f.Buffer, lInner.X+1, y, w, "Note: Loopback only (bind 0.0.0.0 or press H)", cell.ColorHex("#FFB86C"), cell.Color{}, 0)
			y++
		}
		if s.loadErr != "" && y < lInner.Bottom() {
			drawClippedLine(f.Buffer, lInner.X+1, y, w, "Err: "+s.loadErr, cell.ColorHex("#FF5555"), cell.Color{}, 0)
			y++
		}
		y++ // blank separator

		s.rowStartY = y
		s.visibleRows = max(0, lInner.Bottom()-y)
		if s.selected < s.scroll {
			s.scroll = s.selected
		}
		if s.visibleRows > 0 && s.selected >= s.scroll+s.visibleRows {
			s.scroll = s.selected - s.visibleRows + 1
		}

		for row := 0; row < s.visibleRows; row++ {
			idx := s.scroll + row
			if idx >= len(items) {
				break
			}
			it := items[idx]
			prefix := "  "
			fg := cell.ColorHex("#D0D0E0")
			bg := cell.Color{}
			attr := cell.AttrBold
			if idx != s.selected {
				attr = 0
			} else {
				prefix = "> "
				fg = cell.ColorHex("#00FFAA")
				bg = cell.Color256(236)
			}
			line := fmt.Sprintf("%s[%s] %s", prefix, it.Kind, it.Name)
			drawClippedLine(f.Buffer, lInner.X, y+row, lInner.Width, line, fg, bg, attr)
		}
	}

	// Right Pane: QR Code & URI Details
	rBox := style.NewStyle().Border(style.BorderRounded).BorderForeground(cell.ColorHex("#00D2FF"))
	rBox.Draw(f.Buffer, rightRect, "")
	drawBorderTitle(f.Buffer, rightRect, " QR Code & Details ", cell.ColorHex("#00D2FF"), cell.Color{})
	rInner := rightRect.Inset(1, 1)

	if !rInner.IsEmpty() {
		x := rInner.X + 1
		w := max(1, rInner.Width-2)
		y := rInner.Y
		if len(items) == 0 || s.selected < 0 || s.selected >= len(items) {
			drawClippedLine(f.Buffer, x, y, w, "No shareable endpoints available.", cell.ColorHex("#A0A0B0"), cell.Color{}, 0)
		} else {
			it := items[s.selected]
			drawClippedLine(f.Buffer, x, y, w, fmt.Sprintf("[%s] %s (%d chars)", it.Kind, it.Name, len(it.URI)), cell.ColorHex("#FFB86C"), cell.Color{}, cell.AttrBold)
			y++
			drawClippedLine(f.Buffer, x, y, w, it.URI, cell.ColorHex("#F0F0F5"), cell.Color{}, 0)
			y += 2

			qrArt, err := share.RenderQRUnicode(it.URI)
			if err != nil {
				drawClippedLine(f.Buffer, x, y, w, "QR unavailable: "+err.Error(), cell.ColorHex("#FF5555"), cell.Color{}, 0)
			} else {
				for _, ln := range strings.Split(strings.TrimRight(qrArt, "\n"), "\n") {
					if y >= rInner.Bottom() {
						break
					}
					drawClippedLine(f.Buffer, x, y, w, ln, cell.ColorHex("#FFFFFF"), cell.Color{}, 0)
					y++
				}
			}
		}
	}

	// Footer
	footerY := area.Y + contentH
	obLabel := "O:Outbounds(off)"
	if s.includeObs {
		obLabel = "O:Outbounds(on)"
	}
	footer := fmt.Sprintf("Up/Down:Select | H:Host | %s | C:Copy URI | P:Copy PAC | R:Refresh | /:Omni", obLabel)
	if s.statusNote != "" {
		footer = s.statusNote + "  |  " + footer
	}
	drawClippedLine(f.Buffer, area.X, footerY, area.Width, footer, cell.ColorHex("#8892B0"), cell.Color256(235), 0)
}
