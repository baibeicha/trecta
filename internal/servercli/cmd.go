// Package servercli implements the CLI entrypoint for the headless trecta-server binary.
package servercli

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/baibeicha/flecta/lifecycle"
	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trecta/internal/serverrt"
	"github.com/baibeicha/trecta/internal/share"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/presets"
	"github.com/baibeicha/trectacore/xtransports"
	"github.com/baibeicha/trectacore/xtransports/reality"
	"gopkg.in/yaml.v3"
)

const version = "0.1.0-b.8"

// Main runs the trecta-server CLI.
func Main() {
	if len(os.Args) < 2 {
		printUsage()
		return
	}

	switch os.Args[1] {
	case "serve":
		if err := runServe(os.Args[2:]); err != nil {
			slog.Error("serve failed", "err", err)
			os.Exit(1)
		}
	case "validate":
		if err := runValidate(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "invalid config: %v\n", err)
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
	case "audit":
		if err := runAudit(os.Args[2:], os.Stdout, os.Stderr); err != nil {
			fmt.Fprintf(os.Stderr, "audit failed: %v\n", err)
			os.Exit(1)
		}
	case "version", "-v", "--version":
		fmt.Printf("trecta-server %s\n", version)
	case "-h", "--help", "help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
		printUsage()
		os.Exit(2)
	}
}

func parseServeFlags(args []string) (serverrt.Options, error) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to YAML/JSON config file (defaults to trecta.yaml/config.yaml if present)")
	envPath := fs.String("env", "", "path to .env file (auto-discovers .env in working or config directory)")
	listenAddr := fs.String("listen", ":443", "proxy listen address")
	adminAddr := fs.String("admin", "127.0.0.1:9091", "Control API / flecta HTTP listen address")
	adminToken := fs.String("admin-token", "", "Admin API auth token (or set TRECTA_ADMIN_TOKEN)")
	adminCert := fs.String("admin-cert", "", "Control API TLS certificate PEM path (or set TRECTA_ADMIN_CERT)")
	adminKey := fs.String("admin-key", "", "Control API TLS private key PEM path (or set TRECTA_ADMIN_KEY)")
	adminClientCA := fs.String("admin-client-ca", "", "Control API client CA PEM path for mTLS (or set TRECTA_ADMIN_CLIENT_CA)")
	allowLocal := fs.Bool("allow-local", false, "allow proxying to 127.0.0.1/32 (dev only)")
	panelURL := fs.String("panel-url", "", "Trecta panel base URL for pull-mode registration (or set TRECTA_PANEL_URL)")
	panelEnrollToken := fs.String("panel-enroll-token", "", "Panel node enrollment token (or set TRECTA_PANEL_ENROLL_TOKEN)")
	panelStateDir := fs.String("panel-state-dir", "", "Directory to persist panel-agent.json (or set TRECTA_PANEL_STATE_DIR)")
	nodeName := fs.String("node-name", "", "Node display name for panel registration (or set TRECTA_NODE_NAME)")
	nodeRegion := fs.String("node-region", "", "Node region for panel registration (or set TRECTA_NODE_REGION)")
	nodePublicHost := fs.String("node-public-host", "", "Node public IP or domain for panel registration (or set TRECTA_NODE_PUBLIC_HOST)")
	panelInsecure := fs.Bool("panel-insecure", false, "Skip TLS verification when connecting to panel (or set TRECTA_PANEL_INSECURE)")
	panelHeartbeat := fs.Duration("panel-heartbeat-interval", 0, "Panel heartbeat interval (or set TRECTA_PANEL_HEARTBEAT_INTERVAL, default 10s)")
	auditEnabled := fs.Bool("audit", true, "Enable compressed binary connection audit log (or set TRECTA_AUDIT_ENABLED)")
	auditDir := fs.String("audit-dir", "", "Directory for binary audit logs (or set TRECTA_AUDIT_DIR, default <panel-state-dir>/audit)")
	auditRetention := fs.Int("audit-retention", 0, "Audit log retention in days (or set TRECTA_AUDIT_RETENTION_DAYS, default 365)")
	auditMaxBytes := fs.String("audit-max-bytes", "", "Maximum audit log footprint (or set TRECTA_AUDIT_MAX_BYTES, default 20GiB)")
	if err := fs.Parse(args); err != nil {
		return serverrt.Options{}, err
	}

	visited := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
	})

	insecure := *panelInsecure
	if !visited["panel-insecure"] {
		if raw := strings.TrimSpace(os.Getenv("TRECTA_PANEL_INSECURE")); raw != "" {
			v, err := strconv.ParseBool(raw)
			if err != nil {
				return serverrt.Options{}, fmt.Errorf("invalid TRECTA_PANEL_INSECURE %q: %w", raw, err)
			}
			insecure = v
		}
	}

	hbInterval := *panelHeartbeat
	if !visited["panel-heartbeat-interval"] {
		if raw := strings.TrimSpace(os.Getenv("TRECTA_PANEL_HEARTBEAT_INTERVAL")); raw != "" {
			d, err := time.ParseDuration(raw)
			if err != nil {
				return serverrt.Options{}, fmt.Errorf("invalid TRECTA_PANEL_HEARTBEAT_INTERVAL %q: %w", raw, err)
			}
			hbInterval = d
		}
	}

	resolvedStateDir := strOrEnv(*panelStateDir, "TRECTA_PANEL_STATE_DIR")
	auditDisabled, resolvedAuditDir, resolvedAuditDays, resolvedAuditMaxBytes, err := resolveServeAuditOptions(
		resolvedStateDir,
		visited["audit"],
		*auditEnabled,
		*auditDir,
		*auditRetention,
		*auditMaxBytes,
	)
	if err != nil {
		return serverrt.Options{}, err
	}

	opts := serverrt.Options{
		ConfigPath:             *cfgPath,
		EnvPath:                *envPath,
		ListenAddr:             *listenAddr,
		ListenOverride:         visited["listen"],
		AdminAddr:              *adminAddr,
		AdminSet:               visited["admin"],
		AdminToken:             strOrEnv(*adminToken, "TRECTA_ADMIN_TOKEN"),
		AdminCertPath:          strOrEnv(*adminCert, "TRECTA_ADMIN_CERT"),
		AdminKeyPath:           strOrEnv(*adminKey, "TRECTA_ADMIN_KEY"),
		AdminClientCAPath:      strOrEnv(*adminClientCA, "TRECTA_ADMIN_CLIENT_CA"),
		AllowLocal:             *allowLocal,
		PanelURL:               strOrEnv(*panelURL, "TRECTA_PANEL_URL"),
		PanelEnrollToken:       strOrEnv(*panelEnrollToken, "TRECTA_PANEL_ENROLL_TOKEN"),
		PanelStateDir:          resolvedStateDir,
		NodeName:               strOrEnv(*nodeName, "TRECTA_NODE_NAME"),
		NodeRegion:             strOrEnv(*nodeRegion, "TRECTA_NODE_REGION"),
		NodePublicHost:         strOrEnv(*nodePublicHost, "TRECTA_NODE_PUBLIC_HOST"),
		PanelInsecure:          insecure,
		PanelHeartbeatInterval: hbInterval,
		AuditDisabled:          auditDisabled,
		AuditDir:               resolvedAuditDir,
		AuditRetentionDays:     resolvedAuditDays,
		AuditMaxBytes:          resolvedAuditMaxBytes,
	}
	return opts, nil
}

func strOrEnv(flagVal, envKey string) string {
	if v := strings.TrimSpace(flagVal); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv(envKey))
}

func runServe(args []string) error {
	opts, err := parseServeFlags(args)
	if err != nil {
		return err
	}
	app, err := serverrt.BuildApp(opts)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	runner := lifecycle.New(app,
		lifecycle.WithBuildTimeout(20*time.Second),
		lifecycle.WithStopTimeout(10*time.Second),
	)
	if err := runner.Start(ctx); err != nil {
		return err
	}
	waitErr := runner.Wait(ctx)
	stopErr := runner.Stop(context.Background())
	return errors.Join(waitErr, stopErr)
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
	if err := validateEngineConfig(cfg); err != nil {
		return err
	}
	fmt.Printf("config valid (%s)\n", sourceLabel)
	return nil
}

func validateEngineConfig(cfg *trectacore.Config) error {
	reg := presets.DefaultRegistry()
	xtransports.RegisterAll(reg)
	inReg := presets.DefaultInboundRegistry()
	xtransports.RegisterInboundAll(inReg)
	eng, err := trectacore.New(cfg,
		trectacore.WithTransportRegistry(reg),
		trectacore.WithInboundRegistry(inReg),
	)
	if err != nil {
		return err
	}
	return eng.Shutdown(context.Background())
}

type realityKeygenOutput struct {
	PrivateKey string   `json:"private_key"`
	PublicKey  string   `json:"public_key"`
	UUID       string   `json:"uuid"`
	ShortIDs   []string `json:"short_ids"`
}

func runKeygen(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: trecta-server keygen reality [--short-ids N] [--json]")
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "reality":
		return runKeygenReality(args[1:], os.Stdout)
	default:
		return fmt.Errorf("unknown keygen target %q (expected: reality)", args[0])
	}
}

func runKeygenReality(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("keygen reality", flag.ContinueOnError)
	shortIDCount := fs.Int("short-ids", 2, "number of 8-byte hex short IDs to generate")
	jsonOut := fs.Bool("json", false, "output as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *shortIDCount < 1 {
		return fmt.Errorf("--short-ids must be >= 1, got %d", *shortIDCount)
	}

	priv, pub, err := reality.GenerateX25519Keypair()
	if err != nil {
		return err
	}
	uuid, err := generateUUIDv4()
	if err != nil {
		return err
	}
	shortIDs := make([]string, *shortIDCount)
	for i := range shortIDs {
		sid, err := generateRandomHex(8)
		if err != nil {
			return err
		}
		shortIDs[i] = sid
	}

	res := realityKeygenOutput{
		PrivateKey: priv,
		PublicKey:  pub,
		UUID:       uuid,
		ShortIDs:   shortIDs,
	}
	if *jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}

	fmt.Fprintf(out, "PrivateKey: %s\n", res.PrivateKey)
	fmt.Fprintf(out, "PublicKey:  %s\n", res.PublicKey)
	fmt.Fprintf(out, "UUID:       %s\n", res.UUID)
	fmt.Fprintf(out, "ShortIDs:   %s\n", strings.Join(res.ShortIDs, ", "))
	return nil
}

func runServer(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: trecta-server server init [--mode vps] [--preset all|reality|trojan|ss2022|https-proxy|mixed] [flags]")
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "init":
		return runServerInit(args[1:], os.Stdout, os.Stderr)
	default:
		return fmt.Errorf("unknown server subcommand %q (expected: init)", args[0])
	}
}

type serverYAMLDoc struct {
	Trecta serverTrectaSection `yaml:"trecta"`
	Flecta serverFlectaSection `yaml:"flecta"`
}

type serverTrectaSection struct {
	Version         int                         `yaml:"version"`
	Mode            string                      `yaml:"mode"`
	ControlAPIAddr  string                      `yaml:"control_api_addr"`
	SSRF            serverSSRFSection           `yaml:"ssrf"`
	Listeners       []trectacore.ListenerConfig `yaml:"listeners"`
	Outbounds       []trectacore.OutboundConfig `yaml:"outbounds"`
	DefaultOutbound string                      `yaml:"default_outbound"`
}

type serverSSRFSection struct {
	DenyPrivateNetworks bool `yaml:"deny_private_networks"`
}

type serverFlectaSection struct {
	HTTP serverFlectaHTTP `yaml:"http"`
}

type serverFlectaHTTP struct {
	Addr string `yaml:"addr"`
}

func runServerInit(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("server init", flag.ContinueOnError)
	modeFlag := fs.String("mode", "vps", "server mode (vps)")
	presetFlag := fs.String("preset", "all", "VPS listener preset (all|reality|trojan|ss2022|https-proxy|mixed)")
	hostFlag := fs.String("host", "example.com", "server public IP or domain")
	listenFlag := fs.String("listen", ":443", "primary listener address")
	destFlag := fs.String("dest", "www.microsoft.com:443", "REALITY fallback destination")
	sniFlag := fs.String("sni", "www.microsoft.com", "REALITY server name (SNI)")
	outFlag := fs.String("out", "trecta-server.yaml", "output YAML path (use - for stdout)")
	stdoutFlag := fs.Bool("stdout", false, "write YAML to stdout instead of a file")
	qrFlag := fs.Bool("qr", true, "print Unicode QR code for the primary share URI")
	withMixedFlag := fs.Bool("with-mixed", false, "append a mixed SOCKS5/HTTP listener with a random initial password")
	mixedListenFlag := fs.String("mixed-listen", ":1080", "listen address for --with-mixed listener")
	tlsCertDirFlag := fs.String("tls-cert-dir", "", "directory to generate self-signed cert.pem and key.pem for TLS listeners")
	if err := fs.Parse(args); err != nil {
		return err
	}

	mode := strings.ToLower(strings.TrimSpace(*modeFlag))
	if mode != "vps" {
		return fmt.Errorf("unsupported --mode %q (expected vps)", *modeFlag)
	}

	preset := strings.ToLower(strings.TrimSpace(*presetFlag))
	switch preset {
	case "all", "reality", "trojan", "ss2022", "https-proxy", "mixed":
	default:
		return fmt.Errorf("unsupported --preset %q (expected all, reality, trojan, ss2022, https-proxy, or mixed)", *presetFlag)
	}

	host := strings.TrimSpace(*hostFlag)
	if host == "" {
		host = "example.com"
	}
	listenAddr := strings.TrimSpace(*listenFlag)
	if listenAddr == "" {
		listenAddr = ":443"
	}
	dest := strings.TrimSpace(*destFlag)
	if dest == "" {
		dest = "www.microsoft.com:443"
	}
	sni := strings.TrimSpace(*sniFlag)
	if sni == "" {
		sni = "www.microsoft.com"
	}

	var listeners []trectacore.ListenerConfig
	var shareItems []share.LinkItem

	if preset == "all" || preset == "reality" {
		priv, pub, err := reality.GenerateX25519Keypair()
		if err != nil {
			return err
		}
		uuid, err := generateUUIDv4()
		if err != nil {
			return err
		}
		sid1, err := generateRandomHex(8)
		if err != nil {
			return err
		}
		sid2, err := generateRandomHex(8)
		if err != nil {
			return err
		}
		listeners = append(listeners, trectacore.ListenerConfig{
			Name:   "vless-reality",
			Type:   "vless-reality",
			Listen: listenAddr,
			Reality: &trectacore.RealityConfig{
				PrivateKey:  priv,
				PublicKey:   pub,
				ShortIDs:    []string{sid1, sid2},
				Dest:        dest,
				ServerNames: []string{sni},
				UUIDs:       []string{uuid},
			},
		})
		vlessURI := formatVLESSRealityURI(uuid, host, extractPort(listenAddr, "443"), pub, sid1, sni, "trecta-reality")
		shareItems = append(shareItems, share.LinkItem{Name: "trecta-reality", Kind: "vless-reality", URI: vlessURI})
	}

	if preset == "all" || preset == "trojan" {
		trojanPass, err := generateRandomHex(16)
		if err != nil {
			return err
		}
		trojanListen := listenAddr
		if preset == "all" {
			trojanListen = siblingListenAddr(listenAddr, "8443")
		}
		listeners = append(listeners, trectacore.ListenerConfig{
			Name:     "trojan",
			Type:     "trojan",
			Listen:   trojanListen,
			Password: trojanPass,
			TLS: &trectacore.ListenerTLSConfig{
				Enabled:    true,
				ServerName: host,
			},
		})
		trojanURI := formatTrojanURI(trojanPass, host, extractPort(trojanListen, "8443"), host, "trecta-trojan")
		shareItems = append(shareItems, share.LinkItem{Name: "trecta-trojan", Kind: "trojan", URI: trojanURI})
	}

	if preset == "all" || preset == "ss2022" {
		ssPSK, err := generateBase64Key(32)
		if err != nil {
			return err
		}
		ssListen := listenAddr
		if preset == "all" {
			ssListen = siblingListenAddr(listenAddr, "8388")
		}
		listeners = append(listeners, trectacore.ListenerConfig{
			Name:         "ss2022",
			Type:         "ss2022",
			Listen:       ssListen,
			Method:       "2022-blake3-aes-256-gcm",
			PreSharedKey: ssPSK,
		})
		ssURI := formatSSURI("2022-blake3-aes-256-gcm", ssPSK, host, extractPort(ssListen, "8388"), "trecta-ss2022")
		shareItems = append(shareItems, share.LinkItem{Name: "trecta-ss2022", Kind: "ss2022", URI: ssURI})
	}

	if preset == "https-proxy" {
		listeners = append(listeners, trectacore.ListenerConfig{
			Name:   "https-proxy",
			Type:   "http",
			Listen: listenAddr,
			TLS: &trectacore.ListenerTLSConfig{
				Enabled:    true,
				ServerName: host,
			},
		})
	}

	if preset == "mixed" {
		listeners = append(listeners, trectacore.ListenerConfig{
			Name:   "mixed",
			Type:   "mixed",
			Listen: listenAddr,
		})
	} else if *withMixedFlag {
		mixedListen := strings.TrimSpace(*mixedListenFlag)
		if mixedListen == "" {
			mixedListen = ":1080"
		}
		mixedPass, err := generateRandomHex(16)
		if err != nil {
			return err
		}
		listeners = append(listeners, trectacore.ListenerConfig{
			Name:   "mixed",
			Type:   "mixed",
			Listen: mixedListen,
			Auth: &trectacore.ListenerAuthConfig{
				Required: true,
			},
			Users: []trectacore.ListenerUserConfig{
				{
					ID:       "default",
					Username: "trecta",
					Password: mixedPass,
				},
			},
		})
	}

	if certDir := strings.TrimSpace(*tlsCertDirFlag); certDir != "" {
		certPath, keyPath, err := generateSelfSignedTLSCert(certDir, host)
		if err != nil {
			return err
		}
		for i := range listeners {
			if listeners[i].TLS != nil && listeners[i].TLS.Enabled {
				listeners[i].TLS.CertPath = certPath
				listeners[i].TLS.KeyPath = keyPath
			}
		}
	}

	outbounds := []trectacore.OutboundConfig{
		{Name: "direct", Type: "direct"},
		{Name: "block", Type: "block"},
	}

	cfg := &trectacore.Config{
		Version:        1,
		Mode:           trectacore.ModeRule,
		ControlAPIAddr: "127.0.0.1:9091",
		SSRF: trectacore.SSRFConfig{
			DenyPrivateNetworks: true,
		},
		Listeners:       listeners,
		Outbounds:       outbounds,
		DefaultOutbound: "direct",
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("validate generated server config: %w", err)
	}

	doc := serverYAMLDoc{
		Trecta: serverTrectaSection{
			Version:        cfg.Version,
			Mode:           cfg.Mode,
			ControlAPIAddr: cfg.ControlAPIAddr,
			SSRF: serverSSRFSection{
				DenyPrivateNetworks: cfg.SSRF.DenyPrivateNetworks,
			},
			Listeners:       cfg.Listeners,
			Outbounds:       cfg.Outbounds,
			DefaultOutbound: cfg.DefaultOutbound,
		},
		Flecta: serverFlectaSection{
			HTTP: serverFlectaHTTP{
				Addr: "127.0.0.1:9091",
			},
		},
	}

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return fmt.Errorf("encode server yaml: %w", err)
	}
	if err := enc.Close(); err != nil {
		return err
	}
	yamlBytes := buf.Bytes()

	useStdout := *stdoutFlag || strings.TrimSpace(*outFlag) == "-"
	infoOut := stdout
	if useStdout {
		if _, err := stdout.Write(yamlBytes); err != nil {
			return err
		}
		infoOut = stderr
	} else {
		outPath := strings.TrimSpace(*outFlag)
		if outPath == "" {
			outPath = "trecta-server.yaml"
		}
		if dir := filepath.Dir(outPath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return fmt.Errorf("create output directory: %w", err)
			}
		}
		if err := os.WriteFile(outPath, yamlBytes, 0o600); err != nil {
			return fmt.Errorf("write %s: %w", outPath, err)
		}
		fmt.Fprintf(infoOut, "Wrote %s (mode=%s, preset=%s)\n", outPath, mode, preset)
	}

	if len(shareItems) > 0 {
		fmt.Fprintln(infoOut, "\nShare URIs:")
		for _, item := range shareItems {
			fmt.Fprintf(infoOut, "  %-14s %s\n", item.Name+":", item.URI)
		}
		if *qrFlag {
			qrStr, err := share.RenderQRUnicode(shareItems[0].URI)
			if err == nil && qrStr != "" {
				fmt.Fprintf(infoOut, "\nQR (%s):\n%s", shareItems[0].Name, qrStr)
			}
		}
	}
	return nil
}

func formatVLESSRealityURI(uuid, host, port, pub, sid, sni, name string) string {
	q := url.Values{}
	q.Set("security", "reality")
	q.Set("encryption", "none")
	q.Set("pbk", pub)
	q.Set("sid", sid)
	q.Set("sni", sni)
	q.Set("fp", "chrome")
	q.Set("type", "tcp")
	u := url.URL{
		Scheme:   "vless",
		User:     url.User(uuid),
		Host:     net.JoinHostPort(host, port),
		RawQuery: q.Encode(),
		Fragment: name,
	}
	return u.String()
}

func formatTrojanURI(password, host, port, sni, name string) string {
	q := url.Values{}
	if sni != "" {
		q.Set("sni", sni)
	}
	u := url.URL{
		Scheme:   "trojan",
		User:     url.User(password),
		Host:     net.JoinHostPort(host, port),
		RawQuery: q.Encode(),
		Fragment: name,
	}
	return u.String()
}

func formatSSURI(method, psk, host, port, name string) string {
	userInfo := base64.RawURLEncoding.EncodeToString([]byte(method + ":" + psk))
	u := url.URL{
		Scheme:   "ss",
		User:     url.User(userInfo),
		Host:     net.JoinHostPort(host, port),
		Fragment: name,
	}
	return u.String()
}

func siblingListenAddr(primary, port string) string {
	host, _, err := net.SplitHostPort(primary)
	if err != nil {
		return ":" + port
	}
	if host == "" {
		return ":" + port
	}
	return net.JoinHostPort(host, port)
}

func extractPort(addr, fallback string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return fallback
	}
	return port
}

func generateUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate uuid: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func generateRandomHex(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate random bytes: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func generateBase64Key(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate random key: %w", err)
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

func generateSelfSignedTLSCert(certDir, host string) (certPath, keyPath string, err error) {
	if err := os.MkdirAll(certDir, 0o755); err != nil {
		return "", "", fmt.Errorf("create tls cert dir: %w", err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("generate ecdsa key: %w", err)
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return "", "", fmt.Errorf("generate cert serial: %w", err)
	}

	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(3650 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else if host != "" {
		tmpl.DNSNames = []string{host}
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return "", "", fmt.Errorf("create self-signed cert: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return "", "", fmt.Errorf("marshal ecdsa key: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	certPath = filepath.Join(certDir, "cert.pem")
	keyPath = filepath.Join(certDir, "key.pem")
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		return "", "", fmt.Errorf("write cert.pem: %w", err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o644); err != nil {
		return "", "", fmt.Errorf("write key.pem: %w", err)
	}
	return certPath, keyPath, nil
}

func printUsage() {
	fmt.Print(`trecta-server - slim headless VPS proxy server

Usage:
  trecta-server <command> [flags]

Commands:
  serve       Start headless VPS proxy listeners and admin/health HTTP endpoints
  validate    Validate trecta-server YAML/JSON configuration
  keygen      Generate cryptographic keys and IDs (reality)
  server      Bootstrap VPS server configs and client share URIs (init)
  audit       Query and inspect compressed binary audit logs (query, stats)
  version     Print trecta-server version
  help        Show this help message
`)
}
