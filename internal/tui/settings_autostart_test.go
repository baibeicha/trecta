package tui

import (
	"strings"
	"testing"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trectacore"
)

func TestSettingsScreenAutostartCheckbox(t *testing.T) {
	s := newSettingsScreen(nil, nil, nil, nil, nil)
	var calls []bool
	s.SetAutostartHandler(func(enable bool) (daemon.SettingsSnapshot, error) {
		calls = append(calls, enable)
		snap := s.cloneSnap()
		snap.AutostartEnabled = enable
		snap.AutostartBackend = "systemd-user"
		snap.AutostartTarget = "/home/user/.config/systemd/user/trecta.service"
		return snap, nil
	})

	_, _ = s.Update(settingsMsg{settings: daemon.SettingsSnapshot{
		DefaultOutbound:  "direct",
		VCR:              trectacore.VCRConfig{Mode: "off"},
		Listeners:        []trectacore.ListenerConfig{{Name: "proxy", Type: "mixed", Listen: "127.0.0.1:8080"}},
		AutostartEnabled: false,
	}})

	render := func() string {
		buf := buffer.NewBuffer(150, 32)
		s.View(&tea.Frame{Buffer: buf})
		var b strings.Builder
		for y := 0; y < 32; y++ {
			for x := 0; x < 150; x++ {
				if c := buf.Cell(x, y); c != nil && c.Rune != 0 {
					b.WriteRune(c.Rune)
				} else {
					b.WriteByte(' ')
				}
			}
			b.WriteByte('\n')
		}
		return b.String()
	}

	out1 := render()
	if !strings.Contains(out1, "Autostart trecta serve on Login") || !strings.Contains(out1, "[ ] OFF") {
		t.Fatalf("expected unchecked autostart checkbox in Settings screen:\n%s", out1)
	}

	// Row 5 (index 5) is mode_autostart right below row 4 (Chaos).
	for i := 0; i < 5; i++ {
		_, _ = s.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyDown}})
	}
	_, _ = s.Update(tea.KeyMsg{Key: input.Key{Type: input.KeySpace}})

	if len(calls) != 1 || !calls[0] {
		t.Fatalf("expected Space on autostart row to call handler(true), got %v", calls)
	}
	out2 := render()
	if !strings.Contains(out2, "[x] ON (systemd-user)") {
		t.Fatalf("expected checked autostart badge after toggle:\n%s", out2)
	}

	_, _ = s.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyEnter}})
	if len(calls) != 2 || calls[1] {
		t.Fatalf("expected Enter on autostart row to call handler(false), got %v", calls)
	}
	out3 := render()
	if !strings.Contains(out3, "[ ] OFF") {
		t.Fatalf("expected unchecked autostart badge after second toggle:\n%s", out3)
	}
}
