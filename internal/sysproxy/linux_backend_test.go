package sysproxy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type fakeLinuxRunner struct {
	mu      sync.Mutex
	bins    map[string]bool
	envVars map[string]string
	files   map[string][]byte

	gsettings map[string]string
	kde       map[string]string
	calls     []string
}

func newFakeLinuxRunner() *fakeLinuxRunner {
	return &fakeLinuxRunner{
		bins:      make(map[string]bool),
		envVars:   make(map[string]string),
		files:     make(map[string][]byte),
		gsettings: make(map[string]string),
		kde:       make(map[string]string),
	}
}

func (f *fakeLinuxRunner) LookPath(file string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bins[file] {
		return "/usr/bin/" + file, nil
	}
	return "", errors.New("not found")
}

func (f *fakeLinuxRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	switch name {
	case "gsettings":
		if len(args) >= 3 && args[0] == "writable" {
			if f.bins["gsettings"] && strings.HasPrefix(args[1], "org.gnome.") {
				return "true", nil
			}
			return "false", nil
		}
		if len(args) >= 3 && args[0] == "get" {
			return f.gsettings[args[1]+"|"+args[2]], nil
		}
		if len(args) >= 4 && args[0] == "set" {
			v := args[3]
			if args[2] == "mode" || args[2] == "host" {
				v = "'" + strings.Trim(v, "'") + "'"
			}
			f.gsettings[args[1]+"|"+args[2]] = v
			return "", nil
		}
	case "kreadconfig6", "kreadconfig5":
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "--key" {
				return f.kde[args[i+1]], nil
			}
		}
	case "kwriteconfig6", "kwriteconfig5":
		var key, val string
		del := false
		for i := 0; i < len(args); i++ {
			if args[i] == "--key" && i+1 < len(args) {
				key = args[i+1]
				if i+2 < len(args) {
					if args[i+2] == "--delete" {
						del = true
					} else {
						val = args[i+2]
					}
				}
			}
		}
		if del {
			delete(f.kde, key)
		} else {
			f.kde[key] = val
		}
		return "", nil
	case "dbus-send":
		return "", nil
	}
	return "", errors.New("unsupported mock command: " + name)
}

func (f *fakeLinuxRunner) ReadFile(path string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.files[path]
	if !ok {
		return nil, os.ErrNotExist
	}
	return append([]byte(nil), b...), nil
}

func (f *fakeLinuxRunner) WriteFile(path string, data []byte, _ os.FileMode) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[path] = append([]byte(nil), data...)
	return nil
}

func (f *fakeLinuxRunner) Remove(path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.files, path)
	return nil
}

func (f *fakeLinuxRunner) Stat(path string) (os.FileInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.files[path]; !ok {
		return nil, os.ErrNotExist
	}
	return nil, nil
}

func (f *fakeLinuxRunner) Env(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.envVars[key]
}

func TestLinuxBackendGNOMEEnableStatusAndRestore(t *testing.T) {
	runner := newFakeLinuxRunner()
	runner.bins["gsettings"] = true
	runner.envVars["XDG_CURRENT_DESKTOP"] = "ubuntu:GNOME"
	runner.gsettings["org.gnome.system.proxy|mode"] = "'none'"
	runner.gsettings["org.gnome.system.proxy|ignore-hosts"] = "['old.internal']"

	tmp := t.TempDir()
	b := newLinuxBackendWithRunner(filepath.Join(tmp, "backup.json"), filepath.Join(tmp, "proxy.env"), runner)
	mgr := &Manager{backend: b}

	if err := mgr.Enable("127.0.0.1:8080", []string{"<local>", "*.corp.lan"}); err != nil {
		t.Fatalf("Enable GNOME failed: %v", err)
	}

	st, err := mgr.Status()
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if !st.Enabled || st.Server != "127.0.0.1:8080" || st.Backend != "gnome" {
		t.Fatalf("unexpected GNOME status: %+v", st)
	}
	if !strings.Contains(st.Override, "*.corp.lan") || !strings.Contains(st.Override, "127.0.0.0/8") {
		t.Fatalf("expected mapped linux bypass in Override, got %q", st.Override)
	}
	if _, err := runner.ReadFile(filepath.Join(tmp, "proxy.env")); err != nil {
		t.Fatalf("expected proxy.env written: %v", err)
	}

	if err := mgr.Restore(); err != nil {
		t.Fatalf("Restore failed: %v", err)
	}
	st2, err := mgr.Status()
	if err != nil {
		t.Fatalf("Status after Restore: %v", err)
	}
	if st2.Enabled {
		t.Fatalf("expected GNOME proxy restored to disabled, got %+v", st2)
	}
	if got := runner.gsettings["org.gnome.system.proxy|ignore-hosts"]; got != "['old.internal']" {
		t.Fatalf("expected original ignore-hosts restored, got %q", got)
	}
}

func TestLinuxBackendKDEEnableAndRestore(t *testing.T) {
	runner := newFakeLinuxRunner()
	runner.bins["kwriteconfig6"] = true
	runner.bins["kreadconfig6"] = true
	runner.bins["dbus-send"] = true
	runner.envVars["XDG_CURRENT_DESKTOP"] = "KDE"
	runner.kde["ProxyType"] = "0"

	tmp := t.TempDir()
	b := newLinuxBackendWithRunner(filepath.Join(tmp, "backup.json"), filepath.Join(tmp, "proxy.env"), runner)
	mgr := &Manager{backend: b}

	if err := mgr.Enable("127.0.0.1:8888", []string{"<local>"}); err != nil {
		t.Fatalf("Enable KDE failed: %v", err)
	}
	st, err := mgr.Status()
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if !st.Enabled || st.Backend != "kde" || st.Server != "127.0.0.1:8888" {
		t.Fatalf("unexpected KDE status: %+v", st)
	}
	if got := runner.kde["socksProxy"]; got != "socks://127.0.0.1:8888" {
		t.Fatalf("kde socksProxy = %q, want socks://127.0.0.1:8888", got)
	}

	if err := mgr.Restore(); err != nil {
		t.Fatalf("Restore KDE failed: %v", err)
	}
	st2, err := mgr.Status()
	if err != nil {
		t.Fatalf("Status after KDE Restore: %v", err)
	}
	if st2.Enabled {
		t.Fatalf("expected KDE ProxyType restored to 0, got %+v", st2)
	}
}

func TestLinuxBackendUnsupportedWMReturnsHelpfulHintAndWritesEnv(t *testing.T) {
	runner := newFakeLinuxRunner()
	runner.envVars["XDG_CURRENT_DESKTOP"] = "sway"
	tmp := t.TempDir()
	envPath := filepath.Join(tmp, "proxy.env")
	b := newLinuxBackendWithRunner(filepath.Join(tmp, "backup.json"), envPath, runner)

	err := b.Enable("127.0.0.1:8080", nil)
	if err == nil || !strings.Contains(err.Error(), "trecta env") {
		t.Fatalf("expected helpful error mentioning 'trecta env', got %v", err)
	}
	raw, rerr := runner.ReadFile(envPath)
	if rerr != nil || !strings.Contains(string(raw), `http_proxy="http://127.0.0.1:8080"`) {
		t.Fatalf("expected proxy.env written on fallback, got (%q, %v)", string(raw), rerr)
	}
}

func TestFormatShellEnv(t *testing.T) {
	on, err := FormatShellEnv("127.0.0.1:8080", []string{"<local>"}, false)
	if err != nil {
		t.Fatalf("FormatShellEnv on: %v", err)
	}
	if !strings.Contains(on, `export http_proxy="http://127.0.0.1:8080"`) ||
		!strings.Contains(on, `export ALL_PROXY="socks5h://127.0.0.1:8080"`) {
		t.Fatalf("unexpected shell env output:\n%s", on)
	}
	off, err := FormatShellEnv("", nil, true)
	if err != nil || !strings.Contains(off, "unset http_proxy") {
		t.Fatalf("unexpected off shell env: %q, %v", off, err)
	}
}
