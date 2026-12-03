package tui

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trectacore"
)

func TestSettingsScreenSwitchConfigSpaceAndEnter(t *testing.T) {
	dir := t.TempDir()
	aPath := filepath.Join(dir, "a.yaml")
	bPath := filepath.Join(dir, "b.yaml")

	s := newSettingsScreen(nil, nil, nil, nil, nil)
	var switchedTo []string
	s.SetSwitchConfigHandler(func(target string) (daemon.SettingsSnapshot, error) {
		switchedTo = append(switchedTo, target)
		snap := s.cloneSnap()
		snap.ConfigPath = bPath
		snap.AvailableConfigs = []config.ConfigEntry{
			{Name: "a.yaml", Path: aPath, Active: false},
			{Name: "b.yaml", Path: bPath, Active: true},
		}
		return snap, nil
	})

	_, _ = s.Update(settingsMsg{settings: daemon.SettingsSnapshot{
		ConfigPath:      aPath,
		DefaultOutbound: "direct",
		VCR:             trectacore.VCRConfig{Mode: "off"},
		Listeners:       []trectacore.ListenerConfig{{Name: "proxy", Type: "mixed", Listen: "127.0.0.1:8080"}},
		AvailableConfigs: []config.ConfigEntry{
			{Name: "a.yaml", Path: aPath, Active: true},
			{Name: "b.yaml", Path: bPath, Active: false},
		},
	}})

	rowIdx := -1
	for i, r := range s.rows {
		assertNoEmoji(t, r.name)
		assertNoEmoji(t, r.description)
		if r.id == "act_switch_config" {
			rowIdx = i
		}
	}
	if rowIdx < 0 {
		t.Fatalf("expected act_switch_config row in settingsScreen")
	}
	if rowIdx+1 >= len(s.rows) || s.rows[rowIdx+1].id != "act_reload" {
		t.Fatalf("expected act_switch_config directly above act_reload")
	}

	for i := 0; i < rowIdx; i++ {
		_, _ = s.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyDown}})
	}

	render := func() string {
		buf := buffer.NewBuffer(150, 38)
		s.View(&tea.Frame{Buffer: buf})
		var b strings.Builder
		for y := 0; y < 38; y++ {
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
	assertNoEmoji(t, out1)
	if !strings.Contains(out1, "Active Config File") || !strings.Contains(out1, "a.yaml (2)") {
		t.Fatalf("expected Active Config File row with a.yaml (2) badge:\n%s", out1)
	}
	if !strings.Contains(out1, "Available Configs: 2") {
		t.Fatalf("expected Available Configs: 2 in inspector summary:\n%s", out1)
	}

	// Press Space to cycle to the next config (b.yaml).
	_, _ = s.Update(tea.KeyMsg{Key: input.Key{Type: input.KeySpace}})

	if len(switchedTo) != 1 || switchedTo[0] != bPath {
		t.Fatalf("expected Space to call onSwitchConfig(%q), got %v", bPath, switchedTo)
	}
	if s.snapshot.ConfigPath != bPath {
		t.Fatalf("s.snapshot.ConfigPath = %q, want %q", s.snapshot.ConfigPath, bPath)
	}
	if s.statusNote != "Switched config -> b.yaml" {
		t.Fatalf("s.statusNote = %q, want %q", s.statusNote, "Switched config -> b.yaml")
	}
	if s.errText != "" {
		t.Fatalf("expected empty s.errText, got %q", s.errText)
	}
	assertNoEmoji(t, s.statusNote)

	out2 := render()
	assertNoEmoji(t, out2)
	if !strings.Contains(out2, "b.yaml (2)") || !strings.Contains(out2, "Switched config -> b.yaml") {
		t.Fatalf("expected updated badge and statusNote after switch:\n%s", out2)
	}

	// Press Enter to open the config picker modal.
	_, cmd := s.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyEnter}})
	if cmd == nil {
		t.Fatalf("expected Enter on act_switch_config to return ShowModal cmd")
	}
}
