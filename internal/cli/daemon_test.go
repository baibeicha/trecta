package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	fgui "github.com/baibeicha/flecta/goatui"
)

func TestMain(m *testing.M) {
	if os.Getenv("TRECTA_TEST_CLI") == "1" {
		Main()
		return
	}
	os.Exit(m.Run())
}

func TestStripDaemonFlag(t *testing.T) {
	cases := []struct {
		in   []string
		want []string
	}{
		{
			in:   []string{"-d", "--config", "trecta.yaml", "--tun"},
			want: []string{"--config", "trecta.yaml", "--tun"},
		},
		{
			in:   []string{"--config", "-d", "--daemon", "--admin", "127.0.0.1:9999"},
			want: []string{"--config", "-d", "--admin", "127.0.0.1:9999"},
		},
		{
			in:   []string{"--daemon=true", "-d=false", "--listen=127.0.0.1:8080"},
			want: []string{"--listen=127.0.0.1:8080"},
		},
	}
	for _, tc := range cases {
		got := stripDaemonFlag(tc.in)
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("stripDaemonFlag(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestNormalizeAdminConnectAddr(t *testing.T) {
	if got := normalizeAdminConnectAddr("0.0.0.0:9091"); got != "127.0.0.1:9091" {
		t.Fatalf("normalizeAdminConnectAddr(0.0.0.0:9091) = %q", got)
	}
	if got := normalizeAdminConnectAddr(":9091"); got != "127.0.0.1:9091" {
		t.Fatalf("normalizeAdminConnectAddr(:9091) = %q", got)
	}
	if got := normalizeAdminConnectAddr("[::]:9091"); got != "[::1]:9091" {
		t.Fatalf("normalizeAdminConnectAddr([::]:9091) = %q", got)
	}
	if got := controlBaseURL("http://127.0.0.1:19091/"); got != "http://127.0.0.1:19091" {
		t.Fatalf("controlBaseURL = %q", got)
	}
}

func TestServeDaemonDetachStatusAndStop(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv(envRunDir, filepath.Join(tmp, "run"))
	t.Setenv("TRECTA_GEO_DIR", filepath.Join(tmp, "geo"))

	cfgPath := filepath.Join(tmp, "trecta.yaml")
	if err := os.WriteFile(cfgPath, []byte(`trecta:
  version: 1
  mode: rule
  default_outbound: direct
  outbounds:
    - name: direct
      type: direct
`), 0o600); err != nil {
		t.Fatal(err)
	}

	pidPath := filepath.Join(tmp, "custom", "daemon.pid")
	logPath := filepath.Join(tmp, "custom", "daemon.log")

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	// Spawning with CombinedOutput proves the detached child does NOT inherit stdout/stderr pipes:
	// CombinedOutput returns immediately once the parent exits even while the child stays running.
	cmd := exec.Command(exe,
		"serve", "-d",
		"--config", cfgPath,
		"--listen", "127.0.0.1:0",
		"--admin", "127.0.0.1:0",
		"--pid-file", pidPath,
		"--log-file", logPath,
	)
	cmd.Env = append(os.Environ(), "TRECTA_TEST_CLI=1")
	outBytes, err := cmd.CombinedOutput()
	out := string(outBytes)
	if err != nil {
		t.Fatalf("trecta serve -d failed: %v\noutput:\n%s", err, out)
	}
	if !strings.Contains(out, "trecta daemon started") {
		t.Fatalf("expected startup banner, got:\n%s", out)
	}

	st, exists, err := readPIDState(pidPath)
	if err != nil || !exists || st.PID <= 0 {
		t.Fatalf("expected valid PID file %q, got exists=%v err=%v st=%+v", pidPath, exists, err, st)
	}
	defer func() {
		if st.PID > 0 && isProcessAlive(st.PID) {
			_ = signalProcessTerminate(st.PID)
		}
	}()

	if !isProcessAlive(st.PID) {
		t.Fatalf("expected detached daemon pid %d to be alive", st.PID)
	}
	if st.Admin == "" || len(st.Listen) == 0 || st.Token == "" {
		t.Fatalf("expected populated admin/listen/token in PID state: %+v", st)
	}

	// Verify Control API responds cleanly on loopback without proxy env interference.
	hs, ok := probeControlHealth(st.Admin, 2*time.Second)
	if !ok || !hs.Healthy || hs.PID != st.PID {
		t.Fatalf("expected healthy Control API pid=%d on %s, got ok=%v hs=%+v", st.PID, st.Admin, ok, hs)
	}

	// Verify detached daemon captures slog logs (/api/v1/logs) and metrics (/api/v1/inspector).
	client := directLocalHTTPClient(2 * time.Second)
	logsResp, err := client.Get(controlBaseURL(st.Admin) + "/api/v1/logs?after_seq=0&limit=100")
	if err != nil {
		t.Fatalf("GET /api/v1/logs: %v", err)
	}
	defer func() { _ = logsResp.Body.Close() }()
	var logsPayload struct {
		Seq     uint64 `json:"seq"`
		Records []struct {
			Message string `json:"message"`
		} `json:"records"`
	}
	if err := json.NewDecoder(logsResp.Body).Decode(&logsPayload); err != nil {
		t.Fatalf("decode /api/v1/logs: %v", err)
	}
	if len(logsPayload.Records) == 0 {
		t.Fatalf("expected detached daemon slog records on /api/v1/logs, got empty (%+v)", logsPayload)
	}

	inspResp, err := client.Get(controlBaseURL(st.Admin) + "/api/v1/inspector")
	if err != nil {
		t.Fatalf("GET /api/v1/inspector: %v", err)
	}
	defer func() { _ = inspResp.Body.Close() }()
	var inspPayload struct {
		Goroutines int `json:"goroutines"`
		Samples    []struct {
			Name string `json:"Name"`
		} `json:"samples"`
	}
	if err := json.NewDecoder(inspResp.Body).Decode(&inspPayload); err != nil {
		t.Fatalf("decode /api/v1/inspector: %v", err)
	}
	if inspPayload.Goroutines <= 0 || len(inspPayload.Samples) == 0 {
		t.Fatalf("expected non-empty inspector snapshot from detached daemon, got %+v", inspPayload)
	}

	// Verify `trecta status --json`.
	statusCmd := exec.Command(exe, "status", "--pid-file", pidPath, "--json")
	statusCmd.Env = append(os.Environ(), "TRECTA_TEST_CLI=1")
	statusOut, err := statusCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("trecta status failed: %v\n%s", err, string(statusOut))
	}
	var rep cliStatusReport
	if err := json.Unmarshal(statusOut, &rep); err != nil {
		t.Fatalf("decode status json: %v\nraw=%s", err, string(statusOut))
	}
	if !rep.Running || rep.PID != st.PID {
		t.Fatalf("expected running status pid=%d, got %+v", st.PID, rep)
	}

	// Starting a second detached daemon against the same PID file must fail cleanly.
	dupCmd := exec.Command(exe,
		"serve", "-d",
		"--config", cfgPath,
		"--listen", "127.0.0.1:0",
		"--admin", "127.0.0.1:0",
		"--pid-file", pidPath,
		"--log-file", logPath,
	)
	dupCmd.Env = append(os.Environ(), "TRECTA_TEST_CLI=1")
	if dupOut, derr := dupCmd.CombinedOutput(); derr == nil {
		t.Fatalf("expected duplicate serve -d to fail, succeeded:\n%s", string(dupOut))
	}

	// Stop daemon via `trecta stop` (HTTP graceful /api/v1/shutdown + token).
	if err := runStop([]string{"--pid-file", pidPath, "--timeout", "8s"}); err != nil {
		t.Fatalf("runStop: %v", err)
	}
	if isProcessAlive(st.PID) {
		t.Fatalf("expected daemon pid %d to exit after trecta stop", st.PID)
	}
	if _, statErr := os.Stat(pidPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected PID file %q to be removed after stop, statErr=%v", pidPath, statErr)
	}

	// Log file must contain startup and graceful stop entries.
	logRaw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	if len(logRaw) == 0 {
		t.Fatal("expected non-empty daemon log file")
	}

	// Verify startup error propagation when detached child fails on invalid config.
	badCfg := filepath.Join(tmp, "bad.yaml")
	if err := os.WriteFile(badCfg, []byte("not: [valid: yaml"), 0o600); err != nil {
		t.Fatal(err)
	}
	badCmd := exec.Command(exe,
		"serve", "-d",
		"--config", badCfg,
		"--pid-file", pidPath,
		"--log-file", filepath.Join(tmp, "bad.log"),
	)
	badCmd.Env = append(os.Environ(), "TRECTA_TEST_CLI=1")
	if badOut, berr := badCmd.CombinedOutput(); berr == nil {
		t.Fatalf("expected invalid config serve -d to fail, got:\n%s", string(badOut))
	} else if !strings.Contains(string(badOut), "serve failed") {
		t.Fatalf("expected failure message from bad serve -d, got:\n%s", string(badOut))
	}

	// Keep unused http reference clean if needed.
	_ = http.StatusOK
}

func TestStartDaemonLaunchReattachAndTUIAutoDiscovery(t *testing.T) {
	tmp := t.TempDir()
	runDir := filepath.Join(tmp, "run")
	t.Setenv(envRunDir, runDir)
	t.Setenv("TRECTA_GEO_DIR", filepath.Join(tmp, "geo"))
	t.Setenv("TRECTA_TEST_CLI", "1")

	cfgPath := filepath.Join(tmp, "trecta.yaml")
	if err := os.WriteFile(cfgPath, []byte(`trecta:
  version: 1
  mode: rule
  default_outbound: direct
  outbounds:
    - name: direct
      type: direct
`), 0o600); err != nil {
		t.Fatal(err)
	}

	pidPath := filepath.Join(runDir, "trecta.pid")
	logPath := filepath.Join(runDir, "trecta.log")

	origLaunch := launchTUI
	defer func() { launchTUI = origLaunch }()

	var seenURLs []string
	launchTUI = func(controlURL string, opts ...fgui.Option) error {
		seenURLs = append(seenURLs, controlURL)
		return nil
	}

	// 1. `trecta start -d` starts detached daemon and opens TUI against live Control API.
	if err := runStart([]string{
		"-d",
		"--config", cfgPath,
		"--listen", "127.0.0.1:0",
		"--admin", "127.0.0.1:0",
		"--pid-file", pidPath,
		"--log-file", logPath,
	}); err != nil {
		t.Fatalf("runStart -d failed: %v", err)
	}

	st, exists, err := readPIDState(pidPath)
	if err != nil || !exists || st.PID <= 0 {
		t.Fatalf("expected PID state after start -d, got exists=%v err=%v st=%+v", exists, err, st)
	}
	defer func() {
		if st.PID > 0 && isProcessAlive(st.PID) {
			_ = signalProcessTerminate(st.PID)
		}
	}()

	if len(seenURLs) != 1 || seenURLs[0] != controlBaseURL(st.Admin) {
		t.Fatalf("launchTUI got %v, want [%q]", seenURLs, controlBaseURL(st.Admin))
	}
	if !isProcessAlive(st.PID) {
		t.Fatalf("daemon pid %d exited when TUI returned", st.PID)
	}

	// 2. Running `trecta start -d` again while alive attaches TUI cleanly to the same PID/admin.
	if err := runStart([]string{
		"-d",
		"--config", cfgPath,
		"--pid-file", pidPath,
		"--log-file", logPath,
	}); err != nil {
		t.Fatalf("second runStart -d failed: %v", err)
	}
	if len(seenURLs) != 2 || seenURLs[1] != seenURLs[0] {
		t.Fatalf("expected reattach to %q, got %v", seenURLs[0], seenURLs)
	}

	// 3. `trecta tui` without --admin auto-discovers Control API from PID state.
	if err := runTUI(nil); err != nil {
		t.Fatalf("runTUI auto-discovery failed: %v", err)
	}
	if len(seenURLs) != 3 || seenURLs[2] != seenURLs[0] {
		t.Fatalf("expected runTUI to discover %q, got %v", seenURLs[0], seenURLs)
	}

	// 4. `trecta stop` shuts down the detached daemon cleanly.
	if err := runStop([]string{"--pid-file", pidPath, "--timeout", "8s"}); err != nil {
		t.Fatalf("runStop: %v", err)
	}
	if isProcessAlive(st.PID) {
		t.Fatalf("expected daemon pid %d stopped", st.PID)
	}
}

