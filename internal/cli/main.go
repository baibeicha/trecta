// Command trecta runs the proxy daemon, Control API, GoatUI dashboard,
// and CLI utilities backed by trectacore and flecta.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/di"
	fgui "github.com/baibeicha/flecta/goatui"
	"github.com/baibeicha/flecta/lifecycle"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/health"
	"github.com/baibeicha/flecta/web/metrics"
	"github.com/baibeicha/trecta/internal/autostart"
	"github.com/baibeicha/trecta/internal/builder"
	"github.com/baibeicha/trecta/internal/ca"
	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trecta/internal/geomgr"
	"github.com/baibeicha/trecta/internal/share"
	"github.com/baibeicha/trecta/internal/sub"
	"github.com/baibeicha/trecta/internal/sysproxy"
	"github.com/baibeicha/trecta/internal/tui"
	ivcr "github.com/baibeicha/trecta/internal/vcr"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/geo"
	"github.com/baibeicha/trectacore/tun"
	"github.com/baibeicha/trectacore/xtransports"
)

const version = "0.1.0-b.8"

func Main() {
	if len(os.Args) < 2 {
		printUsage()
		return
	}

	switch os.Args[1] {
	case "start":
		if err := runStart(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "start failed: %v\n", err)
			os.Exit(1)
		}
	case "serve":
		if err := runServe(os.Args[2:]); err != nil {
			slog.Error("serve failed", "err", err)
			os.Exit(1)
		}
	case "stop":
		if err := runStop(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "stop failed: %v\n", err)
			os.Exit(1)
		}
	case "status":
		if err := runStatus(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "status failed: %v\n", err)
			os.Exit(1)
		}
	case "tui":
		if err := runTUI(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "tui failed: %v\n", err)
			os.Exit(1)
		}
	case "validate":
		if err := runValidate(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "invalid config: %v\n", err)
			os.Exit(1)
		}
	case "sysproxy":
		if err := runSysProxy(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "sysproxy failed: %v\n", err)
			os.Exit(1)
		}
	case "ca":
		if err := runCA(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "ca failed: %v\n", err)
			os.Exit(1)
		}
	case "tun":
		if err := runTun(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "tun failed: %v\n", err)
			os.Exit(1)
		}
	case "env":
		if err := runEnv(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "env failed: %v\n", err)
			os.Exit(1)
		}
	case "autostart":
		if err := runAutostart(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "autostart failed: %v\n", err)
			os.Exit(1)
		}
	case "exec":
		if err := runExec(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "exec failed: %v\n", err)
			os.Exit(1)
		}
	case "share":
		if err := runShare(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "share failed: %v\n", err)
			os.Exit(1)
		}
	case "sub":
		if err := runSub(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "sub failed: %v\n", err)
			os.Exit(1)
		}
	case "import":
		if err := runImport(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "import failed: %v\n", err)
			os.Exit(1)
		}
	case "sync":
		if err := runSync(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "sync failed: %v\n", err)
			os.Exit(1)
		}
	case "probe":
		if err := runProbe(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "probe failed: %v\n", err)
			os.Exit(1)
		}
	case "mode":
		if err := runMode(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "mode failed: %v\n", err)
			os.Exit(1)
		}
	case "configs":
		if err := runConfigs(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "configs failed: %v\n", err)
			os.Exit(1)
		}
	case "switch":
		if err := runSwitch(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "switch failed: %v\n", err)
			os.Exit(1)
		}
	case "geo":
		if err := runGeo(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "geo failed: %v\n", err)
			os.Exit(1)
		}
	case "keygen":
		if err := runKeygen(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "keygen failed: %v\n", err)
			os.Exit(1)
		}
	case "server":
		if err := runServer(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "server failed: %v\n", err)
			os.Exit(1)
		}
	case "version", "-v", "--version":
		fmt.Printf("trecta %s\n", version)
	case "-h", "--help", "help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
		printUsage()
		os.Exit(2)
	}
}

type daemonFlags struct {
	configPath    string
	envPath       string
	listenAddr    string
	adminAddr     string
	adminToken    string
	allowLocal    bool
	sysProxy      bool
	tun           bool
	mitm          bool
	hidden        bool
	daemon        bool
	pidFile       string
	logFile       string
	shutdownToken string
	shutdownFunc  func()
	logBuffer     *fgui.LogBuffer
	vcrMode       string
	vcrDB         string
	listenSet     bool
	adminSet      bool
}

func parseDaemonFlags(name string, args []string) (daemonFlags, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to YAML/JSON config file (defaults to trecta.yaml/config.yaml if present)")
	envPath := fs.String("env", "", "path to .env file (auto-discovers .env in working or config directory)")
	listenAddr := fs.String("listen", "127.0.0.1:8080", "proxy listen address")
	adminAddr := fs.String("admin", "127.0.0.1:9091", "Control API / flecta HTTP listen address")
	adminToken := fs.String("admin-token", "", "Admin API auth token (or set TRECTA_ADMIN_TOKEN)")
	allowLocal := fs.Bool("allow-local", false, "allow proxying to 127.0.0.1/32 (dev only)")
	sysProxyFlag := fs.Bool("sysproxy", false, "enable OS system proxy on start and restore on exit")
	tunFlag := fs.Bool("tun", false, "enable TUN virtual network adapter (requires admin/Wintun)")
	mitmFlag := fs.Bool("mitm", false, "enable MITM TLS inspection")
	hiddenFlag := fs.Bool("hidden", false, "detach console window on Windows (used by OS autostart)")
	var daemonFlag, shortDaemonFlag *bool
	var pidFileFlag, logFileFlag *string
	if name == "serve" || name == "start" {
		daemonFlag = fs.Bool("daemon", false, "run backend detached in the background (survives closing console)")
		shortDaemonFlag = fs.Bool("d", false, "shorthand for --daemon")
		pidFileFlag = fs.String("pid-file", "", "PID state file path (for -d/--daemon)")
		logFileFlag = fs.String("log-file", "", "log output file path (for -d/--daemon)")
	}
	vcrMode := fs.String("vcr-mode", "", "VCR mode override (off|record|replay|auto)")
	vcrDB := fs.String("vcr-db", "", "SQLite VCR database path")
	if err := fs.Parse(args); err != nil {
		return daemonFlags{}, err
	}
	token := strings.TrimSpace(*adminToken)
	if token == "" {
		token = strings.TrimSpace(os.Getenv("TRECTA_ADMIN_TOKEN"))
	}
	out := daemonFlags{
		configPath: *cfgPath,
		envPath:    *envPath,
		listenAddr: *listenAddr,
		adminAddr:  *adminAddr,
		adminToken: token,
		allowLocal: *allowLocal,
		sysProxy:   *sysProxyFlag,
		tun:        *tunFlag,
		mitm:       *mitmFlag,
		hidden:     *hiddenFlag,
		vcrMode:    *vcrMode,
		vcrDB:      *vcrDB,
	}
	if name == "serve" || name == "start" {
		out.daemon = *daemonFlag || *shortDaemonFlag
		out.pidFile = *pidFileFlag
		out.logFile = *logFileFlag
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "listen":
			out.listenSet = true
		case "admin":
			out.adminSet = true
		}
	})
	return out, nil
}

func buildDaemonApp(flags daemonFlags, extra ...any) (*flecta.App, error) {
	resolvedPath, sourceLabel, hasConfig, err := config.ResolveSource(context.Background(), flags.configPath)
	if err != nil {
		return nil, err
	}
	if hasConfig && sourceLabel != "" && sourceLabel != resolvedPath {
		slog.Info("loaded remote config", "url", sourceLabel, "cache", resolvedPath)
	}
	envPath, envCount, err := config.LoadDotEnv(flags.envPath, resolvedPath)
	if err != nil {
		return nil, err
	}
	if envPath != "" {
		slog.Info("loaded .env file", "path", envPath, "vars", envCount)
	}

	var cfg *trectacore.Config
	if hasConfig {
		cfg, err = config.Load(resolvedPath)
		if err != nil {
			return nil, err
		}
	} else {
		cfg = trectacore.DefaultConfig()
	}
	geomgr.ApplyDefaultGeoPaths(cfg)

	if flags.allowLocal {
		cfg.SSRF.AllowCIDRs = append(cfg.SSRF.AllowCIDRs, "127.0.0.1/32")
	}

	listenAddr := ""
	if flags.listenSet {
		listenAddr = flags.listenAddr
	} else if len(cfg.Listeners) == 0 || cfg.Listeners[0].Listen == "" {
		listenAddr = flags.listenAddr
	}

	web.Enable()
	health.Enable()
	metrics.Enable()

	opts := make([]any, 0, 8+len(extra))
	if hasConfig {
		for _, o := range config.FlectaOptions(resolvedPath) {
			opts = append(opts, o)
		}
	}
	if flags.adminSet || !hasConfig {
		opts = append(opts, flecta.Set("flecta.http.addr", flags.adminAddr))
	}
	effectiveAdmin, tlsEnabled := resolveAdminAddrAndTLS(flags, cfg, resolvedPath, hasConfig)
	if !isLoopbackListenAddr(effectiveAdmin) && flags.adminToken == "" && !tlsEnabled {
		return nil, fmt.Errorf("refusing to bind Control API to non-loopback address %q without --admin-token (or TRECTA_ADMIN_TOKEN) or flecta.http.tls", effectiveAdmin)
	}
	adminOpt := ""
	if flags.adminSet {
		adminOpt = flags.adminAddr
	}
	opts = append(opts,
		flecta.Value(daemon.Options{
			ListenAddr:     listenAddr,
			ListenOverride: flags.listenSet,
			AdminAddr:      adminOpt,
			AdminToken:     flags.adminToken,
			ConfigPath:     resolvedPath,
			EnvPath:        envPath,
			EnvExplicit:    flags.envPath != "",
			Config:         cfg,
			SysProxy:       flags.sysProxy,
			TUN:            flags.tun,
			MITM:           flags.mitm,
			VCRMode:        flags.vcrMode,
			VCRDB:          flags.vcrDB,
			ShutdownToken:  flags.shutdownToken,
			ShutdownFunc:   flags.shutdownFunc,
			LogBuffer:      flags.logBuffer,
		}),
		flecta.Of(daemon.New),
		flecta.Of(newDaemonHealthHook),
	)
	if flags.logBuffer != nil {
		lb := flags.logBuffer
		opts = append(opts, flecta.Decorate(func(prev *slog.Logger) *slog.Logger {
			if prev != nil {
				if _, already := prev.Handler().(teeSlogHandler); already {
					return prev
				}
			}
			var base slog.Handler
			if prev != nil && prev.Handler() != nil {
				base = prev.Handler()
			} else if slog.Default() != nil {
				base = slog.Default().Handler()
			}
			base = safeBaseSlogHandler(base)
			return slog.New(teeSlogHandler{a: lb.Handler(), b: base})
		}))
	}
	opts = append(opts, extra...)

	return flecta.New(opts...), nil
}

type daemonHookDeps struct {
	di.In

	Daemon  *daemon.Daemon
	Health  *health.Registry  `optional:"true"`
	Metrics *metrics.Registry `optional:"true"`
	Logs    *fgui.LogBuffer   `optional:"true"`
}

type daemonHealthHook struct{}

func newDaemonHealthHook(deps daemonHookDeps) *daemonHealthHook {
	if deps.Daemon != nil {
		if deps.Health != nil {
			deps.Daemon.RegisterHealthChecks(deps.Health)
		}
		if deps.Metrics != nil {
			deps.Daemon.SetMetricsRegistry(deps.Metrics)
		}
		if deps.Logs != nil {
			deps.Daemon.SetLogBuffer(deps.Logs)
		}
	}
	return &daemonHealthHook{}
}

func safeBaseSlogHandler(h slog.Handler) slog.Handler {
	// Wrapping stdlib *slog.defaultHandler and passing it to slog.SetDefault causes
	// log.Default().output -> slog.defaultHandler -> teeSlogHandler -> log.Default().mu deadlock.
	if h == nil || fmt.Sprintf("%T", h) == "*slog.defaultHandler" {
		return slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})
	}
	return h
}

type teeSlogHandler struct {
	a slog.Handler
	b slog.Handler
}

func (h teeSlogHandler) Enabled(ctx context.Context, lvl slog.Level) bool {
	return (h.a != nil && h.a.Enabled(ctx, lvl)) || (h.b != nil && h.b.Enabled(ctx, lvl))
}

func (h teeSlogHandler) Handle(ctx context.Context, r slog.Record) error {
	var errA, errB error
	if h.a != nil && h.a.Enabled(ctx, r.Level) {
		errA = h.a.Handle(ctx, r.Clone())
	}
	if h.b != nil && h.b.Enabled(ctx, r.Level) {
		errB = h.b.Handle(ctx, r)
	}
	return errors.Join(errA, errB)
}

func (h teeSlogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	var na, nb slog.Handler
	if h.a != nil {
		na = h.a.WithAttrs(attrs)
	}
	if h.b != nil {
		nb = h.b.WithAttrs(attrs)
	}
	return teeSlogHandler{a: na, b: nb}
}

func (h teeSlogHandler) WithGroup(name string) slog.Handler {
	var na, nb slog.Handler
	if h.a != nil {
		na = h.a.WithGroup(name)
	}
	if h.b != nil {
		nb = h.b.WithGroup(name)
	}
	return teeSlogHandler{a: na, b: nb}
}

var launchTUI = tui.Run

func runStart(args []string) error {
	flags, err := parseDaemonFlags("start", args)
	if err != nil {
		return err
	}
	if flags.daemon {
		st, reused, err := ensureDetachedDaemon(args, flags, true)
		if err != nil {
			return err
		}
		adminURL := controlBaseURL(st.Admin)
		if reused {
			fmt.Printf("attaching TUI to running trecta daemon (pid=%d, admin=%s)\n", st.PID, adminURL)
		}
		tuiErr := launchTUI(adminURL)
		if st.PID > 0 && isProcessAlive(st.PID) {
			fmt.Printf("trecta daemon still running in background (pid=%d, admin=%s; run 'trecta tui' to reattach or 'trecta stop' to stop)\n", st.PID, adminURL)
		}
		return tuiErr
	}

	fgui.Enable()
	fgui.EnableInspector()

	app, err := buildDaemonApp(flags,
		flecta.Set("flecta.goatui.title", "trecta"),
		flecta.Set("flecta.goatui.mode", fgui.ModeApp),
		flecta.Set("flecta.goatui.fps", 60),
		flecta.Of(tui.NewDirectDashboard),
	)
	if err != nil {
		return err
	}
	return fgui.Run(app)
}

func runServe(args []string) error {
	flags, err := parseDaemonFlags("serve", args)
	if err != nil {
		return err
	}
	isDaemonChild := os.Getenv(envDaemonChild) == "1"
	if flags.daemon && !isDaemonChild {
		return spawnDetachedServe(args, flags)
	}
	if flags.hidden {
		detachWindowsConsole()
	}
	if isDaemonChild {
		ignoreHangupSignal()
	}

	readyPath := strings.TrimSpace(os.Getenv(envDaemonReady))
	pidPath := strings.TrimSpace(flags.pidFile)
	if pidPath == "" {
		pidPath = strings.TrimSpace(os.Getenv(envDaemonPIDFile))
	}
	logPath := strings.TrimSpace(flags.logFile)
	if logPath == "" {
		logPath = strings.TrimSpace(os.Getenv(envDaemonLogFile))
	}
	shutdownToken := strings.TrimSpace(os.Getenv(envShutdownToken))

	serveCtx, cancelServe := context.WithCancel(context.Background())
	defer cancelServe()

	logBuf := fgui.NewLogBuffer(500)
	prevDefault := slog.Default()
	if prevDefault != nil && prevDefault.Handler() != nil {
		if _, already := prevDefault.Handler().(teeSlogHandler); !already {
			base := safeBaseSlogHandler(prevDefault.Handler())
			slog.SetDefault(slog.New(teeSlogHandler{a: logBuf.Handler(), b: base}))
			defer slog.SetDefault(prevDefault)
		}
	}

	flags.shutdownToken = shutdownToken
	flags.shutdownFunc = cancelServe
	flags.logBuffer = logBuf

	app, err := buildDaemonApp(flags)
	if err != nil {
		writeReadyErr(readyPath, err)
		return err
	}

	runner := lifecycle.New(app,
		lifecycle.WithBuildTimeout(20*time.Second),
		lifecycle.WithStopTimeout(10*time.Second),
	)
	if err := runner.Start(serveCtx); err != nil {
		writeReadyErr(readyPath, err)
		return err
	}

	var adminAddr, cfgPath string
	var listenAddrs []string
	for _, inst := range app.Container().All() {
		if srv, ok := inst.(*web.Server); ok && srv != nil {
			if a := strings.TrimSpace(srv.Addr()); a != "" {
				adminAddr = a
			}
		}
		if d, ok := inst.(*daemon.Daemon); ok && d != nil {
			listenAddrs = d.Addrs()
			cfgPath = d.SettingsInfo().ConfigPath
		}
	}
	if adminAddr == "" {
		if flags.adminSet && strings.TrimSpace(flags.adminAddr) != "" {
			adminAddr = strings.TrimSpace(flags.adminAddr)
		} else {
			adminAddr = "127.0.0.1:9091"
		}
	}

	var pidState *daemonPIDState
	if isDaemonChild || pidPath != "" {
		resolvedPIDPath, resolvedLogPath, rerr := resolveDaemonPaths(pidPath, logPath)
		if rerr == nil && resolvedPIDPath != "" {
			st := daemonPIDState{
				PID:       os.Getpid(),
				Admin:     adminAddr,
				Listen:    listenAddrs,
				Config:    cfgPath,
				Log:       resolvedLogPath,
				PIDFile:   resolvedPIDPath,
				Token:     shutdownToken,
				StartedAt: time.Now().UTC(),
			}
			if werr := writeAtomicJSON(resolvedPIDPath, st, 0o600); werr == nil {
				pidState = &st
				defer removePIDFileIfOwned(resolvedPIDPath, os.Getpid())
			}
		}
	}
	if readyPath != "" {
		writeReadyOK(readyPath, pidState)
	}

	waitErr := runner.Wait(serveCtx)
	stopErr := runner.Stop(context.Background())
	return errors.Join(waitErr, stopErr)
}

func runTUI(args []string) error {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	controlURL := fs.String("admin", "http://127.0.0.1:9091", "trecta Control API URL")
	pidFlag := fs.String("pid-file", "", "PID state file path (auto-discovers Control API when --admin is omitted)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	adminSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "admin" {
			adminSet = true
		}
	})
	return launchTUI(resolveTUIControlURL(*controlURL, adminSet, *pidFlag))
}

func runValidate(args []string) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to YAML/JSON config file")
	envPath := fs.String("env", "", "path to .env file (auto-discovers .env if omitted)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	resolved, sourceLabel, ok, err := config.ResolveSource(context.Background(), *cfgPath)
	if err != nil {
		return err
	}
	if _, _, err := config.LoadDotEnv(*envPath, resolved); err != nil {
		return err
	}
	if !ok {
		cfg := trectacore.DefaultConfig()
		geomgr.ApplyDefaultGeoPaths(cfg)
		if err := validateEngineConfig(cfg); err != nil {
			return err
		}
		fmt.Println("config valid (default)")
		return nil
	}
	cfg, err := config.Load(resolved)
	if err != nil {
		return err
	}
	geomgr.ApplyDefaultGeoPaths(cfg)
	if err := validateEngineConfig(cfg); err != nil {
		return err
	}
	fmt.Printf("config valid (%s)\n", sourceLabel)
	return nil
}

func validateEngineConfig(cfg *trectacore.Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	reg := trectacore.DefaultRegistry()
	xtransports.RegisterAll(reg)
	builtinGeo, err := geo.Load(geo.Options{
		DisableBuiltinFallback: cfg.Geo.DisableBuiltinFallback,
	})
	if err != nil {
		return err
	}
	eng, err := trectacore.New(
		cfg,
		trectacore.WithTransportRegistry(reg),
		trectacore.WithGeoMatcher(builtinGeo),
	)
	if err != nil {
		return err
	}
	_ = eng.Shutdown(context.Background())
	return nil
}

func runSysProxy(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: trecta sysproxy <on|off|status> [--addr 127.0.0.1:8080]")
	}
	sub := args[0]
	fs := flag.NewFlagSet("sysproxy "+sub, flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:8080", "proxy address for 'on'")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	mgr := sysproxy.NewManager("")
	switch sub {
	case "on":
		if err := mgr.Enable(*addr, nil); err != nil {
			return err
		}
		fmt.Printf("system proxy enabled -> %s\n", *addr)
	case "off":
		if err := mgr.Restore(); err != nil {
			return err
		}
		fmt.Println("system proxy restored/disabled")
	case "status":
		st, err := mgr.Status()
		if err != nil {
			return err
		}
		fmt.Printf("enabled=%v server=%q override=%q\n", st.Enabled, st.Server, st.Override)
	default:
		return fmt.Errorf("unknown sysproxy subcommand %q (expected on|off|status)", sub)
	}
	return nil
}

func runCA(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: trecta ca <init|install|path> [--dir ...]")
	}
	sub := args[0]
	fs := flag.NewFlagSet("ca "+sub, flag.ContinueOnError)
	dir := fs.String("dir", "", "CA directory (defaults to trecta CA dir)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	certPath, keyPath := ca.DefaultPaths(*dir)
	switch sub {
	case "init":
		if _, err := ca.Init(certPath, keyPath); err != nil {
			return err
		}
		fmt.Printf("CA ready:\n  cert: %s\n  key:  %s\n", certPath, keyPath)
	case "install":
		if err := ca.InstallUserRoot(certPath); err != nil {
			return err
		}
		fmt.Printf("CA installed into user Trusted Root store: %s\n", certPath)
	case "path":
		fmt.Printf("cert=%s\nkey=%s\n", certPath, keyPath)
	default:
		return fmt.Errorf("unknown ca subcommand %q (expected init|install|path)", sub)
	}
	return nil
}

func runExec(args []string) error {
	fs := flag.NewFlagSet("exec", flag.ContinueOnError)
	record := fs.Bool("record", false, "record HTTP traffic to VCR store")
	replay := fs.Bool("replay", false, "replay HTTP traffic from VCR store")
	vcrDB := fs.String("vcr-db", "trecta-vcr.sqlite", "SQLite VCR database path")
	cfgPath := fs.String("config", "", "optional config file")
	envPath := fs.String("env", "", "path to .env file (auto-discovers .env if omitted)")
	allowLocal := fs.Bool("allow-local", false, "allow proxying to 127.0.0.1/32")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		return errors.New("usage: trecta exec [--record|--replay] [--vcr-db path] -- <command> [args...]")
	}

	mode := "auto"
	if *record {
		mode = "record"
	} else if *replay {
		mode = "replay"
	}

	resolved, _, hasConfig, err := config.ResolveSource(context.Background(), *cfgPath)
	if err != nil {
		return err
	}
	if _, _, err := config.LoadDotEnv(*envPath, resolved); err != nil {
		return err
	}
	var cfg *trectacore.Config
	if hasConfig {
		cfg, err = config.Load(resolved)
		if err != nil {
			return err
		}
	} else {
		cfg = trectacore.DefaultConfig()
	}
	geomgr.ApplyDefaultGeoPaths(cfg)
	if *allowLocal {
		cfg.SSRF.AllowCIDRs = append(cfg.SSRF.AllowCIDRs, "127.0.0.1/32")
	}
	cfg.VCR.Mode = mode
	cfg.VCR.DBPath = *vcrDB

	store, err := ivcr.OpenSQLite(context.Background(), *vcrDB)
	if err != nil {
		return err
	}
	defer store.Close()

	eng, err := trectacore.New(cfg, trectacore.WithVCRStore(store))
	if err != nil {
		return err
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	go func() { _ = eng.Serve(ln) }()

	proxyURL := "http://" + ln.Addr().String()
	cmd := exec.Command(cmdArgs[0], cmdArgs[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	env := append(os.Environ(),
		"HTTP_PROXY="+proxyURL,
		"HTTPS_PROXY="+proxyURL,
		"http_proxy="+proxyURL,
		"https_proxy="+proxyURL,
		"ALL_PROXY="+proxyURL,
	)
	if strings.EqualFold(mode, "replay") {
		env = append(env, "TRECTA_VCR_MODE=replay")
	}
	cmd.Env = env
	return cmd.Run()
}

func runTun(args []string) error {
	sub := "check"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		args = args[1:]
	}
	fs := flag.NewFlagSet("tun", flag.ContinueOnError)
	setCap := fs.Bool("setcap", false, "grant cap_net_admin,cap_net_raw+eip on Linux binary (tun install)")
	rootless := fs.Bool("rootless", true, "configure rootless CAP_NET_ADMIN + systemd-resolved polkit rule on Linux (tun install)")
	force := fs.Bool("force", false, "overwrite non-symlink /usr/local/bin/trecta (tun install)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	installCfg := linuxTUNInstallConfig{
		setCap:   *setCap,
		rootless: *rootless,
		force:    *force,
	}
	switch sub {
	case "check", "status":
		if runtime.GOOS == "linux" {
			printLinuxTUNCheck(tun.Diagnose())
			return nil
		}
		if runtime.GOOS != "windows" {
			fmt.Printf("TUN backend ready on %s (no external wintun.dll required)\n", runtime.GOOS)
			return nil
		}
		if path, ok := tun.FindWintunDLL(); ok {
			fmt.Printf("wintun.dll found: %s\n", path)
			return nil
		}
		fmt.Printf("wintun.dll not found locally (will auto-download Wintun %s on `trecta start --tun` or run `trecta tun install-wintun`)\n", tun.WintunVersion)
		return nil
	case "install-linux":
		return installLinuxTUN(installCfg)
	case "uninstall":
		return uninstallLinuxTUN()
	case "install-wintun", "install", "ensure":
		if runtime.GOOS == "linux" {
			return installLinuxTUN(installCfg)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		path, err := tun.EnsureWintunDLL(ctx)
		if err != nil {
			return err
		}
		if path == "" {
			fmt.Printf("TUN backend ready on %s (no wintun.dll required)\n", runtime.GOOS)
			return nil
		}
		fmt.Printf("wintun.dll ready: %s\n", path)
		return nil
	default:
		return fmt.Errorf("unknown tun subcommand %q (expected check|install|uninstall|install-linux|install-wintun)", sub)
	}
}

func runEnv(args []string) error {
	fs := flag.NewFlagSet("env", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:8080", "proxy listen address for shell exports")
	off := fs.Bool("off", false, "print unset commands instead of exports")
	if err := fs.Parse(args); err != nil {
		return err
	}
	script, err := sysproxy.FormatShellEnv(*addr, []string{"<local>"}, *off)
	if err != nil {
		return err
	}
	fmt.Print(script)
	return nil
}

func runAutostart(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: trecta autostart <on|off|status> [--config path] [--env path] [--admin addr]")
	}
	sub := args[0]
	fs := flag.NewFlagSet("autostart "+sub, flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to trecta YAML/JSON config (defaults to auto-discovered if present)")
	envPath := fs.String("env", "", "path to .env file if explicitly required on startup")
	adminAddr := fs.String("admin", "", "optional non-default Control API address")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	mgr := autostart.NewManager()
	switch sub {
	case "on", "enable":
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if realExe, rerr := filepath.EvalSymlinks(exe); rerr == nil {
			exe = realExe
		}
		resolvedCfg, ok := config.ResolvePath(*cfgPath)
		if !ok {
			resolvedCfg = ""
		}
		if err := mgr.Enable(autostart.Options{
			BinaryPath: exe,
			ConfigPath: resolvedCfg,
			EnvPath:    *envPath,
			AdminAddr:  *adminAddr,
		}); err != nil {
			return err
		}
		st, _ := mgr.Status()
		fmt.Printf("autostart enabled (%s): %s\n", st.Backend, st.Target)
	case "off", "disable":
		if err := mgr.Disable(); err != nil {
			return err
		}
		fmt.Println("autostart disabled")
	case "status":
		st, err := mgr.Status()
		if err != nil {
			return err
		}
		fmt.Printf("enabled=%v backend=%q target=%q command=%q\n", st.Enabled, st.Backend, st.Target, st.Command)
	default:
		return fmt.Errorf("unknown autostart subcommand %q (expected on|off|status)", sub)
	}
	return nil
}

func runShare(args []string) error {
	fs := flag.NewFlagSet("share", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to trecta YAML/JSON config (auto-discovers trecta.yaml)")
	envPath := fs.String("env", "", "path to .env file (auto-discovers .env if omitted)")
	host := fs.String("host", "", "LAN/public host IP or hostname for shared links and PAC")
	pacOnly := fs.Bool("pac", false, "print generated proxy.pac script only")
	qr := fs.Bool("qr", false, "render Unicode QR codes in a side-by-side table")
	cols := fs.Int("cols", 2, "number of columns for --qr table")
	includeOutbounds := fs.Bool("outbounds", false, "also include upstream outbound URIs")
	fullConfig := fs.Bool("config-qr", false, "include portable full routing/outbounds config URI (trecta://config)")
	includeSecrets := fs.Bool("secrets", false, "include passwords/keys when exporting --config-qr")
	importURI := fs.String("import", "", "decode a trecta://config URI and print the imported JSON config")
	jsonOut := fs.Bool("json", false, "output share bundle as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if strings.TrimSpace(*importURI) != "" {
		imported, err := share.ImportConfigURI(*importURI)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(imported)
	}

	resolved, _, hasConfig, err := config.ResolveSource(context.Background(), *cfgPath)
	if err != nil {
		return err
	}
	if _, _, err := config.LoadDotEnv(*envPath, resolved); err != nil {
		return err
	}
	var cfg *trectacore.Config
	if hasConfig {
		cfg, err = config.Load(resolved)
		if err != nil {
			return err
		}
	} else {
		cfg = trectacore.DefaultConfig()
	}
	geomgr.ApplyDefaultGeoPaths(cfg)

	adminAddr := strings.TrimSpace(os.Getenv("TRECTA_ADMIN"))
	if adminAddr == "" {
		adminAddr = "127.0.0.1:9091"
	}
	bundle := share.BuildBundle(cfg, adminAddr, *host)
	if *includeSecrets {
		if secURI, err := share.ExportConfigURI(cfg, true); err == nil {
			bundle.ConfigURI = secURI
		}
	}
	if *pacOnly {
		fmt.Print(bundle.PACScript)
		return nil
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(bundle)
	}

	fmt.Printf("Host:       %s\n", bundle.Host)
	fmt.Printf("Proxy Addr: %s\n", bundle.ProxyAddr)
	if bundle.PACURL != "" {
		fmt.Printf("PAC URL:    %s\n", bundle.PACURL)
	}
	if bundle.LoopbackOnly {
		fmt.Println("Note:       Listeners are bound to loopback (127.0.0.1/::1); bind 0.0.0.0:8080 or pass --host <LAN-IP> for other devices.")
	}
	fmt.Println()

	var display []share.LinkItem
	for _, item := range bundle.Links {
		if item.Scope == "outbound" && !*includeOutbounds {
			continue
		}
		display = append(display, item)
	}
	if *fullConfig && bundle.ConfigURI != "" {
		display = append(display, share.LinkItem{
			Name:  "Full Config",
			Kind:  "config",
			Scope: "config",
			URI:   bundle.ConfigURI,
		})
	}

	if len(display) == 0 {
		fmt.Println("No shareable proxy listeners configured.")
		return nil
	}
	if *qr {
		fmt.Print(share.RenderQRGrid(display, *cols))
	} else {
		for _, item := range display {
			fmt.Printf("[%s] %s\n  %s\n", item.Kind, item.Name, item.URI)
		}
	}
	if !*includeOutbounds || !*fullConfig {
		fmt.Println("\nTip: pass --qr (table), --cols N, --outbounds, or --config-qr (--secrets) for full config QR.")
	}
	return nil
}

func loadCLIConfig(cfgFlag, envFlag string) (string, *trectacore.Config, error) {
	resolved, _, hasConfig, err := config.ResolveSource(context.Background(), cfgFlag)
	if err != nil {
		return resolved, nil, err
	}
	if _, _, err := config.LoadDotEnv(envFlag, resolved); err != nil {
		return resolved, nil, err
	}
	if !hasConfig {
		return resolved, trectacore.DefaultConfig(), nil
	}
	cfg, err := config.Load(resolved)
	return resolved, cfg, err
}

func runSub(args []string) error {
	subCmd := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		subCmd = args[0]
		args = args[1:]
	}
	fs := flag.NewFlagSet("sub", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to trecta YAML/JSON config")
	envPath := fs.String("env", "", "path to .env file")
	name := fs.String("name", "sub-1", "subscription name")
	interval := fs.Duration("interval", time.Hour, "auto-update interval (0 = manual)")
	prefix := fs.String("prefix", "", "optional outbound name prefix")
	insecure := fs.Bool("insecure", false, "skip TLS certificate verification for subscription URL")
	if err := fs.Parse(args); err != nil {
		return err
	}

	resolved, cfg, err := loadCLIConfig(*cfgPath, *envPath)
	if err != nil {
		return err
	}

	switch subCmd {
	case "list", "ls":
		if len(cfg.Subscriptions) == 0 {
			fmt.Println("No subscriptions configured.")
			return nil
		}
		for _, sc := range cfg.Subscriptions {
			fmt.Printf("- %s  enabled=%v  interval=%s  url=%s\n", sc.Name, sc.Enabled, sc.UpdateInterval, sc.URL)
		}
		return nil

	case "add":
		rest := fs.Args()
		if len(rest) == 0 {
			return errors.New("usage: trecta sub add [--name sub-1] [--interval 1h] <url>")
		}
		item := trectacore.SubscriptionConfig{
			Name:               strings.TrimSpace(*name),
			URL:                strings.TrimSpace(rest[0]),
			Enabled:            true,
			UpdateInterval:     *interval,
			TagPrefix:          strings.TrimSpace(*prefix),
			InsecureSkipVerify: *insecure,
		}
		replaced := false
		for i := range cfg.Subscriptions {
			if cfg.Subscriptions[i].Name == item.Name {
				cfg.Subscriptions[i] = item
				replaced = true
				break
			}
		}
		if !replaced {
			cfg.Subscriptions = append(cfg.Subscriptions, item)
		}
		if err := cfg.Validate(); err != nil {
			return err
		}
		ov := config.RoutesOverride{
			DefaultOutbound: cfg.DefaultOutbound,
			SSRF:            &cfg.SSRF,
			Routes:          cfg.Routes,
			Outbounds:       cfg.Outbounds,
			Geo:             optionalGeoPtr(cfg.Geo),
			DNS:             &cfg.DNS,
			LatencyTest:     &cfg.LatencyTest,
			Subscriptions:   cfg.Subscriptions,
		}
		if err := config.SaveRoutesOverride(resolved, ov); err != nil {
			return err
		}
		fmt.Printf("Saved subscription %q (%s) to %s\n", item.Name, item.URL, config.OverridePath(resolved))
		return nil

	case "remove", "rm", "del":
		targetName := strings.TrimSpace(*name)
		if rest := fs.Args(); len(rest) > 0 {
			targetName = strings.TrimSpace(rest[0])
		}
		filtered := make([]trectacore.SubscriptionConfig, 0, len(cfg.Subscriptions))
		for _, sc := range cfg.Subscriptions {
			if sc.Name != targetName {
				filtered = append(filtered, sc)
			}
		}
		cfg.Subscriptions = filtered
		ov := config.RoutesOverride{
			DefaultOutbound: cfg.DefaultOutbound,
			SSRF:            &cfg.SSRF,
			Routes:          cfg.Routes,
			Outbounds:       cfg.Outbounds,
			Geo:             optionalGeoPtr(cfg.Geo),
			DNS:             &cfg.DNS,
			LatencyTest:     &cfg.LatencyTest,
			Subscriptions:   cfg.Subscriptions,
		}
		if err := config.SaveRoutesOverride(resolved, ov); err != nil {
			return err
		}
		fmt.Printf("Removed subscription %q from %s\n", targetName, config.OverridePath(resolved))
		return nil

	case "update", "sync":
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		total := 0
		for _, sc := range cfg.Subscriptions {
			if !sc.Enabled {
				continue
			}
			raw, err := sub.FetchURL(ctx, nil, sc.URL, sc.InsecureSkipVerify)
			if err != nil {
				fmt.Fprintf(os.Stderr, "[%s] fetch failed: %v\n", sc.Name, err)
				continue
			}
			parsed, err := sub.Parse(raw, "")
			if err != nil {
				fmt.Fprintf(os.Stderr, "[%s] parse failed: %v\n", sc.Name, err)
				continue
			}
			names := sub.MergeOutboundsWithPrefix(cfg, sc.Name, sc.TagPrefix, parsed.Outbounds)
			total += len(names)
			fmt.Printf("[%s] imported %d outbounds\n", sc.Name, len(names))
		}
		if err := cfg.Validate(); err != nil {
			return err
		}
		ov := config.RoutesOverride{
			DefaultOutbound: cfg.DefaultOutbound,
			SSRF:            &cfg.SSRF,
			Routes:          cfg.Routes,
			Outbounds:       cfg.Outbounds,
			Geo:             optionalGeoPtr(cfg.Geo),
			DNS:             &cfg.DNS,
			LatencyTest:     &cfg.LatencyTest,
			Subscriptions:   cfg.Subscriptions,
		}
		if err := config.SaveRoutesOverride(resolved, ov); err != nil {
			return err
		}
		fmt.Printf("Updated subscriptions (%d total nodes imported) -> %s\n", total, config.OverridePath(resolved))
		return nil

	default:
		return fmt.Errorf("unknown sub command %q (expected list|add|update|remove)", subCmd)
	}
}

func runImport(args []string) error {
	if shouldDelegateImportToSync(args) {
		return runSync(stripImportOnlyFlags(args))
	}

	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to trecta YAML/JSON config")
	envPath := fs.String("env", "", "path to .env file")
	name := fs.String("name", "imported", "prefix/subscription name")
	save := fs.Bool("save", false, "persist imported outbounds/routes to .routes.json")
	insecure := fs.Bool("insecure", false, "skip TLS verification when fetching URL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		return errors.New("usage: trecta import [--name imported] [--save] <url-or-TRECTA-uri>")
	}
	if len(rest) > 1 {
		return runSync(stripImportOnlyFlags(args))
	}
	input := strings.TrimSpace(rest[0])
	if !strings.HasPrefix(strings.ToLower(input), "http://") &&
		!strings.HasPrefix(strings.ToLower(input), "https://") &&
		!strings.Contains(input, "://") {
		if _, err := os.Stat(input); err == nil {
			return runSync(stripImportOnlyFlags(args))
		}
	}

	var raw []byte
	var err error
	if strings.HasPrefix(strings.ToLower(input), "http://") || strings.HasPrefix(strings.ToLower(input), "https://") {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		raw, err = sub.FetchURL(ctx, nil, input, *insecure)
		if err != nil {
			return err
		}
	} else {
		raw = []byte(input)
	}

	parsed, err := sub.Parse(raw, "")
	if err != nil {
		return err
	}
	fmt.Printf("Parsed %d outbounds, %d routes\n", len(parsed.Outbounds), len(parsed.Routes))
	for _, ob := range parsed.Outbounds {
		fmt.Printf("  - %s (%s) %s%s\n", ob.Name, ob.Type, ob.Addr, ob.Endpoint)
	}
	if !*save {
		return nil
	}

	resolved, cfg, err := loadCLIConfig(*cfgPath, *envPath)
	if err != nil {
		return err
	}
	sub.MergeOutboundsWithPrefix(cfg, *name, "", parsed.Outbounds)
	if len(parsed.Routes) > 0 {
		cfg.Routes = append(cfg.Routes, parsed.Routes...)
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	ov := config.RoutesOverride{
		DefaultOutbound: cfg.DefaultOutbound,
		SSRF:            &cfg.SSRF,
		Routes:          cfg.Routes,
		Outbounds:       cfg.Outbounds,
		Geo:             optionalGeoPtr(cfg.Geo),
		DNS:             &cfg.DNS,
		LatencyTest:     &cfg.LatencyTest,
		Subscriptions:   cfg.Subscriptions,
	}
	if err := config.SaveRoutesOverride(resolved, ov); err != nil {
		return err
	}
	fmt.Printf("Saved imported config -> %s\n", config.OverridePath(resolved))
	return nil
}

func shouldDelegateImportToSync(args []string) bool {
	for _, a := range args {
		switch {
		case a == "--check" || a == "-check" || a == "--sync" || a == "-sync":
			return true
		case a == "--out" || a == "-out" || strings.HasPrefix(a, "--out=") || strings.HasPrefix(a, "-out="):
			return true
		}
	}
	return false
}

func stripImportOnlyFlags(args []string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		switch a {
		case "--check", "-check", "--sync", "-sync", "--save", "-save":
			continue
		default:
			out = append(out, a)
		}
	}
	return out
}

func runSync(args []string) error {
	return runSyncToWriter(args, os.Stdout)
}

func runSyncToWriter(args []string, outW io.Writer) error {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to existing trecta YAML config")
	envPath := fs.String("env", "", "path to .env file")
	outPathFlag := fs.String("out", "", "output trecta YAML path (defaults to --config or trecta.yaml)")
	maxLatency := fs.Duration("max-latency", 1500*time.Millisecond, "maximum allowed probe latency")
	topN := fs.Int("top", 0, "keep only top N fastest nodes (0 = unlimited)")
	concurrency := fs.Int("concurrency", 32, "number of concurrent probe workers")
	timeout := fs.Duration("timeout", 4*time.Second, "per-node probe timeout")
	testURL := fs.String("test-url", "https://www.gstatic.com/generate_204", "URL used for latency probing")
	groupBy := fs.String("group-by", "auto", "auto-grouping mode (auto|protocol|source|both)")
	prefix := fs.String("prefix", "pub:", "name prefix for managed public outbounds")
	withRules := fs.Bool("with-rules", true, "seed starter route_groups and rule_profiles when empty")
	rulesFile := fs.String("rules-file", "", "path to YAML file with custom route_groups and rule_profiles")
	rulesAlias := fs.String("rules", "", "alias for --rules-file")
	recursive := fs.Bool("recursive", false, "recursively walk directory inputs")
	insecure := fs.Bool("insecure", false, "skip TLS verification when fetching subscription URLs")
	noCheck := fs.Bool("no-check", false, "skip live latency probing and keep all deduplicated nodes")
	noBackup := fs.Bool("no-backup", false, "do not create .bak before overwriting YAML")
	fresh := fs.Bool("fresh", false, "ignore existing config outbounds and generate a standalone config")
	dryRun := fs.Bool("dry-run", false, "run load/dedup/probe/build without writing output file")
	if err := fs.Parse(args); err != nil {
		return err
	}

	inputs := fs.Args()
	if len(inputs) == 0 {
		return errors.New("usage: trecta sync [flags] <file|dir|url|uri>...")
	}

	explicitCfg := strings.TrimSpace(*cfgPath)
	outTarget := strings.TrimSpace(*outPathFlag)

	var targetPath string
	var loadTarget string
	if *fresh {
		switch {
		case outTarget != "":
			targetPath = outTarget
		case explicitCfg != "" && !config.IsRemoteURL(explicitCfg):
			targetPath = explicitCfg
		default:
			targetPath = "trecta.yaml"
		}
	} else {
		switch {
		case explicitCfg != "":
			if config.IsRemoteURL(explicitCfg) {
				cachedCfg, err := config.MaterializeRemoteConfig(context.Background(), explicitCfg, nil)
				if err != nil {
					return fmt.Errorf("load base config %q: %w", explicitCfg, err)
				}
				loadTarget = cachedCfg
				targetPath = outTarget
				if targetPath == "" {
					targetPath = "trecta.yaml"
				}
			} else {
				loadTarget = explicitCfg
				targetPath = outTarget
				if targetPath == "" {
					targetPath = explicitCfg
				}
			}
		case outTarget != "":
			targetPath = outTarget
			if info, statErr := os.Stat(outTarget); statErr == nil && !info.IsDir() {
				loadTarget = outTarget
			}
		default:
			resolved, hasConfig := config.ResolvePath("")
			if hasConfig {
				loadTarget = resolved
				targetPath = resolved
			} else {
				targetPath = "trecta.yaml"
			}
		}
	}

	var existing *trectacore.Config
	if loadTarget != "" {
		if _, _, err := config.LoadDotEnv(*envPath, loadTarget); err != nil {
			return err
		}
		cfg, err := config.Load(loadTarget)
		if err != nil {
			return fmt.Errorf("load base config %q: %w", loadTarget, err)
		}
		existing = cfg
	}

	ctx := context.Background()
	cands, reports, err := sub.LoadSources(ctx, inputs, sub.LoadOptions{
		Recursive: *recursive,
		Insecure:  *insecure,
		Timeout:   30 * time.Second,
	})
	if err != nil {
		return err
	}

	deduped, dropped := builder.Deduplicate(cands)
	summary := builder.ProbeCandidates(ctx, deduped, builder.ProbeOptions{
		Concurrency: *concurrency,
		Timeout:     *timeout,
		TestURL:     *testURL,
		MaxLatency:  *maxLatency,
		TopN:        *topN,
		SkipCheck:   *noCheck,
	})
	summary.TotalParsed = len(cands)
	summary.DedupRemoved = dropped

	rulesPath := strings.TrimSpace(*rulesFile)
	if rulesPath == "" {
		rulesPath = strings.TrimSpace(*rulesAlias)
	}
	var customRules *builder.RulesTemplate
	if rulesPath != "" {
		tpl, err := config.LoadRulesTemplate(rulesPath)
		if err != nil {
			return err
		}
		customRules = tpl
	}

	buildRes := builder.Build(existing, summary.Kept, builder.GroupOptions{
		Prefix:         *prefix,
		GroupBy:        *groupBy,
		WithRules:      *withRules,
		DefaultToProxy: true,
		TestURL:        *testURL,
		CustomRules:    customRules,
	})

	if err := config.MergeAndWriteYAML(targetPath, buildRes, config.MergeOptions{
		SourcePath: loadTarget,
		Fresh:      *fresh,
		NoBackup:   *noBackup,
		DryRun:     *dryRun,
	}); err != nil {
		return err
	}
	if !*dryRun {
		if err := config.ReconcileOverrideAfterSync(targetPath, *fresh, customRules != nil); err != nil {
			return err
		}
	}

	fmt.Fprintln(outW, "Sources:")
	for _, rep := range reports {
		if rep.Error != "" {
			fmt.Fprintf(outW, "  [ERR] %s (%s): %s\n", rep.SourceName, rep.Kind, rep.Error)
		} else {
			fmt.Fprintf(outW, "  [OK]  %s (%s): %d parsed\n", rep.SourceName, rep.Kind, rep.Parsed)
		}
	}

	fmt.Fprintf(outW, "Summary: Parsed=%d  Deduped=%d  Failed=%d  Slow=%d  Kept=%d",
		summary.TotalParsed, summary.DedupRemoved, summary.ProbeFailed, summary.SlowRemoved, len(summary.Kept))
	if summary.TruncatedByTop > 0 {
		fmt.Fprintf(outW, "  Truncated=%d", summary.TruncatedByTop)
	}
	fmt.Fprintln(outW)

	if len(buildRes.PublicNodes) > 0 {
		limit := len(buildRes.PublicNodes)
		if limit > 10 {
			limit = 10
		}
		fmt.Fprintf(outW, "Top %d fastest nodes:\n", limit)
		for i := 0; i < limit; i++ {
			tc := buildRes.PublicNodes[i]
			addr := tc.Candidate.Outbound.Addr
			if addr == "" {
				addr = tc.Candidate.Outbound.Endpoint
			}
			rtt := "skipped"
			if !*noCheck {
				rtt = fmt.Sprintf("%d ms", tc.LatencyMS)
			}
			fmt.Fprintf(outW, "  %-28s %-10s %-22s %s\n",
				tc.Candidate.Outbound.Name, tc.Candidate.Outbound.Type, addr, rtt)
		}
	}

	if len(buildRes.AutoPoolNames) > 0 {
		fmt.Fprintf(outW, "Groups built: %s\n", strings.Join(buildRes.AutoPoolNames, ", "))
	}
	if buildRes.SeededRules {
		fmt.Fprintf(outW, "Route groups seeded: %d (active profile: %s)\n",
			len(buildRes.RouteGroups), buildRes.ActiveRuleProfile)
	}

	statusNote := ""
	if *dryRun {
		statusNote = " [dry-run]"
	} else if *noBackup {
		statusNote = " [no-backup]"
	}
	fmt.Fprintf(outW, "Output: %s%s\n", targetPath, statusNote)
	return nil
}

func runProbe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to trecta YAML/JSON config")
	envPath := fs.String("env", "", "path to .env file")
	outbound := fs.String("outbound", "", "specific outbound to probe (default = DefaultOutbound)")
	group := fs.String("group", "", "benchmark all members of a proxy group / pool")
	leak := fs.Bool("leak", false, "compare direct vs proxy exit IP to detect IP/IPv6 leaks")
	all := fs.Bool("all", false, "benchmark all configured outbounds")
	testURL := fs.String("url", "", "override latency test URL")
	geoURL := fs.String("geo-url", "", "override exit Geo/IP JSON URL")
	if err := fs.Parse(args); err != nil {
		return err
	}

	_, cfg, err := loadCLIConfig(*cfgPath, *envPath)
	if err != nil {
		return err
	}
	geomgr.ApplyDefaultGeoPaths(cfg)
	reg := trectacore.DefaultRegistry()
	xtransports.RegisterAll(reg)
	eng, err := trectacore.New(cfg, trectacore.WithTransportRegistry(reg))
	if err != nil {
		return err
	}
	defer eng.Shutdown(context.Background())

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	gURL := *geoURL
	if gURL == "" {
		gURL = cfg.LatencyTest.GeoURL
	}

	if *leak {
		res := eng.CheckLeaks(ctx)
		fmt.Printf("Direct Exit: %s (ipv6=%v, err=%s)\n", res.DirectProbe.ExitIP, res.IPv6Direct, res.DirectProbe.Error)
		fmt.Printf("Proxy Exit:  %s (ipv6=%v, err=%s)\n", res.ProxyProbe.ExitIP, res.IPv6Proxy, res.ProxyProbe.Error)
		fmt.Printf("Potential IP Leak: %v\n", res.PotentialIPLeak)
		return nil
	}

	if *group != "" {
		res, err := eng.BenchmarkGroup(ctx, *group, *testURL, gURL)
		if err != nil {
			return err
		}
		fmt.Printf("Group: %s  Leader: %s\n", res.Group, res.Leader)
		for _, r := range res.Results {
			if r.OK {
				fmt.Printf("  %-18s %-10s %5d ms  OK\n", r.Outbound, r.Type, r.LatencyMS)
			} else {
				fmt.Printf("  %-18s %-10s   ERR     %s\n", r.Outbound, r.Type, r.Error)
			}
		}
		return nil
	}

	if *all {
		results := eng.BenchmarkOutbounds(ctx, *testURL)
		for _, r := range results {
			if r.OK {
				fmt.Printf("%-18s %-10s %5d ms  OK\n", r.Outbound, r.Type, r.LatencyMS)
			} else {
				fmt.Printf("%-18s %-10s   ERR     %s\n", r.Outbound, r.Type, r.Error)
			}
		}
		return nil
	}

	r := eng.ProbeOutbound(ctx, *outbound, *testURL, gURL)
	if !r.OK {
		return fmt.Errorf("%s probe failed: %s", r.Outbound, r.Error)
	}
	fmt.Printf("Outbound: %s (%s)\n", r.Outbound, r.Type)
	fmt.Printf("Ping:     %d ms (%s)\n", r.LatencyMS, r.TargetURL)
	if r.ExitIP != "" {
		fmt.Printf("Exit IP:  %s\n", r.ExitIP)
	}
	if r.Country != "" || r.CountryCode != "" {
		fmt.Printf("Country:  %s (%s)\n", r.Country, r.CountryCode)
	}
	if r.ISP != "" {
		fmt.Printf("ISP:      %s\n", r.ISP)
	}
	return nil
}

func runMode(args []string) error {
	fs := flag.NewFlagSet("mode", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to trecta YAML/JSON config")
	envPath := fs.String("env", "", "path to .env file")
	adminAddr := fs.String("admin", "127.0.0.1:9091", "Control API address for live update")
	if err := fs.Parse(args); err != nil {
		return err
	}
	resolved, cfg, err := loadCLIConfig(*cfgPath, *envPath)
	if err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		m := cfg.Mode
		if m == "" {
			m = trectacore.ModeRule
		}
		fmt.Println(m)
		return nil
	}
	mode, err := trectacore.NormalizeMode(rest[0])
	if err != nil {
		return err
	}
	ov := config.RoutesOverride{
		Mode:            mode,
		DefaultOutbound: cfg.DefaultOutbound,
		SSRF:            &cfg.SSRF,
		Routes:          cfg.Routes,
		Outbounds:       cfg.Outbounds,
		Geo:             optionalGeoPtr(cfg.Geo),
		DNS:             &cfg.DNS,
		LatencyTest:     &cfg.LatencyTest,
		Subscriptions:   cfg.Subscriptions,
		Diagram:         config.LoadDiagramLayout(resolved),
	}
	if err := config.SaveRoutesOverride(resolved, ov); err != nil {
		return err
	}
	// Best-effort live update if daemon is running.
	if *adminAddr != "" {
		body, _ := json.Marshal(map[string]string{"mode": mode})
		req, err := http.NewRequest(http.MethodPut, "http://"+strings.TrimPrefix(*adminAddr, "http://")+"/api/v1/mode", strings.NewReader(string(body)))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			cli := &http.Client{Timeout: 800 * time.Millisecond}
			if resp, err := cli.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		}
	}
	fmt.Printf("Mode set to %s (saved %s)\n", mode, config.OverridePath(resolved))
	return nil
}

func normalizeControlURL(raw string) string {
	u := strings.TrimSpace(raw)
	if u == "" {
		u = "http://127.0.0.1:9091"
	}
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		u = "http://" + u
	}
	return strings.TrimRight(u, "/")
}

func runConfigs(args []string) error {
	fs := flag.NewFlagSet("configs", flag.ContinueOnError)
	controlURL := fs.String("control", "http://127.0.0.1:9091", "trecta Control API URL")
	if err := fs.Parse(args); err != nil {
		return err
	}

	baseURL := normalizeControlURL(*controlURL)
	cli := &http.Client{Timeout: 2 * time.Second}
	resp, err := cli.Get(baseURL + "/api/v1/configs")
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			var payload struct {
				Active  string               `json:"active"`
				Configs []config.ConfigEntry `json:"configs"`
			}
			if decErr := json.NewDecoder(resp.Body).Decode(&payload); decErr != nil {
				return fmt.Errorf("decode /api/v1/configs: %w", decErr)
			}
			printConfigList(payload.Configs, false)
			return nil
		}
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("GET /api/v1/configs returned %d: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes)))
	}

	resolved, _ := config.ResolvePath("")
	entries := config.DiscoverConfigs(resolved)
	printConfigList(entries, true)
	return nil
}

func printConfigList(entries []config.ConfigEntry, offline bool) {
	if offline {
		fmt.Println("Discovered configs (offline):")
	} else {
		fmt.Println("Discovered configs:")
	}
	if len(entries) == 0 {
		fmt.Println("  (none)")
		return
	}
	for _, entry := range entries {
		mark := " "
		if entry.Active {
			mark = "*"
		}
		fmt.Printf("%s %-24s %s\n", mark, entry.Name, entry.Path)
	}
}

func runSwitch(args []string) error {
	fs := flag.NewFlagSet("switch", flag.ContinueOnError)
	controlURL := fs.String("control", "http://127.0.0.1:9091", "trecta Control API URL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) != 1 || strings.TrimSpace(rest[0]) == "" {
		return fmt.Errorf("usage: trecta switch [--control http://127.0.0.1:9091] <config.yaml>")
	}
	target := strings.TrimSpace(rest[0])

	baseURL := normalizeControlURL(*controlURL)
	reqBody, err := json.Marshal(map[string]string{"path": target})
	if err != nil {
		return err
	}
	cli := &http.Client{Timeout: 5 * time.Second}
	resp, err := cli.Post(baseURL+"/api/v1/configs/switch", "application/json", strings.NewReader(string(reqBody)))
	if err != nil {
		return fmt.Errorf("connect %s: %w", baseURL, err)
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var errResp struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(bodyBytes, &errResp) == nil && errResp.Error != "" {
			return errors.New(errResp.Error)
		}
		return fmt.Errorf("POST /api/v1/configs/switch returned %d: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes)))
	}

	var snap daemon.SettingsSnapshot
	if err := json.Unmarshal(bodyBytes, &snap); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}

	outboundCount := len(snap.OutboundNames)
	routeCount := 0
	if routesResp, rErr := cli.Get(baseURL + "/api/v1/routes"); rErr == nil {
		defer routesResp.Body.Close()
		if routesResp.StatusCode == http.StatusOK {
			var rSnap daemon.RoutesSnapshot
			if json.NewDecoder(routesResp.Body).Decode(&rSnap) == nil {
				routeCount = len(rSnap.Routes)
				if outboundCount == 0 {
					outboundCount = len(rSnap.Outbounds)
				}
			}
		}
	}

	fmt.Printf("Switched config -> %s\n", snap.ConfigPath)
	fmt.Printf("  Mode:            %s\n", snap.Mode)
	fmt.Printf("  DefaultOutbound: %s\n", snap.DefaultOutbound)
	fmt.Printf("  Outbounds:       %d\n", outboundCount)
	fmt.Printf("  Routes:          %d\n", routeCount)
	return nil
}

func optionalGeoPtr(g trectacore.GeoConfig) *trectacore.GeoConfig {
	if g == (trectacore.GeoConfig{}) {
		return nil
	}
	cp := g
	if g.ResolveForGeoIP != nil {
		v := *g.ResolveForGeoIP
		cp.ResolveForGeoIP = &v
	}
	return &cp
}

func runGeo(args []string) error {
	return runGeoToWriter(args, os.Stdout)
}

func runGeoToWriter(args []string, outW io.Writer) error {
	subCmd := "status"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		subCmd = strings.ToLower(strings.TrimSpace(args[0]))
		args = args[1:]
	}

	fs := flag.NewFlagSet("geo "+subCmd, flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to trecta YAML/JSON config")
	envPath := fs.String("env", "", "path to .env file")
	geoIPURL := fs.String("geoip-url", "", "override geoip.dat download URL")
	geoSiteURL := fs.String("geosite-url", "", "override geosite.dat download URL")
	skipGeoIP := fs.Bool("skip-geoip", false, "skip downloading geoip.dat")
	skipGeoSite := fs.Bool("skip-geosite", false, "skip downloading geosite.dat")
	jsonOut := fs.Bool("json", false, "output result as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}

	_, cfg, err := loadCLIConfig(*cfgPath, *envPath)
	if err != nil {
		return err
	}

	switch subCmd {
	case "status":
		st := geomgr.InspectStatus(cfg)
		if *jsonOut {
			enc := json.NewEncoder(outW)
			enc.SetIndent("", "  ")
			return enc.Encode(st)
		}
		fmt.Fprintf(outW, "Cache Dir:         %s\n", st.CacheDir)
		printGeoFileStatus(outW, "GeoIP", st.GeoIPPath, st.GeoIPExists, st.GeoIPSize, st.GeoIPModTime, st.GeoIPURL)
		printGeoFileStatus(outW, "GeoSite", st.GeoSitePath, st.GeoSiteExists, st.GeoSiteSize, st.GeoSiteModTime, st.GeoSiteURL)
		fmt.Fprintf(outW, "Builtin Fallback:  %v\n", !st.DisableBuiltinFallback)
		fmt.Fprintf(outW, "Resolve For GeoIP: %v\n", st.ResolveForGeoIP)
		if st.Stats != nil {
			fmt.Fprintf(outW, "Loaded Stats:      geoip_codes=%d geoip_prefixes=%d (format=%s) geosite_categories=%d geosite_rules=%d (format=%s)\n",
				st.Stats.GeoIPCodes, st.Stats.GeoIPPrefixes, formatOrBuiltin(st.Stats.GeoIPFormat),
				st.Stats.GeoSiteCategories, st.Stats.GeoSiteRules, formatOrBuiltin(st.Stats.GeoSiteFormat))
		}
		if st.LoadError != "" {
			fmt.Fprintf(outW, "Load Error:        %s\n", st.LoadError)
		}
		return nil

	case "update":
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		res, err := geomgr.Update(ctx, cfg, geomgr.UpdateOptions{
			GeoIPURL:    *geoIPURL,
			GeoSiteURL:  *geoSiteURL,
			SkipGeoIP:   *skipGeoIP,
			SkipGeoSite: *skipGeoSite,
		})
		if err != nil {
			return err
		}
		if *jsonOut {
			enc := json.NewEncoder(outW)
			enc.SetIndent("", "  ")
			return enc.Encode(res)
		}
		if res.GeoIPPath != "" {
			fmt.Fprintf(outW, "GeoIP Updated:     %s (%d bytes)\n", res.GeoIPPath, res.GeoIPBytes)
		}
		if res.GeoSitePath != "" {
			fmt.Fprintf(outW, "GeoSite Updated:   %s (%d bytes)\n", res.GeoSitePath, res.GeoSiteBytes)
		}
		fmt.Fprintf(outW, "Stats:             geoip_codes=%d geoip_prefixes=%d (format=%s) geosite_categories=%d geosite_rules=%d (format=%s)\n",
			res.Stats.GeoIPCodes, res.Stats.GeoIPPrefixes, formatOrBuiltin(res.Stats.GeoIPFormat),
			res.Stats.GeoSiteCategories, res.Stats.GeoSiteRules, formatOrBuiltin(res.Stats.GeoSiteFormat))
		return nil

	case "test":
		rest := fs.Args()
		if len(rest) != 1 || strings.TrimSpace(rest[0]) == "" {
			return errors.New("usage: trecta geo test [--config path] [--env path] [--json] <host-or-ip>")
		}
		res, err := geomgr.TestLookup(cfg, rest[0])
		if err != nil {
			return err
		}
		if *jsonOut {
			enc := json.NewEncoder(outW)
			enc.SetIndent("", "  ")
			return enc.Encode(res)
		}
		fmt.Fprintf(outW, "Target:            %s\n", res.Target)
		if res.IsIP {
			fmt.Fprintf(outW, "Type:              ip\n")
			fmt.Fprintf(outW, "IP:                %s\n", res.IP)
		} else {
			fmt.Fprintf(outW, "Type:              host\n")
			fmt.Fprintf(outW, "Host:              %s\n", res.Host)
			if len(res.ResolvedIPs) > 0 {
				fmt.Fprintf(outW, "Resolved IPs:      %s\n", strings.Join(res.ResolvedIPs, ", "))
			}
		}
		fmt.Fprintf(outW, "GeoIP Matches:     %s\n", joinOrNone(res.GeoIPMatches))
		fmt.Fprintf(outW, "GeoSite Matches:   %s\n", joinOrNone(res.GeoSiteMatches))
		fmt.Fprintf(outW, "Stats:             geoip_codes=%d geoip_prefixes=%d geosite_categories=%d geosite_rules=%d\n",
			res.Stats.GeoIPCodes, res.Stats.GeoIPPrefixes, res.Stats.GeoSiteCategories, res.Stats.GeoSiteRules)
		return nil

	default:
		return fmt.Errorf("unknown geo subcommand %q (expected status|update|test)", subCmd)
	}
}

func printGeoFileStatus(outW io.Writer, label, path string, exists bool, size int64, modTime time.Time, dlURL string) {
	displayPath := path
	if displayPath == "" {
		displayPath = "(none; builtin fallback)"
	}
	status := "missing"
	if exists {
		status = fmt.Sprintf("present (%d bytes, updated %s)", size, modTime.Format(time.RFC3339))
	} else if path == "" {
		status = "not downloaded"
	}
	fmt.Fprintf(outW, "%-18s %s\n", label+" Path:", displayPath)
	fmt.Fprintf(outW, "%-18s %s\n", label+" Status:", status)
	fmt.Fprintf(outW, "%-18s %s\n", label+" URL:", dlURL)
}

func formatOrBuiltin(f string) string {
	if strings.TrimSpace(f) == "" {
		return "builtin"
	}
	return f
}

func joinOrNone(items []string) string {
	if len(items) == 0 {
		return "(none)"
	}
	return strings.Join(items, ", ")
}

func printUsage() {
	fmt.Print(`trecta - modular proxy daemon, TUI & egress gateway

Usage:
  trecta <command> [flags]

Commands:
  start       Start proxy daemon, Control API, and interactive GoatUI dashboard (use -d/--daemon to keep daemon running in background)
  serve       Start headless proxy listener and flecta Control API (use -d/--daemon for background)
  stop        Stop a running background trecta daemon cleanly
  status      Show status of the background or reachable trecta daemon
  tui         Launch standalone GoatUI monitor connected to Control API (auto-discovers PID file)
  sysproxy    Manage OS system proxy (on|off|status) on Windows and Linux (GNOME/KDE)
  autostart   Manage login autostart for trecta serve (on|off|status) on Windows and Linux
  env         Print shell proxy exports (eval $(trecta env) or eval $(trecta env --off))
  ca          Manage local MITM Root CA (init|install|path)
  tun         Inspect or set up TUN backend (check|install|uninstall|install-wintun)
  exec        Run a command through trecta with VCR record/replay
  share       Generate PAC script, outbound share URIs, full config QR, and table QR
  sub         Manage proxy URL subscriptions (list|add|update|remove)
  import      Import proxy config/URI/subscription (or delegate to sync with --check/--out/paths)
  sync        Load, deduplicate, probe, group, and merge proxy sources into trecta.yaml (--fresh for standalone)
  probe       Measure proxy latency, exit IP, group benchmarks (--group), or leaks (--leak)
  mode        Get or set global routing mode (rule|global|direct)
  configs     List discovered configuration files (* = active)
  switch      Hot-switch the running daemon to another config file
  geo         Inspect, update, or test GeoIP/GeoSite databases (status|update|test)
  keygen      Generate cryptographic keys and IDs (reality)
  server      Bootstrap server configs and client share URIs (init)
  validate    Validate trecta YAML/JSON configuration
  version     Print trecta version

Flags (start/serve/validate/exec/share/sub/import/probe/geo):
  --config path   Path to trecta YAML/JSON file (auto-discovers trecta.yaml)
  --env path      Path to .env file (auto-discovers .env in cwd or config dir)
`)
}
