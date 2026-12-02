// Command trecta runs the proxy daemon, Control API, GoatUI dashboard,
// and CLI utilities backed by trectacore and flecta.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/baibeicha/flecta"
	fgui "github.com/baibeicha/flecta/goatui"
	"github.com/baibeicha/flecta/lifecycle"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/health"
	"github.com/baibeicha/flecta/web/metrics"
	"github.com/baibeicha/trecta/internal/ca"
	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trecta/internal/share"
	"github.com/baibeicha/trecta/internal/sysproxy"
	"github.com/baibeicha/trecta/internal/tui"
	ivcr "github.com/baibeicha/trecta/internal/vcr"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/tun"
)

const version = "0.1.0-dev"

func main() {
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
	configPath string
	envPath    string
	listenAddr string
	adminAddr  string
	allowLocal bool
	sysProxy   bool
	tun        bool
	mitm       bool
	vcrMode    string
	vcrDB      string
	listenSet  bool
	adminSet   bool
}

func parseDaemonFlags(name string, args []string) (daemonFlags, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to YAML/JSON config file (defaults to trecta.yaml/config.yaml if present)")
	envPath := fs.String("env", "", "path to .env file (auto-discovers .env in working or config directory)")
	listenAddr := fs.String("listen", "127.0.0.1:8080", "proxy listen address")
	adminAddr := fs.String("admin", "127.0.0.1:9091", "Control API / flecta HTTP listen address")
	allowLocal := fs.Bool("allow-local", false, "allow proxying to 127.0.0.1/32 (dev only)")
	sysProxyFlag := fs.Bool("sysproxy", false, "enable OS system proxy on start and restore on exit")
	tunFlag := fs.Bool("tun", false, "enable TUN virtual network adapter (requires admin/Wintun)")
	mitmFlag := fs.Bool("mitm", false, "enable MITM TLS inspection")
	vcrMode := fs.String("vcr-mode", "", "VCR mode override (off|record|replay|auto)")
	vcrDB := fs.String("vcr-db", "", "SQLite VCR database path")
	if err := fs.Parse(args); err != nil {
		return daemonFlags{}, err
	}
	out := daemonFlags{
		configPath: *cfgPath,
		envPath:    *envPath,
		listenAddr: *listenAddr,
		adminAddr:  *adminAddr,
		allowLocal: *allowLocal,
		sysProxy:   *sysProxyFlag,
		tun:        *tunFlag,
		mitm:       *mitmFlag,
		vcrMode:    *vcrMode,
		vcrDB:      *vcrDB,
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
	resolvedPath, hasConfig := config.ResolvePath(flags.configPath)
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
	opts = append(opts,
		flecta.Value(daemon.Options{
			ListenAddr:     listenAddr,
			ListenOverride: flags.listenSet,
			ConfigPath:     resolvedPath,
			EnvPath:        envPath,
			EnvExplicit:    flags.envPath != "",
			Config:         cfg,
			SysProxy:       flags.sysProxy,
			TUN:            flags.tun,
			MITM:           flags.mitm,
			VCRMode:        flags.vcrMode,
			VCRDB:          flags.vcrDB,
		}),
		flecta.Of(daemon.New),
	)
	opts = append(opts, extra...)

	return flecta.New(opts...), nil
}

func runStart(args []string) error {
	flags, err := parseDaemonFlags("start", args)
	if err != nil {
		return err
	}

	fgui.Enable()
	fgui.EnableInspector()

	app, err := buildDaemonApp(flags,
		flecta.Set("flecta.goatui.title", "trecta"),
		flecta.Set("flecta.goatui.mode", fgui.ModeApp),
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
	app, err := buildDaemonApp(flags)
	if err != nil {
		return err
	}
	return lifecycle.Run(app,
		lifecycle.WithBuildTimeout(15*time.Second),
		lifecycle.WithStopTimeout(10*time.Second),
	)
}

func runTUI(args []string) error {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	controlURL := fs.String("admin", "http://127.0.0.1:9091", "trecta Control API URL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return tui.Run(*controlURL)
}

func runValidate(args []string) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to YAML/JSON config file")
	envPath := fs.String("env", "", "path to .env file (auto-discovers .env if omitted)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	resolved, ok := config.ResolvePath(*cfgPath)
	if _, _, err := config.LoadDotEnv(*envPath, resolved); err != nil {
		return err
	}
	if !ok {
		if err := trectacore.DefaultConfig().Validate(); err != nil {
			return err
		}
		fmt.Println("config valid (default)")
		return nil
	}
	if _, err := config.Load(resolved); err != nil {
		return err
	}
	fmt.Printf("config valid (%s)\n", resolved)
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

	resolved, hasConfig := config.ResolvePath(*cfgPath)
	if _, _, err := config.LoadDotEnv(*envPath, resolved); err != nil {
		return err
	}
	var cfg *trectacore.Config
	var err error
	if hasConfig {
		cfg, err = config.Load(resolved)
		if err != nil {
			return err
		}
	} else {
		cfg = trectacore.DefaultConfig()
	}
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
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch sub {
	case "check", "status":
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
	case "install-wintun", "install", "ensure":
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
		return fmt.Errorf("unknown tun subcommand %q (expected check|install-wintun)", sub)
	}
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

	resolved, hasConfig := config.ResolvePath(*cfgPath)
	if _, _, err := config.LoadDotEnv(*envPath, resolved); err != nil {
		return err
	}
	var cfg *trectacore.Config
	var err error
	if hasConfig {
		cfg, err = config.Load(resolved)
		if err != nil {
			return err
		}
	} else {
		cfg = trectacore.DefaultConfig()
	}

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

func printUsage() {
	fmt.Print(`trecta - modular proxy daemon, TUI & egress gateway

Usage:
  trecta <command> [flags]

Commands:
  start       Start proxy daemon, Control API, and interactive GoatUI dashboard
  serve       Start headless proxy listener and flecta Control API
  tui         Launch standalone GoatUI monitor connected to Control API
  sysproxy    Manage OS system proxy (on|off|status)
  ca          Manage local MITM Root CA (init|install|path)
  tun         Inspect or install Windows Wintun DLL (check|install-wintun)
  exec        Run a command through trecta with VCR record/replay
  share       Generate PAC script, outbound share URIs, and QR codes
  validate    Validate trecta YAML/JSON configuration
  version     Print trecta version

Flags (start/serve/validate/exec/share):
  --config path   Path to trecta YAML/JSON file (auto-discovers trecta.yaml)
  --env path      Path to .env file (auto-discovers .env in cwd or config dir)
`)
}
