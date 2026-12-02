// Package share generates PAC scripts, shareable proxy URIs, and Unicode QR codes
// for distributing trecta listeners and outbounds to other devices.
package share

import (
	"encoding/base64"
	"fmt"
	"net"
	"net/url"
	"strings"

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

// Bundle aggregates PAC script, PAC URL, and shareable links.
type Bundle struct {
	Host         string     `json:"host"`
	ProxyAddr    string     `json:"proxy_addr"`
	PACURL       string     `json:"pac_url,omitempty"`
	PACScript    string     `json:"pac_script"`
	LoopbackOnly bool       `json:"loopback_only,omitempty"`
	Links        []LinkItem `json:"links"`
}

// BuildBundle constructs a complete sharing bundle for cfg, adminAddr, and external host.
func BuildBundle(cfg *trectacore.Config, adminAddr, host string) Bundle {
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

	return Bundle{
		Host:         proxyHost,
		ProxyAddr:    proxyAddr,
		PACURL:       pacURL,
		PACScript:    GeneratePAC(proxyAddr, cfg),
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
	qr.DisableBorder = false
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
