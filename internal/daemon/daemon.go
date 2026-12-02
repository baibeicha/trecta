// Package daemon integrates trectacore.Engine into the flecta application
// lifecycle, event bus, and web Control API.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/baibeicha/flecta/events"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/openapi"
	"github.com/baibeicha/flecta/web/sse"
	"github.com/baibeicha/trecta/internal/ca"
	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trecta/internal/sysproxy"
	ivcr "github.com/baibeicha/trecta/internal/vcr"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/mitm"
	"github.com/baibeicha/trectacore/pipeline"
	"github.com/baibeicha/trectacore/tun"
	corevcr "github.com/baibeicha/trectacore/vcr"
)

// Options configures the Daemon service.
type Options struct {
	ListenAddr     string
	ListenOverride bool
	ConfigPath     string
	EnvPath        string
	EnvExplicit    bool
	Config         *trectacore.Config
	SysProxy       bool
	TUN            bool
	MITM           bool
	VCRMode        string
	VCRDB          string
}

// RoutesSnapshot describes active routing, SSRF, outbound configuration,
// and runtime mode indicators exposed via GET /api/v1/routes and consumed by the TUI.
type RoutesSnapshot struct {
	DefaultOutbound string                      `json:"default_outbound"`
	SSRF            trectacore.SSRFConfig       `json:"ssrf"`
	Routes          []trectacore.RouteConfig    `json:"routes"`
	Outbounds       []trectacore.OutboundConfig `json:"outbounds"`
	Subjects        []trectacore.SubjectConfig  `json:"subjects,omitempty"`
	SysProxy        bool                        `json:"sysproxy"`
	TUN             bool                        `json:"tun"`
	MITM            bool                        `json:"mitm"`
	VCRMode         string                      `json:"vcr_mode,omitempty"`
	Listeners       []string                    `json:"listeners,omitempty"`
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
	configPath  string
	envPath     string
	envExplicit bool
	vcrStore    corevcr.Store
	sysMgr      *sysproxy.Manager

	mu            sync.Mutex
	cfg           *trectacore.Config
	listeners     []net.Listener
	tunRunner     *tun.Runner
	sysProxyOwned bool
	cancel        context.CancelFunc
	wg            sync.WaitGroup
}

// New constructs a Daemon from cfg (or DefaultConfig if nil) and registers it
// with the flecta event bus and logger.
func New(opts Options, bus *events.Bus, log *slog.Logger) (*Daemon, error) {
	cfg := opts.Config
	if cfg == nil {
		cfg = trectacore.DefaultConfig()
	} else {
		copied := *cfg
		cfg = &copied
	}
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
	var vcrStore corevcr.Store
	if cfg.VCR.DBPath != "" && cfg.VCR.Mode != "" && !strings.EqualFold(cfg.VCR.Mode, "off") {
		sq, err := ivcr.OpenSQLite(context.Background(), cfg.VCR.DBPath)
		if err != nil {
			return nil, fmt.Errorf("daemon: open vcr sqlite: %w", err)
		}
		vcrStore = sq
		engOpts = append(engOpts, trectacore.WithVCRStore(sq))
	}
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

	return &Daemon{
		engine:      eng,
		bus:         bus,
		log:         log,
		listenAddrs: listenAddrs,
		configPath:  opts.ConfigPath,
		envPath:     opts.EnvPath,
		envExplicit: opts.EnvExplicit,
		vcrStore:    vcrStore,
		sysMgr:      sysproxy.NewManager(""),
		cfg:         cfg,
	}, nil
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

// RoutesInfo returns a snapshot of active routes, SSRF policy, and outbounds.
func (d *Daemon) RoutesInfo() RoutesSnapshot {
	d.mu.Lock()
	cfg := d.cfg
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
		obs[i] = ob
	}
	return RoutesSnapshot{
		DefaultOutbound: cfg.DefaultOutbound,
		SSRF:            cfg.SSRF,
		Routes:          append([]trectacore.RouteConfig(nil), cfg.Routes...),
		Outbounds:       obs,
		Subjects:        append([]trectacore.SubjectConfig(nil), cfg.Subjects...),
		SysProxy:        sysActive,
		TUN:             tunActive || cfg.TUN.Enabled,
		MITM:            cfg.MITM.Enabled,
		VCRMode:         cfg.VCR.Mode,
		Listeners:       d.Addrs(),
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
			return false, err
		}
		d.mu.Lock()
		d.sysProxyOwned = true
		d.mu.Unlock()
	} else {
		if err := d.sysMgr.Restore(); err != nil {
			return false, err
		}
		d.mu.Lock()
		d.sysProxyOwned = false
		d.mu.Unlock()
	}
	st, err := d.sysMgr.Status()
	if err != nil {
		return enable, nil
	}
	return st.Enabled, nil
}

// SaveRoutesOverride writes the active routing/SSRF/outbound overrides to the
// sidecar override file without touching secrets in the main YAML config.
func (d *Daemon) SaveRoutesOverride() (string, error) {
	d.mu.Lock()
	cfg := d.cfg
	cfgPath := d.configPath
	d.mu.Unlock()
	if cfg == nil {
		return "", errors.New("daemon: nil config")
	}
	ssrfCopy := cfg.SSRF
	ov := config.RoutesOverride{
		DefaultOutbound: cfg.DefaultOutbound,
		SSRF:            &ssrfCopy,
		Routes:          cfg.Routes,
		Outbounds:       cfg.Outbounds,
	}
	if err := config.SaveRoutesOverride(cfgPath, ov); err != nil {
		return "", err
	}
	return config.OverridePath(cfgPath), nil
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
			}
			merged[i] = ob
		}
		next.Outbounds = merged
	}
	if patch.Subjects != nil {
		next.Subjects = append([]trectacore.SubjectConfig(nil), patch.Subjects...)
	}

	return d.ReloadConfig(&next)
}

// ReloadConfig validates and atomically applies cfg to the running engine.
func (d *Daemon) ReloadConfig(cfg *trectacore.Config) error {
	if cfg == nil {
		return errors.New("daemon: nil config")
	}
	if err := d.engine.Reload(cfg); err != nil {
		return fmt.Errorf("daemon: reload config: %w", err)
	}
	d.mu.Lock()
	d.cfg = cfg
	d.mu.Unlock()
	d.log.Info("trecta config reloaded", "routes", len(cfg.Routes), "outbounds", len(cfg.Outbounds))
	return nil
}

// ReloadFromFile reloads configuration from Options.ConfigPath if configured,
// or re-applies the active in-memory configuration.
func (d *Daemon) ReloadFromFile() error {
	if d.configPath != "" {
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
		return d.ReloadConfig(cfg)
	}
	return d.ReloadConfig(d.Config())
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
	d.cancel = cancel
	cfg := d.cfg
	d.mu.Unlock()

	for _, ln := range listeners {
		d.wg.Add(1)
		go func(l net.Listener) {
			defer d.wg.Done()
			if err := d.engine.Serve(l); err != nil && !errors.Is(err, net.ErrClosed) {
				d.log.Error("proxy server exited with error", "addr", l.Addr().String(), "err", err)
			}
		}(ln)
		d.log.Info("trecta listener started", "addr", ln.Addr().String())
	}

	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.bridgeEvents(runCtx)
	}()

	if cfg != nil && cfg.SysProxy.Enabled && len(listeners) > 0 {
		primary := listeners[0].Addr().String()
		if err := d.sysMgr.Enable(primary, cfg.SysProxy.Bypass); err != nil {
			d.log.Warn("failed to enable OS system proxy", "err", err)
		} else {
			d.mu.Lock()
			d.sysProxyOwned = true
			d.mu.Unlock()
			d.log.Info("OS system proxy enabled", "addr", primary)
		}
	}

	if cfg != nil && cfg.TUN.Enabled {
		excludeCIDRs := collectTUNExcludeCIDRs(ctx, cfg)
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
			return fmt.Errorf("daemon: init tun: %w", err)
		}
		if err := runner.Start(runCtx); err != nil {
			return fmt.Errorf("daemon: start tun: %w", err)
		}
		d.mu.Lock()
		d.tunRunner = runner
		d.mu.Unlock()
		d.log.Info("TUN interface started", "name", cfg.TUN.Name, "addr", cfg.TUN.Addr, "exclude_cidrs", excludeCIDRs)
	}

	return nil
}

// Shutdown gracefully drains the proxy engine, restores System Proxy, stops TUN,
// and closes VCR storage.
func (d *Daemon) Shutdown(ctx context.Context) error {
	d.mu.Lock()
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
		if err := tunRunner.Close(); err != nil {
			errs = append(errs, fmt.Errorf("tun close: %w", err))
		}
	}

	if err := d.engine.Shutdown(ctx); err != nil {
		errs = append(errs, err)
	}
	if d.vcrStore != nil {
		if err := d.vcrStore.Close(); err != nil {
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
	if d.Addr() == "" {
		return errors.New("daemon: proxy listener not active")
	}
	return nil
}

// Routes registers the Control API endpoints on the flecta web router.
func (d *Daemon) Routes(r *web.Router) {
	r.GET("/api/v1/status", func(context.Context) (trectacore.StatsSnapshot, error) {
		return d.engine.Snapshot(), nil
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
		st, _ := d.sysMgr.Status()
		return map[string]any{
			"enabled": st.Enabled,
			"server":  st.Server,
		}, nil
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

	info := openapi.Info{
		Title:       "trecta Control API",
		Version:     "0.1.0",
		Description: "Local and Egress Gateway control, telemetry, and live traffic streaming API.",
	}
	r.GET("/openapi.json", openapi.Handler(r.Routes(), info))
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
	}
	for _, u := range cfg.DNS.DefaultUpstreams {
		addHostOrIP(u)
	}
	for _, rule := range cfg.DNS.Rules {
		for _, u := range rule.Upstreams {
			addHostOrIP(u)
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
