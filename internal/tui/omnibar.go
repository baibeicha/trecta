package tui

import (
	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/window"
)

type omnibarModal struct {
	window.BaseScreen
	bar      *window.Omnibar
	dispatch func(tea.Msg) bool
}

func newOmnibarModal(items []window.OmniItem, current string, dispatch ...func(tea.Msg) bool) *omnibarModal {
	bar := window.NewOmnibar()
	bar.SetCurrentAddress(current)
	bar.SetItems(items)
	bar.Open()
	var fn func(tea.Msg) bool
	if len(dispatch) > 0 {
		fn = dispatch[0]
	}
	return &omnibarModal{bar: bar, dispatch: fn}
}

func (m *omnibarModal) Bounds(area buffer.Rect) buffer.Rect {
	return m.bar.Bounds(area)
}

func (m *omnibarModal) BackdropDim() bool {
	return true
}

func (m *omnibarModal) Update(msg tea.Msg) (window.Screen, tea.Cmd) {
	if m.dispatch != nil && m.dispatch(msg) {
		return m, nil
	}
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
