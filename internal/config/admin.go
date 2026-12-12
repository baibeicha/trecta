package config

import (
	"net"
	"net/netip"
	"os"
	"strings"

	"github.com/baibeicha/trectacore"
	"gopkg.in/yaml.v3"
)

// ResolveAdminAddrAndTLS determines the effective Control/Admin API listen
// address and whether TLS is enabled in flecta.http configuration.
func ResolveAdminAddrAndTLS(adminAddr string, adminSet bool, cfg *trectacore.Config, resolvedPath string, hasConfig bool) (string, bool) {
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
	case adminSet:
		addr = strings.TrimSpace(adminAddr)
	case flectaAddr != "":
		addr = flectaAddr
	case cfg != nil && strings.TrimSpace(cfg.ControlAPIAddr) != "":
		addr = strings.TrimSpace(cfg.ControlAPIAddr)
	default:
		addr = strings.TrimSpace(adminAddr)
	}
	if addr == "" {
		addr = "127.0.0.1:9091"
	}
	return addr, tlsEnabled
}

// IsLoopbackListenAddr reports whether addr binds strictly to a loopback host.
func IsLoopbackListenAddr(addr string) bool {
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
