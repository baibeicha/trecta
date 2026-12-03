package autostart

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type mockWindowsRunStore struct {
	mu     sync.Mutex
	values map[string]string
}

func (m *mockWindowsRunStore) Get(name string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.values[name]
	return v, ok, nil
}

func (m *mockWindowsRunStore) Set(name, val string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.values == nil {
		m.values = make(map[string]string)
	}
	m.values[name] = val
	return nil
}

func (m *mockWindowsRunStore) Delete(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, name)
	return nil
}

type mockLinuxAutostartRunner struct {
	mu          sync.Mutex
	hasSystemd  bool
	enabledUnit bool
	configHome  string
	files       map[string][]byte
	calls       []string
}

func (m *mockLinuxAutostartRunner) ConfigHome() string { return m.configHome }

func (m *mockLinuxAutostartRunner) LookPath(file string) (string, error) {
	if file == "systemctl" && m.hasSystemd {
		return "/usr/bin/systemctl", nil
	}
	return "", errors.New("not found")
}

func (m *mockLinuxAutostartRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cmd := name + " " + strings.Join(args, " ")
	m.calls = append(m.calls, cmd)
	if name == "systemctl" && len(args) >= 2 && args[0] == "--user" {
		switch args[1] {
		case "show-environment":
			return "PATH=/usr/bin", nil
		case "daemon-reload":
			return "", nil
		case "enable":
			m.enabledUnit = true
			return "", nil
		case "disable":
			m.enabledUnit = false
			return "", nil
		case "is-enabled":
			if m.enabledUnit {
				return "enabled", nil
			}
			return "disabled", errors.New("disabled")
		}
	}
	return "", errors.New("unsupported mock command: " + cmd)
}

func (m *mockLinuxAutostartRunner) ReadFile(path string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.files[path]
	if !ok {
		return nil, os.ErrNotExist
	}
	return append([]byte(nil), b...), nil
}

func (m *mockLinuxAutostartRunner) WriteFile(path string, data []byte, _ os.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.files == nil {
		m.files = make(map[string][]byte)
	}
	m.files[path] = append([]byte(nil), data...)
	return nil
}

func (m *mockLinuxAutostartRunner) Remove(path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.files, path)
	return nil
}

func (m *mockLinuxAutostartRunner) Stat(path string) (os.FileInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.files[path]; !ok {
		return nil, os.ErrNotExist
	}
	return nil, nil
}

func TestWindowsAutostartBackendEnableStatusDisable(t *testing.T) {
	store := &mockWindowsRunStore{}
	mgr := newManagerWithBackend(newWindowsBackendWithStore(store))

	opts := Options{
		BinaryPath: `C:\Program Files\trecta\trecta.exe`,
		ConfigPath: `C:\Users\dev\my proxy\trecta.yaml`,
		AdminAddr:  `127.0.0.1:9999`,
	}
	if err := mgr.Enable(opts); err != nil {
		t.Fatalf("Enable failed: %v", err)
	}

	st, err := mgr.Status()
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if !st.Enabled || st.Backend != "windows-run" {
		t.Fatalf("unexpected status: %+v", st)
	}
	if !strings.Contains(st.Command, `"C:\Program Files\trecta\trecta.exe" serve --hidden`) ||
		!strings.Contains(st.Command, "--config") ||
		!strings.Contains(st.Command, "--admin 127.0.0.1:9999") {
		t.Fatalf("unexpected windows run command: %q", st.Command)
	}

	if err := mgr.Disable(); err != nil {
		t.Fatalf("Disable failed: %v", err)
	}
	st2, err := mgr.Status()
	if err != nil {
		t.Fatalf("Status after Disable: %v", err)
	}
	if st2.Enabled {
		t.Fatalf("expected disabled after Disable, got %+v", st2)
	}
}

func TestLinuxAutostartSystemdAndXDG(t *testing.T) {
	tmp := t.TempDir()
	runner := &mockLinuxAutostartRunner{
		hasSystemd: true,
		configHome: filepath.Join(tmp, ".config"),
	}
	mgr := newManagerWithBackend(newLinuxBackendWithRunner(runner))

	opts := Options{
		BinaryPath: "/home/dev/go/bin/trecta",
		ConfigPath: "/home/dev/trecta config/trecta.yaml",
	}
	if err := mgr.Enable(opts); err != nil {
		t.Fatalf("Enable systemd failed: %v", err)
	}
	st, err := mgr.Status()
	if err != nil {
		t.Fatalf("Status systemd failed: %v", err)
	}
	if !st.Enabled || st.Backend != "systemd-user" {
		t.Fatalf("unexpected systemd status: %+v", st)
	}
	if !strings.Contains(st.Command, "/home/dev/go/bin/trecta serve") {
		t.Fatalf("unexpected systemd ExecStart: %q", st.Command)
	}
	// Make sure systemd wasn't started with --now (which would collide on ports).
	for _, call := range runner.calls {
		if strings.Contains(call, "--now") {
			t.Fatalf("must not call systemctl enable --now while running: %s", call)
		}
	}

	if err := mgr.Disable(); err != nil {
		t.Fatalf("Disable systemd failed: %v", err)
	}
	st2, err := mgr.Status()
	if err != nil {
		t.Fatalf("Status after Disable: %v", err)
	}
	if st2.Enabled {
		t.Fatalf("expected systemd disabled, got %+v", st2)
	}

	// Non-systemd desktop falls back cleanly to XDG autostart .desktop entry.
	runner.hasSystemd = false
	if err := mgr.Enable(opts); err != nil {
		t.Fatalf("Enable XDG failed: %v", err)
	}
	stXDG, err := mgr.Status()
	if err != nil {
		t.Fatalf("Status XDG failed: %v", err)
	}
	if !stXDG.Enabled || stXDG.Backend != "xdg-autostart" {
		t.Fatalf("unexpected XDG status: %+v", stXDG)
	}
	if err := mgr.Disable(); err != nil {
		t.Fatalf("Disable XDG failed: %v", err)
	}
	stXDG2, _ := mgr.Status()
	if stXDG2.Enabled {
		t.Fatalf("expected XDG disabled, got %+v", stXDG2)
	}
}
