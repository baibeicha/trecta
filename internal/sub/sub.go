// Package sub fetches, parses, and merges proxy subscription feeds in
// TRECTA config URI, YAML/JSON config, and raw/Base64 proxy URI list formats.
package sub

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/baibeicha/trecta/internal/share"
	"github.com/baibeicha/trectacore"
	"gopkg.in/yaml.v3"
)

const (
	maxSubscriptionBytes = 4 << 20 // 4 MiB
	defaultFetchTimeout  = 30 * time.Second
)

// Status describes the runtime state and node inventory of a subscription feed.
type Status struct {
	Name           string        `json:"name"`
	URL            string        `json:"url"`
	Enabled        bool          `json:"enabled"`
	UpdateInterval time.Duration `json:"update_interval,omitempty"`
	TagPrefix      string        `json:"tag_prefix,omitempty"`
	LastUpdated    time.Time     `json:"last_updated,omitempty"`
	LastError      string        `json:"last_error,omitempty"`
	NodeCount      int           `json:"node_count"`
	Nodes          []string      `json:"nodes,omitempty"`
}

// Parsed holds the outbounds, routes, and optional network settings extracted
// from a subscription payload.
type Parsed struct {
	Outbounds       []trectacore.OutboundConfig
	Routes          []trectacore.RouteConfig
	DefaultOutbound string
	SSRF            *trectacore.SSRFConfig
	DNS             *trectacore.DNSConfig
}

// DefaultTagPrefix returns the deterministic outbound name prefix for subName.
func DefaultTagPrefix(subName string) string {
	name := strings.TrimSpace(subName)
	if name == "" {
		return "sub:default:"
	}
	return "sub:" + name + ":"
}

// FetchURL downloads a subscription or config payload from an HTTP/HTTPS URL
// (up to 4 MiB), automatically normalizing common viewer links (Google Drive,
// Google Docs, GitHub/GitLab blob, Pastebin) to direct raw endpoints.
// When client is nil, a direct http.Client without proxy environment lookup is used
// and idle connections are closed before returning.
func FetchURL(ctx context.Context, client *http.Client, rawURL string, insecure bool) ([]byte, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, errors.New("sub: empty subscription url")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("sub: invalid subscription url %q: %w", rawURL, err)
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return nil, fmt.Errorf("sub: unsupported url scheme %q", u.Scheme)
	}
	if strings.TrimSpace(u.Host) == "" {
		return nil, fmt.Errorf("sub: missing host in url %q", rawURL)
	}

	normalized, nerr := NormalizeShareURL(trimmed)
	if nerr != nil {
		return nil, fmt.Errorf("sub: %w", nerr)
	}

	if ctx == nil {
		ctx = context.Background()
	}

	var ownTransport *http.Transport
	useClient := client
	if useClient == nil {
		ownTransport = newDirectHTTPTransport(insecure)
		jar, _ := cookiejar.New(nil)
		useClient = &http.Client{
			Timeout:   defaultFetchTimeout,
			Transport: ownTransport,
			Jar:       jar,
		}
	} else if insecure && useClient.Transport == nil {
		ownTransport = newDirectHTTPTransport(true)
		copied := *useClient
		copied.Transport = ownTransport
		useClient = &copied
	}
	if ownTransport != nil {
		defer ownTransport.CloseIdleConnections()
	}

	body, finalURL, ct, err := doFetchOnce(ctx, useClient, normalized)
	if err != nil {
		return nil, err
	}

	if (isGoogleDriveHost(normalized) || isGoogleDriveHost(finalURL)) && looksLikeHTML(ct, body) {
		if isGoogleLoginPage(finalURL, body) {
			return nil, fmt.Errorf("sub: %q requires Google authentication (set sharing to \"Anyone with the link\")", rawURL)
		}
		if confirmURL, ok := extractGoogleDriveConfirmURL(finalURL, body); ok {
			body, finalURL, ct, err = doFetchOnce(ctx, useClient, confirmURL)
			if err != nil {
				return nil, err
			}
		}
	}

	if looksLikeHTML(ct, body) {
		if isGoogleLoginPage(finalURL, body) {
			return nil, fmt.Errorf("sub: %q requires authentication (returned login page)", rawURL)
		}
		return nil, fmt.Errorf("sub: %q returned HTML instead of raw config/list (ensure URL points to a shared raw file)", rawURL)
	}

	return body, nil
}

func doFetchOnce(ctx context.Context, cli *http.Client, targetURL string) (body []byte, finalURL string, contentType string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, "", "", fmt.Errorf("sub: build request: %w", err)
	}
	req.Header.Set("Accept", "text/plain, application/yaml, application/x-yaml, application/json, */*")
	req.Header.Set("User-Agent", "trecta/1.0")

	resp, err := cli.Do(req)
	if err != nil {
		return nil, "", "", fmt.Errorf("sub: fetch %q: %w", targetURL, err)
	}
	defer resp.Body.Close()

	body, err = io.ReadAll(io.LimitReader(resp.Body, maxSubscriptionBytes+1))
	if err != nil {
		return nil, "", "", fmt.Errorf("sub: read response from %q: %w", targetURL, err)
	}
	if len(body) > maxSubscriptionBytes {
		return nil, "", "", fmt.Errorf("sub: response from %q exceeds %d bytes limit", targetURL, maxSubscriptionBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > 160 {
			snippet = snippet[:160] + "..."
		}
		if snippet != "" {
			return nil, "", "", fmt.Errorf("sub: http %d from %q: %s", resp.StatusCode, targetURL, snippet)
		}
		return nil, "", "", fmt.Errorf("sub: http %d from %q", resp.StatusCode, targetURL)
	}
	finalURL = targetURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	return body, finalURL, resp.Header.Get("Content-Type"), nil
}

func newDirectHTTPTransport(insecure bool) *http.Transport {
	tr := &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
	}
	if insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	return tr
}

// Parse auto-detects the subscription format (TRECTA config URI, JSON/YAML trecta
// config, or raw/Base64 proxy URI list) and returns parsed outbounds and optional
// routing/DNS/SSRF settings with optional tagPrefix applied.
func Parse(raw []byte, tagPrefix string) (*Parsed, error) {
	cleaned := bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	trimmed := strings.TrimSpace(string(cleaned))
	if trimmed == "" {
		return nil, errors.New("sub: empty subscription payload")
	}
	return parsePayload(trimmed, tagPrefix, true)
}

func parsePayload(trimmed, tagPrefix string, allowBase64 bool) (*Parsed, error) {
	if isTrectaConfigURI(trimmed) {
		return parseTrectaConfigURI(trimmed, tagPrefix)
	}
	if strings.HasPrefix(trimmed, "{") || hasTopLevelYAMLKey(trimmed, "outbounds", "trecta") {
		return parseStructuredConfig(trimmed, tagPrefix)
	}

	body := trimmed
	if !strings.Contains(body, "://") && allowBase64 {
		if decoded, ok := tryDecodeBase64Payload(body); ok {
			decTrimmed := strings.TrimSpace(decoded)
			if decTrimmed == "" {
				return nil, errors.New("sub: empty decoded subscription payload")
			}
			return parsePayload(decTrimmed, tagPrefix, false)
		}
	}

	return parseURIList(body, tagPrefix)
}

func isTrectaConfigURI(s string) bool {
	lower := strings.ToLower(s)
	return strings.HasPrefix(lower, "trecta://c1/") ||
		strings.HasPrefix(lower, "trecta://config?") ||
		lower == "trecta://config"
}

func parseTrectaConfigURI(uri, tagPrefix string) (*Parsed, error) {
	cfg, err := share.ImportConfigURI(uri)
	if err != nil {
		return nil, fmt.Errorf("sub: import trecta config uri: %w", err)
	}
	def := trectacore.DefaultConfig()
	out := &Parsed{
		Outbounds: filterBuiltinOutbounds(cfg.Outbounds),
		Routes:    cloneRoutes(cfg.Routes),
	}
	if cfg.DefaultOutbound != "" && cfg.DefaultOutbound != def.DefaultOutbound {
		out.DefaultOutbound = cfg.DefaultOutbound
	}
	if cfg.SSRF.DenyPrivateNetworks != def.SSRF.DenyPrivateNetworks ||
		len(cfg.SSRF.AllowCIDRs) > 0 || len(cfg.SSRF.DenyCIDRs) > 0 {
		ssrfCopy := cloneSSRF(cfg.SSRF)
		out.SSRF = &ssrfCopy
	}
	if len(cfg.DNS.DefaultUpstreams) > 0 || len(cfg.DNS.Rules) > 0 ||
		cfg.DNS.MinTTL != 0 || cfg.DNS.MaxTTL != 0 || cfg.DNS.QueryTimeout != 0 || cfg.DNS.DoHUseGET {
		dnsCopy := cloneDNS(cfg.DNS)
		out.DNS = &dnsCopy
	}

	finalizeStructuredParsed(out, tagPrefix)
	if len(out.Outbounds) == 0 && len(out.Routes) == 0 {
		return nil, errors.New("sub: no valid outbounds or routes in trecta config uri")
	}
	return out, nil
}

type rawConfigDoc struct {
	Outbounds       []trectacore.OutboundConfig `json:"outbounds" yaml:"outbounds"`
	Routes          []trectacore.RouteConfig    `json:"routes" yaml:"routes"`
	DefaultOutbound string                      `json:"default_outbound" yaml:"default_outbound"`
	SSRF            *trectacore.SSRFConfig      `json:"ssrf" yaml:"ssrf"`
	DNS             *trectacore.DNSConfig       `json:"dns" yaml:"dns"`
}

type rawConfigEnvelope struct {
	Trecta          *rawConfigDoc               `json:"trecta" yaml:"trecta"`
	Outbounds       []trectacore.OutboundConfig `json:"outbounds" yaml:"outbounds"`
	Routes          []trectacore.RouteConfig    `json:"routes" yaml:"routes"`
	DefaultOutbound string                      `json:"default_outbound" yaml:"default_outbound"`
	SSRF            *trectacore.SSRFConfig      `json:"ssrf" yaml:"ssrf"`
	DNS             *trectacore.DNSConfig       `json:"dns" yaml:"dns"`
}

func parseStructuredConfig(trimmed, tagPrefix string) (*Parsed, error) {
	var env rawConfigEnvelope
	if strings.HasPrefix(trimmed, "{") {
		if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
			if yerr := yaml.Unmarshal([]byte(trimmed), &env); yerr != nil {
				return nil, fmt.Errorf("sub: parse json config: %w", err)
			}
		}
	} else {
		if err := yaml.Unmarshal([]byte(trimmed), &env); err != nil {
			return nil, fmt.Errorf("sub: parse yaml config: %w", err)
		}
	}

	doc := env.Trecta
	if doc == nil {
		doc = &rawConfigDoc{
			Outbounds:       env.Outbounds,
			Routes:          env.Routes,
			DefaultOutbound: env.DefaultOutbound,
			SSRF:            env.SSRF,
			DNS:             env.DNS,
		}
	}

	out := &Parsed{
		Outbounds:       filterBuiltinOutbounds(doc.Outbounds),
		Routes:          cloneRoutes(doc.Routes),
		DefaultOutbound: strings.TrimSpace(doc.DefaultOutbound),
	}
	if doc.SSRF != nil {
		ssrfCopy := cloneSSRF(*doc.SSRF)
		out.SSRF = &ssrfCopy
	}
	if doc.DNS != nil {
		dnsCopy := cloneDNS(*doc.DNS)
		out.DNS = &dnsCopy
	}

	finalizeStructuredParsed(out, tagPrefix)
	if len(out.Outbounds) == 0 && len(out.Routes) == 0 {
		return nil, errors.New("sub: no valid outbounds or routes in structured config")
	}
	return out, nil
}

func hasTopLevelYAMLKey(s string, keys ...string) bool {
	normalized := strings.ReplaceAll(s, "\r\n", "\n")
	for _, line := range strings.Split(normalized, "\n") {
		if line == "" || line[0] == ' ' || line[0] == '\t' {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || trimmed == "---" || trimmed == "..." {
			continue
		}
		for _, k := range keys {
			prefix := k + ":"
			if strings.HasPrefix(line, prefix) {
				rest := line[len(prefix):]
				if rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '#' {
					return true
				}
			}
		}
	}
	return false
}

func finalizeStructuredParsed(p *Parsed, tagPrefix string) {
	if p == nil || len(p.Outbounds) == 0 && len(p.Routes) == 0 {
		return
	}
	used := map[string]struct{}{
		"direct": {},
		"block":  {},
	}
	rename := make(map[string]string, len(p.Outbounds))
	unnamed := 0

	out := make([]trectacore.OutboundConfig, len(p.Outbounds))
	for i, rawOb := range p.Outbounds {
		ob := cloneOutbound(rawOb)
		origName := strings.TrimSpace(ob.Name)
		base := origName
		if base == "" {
			unnamed++
			base = nextUnnamed(unnamed, used, tagPrefix)
		}
		finalName := uniquePrefixedName(base, tagPrefix, used)
		ob.Name = finalName
		if origName != "" && origName != finalName {
			if _, exists := rename[origName]; !exists {
				rename[origName] = finalName
			}
		}
		out[i] = ob
	}

	rewriteOutboundRefs(out, p.Routes, &p.DefaultOutbound, rename)
	p.Outbounds = out
}

func parseURIList(body, tagPrefix string) (*Parsed, error) {
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	used := map[string]struct{}{
		"direct": {},
		"block":  {},
	}
	var outbounds []trectacore.OutboundConfig
	unnamed := 0

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		ob, frag, err := parseProxyURI(line)
		if err != nil {
			continue
		}
		base := sanitizeNodeName(frag)
		if base == "" {
			unnamed++
			base = nextUnnamed(unnamed, used, tagPrefix)
		}
		ob.Name = uniquePrefixedName(base, tagPrefix, used)
		outbounds = append(outbounds, ob)
	}

	if len(outbounds) == 0 {
		return nil, errors.New("sub: no valid proxy outbounds found")
	}
	return &Parsed{Outbounds: outbounds}, nil
}

func parseProxyURI(rawLine string) (trectacore.OutboundConfig, string, error) {
	schemeIdx := strings.Index(rawLine, "://")
	if schemeIdx <= 0 {
		return trectacore.OutboundConfig{}, "", errors.New("missing scheme")
	}
	scheme := strings.ToLower(strings.TrimSpace(rawLine[:schemeIdx]))

	if scheme == "ss" || scheme == "shadowsocks" {
		return parseShadowsocksURI(rawLine, scheme)
	}

	u, err := parseURLWithFallback(rawLine)
	if err != nil {
		return trectacore.OutboundConfig{}, "", err
	}

	switch scheme {
	case "vless":
		return parseVLESSURI(u)
	case "trojan":
		return parseTrojanURI(u)
	case "socks5", "socks", "socks5h":
		return parseSocksURI(u)
	case "http", "https":
		return parseHTTPURI(u, scheme)
	case "ssh":
		return parseSSHURI(u)
	case "wg", "wireguard":
		return parseWireGuardURI(u)
	case "masque":
		return parseMASQUEURI(u)
	default:
		return trectacore.OutboundConfig{}, "", fmt.Errorf("unsupported scheme %q", scheme)
	}
}

func parseURLWithFallback(rawLine string) (*url.URL, error) {
	u, err := url.Parse(rawLine)
	if err == nil {
		return u, nil
	}
	mainPart, rawFrag, hasFrag := strings.Cut(rawLine, "#")
	if !hasFrag {
		return nil, err
	}
	u2, err2 := url.Parse(mainPart)
	if err2 != nil {
		return nil, err
	}
	if dec, uerr := url.PathUnescape(rawFrag); uerr == nil {
		u2.Fragment = dec
	} else {
		u2.Fragment = rawFrag
	}
	return u2, nil
}

func parseVLESSURI(u *url.URL) (trectacore.OutboundConfig, string, error) {
	if u.User == nil {
		return trectacore.OutboundConfig{}, "", errors.New("vless: missing uuid")
	}
	uuid := strings.TrimSpace(u.User.Username())
	if uuid == "" {
		return trectacore.OutboundConfig{}, "", errors.New("vless: empty uuid")
	}

	q := u.Query()
	sec := strings.ToLower(strings.TrimSpace(q.Get("security")))
	pbk := strings.TrimSpace(q.Get("pbk"))
	defaultPort := "80"
	if sec == "tls" || sec == "reality" || pbk != "" {
		defaultPort = "443"
	}
	addr, err := normalizeHostPort(u.Host, defaultPort)
	if err != nil {
		return trectacore.OutboundConfig{}, "", fmt.Errorf("vless: %w", err)
	}

	transport := strings.ToLower(strings.TrimSpace(q.Get("type")))
	if transport == "raw" {
		transport = "tcp"
	}

	ob := trectacore.OutboundConfig{
		Type:               "vless",
		Addr:               addr,
		UUID:               uuid,
		ServerName:         strings.TrimSpace(firstNonEmpty(q.Get("sni"), q.Get("peer"))),
		Transport:          transport,
		Path:               q.Get("path"),
		HostHeader:         strings.TrimSpace(q.Get("host")),
		Flow:               strings.TrimSpace(q.Get("flow")),
		ALPN:               splitNonEmptyCSV(q.Get("alpn")),
		InsecureSkipVerify: isTruthy(q.Get("allowInsecure")) || isTruthy(q.Get("insecure")),
	}
	if sec == "reality" || pbk != "" {
		ob.PublicKey = pbk
		ob.ShortID = strings.TrimSpace(q.Get("sid"))
		ob.Fingerprint = strings.TrimSpace(q.Get("fp"))
	} else if sec == "tls" {
		ob.TLS = true
	}
	return ob, u.Fragment, nil
}

func parseTrojanURI(u *url.URL) (trectacore.OutboundConfig, string, error) {
	if u.User == nil {
		return trectacore.OutboundConfig{}, "", errors.New("trojan: missing password")
	}
	password := u.User.Username()
	if p, ok := u.User.Password(); ok {
		password = password + ":" + p
	}
	if password == "" {
		return trectacore.OutboundConfig{}, "", errors.New("trojan: empty password")
	}

	addr, err := normalizeHostPort(u.Host, "443")
	if err != nil {
		return trectacore.OutboundConfig{}, "", fmt.Errorf("trojan: %w", err)
	}

	q := u.Query()
	sec := strings.ToLower(strings.TrimSpace(q.Get("security")))
	ob := trectacore.OutboundConfig{
		Type:               "trojan",
		Addr:               addr,
		Password:           password,
		TLS:                sec != "none",
		ServerName:         strings.TrimSpace(firstNonEmpty(q.Get("sni"), q.Get("peer"))),
		Transport:          strings.ToLower(strings.TrimSpace(q.Get("type"))),
		Path:               q.Get("path"),
		HostHeader:         strings.TrimSpace(q.Get("host")),
		ALPN:               splitNonEmptyCSV(q.Get("alpn")),
		InsecureSkipVerify: isTruthy(q.Get("allowInsecure")) || isTruthy(q.Get("insecure")),
	}
	return ob, u.Fragment, nil
}

func parseShadowsocksURI(rawLine, scheme string) (trectacore.OutboundConfig, string, error) {
	rest := rawLine[len(scheme)+3:]
	beforeFrag, rawFrag, hasFrag := strings.Cut(rest, "#")
	authority, rawQuery, hasQuery := strings.Cut(beforeFrag, "?")

	parseLine := rawLine
	if !strings.Contains(authority, "@") && authority != "" {
		decoded, err := decodeBase64Flexible(authority)
		if err == nil && strings.Contains(string(decoded), "@") {
			var b strings.Builder
			b.WriteString(scheme)
			b.WriteString("://")
			b.Write(decoded)
			if hasQuery {
				b.WriteByte('?')
				b.WriteString(rawQuery)
			}
			if hasFrag {
				b.WriteByte('#')
				b.WriteString(rawFrag)
			}
			parseLine = b.String()
		}
	}

	u, err := parseURLWithFallback(parseLine)
	if err != nil {
		return trectacore.OutboundConfig{}, "", fmt.Errorf("ss: %w", err)
	}
	if u.User == nil {
		return trectacore.OutboundConfig{}, "", errors.New("ss: missing credentials")
	}

	var method, password string
	if p, ok := u.User.Password(); ok {
		method = strings.TrimSpace(u.User.Username())
		password = p
	} else {
		rawCreds := strings.TrimSpace(u.User.Username())
		if rawCreds == "" {
			return trectacore.OutboundConfig{}, "", errors.New("ss: empty credentials")
		}
		decoded, err := decodeBase64Flexible(rawCreds)
		if err != nil {
			return trectacore.OutboundConfig{}, "", fmt.Errorf("ss: decode userinfo: %w", err)
		}
		m, p, ok := strings.Cut(string(decoded), ":")
		if !ok {
			return trectacore.OutboundConfig{}, "", errors.New("ss: invalid decoded userinfo")
		}
		method = strings.TrimSpace(m)
		password = p
	}
	method = strings.ToLower(method)
	if method == "" || password == "" {
		return trectacore.OutboundConfig{}, "", errors.New("ss: method and password are required")
	}

	addr, err := normalizeHostPort(u.Host, "")
	if err != nil {
		return trectacore.OutboundConfig{}, "", fmt.Errorf("ss: %w", err)
	}

	ob := trectacore.OutboundConfig{
		Type:     "shadowsocks",
		Addr:     addr,
		Method:   method,
		Password: password,
	}
	if strings.HasPrefix(method, "2022-blake3-") {
		ob.PreSharedKey = password
	}
	if plugin := strings.TrimSpace(u.Query().Get("plugin")); plugin != "" {
		ob.Options = map[string]any{"plugin": plugin}
	}
	return ob, u.Fragment, nil
}

func parseSocksURI(u *url.URL) (trectacore.OutboundConfig, string, error) {
	addr, err := normalizeHostPort(u.Host, "1080")
	if err != nil {
		return trectacore.OutboundConfig{}, "", fmt.Errorf("socks5: %w", err)
	}
	ob := trectacore.OutboundConfig{
		Type: "socks5",
		Addr: addr,
	}
	if u.User != nil {
		ob.Username = u.User.Username()
		if p, ok := u.User.Password(); ok {
			ob.Password = p
		}
	}
	return ob, u.Fragment, nil
}

func parseHTTPURI(u *url.URL, scheme string) (trectacore.OutboundConfig, string, error) {
	defaultPort := "80"
	isTLS := scheme == "https"
	if isTLS {
		defaultPort = "443"
	}
	addr, err := normalizeHostPort(u.Host, defaultPort)
	if err != nil {
		return trectacore.OutboundConfig{}, "", fmt.Errorf("%s: %w", scheme, err)
	}
	q := u.Query()
	ob := trectacore.OutboundConfig{
		Type:               scheme,
		Addr:               addr,
		TLS:                isTLS,
		ServerName:         strings.TrimSpace(q.Get("sni")),
		InsecureSkipVerify: isTruthy(q.Get("allowInsecure")) || isTruthy(q.Get("insecure")),
	}
	if u.User != nil {
		ob.Username = u.User.Username()
		if p, ok := u.User.Password(); ok {
			ob.Password = p
		}
	}
	return ob, u.Fragment, nil
}

func parseSSHURI(u *url.URL) (trectacore.OutboundConfig, string, error) {
	addr, err := normalizeHostPort(u.Host, "22")
	if err != nil {
		return trectacore.OutboundConfig{}, "", fmt.Errorf("ssh: %w", err)
	}
	q := u.Query()
	ob := trectacore.OutboundConfig{
		Type:               "ssh",
		Addr:               addr,
		InsecureSkipVerify: isTruthy(q.Get("allowInsecure")) || isTruthy(q.Get("insecure")),
	}
	if u.User != nil {
		ob.Username = u.User.Username()
		if p, ok := u.User.Password(); ok {
			ob.Password = p
		}
	}
	return ob, u.Fragment, nil
}

func parseWireGuardURI(u *url.URL) (trectacore.OutboundConfig, string, error) {
	endpoint, err := normalizeHostPort(u.Host, "51820")
	if err != nil {
		return trectacore.OutboundConfig{}, "", fmt.Errorf("wireguard: %w", err)
	}
	q := u.Query()
	priv := strings.TrimSpace(firstNonEmpty(q.Get("privatekey"), q.Get("private_key")))
	if priv == "" && u.User != nil {
		priv = strings.TrimSpace(u.User.Username())
	}
	ob := trectacore.OutboundConfig{
		Type:         "wireguard",
		Endpoint:     endpoint,
		PublicKey:    strings.TrimSpace(firstNonEmpty(q.Get("publickey"), q.Get("public_key"), q.Get("pbk"))),
		PrivateKey:   priv,
		PreSharedKey: strings.TrimSpace(firstNonEmpty(q.Get("presharedkey"), q.Get("preshared_key"), q.Get("psk"))),
		LocalIPs:     splitNonEmptyCSV(firstNonEmpty(q.Get("address"), q.Get("local_ips"))),
		DNSServers:   splitNonEmptyCSV(q.Get("dns")),
	}
	if mtuStr := strings.TrimSpace(q.Get("mtu")); mtuStr != "" {
		if mtu, err := strconv.Atoi(mtuStr); err == nil && mtu > 0 {
			ob.MTU = mtu
		}
	}
	if res := strings.TrimSpace(q.Get("reserved")); res != "" {
		ob.Options = map[string]any{"reserved": res}
	}
	if ka := strings.TrimSpace(q.Get("keepalive")); ka != "" {
		if secs, err := strconv.Atoi(ka); err == nil && secs > 0 {
			ob.KeepAlive = time.Duration(secs) * time.Second
		} else if d, err := time.ParseDuration(ka); err == nil && d > 0 {
			ob.KeepAlive = d
		}
	}
	return ob, u.Fragment, nil
}

func parseMASQUEURI(u *url.URL) (trectacore.OutboundConfig, string, error) {
	addr, err := normalizeHostPort(u.Host, "443")
	if err != nil {
		return trectacore.OutboundConfig{}, "", fmt.Errorf("masque: %w", err)
	}
	q := u.Query()
	path := strings.TrimSpace(q.Get("path"))
	if path == "" {
		if up := strings.TrimRight(strings.TrimSpace(u.Path), "/"); up != "" {
			path = up
		}
	}
	ob := trectacore.OutboundConfig{
		Type:               "masque",
		Addr:               addr,
		ServerName:         strings.TrimSpace(q.Get("sni")),
		Transport:          strings.ToLower(strings.TrimSpace(firstNonEmpty(q.Get("transport"), q.Get("type")))),
		Path:               path,
		HostHeader:         strings.TrimSpace(q.Get("host")),
		ALPN:               splitNonEmptyCSV(q.Get("alpn")),
		Bearer:             strings.TrimSpace(q.Get("bearer")),
		InsecureSkipVerify: isTruthy(q.Get("allowInsecure")) || isTruthy(q.Get("insecure")),
	}
	if u.User != nil {
		ob.Username = u.User.Username()
		if p, ok := u.User.Password(); ok {
			ob.Password = p
		}
	}
	return ob, u.Fragment, nil
}

// MergeOutbounds replaces previously imported outbounds for subName in cfg
// while preserving manual outbounds first and subscription outbounds after.
// It returns the final slice of imported outbound names.
func MergeOutbounds(cfg *trectacore.Config, subName string, nodes []trectacore.OutboundConfig) []string {
	return MergeOutboundsWithPrefix(cfg, subName, "", nodes)
}

// MergeOutboundsWithPrefix behaves like MergeOutbounds, using tagPrefix when
// non-empty instead of DefaultTagPrefix(subName).
func MergeOutboundsWithPrefix(cfg *trectacore.Config, subName, tagPrefix string, nodes []trectacore.OutboundConfig) []string {
	if cfg == nil {
		return nil
	}
	prefix := tagPrefix
	if prefix == "" {
		prefix = DefaultTagPrefix(subName)
	}

	manual := make([]trectacore.OutboundConfig, 0, len(cfg.Outbounds))
	otherSubs := make([]trectacore.OutboundConfig, 0, len(cfg.Outbounds))
	for _, ob := range cfg.Outbounds {
		if strings.HasPrefix(ob.Name, prefix) {
			continue
		}
		if strings.HasPrefix(ob.Name, "sub:") {
			otherSubs = append(otherSubs, ob)
			continue
		}
		manual = append(manual, ob)
	}

	used := make(map[string]struct{}, len(manual)+len(otherSubs)+len(nodes)+2)
	used["direct"] = struct{}{}
	used["block"] = struct{}{}
	for _, ob := range manual {
		if ob.Name != "" {
			used[ob.Name] = struct{}{}
		}
	}
	for _, ob := range otherSubs {
		if ob.Name != "" {
			used[ob.Name] = struct{}{}
		}
	}

	imported := make([]trectacore.OutboundConfig, 0, len(nodes))
	importedNames := make([]string, 0, len(nodes))
	rename := make(map[string]string, len(nodes))
	unnamed := 0

	for _, rawOb := range nodes {
		ob := cloneOutbound(rawOb)
		origName := strings.TrimSpace(ob.Name)
		base := origName
		if base == "" {
			unnamed++
			base = nextUnnamed(unnamed, used, prefix)
		}
		applyPrefix := prefix
		if strings.HasPrefix(base, prefix) {
			applyPrefix = ""
		}
		finalName := uniquePrefixedName(base, applyPrefix, used)
		ob.Name = finalName
		if origName != "" && origName != finalName {
			if _, exists := rename[origName]; !exists {
				rename[origName] = finalName
			}
		}
		imported = append(imported, ob)
		importedNames = append(importedNames, finalName)
	}

	rewriteOutboundRefs(imported, nil, nil, rename)

	merged := make([]trectacore.OutboundConfig, 0, len(manual)+len(otherSubs)+len(imported))
	merged = append(merged, manual...)
	merged = append(merged, otherSubs...)
	merged = append(merged, imported...)
	cfg.Outbounds = merged
	return importedNames
}

func normalizeHostPort(rawHostPort, defaultPort string) (string, error) {
	hp := strings.TrimSpace(rawHostPort)
	if hp == "" {
		return "", errors.New("empty host")
	}
	if h, p, err := net.SplitHostPort(hp); err == nil {
		if strings.TrimSpace(h) == "" {
			return "", errors.New("empty host")
		}
		portNum, perr := strconv.Atoi(p)
		if perr != nil || portNum < 1 || portNum > 65535 {
			return "", fmt.Errorf("invalid port %q", p)
		}
		return hp, nil
	}
	if defaultPort == "" {
		return "", fmt.Errorf("missing port in %q", hp)
	}
	bare := strings.Trim(hp, "[]")
	if bare == "" {
		return "", errors.New("empty host")
	}
	if net.ParseIP(bare) != nil || !strings.Contains(hp, ":") {
		return net.JoinHostPort(bare, defaultPort), nil
	}
	return "", fmt.Errorf("invalid host:port %q", hp)
}

func tryDecodeBase64Payload(s string) (string, bool) {
	compact := stripWhitespace(s)
	if compact == "" {
		return "", false
	}
	decoded, err := decodeBase64Flexible(compact)
	if err != nil || !utf8.Valid(decoded) {
		return "", false
	}
	return string(decoded), true
}

func decodeBase64Flexible(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("empty base64")
	}
	encodings := []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	}
	for _, enc := range encodings {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	unpadded := strings.TrimRight(s, "=")
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(unpadded); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("invalid base64")
}

func stripWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if !unicode.IsSpace(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func sanitizeNodeName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	prevDash := false
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '.' {
			b.WriteRune(r)
			prevDash = false
			continue
		}
		if b.Len() > 0 && !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.Trim(b.String(), "-.")
	return out
}

func nextUnnamed(start int, used map[string]struct{}, prefix string) string {
	idx := start
	for {
		cand := fmt.Sprintf("node-%d", idx)
		if _, exists := used[prefix+cand]; !exists {
			return cand
		}
		idx++
	}
}

func uniquePrefixedName(base, prefix string, used map[string]struct{}) string {
	first := prefix + base
	if _, exists := used[first]; !exists {
		used[first] = struct{}{}
		return first
	}
	for suffix := 2; ; suffix++ {
		cand := fmt.Sprintf("%s%s-%d", prefix, base, suffix)
		if _, exists := used[cand]; !exists {
			used[cand] = struct{}{}
			return cand
		}
	}
}

func filterBuiltinOutbounds(obs []trectacore.OutboundConfig) []trectacore.OutboundConfig {
	out := make([]trectacore.OutboundConfig, 0, len(obs))
	for _, ob := range obs {
		if isBuiltinOutbound(ob) {
			continue
		}
		out = append(out, ob)
	}
	return out
}

func isBuiltinOutbound(ob trectacore.OutboundConfig) bool {
	name := strings.TrimSpace(ob.Name)
	typ := strings.ToLower(strings.TrimSpace(ob.Type))
	if name == "direct" && (typ == "" || typ == "direct") && strings.TrimSpace(ob.LocalAddr) == "" {
		return true
	}
	if name == "block" && (typ == "" || typ == "block") {
		return true
	}
	return false
}

func rewriteOutboundRefs(obs []trectacore.OutboundConfig, routes []trectacore.RouteConfig, defaultOutbound *string, rename map[string]string) {
	if len(rename) == 0 {
		return
	}
	rewrite := func(name string) string {
		if next, ok := rename[name]; ok {
			return next
		}
		return name
	}
	for i := range obs {
		if obs[i].Pool != nil {
			for j, m := range obs[i].Pool.Members {
				obs[i].Pool.Members[j] = rewrite(m)
			}
		}
		for j, hop := range obs[i].Chain {
			obs[i].Chain[j] = rewrite(hop)
		}
		if obs[i].Graph != nil {
			for nodeName, node := range obs[i].Graph.Nodes {
				if node.Default != "" {
					node.Default = rewrite(node.Default)
				}
				for k := range node.Rules {
					if node.Rules[k].Outbound != "" {
						node.Rules[k].Outbound = rewrite(node.Rules[k].Outbound)
					}
				}
				obs[i].Graph.Nodes[nodeName] = node
			}
		}
	}
	for i := range routes {
		routes[i].Outbound = rewrite(routes[i].Outbound)
	}
	if defaultOutbound != nil && *defaultOutbound != "" {
		*defaultOutbound = rewrite(*defaultOutbound)
	}
}

func cloneOutbound(ob trectacore.OutboundConfig) trectacore.OutboundConfig {
	out := ob
	if ob.Headers != nil {
		out.Headers = make(map[string]string, len(ob.Headers))
		for k, v := range ob.Headers {
			out.Headers[k] = v
		}
	}
	if ob.ALPN != nil {
		out.ALPN = append([]string(nil), ob.ALPN...)
	}
	if ob.LocalIPs != nil {
		out.LocalIPs = append([]string(nil), ob.LocalIPs...)
	}
	if ob.DNSServers != nil {
		out.DNSServers = append([]string(nil), ob.DNSServers...)
	}
	if ob.Options != nil {
		out.Options = make(map[string]any, len(ob.Options))
		for k, v := range ob.Options {
			out.Options[k] = v
		}
	}
	if ob.Chain != nil {
		out.Chain = append([]string(nil), ob.Chain...)
	}
	if ob.Pool != nil {
		cp := *ob.Pool
		cp.Members = append([]string(nil), ob.Pool.Members...)
		out.Pool = &cp
	}
	if ob.Graph != nil {
		cg := &trectacore.GraphConfig{
			Entry: ob.Graph.Entry,
			Nodes: make(map[string]trectacore.GraphNodeConfig, len(ob.Graph.Nodes)),
		}
		for k, node := range ob.Graph.Nodes {
			cn := node
			cn.Rules = cloneRoutes(node.Rules)
			cg.Nodes[k] = cn
		}
		out.Graph = cg
	}
	return out
}

func cloneRoutes(routes []trectacore.RouteConfig) []trectacore.RouteConfig {
	if routes == nil {
		return nil
	}
	out := make([]trectacore.RouteConfig, len(routes))
	copy(out, routes)
	return out
}

func cloneSSRF(s trectacore.SSRFConfig) trectacore.SSRFConfig {
	return trectacore.SSRFConfig{
		DenyPrivateNetworks: s.DenyPrivateNetworks,
		AllowCIDRs:          append([]string(nil), s.AllowCIDRs...),
		DenyCIDRs:           append([]string(nil), s.DenyCIDRs...),
	}
}

func cloneDNS(d trectacore.DNSConfig) trectacore.DNSConfig {
	var rules []trectacore.DNSRuleConfig
	if d.Rules != nil {
		rules = make([]trectacore.DNSRuleConfig, len(d.Rules))
		for i, r := range d.Rules {
			rules[i] = trectacore.DNSRuleConfig{
				DomainSuffix: r.DomainSuffix,
				Upstreams:    append([]string(nil), r.Upstreams...),
			}
		}
	}
	return trectacore.DNSConfig{
		DefaultUpstreams: append([]string(nil), d.DefaultUpstreams...),
		Rules:            rules,
		MinTTL:           d.MinTTL,
		MaxTTL:           d.MaxTTL,
		QueryTimeout:     d.QueryTimeout,
		DoHUseGET:        d.DoHUseGET,
	}
}

func splitNonEmptyCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func isTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
