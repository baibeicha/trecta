// Package autostart manages OS per-user autostart registration for
// `trecta serve` on Windows (HKCU Run) and Linux (systemd --user or XDG autostart).
package autostart

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

const (
	// ValueName identifies trecta's autostart entry across OS registries and unit files.
	ValueName = "trecta"
	// DefaultAdminAddr avoids adding redundant --admin flags when using default port.
	DefaultAdminAddr = "127.0.0.1:9091"
)

// ErrUnsupported is returned when the host OS has no autostart implementation.
var ErrUnsupported = errors.New("autostart is only supported on Windows and Linux")

// Options configures the `trecta serve` command registered for autostart.
type Options struct {
	BinaryPath string
	ConfigPath string
	EnvPath    string
	AdminAddr  string
	Hidden     bool // Windows: pass --hidden so no console window stays open on login
}

// Status describes the current OS autostart state.
type Status struct {
	Enabled bool   `json:"enabled"`
	Backend string `json:"backend,omitempty"`
	Target  string `json:"target,omitempty"`
	Command string `json:"command,omitempty"`
}

// Backend abstracts platform autostart persistence (exposed for testing).
type Backend interface {
	Enable(opts Options) error
	Disable() error
	Status() (Status, error)
}

// Manager manages OS autostart entries without altering proxy routing config.
type Manager struct {
	backend Backend
}

// NewManager creates an OS autostart Manager for the current platform.
func NewManager() *Manager {
	return &Manager{backend: newOSBackend()}
}

// NewManagerWithBackend creates a Manager backed by b (used in tests without mutating OS startup).
func NewManagerWithBackend(b Backend) *Manager {
	return &Manager{backend: b}
}

func newManagerWithBackend(b Backend) *Manager {
	return &Manager{backend: b}
}

// Enable registers `trecta serve` to launch automatically on user login.
func (m *Manager) Enable(opts Options) error {
	if m == nil || m.backend == nil {
		return ErrUnsupported
	}
	if strings.TrimSpace(opts.BinaryPath) == "" {
		return errors.New("autostart: BinaryPath must not be empty")
	}
	return m.backend.Enable(opts)
}

// Disable removes the autostart registration for `trecta serve`.
func (m *Manager) Disable() error {
	if m == nil || m.backend == nil {
		return ErrUnsupported
	}
	return m.backend.Disable()
}

// Status returns whether autostart is currently enabled in the OS.
func (m *Manager) Status() (Status, error) {
	if m == nil || m.backend == nil {
		return Status{Backend: "unsupported"}, ErrUnsupported
	}
	return m.backend.Status()
}

// BuildServeArgs builds deterministic argv (`serve` + config/env/admin flags)
// suitable for both Windows Run commands and Linux systemd/XDG launchers.
func BuildServeArgs(opts Options) []string {
	args := []string{"serve"}
	if opts.Hidden {
		args = append(args, "--hidden")
	}
	if p := strings.TrimSpace(opts.ConfigPath); p != "" {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		args = append(args, "--config", p)
	}
	if e := strings.TrimSpace(opts.EnvPath); e != "" {
		if abs, err := filepath.Abs(e); err == nil {
			e = abs
		}
		args = append(args, "--env", e)
	}
	if a := strings.TrimSpace(opts.AdminAddr); a != "" && a != DefaultAdminAddr {
		args = append(args, "--admin", a)
	}
	return args
}

// FormatWindowsRunCommand formats a properly quoted Windows Run registry command line.
func FormatWindowsRunCommand(opts Options) string {
	opts.Hidden = true
	parts := make([]string, 0, 8)
	parts = append(parts, quoteWindowsArg(strings.TrimSpace(opts.BinaryPath)))
	for _, a := range BuildServeArgs(opts) {
		parts = append(parts, quoteWindowsArg(a))
	}
	return strings.Join(parts, " ")
}

func quoteWindowsArg(s string) string {
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\"") {
		return s
	}
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

func quotePOSIXExecArg(s string) string {
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\n\"'\\$") {
		return s
	}
	escaped := strings.ReplaceAll(s, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	escaped = strings.ReplaceAll(escaped, `$`, `\$`)
	return `"` + escaped + `"`
}

func formatExecLine(opts Options) string {
	parts := make([]string, 0, 8)
	parts = append(parts, quotePOSIXExecArg(strings.TrimSpace(opts.BinaryPath)))
	for _, a := range BuildServeArgs(opts) {
		parts = append(parts, quotePOSIXExecArg(a))
	}
	return strings.Join(parts, " ")
}

// FormatSystemdUnit renders `~/.config/systemd/user/trecta.service` for Linux `systemd --user`.
func FormatSystemdUnit(opts Options) string {
	opts.Hidden = false
	return fmt.Sprintf(`[Unit]
Description=trecta proxy daemon & control plane
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
`, formatExecLine(opts))
}

// FormatXDGDesktop renders `~/.config/autostart/trecta-serve.desktop` fallback for non-systemd desktops.
func FormatXDGDesktop(opts Options) string {
	opts.Hidden = false
	return fmt.Sprintf(`[Desktop Entry]
Type=Application
Name=trecta serve
Comment=Headless trecta proxy daemon & control plane
Exec=%s
Terminal=false
Hidden=false
X-GNOME-Autostart-enabled=true
`, formatExecLine(opts))
}
