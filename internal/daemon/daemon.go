// Package daemon integrates trectacore.Engine into the flecta application
// lifecycle, event bus, and web Control API.
package daemon

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/baibeicha/flecta/events"
	fgui "github.com/baibeicha/flecta/goatui"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/health"
	"github.com/baibeicha/flecta/web/metrics"
	"github.com/baibeicha/flecta/web/openapi"
	"github.com/baibeicha/flecta/web/sse"
	"github.com/baibeicha/trecta/internal/autostart"
	"github.com/baibeicha/trecta/internal/ca"
	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trecta/internal/geomgr"
	"github.com/baibeicha/trecta/internal/share"
	"github.com/baibeicha/trecta/internal/sub"
	"github.com/baibeicha/trecta/internal/sysproxy"
	ivcr "github.com/baibeicha/trecta/internal/vcr"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/geo"
	"github.com/baibeicha/trectacore/mitm"
	"github.com/baibeicha/trectacore/pipeline"
	"github.com/baibeicha/trectacore/pool"
	"github.com/baibeicha/trectacore/presets"
	"github.com/baibeicha/trectacore/process"
	"github.com/baibeicha/trectacore/router"
	"github.com/baibeicha/trectacore/ssrf"
	"github.com/baibeicha/trectacore/tun"
	corevcr "github.com/baibeicha/trectacore/vcr"
	"github.com/baibeicha/trectacore/xtransports"
)

// Options configures the Daemon service.
type Options struct {
	ListenAddr       string
	ListenOverride   bool
	AdminAddr        string
	ConfigPath       string
	EnvPath          string
	EnvExplicit      bool
	Config           *trectacore.Config
	SysProxy         bool
	TUN              bool
	MITM             bool
	VCRMode          string
	VCRDB            string
	AutostartManager *autostart.Manager
	AdminToken          string
	ShutdownToken       string
	ShutdownFunc        func()
	AllowedExtensionIDs []string
	LogBuffer           *fgui.LogBuffer
	Metrics             *metrics.Registry
}

// SettingsSnapshot represents all live-tunable modes and configuration values
// exposed via GET/POST /api/v1/settings and edited in the TUI Settings tab.
type SettingsSnapshot struct {
	ConfigPath       string                          `json:"config_path,omitempty"`
	OverridePath     string                          `json:"override_path,omitempty"`
	EnvPath          string                          `json:"env_path,omitempty"`
	Mode             string                          `json:"mode"`
	Listeners        []trectacore.ListenerConfig     `json:"listeners"`
	DefaultOutbound  string                          `json:"default_outbound"`
	SSRF             trectacore.SSRFConfig           `json:"ssrf"`
	Geo              trectacore.GeoConfig            `json:"geo,omitempty"`
	GeoStats         *geo.Stats                      `json:"geo_stats,omitempty"`
	DNS              trectacore.DNSConfig            `json:"dns"`
	MITM             trectacore.MITMConfig           `json:"mitm"`
	VCR              trectacore.VCRConfig            `json:"vcr"`
	TUN              trectacore.TUNConfig            `json:"tun"`
	SysProxy         trectacore.SysProxyConfig       `json:"sysproxy"`
	LatencyTest      trectacore.LatencyConfig        `json:"latency_test"`
	Subscriptions    []trectacore.SubscriptionConfig `json:"subscriptions,omitempty"`
	SubStatuses      []sub.Status                    `json:"sub_statuses,omitempty"`
	ChaosDisabled    bool                            `json:"chaos_disabled"`
	ChaosRulesCount  int                             `json:"chaos_rules_count"`
	DialTimeout      time.Duration                   `json:"dial_timeout"`
	IdleTimeout      time.Duration                   `json:"idle_timeout"`
	RingBufferSize   int                             `json:"ring_buffer_size"`
	OutboundNames    []string                        `json:"outbound_names,omitempty"`
	TUNActive        bool                            `json:"tun_active"`
	SysProxyActive   bool                            `json:"sysproxy_active"`
	TUNError         string                          `json:"tun_error,omitempty"`
	SysProxyError    string                          `json:"sysproxy_error,omitempty"`
	AutostartEnabled bool                            `json:"autostart_enabled"`
	AutostartBackend string                          `json:"autostart_backend,omitempty"`
	AutostartTarget  string                          `json:"autostart_target,omitempty"`
	AutostartError   string                          `json:"autostart_error,omitempty"`
	AvailableConfigs []config.ConfigEntry            `json:"available_configs,omitempty"`
}

// HealthCheckItem describes one backend subsystem check result.
type HealthCheckItem struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// BackendHealthStatus summarizes trecta backend readiness and runtime subsystems
// via GET /api/v1/health and Inspector Health checks.
type BackendHealthStatus struct {
	Healthy         bool              `json:"healthy"`
	PID             int               `json:"pid"`
	OS              string            `json:"os"`
	Arch            string            `json:"arch"`
	Mode            string            `json:"mode"`
	Listeners       []string          `json:"listeners,omitempty"`
	TUNActive       bool              `json:"tun_active"`
	TUNEnabled      bool              `json:"tun_enabled"`
	TUNError        string            `json:"tun_error,omitempty"`
	SysProxyActive  bool              `json:"sysproxy_active"`
	SysProxyEnabled bool              `json:"sysproxy_enabled"`
	SysProxyError   string            `json:"sysproxy_error,omitempty"`
	UptimeSeconds   int64             `json:"uptime_seconds"`
	Checks          []HealthCheckItem `json:"checks,omitempty"`
}

// RoutesSnapshot describes active routing, SSRF, outbound configuration,
// and runtime mode indicators exposed via GET /api/v1/routes and consumed by the TUI.
type RoutesSnapshot struct {
	Mode            string                            `json:"mode"`
	DefaultOutbound string                            `json:"default_outbound"`
	SSRF            trectacore.SSRFConfig             `json:"ssrf"`
	Geo             trectacore.GeoConfig              `json:"geo,omitempty"`
	GeoStats        *geo.Stats                        `json:"geo_stats,omitempty"`
	Routes            []trectacore.RouteConfig          `json:"routes"`
	RouteGroups       []trectacore.RouteGroupConfig     `json:"route_groups,omitempty"`
	RuleProfiles      []trectacore.RuleProfileConfig    `json:"rule_profiles,omitempty"`
	ActiveRuleProfile string                            `json:"active_rule_profile,omitempty"`
	Outbounds         []trectacore.OutboundConfig       `json:"outbounds"`
	GroupStatuses   map[string]pool.PoolStatus        `json:"group_statuses,omitempty"`
	Subjects        []trectacore.SubjectConfig        `json:"subjects,omitempty"`
	Diagram         map[string]config.DiagramNodePos  `json:"diagram,omitempty"`
	SysProxy        bool                              `json:"sysproxy"`
	TUN             bool                              `json:"tun"`
	MITM            bool                              `json:"mitm"`
	VCRMode         string                            `json:"vcr_mode,omitempty"`
	Listeners       []string                          `json:"listeners,omitempty"`
	Latencies       map[string]trectacore.ProbeResult `json:"latencies,omitempty"`
	ActiveProbe     *trectacore.ProbeResult           `json:"active_probe,omitempty"`
}

// GeoStatusResponse combines disk/cache GeoIP/GeoSite status with live engine stats.
type GeoStatusResponse struct {
	geomgr.StatusResult
	LiveStats *geo.Stats `json:"live_stats,omitempty"`
}

// GeoUpdateResponse summarizes a geo database update alongside refreshed status and stats.
type GeoUpdateResponse struct {
	GeoStatusResponse
	Update geomgr.UpdateResult `json:"update"`
}

// DaemonLogAttr holds a formatted key/value slog attribute.
type DaemonLogAttr struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// DaemonLogEntry serializes one structured log record from the daemon ring buffer.
type DaemonLogEntry struct {
	Seq     uint64          `json:"seq"`
	Time    time.Time       `json:"time"`
	Level   int             `json:"level"`
	Module  string          `json:"module,omitempty"`
	Message string          `json:"message"`
	Attrs   []DaemonLogAttr `json:"attrs,omitempty"`
}

// DaemonLogsResponse is returned by GET /api/v1/logs.
type DaemonLogsResponse struct {
	Seq     uint64           `json:"seq"`
	Records []DaemonLogEntry `json:"records,omitempty"`
}

type logsQuery struct {
	AfterSeq uint64 `query:"after_seq"`
	Limit    int    `query:"limit"`
}

type connectionsQuery struct {
	Limit int `query:"limit"`
}

// Daemon wraps trectacore.Engine as a flecta lifecycle component and web.Routable.
type Daemon struct {
	engine      *trectacore.Engine
	bus         *events.Bus
	log         *slog.Logger
	listenAddrs []string
	adminAddr   string
	configPath  string
	envPath     string
	envExplicit bool
	vcrStore    corevcr.Store
	sysMgr      *sysproxy.Manager
	autoMgr     *autostart.Manager

	mu               sync.Mutex
	cfg              *trectacore.Config
	diagram          map[string]config.DiagramNodePos
	configVer        atomic.Uint64
	probeVer         atomic.Uint64
	listeners        []net.Listener
	tunRunner        *tun.Runner
	sysProxyOwned    bool
	lastSysProxyErr  string
	lastTUNErr       string
	lastAutostartErr string
	shuttingDown     bool
	startedAt        time.Time
	runCtx           context.Context
	cancel           context.CancelFunc
	wg               sync.WaitGroup
	adminToken          string
	shutdownToken       string
	shutdownFn          func()
	allowedExtensionIDs []string
	logBuf              *fgui.LogBuffer
	metricsReg       *metrics.Registry

	probeMu       sync.RWMutex
	lastProbe     trectacore.ProbeResult
	latencies     map[string]trectacore.ProbeResult
	subMu         sync.Mutex
	subStatuses   []sub.Status
	subWakeCh     chan struct{}
	subHTTPClient *http.Client
}

// New constructs a Daemon from cfg (or DefaultConfig if nil) and registers it
// with the flecta event bus and logger.
func New(opts Options, bus *events.Bus, log *slog.Logger) (*Daemon, error) {
	cfg := opts.Config
	if cfg == nil {
		cfg = trectacore.DefaultConfig()
	} else {
		copied := *cfg
		copied.Geo = cloneGeoConfig(cfg.Geo)
		cfg = &copied
	}
	geomgr.ApplyDefaultGeoPaths(cfg)
	if log == nil {
		log = slog.Default()
	}
	if opts.SysProxy {
		cfg.SysProxy.Enabled = true
	}
	if opts.TUN {
		cfg.TUN.Enabled = true
	}
	if opts.MITM {
		cfg.MITM.Enabled = true
	}
	if opts.VCRMode != "" {
		cfg.VCR.Mode = opts.VCRMode
	}
	if opts.VCRDB != "" {
		cfg.VCR.DBPath = opts.VCRDB
	}

	var listenAddrs []string
	if opts.ListenOverride && strings.TrimSpace(opts.ListenAddr) != "" {
		listenAddrs = []string{strings.TrimSpace(opts.ListenAddr)}
	} else {
		for _, ln := range cfg.Listeners {
			if a := strings.TrimSpace(ln.Listen); a != "" {
				listenAddrs = append(listenAddrs, a)
			}
		}
		if len(listenAddrs) == 0 {
			addr := strings.TrimSpace(opts.ListenAddr)
			if addr == "" {
				addr = "127.0.0.1:8080"
			}
			listenAddrs = []string{addr}
		}
	}

	var engOpts []trectacore.Option
	reg := presets.DefaultRegistry()
	xtransports.RegisterAll(reg)
	engOpts = append(engOpts, trectacore.WithTransportRegistry(reg), presets.WithProcessAttribution())
	if strings.TrimSpace(cfg.ControlAPIAddr) == "" && strings.TrimSpace(opts.AdminAddr) != "" {
		cfg.ControlAPIAddr = strings.TrimSpace(opts.AdminAddr)
	}
	var vcrStore corevcr.Store
	if cfg.VCR.DBPath != "" && cfg.VCR.Mode != "" && !strings.EqualFold(cfg.VCR.Mode, "off") {
		sq, err := ivcr.OpenSQLite(context.Background(), cfg.VCR.DBPath)
		if err != nil {
			return nil, fmt.Errorf("daemon: open vcr sqlite: %w", err)
		}
		vcrStore = corevcr.NewRedactingStore(sq)
		engOpts = append(engOpts, trectacore.WithVCRStore(vcrStore))
	}
	inReg := presets.DefaultInboundRegistry()
	xtransports.RegisterInboundAll(inReg)
	engOpts = append(engOpts, trectacore.WithInboundRegistry(inReg))
	if cfg.MITM.Enabled {
		caObj, err := ca.LoadOrCreate(cfg.MITM.CertPath, cfg.MITM.KeyPath)
		if err != nil {
			if vcrStore != nil {
				_ = vcrStore.Close()
			}
			return nil, fmt.Errorf("daemon: init mitm ca: %w", err)
		}
		engOpts = append(engOpts, trectacore.WithMITMCA(caObj))
	}

	eng, err := trectacore.New(cfg, engOpts...)
	if err != nil {
		if vcrStore != nil {
			_ = vcrStore.Close()
		}
		return nil, fmt.Errorf("daemon: init trectacore: %w", err)
	}

	autoMgr := opts.AutostartManager
	if autoMgr == nil {
		autoMgr = autostart.NewManager()
	}

	return &Daemon{
		engine:        eng,
		bus:           bus,
		log:           log,
		listenAddrs:   listenAddrs,
		adminAddr:     strings.TrimSpace(opts.AdminAddr),
		configPath:    opts.ConfigPath,
		envPath:       opts.EnvPath,
		envExplicit:   opts.EnvExplicit,
		vcrStore:      vcrStore,
		sysMgr:        sysproxy.NewManager(""),
		autoMgr:       autoMgr,
		cfg:           cfg,
		startedAt:     time.Now(),
		diagram:       config.LoadDiagramLayout(opts.ConfigPath),
		latencies:     make(map[string]trectacore.ProbeResult),
		subStatuses:   syncSubStatuses(nil, cfg.Subscriptions),
		subWakeCh:     make(chan struct{}, 1),
		adminToken:          strings.TrimSpace(opts.AdminToken),
		shutdownToken:       opts.ShutdownToken,
		shutdownFn:          opts.ShutdownFunc,
		allowedExtensionIDs: append([]string(nil), opts.AllowedExtensionIDs...),
		logBuf:              opts.LogBuffer,
		metricsReg:    opts.Metrics,
	}, nil
}

// SetShutdownFunc registers the callback triggered by POST /api/v1/shutdown.
func (d *Daemon) SetShutdownFunc(fn func()) {
	d.mu.Lock()
	d.shutdownFn = fn
	d.mu.Unlock()
}

// SetLogBuffer attaches a GoatUI slog ring buffer exposed via GET /api/v1/logs.
func (d *Daemon) SetLogBuffer(buf *fgui.LogBuffer) {
	if buf == nil {
		return
	}
	d.mu.Lock()
	d.logBuf = buf
	d.mu.Unlock()
}

// SetMetricsRegistry attaches flecta's metrics registry exposed via GET /api/v1/inspector.
func (d *Daemon) SetMetricsRegistry(reg *metrics.Registry) {
	if reg == nil {
		return
	}
	d.mu.Lock()
	d.metricsReg = reg
	d.mu.Unlock()
}

// Engine returns the underlying trectacore.Engine.
func (d *Daemon) Engine() *trectacore.Engine { return d.engine }

// Snapshot returns current engine telemetry counters.
func (d *Daemon) Snapshot() trectacore.StatsSnapshot { return d.engine.Snapshot() }

// Config returns the active trectacore.Config.
func (d *Daemon) Config() *trectacore.Config {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cfg
}

// ConfigVersion returns a monotonically increasing revision bumped whenever
// active config, routes, settings, listeners, SysProxy, or TUN state changes.
func (d *Daemon) ConfigVersion() uint64 { return d.configVer.Load() }

func cloneGeoConfig(src trectacore.GeoConfig) trectacore.GeoConfig {
	out := src
	if src.ResolveForGeoIP != nil {
		v := *src.ResolveForGeoIP
		out.ResolveForGeoIP = &v
	}
	return out
}

func (d *Daemon) geoStatsPtr() *geo.Stats {
	if d.engine == nil {
		return nil
	}
	if gs, ok := d.engine.GeoStats(); ok {
		return &gs
	}
	return nil
}

func cloneDiagram(src map[string]config.DiagramNodePos) map[string]config.DiagramNodePos {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]config.DiagramNodePos, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func cloneRouteGroups(src []trectacore.RouteGroupConfig) []trectacore.RouteGroupConfig {
	if src == nil {
		return nil
	}
	out := make([]trectacore.RouteGroupConfig, len(src))
	for i, g := range src {
		g.Routes = append([]trectacore.RouteConfig(nil), g.Routes...)
		out[i] = g
	}
	return out
}

func cloneRuleProfiles(src []trectacore.RuleProfileConfig) []trectacore.RuleProfileConfig {
	if src == nil {
		return nil
	}
	out := make([]trectacore.RuleProfileConfig, len(src))
	for i, p := range src {
		p.EnabledGroups = append([]string(nil), p.EnabledGroups...)
		if p.GroupOutbounds != nil {
			m := make(map[string]string, len(p.GroupOutbounds))
			for k, v := range p.GroupOutbounds {
				m[k] = v
			}
			p.GroupOutbounds = m
		}
		out[i] = p
	}
	return out
}

// RoutesInfo returns a snapshot of active routes, SSRF policy, and outbounds.
func (d *Daemon) RoutesInfo() RoutesSnapshot {
	d.mu.Lock()
	cfg := d.cfg
	diagram := cloneDiagram(d.diagram)
	tunActive := d.tunRunner != nil
	sysOwned := d.sysProxyOwned
	d.mu.Unlock()
	if cfg == nil {
		return RoutesSnapshot{}
	}
	sysActive := sysOwned || cfg.SysProxy.Enabled
	if st, err := d.sysMgr.Status(); err == nil {
		sysActive = st.Enabled
	}
	obs := make([]trectacore.OutboundConfig, len(cfg.Outbounds))
	for i, ob := range cfg.Outbounds {
		if ob.Password != "" {
			ob.Password = "***"
		}
		if ob.Bearer != "" {
			ob.Bearer = "***"
		}
		if ob.PrivateKey != "" {
			ob.PrivateKey = "***"
		}
		if ob.Passphrase != "" {
			ob.Passphrase = "***"
		}
		if ob.PreSharedKey != "" {
			ob.PreSharedKey = "***"
		}
		if ob.UUID != "" {
			ob.UUID = "***"
		}
		obs[i] = ob
	}

	d.probeMu.RLock()
	var lats map[string]trectacore.ProbeResult
	if len(d.latencies) > 0 {
		lats = make(map[string]trectacore.ProbeResult, len(d.latencies))
		for k, v := range d.latencies {
			lats[k] = v
		}
	}
	var activeProbe *trectacore.ProbeResult
	if d.lastProbe.Outbound != "" {
		cp := d.lastProbe
		activeProbe = &cp
	}
	d.probeMu.RUnlock()

	return RoutesSnapshot{
		Mode:              d.engine.Mode(),
		DefaultOutbound:   cfg.DefaultOutbound,
		SSRF:              cfg.SSRF,
		Geo:               cloneGeoConfig(cfg.Geo),
		GeoStats:          d.geoStatsPtr(),
		Routes:            append([]trectacore.RouteConfig(nil), cfg.Routes...),
		RouteGroups:       cloneRouteGroups(cfg.RouteGroups),
		RuleProfiles:      cloneRuleProfiles(cfg.RuleProfiles),
		ActiveRuleProfile: cfg.ActiveRuleProfile,
		Outbounds:         obs,
		GroupStatuses:   d.engine.GroupStatuses(),
		Subjects:        append([]trectacore.SubjectConfig(nil), cfg.Subjects...),
		Diagram:         diagram,
		SysProxy:        sysActive,
		TUN:             tunActive || cfg.TUN.Enabled,
		MITM:            cfg.MITM.Enabled,
		VCRMode:         cfg.VCR.Mode,
		Listeners:       d.Addrs(),
		Latencies:       lats,
		ActiveProbe:     activeProbe,
	}
}

// ToggleSysProxy enables or restores the OS system proxy for the primary listener.
func (d *Daemon) ToggleSysProxy(enable bool) (bool, error) {
	if enable {
		addr := d.Addr()
		if addr == "" {
			return false, errors.New("daemon: listener not active")
		}
		var bypass []string
		if cfg := d.Config(); cfg != nil {
			bypass = cfg.SysProxy.Bypass
		}
		if err := d.sysMgr.Enable(addr, bypass); err != nil {
			d.mu.Lock()
			d.lastSysProxyErr = err.Error()
			d.mu.Unlock()
			return false, err
		}
		d.mu.Lock()
		d.sysProxyOwned = true
		d.lastSysProxyErr = ""
		d.mu.Unlock()
	} else {
		if err := d.sysMgr.Restore(); err != nil {
			d.mu.Lock()
			d.lastSysProxyErr = err.Error()
			d.mu.Unlock()
			return false, err
		}
		d.mu.Lock()
		d.sysProxyOwned = false
		d.lastSysProxyErr = ""
		d.mu.Unlock()
	}
	d.configVer.Add(1)
	st, err := d.sysMgr.Status()
	if err != nil {
		return enable, nil
	}
	return st.Enabled, nil
}

// SaveRoutesOverride writes the active routing/SSRF/outbound and settings
// overrides to the sidecar override file without touching secrets in YAML.
func (d *Daemon) SaveRoutesOverride() (string, error) {
	d.mu.Lock()
	cfg := d.cfg
	cfgPath := d.configPath
	diagramCopy := cloneDiagram(d.diagram)
	d.mu.Unlock()
	if cfg == nil {
		return "", errors.New("daemon: nil config")
	}
	ssrfCopy := trectacore.SSRFConfig{
		DenyPrivateNetworks: cfg.SSRF.DenyPrivateNetworks,
		AllowCIDRs:          append([]string(nil), cfg.SSRF.AllowCIDRs...),
		DenyCIDRs:           append([]string(nil), cfg.SSRF.DenyCIDRs...),
	}
	dnsCopy := trectacore.DNSConfig{
		DefaultUpstreams: append([]string(nil), cfg.DNS.DefaultUpstreams...),
		Rules:            append([]trectacore.DNSRuleConfig(nil), cfg.DNS.Rules...),
		MinTTL:           cfg.DNS.MinTTL,
		MaxTTL:           cfg.DNS.MaxTTL,
		QueryTimeout:     cfg.DNS.QueryTimeout,
		DoHUseGET:        cfg.DNS.DoHUseGET,
	}
	mitmCopy := trectacore.MITMConfig{
		Enabled:         cfg.MITM.Enabled,
		CertPath:        cfg.MITM.CertPath,
		KeyPath:         cfg.MITM.KeyPath,
		BypassDomains:   append([]string(nil), cfg.MITM.BypassDomains...),
		BypassSuffixes:  append([]string(nil), cfg.MITM.BypassSuffixes...),
		MaxCaptureBytes: cfg.MITM.MaxCaptureBytes,
	}
	vcrCopy := cfg.VCR
	tunCopy := trectacore.TUNConfig{
		Enabled:       cfg.TUN.Enabled,
		Name:          cfg.TUN.Name,
		MTU:           cfg.TUN.MTU,
		Addr:          cfg.TUN.Addr,
		DNS:           cfg.TUN.DNS,
		ExcludeCIDRs:  append([]string(nil), cfg.TUN.ExcludeCIDRs...),
		BypassDomains: append([]string(nil), cfg.TUN.BypassDomains...),
		FakeIPPrefix:  cfg.TUN.FakeIPPrefix,
	}
	sysCopy := trectacore.SysProxyConfig{
		Enabled: cfg.SysProxy.Enabled,
		Bypass:  append([]string(nil), cfg.SysProxy.Bypass...),
	}
	latencyCopy := cfg.LatencyTest
	geoCopy := cloneGeoConfig(cfg.Geo)
	subsCopy := append([]trectacore.SubscriptionConfig(nil), cfg.Subscriptions...)
	chaosDisabled := cfg.Chaos.Disabled
	dialTimeout := cfg.DialTimeout
	idleTimeout := cfg.IdleTimeout
	ringSize := cfg.RingBufferSize

	ov := config.RoutesOverride{
		Mode:              d.engine.Mode(),
		DefaultOutbound:   cfg.DefaultOutbound,
		SSRF:              &ssrfCopy,
		Routes:            append([]trectacore.RouteConfig(nil), cfg.Routes...),
		RouteGroups:       cloneRouteGroups(cfg.RouteGroups),
		RuleProfiles:      cloneRuleProfiles(cfg.RuleProfiles),
		ActiveRuleProfile: cfg.ActiveRuleProfile,
		Outbounds:         append([]trectacore.OutboundConfig(nil), cfg.Outbounds...),
		Geo:             &geoCopy,
		DNS:             &dnsCopy,
		MITM:            &mitmCopy,
		VCR:             &vcrCopy,
		TUN:             &tunCopy,
		SysProxy:        &sysCopy,
		LatencyTest:     &latencyCopy,
		Subscriptions:   subsCopy,
		Diagram:         diagramCopy,
		ChaosDisabled:   &chaosDisabled,
		DialTimeout:     &dialTimeout,
		IdleTimeout:     &idleTimeout,
		RingBufferSize:  &ringSize,
		Listeners:       append([]trectacore.ListenerConfig(nil), cfg.Listeners...),
	}
	if err := config.SaveRoutesOverride(cfgPath, ov); err != nil {
		return "", err
	}
	return config.OverridePath(cfgPath), nil
}

// SettingsInfo returns a copy of all runtime settings and mode states.
func (d *Daemon) SettingsInfo() SettingsSnapshot {
	d.mu.Lock()
	cfg := d.cfg
	cfgPath := d.configPath
	envPath := d.envPath
	tunActive := d.tunRunner != nil
	sysOwned := d.sysProxyOwned
	sysErr := d.lastSysProxyErr
	tunErr := d.lastTUNErr
	d.mu.Unlock()
	if cfg == nil {
		cfg = trectacore.DefaultConfig()
	}

	outNames := make([]string, 0, len(cfg.Outbounds)+1)
	for _, ob := range cfg.Outbounds {
		if ob.Name != "" && !slices.Contains(outNames, ob.Name) {
			outNames = append(outNames, ob.Name)
		}
	}
	if !slices.Contains(outNames, "direct") {
		outNames = append(outNames, "direct")
	}
	if !slices.Contains(outNames, "block") {
		outNames = append(outNames, "block")
	}

	sysActive := sysOwned
	if st, err := d.sysMgr.Status(); err == nil {
		sysActive = st.Enabled || sysOwned
	}

	d.mu.Lock()
	autoErr := d.lastAutostartErr
	d.mu.Unlock()
	var autoEnabled bool
	var autoBackend, autoTarget string
	if d.autoMgr != nil {
		if st, err := d.autoMgr.Status(); err == nil {
			autoEnabled = st.Enabled
			autoBackend = st.Backend
			autoTarget = st.Target
		} else {
			autoBackend = st.Backend
			if autoErr == "" && !errors.Is(err, autostart.ErrUnsupported) {
				autoErr = err.Error()
			}
		}
	}

	sysCopy := cfg.SysProxy
	sysCopy.Enabled = sysActive
	tunCopy := cfg.TUN
	tunCopy.Enabled = tunActive

	return SettingsSnapshot{
		ConfigPath:      cfgPath,
		OverridePath:    config.OverridePath(cfgPath),
		EnvPath:         envPath,
		Mode:            d.engine.Mode(),
		Listeners:       redactListeners(cfg.Listeners),
		DefaultOutbound: cfg.DefaultOutbound,
		SSRF: trectacore.SSRFConfig{
			DenyPrivateNetworks: cfg.SSRF.DenyPrivateNetworks,
			AllowCIDRs:          append([]string(nil), cfg.SSRF.AllowCIDRs...),
			DenyCIDRs:           append([]string(nil), cfg.SSRF.DenyCIDRs...),
		},
		Geo:      cloneGeoConfig(cfg.Geo),
		GeoStats: d.geoStatsPtr(),
		DNS: trectacore.DNSConfig{
			DefaultUpstreams: append([]string(nil), cfg.DNS.DefaultUpstreams...),
			Rules:            append([]trectacore.DNSRuleConfig(nil), cfg.DNS.Rules...),
			MinTTL:           cfg.DNS.MinTTL,
			MaxTTL:           cfg.DNS.MaxTTL,
			QueryTimeout:     cfg.DNS.QueryTimeout,
			DoHUseGET:        cfg.DNS.DoHUseGET,
		},
		MITM: trectacore.MITMConfig{
			Enabled:         cfg.MITM.Enabled,
			CertPath:        cfg.MITM.CertPath,
			KeyPath:         cfg.MITM.KeyPath,
			BypassDomains:   append([]string(nil), cfg.MITM.BypassDomains...),
			BypassSuffixes:  append([]string(nil), cfg.MITM.BypassSuffixes...),
			MaxCaptureBytes: cfg.MITM.MaxCaptureBytes,
		},
		VCR: cfg.VCR,
		TUN: trectacore.TUNConfig{
			Enabled:       tunCopy.Enabled,
			Name:          cfg.TUN.Name,
			MTU:           cfg.TUN.MTU,
			Addr:          cfg.TUN.Addr,
			DNS:           cfg.TUN.DNS,
			ExcludeCIDRs:  append([]string(nil), cfg.TUN.ExcludeCIDRs...),
			BypassDomains: append([]string(nil), cfg.TUN.BypassDomains...),
			FakeIPPrefix:  cfg.TUN.FakeIPPrefix,
		},
		SysProxy: trectacore.SysProxyConfig{
			Enabled: sysCopy.Enabled,
			Bypass:  append([]string(nil), cfg.SysProxy.Bypass...),
		},
		LatencyTest:      cfg.LatencyTest,
		Subscriptions:    append([]trectacore.SubscriptionConfig(nil), cfg.Subscriptions...),
		SubStatuses:      d.SubStatuses(),
		ChaosDisabled:    cfg.Chaos.Disabled,
		ChaosRulesCount:  len(cfg.Chaos.Rules),
		DialTimeout:      cfg.DialTimeout,
		IdleTimeout:      cfg.IdleTimeout,
		RingBufferSize:   cfg.RingBufferSize,
		OutboundNames:    outNames,
		TUNActive:        tunActive,
		SysProxyActive:   sysActive,
		TUNError:         tunErr,
		SysProxyError:    sysErr,
		AutostartEnabled: autoEnabled,
		AutostartBackend: autoBackend,
		AutostartTarget:  autoTarget,
		AutostartError:   autoErr,
		AvailableConfigs: config.DiscoverConfigs(cfgPath),
	}
}

func (d *Daemon) autostartOptions() autostart.Options {
	exe, _ := os.Executable()
	envPath := ""
	if d.envExplicit {
		envPath = d.envPath
	}
	return autostart.Options{
		BinaryPath: exe,
		ConfigPath: d.configPath,
		EnvPath:    envPath,
		AdminAddr:  d.adminAddr,
	}
}

// ToggleAutostart enables or disables OS autostart for `trecta serve` on Windows/Linux
// and returns the refreshed SettingsSnapshot.
func (d *Daemon) ToggleAutostart(enable bool) (SettingsSnapshot, error) {
	if d.autoMgr == nil {
		return d.SettingsInfo(), autostart.ErrUnsupported
	}
	var err error
	if enable {
		err = d.autoMgr.Enable(d.autostartOptions())
	} else {
		err = d.autoMgr.Disable()
	}
	d.mu.Lock()
	if err != nil {
		d.lastAutostartErr = err.Error()
	} else {
		d.lastAutostartErr = ""
	}
	d.mu.Unlock()
	d.configVer.Add(1)
	snap := d.SettingsInfo()
	if err != nil {
		return snap, err
	}
	return snap, nil
}

// SetMode normalizes and switches the active routing mode, persists overrides,
// and bumps ConfigVersion.
func (d *Daemon) SetMode(mode string) error {
	norm, err := trectacore.NormalizeMode(mode)
	if err != nil {
		return err
	}
	if err := d.engine.SetMode(norm); err != nil {
		return err
	}
	d.mu.Lock()
	if d.cfg != nil {
		copied := *d.cfg
		copied.Mode = norm
		d.cfg = &copied
	}
	hasConfigPath := d.configPath != ""
	d.mu.Unlock()
	if hasConfigPath {
		if _, err := d.SaveRoutesOverride(); err != nil {
			return err
		}
	}
	d.configVer.Add(1)
	return nil
}

// SetGroupSelected switches the selected member of a proxy group/pool, persists
// overrides, and bumps ConfigVersion.
func (d *Daemon) SetGroupSelected(group, member string) error {
	if err := d.engine.SetGroupSelected(group, member); err != nil {
		return err
	}
	d.mu.Lock()
	if d.cfg != nil {
		copied := *d.cfg
		obs := append([]trectacore.OutboundConfig(nil), d.cfg.Outbounds...)
		for i := range obs {
			if obs[i].Name == group && obs[i].Pool != nil {
				poolCopy := *obs[i].Pool
				poolCopy.Selected = member
				obs[i].Pool = &poolCopy
				break
			}
		}
		copied.Outbounds = obs
		d.cfg = &copied
	}
	hasConfigPath := d.configPath != ""
	d.mu.Unlock()
	if hasConfigPath {
		if _, err := d.SaveRoutesOverride(); err != nil {
			return err
		}
	}
	d.configVer.Add(1)
	return nil
}

// BenchmarkGroup probes all members of groupName using configured probe URLs
// and bumps ProbeVersion so subscribers refresh.
func (d *Daemon) BenchmarkGroup(ctx context.Context, groupName string) (trectacore.GroupBenchmarkResult, error) {
	return d.BenchmarkGroupURL(ctx, groupName, "")
}

// BenchmarkGroupURL probes all members of groupName against targetURL (falling
// back to cfg.LatencyTest.URL when targetURL is empty).
func (d *Daemon) BenchmarkGroupURL(ctx context.Context, groupName, targetURL string) (trectacore.GroupBenchmarkResult, error) {
	cfg := d.Config()
	if cfg == nil {
		cfg = trectacore.DefaultConfig()
	}
	probeURL := strings.TrimSpace(targetURL)
	if probeURL == "" {
		probeURL = cfg.LatencyTest.URL
	}
	res, err := d.engine.BenchmarkGroup(ctx, groupName, probeURL, cfg.LatencyTest.GeoURL)
	if err != nil {
		return res, err
	}
	d.probeMu.Lock()
	if d.latencies == nil {
		d.latencies = make(map[string]trectacore.ProbeResult)
	}
	for _, r := range res.Results {
		if r.Outbound != "" {
			d.latencies[r.Outbound] = r
		}
	}
	d.probeMu.Unlock()
	d.probeVer.Add(1)
	return res, nil
}

// ExplainRoute evaluates authorization and routing for in without dialing.
func (d *Daemon) ExplainRoute(in router.Input) trectacore.RouteExplanation {
	return d.engine.ExplainRoute(in)
}

// CheckLeaks probes direct vs active proxy exit IPs to detect potential leaks.
func (d *Daemon) CheckLeaks(ctx context.Context, _ string) (trectacore.LeakCheckResult, error) {
	return d.engine.CheckLeaks(ctx), nil
}

// SetDiagramLayout stores the visual routing diagram node positions, persists
// overrides, and bumps ConfigVersion.
func (d *Daemon) SetDiagramLayout(layout map[string]config.DiagramNodePos) error {
	cloned := cloneDiagram(layout)
	d.mu.Lock()
	d.diagram = cloned
	hasConfigPath := d.configPath != ""
	d.mu.Unlock()
	if hasConfigPath {
		if _, err := d.SaveRoutesOverride(); err != nil {
			return err
		}
	}
	d.configVer.Add(1)
	return nil
}

// InstallUserCA initializes trecta's local MITM Root CA (if absent) and installs
// it into the Windows user Trusted Root store.
func (d *Daemon) InstallUserCA() (string, error) {
	d.mu.Lock()
	cfg := d.cfg
	d.mu.Unlock()

	var certPath, keyPath string
	if cfg != nil {
		certPath = cfg.MITM.CertPath
		keyPath = cfg.MITM.KeyPath
	}
	if certPath == "" || keyPath == "" {
		certPath, keyPath = ca.DefaultPaths("")
	}
	caObj, err := ca.Init(certPath, keyPath)
	if err != nil {
		return "", err
	}
	if err := ca.InstallUserRoot(certPath); err != nil {
		return "", err
	}
	d.engine.SetMITMCA(caObj)
	return certPath, nil
}

// ApplySettingsUpdate applies runtime mode switches and configuration updates
// onto the live Daemon, starting/stopping SysProxy, TUN, MITM, and VCR cleanly.
func (d *Daemon) ApplySettingsUpdate(patch SettingsSnapshot) error {
	d.mu.Lock()
	base := d.cfg
	tunWasRunning := d.tunRunner != nil
	sysOwned := d.sysProxyOwned
	running := len(d.listeners) > 0
	oldListenAddrs := append([]string(nil), d.listenAddrs...)
	d.mu.Unlock()
	if base == nil {
		base = trectacore.DefaultConfig()
	}

	next := *base
	if len(patch.Listeners) > 0 {
		next.Listeners = mergeListenerSecrets(patch.Listeners, base.Listeners)
	}
	if strings.TrimSpace(patch.DefaultOutbound) != "" {
		next.DefaultOutbound = strings.TrimSpace(patch.DefaultOutbound)
	}
	next.SSRF = trectacore.SSRFConfig{
		DenyPrivateNetworks: patch.SSRF.DenyPrivateNetworks,
		AllowCIDRs:          append([]string(nil), patch.SSRF.AllowCIDRs...),
		DenyCIDRs:           append([]string(nil), patch.SSRF.DenyCIDRs...),
	}
	if patch.Geo != (trectacore.GeoConfig{}) {
		next.Geo = cloneGeoConfig(patch.Geo)
	} else {
		next.Geo = cloneGeoConfig(base.Geo)
	}
	next.DNS = trectacore.DNSConfig{
		DefaultUpstreams: append([]string(nil), patch.DNS.DefaultUpstreams...),
		Rules:            append([]trectacore.DNSRuleConfig(nil), patch.DNS.Rules...),
		MinTTL:           patch.DNS.MinTTL,
		MaxTTL:           patch.DNS.MaxTTL,
		QueryTimeout:     patch.DNS.QueryTimeout,
		DoHUseGET:        patch.DNS.DoHUseGET,
	}
	next.MITM = trectacore.MITMConfig{
		Enabled:         patch.MITM.Enabled,
		CertPath:        patch.MITM.CertPath,
		KeyPath:         patch.MITM.KeyPath,
		BypassDomains:   append([]string(nil), patch.MITM.BypassDomains...),
		BypassSuffixes:  append([]string(nil), patch.MITM.BypassSuffixes...),
		MaxCaptureBytes: patch.MITM.MaxCaptureBytes,
	}
	next.VCR = patch.VCR
	next.TUN = trectacore.TUNConfig{
		Enabled:       patch.TUN.Enabled,
		Name:          patch.TUN.Name,
		MTU:           patch.TUN.MTU,
		Addr:          patch.TUN.Addr,
		DNS:           patch.TUN.DNS,
		ExcludeCIDRs:  append([]string(nil), patch.TUN.ExcludeCIDRs...),
		BypassDomains: append([]string(nil), patch.TUN.BypassDomains...),
		FakeIPPrefix:  patch.TUN.FakeIPPrefix,
	}
	next.SysProxy = trectacore.SysProxyConfig{
		Enabled: patch.SysProxy.Enabled,
		Bypass:  append([]string(nil), patch.SysProxy.Bypass...),
	}
	if patch.LatencyTest.URL != "" || patch.LatencyTest.GeoURL != "" ||
		patch.LatencyTest.Interval != 0 || patch.LatencyTest.Timeout != 0 {
		next.LatencyTest = patch.LatencyTest
	}
	if patch.Subscriptions != nil {
		next.Subscriptions = append([]trectacore.SubscriptionConfig(nil), patch.Subscriptions...)
	}
	next.Chaos = base.Chaos
	next.Chaos.Disabled = patch.ChaosDisabled
	if patch.DialTimeout > 0 {
		next.DialTimeout = patch.DialTimeout
	}
	if patch.IdleTimeout > 0 {
		next.IdleTimeout = patch.IdleTimeout
	}
	if patch.RingBufferSize > 0 {
		next.RingBufferSize = patch.RingBufferSize
	}

	if err := next.Validate(); err != nil {
		return err
	}

	// Ensure MITM CA is loaded/generated when enabling MITM live.
	if next.MITM.Enabled {
		caObj, err := ca.LoadOrCreate(next.MITM.CertPath, next.MITM.KeyPath)
		if err != nil {
			return fmt.Errorf("daemon: init mitm ca: %w", err)
		}
		d.engine.SetMITMCA(caObj)
	}

	// Open or close persistent VCR SQLite store when VCR mode/path changes.
	vcrMode := strings.ToLower(strings.TrimSpace(next.VCR.Mode))
	if vcrMode != "" && vcrMode != "off" && strings.TrimSpace(next.VCR.DBPath) != "" {
		d.mu.Lock()
		needOpen := d.vcrStore == nil || next.VCR.DBPath != base.VCR.DBPath
		oldVCR := d.vcrStore
		d.mu.Unlock()
		if needOpen {
			sq, err := ivcr.OpenSQLite(context.Background(), next.VCR.DBPath)
			if err != nil {
				return fmt.Errorf("daemon: open vcr sqlite: %w", err)
			}
			redacted := corevcr.NewRedactingStore(sq)
			d.mu.Lock()
			d.vcrStore = redacted
			d.mu.Unlock()
			d.engine.SetVCRStore(redacted)
			if oldVCR != nil {
				_ = oldVCR.Close()
			}
		}
	} else if vcrMode == "" || vcrMode == "off" {
		d.mu.Lock()
		oldVCR := d.vcrStore
		d.vcrStore = nil
		d.mu.Unlock()
		d.engine.SetVCRStore(nil)
		if oldVCR != nil {
			_ = oldVCR.Close()
		}
	}

	if err := d.ReloadConfig(&next); err != nil {
		return err
	}

	// Rebind listeners only if running and the address list actually changed.
	newListenAddrs := listenerAddresses(&next)
	if running && len(newListenAddrs) > 0 && !slices.Equal(oldListenAddrs, newListenAddrs) {
		if err := d.rebindListeners(newListenAddrs); err != nil {
			return err
		}
	}

	// Live Windows System Proxy sync.
	if next.SysProxy.Enabled {
		if running && (!sysOwned || !slices.Equal(base.SysProxy.Bypass, next.SysProxy.Bypass)) {
			if _, err := d.ToggleSysProxy(true); err != nil {
				return fmt.Errorf("daemon: enable sysproxy: %w", err)
			}
		}
	} else if sysOwned {
		if _, err := d.ToggleSysProxy(false); err != nil && !errors.Is(err, sysproxy.ErrUnsupported) {
			return fmt.Errorf("daemon: restore sysproxy: %w", err)
		}
	}

	// Live TUN start / stop / reconfigure.
	if running {
		tunNeedsRestart := next.TUN.Enabled && (!tunWasRunning || !equalTUNConfig(base.TUN, next.TUN))
		if !next.TUN.Enabled && tunWasRunning {
			if err := d.stopTUN(); err != nil {
				return err
			}
		} else if tunNeedsRestart {
			if err := d.stopTUN(); err != nil {
				return err
			}
			if err := d.startTUN(&next); err != nil {
				// Keep config consistent with reality if TUN failed (e.g. missing Admin).
				d.mu.Lock()
				if d.cfg != nil {
					reverted := *d.cfg
					reverted.TUN.Enabled = false
					d.cfg = &reverted
				}
				d.mu.Unlock()
				return err
			}
		}
	}

	return nil
}

func listenerAddresses(cfg *trectacore.Config) []string {
	var addrs []string
	if cfg == nil {
		return addrs
	}
	for _, ln := range cfg.Listeners {
		if a := strings.TrimSpace(ln.Listen); a != "" {
			addrs = append(addrs, a)
		}
	}
	return addrs
}

func equalTUNConfig(a, b trectacore.TUNConfig) bool {
	return a.Name == b.Name &&
		a.MTU == b.MTU &&
		a.Addr == b.Addr &&
		a.DNS == b.DNS &&
		a.FakeIPPrefix == b.FakeIPPrefix &&
		slices.Equal(a.ExcludeCIDRs, b.ExcludeCIDRs) &&
		slices.Equal(a.BypassDomains, b.BypassDomains)
}

// ApplyRoutesUpdate applies updated DefaultOutbound, SSRF, Routes, and Outbounds
// onto a clone of the active configuration and hot-reloads the engine.
// Masked/empty credentials on existing outbounds preserve their stored secrets.
func (d *Daemon) ApplyRoutesUpdate(patch RoutesSnapshot) error {
	d.mu.Lock()
	base := d.cfg
	d.mu.Unlock()
	if base == nil {
		base = trectacore.DefaultConfig()
	}

	next := *base
	next.DefaultOutbound = patch.DefaultOutbound
	next.SSRF = trectacore.SSRFConfig{
		DenyPrivateNetworks: patch.SSRF.DenyPrivateNetworks,
		AllowCIDRs:          append([]string(nil), patch.SSRF.AllowCIDRs...),
		DenyCIDRs:           append([]string(nil), patch.SSRF.DenyCIDRs...),
	}
	if patch.Geo != (trectacore.GeoConfig{}) {
		next.Geo = cloneGeoConfig(patch.Geo)
	} else {
		next.Geo = cloneGeoConfig(base.Geo)
	}
	next.Routes = append([]trectacore.RouteConfig(nil), patch.Routes...)

	if patch.Outbounds != nil {
		existingByName := make(map[string]trectacore.OutboundConfig, len(base.Outbounds))
		for _, ob := range base.Outbounds {
			existingByName[ob.Name] = ob
		}
		merged := make([]trectacore.OutboundConfig, len(patch.Outbounds))
		for i, ob := range patch.Outbounds {
			if prev, ok := existingByName[ob.Name]; ok {
				if ob.Password == "" || ob.Password == "***" {
					ob.Password = prev.Password
				}
				if ob.Bearer == "" || ob.Bearer == "***" {
					ob.Bearer = prev.Bearer
				}
				if ob.PrivateKey == "" || ob.PrivateKey == "***" {
					ob.PrivateKey = prev.PrivateKey
				}
				if ob.Passphrase == "" || ob.Passphrase == "***" {
					ob.Passphrase = prev.Passphrase
				}
				if ob.PreSharedKey == "" || ob.PreSharedKey == "***" {
					ob.PreSharedKey = prev.PreSharedKey
				}
				if ob.UUID == "" || ob.UUID == "***" {
					ob.UUID = prev.UUID
				}
			}
			merged[i] = ob
		}
		next.Outbounds = merged
	}
	if patch.Subjects != nil {
		next.Subjects = append([]trectacore.SubjectConfig(nil), patch.Subjects...)
	}
	if patch.RouteGroups != nil {
		next.RouteGroups = cloneRouteGroups(patch.RouteGroups)
	} else {
		next.RouteGroups = cloneRouteGroups(base.RouteGroups)
	}
	if patch.RuleProfiles != nil {
		next.RuleProfiles = cloneRuleProfiles(patch.RuleProfiles)
	} else {
		next.RuleProfiles = cloneRuleProfiles(base.RuleProfiles)
	}
	if patch.ActiveRuleProfile != "" {
		next.ActiveRuleProfile = patch.ActiveRuleProfile
	}
	if err := next.Validate(); err != nil {
		return err
	}

	return d.ReloadConfig(&next)
}

// ToggleRuleGroup enables or disables a named RouteGroupConfig (and optionally
// updates its outbound), validates, and hot-reloads the engine.
func (d *Daemon) ToggleRuleGroup(groupName string, enabled bool, outbound string) error {
	d.mu.Lock()
	base := d.cfg
	d.mu.Unlock()
	if base == nil {
		base = trectacore.DefaultConfig()
	}

	next := *base
	next.RouteGroups = cloneRouteGroups(base.RouteGroups)
	next.RuleProfiles = cloneRuleProfiles(base.RuleProfiles)

	found := false
	for i := range next.RouteGroups {
		if next.RouteGroups[i].Name == groupName {
			next.RouteGroups[i].Enabled = enabled
			if trimmed := strings.TrimSpace(outbound); trimmed != "" {
				next.RouteGroups[i].Outbound = trimmed
			}
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("daemon: route group %q not found", groupName)
	}
	if err := next.Validate(); err != nil {
		return err
	}
	return d.ReloadConfig(&next)
}

// ActivateRuleProfile applies a named RuleProfileConfig onto a clone of the
// active configuration, validates, and hot-reloads the engine.
func (d *Daemon) ActivateRuleProfile(profileName string) error {
	d.mu.Lock()
	base := d.cfg
	d.mu.Unlock()
	if base == nil {
		base = trectacore.DefaultConfig()
	}

	next := *base
	next.RouteGroups = cloneRouteGroups(base.RouteGroups)
	next.RuleProfiles = cloneRuleProfiles(base.RuleProfiles)

	if err := next.ApplyRuleProfile(profileName); err != nil {
		return err
	}
	if err := next.Validate(); err != nil {
		return err
	}
	return d.ReloadConfig(&next)
}

// ReloadConfig validates and atomically applies cfg to the running engine.
func (d *Daemon) ReloadConfig(cfg *trectacore.Config) error {
	if cfg == nil {
		return errors.New("daemon: nil config")
	}
	copied := *cfg
	copied.Geo = cloneGeoConfig(cfg.Geo)
	geomgr.ApplyDefaultGeoPaths(&copied)
	cfg = &copied

	if err := d.engine.Reload(cfg); err != nil {
		return fmt.Errorf("daemon: reload config: %w", err)
	}
	d.mu.Lock()
	d.cfg = cfg
	d.mu.Unlock()
	d.subMu.Lock()
	d.subStatuses = syncSubStatuses(d.subStatuses, cfg.Subscriptions)
	d.subMu.Unlock()
	d.configVer.Add(1)
	d.probeVer.Add(1)
	d.wakeBackgroundLoop()
	d.log.Info("trecta config reloaded", "routes", len(cfg.Routes), "outbounds", len(cfg.Outbounds))
	return nil
}

// ReloadFromFile reloads configuration from Options.ConfigPath if configured,
// refreshing remote URL configs first if applicable, or re-applies the active
// in-memory configuration.
func (d *Daemon) ReloadFromFile() error {
	if d.configPath != "" {
		if _, err := config.RefreshRemoteConfig(context.Background(), d.configPath); err != nil {
			return err
		}
		explicitEnv := ""
		if d.envExplicit {
			explicitEnv = d.envPath
		}
		if _, _, err := config.LoadDotEnv(explicitEnv, d.configPath); err != nil {
			return err
		}
		cfg, err := config.Load(d.configPath)
		if err != nil {
			return err
		}
		geomgr.ApplyDefaultGeoPaths(cfg)
		return d.ReloadConfig(cfg)
	}
	return d.ReloadConfig(d.Config())
}

// GeoStatus inspects active GeoIP/GeoSite file status alongside live engine statistics.
func (d *Daemon) GeoStatus() GeoStatusResponse {
	d.mu.Lock()
	var cfgCopy *trectacore.Config
	if d.cfg != nil {
		cp := *d.cfg
		cp.Geo = cloneGeoConfig(d.cfg.Geo)
		cfgCopy = &cp
	}
	d.mu.Unlock()
	return GeoStatusResponse{
		StatusResult: geomgr.InspectStatus(cfgCopy),
		LiveStats:    d.geoStatsPtr(),
	}
}

// UpdateGeo downloads and validates GeoIP/GeoSite databases via geomgr.Update,
// updates active config geo paths, and hot-reloads the running engine.
func (d *Daemon) UpdateGeo(ctx context.Context, opts geomgr.UpdateOptions) (GeoUpdateResponse, error) {
	d.mu.Lock()
	var cfgCopy *trectacore.Config
	if d.cfg != nil {
		cp := *d.cfg
		cp.Geo = cloneGeoConfig(d.cfg.Geo)
		cfgCopy = &cp
	}
	d.mu.Unlock()

	upd, err := geomgr.Update(ctx, cfgCopy, opts)
	if err != nil {
		return GeoUpdateResponse{}, err
	}

	d.mu.Lock()
	base := d.cfg
	d.mu.Unlock()
	if base == nil {
		base = trectacore.DefaultConfig()
	}
	next := *base
	next.Geo = cloneGeoConfig(base.Geo)
	if upd.GeoIPPath != "" {
		next.Geo.GeoIPPath = upd.GeoIPPath
	}
	if upd.GeoSitePath != "" {
		next.Geo.GeoSitePath = upd.GeoSitePath
	}
	if err := d.ReloadConfig(&next); err != nil {
		return GeoUpdateResponse{}, err
	}

	return GeoUpdateResponse{
		GeoStatusResponse: d.GeoStatus(),
		Update:            upd,
	}, nil
}

// ListConfigs returns the active config path and discovered configuration files.
func (d *Daemon) ListConfigs() (active string, configs []config.ConfigEntry) {
	d.mu.Lock()
	active = d.configPath
	d.mu.Unlock()
	return active, config.DiscoverConfigs(active)
}

// SwitchConfig resolves targetPath, loads and validates the target configuration,
// applies it to the running engine, updates d.configPath on success, and returns
// the refreshed SettingsSnapshot.
func (d *Daemon) SwitchConfig(targetPath string) (SettingsSnapshot, error) {
	targetPath = strings.TrimSpace(targetPath)
	if targetPath == "" {
		return SettingsSnapshot{}, errors.New("daemon: empty config path")
	}

	d.mu.Lock()
	currentPath := d.configPath
	explicitEnv := ""
	if d.envExplicit {
		explicitEnv = d.envPath
	}
	var allowCIDRs, denyCIDRs []string
	if d.cfg != nil {
		allowCIDRs = append([]string(nil), d.cfg.SSRF.AllowCIDRs...)
		denyCIDRs = append([]string(nil), d.cfg.SSRF.DenyCIDRs...)
	}
	d.mu.Unlock()

	resolvedPath := targetPath
	if config.IsRemoteURL(targetPath) {
		guard, err := ssrf.NewGuard(ssrf.Policy{
			DenyPrivateNetworks: true,
			AllowCIDRs:          allowCIDRs,
			DenyCIDRs:           denyCIDRs,
		})
		if err != nil {
			return SettingsSnapshot{}, fmt.Errorf("daemon: invalid ssrf policy for remote config: %w", err)
		}
		client := &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				DialContext: (&net.Dialer{
					Timeout: 10 * time.Second,
					Control: guard.DialerControl(),
				}).DialContext,
				DisableKeepAlives: true,
			},
		}
		cachedPath, err := config.MaterializeRemoteConfig(context.Background(), targetPath, client)
		if err != nil {
			return SettingsSnapshot{}, err
		}
		resolvedPath = cachedPath
	} else {
		if !filepath.IsAbs(resolvedPath) {
			if _, err := os.Stat(resolvedPath); err != nil {
				matched := ""
				for _, entry := range config.DiscoverConfigs(currentPath) {
					if entry.Name == targetPath || (runtime.GOOS == "windows" && strings.EqualFold(entry.Name, targetPath)) {
						matched = entry.Path
						break
					}
				}
				if matched != "" {
					resolvedPath = matched
				} else if currentPath != "" {
					candidate := filepath.Join(filepath.Dir(currentPath), targetPath)
					if _, err := os.Stat(candidate); err == nil {
						resolvedPath = candidate
					}
				}
			}
		}

		if abs, err := filepath.Abs(resolvedPath); err == nil {
			resolvedPath = abs
		} else {
			resolvedPath = filepath.Clean(resolvedPath)
		}

		if err := validateLocalConfigPath(resolvedPath, currentPath); err != nil {
			return SettingsSnapshot{}, err
		}
	}

	info, err := os.Stat(resolvedPath)
	if err != nil {
		return SettingsSnapshot{}, fmt.Errorf("daemon: config %q: %w", resolvedPath, err)
	}
	if info.IsDir() {
		return SettingsSnapshot{}, fmt.Errorf("daemon: config %q is a directory", resolvedPath)
	}

	if _, _, err := config.LoadDotEnv(explicitEnv, resolvedPath); err != nil {
		return SettingsSnapshot{}, err
	}
	cfg, err := config.Load(resolvedPath)
	if err != nil {
		return SettingsSnapshot{}, err
	}
	geomgr.ApplyDefaultGeoPaths(cfg)
	if err := d.ReloadConfig(cfg); err != nil {
		return SettingsSnapshot{}, err
	}

	d.mu.Lock()
	d.configPath = resolvedPath
	d.mu.Unlock()

	return d.SettingsInfo(), nil
}

// Addr returns the primary bound proxy listener address after Init succeeds.
func (d *Daemon) Addr() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.listeners) == 0 {
		return ""
	}
	return d.listeners[0].Addr().String()
}

// Addrs returns all bound proxy listener addresses after Init succeeds.
func (d *Daemon) Addrs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, 0, len(d.listeners))
	for _, ln := range d.listeners {
		out = append(out, ln.Addr().String())
	}
	return out
}

// Init binds all configured proxy listeners, starts serving traffic, bridges
// events, and optionally enables OS System Proxy and TUN.
func (d *Daemon) Init(ctx context.Context) error {
	listeners := make([]net.Listener, 0, len(d.listenAddrs))
	for _, addr := range d.listenAddrs {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			for _, prev := range listeners {
				_ = prev.Close()
			}
			return fmt.Errorf("daemon: listen %s: %w", addr, err)
		}
		listeners = append(listeners, ln)
	}

	runCtx, cancel := context.WithCancel(context.Background())

	d.mu.Lock()
	d.listeners = listeners
	d.runCtx = runCtx
	d.cancel = cancel
	cfg := d.cfg
	d.mu.Unlock()

	for i, ln := range listeners {
		var lcfg trectacore.ListenerConfig
		if cfg != nil && i < len(cfg.Listeners) && strings.TrimSpace(cfg.Listeners[i].Listen) != "" {
			lcfg = cfg.Listeners[i]
		} else {
			lcfg = trectacore.ListenerConfig{Name: fmt.Sprintf("listener-%d", i+1), Type: "mixed", Listen: ln.Addr().String()}
		}
		d.serveListenerConfig(lcfg, ln)
		d.log.Info("trecta listener started", "addr", ln.Addr().String(), "type", lcfg.Type)
	}

	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.bridgeEvents(runCtx)
	}()

	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.backgroundLoop(runCtx)
	}()

	if cfg != nil && cfg.SysProxy.Enabled && len(listeners) > 0 {
		primary := listeners[0].Addr().String()
		if err := d.sysMgr.Enable(primary, cfg.SysProxy.Bypass); err != nil {
			d.mu.Lock()
			d.lastSysProxyErr = err.Error()
			d.mu.Unlock()
			d.log.Warn("failed to enable OS system proxy", "err", err)
		} else {
			d.mu.Lock()
			d.sysProxyOwned = true
			d.lastSysProxyErr = ""
			d.mu.Unlock()
			d.log.Info("OS system proxy enabled", "addr", primary)
		}
	}

	if cfg != nil && cfg.TUN.Enabled {
		if err := d.startTUN(cfg); err != nil {
			d.mu.Lock()
			d.lastTUNErr = err.Error()
			d.mu.Unlock()
			return err
		}
	}

	return nil
}

func (d *Daemon) serveListenerConfig(lcfg trectacore.ListenerConfig, ln net.Listener) {
	d.wg.Add(1)
	go func(cfg trectacore.ListenerConfig, l net.Listener) {
		defer d.wg.Done()
		if err := d.engine.ServeListener(cfg, l); err != nil && !errors.Is(err, net.ErrClosed) {
			d.log.Error("proxy server exited with error", "addr", l.Addr().String(), "type", cfg.Type, "err", err)
		}
	}(lcfg, ln)
}

func (d *Daemon) rebindListeners(newAddrs []string) error {
	newListeners := make([]net.Listener, 0, len(newAddrs))
	for _, addr := range newAddrs {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			for _, prev := range newListeners {
				_ = prev.Close()
			}
			return fmt.Errorf("daemon: listen %s: %w", addr, err)
		}
		newListeners = append(newListeners, ln)
	}

	d.mu.Lock()
	oldListeners := d.listeners
	d.listeners = newListeners
	d.listenAddrs = append([]string(nil), newAddrs...)
	cfg := d.cfg
	d.mu.Unlock()
	d.configVer.Add(1)

	for _, oldLn := range oldListeners {
		_ = oldLn.Close()
	}
	for i, ln := range newListeners {
		var lcfg trectacore.ListenerConfig
		if cfg != nil && i < len(cfg.Listeners) {
			lcfg = cfg.Listeners[i]
		} else {
			lcfg = trectacore.ListenerConfig{Name: fmt.Sprintf("listener-%d", i+1), Type: "mixed", Listen: ln.Addr().String()}
		}
		d.serveListenerConfig(lcfg, ln)
		d.log.Info("trecta listener bound", "addr", ln.Addr().String(), "type", lcfg.Type)
	}
	return nil
}

func (d *Daemon) startTUN(cfg *trectacore.Config) error {
	d.mu.Lock()
	runCtx := d.runCtx
	d.mu.Unlock()
	if runCtx == nil {
		runCtx = context.Background()
	}

	d.engine.SetBypassIfIndex(trectacore.DetectPhysicalIfIndex())
	excludeCIDRs := collectTUNExcludeCIDRs(runCtx, cfg)
	runner, err := tun.NewRunner(tun.Config{
		Name:          cfg.TUN.Name,
		MTU:           cfg.TUN.MTU,
		Addr:          cfg.TUN.Addr,
		DNS:           cfg.TUN.DNS,
		ExcludeCIDRs:  excludeCIDRs,
		BypassDomains: cfg.TUN.BypassDomains,
		FakeIPPrefix:  cfg.TUN.FakeIPPrefix,
		DNSFallback:   d.engine.DNSResolver(),
	}, d.engine)
	if err != nil {
		d.engine.SetBypassIfIndex(0)
		d.mu.Lock()
		d.lastTUNErr = err.Error()
		d.mu.Unlock()
		return fmt.Errorf("daemon: init tun: %w", err)
	}
	if err := runner.Start(runCtx); err != nil {
		d.engine.SetBypassIfIndex(0)
		d.mu.Lock()
		d.lastTUNErr = err.Error()
		d.mu.Unlock()
		return fmt.Errorf("daemon: start tun: %w", err)
	}
	d.mu.Lock()
	d.tunRunner = runner
	d.lastTUNErr = ""
	d.mu.Unlock()
	d.configVer.Add(1)
	d.log.Info("TUN interface started", "name", cfg.TUN.Name, "addr", cfg.TUN.Addr, "exclude_cidrs", excludeCIDRs)
	return nil
}

func (d *Daemon) stopTUN() error {
	d.mu.Lock()
	tunRunner := d.tunRunner
	d.tunRunner = nil
	d.lastTUNErr = ""
	d.mu.Unlock()
	d.engine.SetBypassIfIndex(0)
	d.configVer.Add(1)
	if tunRunner != nil {
		return tunRunner.Close()
	}
	return nil
}

// Shutdown gracefully drains the proxy engine, restores System Proxy, stops TUN,
// and closes VCR storage.
func (d *Daemon) Shutdown(ctx context.Context) error {
	d.mu.Lock()
	d.shuttingDown = true
	cancel := d.cancel
	tunRunner := d.tunRunner
	d.tunRunner = nil
	sysOwned := d.sysProxyOwned
	d.sysProxyOwned = false
	d.mu.Unlock()

	if cancel != nil {
		cancel()
	}

	var errs []error
	if sysOwned && d.sysMgr != nil {
		if err := d.sysMgr.Restore(); err != nil && !errors.Is(err, sysproxy.ErrUnsupported) {
			errs = append(errs, fmt.Errorf("sysproxy restore: %w", err))
		} else {
			d.log.Info("OS system proxy restored")
		}
	}
	if tunRunner != nil {
		d.engine.SetBypassIfIndex(0)
		if err := tunRunner.Close(); err != nil {
			errs = append(errs, fmt.Errorf("tun close: %w", err))
		}
	}

	d.mu.Lock()
	oldListeners := d.listeners
	d.listeners = nil
	vcrStore := d.vcrStore
	d.vcrStore = nil
	d.mu.Unlock()
	for _, ln := range oldListeners {
		_ = ln.Close()
	}

	drainCtx, cancelDrain := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancelDrain()
	if err := d.engine.Shutdown(drainCtx); err != nil && (!errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil) {
		errs = append(errs, err)
	}
	if vcrStore != nil {
		if err := vcrStore.Close(); err != nil {
			errs = append(errs, err)
		}
	}

	done := make(chan struct{})
	go func() {
		d.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return errors.Join(errs...)
	case <-ctx.Done():
		errs = append(errs, ctx.Err())
		return errors.Join(errs...)
	}
}

// HealthCheck implements flecta lifecycle.Checker.
func (d *Daemon) HealthCheck(context.Context) error {
	d.mu.Lock()
	shuttingDown := d.shuttingDown
	eng := d.engine
	lnCount := len(d.listeners)
	reg := d.metricsReg
	d.mu.Unlock()
	if reg != nil {
		d.syncProxyMetrics(reg)
	}
	if shuttingDown {
		return errors.New("daemon: shutting down")
	}
	if eng == nil {
		return errors.New("daemon: proxy engine not initialized")
	}
	if lnCount == 0 {
		return errors.New("daemon: proxy listener not active")
	}
	return nil
}

func (d *Daemon) checkListenersHealth(context.Context) error {
	if len(d.Addrs()) == 0 {
		return errors.New("no active proxy listeners")
	}
	return nil
}

func (d *Daemon) checkSysProxyHealth(context.Context) error {
	d.mu.Lock()
	cfg := d.cfg
	owned := d.sysProxyOwned
	lastErr := d.lastSysProxyErr
	d.mu.Unlock()
	if cfg == nil || !cfg.SysProxy.Enabled {
		return nil
	}
	if st, err := d.sysMgr.Status(); err == nil && (st.Enabled || owned) {
		return nil
	}
	if lastErr != "" {
		return errors.New(lastErr)
	}
	return errors.New("system proxy enabled in config but inactive on OS")
}

func (d *Daemon) checkTUNHealth(context.Context) error {
	d.mu.Lock()
	cfg := d.cfg
	running := d.tunRunner != nil
	lastErr := d.lastTUNErr
	d.mu.Unlock()
	if cfg == nil || !cfg.TUN.Enabled {
		return nil
	}
	if running {
		return nil
	}
	if lastErr != "" {
		return errors.New(lastErr)
	}
	return errors.New("TUN interface enabled in config but not running")
}

// RegisterHealthChecks registers trecta backend, listener, SysProxy, and TUN checks
// into a flecta *health.Registry (surfaced in Inspector Health and /readyz).
func (d *Daemon) RegisterHealthChecks(r *health.Registry) {
	if d == nil || r == nil {
		return
	}
	r.Add("trecta", d.HealthCheck)
	r.Add("listeners", d.checkListenersHealth)
	r.Add("sysproxy", d.checkSysProxyHealth)
	r.Add("tun", d.checkTUNHealth)
}

// HealthStatus computes a structured runtime health report for GET /api/v1/health.
func (d *Daemon) HealthStatus(ctx context.Context) BackendHealthStatus {
	d.mu.Lock()
	cfg := d.cfg
	tunActive := d.tunRunner != nil
	sysOwned := d.sysProxyOwned
	sysErr := d.lastSysProxyErr
	tunErr := d.lastTUNErr
	startedAt := d.startedAt
	d.mu.Unlock()

	listeners := d.Addrs()
	mode := ""
	if d.engine != nil {
		mode = d.engine.Mode()
	}
	sysEnabled := cfg != nil && cfg.SysProxy.Enabled
	tunEnabled := cfg != nil && cfg.TUN.Enabled
	sysActive := sysOwned
	if st, err := d.sysMgr.Status(); err == nil {
		sysActive = st.Enabled || sysOwned
	}

	checks := []HealthCheckItem{
		toHealthItem("trecta", d.HealthCheck(ctx)),
		toHealthItem("listeners", d.checkListenersHealth(ctx)),
		toHealthItem("sysproxy", d.checkSysProxyHealth(ctx)),
		toHealthItem("tun", d.checkTUNHealth(ctx)),
	}
	allOK := true
	for _, c := range checks {
		if !c.OK {
			allOK = false
			break
		}
	}
	var uptime int64
	if !startedAt.IsZero() {
		uptime = max(0, int64(time.Since(startedAt).Seconds()))
	}
	return BackendHealthStatus{
		Healthy:         allOK,
		PID:             os.Getpid(),
		OS:              runtime.GOOS,
		Arch:            runtime.GOARCH,
		Mode:            mode,
		Listeners:       listeners,
		TUNActive:       tunActive,
		TUNEnabled:      tunEnabled,
		TUNError:        tunErr,
		SysProxyActive:  sysActive,
		SysProxyEnabled: sysEnabled,
		SysProxyError:   sysErr,
		UptimeSeconds:   uptime,
		Checks:          checks,
	}
}

func toHealthItem(name string, err error) HealthCheckItem {
	if err != nil {
		return HealthCheckItem{Name: name, OK: false, Detail: err.Error()}
	}
	return HealthCheckItem{Name: name, OK: true}
}

func (d *Daemon) adminAuthMiddleware() web.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if d.adminToken != "" && (strings.HasPrefix(r.URL.Path, "/api/v1/") || r.URL.Path == "/api/v1") {
				token := strings.TrimSpace(r.Header.Get("X-Trecta-Token"))
				if token == "" {
					auth := strings.TrimSpace(r.Header.Get("Authorization"))
					if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
						token = strings.TrimSpace(auth[7:])
					}
				}
				if subtle.ConstantTimeCompare([]byte(token), []byte(d.adminToken)) != 1 {
					web.WriteError(w, r, web.Unauthorized("missing or invalid admin token"))
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Routes registers the Control API endpoints on the flecta web router.
func (d *Daemon) Routes(r *web.Router) {
	r.Use(config.CSRFMiddleware(d.isAllowedExtensionOrigin))
	if d.adminToken != "" {
		r.Use(d.adminAuthMiddleware())
	}
	r.GET("/api/v1/status", func(context.Context) (trectacore.StatsSnapshot, error) {
		return d.engine.Snapshot(), nil
	})

	r.GET("/api/v1/health", func(ctx context.Context) (BackendHealthStatus, error) {
		return d.HealthStatus(ctx), nil
	})

	r.GET("/api/v1/routes", func(context.Context) (RoutesSnapshot, error) {
		return d.RoutesInfo(), nil
	})

	r.POST("/api/v1/routes", func(ctx context.Context) (RoutesSnapshot, error) {
		req := web.Request(ctx)
		if req == nil || req.Body == nil {
			return RoutesSnapshot{}, web.BadRequest("empty body")
		}
		var patch RoutesSnapshot
		if err := json.NewDecoder(io.LimitReader(req.Body, 1<<20)).Decode(&patch); err != nil {
			return RoutesSnapshot{}, web.BadRequest("invalid routes json: " + err.Error())
		}
		if err := d.ApplyRoutesUpdate(patch); err != nil {
			return RoutesSnapshot{}, web.BadRequest(err.Error())
		}
		return d.RoutesInfo(), nil
	})

	r.GET("/api/v1/settings", func(context.Context) (SettingsSnapshot, error) {
		return d.SettingsInfo(), nil
	})

	r.GET("/api/v1/configs", func(context.Context) (map[string]any, error) {
		active, configs := d.ListConfigs()
		return map[string]any{
			"active":  active,
			"configs": configs,
		}, nil
	})

	r.POST("/api/v1/configs/switch", func(ctx context.Context) (SettingsSnapshot, error) {
		req := web.Request(ctx)
		if req == nil || req.Body == nil {
			return SettingsSnapshot{}, web.BadRequest("empty body")
		}
		var body struct {
			Path string `json:"path"`
		}
		if err := json.NewDecoder(io.LimitReader(req.Body, 1<<20)).Decode(&body); err != nil {
			return SettingsSnapshot{}, web.BadRequest("invalid json: " + err.Error())
		}
		snap, err := d.SwitchConfig(body.Path)
		if err != nil {
			return SettingsSnapshot{}, web.BadRequest(err.Error())
		}
		return snap, nil
	})

	r.POST("/api/v1/settings", func(ctx context.Context) (SettingsSnapshot, error) {
		req := web.Request(ctx)
		if req == nil || req.Body == nil {
			return SettingsSnapshot{}, web.BadRequest("empty body")
		}
		var patch SettingsSnapshot
		if err := json.NewDecoder(io.LimitReader(req.Body, 1<<20)).Decode(&patch); err != nil {
			return SettingsSnapshot{}, web.BadRequest("invalid settings json: " + err.Error())
		}
		if err := d.ApplySettingsUpdate(patch); err != nil {
			return SettingsSnapshot{}, web.BadRequest(err.Error())
		}
		return d.SettingsInfo(), nil
	})

	r.POST("/api/v1/settings/save", func(context.Context) (map[string]any, error) {
		path, err := d.SaveRoutesOverride()
		if err != nil {
			return nil, web.BadRequest(err.Error())
		}
		return map[string]any{
			"saved": true,
			"path":  path,
		}, nil
	})

	r.POST("/api/v1/ca/install", func(context.Context) (map[string]any, error) {
		certPath, err := d.InstallUserCA()
		if err != nil {
			return nil, web.BadRequest(err.Error())
		}
		return map[string]any{
			"installed": true,
			"cert_path": certPath,
		}, nil
	})

	r.POST("/api/v1/reload", func(ctx context.Context) (map[string]any, error) {
		req := web.Request(ctx)
		if req != nil && req.Body != nil && req.ContentLength != 0 {
			var nextCfg trectacore.Config
			err := json.NewDecoder(io.LimitReader(req.Body, 1<<20)).Decode(&nextCfg)
			if err == nil {
				if err := d.ReloadConfig(&nextCfg); err != nil {
					return nil, web.BadRequest(err.Error())
				}
				return map[string]any{
					"reloaded":     true,
					"source":       "body",
					"reload_count": d.engine.Snapshot().ReloadCount,
				}, nil
			}
			if !errors.Is(err, io.EOF) {
				return nil, web.BadRequest("invalid config json: " + err.Error())
			}
		}
		if err := d.ReloadFromFile(); err != nil {
			return nil, web.BadRequest(err.Error())
		}
		return map[string]any{
			"reloaded":     true,
			"source":       "config",
			"reload_count": d.engine.Snapshot().ReloadCount,
		}, nil
	})

	r.GET("/api/v1/connections", func(_ context.Context, q *connectionsQuery) (map[string]any, error) {
		limit := 100
		if q != nil && q.Limit > 0 {
			limit = q.Limit
		}
		eventsList := d.engine.RecentEvents(limit)
		return map[string]any{
			"count":  len(eventsList),
			"events": eventsList,
		}, nil
	})

	r.POST("/api/v1/routes/save", func(context.Context) (map[string]any, error) {
		path, err := d.SaveRoutesOverride()
		if err != nil {
			return nil, web.BadRequest(err.Error())
		}
		return map[string]any{
			"saved": true,
			"path":  path,
		}, nil
	})

	r.GET("/api/v1/captures", func(_ context.Context, q *connectionsQuery) (map[string]any, error) {
		limit := 100
		if q != nil && q.Limit > 0 {
			limit = q.Limit
		}
		items := d.engine.CapturedExchanges(limit)
		return map[string]any{
			"count":    len(items),
			"captures": items,
		}, nil
	})

	r.GET("/api/v1/captures/export.har", func(ctx context.Context) error {
		items := d.engine.CapturedExchanges(200)
		interactions := make([]corevcr.Interaction, 0, len(items))
		for _, ex := range items {
			interactions = append(interactions, exchangeToInteraction(ex))
		}
		harBytes, err := corevcr.ExportHAR(interactions)
		if err != nil {
			return web.BadRequest(err.Error())
		}
		w := web.Response(ctx)
		if w != nil {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Content-Disposition", `attachment; filename="trecta-captures.har"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(harBytes)
		}
		return nil
	})

	r.GET("/api/v1/captures/{id}/curl", func(ctx context.Context) (map[string]any, error) {
		id := web.ParamsFrom(ctx).Get("id")
		if id == "" {
			if req := web.Request(ctx); req != nil {
				id = req.PathValue("id")
			}
		}
		ex, ok := d.engine.CaptureByID(id)
		if !ok {
			return nil, web.NotFound("capture not found")
		}
		return map[string]any{
			"id":   id,
			"curl": corevcr.ExportCURL(exchangeToInteraction(ex)),
		}, nil
	})

	r.POST("/api/v1/sysproxy", func(ctx context.Context) (map[string]any, error) {
		req := web.Request(ctx)
		var body struct {
			Enabled bool `json:"enabled"`
		}
		if req != nil && req.Body != nil {
			if err := json.NewDecoder(io.LimitReader(req.Body, 4096)).Decode(&body); err != nil {
				return nil, web.BadRequest("invalid json: " + err.Error())
			}
		}
		if body.Enabled {
			addr := d.Addr()
			if addr == "" {
				return nil, web.BadRequest("daemon listener not active")
			}
			var bypass []string
			if cfg := d.Config(); cfg != nil {
				bypass = cfg.SysProxy.Bypass
			}
			if err := d.sysMgr.Enable(addr, bypass); err != nil {
				return nil, web.BadRequest(err.Error())
			}
			d.mu.Lock()
			d.sysProxyOwned = true
			d.mu.Unlock()
		} else {
			if err := d.sysMgr.Restore(); err != nil {
				return nil, web.BadRequest(err.Error())
			}
			d.mu.Lock()
			d.sysProxyOwned = false
			d.mu.Unlock()
		}
		d.configVer.Add(1)
		st, _ := d.sysMgr.Status()
		return map[string]any{
			"enabled": st.Enabled,
			"server":  st.Server,
		}, nil
	})

	r.POST("/api/v1/autostart", func(ctx context.Context) (SettingsSnapshot, error) {
		req := web.Request(ctx)
		var body struct {
			Enabled bool `json:"enabled"`
		}
		if req != nil && req.Body != nil {
			if err := json.NewDecoder(io.LimitReader(req.Body, 4096)).Decode(&body); err != nil {
				return SettingsSnapshot{}, web.BadRequest("invalid json: " + err.Error())
			}
		}
		snap, err := d.ToggleAutostart(body.Enabled)
		if err != nil {
			return SettingsSnapshot{}, web.BadRequest(err.Error())
		}
		return snap, nil
	})

	r.GET("/api/v1/stream", func(ctx context.Context) error {
		ch := d.engine.SubscribeEvents(ctx)
		return sse.Stream(ctx, func(ctx context.Context, w *sse.Writer) error {
			for {
				select {
				case <-ctx.Done():
					return nil
				case ev, ok := <-ch:
					if !ok {
						return nil
					}
					if err := w.SendJSON("traffic", ev); err != nil {
						return err
					}
				}
			}
		}, sse.WithHeartbeat(15*time.Second))
	})

	r.GET("/proxy.pac", func(ctx context.Context) error {
		req := web.Request(ctx)
		w := web.Response(ctx)
		if w == nil {
			return nil
		}
		var host, adminHost string
		if req != nil {
			adminHost = req.Host
			host = strings.TrimSpace(req.URL.Query().Get("host"))
			if host == "" {
				host = extractHostFromTarget(req.Host)
			}
		}
		bundle := share.BuildBundle(d.Config(), adminHost, host)
		w.Header().Set("Content-Type", "application/x-ns-proxy-autoconfig; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(bundle.PACScript))
		return nil
	})

	r.GET("/api/v1/share", func(ctx context.Context) (share.Bundle, error) {
		req := web.Request(ctx)
		var host, adminHost string
		includeCreds := false
		if req != nil {
			adminHost = req.Host
			q := req.URL.Query()
			host = strings.TrimSpace(q.Get("host"))
			if host == "" {
				host = extractHostFromTarget(req.Host)
			}
			rawCreds := strings.TrimSpace(strings.ToLower(q.Get("include_creds")))
			includeCreds = rawCreds == "1" || rawCreds == "true" || rawCreds == "yes"
			if includeCreds && config.IsCrossSiteOrForeignOrigin(req, d.isAllowedExtensionOrigin) {
				return share.Bundle{}, web.Forbidden("cross-origin credential share rejected")
			}
		}
		return share.BuildBundleWithOptions(d.Config(), adminHost, host, includeCreds), nil
	})

	r.GET("/api/v1/probe", func(context.Context) (ProbeOverview, error) {
		return d.ProbeInfo(), nil
	})

	r.POST("/api/v1/probe", func(ctx context.Context) (ProbeOverview, error) {
		req := web.Request(ctx)
		outbound := ""
		if req != nil {
			outbound = strings.TrimSpace(req.URL.Query().Get("outbound"))
		}
		d.ProbeNow(ctx, outbound)
		return d.ProbeInfo(), nil
	})

	r.POST("/api/v1/outbounds/test", func(ctx context.Context) ([]trectacore.ProbeResult, error) {
		return d.BenchmarkAll(ctx), nil
	})

	r.GET("/api/v1/subscriptions", func(context.Context) ([]sub.Status, error) {
		return d.SubStatuses(), nil
	})

	r.POST("/api/v1/subscriptions", func(ctx context.Context) ([]sub.Status, error) {
		req := web.Request(ctx)
		if req == nil || req.Body == nil {
			return nil, web.BadRequest("empty body")
		}
		var subs []trectacore.SubscriptionConfig
		if err := json.NewDecoder(io.LimitReader(req.Body, 1<<20)).Decode(&subs); err != nil {
			return nil, web.BadRequest("invalid subscriptions json: " + err.Error())
		}
		updateNow := req.URL.Query().Get("update") == "1" || req.URL.Query().Get("update") == "true"
		statuses, err := d.SetSubscriptions(ctx, subs, updateNow)
		if err != nil {
			return statuses, web.BadRequest(err.Error())
		}
		return statuses, nil
	})

	r.POST("/api/v1/subscriptions/update", func(ctx context.Context) ([]sub.Status, error) {
		req := web.Request(ctx)
		name := ""
		if req != nil {
			name = strings.TrimSpace(req.URL.Query().Get("name"))
		}
		statuses, err := d.UpdateSubscriptions(ctx, name)
		if err != nil {
			return statuses, web.BadRequest(err.Error())
		}
		return statuses, nil
	})

	r.GET("/api/v1/mode", func(context.Context) (map[string]string, error) {
		return map[string]string{"mode": d.engine.Mode()}, nil
	})

	r.PUT("/api/v1/mode", func(ctx context.Context) (map[string]string, error) {
		req := web.Request(ctx)
		if req == nil || req.Body == nil {
			return nil, web.BadRequest("empty body")
		}
		var body struct {
			Mode string `json:"mode"`
		}
		if err := json.NewDecoder(io.LimitReader(req.Body, 4096)).Decode(&body); err != nil {
			return nil, web.BadRequest("invalid mode json: " + err.Error())
		}
		if err := d.SetMode(body.Mode); err != nil {
			return nil, web.BadRequest(err.Error())
		}
		return map[string]string{"mode": d.engine.Mode()}, nil
	})

	r.POST("/api/v1/routes/explain", func(ctx context.Context) (trectacore.RouteExplanation, error) {
		req := web.Request(ctx)
		if req == nil || req.Body == nil {
			return trectacore.RouteExplanation{}, web.BadRequest("empty body")
		}
		var in router.Input
		if err := json.NewDecoder(io.LimitReader(req.Body, 1<<20)).Decode(&in); err != nil {
			return trectacore.RouteExplanation{}, web.BadRequest("invalid explain input json: " + err.Error())
		}
		return d.ExplainRoute(in), nil
	})

	r.POST("/api/v1/groups/{name}/select", func(ctx context.Context) (map[string]any, error) {
		name := pathParam(ctx, "name")
		req := web.Request(ctx)
		if req == nil || req.Body == nil {
			return nil, web.BadRequest("empty body")
		}
		var body struct {
			Selected string `json:"selected"`
		}
		if err := json.NewDecoder(io.LimitReader(req.Body, 4096)).Decode(&body); err != nil {
			return nil, web.BadRequest("invalid select json: " + err.Error())
		}
		if err := d.SetGroupSelected(name, body.Selected); err != nil {
			return nil, web.BadRequest(err.Error())
		}
		return map[string]any{
			"group":          name,
			"selected":       body.Selected,
			"group_statuses": d.engine.GroupStatuses(),
		}, nil
	})

	r.POST("/api/v1/groups/{name}/test", func(ctx context.Context) (trectacore.GroupBenchmarkResult, error) {
		name := pathParam(ctx, "name")
		targetURL := ""
		if req := web.Request(ctx); req != nil {
			targetURL = strings.TrimSpace(req.URL.Query().Get("url"))
			if targetURL == "" && req.Body != nil && req.ContentLength != 0 {
				var body struct {
					URL string `json:"url"`
				}
				if err := json.NewDecoder(io.LimitReader(req.Body, 4096)).Decode(&body); err == nil {
					targetURL = strings.TrimSpace(body.URL)
				}
			}
		}
		res, err := d.BenchmarkGroupURL(ctx, name, targetURL)
		if err != nil {
			return res, web.BadRequest(err.Error())
		}
		return res, nil
	})

	r.POST("/api/v1/rule-groups/{name}/toggle", func(ctx context.Context) (RoutesSnapshot, error) {
		name := pathParam(ctx, "name")
		req := web.Request(ctx)
		if req == nil || req.Body == nil {
			return RoutesSnapshot{}, web.BadRequest("empty body")
		}
		var body struct {
			Enabled  bool   `json:"enabled"`
			Outbound string `json:"outbound"`
		}
		if err := json.NewDecoder(io.LimitReader(req.Body, 4096)).Decode(&body); err != nil {
			return RoutesSnapshot{}, web.BadRequest("invalid toggle json: " + err.Error())
		}
		if err := d.ToggleRuleGroup(name, body.Enabled, body.Outbound); err != nil {
			return RoutesSnapshot{}, web.BadRequest(err.Error())
		}
		return d.RoutesInfo(), nil
	})

	r.POST("/api/v1/rule-profiles/activate", func(ctx context.Context) (RoutesSnapshot, error) {
		req := web.Request(ctx)
		if req == nil || req.Body == nil {
			return RoutesSnapshot{}, web.BadRequest("empty body")
		}
		var body struct {
			Profile string `json:"profile"`
		}
		if err := json.NewDecoder(io.LimitReader(req.Body, 4096)).Decode(&body); err != nil {
			return RoutesSnapshot{}, web.BadRequest("invalid profile json: " + err.Error())
		}
		if err := d.ActivateRuleProfile(body.Profile); err != nil {
			return RoutesSnapshot{}, web.BadRequest(err.Error())
		}
		return d.RoutesInfo(), nil
	})

	r.POST("/api/v1/probe/leak", func(ctx context.Context) (trectacore.LeakCheckResult, error) {
		req := web.Request(ctx)
		var body struct {
			Outbound string `json:"outbound"`
		}
		if req != nil && req.Body != nil && req.ContentLength != 0 {
			if err := json.NewDecoder(io.LimitReader(req.Body, 4096)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
				return trectacore.LeakCheckResult{}, web.BadRequest("invalid leak check json: " + err.Error())
			}
		}
		return d.CheckLeaks(ctx, body.Outbound)
	})

	r.GET("/api/v1/processes", func(context.Context) ([]process.Info, error) {
		list, err := process.ListRunning()
		if err != nil {
			return nil, web.BadRequest(err.Error())
		}
		return list, nil
	})

	r.PUT("/api/v1/diagram", func(ctx context.Context) (map[string]any, error) {
		req := web.Request(ctx)
		if req == nil || req.Body == nil {
			return nil, web.BadRequest("empty body")
		}
		var layout map[string]config.DiagramNodePos
		if err := json.NewDecoder(io.LimitReader(req.Body, 1<<20)).Decode(&layout); err != nil {
			return nil, web.BadRequest("invalid diagram json: " + err.Error())
		}
		if err := d.SetDiagramLayout(layout); err != nil {
			return nil, web.BadRequest(err.Error())
		}
		return map[string]any{
			"saved":   true,
			"diagram": d.RoutesInfo().Diagram,
		}, nil
	})

	r.GET("/api/v1/geo/status", func(context.Context) (GeoStatusResponse, error) {
		return d.GeoStatus(), nil
	})

	r.POST("/api/v1/geo/update", func(ctx context.Context) (GeoUpdateResponse, error) {
		req := web.Request(ctx)
		var opts geomgr.UpdateOptions
		if req != nil && req.Body != nil && req.ContentLength != 0 {
			if err := json.NewDecoder(io.LimitReader(req.Body, 64<<10)).Decode(&opts); err != nil && !errors.Is(err, io.EOF) {
				return GeoUpdateResponse{}, web.BadRequest("invalid geo update json: " + err.Error())
			}
		}
		res, err := d.UpdateGeo(ctx, opts)
		if err != nil {
			return GeoUpdateResponse{}, web.BadRequest(err.Error())
		}
		return res, nil
	})

	r.GET("/api/v1/logs", func(_ context.Context, q *logsQuery) (DaemonLogsResponse, error) {
		var after uint64
		var limit int
		if q != nil {
			after = q.AfterSeq
			limit = q.Limit
		}
		return d.LogsInfo(after, limit), nil
	})

	r.GET("/api/v1/inspector", func(context.Context) (fgui.InspectorSnapshot, error) {
		return d.InspectorInfo(), nil
	})

	r.POST("/api/v1/shutdown", func(ctx context.Context) (map[string]any, error) {
		req := web.Request(ctx)
		d.mu.Lock()
		token := d.shutdownToken
		fn := d.shutdownFn
		d.mu.Unlock()

		if token != "" {
			provided := ""
			if req != nil {
				provided = strings.TrimSpace(req.Header.Get("X-Trecta-Token"))
			}
			if len(provided) != len(token) || subtle.ConstantTimeCompare([]byte(provided), []byte(token)) != 1 {
				return nil, web.Unauthorized("invalid shutdown token")
			}
		} else if req != nil && !isLoopbackRemoteAddr(req.RemoteAddr) {
			return nil, web.Forbidden("shutdown restricted to loopback requests")
		}

		if fn == nil {
			return nil, web.BadRequest("shutdown handler not configured")
		}
		d.log.Info("control api requested graceful shutdown")
		go func() {
			time.Sleep(25 * time.Millisecond)
			fn()
		}()
		return map[string]any{"stopping": true}, nil
	})

	info := openapi.Info{
		Title:       "trecta Control API",
		Version:     "0.1.0",
		Description: "Local and Egress Gateway control, telemetry, and live traffic streaming API.",
	}
	r.GET("/openapi.json", openapi.Handler(r.Routes(), info))
}

func pathParam(ctx context.Context, key string) string {
	val := web.ParamsFrom(ctx).Get(key)
	if val == "" {
		if req := web.Request(ctx); req != nil {
			val = req.PathValue(key)
		}
	}
	return val
}

func (d *Daemon) bridgeEvents(ctx context.Context) {
	if d.bus == nil {
		return
	}
	ch := d.engine.SubscribeEvents(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			_ = d.bus.Publish[pipeline.TrafficEvent](ctx, ev)
		}
	}
}

func exchangeToInteraction(ex mitm.Exchange) corevcr.Interaction {
	return corevcr.Interaction{
		ID:          ex.ID,
		Method:      ex.Method,
		URL:         ex.URL,
		Host:        ex.Host,
		Subject:     ex.Subject,
		ReqHeaders:  ex.ReqHeaders,
		ReqBody:     ex.ReqBody,
		StatusCode:  ex.StatusCode,
		RespHeaders: ex.RespHeaders,
		RespBody:    ex.RespBody,
		Latency:     ex.Duration,
		RecordedAt:  ex.Timestamp,
	}
}

// collectTUNExcludeCIDRs returns user-configured ExcludeCIDRs plus /32 routes for
// configured upstream proxies and DNS upstreams so split-default TUN routes
// cannot create an egress routing loop.
func collectTUNExcludeCIDRs(ctx context.Context, cfg *trectacore.Config) []string {
	if cfg == nil {
		return nil
	}
	var out []string
	addCIDR := func(c string) {
		c = strings.TrimSpace(c)
		if c != "" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	for _, c := range cfg.TUN.ExcludeCIDRs {
		addCIDR(c)
	}

	resolveCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	addHostOrIP := func(raw string) {
		host := extractHostFromTarget(raw)
		if host == "" {
			return
		}
		if ip, err := netip.ParseAddr(host); err == nil {
			ip = ip.Unmap()
			if ip.Is4() && !ip.IsLoopback() && !ip.IsUnspecified() {
				addCIDR(netip.PrefixFrom(ip, 32).String())
			}
			return
		}
		addrs, err := net.DefaultResolver.LookupNetIP(resolveCtx, "ip4", host)
		if err != nil {
			return
		}
		for _, ip := range addrs {
			ip = ip.Unmap()
			if ip.Is4() && !ip.IsLoopback() && !ip.IsUnspecified() {
				addCIDR(netip.PrefixFrom(ip, 32).String())
			}
		}
	}

	for _, ob := range cfg.Outbounds {
		if ob.Addr != "" {
			addHostOrIP(ob.Addr)
		}
		if ob.Endpoint != "" {
			addHostOrIP(ob.Endpoint)
		}
	}
	for _, u := range cfg.DNS.DefaultUpstreams {
		addHostOrIP(u)
	}
	for _, rule := range cfg.DNS.Rules {
		for _, u := range rule.Upstreams {
			addHostOrIP(u)
		}
	}
	for _, sc := range cfg.Subscriptions {
		if sc.Enabled && sc.URL != "" {
			addHostOrIP(sc.URL)
		}
	}
	return out
}

func extractHostFromTarget(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil {
			return u.Hostname()
		}
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		return strings.Trim(host, "[]")
	}
	return strings.Trim(s, "[]")
}

func (d *Daemon) LogsInfo(afterSeq uint64, limit int) DaemonLogsResponse {
	d.mu.Lock()
	buf := d.logBuf
	d.mu.Unlock()
	if buf == nil {
		return DaemonLogsResponse{}
	}
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	curSeq := buf.Seq()
	recs := buf.Snapshot()
	out := make([]DaemonLogEntry, 0, len(recs))
	for _, rec := range recs {
		if rec.Seq <= afterSeq {
			continue
		}
		var attrs []DaemonLogAttr
		if len(rec.Attrs) > 0 {
			attrs = make([]DaemonLogAttr, 0, len(rec.Attrs))
			for _, a := range rec.Attrs {
				if a.Key == "" {
					continue
				}
				attrs = append(attrs, DaemonLogAttr{Key: a.Key, Value: a.Value.String()})
			}
		}
		out = append(out, DaemonLogEntry{
			Seq:     rec.Seq,
			Time:    rec.Time,
			Level:   int(rec.Level),
			Module:  rec.Module,
			Message: rec.Message,
			Attrs:   attrs,
		})
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return DaemonLogsResponse{
		Seq:     curSeq,
		Records: out,
	}
}

func (d *Daemon) syncProxyMetrics(reg *metrics.Registry) {
	if reg == nil || d.engine == nil {
		return
	}
	snap := d.engine.Snapshot()
	var errCount uint64
	for _, ob := range snap.Outbounds {
		errCount += ob.Errors
	}
	reg.Set("trecta_active_connections", "Current number of active proxy connections.", nil, float64(snap.ActiveConns))
	reg.Set("trecta_requests_total", "Total proxy requests handled by trectacore.", nil, float64(snap.TotalRequests))
	reg.Set("trecta_blocked_requests_total", "Total blocked proxy requests.", nil, float64(snap.BlockedRequests))
	reg.Set("trecta_config_reloads_total", "Total engine config reloads.", nil, float64(snap.ReloadCount))
	reg.Set("trecta_errors_total", "Total outbound proxy dial/transfer errors.", nil, float64(errCount))
}

// InspectorInfo gathers daemon metrics (flecta HTTP/runtime + trectacore proxy counters)
// and process runtime stats for remote GoatUI Inspector sessions.
func (d *Daemon) InspectorInfo() fgui.InspectorSnapshot {
	d.mu.Lock()
	reg := d.metricsReg
	d.mu.Unlock()

	var samples []metrics.Sample
	if reg != nil {
		d.syncProxyMetrics(reg)
		samples = reg.Snapshot()
	} else {
		tmp := metrics.NewRegistry()
		d.syncProxyMetrics(tmp)
		samples = tmp.Snapshot()
	}

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return fgui.InspectorSnapshot{
		Samples:    samples,
		Goroutines: runtime.NumGoroutine(),
		AllocBytes: ms.Alloc,
	}
}

func isLoopbackRemoteAddr(remote string) bool {
	s := strings.TrimSpace(remote)
	if s == "" {
		return true
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap().IsLoopback()
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = strings.Trim(host, "[]")
	} else {
		s = strings.Trim(s, "[]")
	}
	if ip, err := netip.ParseAddr(s); err == nil {
		return ip.Unmap().IsLoopback()
	}
	return strings.EqualFold(s, "localhost")
}

func redactListeners(listeners []trectacore.ListenerConfig) []trectacore.ListenerConfig {
	if len(listeners) == 0 {
		return nil
	}
	out := make([]trectacore.ListenerConfig, len(listeners))
	for i, ln := range listeners {
		if ln.Password != "" {
			ln.Password = "***"
		}
		if ln.PreSharedKey != "" {
			ln.PreSharedKey = "***"
		}
		if len(ln.Users) > 0 {
			ln.Users = redactListenerUsers(ln.Users)
		}
		if ln.Auth != nil {
			authCopy := *ln.Auth
			if len(authCopy.Users) > 0 {
				authCopy.Users = redactListenerUsers(authCopy.Users)
			}
			if len(authCopy.Tokens) > 0 {
				tokens := make([]string, len(authCopy.Tokens))
				for j, tok := range authCopy.Tokens {
					if tok != "" {
						tokens[j] = "***"
					}
				}
				authCopy.Tokens = tokens
			}
			ln.Auth = &authCopy
		}
		if ln.TLS != nil {
			tlsCopy := *ln.TLS
			if tlsCopy.KeyPEM != "" {
				tlsCopy.KeyPEM = "***"
			}
			ln.TLS = &tlsCopy
		}
		if ln.Reality != nil {
			realityCopy := *ln.Reality
			if realityCopy.PrivateKey != "" {
				realityCopy.PrivateKey = "***"
			}
			ln.Reality = &realityCopy
		}
		out[i] = ln
	}
	return out
}

func redactListenerUsers(users []trectacore.ListenerUserConfig) []trectacore.ListenerUserConfig {
	out := make([]trectacore.ListenerUserConfig, len(users))
	for i, u := range users {
		if u.Password != "" {
			u.Password = "***"
		}
		if u.Token != "" {
			u.Token = "***"
		}
		if u.UUID != "" {
			u.UUID = "***"
		}
		out[i] = u
	}
	return out
}

func mergeListenerSecrets(patch, base []trectacore.ListenerConfig) []trectacore.ListenerConfig {
	byKey := make(map[string]trectacore.ListenerConfig, len(base))
	for _, ln := range base {
		if ln.Name != "" {
			byKey["name:"+ln.Name] = ln
		} else if ln.Listen != "" {
			byKey["listen:"+ln.Listen] = ln
		}
	}
	merged := make([]trectacore.ListenerConfig, len(patch))
	for i, ln := range patch {
		prev, ok := byKey["name:"+ln.Name]
		if !ok && ln.Name == "" && ln.Listen != "" {
			prev, ok = byKey["listen:"+ln.Listen]
		}
		if ok {
			if ln.Password == "" || ln.Password == "***" {
				ln.Password = prev.Password
			}
			if ln.PreSharedKey == "" || ln.PreSharedKey == "***" {
				ln.PreSharedKey = prev.PreSharedKey
			}
			if len(ln.Users) > 0 && len(prev.Users) > 0 {
				ln.Users = mergeListenerUsersSecrets(ln.Users, prev.Users)
			}
			if ln.Auth != nil && prev.Auth != nil {
				authCopy := *ln.Auth
				if len(authCopy.Users) > 0 && len(prev.Auth.Users) > 0 {
					authCopy.Users = mergeListenerUsersSecrets(authCopy.Users, prev.Auth.Users)
				}
				if len(authCopy.Tokens) > 0 && len(prev.Auth.Tokens) > 0 {
					tokens := make([]string, len(authCopy.Tokens))
					copy(tokens, authCopy.Tokens)
					for j, tok := range tokens {
						if (tok == "" || tok == "***") && j < len(prev.Auth.Tokens) {
							tokens[j] = prev.Auth.Tokens[j]
						}
					}
					authCopy.Tokens = tokens
				}
				ln.Auth = &authCopy
			}
			if ln.TLS != nil && prev.TLS != nil {
				tlsCopy := *ln.TLS
				if tlsCopy.KeyPEM == "" || tlsCopy.KeyPEM == "***" {
					tlsCopy.KeyPEM = prev.TLS.KeyPEM
				}
				ln.TLS = &tlsCopy
			}
			if ln.Reality != nil && prev.Reality != nil {
				realityCopy := *ln.Reality
				if realityCopy.PrivateKey == "" || realityCopy.PrivateKey == "***" {
					realityCopy.PrivateKey = prev.Reality.PrivateKey
				}
				ln.Reality = &realityCopy
			}
		}
		merged[i] = ln
	}
	return merged
}

func mergeListenerUsersSecrets(patch, base []trectacore.ListenerUserConfig) []trectacore.ListenerUserConfig {
	byID := make(map[string]trectacore.ListenerUserConfig, len(base))
	for _, u := range base {
		if u.Username != "" {
			byID["user:"+u.Username] = u
		} else if u.ID != "" {
			byID["id:"+u.ID] = u
		}
	}
	out := make([]trectacore.ListenerUserConfig, len(patch))
	for i, u := range patch {
		prev, ok := byID["user:"+u.Username]
		if !ok && u.ID != "" {
			prev, ok = byID["id:"+u.ID]
		}
		if !ok && i < len(base) {
			prev, ok = base[i], true
		}
		if ok {
			if u.Password == "" || u.Password == "***" {
				u.Password = prev.Password
			}
			if u.Token == "" || u.Token == "***" {
				u.Token = prev.Token
			}
			if u.UUID == "" || u.UUID == "***" {
				u.UUID = prev.UUID
			}
		}
		out[i] = u
	}
	return out
}

func validateLocalConfigPath(resolvedPath, currentPath string) error {
	switch strings.ToLower(filepath.Ext(resolvedPath)) {
	case ".yaml", ".yml", ".json":
	default:
		return fmt.Errorf("daemon: config %q must have .yaml, .yml, or .json extension", resolvedPath)
	}

	var allowedDirs []string
	if strings.TrimSpace(currentPath) != "" {
		allowedDirs = append(allowedDirs, filepath.Dir(currentPath))
	}
	if wd, err := os.Getwd(); err == nil && wd != "" {
		allowedDirs = append(allowedDirs, wd)
	}
	if userDir, err := os.UserConfigDir(); err == nil && userDir != "" {
		allowedDirs = append(allowedDirs, filepath.Join(userDir, "trecta"))
	}
	if cacheDir := config.RemoteConfigCacheDir(); cacheDir != "" {
		allowedDirs = append(allowedDirs, cacheDir)
	}

	targetDir := filepath.Dir(resolvedPath)
	evalTargetDir := targetDir
	if evalPath, err := filepath.EvalSymlinks(resolvedPath); err == nil {
		evalTargetDir = filepath.Dir(evalPath)
	}

	for _, dir := range allowedDirs {
		absDir, err := filepath.Abs(dir)
		if err != nil {
			continue
		}
		evalDir := absDir
		if ed, err := filepath.EvalSymlinks(absDir); err == nil {
			evalDir = ed
		}
		if sameConfigDir(targetDir, absDir) && sameConfigDir(evalTargetDir, evalDir) {
			return nil
		}
	}
	return fmt.Errorf("daemon: config path %q is outside allowed configuration directories", resolvedPath)
}

func sameConfigDir(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}
