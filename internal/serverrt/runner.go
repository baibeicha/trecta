// Package serverrt implements the slim headless VPS runtime for trecta-server.
package serverrt

import (
	"context"
	"crypto/subtle"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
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
	ConfigPath             string
	EnvPath                string
	EnvExplicit            bool
	ListenAddr             string
	ListenOverride         bool
	AdminAddr              string
	AdminSet               bool
	AdminToken             string
	AdminCertPath          string
	AdminKeyPath           string
	AdminClientCAPath      string
	AllowLocal             bool
	PanelURL               string
	PanelEnrollToken       string
	PanelStateDir          string
	NodeName               string
	NodeRegion             string
	NodePublicHost         string
	PanelInsecure          bool
	PanelHeartbeatInterval time.Duration
	AuditDisabled          bool
	AuditDir               string
	AuditRetentionDays     int
	AuditMaxBytes          int64
	Config                 *trectacore.Config
	Logger                 *slog.Logger
}

// Runner manages the headless trectacore.Engine, proxy listeners, health checks,
// and protected Control API endpoints.
type Runner struct {
	engine       *trectacore.Engine
	configPath   string
	envPath      string
	envExplicit  bool
	adminToken   string
	clientCAPool *x509.CertPool
	listenAddrs  []string
	startedAt    time.Time
	log          *slog.Logger
	audit        *auditBridge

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
	if !config.IsLoopbackListenAddr(effectiveAdmin) && adminToken == "" {
		return nil, fmt.Errorf("refusing to bind Control API to non-loopback address %q without --admin-token (or TRECTA_ADMIN_TOKEN)", effectiveAdmin)
	}

	adminCert := strings.TrimSpace(opts.AdminCertPath)
	adminKey := strings.TrimSpace(opts.AdminKeyPath)
	adminClientCA := strings.TrimSpace(opts.AdminClientCAPath)
	if (adminCert != "" && adminKey == "") || (adminCert == "" && adminKey != "") {
		return nil, errors.New("serverrt: --admin-cert and --admin-key must be set together")
	}
	if adminClientCA != "" && !tlsEnabled && (adminCert == "" || adminKey == "") {
		return nil, errors.New("serverrt: --admin-client-ca requires TLS (--admin-cert/--admin-key or flecta.http.tls_cert/tls_key)")
	}

	web.Enable()
	health.Enable()
	metrics.Enable()

	flectaOpts := make([]any, 0, 10+len(extra))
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
	if adminCert != "" && adminKey != "" {
		flectaOpts = append(flectaOpts,
			flecta.Set("flecta.http.tls_cert", adminCert),
			flecta.Set("flecta.http.tls_key", adminKey),
		)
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
	if strings.TrimSpace(runnerOpts.PanelURL) != "" {
		flectaOpts = append(flectaOpts, flecta.Of(NewPanelAgent))
	}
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

	var clientCAPool *x509.CertPool
	if caPath := strings.TrimSpace(opts.AdminClientCAPath); caPath != "" {
		caPEM, err := os.ReadFile(caPath)
		if err != nil {
			_ = eng.Shutdown(context.Background())
			return nil, fmt.Errorf("serverrt: read admin client CA %q: %w", caPath, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caPEM) {
			_ = eng.Shutdown(context.Background())
			return nil, fmt.Errorf("serverrt: admin client CA %q contains no valid certificates", caPath)
		}
		clientCAPool = pool
	}

	return &Runner{
		engine:       eng,
		configPath:   opts.ConfigPath,
		envPath:      opts.EnvPath,
		envExplicit:  opts.EnvExplicit,
		adminToken:   strings.TrimSpace(opts.AdminToken),
		clientCAPool: clientCAPool,
		listenAddrs:  listenAddrs,
		startedAt:    time.Now(),
		log:          log,
		audit:        newAuditBridge(opts, log),
		cfg:          cfg,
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

	if err := r.audit.start(r.engine, cfg); err != nil {
		return fmt.Errorf("start auditlog: %w", err)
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
	if err := r.audit.stop(drainCtx); err != nil {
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

func (r *Runner) clientCAMiddleware() web.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if r.clientCAPool != nil && (strings.HasPrefix(req.URL.Path, "/api/v1/") || req.URL.Path == "/api/v1") {
				if req.TLS == nil || len(req.TLS.PeerCertificates) == 0 {
					web.WriteError(w, req, web.Unauthorized("client certificate required"))
					return
				}
				intermediates := x509.NewCertPool()
				for _, cert := range req.TLS.PeerCertificates[1:] {
					intermediates.AddCert(cert)
				}
				opts := x509.VerifyOptions{
					Roots:         r.clientCAPool,
					Intermediates: intermediates,
					KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
				}
				if _, err := req.TLS.PeerCertificates[0].Verify(opts); err != nil {
					web.WriteError(w, req, web.Unauthorized("invalid client certificate"))
					return
				}
			}
			next.ServeHTTP(w, req)
		})
	}
}

type statusListener struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Addr string `json:"addr"`
}

// SyncUsersRequest is the payload for syncing active users and revocations.
type SyncUsersRequest struct {
	Users     []SyncUserEntry `json:"users"`
	RevokeIDs []string        `json:"revoke_ids"`
}

// SyncUserEntry describes a single user's credentials and allowed protocols.
type SyncUserEntry struct {
	ID        string   `json:"id"`
	Username  string   `json:"username"`
	UUID      string   `json:"uuid"`
	Password  string   `json:"password"`
	SSPSK     string   `json:"ss_psk"`
	MixedPass string   `json:"mixed_pass"`
	Token     string   `json:"token"`
	Protocols []string `json:"protocols"`
}

// SyncUsersResponse is the result returned after applying synced users.
type SyncUsersResponse struct {
	UpdatedListeners int `json:"updated_listeners"`
	ActiveUsers      int `json:"active_users"`
	RevokedTunnels   int `json:"revoked_tunnels"`
}

// ApplySyncedUsers updates active engine listeners with the provided users and
// revokes any active tunnels for revokeIDs.
func (r *Runner) ApplySyncedUsers(users []SyncUserEntry, revokeIDs []string) (updatedListeners int, activeUsers int, revokedTunnels int, err error) {
	if r == nil || r.engine == nil {
		return 0, 0, 0, errors.New("serverrt: runner not initialized")
	}

	r.mu.Lock()
	var baseListeners []trectacore.ListenerConfig
	hasCfgListeners := r.cfg != nil && len(r.cfg.Listeners) > 0
	if hasCfgListeners {
		baseListeners = make([]trectacore.ListenerConfig, len(r.cfg.Listeners))
		copy(baseListeners, r.cfg.Listeners)
	} else {
		for i, ln := range r.listeners {
			baseListeners = append(baseListeners, trectacore.ListenerConfig{
				Name:   fmt.Sprintf("listener-%d", i+1),
				Type:   "mixed",
				Listen: ln.Addr().String(),
			})
		}
	}
	r.mu.Unlock()

	nextListeners := buildUpdatedListeners(baseListeners, users)
	if err := r.engine.UpdateUsers(nextListeners, nil); err != nil {
		return 0, 0, 0, err
	}
	r.audit.updateUsers(users)

	if hasCfgListeners {
		r.mu.Lock()
		if r.cfg != nil && len(r.cfg.Listeners) == len(nextListeners) {
			r.cfg.Listeners = nextListeners
		}
		r.mu.Unlock()
	}

	revoked := 0
	for _, id := range revokeIDs {
		if id != "" {
			revoked += r.engine.RevokeTenant(id, "")
		}
	}

	return len(nextListeners), len(users), revoked, nil
}

// Routes registers the headless server Control API endpoints on the flecta router.
func (r *Runner) Routes(router *web.Router) {
	router.Use(config.CSRFMiddleware(nil))
	if r.clientCAPool != nil {
		router.Use(r.clientCAMiddleware())
	}
	if r.adminToken != "" {
		router.Use(r.adminAuthMiddleware())
	}

	router.GET("/api/v1/status", func(ctx context.Context) (map[string]any, error) {
		snap := r.engine.Snapshot()
		addrs := r.Addrs()

		r.mu.Lock()
		cfg := r.cfg
		r.mu.Unlock()

		listeners := make([]statusListener, 0, len(addrs))
		for i, addr := range addrs {
			name := fmt.Sprintf("listener-%d", i+1)
			typ := "mixed"
			if cfg != nil && i < len(cfg.Listeners) && strings.TrimSpace(cfg.Listeners[i].Listen) != "" {
				if n := strings.TrimSpace(cfg.Listeners[i].Name); n != "" {
					name = n
				}
				if t := strings.TrimSpace(cfg.Listeners[i].Type); t != "" {
					typ = t
				}
			}
			listeners = append(listeners, statusListener{
				Name: name,
				Type: typ,
				Addr: addr,
			})
		}

		uptime := int64(time.Since(r.startedAt).Seconds())
		if uptime < 0 {
			uptime = 0
		}
		return map[string]any{
			"uptime_seconds": uptime,
			"active_conns":   snap.ActiveConns,
			"reload_count":   snap.ReloadCount,
			"listeners":      listeners,
			"audit":          r.audit.stats(),
		}, nil
	})

	router.GET("/api/v1/users/stats", func(ctx context.Context) (map[string]any, error) {
		return map[string]any{
			"users": r.engine.SubjectStats(),
		}, nil
	})

	router.PUT("/api/v1/users", func(ctx context.Context) (SyncUsersResponse, error) {
		req := web.Request(ctx)
		if req == nil || req.Body == nil {
			return SyncUsersResponse{}, web.BadRequest("missing request body")
		}
		var body SyncUsersRequest
		if err := json.NewDecoder(io.LimitReader(req.Body, 1<<20)).Decode(&body); err != nil {
			return SyncUsersResponse{}, web.BadRequest("invalid json: " + err.Error())
		}

		updated, active, revoked, err := r.ApplySyncedUsers(body.Users, body.RevokeIDs)
		if err != nil {
			return SyncUsersResponse{}, web.BadRequest(err.Error())
		}

		return SyncUsersResponse{
			UpdatedListeners: updated,
			ActiveUsers:      active,
			RevokedTunnels:   revoked,
		}, nil
	})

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

func normalizeProtocolType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "", "http":
		return "mixed"
	case "reality":
		return "vless-reality"
	case "https":
		return "https-proxy"
	default:
		return strings.ToLower(strings.TrimSpace(t))
	}
}

func userMatchesProtocol(u SyncUserEntry, normListenerType string) bool {
	if len(u.Protocols) == 0 {
		return true
	}
	for _, p := range u.Protocols {
		if normalizeProtocolType(p) == normListenerType {
			return true
		}
	}
	return false
}

func buildUpdatedListeners(base []trectacore.ListenerConfig, users []SyncUserEntry) []trectacore.ListenerConfig {
	out := make([]trectacore.ListenerConfig, len(base))
	for i, lcfg := range base {
		normType := normalizeProtocolType(lcfg.Type)
		switch normType {
		case "vless-reality":
			lcfg.Users = nil
			var realityCopy trectacore.RealityConfig
			if lcfg.Reality != nil {
				realityCopy = *lcfg.Reality
				realityCopy.ShortIDs = slices.Clone(lcfg.Reality.ShortIDs)
				realityCopy.ServerNames = slices.Clone(lcfg.Reality.ServerNames)
			}
			realityCopy.UUIDs = nil
			for _, u := range users {
				if !userMatchesProtocol(u, normType) || u.UUID == "" {
					continue
				}
				lcfg.Users = append(lcfg.Users, trectacore.ListenerUserConfig{
					ID:   u.ID,
					UUID: u.UUID,
				})
				realityCopy.UUIDs = append(realityCopy.UUIDs, u.UUID)
			}
			lcfg.Reality = &realityCopy
		case "trojan":
			lcfg.Users = nil
			lcfg.Password = ""
			for _, u := range users {
				if !userMatchesProtocol(u, normType) || u.Password == "" {
					continue
				}
				lcfg.Users = append(lcfg.Users, trectacore.ListenerUserConfig{
					ID:       u.ID,
					Password: u.Password,
				})
			}
		case "ss2022":
			lcfg.Users = nil
			lcfg.PreSharedKey = ""
			lcfg.Password = ""
			for _, u := range users {
				if !userMatchesProtocol(u, normType) || u.SSPSK == "" {
					continue
				}
				lcfg.Users = append(lcfg.Users, trectacore.ListenerUserConfig{
					ID:       u.ID,
					Password: u.SSPSK,
				})
			}
		case "mixed", "https-proxy":
			lcfg.Users = nil
			var tokens []string
			for _, u := range users {
				if !userMatchesProtocol(u, normType) {
					continue
				}
				if u.Username == "" && u.MixedPass == "" && u.Token == "" {
					continue
				}
				lcfg.Users = append(lcfg.Users, trectacore.ListenerUserConfig{
					ID:       u.ID,
					Username: u.Username,
					Password: u.MixedPass,
					Token:    u.Token,
				})
				if u.Token != "" {
					tokens = append(tokens, u.Token)
				}
			}
			var authCopy trectacore.ListenerAuthConfig
			if lcfg.Auth != nil {
				authCopy = *lcfg.Auth
				authCopy.Users = nil
				authCopy.Tokens = tokens
			} else {
				authCopy = trectacore.ListenerAuthConfig{
					Required: len(lcfg.Users) > 0 || len(tokens) > 0,
					Tokens:   tokens,
				}
			}
			lcfg.Auth = &authCopy
		}
		out[i] = lcfg
	}
	return out
}
