package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/baibeicha/trecta/internal/daemon"
)

const (
	envDaemonChild    = "TRECTA_DAEMON_CHILD"
	envDaemonReady    = "TRECTA_DAEMON_READY_FILE"
	envDaemonPIDFile  = "TRECTA_DAEMON_PID_FILE"
	envDaemonLogFile  = "TRECTA_DAEMON_LOG_FILE"
	envShutdownToken  = "TRECTA_SHUTDOWN_TOKEN"
	envRunDir         = "TRECTA_RUN_DIR"
	daemonStartWait   = 30 * time.Second
	shutdownTokenHead = "X-Trecta-Token"
)

type daemonPIDState struct {
	PID       int       `json:"pid"`
	Admin     string    `json:"admin"`
	Listen    []string  `json:"listen,omitempty"`
	Config    string    `json:"config,omitempty"`
	Log       string    `json:"log,omitempty"`
	PIDFile   string    `json:"pid_file,omitempty"`
	Token     string    `json:"token,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

type daemonReadySignal struct {
	OK    bool            `json:"ok"`
	Error string          `json:"error,omitempty"`
	State *daemonPIDState `json:"state,omitempty"`
}

func defaultRuntimeDir() string {
	if d := strings.TrimSpace(os.Getenv(envRunDir)); d != "" {
		return d
	}
	if uc, err := os.UserCacheDir(); err == nil && strings.TrimSpace(uc) != "" {
		return filepath.Join(uc, "trecta")
	}
	return filepath.Join(os.TempDir(), "trecta")
}

func resolveDaemonPaths(pidFlag, logFlag string) (pidPath, logPath string, err error) {
	base := defaultRuntimeDir()
	pidPath = strings.TrimSpace(pidFlag)
	if pidPath == "" {
		pidPath = filepath.Join(base, "trecta.pid")
	} else {
		pidPath, err = filepath.Abs(pidPath)
		if err != nil {
			return "", "", fmt.Errorf("resolve pid file path: %w", err)
		}
	}

	logPath = strings.TrimSpace(logFlag)
	if logPath == "" {
		logPath = filepath.Join(base, "trecta.log")
	} else {
		logPath, err = filepath.Abs(logPath)
		if err != nil {
			return "", "", fmt.Errorf("resolve log file path: %w", err)
		}
	}
	return pidPath, logPath, nil
}

func directLocalHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: nil,
		},
	}
}

func normalizeAdminConnectAddr(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "127.0.0.1:9091"
	}
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimPrefix(s, "https://")
	if idx := strings.IndexByte(s, '/'); idx >= 0 {
		s = s[:idx]
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		if strings.HasPrefix(s, ":") {
			return "127.0.0.1" + s
		}
		return s
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return net.JoinHostPort(host, port)
}

func controlBaseURL(raw string) string {
	return "http://" + normalizeAdminConnectAddr(raw)
}

func readPIDState(path string) (daemonPIDState, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return daemonPIDState{}, false, nil
		}
		return daemonPIDState{}, false, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return daemonPIDState{}, false, nil
	}
	if strings.HasPrefix(trimmed, "{") {
		var st daemonPIDState
		if err := json.Unmarshal([]byte(trimmed), &st); err != nil {
			return daemonPIDState{}, true, err
		}
		st.PIDFile = path
		return st, true, nil
	}
	if pid, err := strconv.Atoi(trimmed); err == nil && pid > 0 {
		return daemonPIDState{PID: pid, PIDFile: path}, true, nil
	}
	return daemonPIDState{}, true, fmt.Errorf("unrecognized pid file format in %q", path)
}

func writeAtomicJSON(path string, v any, perm os.FileMode) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func removePIDFileIfOwned(path string, pid int) {
	if strings.TrimSpace(path) == "" || pid <= 0 {
		return
	}
	st, exists, err := readPIDState(path)
	if !exists || err != nil {
		return
	}
	if st.PID == pid {
		_ = os.Remove(path)
	}
}

func probeControlHealth(adminAddr string, timeout time.Duration) (daemon.BackendHealthStatus, bool) {
	client := directLocalHTTPClient(timeout)
	resp, err := client.Get(controlBaseURL(adminAddr) + "/api/v1/health")
	if err != nil {
		return daemon.BackendHealthStatus{}, false
	}
	defer func() { _ = resp.Body.Close() }()
	var hs daemon.BackendHealthStatus
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&hs); err != nil {
		return daemon.BackendHealthStatus{}, false
	}
	return hs, resp.StatusCode == http.StatusOK || len(hs.Checks) > 0 || hs.PID > 0
}

func fetchControlSettings(adminAddr string, timeout time.Duration) (daemon.SettingsSnapshot, bool) {
	client := directLocalHTTPClient(timeout)
	resp, err := client.Get(controlBaseURL(adminAddr) + "/api/v1/settings")
	if err != nil {
		return daemon.SettingsSnapshot{}, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return daemon.SettingsSnapshot{}, false
	}
	var snap daemon.SettingsSnapshot
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&snap); err != nil {
		return daemon.SettingsSnapshot{}, false
	}
	return snap, true
}

func stripDaemonFlag(args []string) []string {
	valueFlags := map[string]bool{
		"-config": true, "--config": true,
		"-env": true, "--env": true,
		"-listen": true, "--listen": true,
		"-admin": true, "--admin": true,
		"-vcr-mode": true, "--vcr-mode": true,
		"-vcr-db": true, "--vcr-db": true,
		"-pid-file": true, "--pid-file": true,
		"-log-file": true, "--log-file": true,
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			out = append(out, args[i:]...)
			break
		}
		if a == "-d" || a == "--d" || a == "-daemon" || a == "--daemon" ||
			strings.HasPrefix(a, "-d=") || strings.HasPrefix(a, "--d=") ||
			strings.HasPrefix(a, "-daemon=") || strings.HasPrefix(a, "--daemon=") {
			continue
		}
		out = append(out, a)
		if valueFlags[a] && i+1 < len(args) {
			i++
			out = append(out, args[i])
		}
	}
	return out
}

func randomHexToken(byteLen int) string {
	buf := make([]byte, byteLen)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func writeReadyOK(readyPath string, st *daemonPIDState) {
	if strings.TrimSpace(readyPath) == "" {
		return
	}
	_ = writeAtomicJSON(readyPath, daemonReadySignal{OK: true, State: st}, 0o600)
}

func writeReadyErr(readyPath string, err error) {
	if strings.TrimSpace(readyPath) == "" || err == nil {
		return
	}
	_ = writeAtomicJSON(readyPath, daemonReadySignal{OK: false, Error: err.Error()}, 0o600)
}

func readTailLines(path string, maxLines int) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func spawnDetachedServe(rawArgs []string, flags daemonFlags) error {
	st, _, err := ensureDetachedDaemon(rawArgs, flags, false)
	if err != nil {
		return err
	}
	printDaemonStarted(st)
	return nil
}

func printDaemonStarted(st daemonPIDState) {
	fmt.Println("trecta daemon started")
	fmt.Printf("  PID:      %d\n", st.PID)
	if len(st.Listen) > 0 {
		fmt.Printf("  Listen:   %s\n", strings.Join(st.Listen, ", "))
	}
	if st.Admin != "" {
		fmt.Printf("  Admin:    %s\n", controlBaseURL(st.Admin))
	}
	if st.Config != "" {
		fmt.Printf("  Config:   %s\n", st.Config)
	}
	if st.Log != "" {
		fmt.Printf("  Log:      %s\n", st.Log)
	}
	if st.PIDFile != "" {
		fmt.Printf("  PIDFile:  %s\n", st.PIDFile)
	}
}

func ensureDetachedDaemon(rawArgs []string, flags daemonFlags, reuseIfRunning bool) (daemonPIDState, bool, error) {
	pidPath, logPath, err := resolveDaemonPaths(flags.pidFile, flags.logFile)
	if err != nil {
		return daemonPIDState{}, false, err
	}

	if existing, exists, readErr := readPIDState(pidPath); exists && readErr == nil && existing.PID > 0 {
		if isProcessAlive(existing.PID) {
			if existing.Admin == "" {
				if reuseIfRunning {
					return existing, true, nil
				}
				return daemonPIDState{}, false, fmt.Errorf("trecta daemon already running (pid=%d, pid_file=%s); stop it with 'trecta stop'", existing.PID, pidPath)
			}
			if _, ok := probeControlHealth(existing.Admin, 600*time.Millisecond); ok {
				if reuseIfRunning {
					return existing, true, nil
				}
				return daemonPIDState{}, false, fmt.Errorf("trecta daemon already running (pid=%d, admin=%s); stop it with 'trecta stop'", existing.PID, controlBaseURL(existing.Admin))
			}
		}
		_ = os.Remove(pidPath)
	} else if reuseIfRunning {
		probeAddr := "127.0.0.1:9091"
		if flags.adminSet && strings.TrimSpace(flags.adminAddr) != "" {
			probeAddr = flags.adminAddr
		}
		if hs, ok := probeControlHealth(probeAddr, 500*time.Millisecond); ok && hs.PID > 0 {
			return daemonPIDState{
				PID:    hs.PID,
				Admin:  probeAddr,
				Listen: append([]string(nil), hs.Listeners...),
			}, true, nil
		}
	}

	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return daemonPIDState{}, false, fmt.Errorf("create log dir: %w", err)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return daemonPIDState{}, false, fmt.Errorf("open log file %q: %w", logPath, err)
	}
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		_ = logFile.Close()
		return daemonPIDState{}, false, fmt.Errorf("open %s: %w", os.DevNull, err)
	}

	readyPath := filepath.Join(os.TempDir(), fmt.Sprintf("trecta-ready-%d-%s.json", os.Getpid(), randomHexToken(6)))
	_ = os.Remove(readyPath)
	defer func() { _ = os.Remove(readyPath) }()

	exe, err := os.Executable()
	if err != nil {
		_ = logFile.Close()
		_ = devNull.Close()
		return daemonPIDState{}, false, fmt.Errorf("locate executable: %w", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}

	token := randomHexToken(16)
	childArgs := append([]string{"serve"}, stripDaemonFlag(rawArgs)...)
	childEnv := append([]string(nil), os.Environ()...)
	childEnv = append(childEnv,
		envDaemonChild+"=1",
		envDaemonReady+"="+readyPath,
		envDaemonPIDFile+"="+pidPath,
		envDaemonLogFile+"="+logPath,
		envShutdownToken+"="+token,
	)

	cmd, err := startDetachedCommand(func() *exec.Cmd {
		c := exec.Command(exe, childArgs...)
		c.Dir = cwd
		c.Env = childEnv
		c.Stdin = devNull
		c.Stdout = logFile
		c.Stderr = logFile
		return c
	})
	_ = logFile.Close()
	_ = devNull.Close()
	if err != nil {
		return daemonPIDState{}, false, fmt.Errorf("start background trecta serve: %w", err)
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	deadline := time.NewTimer(daemonStartWait)
	defer deadline.Stop()
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()

	checkReady := func() (*daemonReadySignal, bool) {
		raw, rerr := os.ReadFile(readyPath)
		if rerr != nil || len(raw) == 0 {
			return nil, false
		}
		var sig daemonReadySignal
		if json.Unmarshal(raw, &sig) != nil {
			return nil, false
		}
		return &sig, true
	}

	for {
		if sig, ready := checkReady(); ready {
			if !sig.OK {
				msg := sig.Error
				if msg == "" {
					msg = "background daemon failed to start"
				}
				return daemonPIDState{}, false, errors.New(msg)
			}
			var st daemonPIDState
			if sig.State != nil {
				st = *sig.State
			} else {
				st = daemonPIDState{PID: cmd.Process.Pid, Log: logPath, PIDFile: pidPath}
			}
			if st.Log == "" {
				st.Log = logPath
			}
			if st.PIDFile == "" {
				st.PIDFile = pidPath
			}
			return st, false, nil
		}

		select {
		case waitErr := <-waitCh:
			if sig, ready := checkReady(); ready && !sig.OK && sig.Error != "" {
				return daemonPIDState{}, false, fmt.Errorf("%s (log: %s)", sig.Error, logPath)
			}
			tail := readTailLines(logPath, 8)
			if tail != "" {
				return daemonPIDState{}, false, fmt.Errorf("background daemon exited prematurely (%v); log (%s):\n%s", waitErr, logPath, tail)
			}
			return daemonPIDState{}, false, fmt.Errorf("background daemon exited prematurely (%v); see log: %s", waitErr, logPath)
		case <-deadline.C:
			tail := readTailLines(logPath, 8)
			if tail != "" {
				return daemonPIDState{}, false, fmt.Errorf("timed out waiting for background daemon startup; log (%s):\n%s", logPath, tail)
			}
			return daemonPIDState{}, false, fmt.Errorf("timed out waiting for background daemon startup (log: %s)", logPath)
		case <-ticker.C:
		}
	}
}

func resolveTUIControlURL(adminFlag string, adminSet bool, pidFlag string) string {
	if adminSet && strings.TrimSpace(adminFlag) != "" {
		raw := strings.TrimSpace(adminFlag)
		if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
			return strings.TrimRight(raw, "/")
		}
		return controlBaseURL(raw)
	}
	if pidPath, _, err := resolveDaemonPaths(pidFlag, ""); err == nil {
		if st, exists, rerr := readPIDState(pidPath); exists && rerr == nil && st.PID > 0 && isProcessAlive(st.PID) && strings.TrimSpace(st.Admin) != "" {
			return controlBaseURL(st.Admin)
		}
	}
	return "http://127.0.0.1:9091"
}

func runStop(args []string) error {
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	pidFlag := fs.String("pid-file", "", "PID state file path")
	adminFlag := fs.String("admin", "", "Control API address (for stopping without PID file)")
	timeoutFlag := fs.Duration("timeout", 15*time.Second, "maximum wait for graceful shutdown")
	forceFlag := fs.Bool("force", false, "force terminate process if graceful HTTP/SIGTERM shutdown fails")
	if err := fs.Parse(args); err != nil {
		return err
	}

	pidPath, _, err := resolveDaemonPaths(*pidFlag, "")
	if err != nil {
		return err
	}
	st, hasPIDFile, err := readPIDState(pidPath)
	if err != nil {
		return fmt.Errorf("read pid file %q: %w", pidPath, err)
	}

	explicitAdmin := strings.TrimSpace(*adminFlag)
	adminAddr := explicitAdmin
	if adminAddr == "" {
		adminAddr = strings.TrimSpace(st.Admin)
	}

	if hasPIDFile && st.PID > 0 && !isProcessAlive(st.PID) {
		_ = os.Remove(pidPath)
		if explicitAdmin == "" {
			fmt.Printf("removed stale pid file %s (process %d no longer running)\n", pidPath, st.PID)
			return nil
		}
		hasPIDFile = false
		st.PID = 0
	}

	if !hasPIDFile && adminAddr == "" {
		if _, ok := probeControlHealth("127.0.0.1:9091", 500*time.Millisecond); ok {
			adminAddr = "127.0.0.1:9091"
		} else {
			fmt.Println("trecta is not running")
			return nil
		}
	}

	var httpErr error
	if adminAddr != "" {
		req, rerr := http.NewRequest(http.MethodPost, controlBaseURL(adminAddr)+"/api/v1/shutdown", nil)
		if rerr != nil {
			httpErr = rerr
		} else {
			if st.Token != "" {
				req.Header.Set(shutdownTokenHead, st.Token)
			}
			client := directLocalHTTPClient(3 * time.Second)
			resp, derr := client.Do(req)
			if derr != nil {
				httpErr = derr
			} else {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					httpErr = fmt.Errorf("POST /api/v1/shutdown returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
				}
			}
		}
	}

	waitTimeout := *timeoutFlag
	if waitTimeout <= 0 {
		waitTimeout = 15 * time.Second
	}

	if st.PID > 0 {
		exited := waitForProcessExit(st.PID, waitTimeout)
		if !exited && (httpErr != nil || *forceFlag) {
			if runtime.GOOS != "windows" || *forceFlag {
				if serr := signalProcessTerminate(st.PID); serr == nil {
					exited = waitForProcessExit(st.PID, 3*time.Second)
				}
			}
		}
		if !exited {
			if httpErr != nil {
				return fmt.Errorf("stop pid %d failed (%v); retry with --force or terminate process manually", st.PID, httpErr)
			}
			return fmt.Errorf("timed out waiting for trecta pid %d to exit", st.PID)
		}
		removePIDFileIfOwned(pidPath, st.PID)
		fmt.Printf("trecta stopped (pid=%d)\n", st.PID)
		return nil
	}

	if httpErr != nil {
		return httpErr
	}
	fmt.Printf("trecta shutdown requested (%s)\n", controlBaseURL(adminAddr))
	return nil
}

func waitForProcessExit(pid int, timeout time.Duration) bool {
	if pid <= 0 || !isProcessAlive(pid) {
		return true
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		if !isProcessAlive(pid) {
			return true
		}
	}
	return !isProcessAlive(pid)
}

type cliStatusReport struct {
	Running   bool                        `json:"running"`
	PID       int                         `json:"pid,omitempty"`
	Admin     string                      `json:"admin,omitempty"`
	Listen    []string                    `json:"listen,omitempty"`
	Mode      string                      `json:"mode,omitempty"`
	Config    string                      `json:"config,omitempty"`
	Log       string                      `json:"log,omitempty"`
	PIDFile   string                      `json:"pid_file,omitempty"`
	StartedAt *time.Time                  `json:"started_at,omitempty"`
	Health    *daemon.BackendHealthStatus `json:"health,omitempty"`
	SysProxy  bool                        `json:"sysproxy,omitempty"`
	TUN       bool                        `json:"tun,omitempty"`
}

func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	pidFlag := fs.String("pid-file", "", "PID state file path")
	adminFlag := fs.String("admin", "", "Control API address")
	jsonFlag := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}

	pidPath, defaultLog, err := resolveDaemonPaths(*pidFlag, "")
	if err != nil {
		return err
	}

	st, hasPIDFile, err := readPIDState(pidPath)
	if err != nil {
		return fmt.Errorf("read pid file %q: %w", pidPath, err)
	}

	pidAlive := hasPIDFile && st.PID > 0 && isProcessAlive(st.PID)
	adminAddr := strings.TrimSpace(*adminFlag)
	if adminAddr == "" {
		adminAddr = strings.TrimSpace(st.Admin)
	}
	if adminAddr == "" {
		adminAddr = "127.0.0.1:9091"
	}

	healthSnap, apiReachable := probeControlHealth(adminAddr, 1200*time.Millisecond)
	settingsSnap, hasSettings := fetchControlSettings(adminAddr, 1200*time.Millisecond)

	rep := cliStatusReport{
		Running: pidAlive || apiReachable,
		Admin:   controlBaseURL(adminAddr),
		PIDFile: pidPath,
	}
	if pidAlive {
		rep.PID = st.PID
		rep.Listen = append([]string(nil), st.Listen...)
		rep.Config = st.Config
		rep.Log = st.Log
		if !st.StartedAt.IsZero() {
			t := st.StartedAt
			rep.StartedAt = &t
		}
	}
	if rep.Log == "" {
		rep.Log = defaultLog
	}
	if apiReachable {
		rep.Health = &healthSnap
		rep.TUN = healthSnap.TUNActive
		rep.SysProxy = healthSnap.SysProxyActive
		if rep.PID == 0 && healthSnap.PID > 0 {
			rep.PID = healthSnap.PID
		}
		if len(rep.Listen) == 0 && len(healthSnap.Listeners) > 0 {
			rep.Listen = append([]string(nil), healthSnap.Listeners...)
		}
		if healthSnap.Mode != "" {
			rep.Mode = healthSnap.Mode
		}
	}
	if hasSettings {
		if settingsSnap.ConfigPath != "" {
			rep.Config = settingsSnap.ConfigPath
		}
		if settingsSnap.Mode != "" {
			rep.Mode = settingsSnap.Mode
		}
		if len(rep.Listen) == 0 {
			for _, ln := range settingsSnap.Listeners {
				if a := strings.TrimSpace(ln.Listen); a != "" {
					rep.Listen = append(rep.Listen, a)
				}
			}
		}
	}
	if !rep.Running && hasPIDFile && !pidAlive {
		_ = os.Remove(pidPath)
	}

	if *jsonFlag {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}

	stateLabel := "stopped"
	if rep.Running {
		stateLabel = "running"
	}
	fmt.Printf("Status:   %s\n", stateLabel)
	if rep.PID > 0 {
		fmt.Printf("PID:      %d\n", rep.PID)
	}
	if rep.Running {
		fmt.Printf("Admin:    %s\n", rep.Admin)
		if len(rep.Listen) > 0 {
			fmt.Printf("Listen:   %s\n", strings.Join(rep.Listen, ", "))
		}
		if rep.Mode != "" {
			fmt.Printf("Mode:     %s\n", rep.Mode)
		}
		fmt.Printf("TUN:      %v\n", rep.TUN)
		fmt.Printf("SysProxy: %v\n", rep.SysProxy)
		if rep.Health != nil {
			healthText := "degraded"
			if rep.Health.Healthy {
				healthText = "healthy"
			}
			fmt.Printf("Health:   %s\n", healthText)
		}
	}
	if rep.Config != "" {
		fmt.Printf("Config:   %s\n", rep.Config)
	}
	fmt.Printf("PIDFile:  %s\n", rep.PIDFile)
	fmt.Printf("Log:      %s\n", rep.Log)
	return nil
}

// runCLIContext Helper placeholder so context import remains cleanly used in future extensions.
var _ context.Context
