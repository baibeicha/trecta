package sysproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type linuxCmdRunner interface {
	LookPath(file string) (string, error)
	Run(ctx context.Context, name string, args ...string) (string, error)
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte, perm os.FileMode) error
	Remove(path string) error
	Stat(path string) (os.FileInfo, error)
	Env(key string) string
}

type linuxBackupState struct {
	Backend string            `json:"backend"` // "gnome", "kde", "mate"
	Schema  string            `json:"schema,omitempty"`
	GNOME   map[string]string `json:"gnome,omitempty"`
	KDE     map[string]string `json:"kde,omitempty"`
}

type linuxBackend struct {
	backupPath  string
	envFilePath string
	runner      linuxCmdRunner
}

func newLinuxBackendWithRunner(backupPath, envFilePath string, runner linuxCmdRunner) *linuxBackend {
	return &linuxBackend{
		backupPath:  backupPath,
		envFilePath: envFilePath,
		runner:      runner,
	}
}

func parseProxyHostPort(proxyAddr string) (host string, port int, err error) {
	raw := strings.TrimSpace(proxyAddr)
	if raw == "" {
		return "", 0, errors.New("sysproxy: proxyAddr must not be empty")
	}
	for _, pfx := range []string{"http://", "https://", "socks5h://", "socks5://", "socks://"} {
		raw = strings.TrimPrefix(raw, pfx)
	}
	if i := strings.IndexByte(raw, '/'); i >= 0 {
		raw = raw[:i]
	}
	h, pStr, splitErr := net.SplitHostPort(raw)
	if splitErr != nil {
		return "", 0, fmt.Errorf("sysproxy: parse proxy address %q: %w", proxyAddr, splitErr)
	}
	p, perr := strconv.Atoi(pStr)
	if perr != nil || p < 1 || p > 65535 {
		return "", 0, fmt.Errorf("sysproxy: invalid port in %q", proxyAddr)
	}
	h = strings.TrimSpace(h)
	if h == "" || h == "0.0.0.0" || h == "::" {
		h = "127.0.0.1"
	}
	return h, p, nil
}

func normalizeLinuxBypass(bypass []string) []string {
	var out []string
	seen := make(map[string]bool, len(bypass)+3)
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	for _, item := range bypass {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if strings.EqualFold(item, "<local>") {
			add("localhost")
			add("127.0.0.0/8")
			add("::1")
			continue
		}
		add(item)
	}
	add("localhost")
	add("127.0.0.0/8")
	add("::1")
	return out
}

func formatGSettingsIgnoreHosts(bypass []string) string {
	items := normalizeLinuxBypass(bypass)
	quoted := make([]string, len(items))
	for i, s := range items {
		escaped := strings.ReplaceAll(s, "\\", "\\\\")
		escaped = strings.ReplaceAll(escaped, "'", "\\'")
		quoted[i] = "'" + escaped + "'"
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func stripGSettingsQuotes(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		s = s[1 : len(s)-1]
	}
	return s
}

func parseGSettingsIgnoreHosts(raw string) []string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "@as []" || s == "[]" {
		return nil
	}
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		clean := stripGSettingsQuotes(p)
		if clean != "" {
			out = append(out, clean)
		}
	}
	return out
}

// FormatShellEnv formats POSIX shell commands (`export` or `unset`) for manual
// terminal or non-GNOME/KDE window-manager proxying via `eval $(trecta env)`.
func FormatShellEnv(proxyAddr string, bypass []string, off bool) (string, error) {
	if off {
		return strings.Join([]string{
			"unset http_proxy https_proxy all_proxy HTTP_PROXY HTTPS_PROXY ALL_PROXY no_proxy NO_PROXY",
		}, "\n") + "\n", nil
	}
	host, port, err := parseProxyHostPort(proxyAddr)
	if err != nil {
		return "", err
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	httpURL := "http://" + addr
	socksURL := "socks5h://" + addr
	noProxy := strings.Join(normalizeLinuxBypass(bypass), ",")
	lines := []string{
		fmt.Sprintf("export http_proxy=%q", httpURL),
		fmt.Sprintf("export https_proxy=%q", httpURL),
		fmt.Sprintf("export HTTP_PROXY=%q", httpURL),
		fmt.Sprintf("export HTTPS_PROXY=%q", httpURL),
		fmt.Sprintf("export all_proxy=%q", socksURL),
		fmt.Sprintf("export ALL_PROXY=%q", socksURL),
		fmt.Sprintf("export no_proxy=%q", noProxy),
		fmt.Sprintf("export NO_PROXY=%q", noProxy),
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func (b *linuxBackend) Enable(proxyAddr string, bypass []string) error {
	host, port, err := parseProxyHostPort(proxyAddr)
	if err != nil {
		return err
	}
	cleanBypass := normalizeLinuxBypass(bypass)

	if b.envFilePath != "" {
		if script, err := FormatShellEnv(net.JoinHostPort(host, strconv.Itoa(port)), cleanBypass, false); err == nil {
			_ = b.runner.WriteFile(b.envFilePath, []byte(script), 0o600)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	kind, schema, kWrite, kRead := b.detectDE(ctx)
	switch kind {
	case "kde":
		return b.enableKDE(ctx, kWrite, kRead, host, port, cleanBypass)
	case "gnome", "mate":
		return b.enableGNOME(ctx, schema, kind, host, port, cleanBypass)
	default:
		hint := "use `--tun` or run `eval $(trecta env)`"
		if b.envFilePath != "" {
			hint = fmt.Sprintf("shell env written to %s (run `eval $(trecta env)` or use `--tun`)", b.envFilePath)
		}
		return fmt.Errorf("sysproxy linux: no GNOME (gsettings) or KDE (kwriteconfig5/6) desktop proxy backend found (%s)", hint)
	}
}

func (b *linuxBackend) Restore() error {
	if b.envFilePath != "" {
		_ = b.runner.Remove(b.envFilePath)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	if b.backupPath != "" {
		if raw, err := b.runner.ReadFile(b.backupPath); err == nil {
			var st linuxBackupState
			if uerr := json.Unmarshal(raw, &st); uerr == nil {
				switch st.Backend {
				case "gnome", "mate":
					if err := b.restoreGNOME(ctx, st); err != nil {
						return err
					}
					_ = b.runner.Remove(b.backupPath)
					return nil
				case "kde":
					if err := b.restoreKDE(ctx, st); err != nil {
						return err
					}
					_ = b.runner.Remove(b.backupPath)
					return nil
				}
			}
		}
	}
	return b.Disable()
}

func (b *linuxBackend) Disable() error {
	if b.envFilePath != "" {
		_ = b.runner.Remove(b.envFilePath)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	kind, schema, kWrite, _ := b.detectDE(ctx)
	switch kind {
	case "kde":
		if _, err := b.runner.Run(ctx, kWrite, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", "ProxyType", "0"); err != nil {
			return fmt.Errorf("sysproxy linux kde disable: %w", err)
		}
		b.notifyKIO(ctx)
		return nil
	case "gnome", "mate":
		if _, err := b.runner.Run(ctx, "gsettings", "set", schema, "mode", "none"); err != nil {
			return fmt.Errorf("sysproxy linux gnome disable: %w", err)
		}
		return nil
	default:
		return ErrUnsupported
	}
}

func (b *linuxBackend) Status() (Status, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	kind, schema, _, kRead := b.detectDE(ctx)
	switch kind {
	case "kde":
		pType, _ := b.runner.Run(ctx, kRead, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", "ProxyType")
		httpP, _ := b.runner.Run(ctx, kRead, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", "httpProxy")
		noP, _ := b.runner.Run(ctx, kRead, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", "NoProxyFor")
		enabled := strings.TrimSpace(pType) == "1"
		srv := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(httpP), "http://"), "https://")
		return Status{
			Enabled:  enabled,
			Server:   srv,
			Override: strings.TrimSpace(noP),
			Backend:  "kde",
		}, nil
	case "gnome", "mate":
		modeOut, err := b.runner.Run(ctx, "gsettings", "get", schema, "mode")
		if err != nil {
			return Status{}, fmt.Errorf("sysproxy linux gnome status: %w", err)
		}
		mode := stripGSettingsQuotes(modeOut)
		hostOut, _ := b.runner.Run(ctx, "gsettings", "get", schema+".http", "host")
		portOut, _ := b.runner.Run(ctx, "gsettings", "get", schema, "ignore-hosts")
		pNumOut, _ := b.runner.Run(ctx, "gsettings", "get", schema+".http", "port")
		host := stripGSettingsQuotes(hostOut)
		portStr := strings.TrimSpace(pNumOut)
		srv := host
		if host != "" && portStr != "" && portStr != "0" {
			srv = net.JoinHostPort(host, portStr)
		}
		return Status{
			Enabled:  mode == "manual",
			Server:   srv,
			Override: strings.Join(parseGSettingsIgnoreHosts(portOut), ","),
			Backend:  kind,
		}, nil
	default:
		return Status{Backend: "unsupported"}, ErrUnsupported
	}
}

func (b *linuxBackend) detectDE(ctx context.Context) (kind, schema, kWrite, kRead string) {
	desktop := strings.ToLower(b.runner.Env("XDG_CURRENT_DESKTOP") + " " + b.runner.Env("DESKTOP_SESSION"))

	findKDE := func() (string, string, bool) {
		for _, pair := range [][2]string{{"kwriteconfig6", "kreadconfig6"}, {"kwriteconfig5", "kreadconfig5"}} {
			if _, err := b.runner.LookPath(pair[0]); err == nil {
				if _, err := b.runner.LookPath(pair[1]); err == nil {
					return pair[0], pair[1], true
				}
			}
		}
		return "", "", false
	}

	findGNOME := func() (string, string, bool) {
		if _, err := b.runner.LookPath("gsettings"); err != nil {
			return "", "", false
		}
		schemas := []struct{ kind, id string }{
			{"gnome", "org.gnome.system.proxy"},
			{"mate", "org.mate.system.proxy"},
		}
		if strings.Contains(desktop, "mate") {
			schemas = []struct{ kind, id string }{
				{"mate", "org.mate.system.proxy"},
				{"gnome", "org.gnome.system.proxy"},
			}
		}
		for _, sc := range schemas {
			if out, err := b.runner.Run(ctx, "gsettings", "writable", sc.id, "mode"); err == nil && strings.Contains(strings.ToLower(out), "true") {
				return sc.kind, sc.id, true
			}
		}
		return "", "", false
	}

	if strings.Contains(desktop, "kde") || strings.Contains(desktop, "plasma") {
		if kw, kr, ok := findKDE(); ok {
			return "kde", "", kw, kr
		}
	}
	if k, sc, ok := findGNOME(); ok {
		return k, sc, "", ""
	}
	if kw, kr, ok := findKDE(); ok {
		return "kde", "", kw, kr
	}
	return "", "", "", ""
}

func (b *linuxBackend) enableGNOME(ctx context.Context, schema, kind, host string, port int, bypass []string) error {
	if b.backupPath != "" {
		if _, err := b.runner.Stat(b.backupPath); errors.Is(err, os.ErrNotExist) {
			snap := map[string]string{}
			keys := [][2]string{
				{schema, "mode"},
				{schema, "ignore-hosts"},
				{schema + ".http", "host"},
				{schema + ".http", "port"},
				{schema + ".https", "host"},
				{schema + ".https", "port"},
				{schema + ".socks", "host"},
				{schema + ".socks", "port"},
			}
			for _, kv := range keys {
				if v, err := b.runner.Run(ctx, "gsettings", "get", kv[0], kv[1]); err == nil {
					snap[kv[0]+"|"+kv[1]] = strings.TrimSpace(v)
				}
			}
			raw, _ := json.MarshalIndent(linuxBackupState{
				Backend: kind,
				Schema:  schema,
				GNOME:   snap,
			}, "", "  ")
			_ = b.runner.WriteFile(b.backupPath, raw, 0o600)
		}
	}

	portStr := strconv.Itoa(port)
	cmds := [][3]string{
		{schema, "mode", "manual"},
		{schema + ".http", "host", host},
		{schema + ".http", "port", portStr},
		{schema + ".https", "host", host},
		{schema + ".https", "port", portStr},
		{schema + ".socks", "host", host},
		{schema + ".socks", "port", portStr},
		{schema, "ignore-hosts", formatGSettingsIgnoreHosts(bypass)},
	}
	for _, c := range cmds {
		if _, err := b.runner.Run(ctx, "gsettings", "set", c[0], c[1], c[2]); err != nil {
			return fmt.Errorf("sysproxy linux gsettings set %s %s: %w", c[0], c[1], err)
		}
	}
	return nil
}

func (b *linuxBackend) restoreGNOME(ctx context.Context, st linuxBackupState) error {
	schema := st.Schema
	if schema == "" {
		schema = "org.gnome.system.proxy"
	}
	for composite, rawVal := range st.GNOME {
		sc, key, ok := strings.Cut(composite, "|")
		if !ok {
			continue
		}
		val := strings.TrimSpace(rawVal)
		if key != "ignore-hosts" {
			val = stripGSettingsQuotes(val)
		}
		if val == "" {
			continue
		}
		_, _ = b.runner.Run(ctx, "gsettings", "set", sc, key, val)
	}
	if _, hasMode := st.GNOME[schema+"|mode"]; !hasMode {
		if _, err := b.runner.Run(ctx, "gsettings", "set", schema, "mode", "none"); err != nil {
			return err
		}
	}
	return nil
}

func (b *linuxBackend) enableKDE(ctx context.Context, kWrite, kRead, host string, port int, bypass []string) error {
	if b.backupPath != "" {
		if _, err := b.runner.Stat(b.backupPath); errors.Is(err, os.ErrNotExist) {
			snap := map[string]string{}
			for _, key := range []string{"ProxyType", "httpProxy", "httpsProxy", "socksProxy", "NoProxyFor"} {
				v, err := b.runner.Run(ctx, kRead, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", key)
				if err == nil {
					snap[key] = strings.TrimSpace(v)
				}
			}
			raw, _ := json.MarshalIndent(linuxBackupState{
				Backend: "kde",
				KDE:     snap,
			}, "", "  ")
			_ = b.runner.WriteFile(b.backupPath, raw, 0o600)
		}
	}

	addr := net.JoinHostPort(host, strconv.Itoa(port))
	pairs := [][2]string{
		{"ProxyType", "1"},
		{"httpProxy", "http://" + addr},
		{"httpsProxy", "http://" + addr},
		{"socksProxy", "socks://" + addr},
		{"NoProxyFor", strings.Join(bypass, ",")},
	}
	for _, p := range pairs {
		if _, err := b.runner.Run(ctx, kWrite, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", p[0], p[1]); err != nil {
			return fmt.Errorf("sysproxy linux kde write %s: %w", p[0], err)
		}
	}
	b.notifyKIO(ctx)
	return nil
}

func (b *linuxBackend) restoreKDE(ctx context.Context, st linuxBackupState) error {
	_, _, kWrite, _ := b.detectDE(ctx)
	if kWrite == "" {
		for _, cand := range []string{"kwriteconfig6", "kwriteconfig5"} {
			if _, err := b.runner.LookPath(cand); err == nil {
				kWrite = cand
				break
			}
		}
	}
	if kWrite == "" {
		return ErrUnsupported
	}
	for _, key := range []string{"httpProxy", "httpsProxy", "socksProxy", "NoProxyFor", "ProxyType"} {
		val := st.KDE[key]
		if val == "" && key == "ProxyType" {
			val = "0"
		}
		if val == "" {
			_, _ = b.runner.Run(ctx, kWrite, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", key, "--delete")
		} else {
			_, _ = b.runner.Run(ctx, kWrite, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", key, val)
		}
	}
	b.notifyKIO(ctx)
	return nil
}

func (b *linuxBackend) notifyKIO(ctx context.Context) {
	if _, err := b.runner.LookPath("dbus-send"); err == nil {
		_, _ = b.runner.Run(ctx, "dbus-send", "--type=signal", "/KIO/Scheduler", "org.kde.KIO.Scheduler.reparseSlaveConfiguration", "string:")
		return
	}
	for _, qd := range []string{"qdbus6", "qdbus"} {
		if _, err := b.runner.LookPath(qd); err == nil {
			_, _ = b.runner.Run(ctx, qd, "org.kde.kio.Scheduler", "/KIO/Scheduler", "reparseSlaveConfiguration", "")
			return
		}
	}
}

func defaultLinuxConfigPaths(homeDir string) (backupPath, envPath string) {
	if homeDir == "" {
		homeDir = os.TempDir()
	}
	dir := filepath.Join(homeDir, ".config", "trecta")
	return filepath.Join(dir, "sysproxy-backup.json"), filepath.Join(dir, "proxy.env")
}
