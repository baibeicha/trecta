// Package share generates PAC scripts, shareable proxy URIs, and Unicode QR codes
// for distributing trecta listeners and outbounds to other devices.
package share

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/baibeicha/trectacore"
	qrcode "github.com/skip2/go-qrcode"
)

// LinkItem describes a shareable endpoint or outbound URI.
type LinkItem struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Scope string `json:"scope,omitempty"` // "listener" or "outbound"
	URI   string `json:"uri"`
}

// Bundle aggregates PAC script, PAC URL, full config URI, and shareable links.
type Bundle struct {
	Host         string     `json:"host"`
	ProxyAddr    string     `json:"proxy_addr"`
	PACURL       string     `json:"pac_url,omitempty"`
	PACScript    string     `json:"pac_script"`
	ConfigURI    string     `json:"config_uri,omitempty"`
	LoopbackOnly bool       `json:"loopback_only,omitempty"`
	Links        []LinkItem `json:"links"`
}

// BuildBundle constructs a complete sharing bundle for cfg, adminAddr, and external host
// with secrets redacted.
func BuildBundle(cfg *trectacore.Config, adminAddr, host string) Bundle {
	return BuildBundleWithOptions(cfg, adminAddr, host, false)
}

// BuildBundleWithOptions constructs a sharing bundle for cfg, adminAddr, and external host,
// optionally embedding credentials in ConfigURI when includeSecrets is true.
func BuildBundleWithOptions(cfg *trectacore.Config, adminAddr, host string, includeSecrets bool) Bundle {
	if cfg == nil {
		cfg = trectacore.DefaultConfig()
	}
	explicitHost := strings.TrimSpace(host)
	resolvedHost := explicitHost
	if resolvedHost == "" {
		resolvedHost = detectLANHost()
	}

	loopbackOnly := explicitHost == "" && allListenersLoopback(cfg)
	proxyHost := resolvedHost
	if loopbackOnly {
		proxyHost = "127.0.0.1"
	}

	proxyAddr := primaryListenerForHost(cfg, proxyHost)
	pacURL := ""
	if adminAddr != "" {
		_, port, err := net.SplitHostPort(adminAddr)
		if err == nil && port != "" {
			pacHost := resolvedHost
			if loopbackOnly {
				pacHost = "127.0.0.1"
			}
			pacURL = fmt.Sprintf("http://%s:%s/proxy.pac", formatHostForURL(pacHost), port)
		}
	}

	cfgURI, _ := ExportConfigURI(cfg, includeSecrets)

	return Bundle{
		Host:         proxyHost,
		ProxyAddr:    proxyAddr,
		PACURL:       pacURL,
		PACScript:    GeneratePAC(proxyAddr, cfg),
		ConfigURI:    cfgURI,
		LoopbackOnly: loopbackOnly,
		Links:        exportLinksWithMode(cfg, explicitHost, resolvedHost),
	}
}

// GeneratePAC builds a standard FindProxyForURL script for proxyAddr and cfg routes.
func GeneratePAC(proxyAddr string, cfg *trectacore.Config) string {
	if strings.TrimSpace(proxyAddr) == "" {
		proxyAddr = "127.0.0.1:8080"
	}
	var b strings.Builder
	b.WriteString("function FindProxyForURL(url, host) {\n")
	b.WriteString("  if (isPlainHostName(host) || shExpMatch(host, \"*.local\") ||\n")
	b.WriteString("      isInNet(host, \"127.0.0.0\", \"255.0.0.0\") ||\n")
	b.WriteString("      isInNet(host, \"10.0.0.0\", \"255.0.0.0\") ||\n")
	b.WriteString("      isInNet(host, \"172.16.0.0\", \"255.240.0.0\") ||\n")
	b.WriteString("      isInNet(host, \"192.168.0.0\", \"255.255.0.0\")) {\n")
	b.WriteString("    return \"DIRECT\";\n")
	b.WriteString("  }\n")

	if cfg != nil {
		for _, r := range cfg.Routes {
			if !strings.EqualFold(r.Outbound, "direct") {
				continue
			}
			for _, dom := range r.Match.ExactDomains {
				if dom != "" {
					fmt.Fprintf(&b, "  if (dnsDomainIs(host, %q)) return \"DIRECT\";\n", dom)
				}
			}
			for _, suf := range r.Match.DomainSuffix {
				if suf != "" {
					fmt.Fprintf(&b, "  if (shExpMatch(host, %q)) return \"DIRECT\";\n", "*"+suf)
				}
			}
		}
	}

	fmt.Fprintf(&b, "  return \"PROXY %s; SOCKS5 %s; DIRECT\";\n", proxyAddr, proxyAddr)
	b.WriteString("}\n")
	return b.String()
}

// ExportLinks builds deduplicated shareable URIs for configured listeners and outbounds.
func ExportLinks(cfg *trectacore.Config, host string) []LinkItem {
	explicit := strings.TrimSpace(host)
	resolved := explicit
	if resolved == "" {
		resolved = "127.0.0.1"
	}
	return exportLinksWithMode(cfg, explicit, resolved)
}

func exportLinksWithMode(cfg *trectacore.Config, explicitHost, lanHost string) []LinkItem {
	if cfg == nil {
		return nil
	}
	var items []LinkItem
	seen := make(map[string]struct{})
	appendUnique := func(it LinkItem) {
		key := it.Scope + "|" + it.Kind + "|" + it.URI
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		items = append(items, it)
	}

	for _, ln := range cfg.Listeners {
		bindHost, port, err := net.SplitHostPort(ln.Listen)
		if err != nil || port == "" {
			continue
		}
		useHost := explicitHost
		if useHost == "" {
			if isWildcardHost(bindHost) {
				useHost = lanHost
			} else {
				useHost = bindHost
			}
		}
		hp := net.JoinHostPort(useHost, port)
		name := ln.Name
		if name == "" {
			name = "listener"
		}
		typ := strings.ToLower(strings.TrimSpace(ln.Type))
		if typ == "" || typ == "mixed" {
			appendUnique(LinkItem{Name: name + " (HTTP)", Kind: "http", Scope: "listener", URI: "http://" + hp})
			appendUnique(LinkItem{Name: name + " (SOCKS5)", Kind: "socks5", Scope: "listener", URI: "socks5://" + hp})
		} else {
			appendUnique(LinkItem{Name: name, Kind: typ, Scope: "listener", URI: typ + "://" + hp})
		}
	}

	for _, ob := range cfg.Outbounds {
		if uri := outboundToURI(ob); uri != "" {
			appendUnique(LinkItem{
				Name:  ob.Name,
				Kind:  strings.ToLower(ob.Type),
				Scope: "outbound",
				URI:   uri,
			})
		}
	}
	return items
}

func isWildcardHost(h string) bool {
	h = strings.TrimSpace(h)
	return h == "" || h == "0.0.0.0" || h == "::"
}

func allListenersLoopback(cfg *trectacore.Config) bool {
	if cfg == nil || len(cfg.Listeners) == 0 {
		return true
	}
	for _, ln := range cfg.Listeners {
		h, _, err := net.SplitHostPort(ln.Listen)
		if err != nil {
			continue
		}
		if isWildcardHost(h) {
			return false
		}
		ip := net.ParseIP(h)
		if ip != nil && !ip.IsLoopback() {
			return false
		}
		if ip == nil && !strings.EqualFold(h, "localhost") {
			return false
		}
	}
	return true
}

func outboundToURI(ob trectacore.OutboundConfig) string {
	typ := strings.ToLower(strings.TrimSpace(ob.Type))
	switch typ {
	case "http", "https", "socks5":
		if ob.Addr == "" {
			return ""
		}
		if strings.Contains(ob.Addr, "://") {
			return ob.Addr
		}
		return fmt.Sprintf("%s://%s", typ, ob.Addr)
	case "trojan":
		if ob.Addr == "" {
			return ""
		}
		q := url.Values{}
		if ob.ServerName != "" {
			q.Set("sni", ob.ServerName)
		}
		if ob.Transport != "" {
			q.Set("type", ob.Transport)
		}
		if ob.Path != "" {
			q.Set("path", ob.Path)
		}
		u := url.URL{
			Scheme:   "trojan",
			User:     url.User(ob.Password),
			Host:     ob.Addr,
			RawQuery: q.Encode(),
			Fragment: ob.Name,
		}
		return u.String()
	case "vless", "vless-reality", "reality":
		if ob.Addr == "" || ob.UUID == "" {
			return ""
		}
		q := url.Values{}
		q.Set("encryption", "none")
		if ob.Transport != "" {
			q.Set("type", ob.Transport)
		}
		if ob.ServerName != "" {
			q.Set("sni", ob.ServerName)
		}
		if ob.PublicKey != "" {
			q.Set("security", "reality")
			q.Set("pbk", ob.PublicKey)
			if ob.ShortID != "" {
				q.Set("sid", ob.ShortID)
			}
		} else if ob.TLS {
			q.Set("security", "tls")
		}
		if ob.Fingerprint != "" {
			q.Set("fp", ob.Fingerprint)
		}
		if ob.Flow != "" {
			q.Set("flow", ob.Flow)
		}
		if ob.Path != "" {
			q.Set("path", ob.Path)
		}
		u := url.URL{
			Scheme:   "vless",
			User:     url.User(ob.UUID),
			Host:     ob.Addr,
			RawQuery: q.Encode(),
			Fragment: ob.Name,
		}
		return u.String()
	case "shadowsocks", "ss", "ss2022":
		if ob.Addr == "" || ob.Method == "" {
			return ""
		}
		userInfo := base64.RawURLEncoding.EncodeToString([]byte(ob.Method + ":" + ob.Password))
		u := url.URL{
			Scheme:   "ss",
			Host:     ob.Addr,
			User:     url.User(userInfo),
			Fragment: ob.Name,
		}
		return u.String()
	case "ssh":
		if ob.Addr == "" {
			return ""
		}
		if ob.Username != "" {
			return fmt.Sprintf("ssh://%s@%s", url.PathEscape(ob.Username), ob.Addr)
		}
		return "ssh://" + ob.Addr
	case "wireguard", "wg":
		ep := ob.Endpoint
		if ep == "" {
			ep = ob.Addr
		}
		if ep == "" {
			return ""
		}
		q := url.Values{}
		if ob.PublicKey != "" {
			q.Set("publickey", ob.PublicKey)
		}
		if len(ob.LocalIPs) > 0 {
			q.Set("address", strings.Join(ob.LocalIPs, ","))
		}
		if ob.MTU > 0 {
			q.Set("mtu", fmt.Sprintf("%d", ob.MTU))
		}
		u := url.URL{
			Scheme:   "wg",
			Host:     ep,
			RawQuery: q.Encode(),
			Fragment: ob.Name,
		}
		return u.String()
	case "masque":
		if ob.Addr == "" {
			return ""
		}
		return "masque://" + ob.Addr
	default:
		return ""
	}
}

// RenderQRUnicode encodes data into a compact UTF-8 half-block QR string suitable
// for terminals and GoatUI modals.
func RenderQRUnicode(data string) (string, error) {
	qr, err := qrcode.New(data, qrcode.Low)
	if err != nil {
		return "", err
	}
	qr.DisableBorder = true
	bm := qr.Bitmap()
	if len(bm) == 0 {
		return "", nil
	}

	var b strings.Builder
	for y := 0; y < len(bm); y += 2 {
		top := bm[y]
		var bot []bool
		if y+1 < len(bm) {
			bot = bm[y+1]
		}
		for x := 0; x < len(top); x++ {
			t := top[x]
			bt := false
			if bot != nil && x < len(bot) {
				bt = bot[x]
			}
			switch {
			case t && bt:
				b.WriteRune('█')
			case t && !bt:
				b.WriteRune('▀')
			case !t && bt:
				b.WriteRune('▄')
			default:
				b.WriteRune(' ')
			}
		}
		b.WriteByte('\n')
	}
	return b.String(), nil
}

// RenderQRGrid formats items into a side-by-side multi-column table of QR codes.
func RenderQRGrid(items []LinkItem, cols int) string {
	if len(items) == 0 {
		return ""
	}
	if cols <= 0 {
		cols = 2
	}
	if cols > len(items) {
		cols = len(items)
	}

	type cell struct {
		header string
		uri    string
		lines  []string
		width  int
	}
	cells := make([]cell, 0, len(items))
	for _, it := range items {
		hdr := fmt.Sprintf("[%s] %s", it.Kind, it.Name)
		art, err := RenderQRUnicode(it.URI)
		var lines []string
		if err != nil {
			lines = []string{"(qr error: " + err.Error() + ")"}
		} else {
			lines = strings.Split(strings.TrimRight(art, "\n"), "\n")
		}
		w := max(utf8.RuneCountInString(hdr), utf8.RuneCountInString(it.URI))
		for _, ln := range lines {
			if rw := utf8.RuneCountInString(ln); rw > w {
				w = rw
			}
		}
		if w > 54 {
			w = 54
		}
		cells = append(cells, cell{header: hdr, uri: it.URI, lines: lines, width: w})
	}

	var out strings.Builder
	for start := 0; start < len(cells); start += cols {
		end := start + cols
		if end > len(cells) {
			end = len(cells)
		}
		row := cells[start:end]

		colW := make([]int, len(row))
		maxQR := 0
		for i, c := range row {
			colW[i] = c.width + 2
			if len(c.lines) > maxQR {
				maxQR = len(c.lines)
			}
		}

		// Header row
		for i, c := range row {
			out.WriteString(padRightRunes(c.header, colW[i]))
		}
		out.WriteByte('\n')
		// URI row
		for i, c := range row {
			out.WriteString(padRightRunes(truncateRunes(c.uri, colW[i]-1), colW[i]))
		}
		out.WriteByte('\n')
		// QR rows
		for r := 0; r < maxQR; r++ {
			for i, c := range row {
				ln := ""
				if r < len(c.lines) {
					ln = c.lines[r]
				}
				out.WriteString(padRightRunes(ln, colW[i]))
			}
			out.WriteByte('\n')
		}
		if end < len(cells) {
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func padRightRunes(s string, width int) string {
	n := utf8.RuneCountInString(s)
	if n >= width {
		return s
	}
	return s + strings.Repeat(" ", width-n)
}

func truncateRunes(s string, maxLen int) string {
	if maxLen <= 0 || utf8.RuneCountInString(s) <= maxLen {
		return s
	}
	r := []rune(s)
	if maxLen <= 3 {
		return string(r[:maxLen])
	}
	return string(r[:maxLen-3]) + "..."
}

// ConfigPayload is the portable routing/proxy configuration embedded in trecta config URIs.
type ConfigPayload struct {
	Version         int                         `json:"v"`
	DefaultOutbound string                      `json:"default_outbound,omitempty"`
	SSRF            trectacore.SSRFConfig       `json:"ssrf,omitempty"`
	DNS             trectacore.DNSConfig        `json:"dns,omitempty"`
	Outbounds       []trectacore.OutboundConfig `json:"outbounds,omitempty"`
	Routes          []trectacore.RouteConfig    `json:"routes,omitempty"`
	Subjects        []trectacore.SubjectConfig  `json:"subjects,omitempty"`
}

type compactSSRF struct {
	Deny  *bool    `json:"p,omitempty"`
	Allow []string `json:"a,omitempty"`
	Block []string `json:"b,omitempty"`
}

type compactPool struct {
	S string        `json:"s,omitempty"`
	T time.Duration `json:"t,omitempty"`
	C time.Duration `json:"c,omitempty"`
	F int           `json:"f,omitempty"`
	M []string      `json:"m,omitempty"`
}

type compactDNS struct {
	U []string                   `json:"u,omitempty"`
	R []trectacore.DNSRuleConfig `json:"r,omitempty"`
	A time.Duration              `json:"a,omitempty"`
	B time.Duration              `json:"b,omitempty"`
	T time.Duration              `json:"t,omitempty"`
	G bool                       `json:"g,omitempty"`
}

type compactOutbound struct {
	N  string       `json:"n"`
	T  string       `json:"t"`
	A  string       `json:"a,omitempty"`
	U  string       `json:"u,omitempty"`
	P  string       `json:"p,omitempty"`
	B  string       `json:"b,omitempty"`
	PP string       `json:"j,omitempty"`
	PK string       `json:"y,omitempty"`
	L  string       `json:"l,omitempty"`
	S  string       `json:"s,omitempty"`
	K  bool         `json:"k,omitempty"`
	X  bool         `json:"x,omitempty"`
	R  string       `json:"r,omitempty"`
	H  string       `json:"h,omitempty"`
	M  string       `json:"m,omitempty"`
	I  string       `json:"i,omitempty"`
	F  string       `json:"f,omitempty"`
	W  string       `json:"w,omitempty"`
	Q  string       `json:"q,omitempty"`
	V  string       `json:"v,omitempty"`
	E  string       `json:"e,omitempty"`
	G  []string     `json:"g,omitempty"`
	D  []string     `json:"d,omitempty"`
	Z  int          `json:"z,omitempty"`
	C  []string     `json:"c,omitempty"`
	O  *compactPool `json:"o,omitempty"`
}

type compactRoute struct {
	O string               `json:"o"`
	X string               `json:"x,omitempty"`
	M trectacore.MatchRule `json:"m"`
}

type compactConfig struct {
	V int                        `json:"v"`
	D string                     `json:"d,omitempty"`
	S *compactSSRF               `json:"s,omitempty"`
	N *compactDNS                `json:"n,omitempty"`
	O []compactOutbound          `json:"o,omitempty"`
	R []compactRoute             `json:"r,omitempty"`
	U []trectacore.SubjectConfig `json:"u,omitempty"`
}

var base32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

// ExportConfigURI encodes cfg's routing, non-default DNS/SSRF, and outbounds into a
// QR-Alphanumeric-friendly TRECTA://C1/<base32(flate(json))> URI.
func ExportConfigURI(cfg *trectacore.Config, includeSecrets bool) (string, error) {
	if cfg == nil {
		return "", errors.New("share: nil config")
	}
	def := trectacore.DefaultConfig()
	cc := compactConfig{V: 2}
	if cfg.DefaultOutbound != "" && cfg.DefaultOutbound != def.DefaultOutbound {
		cc.D = cfg.DefaultOutbound
	}
	if cfg.SSRF.DenyPrivateNetworks != def.SSRF.DenyPrivateNetworks ||
		len(cfg.SSRF.AllowCIDRs) > 0 || len(cfg.SSRF.DenyCIDRs) > 0 {
		deny := cfg.SSRF.DenyPrivateNetworks
		cc.S = &compactSSRF{
			Deny:  &deny,
			Allow: cfg.SSRF.AllowCIDRs,
			Block: cfg.SSRF.DenyCIDRs,
		}
	}
	if len(cfg.DNS.DefaultUpstreams) > 0 || len(cfg.DNS.Rules) > 0 ||
		cfg.DNS.MinTTL != 0 || cfg.DNS.MaxTTL != 0 || cfg.DNS.QueryTimeout != 0 || cfg.DNS.DoHUseGET {
		cc.N = &compactDNS{
			U: cfg.DNS.DefaultUpstreams,
			R: cfg.DNS.Rules,
			A: cfg.DNS.MinTTL,
			B: cfg.DNS.MaxTTL,
			T: cfg.DNS.QueryTimeout,
			G: cfg.DNS.DoHUseGET,
		}
	}
	for _, ob := range cfg.Outbounds {
		if ob.Name == "direct" && ob.Type == "direct" && ob.LocalAddr == "" {
			continue
		}
		var cp *compactPool
		if ob.Pool != nil {
			cp = &compactPool{
				S: ob.Pool.Strategy,
				T: ob.Pool.StickyTTL,
				C: ob.Pool.Cooldown,
				F: ob.Pool.FailThreshold,
				M: ob.Pool.Members,
			}
		}
		co := compactOutbound{
			N: ob.Name,
			T: ob.Type,
			A: ob.Addr,
			U: ob.Username,
			L: ob.LocalAddr,
			S: ob.ServerName,
			K: ob.TLS,
			X: ob.InsecureSkipVerify,
			R: ob.Transport,
			H: ob.Path,
			M: ob.Method,
			I: ob.UUID,
			F: ob.Flow,
			W: ob.Fingerprint,
			Q: ob.PublicKey,
			E: ob.Endpoint,
			G: ob.LocalIPs,
			D: ob.DNSServers,
			Z: ob.MTU,
			C: ob.Chain,
			O: cp,
		}
		if includeSecrets {
			co.P = ob.Password
			co.B = ob.Bearer
			co.V = ob.PrivateKey
			co.PP = ob.Passphrase
			co.PK = ob.PreSharedKey
		}
		cc.O = append(cc.O, co)
	}
	for _, r := range cfg.Routes {
		cc.R = append(cc.R, compactRoute{O: r.Outbound, X: r.Next, M: r.Match})
	}
	cc.U = cfg.Subjects

	rawJSON, err := json.Marshal(cc)
	if err != nil {
		return "", err
	}
	var compressed bytes.Buffer
	fw, err := flate.NewWriter(&compressed, flate.BestCompression)
	if err != nil {
		return "", err
	}
	if _, err := fw.Write(rawJSON); err != nil {
		_ = fw.Close()
		return "", err
	}
	if err := fw.Close(); err != nil {
		return "", err
	}
	// All uppercase characters (TRECTA://C1/ + Base32) trigger QR Alphanumeric mode (~18% smaller QR).
	return "TRECTA://C1/" + base32NoPad.EncodeToString(compressed.Bytes()), nil
}

// ImportConfigURI decodes TRECTA://C1/<base32> (v2) or trecta://config?v=1&data=<b64> (v1).
func ImportConfigURI(rawURI string) (*trectacore.Config, error) {
	u, err := url.Parse(strings.TrimSpace(rawURI))
	if err != nil {
		return nil, fmt.Errorf("share: parse config uri: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "trecta") {
		return nil, fmt.Errorf("share: unsupported config uri scheme %q", u.Scheme)
	}

	if strings.EqualFold(u.Host, "c1") {
		rawData := strings.TrimPrefix(u.Path, "/")
		if rawData == "" {
			return nil, errors.New("share: empty c1 config payload")
		}
		compressed, err := base32NoPad.DecodeString(strings.ToUpper(rawData))
		if err != nil {
			return nil, fmt.Errorf("share: decode c1 config data: %w", err)
		}
		fr := flate.NewReader(bytes.NewReader(compressed))
		defer fr.Close()
		rawJSON, err := io.ReadAll(io.LimitReader(fr, 4*1024*1024))
		if err != nil {
			return nil, fmt.Errorf("share: inflate config json: %w", err)
		}
		var cc compactConfig
		if err := json.Unmarshal(rawJSON, &cc); err != nil {
			return nil, fmt.Errorf("share: unmarshal c1 config json: %w", err)
		}
		cfg := trectacore.DefaultConfig()
		if cc.D != "" {
			cfg.DefaultOutbound = cc.D
		}
		if cc.S != nil {
			if cc.S.Deny != nil {
				cfg.SSRF.DenyPrivateNetworks = *cc.S.Deny
			}
			cfg.SSRF.AllowCIDRs = cc.S.Allow
			cfg.SSRF.DenyCIDRs = cc.S.Block
		}
		if cc.N != nil {
			cfg.DNS = trectacore.DNSConfig{
				DefaultUpstreams: cc.N.U,
				Rules:            cc.N.R,
				MinTTL:           cc.N.A,
				MaxTTL:           cc.N.B,
				QueryTimeout:     cc.N.T,
				DoHUseGET:        cc.N.G,
			}
		}
		for _, co := range cc.O {
			var pool *trectacore.PoolConfig
			if co.O != nil {
				pool = &trectacore.PoolConfig{
					Strategy:      co.O.S,
					StickyTTL:     co.O.T,
					Cooldown:      co.O.C,
					FailThreshold: co.O.F,
					Members:       co.O.M,
				}
			}
			cfg.Outbounds = append(cfg.Outbounds, trectacore.OutboundConfig{
				Name:               co.N,
				Type:               co.T,
				Addr:               co.A,
				Username:           co.U,
				Password:           co.P,
				Bearer:             co.B,
				Passphrase:         co.PP,
				PreSharedKey:       co.PK,
				LocalAddr:          co.L,
				ServerName:         co.S,
				TLS:                co.K,
				InsecureSkipVerify: co.X,
				Transport:          co.R,
				Path:               co.H,
				Method:             co.M,
				UUID:               co.I,
				Flow:               co.F,
				Fingerprint:        co.W,
				PublicKey:          co.Q,
				PrivateKey:         co.V,
				Endpoint:           co.E,
				LocalIPs:           co.G,
				DNSServers:         co.D,
				MTU:                co.Z,
				Chain:              co.C,
				Pool:               pool,
			})
		}
		for _, cr := range cc.R {
			cfg.Routes = append(cfg.Routes, trectacore.RouteConfig{Outbound: cr.O, Next: cr.X, Match: cr.M})
		}
		cfg.Subjects = cc.U
		return cfg, nil
	}

	if !strings.EqualFold(u.Host, "config") {
		return nil, fmt.Errorf("share: unsupported config uri host %q", u.Host)
	}
	dataParam := u.Query().Get("data")
	if dataParam == "" {
		return nil, errors.New("share: missing data parameter in config uri")
	}
	compressed, err := base64.RawURLEncoding.DecodeString(dataParam)
	if err != nil {
		return nil, fmt.Errorf("share: decode config data: %w", err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, fmt.Errorf("share: gunzip config data: %w", err)
	}
	defer zr.Close()
	rawJSON, err := io.ReadAll(io.LimitReader(zr, 4*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("share: read config json: %w", err)
	}
	var payload ConfigPayload
	if err := json.Unmarshal(rawJSON, &payload); err != nil {
		return nil, fmt.Errorf("share: unmarshal config json: %w", err)
	}
	cfg := trectacore.DefaultConfig()
	if payload.DefaultOutbound != "" {
		cfg.DefaultOutbound = payload.DefaultOutbound
	}
	cfg.SSRF = payload.SSRF
	if len(payload.DNS.DefaultUpstreams) > 0 || len(payload.DNS.Rules) > 0 {
		cfg.DNS = payload.DNS
	}
	if len(payload.Outbounds) > 0 {
		cfg.Outbounds = payload.Outbounds
	}
	cfg.Routes = payload.Routes
	cfg.Subjects = payload.Subjects
	return cfg, nil
}

func primaryListenerForHost(cfg *trectacore.Config, host string) string {
	for _, ln := range cfg.Listeners {
		if _, port, err := net.SplitHostPort(ln.Listen); err == nil && port != "" {
			return net.JoinHostPort(host, port)
		}
	}
	return net.JoinHostPort(host, "8080")
}

func formatHostForURL(host string) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		return "[" + host + "]"
	}
	return host
}

func detectLANHost() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "127.0.0.1"
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipNet.IP.To4()
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			// Skip Fake-IP 198.18.0.0/15
			if ip[0] == 198 && (ip[1] == 18 || ip[1] == 19) {
				continue
			}
			return ip.String()
		}
	}
	return "127.0.0.1"
}
