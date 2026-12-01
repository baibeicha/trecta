package tui

import (
	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/window"
)

type omnibarModal struct {
	window.BaseScreen
	bar *window.Omnibar
}

func newOmnibarModal(items []window.OmniItem, current string) *omnibarModal {
	bar := window.NewOmnibar()
	bar.SetCurrentAddress(current)
	bar.SetItems(items)
	bar.Open()
	return &omnibarModal{bar: bar}
}

func (m *omnibarModal) Bounds(area buffer.Rect) buffer.Rect {
	return m.bar.Bounds(area)
}

func (m *omnibarModal) BackdropDim() bool {
	return true
}

func (m *omnibarModal) Update(msg tea.Msg) (window.Screen, tea.Cmd) {
	_, cmd := m.bar.Update(msg)
	if !m.bar.IsVisible() {
		if cmd != nil {
			return m, tea.Sequence(window.CloseModal, cmd)
		}
		return m, window.CloseModal
	}
	return m, cmd
}

func (m *omnibarModal) View(f *tea.Frame) {
	m.bar.View(f)
}
