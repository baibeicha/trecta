// Package config loads trecta and flecta configuration from YAML/JSON files
// using flecta/config and flecta/config/yaml.
package config

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	Routes            []trectacore.RouteConfig       `json:"routes,omitempty"`
	RouteGroups       []trectacore.RouteGroupConfig  `json:"route_groups,omitempty"`
	RuleProfiles      []trectacore.RuleProfileConfig `json:"rule_profiles,omitempty"`
	ActiveRuleProfile string                         `json:"active_rule_profile,omitempty"`
	Outbounds         []trectacore.OutboundConfig    `json:"outbounds,omitempty"`
	Geo             *trectacore.GeoConfig           `json:"geo,omitempty"`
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

// ReconcileOverrideAfterSync keeps any sidecar .routes.json consistent with a
// newly synced YAML file: --fresh removes the stale sidecar completely, while a
// merge sync clears stale outbounds (and optionally rules/profiles) so synced
// YAML entries are not shadowed by old secret-stripped sidecar records.
func ReconcileOverrideAfterSync(configPath string, fresh, updatedRules bool) error {
	path := OverridePath(configPath)
	if fresh {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("config: read override %q: %w", path, err)
	}
	var ov RoutesOverride
	if err := json.Unmarshal(data, &ov); err != nil {
		return fmt.Errorf("config: parse override %q: %w", path, err)
	}
	ov.Outbounds = nil
	if updatedRules {
		ov.RouteGroups = nil
		ov.RuleProfiles = nil
		ov.ActiveRuleProfile = ""
	}
	return SaveRoutesOverride(configPath, ov)
}

// ConfigEntry describes a discovered trecta configuration file.
type ConfigEntry struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Active bool   `json:"active"`
}

func canonicalConfigKey(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	} else {
		abs = filepath.Clean(abs)
	}
	if runtime.GOOS == "windows" {
		abs = strings.ToLower(abs)
	}
	return abs
}

func isConfigCandidate(name string) bool {
	if strings.HasPrefix(name, ".") {
		return false
	}
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, ".routes.json") || strings.HasSuffix(lower, ".bak") {
		return false
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".yaml", ".yml", ".json":
		return true
	default:
		return false
	}
}

// DiscoverConfigs scans candidate directories (activePath's directory if non-empty,
// the working directory, and os.UserConfigDir()/trecta) non-recursively for trecta
// configuration files, deduplicates them, marks activePath as Active, and returns
// them sorted alphabetically by Name.
func DiscoverConfigs(activePath string) []ConfigEntry {
	activeTrimmed := strings.TrimSpace(activePath)
	var activeKey string
	if activeTrimmed != "" {
		activeKey = canonicalConfigKey(activeTrimmed)
	}

	var dirs []string
	if activeTrimmed != "" {
		dirs = append(dirs, filepath.Dir(activeTrimmed))
	}
	dirs = append(dirs, ".")
	if userDir, err := os.UserConfigDir(); err == nil && userDir != "" {
		dirs = append(dirs, filepath.Join(userDir, "trecta"))
	}

	seenDirs := make(map[string]struct{}, len(dirs))
	seenFiles := make(map[string]ConfigEntry)

	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		dirKey := canonicalConfigKey(dir)
		if _, ok := seenDirs[dirKey]; ok {
			continue
		}
		seenDirs[dirKey] = struct{}{}

		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, de := range entries {
			if de.IsDir() || !isConfigCandidate(de.Name()) {
				continue
			}
			fullPath := filepath.Join(dir, de.Name())
			if abs, err := filepath.Abs(fullPath); err == nil {
				fullPath = abs
			} else {
				fullPath = filepath.Clean(fullPath)
			}
			key := canonicalConfigKey(fullPath)
			if _, exists := seenFiles[key]; exists {
				continue
			}
			seenFiles[key] = ConfigEntry{
				Name:   filepath.Base(fullPath),
				Path:   fullPath,
				Active: activeKey != "" && key == activeKey,
			}
		}
	}

	if activeTrimmed != "" {
		if entry, exists := seenFiles[activeKey]; exists {
			entry.Active = true
			seenFiles[activeKey] = entry
		} else {
			fullActive := activeTrimmed
			if abs, err := filepath.Abs(activeTrimmed); err == nil {
				fullActive = abs
			} else {
				fullActive = filepath.Clean(activeTrimmed)
			}
			seenFiles[activeKey] = ConfigEntry{
				Name:   filepath.Base(fullActive),
				Path:   fullActive,
				Active: true,
			}
		}
	}

	out := make([]ConfigEntry, 0, len(seenFiles))
	for _, entry := range seenFiles {
		out = append(out, entry)
	}
	slices.SortFunc(out, func(a, b ConfigEntry) int {
		if c := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.Path, b.Path)
	})
	return out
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
	if IsRemoteURL(path) {
		cached, err := MaterializeRemoteConfig(context.Background(), path, nil)
		if err != nil {
			return nil, err
		}
		path = cached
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
	if len(ov.Outbounds) > 0 {
		existing := make(map[string]trectacore.OutboundConfig, len(cfg.Outbounds))
		for _, ob := range cfg.Outbounds {
			existing[ob.Name] = ob
		}
		staleSecretless := false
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
			} else if outboundMissingStrippedSecret(ob) {
				staleSecretless = true
			}
			merged[i] = ob
		}
		if staleSecretless {
			// Sidecar outbounds belong to an older YAML whose secret-bearing nodes
			// were replaced; preserve YAML outbounds and only re-apply valid pool selections.
			applySafePoolSelections(cfg.Outbounds, ov.Outbounds, existing)
			ov.Outbounds = nil
		} else {
			cfg.Outbounds = merged
		}
	}

	activeOutbounds := buildOutboundNameSet(cfg.Outbounds)
	if ov.DefaultOutbound != "" && outboundExists(activeOutbounds, ov.DefaultOutbound) {
		cfg.DefaultOutbound = ov.DefaultOutbound
	}
	if ov.SSRF != nil {
		cfg.SSRF = *ov.SSRF
	}
	if ov.Routes != nil {
		cfg.Routes = filterValidRoutes(ov.Routes, activeOutbounds)
	}
	if ov.RouteGroups != nil {
		cfg.RouteGroups = ov.RouteGroups
	}
	if ov.RuleProfiles != nil {
		cfg.RuleProfiles = ov.RuleProfiles
	}
	if ov.ActiveRuleProfile != "" {
		cfg.ActiveRuleProfile = ov.ActiveRuleProfile
	}
	if ov.Geo != nil {
		geoCopy := *ov.Geo
		if ov.Geo.ResolveForGeoIP != nil {
			v := *ov.Geo.ResolveForGeoIP
			geoCopy.ResolveForGeoIP = &v
		}
		cfg.Geo = geoCopy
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

func outboundMissingStrippedSecret(ob trectacore.OutboundConfig) bool {
	typ := strings.ToLower(strings.TrimSpace(ob.Type))
	method := strings.ToLower(strings.TrimSpace(ob.Method))
	switch typ {
	case "shadowsocks", "ss":
		if strings.HasPrefix(method, "2022-blake3-") {
			return strings.TrimSpace(ob.PreSharedKey) == "" && strings.TrimSpace(ob.Password) == ""
		}
		return ob.Password == ""
	case "ss2022":
		return strings.TrimSpace(ob.PreSharedKey) == "" && strings.TrimSpace(ob.Password) == ""
	case "trojan":
		return ob.Password == ""
	case "vless", "vless-reality", "reality":
		return strings.TrimSpace(ob.UUID) == ""
	case "wireguard", "wg":
		return strings.TrimSpace(ob.PrivateKey) == ""
	default:
		return false
	}
}

func buildOutboundNameSet(outbounds []trectacore.OutboundConfig) map[string]struct{} {
	set := make(map[string]struct{}, len(outbounds)+2)
	set["direct"] = struct{}{}
	set["block"] = struct{}{}
	for _, ob := range outbounds {
		if name := strings.TrimSpace(ob.Name); name != "" {
			set[name] = struct{}{}
		}
	}
	return set
}

func outboundExists(set map[string]struct{}, name string) bool {
	_, ok := set[strings.TrimSpace(name)]
	return ok
}

func applySafePoolSelections(dst []trectacore.OutboundConfig, ovOutbounds []trectacore.OutboundConfig, existing map[string]trectacore.OutboundConfig) {
	selectedByPool := make(map[string]string)
	for _, ob := range ovOutbounds {
		if strings.EqualFold(strings.TrimSpace(ob.Type), "pool") && ob.Pool != nil {
			if sel := strings.TrimSpace(ob.Pool.Selected); sel != "" {
				selectedByPool[ob.Name] = sel
			}
		}
	}
	if len(selectedByPool) == 0 {
		return
	}
	for i := range dst {
		if !strings.EqualFold(strings.TrimSpace(dst[i].Type), "pool") || dst[i].Pool == nil {
			continue
		}
		sel, ok := selectedByPool[dst[i].Name]
		if !ok {
			continue
		}
		if _, exists := existing[sel]; exists || slices.Contains(dst[i].Pool.Members, sel) {
			dst[i].Pool.Selected = sel
		}
	}
}

func filterValidRoutes(routes []trectacore.RouteConfig, validOutbounds map[string]struct{}) []trectacore.RouteConfig {
	out := make([]trectacore.RouteConfig, 0, len(routes))
	for _, r := range routes {
		if !outboundExists(validOutbounds, r.Outbound) {
			continue
		}
		if r.Next != "" && !outboundExists(validOutbounds, r.Next) {
			continue
		}
		out = append(out, r)
	}
	return out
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
