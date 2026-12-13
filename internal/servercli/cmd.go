// Package servercli implements the CLI entrypoint for the headless trecta-server binary.
package servercli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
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
	if err := fs.Parse(args); err != nil {
		return serverrt.Options{}, err
	}

	token := strings.TrimSpace(*adminToken)
	if token == "" {
		token = strings.TrimSpace(os.Getenv("TRECTA_ADMIN_TOKEN"))
	}
	certPath := strings.TrimSpace(*adminCert)
	if certPath == "" {
		certPath = strings.TrimSpace(os.Getenv("TRECTA_ADMIN_CERT"))
	}
	keyPath := strings.TrimSpace(*adminKey)
	if keyPath == "" {
		keyPath = strings.TrimSpace(os.Getenv("TRECTA_ADMIN_KEY"))
	}
	clientCAPath := strings.TrimSpace(*adminClientCA)
	if clientCAPath == "" {
		clientCAPath = strings.TrimSpace(os.Getenv("TRECTA_ADMIN_CLIENT_CA"))
	}

	opts := serverrt.Options{
		ConfigPath:        *cfgPath,
		EnvPath:           *envPath,
		ListenAddr:        *listenAddr,
		AdminAddr:         *adminAddr,
		AdminToken:        token,
		AdminCertPath:     certPath,
		AdminKeyPath:      keyPath,
		AdminClientCAPath: clientCAPath,
		AllowLocal:        *allowLocal,
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "listen":
			opts.ListenOverride = true
		case "admin":
			opts.AdminSet = true
		}
	})
	return opts, nil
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

func printUsage() {
	fmt.Print(`trecta-server - slim headless VPS proxy server

Usage:
  trecta-server <command> [flags]

Commands:
  serve       Start headless VPS proxy listeners and admin/health HTTP endpoints
  validate    Validate trecta-server YAML/JSON configuration
  keygen      Generate cryptographic keys and IDs (reality)
  server      Bootstrap VPS server configs and client share URIs (init)
  version     Print trecta-server version
  help        Show this help message
`)
}
