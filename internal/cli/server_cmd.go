package cli

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/baibeicha/trecta/internal/share"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/xtransports/reality"
	"gopkg.in/yaml.v3"
)

type realityKeygenOutput struct {
	PrivateKey string   `json:"private_key"`
	PublicKey  string   `json:"public_key"`
	UUID       string   `json:"uuid"`
	ShortIDs   []string `json:"short_ids"`
}

func runKeygen(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: trecta keygen reality [--short-ids N] [--json]")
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
		return errors.New("usage: trecta server init [--mode vps|egress|hybrid] [flags]")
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
	modeFlag := fs.String("mode", "vps", "server mode (vps|egress|hybrid)")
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
	switch mode {
	case "vps", "egress", "hybrid":
	default:
		return fmt.Errorf("unsupported --mode %q (expected vps, egress, or hybrid)", *modeFlag)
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

	if mode == "vps" || mode == "hybrid" {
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
		trojanPass, err := generateRandomHex(16)
		if err != nil {
			return err
		}
		ssPSK, err := generateBase64Key(32)
		if err != nil {
			return err
		}

		trojanListen := siblingListenAddr(listenAddr, "8443")
		ssListen := siblingListenAddr(listenAddr, "8388")

		listeners = append(listeners,
			trectacore.ListenerConfig{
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
			},
			trectacore.ListenerConfig{
				Name:     "trojan",
				Type:     "trojan",
				Listen:   trojanListen,
				Password: trojanPass,
				TLS: &trectacore.ListenerTLSConfig{
					Enabled:    true,
					ServerName: host,
				},
			},
			trectacore.ListenerConfig{
				Name:         "ss2022",
				Type:         "ss2022",
				Listen:       ssListen,
				Method:       "2022-blake3-aes-256-gcm",
				PreSharedKey: ssPSK,
			},
		)

		vlessURI := formatVLESSRealityURI(uuid, host, extractPort(listenAddr, "443"), pub, sid1, sni, "trecta-reality")
		trojanURI := formatTrojanURI(trojanPass, host, extractPort(trojanListen, "8443"), host, "trecta-trojan")
		ssURI := formatSSURI("2022-blake3-aes-256-gcm", ssPSK, host, extractPort(ssListen, "8388"), "trecta-ss2022")

		shareItems = append(shareItems,
			share.LinkItem{Name: "trecta-reality", Kind: "vless-reality", URI: vlessURI},
			share.LinkItem{Name: "trecta-trojan", Kind: "trojan", URI: trojanURI},
			share.LinkItem{Name: "trecta-ss2022", Kind: "ss2022", URI: ssURI},
		)
	}

	if mode == "egress" || mode == "hybrid" {
		egressListen := listenAddr
		if mode == "hybrid" {
			egressListen = siblingListenAddr(listenAddr, "8081")
		}
		listeners = append(listeners, trectacore.ListenerConfig{
			Name:   "reverse-egress",
			Type:   "reverse-egress",
			Listen: egressListen,
			Services: []trectacore.EgressServiceConfig{
				{
					Name:          "openai-proxy",
					PathPrefix:    "/v1/openai",
					TargetBaseURL: "https://api.openai.com",
					InjectHeaders: map[string]string{
						"Authorization": "Bearer vault://secret/data/openai#api_key",
					},
					StripHeaders: []string{"Authorization", "X-Api-Key"},
				},
			},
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
		fmt.Fprintf(infoOut, "Wrote %s (mode=%s)\n", outPath, mode)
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

func resolveAdminAddrAndTLS(flags daemonFlags, cfg *trectacore.Config, resolvedPath string, hasConfig bool) (string, bool) {
	var flectaAddr string
	var tlsEnabled bool

	if hasConfig && strings.TrimSpace(resolvedPath) != "" {
		if raw, err := os.ReadFile(resolvedPath); err == nil {
			var doc struct {
				Flecta struct {
					HTTP struct {
						Addr    string `yaml:"addr"`
						TLS     any    `yaml:"tls"`
						TLSCert string `yaml:"tls_cert"`
						TLSKey  string `yaml:"tls_key"`
					} `yaml:"http"`
				} `yaml:"flecta"`
			}
			if yaml.Unmarshal(raw, &doc) == nil {
				flectaAddr = strings.TrimSpace(doc.Flecta.HTTP.Addr)
				if strings.TrimSpace(doc.Flecta.HTTP.TLSCert) != "" && strings.TrimSpace(doc.Flecta.HTTP.TLSKey) != "" {
					tlsEnabled = true
				}
				switch v := doc.Flecta.HTTP.TLS.(type) {
				case bool:
					if v {
						tlsEnabled = true
					}
				case map[string]any:
					if en, ok := v["enabled"].(bool); ok && en {
						tlsEnabled = true
					}
				}
			}
		}
	}

	addr := ""
	switch {
	case flags.adminSet:
		addr = strings.TrimSpace(flags.adminAddr)
	case flectaAddr != "":
		addr = flectaAddr
	case cfg != nil && strings.TrimSpace(cfg.ControlAPIAddr) != "":
		addr = strings.TrimSpace(cfg.ControlAPIAddr)
	default:
		addr = strings.TrimSpace(flags.adminAddr)
	}
	if addr == "" {
		addr = "127.0.0.1:9091"
	}
	return addr, tlsEnabled
}

func isLoopbackListenAddr(addr string) bool {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return true
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.Trim(host, "[]")
	if host == "" || host == "0.0.0.0" || host == "::" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.IsLoopback()
	}
	return false
}
