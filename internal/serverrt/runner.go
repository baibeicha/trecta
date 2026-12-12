// Package serverrt implements the slim headless VPS runtime for trecta-server.
package serverrt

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
	"strings"
	"sync"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/di"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/health"
	"github.com/baibeicha/flecta/web/metrics"
	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/presets"
	"github.com/baibeicha/trectacore/xtransports"
)

// Options configures the headless VPS server runtime.
type Options struct {
	ConfigPath     string
	EnvPath        string
	EnvExplicit    bool
	ListenAddr     string
	ListenOverride bool
	AdminAddr      string
	AdminSet       bool
	AdminToken     string
	AllowLocal     bool
	Config         *trectacore.Config
	Logger         *slog.Logger
}

// Runner manages the headless trectacore.Engine, proxy listeners, health checks,
// and protected reload endpoint.
type Runner struct {
	engine      *trectacore.Engine
	configPath  string
	envPath     string
	envExplicit bool
	adminToken  string
	listenAddrs []string
	log         *slog.Logger

	mu           sync.Mutex
	cfg          *trectacore.Config
	listeners    []net.Listener
	shuttingDown bool

	wg sync.WaitGroup
}

// BuildApp resolves configuration, validates admin API exposure rules, and
// constructs a flecta.App wired with Runner, /healthz, /readyz, /metrics, and
// POST /api/v1/reload.
func BuildApp(opts Options, extra ...any) (*flecta.App, error) {
	resolvedPath, sourceLabel, hasConfig, err := config.ResolveSource(context.Background(), opts.ConfigPath)
	if err != nil {
		return nil, err
	}
	if hasConfig && sourceLabel != "" && sourceLabel != resolvedPath {
		slog.Info("loaded remote config", "url", sourceLabel, "cache", resolvedPath)
	}
	envPath, envCount, err := config.LoadDotEnv(opts.EnvPath, resolvedPath)
	if err != nil {
		return nil, err
	}
	if envPath != "" {
		slog.Info("loaded .env file", "path", envPath, "vars", envCount)
	}

	cfg := opts.Config
	if cfg == nil {
		if hasConfig {
			cfg, err = config.Load(resolvedPath)
			if err != nil {
				return nil, err
			}
		} else {
			cfg = trectacore.DefaultConfig()
		}
	}

	if opts.AllowLocal {
		cfg.SSRF.AllowCIDRs = append(cfg.SSRF.AllowCIDRs, "127.0.0.1/32")
	}

	listenAddr := ""
	if opts.ListenOverride {
		listenAddr = opts.ListenAddr
	} else if len(cfg.Listeners) == 0 || cfg.Listeners[0].Listen == "" {
		listenAddr = opts.ListenAddr
	}

	effectiveAdmin, tlsEnabled := config.ResolveAdminAddrAndTLS(opts.AdminAddr, opts.AdminSet, cfg, resolvedPath, hasConfig)
	adminToken := strings.TrimSpace(opts.AdminToken)
	if !config.IsLoopbackListenAddr(effectiveAdmin) && adminToken == "" && !tlsEnabled {
		return nil, fmt.Errorf("refusing to bind Control API to non-loopback address %q without --admin-token (or TRECTA_ADMIN_TOKEN) or flecta.http.tls", effectiveAdmin)
	}

	web.Enable()
	health.Enable()
	metrics.Enable()

	flectaOpts := make([]any, 0, 8+len(extra))
	flectaOpts = append(flectaOpts, flecta.Set("flecta.metrics.enabled", true))
	if hasConfig {
		for _, o := range config.FlectaOptions(resolvedPath) {
			flectaOpts = append(flectaOpts, o)
		}
	}
	if opts.AdminSet || !hasConfig {
		addr := strings.TrimSpace(opts.AdminAddr)
		if addr == "" {
			addr = "127.0.0.1:9091"
		}
		flectaOpts = append(flectaOpts, flecta.Set("flecta.http.addr", addr))
	}

	runnerOpts := opts
	runnerOpts.ConfigPath = resolvedPath
	runnerOpts.EnvPath = envPath
	runnerOpts.EnvExplicit = opts.EnvPath != ""
	runnerOpts.ListenAddr = listenAddr
	runnerOpts.AdminToken = adminToken
	runnerOpts.Config = cfg

	flectaOpts = append(flectaOpts,
		flecta.Value(runnerOpts),
		flecta.Of(New),
		flecta.Of(newHealthHook),
	)
	flectaOpts = append(flectaOpts, extra...)

	return flecta.New(flectaOpts...), nil
}

// New constructs a headless Runner from Options.
func New(opts Options) (*Runner, error) {
	cfg := opts.Config
	if cfg == nil {
		cfg = trectacore.DefaultConfig()
	}

	var listenAddrs []string
	if opts.ListenOverride && strings.TrimSpace(opts.ListenAddr) != "" {
		listenAddrs = []string{strings.TrimSpace(opts.ListenAddr)}
	} else {
		for _, ln := range cfg.Listeners {
			if addr := strings.TrimSpace(ln.Listen); addr != "" {
				listenAddrs = append(listenAddrs, addr)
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

	reg := presets.DefaultRegistry()
	xtransports.RegisterAll(reg)

	inReg := presets.DefaultInboundRegistry()
	xtransports.RegisterInboundAll(inReg)

	eng, err := trectacore.New(
		cfg,
		trectacore.WithTransportRegistry(reg),
		trectacore.WithInboundRegistry(inReg),
	)
	if err != nil {
		return nil, fmt.Errorf("serverrt: init trectacore: %w", err)
	}

	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}

	return &Runner{
		engine:      eng,
		configPath:  opts.ConfigPath,
		envPath:     opts.EnvPath,
		envExplicit: opts.EnvExplicit,
		adminToken:  strings.TrimSpace(opts.AdminToken),
		listenAddrs: listenAddrs,
		log:         log,
		cfg:         cfg,
	}, nil
}

type hookDeps struct {
	di.In

	Runner *Runner
	Health *health.Registry `optional:"true"`
}

type healthHook struct{}

func newHealthHook(deps hookDeps) *healthHook {
	if deps.Runner != nil && deps.Health != nil {
		deps.Runner.RegisterHealthChecks(deps.Health)
	}
	return &healthHook{}
}

// RegisterHealthChecks registers engine and listener readiness checks.
func (r *Runner) RegisterHealthChecks(reg *health.Registry) {
	if r == nil || reg == nil {
		return
	}
	reg.Add("trecta", r.HealthCheck)
	reg.Add("listeners", r.checkListenersHealth)
}

// HealthCheck implements flecta lifecycle.Checker.
func (r *Runner) HealthCheck(context.Context) error {
	r.mu.Lock()
	shuttingDown := r.shuttingDown
	eng := r.engine
	lnCount := len(r.listeners)
	r.mu.Unlock()

	if shuttingDown {
		return errors.New("serverrt: shutting down")
	}
	if eng == nil {
		return errors.New("serverrt: proxy engine not initialized")
	}
	if lnCount == 0 {
		return errors.New("serverrt: proxy listener not active")
	}
	return nil
}

func (r *Runner) checkListenersHealth(context.Context) error {
	if len(r.Addrs()) == 0 {
		return errors.New("no active proxy listeners")
	}
	return nil
}

// Addrs returns all bound proxy listener addresses.
func (r *Runner) Addrs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.listeners))
	for _, ln := range r.listeners {
		out = append(out, ln.Addr().String())
	}
	return out
}

// Init binds all configured proxy listeners and starts serving traffic.
func (r *Runner) Init(context.Context) error {
	listeners := make([]net.Listener, 0, len(r.listenAddrs))
	for _, addr := range r.listenAddrs {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			for _, prev := range listeners {
				_ = prev.Close()
			}
			return fmt.Errorf("serverrt: listen %s: %w", addr, err)
		}
		listeners = append(listeners, ln)
	}

	r.mu.Lock()
	r.listeners = listeners
	cfg := r.cfg
	r.mu.Unlock()

	for i, ln := range listeners {
		var lcfg trectacore.ListenerConfig
		if cfg != nil && i < len(cfg.Listeners) && strings.TrimSpace(cfg.Listeners[i].Listen) != "" {
			lcfg = cfg.Listeners[i]
		} else {
			lcfg = trectacore.ListenerConfig{
				Name:   fmt.Sprintf("listener-%d", i+1),
				Type:   "mixed",
				Listen: ln.Addr().String(),
			}
		}
		r.serveListenerConfig(lcfg, ln)
		r.log.Info("trecta-server listener started", "addr", ln.Addr().String(), "type", lcfg.Type)
	}

	return nil
}

func (r *Runner) serveListenerConfig(lcfg trectacore.ListenerConfig, ln net.Listener) {
	r.wg.Add(1)
	go func(cfg trectacore.ListenerConfig, l net.Listener) {
		defer r.wg.Done()
		if err := r.engine.ServeListener(cfg, l); err != nil && !errors.Is(err, net.ErrClosed) {
			r.log.Error("proxy listener exited with error", "addr", l.Addr().String(), "type", cfg.Type, "err", err)
		}
	}(lcfg, ln)
}

// Close closes all listeners and gracefully drains the proxy engine.
func (r *Runner) Close(ctx context.Context) error {
	r.mu.Lock()
	r.shuttingDown = true
	oldListeners := r.listeners
	r.listeners = nil
	r.mu.Unlock()

	for _, ln := range oldListeners {
		_ = ln.Close()
	}

	var errs []error
	drainCtx, cancelDrain := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancelDrain()
	if err := r.engine.Shutdown(drainCtx); err != nil && (!errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil) {
		errs = append(errs, err)
	}

	done := make(chan struct{})
	go func() {
		r.wg.Wait()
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

// ReloadConfig validates and atomically applies cfg to the running engine.
func (r *Runner) ReloadConfig(cfg *trectacore.Config) error {
	if cfg == nil {
		return errors.New("serverrt: nil config")
	}
	if err := r.engine.Reload(cfg); err != nil {
		return fmt.Errorf("serverrt: reload config: %w", err)
	}
	r.mu.Lock()
	r.cfg = cfg
	r.mu.Unlock()
	r.log.Info("trecta-server config reloaded", "routes", len(cfg.Routes), "outbounds", len(cfg.Outbounds))
	return nil
}

// ReloadFromFile reloads configuration from ConfigPath if set, or re-applies
// the active in-memory configuration.
func (r *Runner) ReloadFromFile() error {
	if r.configPath != "" {
		if _, err := config.RefreshRemoteConfig(context.Background(), r.configPath); err != nil {
			return err
		}
		explicitEnv := ""
		if r.envExplicit {
			explicitEnv = r.envPath
		}
		if _, _, err := config.LoadDotEnv(explicitEnv, r.configPath); err != nil {
			return err
		}
		cfg, err := config.Load(r.configPath)
		if err != nil {
			return err
		}
		return r.ReloadConfig(cfg)
	}
	r.mu.Lock()
	cfg := r.cfg
	r.mu.Unlock()
	return r.ReloadConfig(cfg)
}

func (r *Runner) adminAuthMiddleware() web.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if r.adminToken != "" && (strings.HasPrefix(req.URL.Path, "/api/v1/") || req.URL.Path == "/api/v1") {
				token := strings.TrimSpace(req.Header.Get("X-Trecta-Token"))
				if token == "" {
					auth := strings.TrimSpace(req.Header.Get("Authorization"))
					if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
						token = strings.TrimSpace(auth[7:])
					}
				}
				if subtle.ConstantTimeCompare([]byte(token), []byte(r.adminToken)) != 1 {
					web.WriteError(w, req, web.Unauthorized("missing or invalid admin token"))
					return
				}
			}
			next.ServeHTTP(w, req)
		})
	}
}

// Routes registers the headless server Control API endpoints on the flecta router.
func (r *Runner) Routes(router *web.Router) {
	if r.adminToken != "" {
		router.Use(r.adminAuthMiddleware())
	}

	router.POST("/api/v1/reload", func(ctx context.Context) (map[string]any, error) {
		req := web.Request(ctx)
		if req != nil && req.Body != nil && req.ContentLength != 0 {
			var nextCfg trectacore.Config
			err := json.NewDecoder(io.LimitReader(req.Body, 1<<20)).Decode(&nextCfg)
			if err == nil {
				if err := r.ReloadConfig(&nextCfg); err != nil {
					return nil, web.BadRequest(err.Error())
				}
				return map[string]any{
					"reloaded":     true,
					"source":       "body",
					"reload_count": r.engine.Snapshot().ReloadCount,
				}, nil
			}
			if !errors.Is(err, io.EOF) {
				return nil, web.BadRequest("invalid config json: " + err.Error())
			}
		}
		if err := r.ReloadFromFile(); err != nil {
			return nil, web.BadRequest(err.Error())
		}
		return map[string]any{
			"reloaded":     true,
			"source":       "config",
			"reload_count": r.engine.Snapshot().ReloadCount,
		}, nil
	})
}
