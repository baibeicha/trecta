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

type shareModal struct {
	window.BaseScreen
	bundle share.Bundle
	index  int
	status string

	cachedURI   string
	cachedLines []string
	cachedErr   string
}

func newShareModal(bundle share.Bundle) *shareModal {
	return &shareModal{bundle: bundle}
}

func (m *shareModal) Bounds(area buffer.Rect) buffer.Rect {
	if area.IsEmpty() {
		return buffer.Rect{}
	}
	w := clampInt(area.Width*85/100, min(60, area.Width), max(1, area.Width-4))
	h := clampInt(area.Height*85/100, min(20, area.Height), max(1, area.Height-2))
	x := area.X + (area.Width-w)/2
	y := area.Y + (area.Height-h)/2
	return buffer.NewRect(x, y, w, h)
}

func (m *shareModal) BackdropDim() bool {
	return true
}

func (m *shareModal) Update(msg tea.Msg) (window.Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		if msg.Key.IsRelease() {
			return m, nil
		}
		switch msg.Key.Type {
		case input.KeyEsc:
			return m, window.CloseModal
		case input.KeyUp, input.KeyLeft:
			m.step(-1)
		case input.KeyDown, input.KeyRight:
			m.step(1)
		case input.KeyRune:
			switch msg.Key.Rune {
			case 'q', 'Q':
				return m, window.CloseModal
			case 'j', 'J':
				m.step(1)
			case 'k', 'K':
				m.step(-1)
			case 'c', 'C':
				if len(m.bundle.Links) > 0 {
					item := m.bundle.Links[m.index]
					if err := copyToClipboard(item.URI); err != nil {
						m.status = "URI: " + item.URI
					} else {
						m.status = "Copied to clipboard: " + item.Name
					}
				}
			}
		}
	}
	return m, nil
}

func (m *shareModal) step(delta int) {
	if len(m.bundle.Links) == 0 {
		return
	}
	m.index = (m.index + delta + len(m.bundle.Links)) % len(m.bundle.Links)
	m.status = ""
}

func (m *shareModal) View(f *tea.Frame) {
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
	drawBorderTitle(f.Buffer, area, " Share Proxy / PAC & QR ", cell.ColorHex("#00D2FF"), cell.Color256(235))

	inner := area.Inset(1, 1)
	if inner.IsEmpty() || inner.Width <= 4 || inner.Height <= 3 {
		return
	}

	x := inner.X + 1
	w := max(1, inner.Width-2)
	y := inner.Y
	maxY := inner.Bottom() - 1

	head := fmt.Sprintf("Host: %s  |  Proxy: %s", emptyDash(m.bundle.Host), emptyDash(m.bundle.ProxyAddr))
	drawClippedLine(f.Buffer, x, y, w, head, cell.ColorHex("#00FFAA"), cell.Color256(235), cell.AttrBold)
	y++

	if m.bundle.PACURL != "" && y < maxY {
		drawClippedLine(f.Buffer, x, y, w, "PAC: "+m.bundle.PACURL, cell.ColorHex("#00D2FF"), cell.Color256(235), 0)
		y++
	}

	if len(m.bundle.Links) == 0 {
		m.clearQRCache()
		if y+1 < maxY {
			drawClippedLine(f.Buffer, x, y+1, w, "No shareable proxy listeners or outbounds configured.", cell.ColorHex("#A0A0B0"), cell.Color256(235), 0)
		}
	} else {
		if m.index < 0 || m.index >= len(m.bundle.Links) {
			m.index = 0
		}
		item := m.bundle.Links[m.index]
		if y < maxY {
			sel := fmt.Sprintf("[%d/%d] (%s) %s", m.index+1, len(m.bundle.Links), item.Kind, item.Name)
			drawClippedLine(f.Buffer, x, y, w, sel, cell.ColorHex("#FFB86C"), cell.Color256(235), cell.AttrBold)
			y++
		}
		if y < maxY {
			drawClippedLine(f.Buffer, x, y, w, item.URI, cell.ColorHex("#F0F0F5"), cell.Color256(235), 0)
			y++
		}
		m.ensureQR(item.URI)
		if y < maxY {
			y++
			if m.cachedErr != "" {
				if y < maxY {
					drawClippedLine(f.Buffer, x, y, w, "QR unavailable: "+m.cachedErr, cell.ColorHex("#FF5555"), cell.Color256(235), 0)
				}
			} else {
				for _, line := range m.cachedLines {
					if y >= maxY {
						break
					}
					f.Buffer.SetString(x, y, sliceRunesRaw(line, 0, w), cell.ColorHex("#FFFFFF"), cell.Color256(235), 0)
					y++
				}
			}
		}
	}

	footer := "Up/Down: Switch Link  |  C: Copy URI  |  Esc: Close"
	if m.status != "" {
		footer = m.status
	}
	drawClippedLine(f.Buffer, x, maxY, w, footer, cell.ColorHex("#8892B0"), cell.Color256(235), 0)
}

func (m *shareModal) ensureQR(uri string) {
	if uri == m.cachedURI && (len(m.cachedLines) > 0 || m.cachedErr != "") {
		return
	}
	m.cachedURI = uri
	m.cachedLines, _, m.cachedErr = qrArtLines(uri)
}

func (m *shareModal) clearQRCache() {
	m.cachedURI = ""
	m.cachedLines = nil
	m.cachedErr = ""
}
