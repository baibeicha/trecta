// Package config loads trecta and flecta configuration from YAML/JSON files
// using flecta/config and flecta/config/yaml.
package config

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/baibeicha/flecta"
	fconfig "github.com/baibeicha/flecta/config"
	_ "github.com/baibeicha/flecta/config/yaml"
	"github.com/baibeicha/trectacore"
)

// DiagramNodePos persists a node card position on the visual routing canvas.
type DiagramNodePos struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// RoutesOverride persists non-secret runtime route, SSRF, and custom outbound
// edits made in the TUI or Control API without modifying user YAML comments or .env placeholders.
type RoutesOverride struct {
	Mode            string                          `json:"mode,omitempty"`
	DefaultOutbound string                          `json:"default_outbound,omitempty"`
	SSRF            *trectacore.SSRFConfig          `json:"ssrf,omitempty"`
	Routes          []trectacore.RouteConfig        `json:"routes,omitempty"`
	Outbounds       []trectacore.OutboundConfig     `json:"outbounds,omitempty"`
	DNS             *trectacore.DNSConfig           `json:"dns,omitempty"`
	MITM            *trectacore.MITMConfig          `json:"mitm,omitempty"`
	VCR             *trectacore.VCRConfig           `json:"vcr,omitempty"`
	TUN             *trectacore.TUNConfig           `json:"tun,omitempty"`
	SysProxy        *trectacore.SysProxyConfig      `json:"sysproxy,omitempty"`
	LatencyTest     *trectacore.LatencyConfig       `json:"latency_test,omitempty"`
	Subscriptions   []trectacore.SubscriptionConfig `json:"subscriptions,omitempty"`
	Diagram         map[string]DiagramNodePos       `json:"diagram,omitempty"`
	ChaosDisabled   *bool                           `json:"chaos_disabled,omitempty"`
	DialTimeout     *time.Duration                  `json:"dial_timeout,omitempty"`
	IdleTimeout     *time.Duration                  `json:"idle_timeout,omitempty"`
	RingBufferSize  *int                            `json:"ring_buffer_size,omitempty"`
	Listeners       []trectacore.ListenerConfig     `json:"listeners,omitempty"`
}

// OverridePath returns the sidecar routes override path for configPath.
func OverridePath(configPath string) string {
	if strings.TrimSpace(configPath) == "" {
		return "trecta.routes.json"
	}
	ext := filepath.Ext(configPath)
	base := strings.TrimSuffix(configPath, ext)
	return base + ".routes.json"
}

// SaveRoutesOverride writes non-secret routing overrides to the sidecar file.
func SaveRoutesOverride(configPath string, ov RoutesOverride) error {
	path := OverridePath(configPath)
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	// Never persist secret credentials into the sidecar file.
	sanitized := make([]trectacore.OutboundConfig, len(ov.Outbounds))
	for i, ob := range ov.Outbounds {
		ob.Password = ""
		ob.Bearer = ""
		ob.PrivateKey = ""
		ob.Passphrase = ""
		ob.PreSharedKey = ""
		ob.UUID = ""
		sanitized[i] = ob
	}
	ov.Outbounds = sanitized

	data, err := json.MarshalIndent(ov, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

var defaultConfigCandidates = []string{
	"trecta.yaml",
	"trecta.yml",
	"config.yaml",
	"config.yml",
}

// ResolvePath returns explicit if non-empty, or the first existing default
// config file in the working directory. The boolean indicates whether a
// config path was resolved.
func ResolvePath(explicit string) (string, bool) {
	if explicit != "" {
		return explicit, true
	}
	for _, candidate := range defaultConfigCandidates {
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() {
			return candidate, true
		}
	}
	return "", false
}

// Load reads and validates a *trectacore.Config from path. If path is empty,
// trectacore.DefaultConfig() is returned. Environment placeholders such as
// ${ENV_VAR} and ${ENV_VAR:default} are expanded by flecta/config.
func Load(path string) (*trectacore.Config, error) {
	if path == "" {
		return trectacore.DefaultConfig(), nil
	}
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("config: stat %q: %w", path, err)
	}

	loader := fconfig.New(
		fconfig.WithFile(path),
		fconfig.Lenient(),
	)
	if err := loader.Load(context.Background()); err != nil {
		return nil, fmt.Errorf("config: load %q: %w", path, err)
	}

	cfg := trectacore.DefaultConfig()
	props := loader.Props()
	if props.Has("trecta") {
		if err := props.Bind("trecta", cfg); err != nil {
			return nil, fmt.Errorf("config: decode trecta section in %q: %w", path, err)
		}
	}
	if err := applyRoutesOverride(path, cfg); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("config: validate %q: %w", path, err)
	}
	return cfg, nil
}

func applyRoutesOverride(configPath string, cfg *trectacore.Config) error {
	ovPath := OverridePath(configPath)
	data, err := os.ReadFile(ovPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("config: read override %q: %w", ovPath, err)
	}
	var ov RoutesOverride
	if err := json.Unmarshal(data, &ov); err != nil {
		return fmt.Errorf("config: parse override %q: %w", ovPath, err)
	}
	if ov.Mode != "" {
		cfg.Mode = ov.Mode
	}
	if ov.DefaultOutbound != "" {
		cfg.DefaultOutbound = ov.DefaultOutbound
	}
	if ov.SSRF != nil {
		cfg.SSRF = *ov.SSRF
	}
	if ov.Routes != nil {
		cfg.Routes = ov.Routes
	}
	if len(ov.Outbounds) > 0 {
		existing := make(map[string]trectacore.OutboundConfig, len(cfg.Outbounds))
		for _, ob := range cfg.Outbounds {
			existing[ob.Name] = ob
		}
		merged := make([]trectacore.OutboundConfig, len(ov.Outbounds))
		for i, ob := range ov.Outbounds {
			if prev, ok := existing[ob.Name]; ok {
				if ob.Password == "" {
					ob.Password = prev.Password
				}
				if ob.Bearer == "" {
					ob.Bearer = prev.Bearer
				}
				if ob.PrivateKey == "" {
					ob.PrivateKey = prev.PrivateKey
				}
				if ob.Passphrase == "" {
					ob.Passphrase = prev.Passphrase
				}
				if ob.PreSharedKey == "" {
					ob.PreSharedKey = prev.PreSharedKey
				}
				if ob.UUID == "" {
					ob.UUID = prev.UUID
				}
			}
			merged[i] = ob
		}
		cfg.Outbounds = merged
	}
	if ov.DNS != nil {
		cfg.DNS = *ov.DNS
	}
	if ov.MITM != nil {
		cfg.MITM = *ov.MITM
	}
	if ov.VCR != nil {
		cfg.VCR = *ov.VCR
	}
	if ov.TUN != nil {
		cfg.TUN = *ov.TUN
	}
	if ov.SysProxy != nil {
		cfg.SysProxy = *ov.SysProxy
	}
	if ov.ChaosDisabled != nil {
		cfg.Chaos.Disabled = *ov.ChaosDisabled
	}
	if ov.DialTimeout != nil && *ov.DialTimeout > 0 {
		cfg.DialTimeout = *ov.DialTimeout
	}
	if ov.IdleTimeout != nil && *ov.IdleTimeout > 0 {
		cfg.IdleTimeout = *ov.IdleTimeout
	}
	if ov.RingBufferSize != nil && *ov.RingBufferSize > 0 {
		cfg.RingBufferSize = *ov.RingBufferSize
	}
	if len(ov.Listeners) > 0 {
		cfg.Listeners = ov.Listeners
	}
	if ov.LatencyTest != nil {
		cfg.LatencyTest = *ov.LatencyTest
	}
	if ov.Subscriptions != nil {
		cfg.Subscriptions = ov.Subscriptions
	}
	return nil
}

// LoadDiagramLayout reads any saved diagram card coordinates from the sidecar override file.
func LoadDiagramLayout(configPath string) map[string]DiagramNodePos {
	ovPath := OverridePath(configPath)
	data, err := os.ReadFile(ovPath)
	if err != nil {
		return nil
	}
	var ov RoutesOverride
	if err := json.Unmarshal(data, &ov); err != nil {
		return nil
	}
	return ov.Diagram
}

// FlectaOptions returns flecta.New options so flecta modules (flecta.http,
// flecta.goatui, flecta.log, etc.) read their sections from configPath while
// tolerating the sibling trecta: section.
func FlectaOptions(configPath string) []flecta.Option {
	if configPath == "" {
		return nil
	}
	return []flecta.Option{
		flecta.WithConfig(configPath),
		flecta.Lenient(),
	}
}
