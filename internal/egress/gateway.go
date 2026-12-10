package egress

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/baibeicha/flecta/auth/apikey"
	fjwt "github.com/baibeicha/flecta/auth/jwt"
	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/config/vault"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/inbound"
	"github.com/baibeicha/trectacore/pipeline"
	"github.com/baibeicha/trectacore/ssrf"
	"github.com/baibeicha/trectacore/vcr"
)

var (
	_ inbound.ListenerServer = (*Gateway)(nil)
	_ http.Handler           = (*Gateway)(nil)
)

// GatewayConfig configures the terminating reverse-egress Gateway.
type GatewayConfig struct {
	Services       []trectacore.EgressServiceConfig
	Egress         *trectacore.EgressConfig
	TLS            *inbound.TLSSpec
	Auth           *inbound.AuthSpec
	Users          []inbound.UserSpec
	Guard          *ssrf.Guard
	Backend        inbound.Backend
	RoundTripper   http.RoundTripper
	VaultClient    *vault.Client
	SecretProvider SecretProvider
	APIKeyAuth     *apikey.Authenticator
	JWTSigner      *fjwt.Signer
	OIDCVerifier   func(ctx context.Context, token string) (string, error)
	Limiter        Limiter
	Cache          ResponseCache
	Auditor        *Auditor
	Telemetry      *Telemetry
	VCRStore       vcr.Store
	VCRMode        vcr.Mode
	Logger         *slog.Logger
	OnEvent        func(pipeline.TrafficEvent)
}

// Option customizes GatewayConfig when constructing a Gateway from an inbound.Spec.
type Option func(*GatewayConfig)

type compiledService struct {
	cfg        trectacore.EgressServiceConfig
	baseURL    *url.URL
	pathPrefix string
	hostHeader string
	rt         http.RoundTripper
	transport  *http.Transport
}

// Gateway is a terminating reverse-egress HTTP/HTTPS gateway that authenticates
// callers, enforces SSRF and rate-limit policies, injects Vault/static credentials,
// and redacts secrets across logs, audits, events, headers, and VCR recordings.
type Gateway struct {
	services       []compiledService
	auth           *WorkloadAuthenticator
	guard          *ssrf.Guard
	backend        inbound.Backend
	hasCustomRT    bool
	resolver       *SecretResolver
	limiter        Limiter
	cache          ResponseCache
	auditor        *Auditor
	telemetry      *Telemetry
	redactingVCR   *vcr.RedactingStore
	logger         *slog.Logger
	onEvent        func(pipeline.TrafficEvent)
	tlsConfig      *tls.Config
	staticSecrets  []string
	ownedVault     *vault.Client
	ownedLimiter   *MultiLimiter
	ownedTelemetry bool

	mu         sync.Mutex
	httpServer *http.Server
	listeners  map[net.Listener]struct{}
	closed     atomic.Bool
}

// RegisterInbound registers the "reverse-egress" and "egress" inbound listener types.
func RegisterInbound(reg *inbound.Registry, opts ...Option) {
	if reg == nil {
		return
	}
	factory := func(spec inbound.Spec) (inbound.ListenerServer, error) {
		return NewGatewayFromSpec(spec, opts...)
	}
	reg.Register("reverse-egress", factory)
	reg.Register("egress", factory)
}

// NewGatewayFromSpec maps an inbound.Spec and optional overrides into a Gateway.
func NewGatewayFromSpec(spec inbound.Spec, opts ...Option) (*Gateway, error) {
	cfg := GatewayConfig{
		Services: egressServicesFromSpec(spec.Services),
		Egress:   egressConfigFromSpec(spec.Egress),
		TLS:      spec.TLS,
		Auth:     spec.Auth,
		Users:    slices.Clone(spec.Users),
		Guard:    spec.Guard,
		Backend:  spec.Backend,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return NewGateway(cfg)
}

// NewGateway validates cfg and constructs a ready-to-serve Gateway.
func NewGateway(cfg GatewayConfig) (*Gateway, error) {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	rawServices := mergeServices(cfg.Services, cfg.Egress)

	var redactingVCR *vcr.RedactingStore
	if cfg.VCRStore != nil {
		redactingVCR = vcr.NewRedactingStore(cfg.VCRStore)
	}

	telemetry := cfg.Telemetry
	ownedTelemetry := false
	if telemetry == nil && cfg.Egress != nil && strings.TrimSpace(cfg.Egress.OTelEndpoint) != "" {
		tel, err := NewTelemetry(TelemetryConfig{
			OTelEndpoint: cfg.Egress.OTelEndpoint,
			ServiceName:  cfg.Egress.OTelService,
		})
		if err != nil {
			return nil, fmt.Errorf("egress: init telemetry: %w", err)
		}
		telemetry = tel
		ownedTelemetry = true
	}

	auditor := cfg.Auditor
	if auditor == nil && cfg.Egress != nil && cfg.Egress.AuditEnabled {
		auditor = NewAuditor(nil, logger)
	}

	var ownedVault *vault.Client
	vaultClient := cfg.VaultClient
	if vaultClient == nil && cfg.SecretProvider == nil && cfg.Egress != nil && strings.TrimSpace(cfg.Egress.VaultAddr) != "" {
		vc, err := vault.New(&vault.Section{
			Addr:  cfg.Egress.VaultAddr,
			Token: config.Secret(cfg.Egress.VaultToken),
			Path:  "default",
		})
		if err != nil {
			return nil, fmt.Errorf("egress: init vault client: %w", err)
		}
		vaultClient = vc
		ownedVault = vc
	}
	resolver := NewSecretResolver(vaultClient, cfg.SecretProvider, 30*time.Second)

	limiter := cfg.Limiter
	var ownedLimiter *MultiLimiter
	if limiter == nil {
		var rlCfg *RateLimiterConfig
		if cfg.Egress != nil && strings.TrimSpace(cfg.Egress.RedisAddr) != "" {
			rlCfg = &RateLimiterConfig{
				RedisAddr:     cfg.Egress.RedisAddr,
				RedisPassword: cfg.Egress.RedisPassword,
				RedisDB:       cfg.Egress.RedisDB,
			}
		}
		ml, err := NewLimiter(rlCfg)
		if err != nil {
			return nil, fmt.Errorf("egress: init limiter: %w", err)
		}
		limiter = ml
		ownedLimiter = ml
	}

	respCache := cfg.Cache
	if respCache == nil {
		for _, svc := range rawServices {
			if svc.CacheTTL > 0 {
				respCache = NewResponseCache(nil, "egress")
				break
			}
		}
	}

	auth, jwtSignerErr := buildAuthenticator(cfg)
	if jwtSignerErr != nil {
		return nil, jwtSignerErr
	}

	tlsCfg, err := buildServerTLSConfig(cfg.TLS)
	if err != nil {
		return nil, err
	}

	compiled, err := compileServices(rawServices, cfg.Guard, cfg.RoundTripper, redactingVCR, cfg.VCRMode, telemetry)
	if err != nil {
		return nil, err
	}

	staticSecrets := collectStaticSecrets(cfg)
	for _, s := range staticSecrets {
		resolver.TrackSecret(s)
	}
	if redactingVCR != nil {
		redactingVCR.AddSecrets(staticSecrets...)
	}

	return &Gateway{
		services:       compiled,
		auth:           auth,
		guard:          cfg.Guard,
		backend:        cfg.Backend,
		hasCustomRT:    cfg.RoundTripper != nil,
		resolver:       resolver,
		limiter:        limiter,
		cache:          respCache,
		auditor:        auditor,
		telemetry:      telemetry,
		redactingVCR:   redactingVCR,
		logger:         logger,
		onEvent:        cfg.OnEvent,
		tlsConfig:      tlsCfg,
		staticSecrets:  staticSecrets,
		ownedVault:     ownedVault,
		ownedLimiter:   ownedLimiter,
		ownedTelemetry: ownedTelemetry,
	}, nil
}

// Serve accepts incoming connections on ln (wrapping with TLS/mTLS if configured)
// and serves egress requests until Shutdown is called or ln is closed.
func (g *Gateway) Serve(ln net.Listener) error {
	if g == nil {
		return errors.New("egress: nil gateway")
	}
	if ln == nil {
		return errors.New("egress: nil listener")
	}
	if g.closed.Load() {
		return net.ErrClosed
	}

	serveLn := ln
	if g.tlsConfig != nil {
		serveLn = tls.NewListener(ln, g.tlsConfig.Clone())
	}

	srv := &http.Server{
		Handler:           g,
		ReadHeaderTimeout: 30 * time.Second,
	}

	g.mu.Lock()
	if g.listeners == nil {
		g.listeners = make(map[net.Listener]struct{})
	}
	g.listeners[serveLn] = struct{}{}
	g.httpServer = srv
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		delete(g.listeners, serveLn)
		g.mu.Unlock()
	}()

	err := srv.Serve(serveLn)
	if g.closed.Load() || errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// Shutdown gracefully stops the HTTP server and closes owned resources.
func (g *Gateway) Shutdown(ctx context.Context) error {
	if g == nil {
		return nil
	}
	g.closed.Store(true)

	g.mu.Lock()
	srv := g.httpServer
	listeners := make([]net.Listener, 0, len(g.listeners))
	for ln := range g.listeners {
		listeners = append(listeners, ln)
	}
	g.mu.Unlock()

	var firstErr error
	if srv != nil {
		if err := srv.Shutdown(ctx); err != nil {
			firstErr = err
			_ = srv.Close()
		}
	} else {
		for _, ln := range listeners {
			_ = ln.Close()
		}
	}

	for _, svc := range g.services {
		if svc.transport != nil {
			svc.transport.CloseIdleConnections()
		}
	}
	if g.ownedLimiter != nil {
		if err := g.ownedLimiter.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if g.ownedVault != nil {
		if err := g.ownedVault.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if g.ownedTelemetry && g.telemetry != nil {
		if err := g.telemetry.Shutdown(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ServeHTTP handles one incoming workload request through authentication, service
// routing, rate limiting, SSRF verification, credential injection, and proxying.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	startedAt := time.Now()
	reqID := newRequestID()

	rec := AuditRecord{
		RequestID: reqID,
		ClientIP:  clientIP(r),
		Method:    r.Method,
		Path:      r.URL.Path,
	}

	defer func() {
		rec.Duration = time.Since(startedAt)
		g.emitObservability(r.Context(), r, rec, startedAt)
	}()

	// 1. Authenticate caller.
	subj, ok, err := g.auth.Authenticate(r)
	if !ok || err != nil {
		rec.AuthDenied = true
		rec.StatusCode = http.StatusUnauthorized
		msg := "authentication required"
		if err != nil {
			msg = g.redactString(err.Error())
		}
		rec.Error = msg
		w.Header().Set("WWW-Authenticate", "Bearer")
		g.writeError(w, http.StatusUnauthorized, msg)
		return
	}
	rec.Subject = subj.ID
	rec.AuthMethod = subj.AuthMethod

	// 2. Match service by HostHeader and longest PathPrefix.
	svc, matched := g.matchService(r)
	if !matched {
		rec.StatusCode = http.StatusNotFound
		rec.Error = "no matching egress service"
		g.writeError(w, http.StatusNotFound, rec.Error)
		return
	}
	rec.Service = svc.cfg.Name
	rec.Outbound = svc.cfg.Name
	rec.TargetHost = svc.baseURL.Host

	// 3. Enforce per-service subject allowlist.
	if !IsSubjectAllowed(subj, svc.cfg.AllowedSubjects) {
		rec.AuthDenied = true
		rec.StatusCode = http.StatusForbidden
		rec.Error = "subject not allowed"
		g.writeError(w, http.StatusForbidden, rec.Error)
		return
	}

	// 4. Enforce rate, concurrency, and quota limits.
	policy := rateLimitPolicyFromConfig(svc.cfg.RateLimit)
	if g.limiter != nil {
		allowed, retryAfter, release, reason, limErr := g.limiter.AllowRequest(r.Context(), svc.cfg.Name, subj.ID, policy)
		if limErr != nil || !allowed {
			rec.RateLimited = true
			rec.StatusCode = http.StatusTooManyRequests
			errText := reason
			if errText == "" && limErr != nil {
				errText = limErr.Error()
			}
			if errText == "" {
				errText = "rate limit exceeded"
			}
			rec.Error = g.redactString(errText)
			secs := int(math.Ceil(retryAfter.Seconds()))
			if secs < 1 {
				secs = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			g.writeError(w, http.StatusTooManyRequests, rec.Error)
			return
		}
		defer release()
	}

	// 5. Build target URL.
	targetURL := joinTargetURL(svc.baseURL, svc.pathPrefix, r.URL)

	// 6. Enforce SSRF Guard before dialing.
	if g.guard != nil {
		if ssrfErr := g.checkSSRF(r.Context(), targetURL); ssrfErr != nil {
			rec.SSRFBlocked = true
			rec.StatusCode = http.StatusForbidden
			rec.Error = g.redactString(ssrfErr.Error())
			g.writeError(w, http.StatusForbidden, rec.Error)
			return
		}
	}

	// 7. Resolve Vault/static credentials to inject.
	injectedHeaders, err := g.resolver.ResolveMap(r.Context(), svc.cfg.InjectHeaders)
	if err != nil {
		rec.StatusCode = http.StatusBadGateway
		rec.Error = g.redactString(err.Error())
		g.writeError(w, http.StatusBadGateway, rec.Error)
		return
	}

	// Register all resolved secrets with VCR redactor before any recording happens.
	if g.redactingVCR != nil {
		g.redactingVCR.AddSecrets(g.allSecrets()...)
	}

	// 8. Execute upstream request (with optional GET caching).
	loadUpstream := func(ctx context.Context) (CachedResponse, error) {
		outReq, reqBytes, buildErr := g.buildOutboundRequest(ctx, r, targetURL, svc.cfg.StripHeaders, injectedHeaders, subj.ID)
		if buildErr != nil {
			return CachedResponse{}, buildErr
		}
		rec.BytesIn = reqBytes

		resp, rtErr := svc.rt.RoundTrip(outReq)
		if rtErr != nil {
			return CachedResponse{}, rtErr
		}
		defer func() { _ = resp.Body.Close() }()

		bodyBytes, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			return CachedResponse{}, readErr
		}
		redactedHdr := config.RedactHeaders(resp.Header, g.allSecrets()...)
		return CachedResponse{
			StatusCode: resp.StatusCode,
			Header:     redactedHdr,
			Body:       bodyBytes,
			CachedAt:   time.Now().UTC(),
		}, nil
	}

	var cachedResp CachedResponse
	if r.Method == http.MethodGet && svc.cfg.CacheTTL > 0 && g.cache != nil {
		cacheKey := BuildCacheKey(svc.cfg.Name, r.Method, targetURL.Path, targetURL.RawQuery, nil)
		var hit bool
		cachedResp, hit, err = g.cache.GetOrLoad(r.Context(), cacheKey, svc.cfg.CacheTTL, loadUpstream)
		if err == nil {
			rec.CacheHit = hit
			if hit {
				w.Header().Set("X-Cache", "HIT")
			} else {
				w.Header().Set("X-Cache", "MISS")
			}
		}
	} else {
		cachedResp, err = loadUpstream(r.Context())
	}

	if err != nil {
		if errors.Is(err, ssrf.ErrBlocked) {
			rec.SSRFBlocked = true
			rec.StatusCode = http.StatusForbidden
			rec.Error = g.redactString(err.Error())
			g.writeError(w, http.StatusForbidden, rec.Error)
			return
		}
		rec.StatusCode = http.StatusBadGateway
		rec.Error = g.redactString(err.Error())
		g.writeError(w, http.StatusBadGateway, rec.Error)
		return
	}

	// 9. Write redacted response headers and body to caller.
	cleanHeaders := config.RedactHeaders(cachedResp.Header, g.allSecrets()...)
	for k, vals := range cleanHeaders {
		if isHopByHopHeader(k) || strings.EqualFold(k, "Content-Length") {
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(cachedResp.StatusCode)
	_, _ = w.Write(cachedResp.Body)

	rec.StatusCode = cachedResp.StatusCode
	rec.BytesOut = int64(len(cachedResp.Body))

	if g.limiter != nil {
		_ = g.limiter.RecordBytes(r.Context(), svc.cfg.Name, subj.ID, rec.BytesIn, rec.BytesOut, policy)
	}
}

func (g *Gateway) buildOutboundRequest(
	ctx context.Context,
	in *http.Request,
	targetURL *url.URL,
	stripHeaders []string,
	injectedHeaders map[string]string,
	subjectID string,
) (*http.Request, int64, error) {
	if g.redactingVCR != nil && subjectID != "" {
		ctx = vcr.WithSubject(ctx, subjectID)
	}

	var bodyReader io.Reader
	var bodyBytesLen int64
	if in.Body != nil && in.Body != http.NoBody {
		rawBody, err := io.ReadAll(in.Body)
		if err != nil {
			return nil, 0, err
		}
		bodyBytesLen = int64(len(rawBody))
		bodyReader = io.NopCloser(strings.NewReader(string(rawBody)))
	}

	outReq, err := http.NewRequestWithContext(ctx, in.Method, targetURL.String(), bodyReader)
	if err != nil {
		return nil, bodyBytesLen, err
	}
	outReq.ContentLength = bodyBytesLen
	outReq.Host = targetURL.Host

	stripSet := make(map[string]struct{}, len(stripHeaders)+6)
	for _, h := range []string{
		"Authorization",
		"Proxy-Authorization",
		"X-API-Key",
		"X-Vault-Token",
		"X-Trecta-Token",
	} {
		stripSet[strings.ToLower(h)] = struct{}{}
	}
	for _, h := range stripHeaders {
		if trimmed := strings.ToLower(strings.TrimSpace(h)); trimmed != "" {
			stripSet[trimmed] = struct{}{}
		}
	}

	for k, vals := range in.Header {
		lk := strings.ToLower(k)
		if isHopByHopHeader(k) || strings.HasPrefix(lk, "x-trecta-") {
			continue
		}
		if _, stripped := stripSet[lk]; stripped {
			continue
		}
		for _, v := range vals {
			outReq.Header.Add(k, v)
		}
	}

	for k, v := range injectedHeaders {
		outReq.Header.Set(k, v)
	}

	return outReq, bodyBytesLen, nil
}

func (g *Gateway) checkSSRF(ctx context.Context, targetURL *url.URL) error {
	if g.guard == nil || targetURL == nil {
		return nil
	}
	host := targetURL.Hostname()
	if host == "" {
		return fmt.Errorf("%w: empty target host", ssrf.ErrBlocked)
	}
	port, err := resolveURLPort(targetURL)
	if err != nil {
		return fmt.Errorf("%w: %v", ssrf.ErrBlocked, err)
	}
	if g.guard.HasDeniedPort(port) {
		return fmt.Errorf("%w: port %d blocked by policy", ssrf.ErrBlocked, port)
	}

	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		return g.guard.CheckAddrPort(netip.AddrPortFrom(ip, port))
	}

	ips, lookupErr := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if lookupErr != nil {
		if g.hasCustomRT {
			return nil
		}
		return lookupErr
	}
	for _, ip := range ips {
		if checkErr := g.guard.CheckAddrPort(netip.AddrPortFrom(ip, port)); checkErr != nil {
			return checkErr
		}
	}
	return nil
}

func (g *Gateway) matchService(r *http.Request) (compiledService, bool) {
	reqHost := strings.ToLower(stripPort(r.Host))
	reqPath := r.URL.Path
	if reqPath == "" {
		reqPath = "/"
	}

	bestIdx := -1
	bestScore := -1
	for i, svc := range g.services {
		if svc.hostHeader != "" && svc.hostHeader != reqHost {
			continue
		}
		if !matchPathPrefix(reqPath, svc.pathPrefix) {
			continue
		}
		score := len(svc.pathPrefix)
		if svc.hostHeader != "" {
			score += 100000
		}
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx < 0 {
		return compiledService{}, false
	}
	return g.services[bestIdx], true
}

func (g *Gateway) emitObservability(ctx context.Context, r *http.Request, rec AuditRecord, startedAt time.Time) {
	secrets := g.allSecrets()
	rec.Error = config.RedactSecrets(rec.Error, secrets...)
	rec.Path = config.RedactSecrets(rec.Path, secrets...)
	rec.Outbound = config.RedactSecrets(rec.Outbound, secrets...)
	rec.TargetHost = config.RedactSecrets(rec.TargetHost, secrets...)

	if g.auditor != nil {
		g.auditor.LogEgress(ctx, rec, secrets...)
	}
	if g.telemetry != nil {
		g.telemetry.RecordRequest(ctx, rec)
	}
	if g.logger != nil && rec.Error != "" {
		g.logger.Warn("egress request failed",
			"request_id", rec.RequestID,
			"service", rec.Service,
			"subject", rec.Subject,
			"status", rec.StatusCode,
			"error", rec.Error,
		)
	}
	if g.onEvent != nil {
		var blockedReason string
		if rec.SSRFBlocked {
			blockedReason = "ssrf"
		} else if rec.AuthDenied {
			blockedReason = "auth"
		} else if rec.RateLimited {
			blockedReason = "rate_limit"
		}
		ev := pipeline.TrafficEvent{
			Request: pipeline.RequestMeta{
				ID:         rec.RequestID,
				Protocol:   "http",
				Method:     rec.Method,
				Host:       rec.TargetHost,
				Path:       rec.Path,
				ClientAddr: rec.ClientIP,
				StartedAt:  startedAt,
				Subject: pipeline.Subject{
					ID:         rec.Subject,
					AuthMethod: rec.AuthMethod,
				},
			},
			Outbound:      rec.Outbound,
			StatusCode:    rec.StatusCode,
			Duration:      rec.Duration,
			BytesIn:       rec.BytesIn,
			BytesOut:      rec.BytesOut,
			Error:         rec.Error,
			BlockedReason: blockedReason,
			State:         pipeline.EventStateClosed,
		}
		g.onEvent(ev)
	}
}

func (g *Gateway) allSecrets() []string {
	var tracked []string
	if g.resolver != nil {
		tracked = g.resolver.TrackedSecrets()
	}
	if len(g.staticSecrets) == 0 {
		return tracked
	}
	out := make([]string, 0, len(tracked)+len(g.staticSecrets))
	out = append(out, tracked...)
	out = append(out, g.staticSecrets...)
	return out
}

func (g *Gateway) redactString(s string) string {
	return config.RedactSecrets(s, g.allSecrets()...)
}

func (g *Gateway) writeError(w http.ResponseWriter, status int, msg string) {
	http.Error(w, g.redactString(msg), status)
}

func mergeServices(primary []trectacore.EgressServiceConfig, egress *trectacore.EgressConfig) []trectacore.EgressServiceConfig {
	out := slices.Clone(primary)
	if egress == nil || len(egress.Services) == 0 {
		return out
	}
	seen := make(map[string]struct{}, len(out))
	for _, s := range out {
		seen[s.Name] = struct{}{}
	}
	for _, s := range egress.Services {
		if _, ok := seen[s.Name]; !ok {
			out = append(out, s)
		}
	}
	return out
}

func compileServices(
	raw []trectacore.EgressServiceConfig,
	guard *ssrf.Guard,
	customRT http.RoundTripper,
	redactingVCR *vcr.RedactingStore,
	vcrMode vcr.Mode,
	telemetry *Telemetry,
) ([]compiledService, error) {
	out := make([]compiledService, 0, len(raw))
	for i, svc := range raw {
		baseURL, err := url.Parse(strings.TrimSpace(svc.TargetBaseURL))
		if err != nil || baseURL.Scheme == "" || baseURL.Host == "" {
			return nil, fmt.Errorf("egress: service %q (index %d) invalid target_base_url %q", svc.Name, i, svc.TargetBaseURL)
		}
		scheme := strings.ToLower(baseURL.Scheme)
		if scheme != "http" && scheme != "https" {
			return nil, fmt.Errorf("egress: service %q unsupported target scheme %q", svc.Name, baseURL.Scheme)
		}

		hasMTLS := strings.TrimSpace(svc.MTLSClientCert) != "" ||
			strings.TrimSpace(svc.MTLSClientKey) != "" ||
			strings.TrimSpace(svc.MTLSCACert) != "" ||
			svc.InsecureSkipVerify

		var svcRT http.RoundTripper
		var ownedTransport *http.Transport
		if customRT != nil && !hasMTLS {
			svcRT = customRT
		} else {
			tr, trErr := buildServiceTransport(svc, guard)
			if trErr != nil {
				return nil, fmt.Errorf("egress: service %q transport: %w", svc.Name, trErr)
			}
			svcRT = tr
			ownedTransport = tr
		}

		if redactingVCR != nil && vcrMode != "" && vcrMode != vcr.ModeOff {
			svcRT = vcr.RoundTripper(vcrMode, redactingVCR, svcRT)
		}
		if telemetry != nil {
			svcRT = telemetry.WrapRoundTripper(svcRT)
		}

		out = append(out, compiledService{
			cfg:        svc,
			baseURL:    baseURL,
			pathPrefix: normalizePathPrefix(svc.PathPrefix),
			hostHeader: strings.ToLower(stripPort(strings.TrimSpace(svc.HostHeader))),
			rt:         svcRT,
			transport:  ownedTransport,
		})
	}

	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].hostHeader != "") != (out[j].hostHeader != "") {
			return out[i].hostHeader != ""
		}
		return len(out[i].pathPrefix) > len(out[j].pathPrefix)
	})
	return out, nil
}

func buildServiceTransport(svc trectacore.EgressServiceConfig, guard *ssrf.Guard) (*http.Transport, error) {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	if guard != nil {
		dialer.Control = guard.DialerControl()
	}

	var tlsCfg *tls.Config
	certSrc := strings.TrimSpace(svc.MTLSClientCert)
	keySrc := strings.TrimSpace(svc.MTLSClientKey)
	caSrc := strings.TrimSpace(svc.MTLSCACert)
	if certSrc != "" || keySrc != "" || caSrc != "" || svc.InsecureSkipVerify {
		tlsCfg = &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: svc.InsecureSkipVerify,
		}
		if certSrc != "" || keySrc != "" {
			cert, err := loadX509KeyPairFromPathOrPEM(certSrc, keySrc)
			if err != nil {
				return nil, fmt.Errorf("load client keypair: %w", err)
			}
			tlsCfg.Certificates = []tls.Certificate{cert}
		}
		if caSrc != "" {
			pool, err := loadCertPoolFromPathOrPEM(caSrc)
			if err != nil {
				return nil, fmt.Errorf("load ca cert: %w", err)
			}
			tlsCfg.RootCAs = pool
		}
	}

	return &http.Transport{
		DialContext:           dialer.DialContext,
		TLSClientConfig:       tlsCfg,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}, nil
}

func buildAuthenticator(cfg GatewayConfig) (*WorkloadAuthenticator, error) {
	var users []inbound.UserSpec
	users = append(users, cfg.Users...)

	var allowAnonymous bool
	if cfg.Auth != nil {
		users = append(users, cfg.Auth.Users...)
		for _, tok := range cfg.Auth.Tokens {
			if strings.TrimSpace(tok) != "" {
				users = append(users, inbound.UserSpec{Token: tok})
			}
		}
		mode := strings.ToLower(strings.TrimSpace(cfg.Auth.Mode))
		allowAnonymous = cfg.Auth.AllowAnonymous || (!cfg.Auth.Required && mode == "none")
	}

	var staticKeys map[string]string
	var jwtIssuer, jwtAudience string
	jwtSigner := cfg.JWTSigner
	if cfg.Egress != nil {
		staticKeys = cfg.Egress.APIKeys
		jwtIssuer = cfg.Egress.JWTIssuer
		jwtAudience = cfg.Egress.JWTAudience
		if jwtSigner == nil && strings.TrimSpace(cfg.Egress.JWTSecret) != "" {
			signer, err := fjwt.NewSigner(fjwt.Key{
				Algorithm: fjwt.HS256,
				Secret:    []byte(cfg.Egress.JWTSecret),
			})
			if err != nil {
				return nil, fmt.Errorf("egress: init jwt signer: %w", err)
			}
			jwtSigner = signer
		}
	}

	return NewWorkloadAuthenticator(AuthConfig{
		APIKeyAuth:     cfg.APIKeyAuth,
		StaticAPIKeys:  staticKeys,
		JWTSigner:      jwtSigner,
		JWTIssuer:      jwtIssuer,
		JWTAudience:    jwtAudience,
		OIDCVerifier:   cfg.OIDCVerifier,
		Users:          users,
		AllowAnonymous: allowAnonymous,
	}), nil
}

func buildServerTLSConfig(spec *inbound.TLSSpec) (*tls.Config, error) {
	if spec == nil {
		return nil, nil
	}
	hasCert := strings.TrimSpace(spec.CertPEM) != "" || strings.TrimSpace(spec.CertPath) != ""
	if !spec.Enabled && !hasCert {
		return nil, nil
	}

	minVersion := uint16(tls.VersionTLS12)
	switch strings.ToLower(strings.TrimSpace(spec.MinVersion)) {
	case "", "1.2", "tls1.2", "tlsv1.2":
		minVersion = tls.VersionTLS12
	case "1.3", "tls1.3", "tlsv1.3":
		minVersion = tls.VersionTLS13
	default:
		return nil, fmt.Errorf("egress: unsupported tls min_version %q", spec.MinVersion)
	}

	nextProtos := []string{"h2", "http/1.1"}
	if len(spec.ALPN) > 0 {
		nextProtos = slices.Clone(spec.ALPN)
	}

	tlsCfg := &tls.Config{
		MinVersion: minVersion,
		NextProtos: nextProtos,
	}

	if strings.TrimSpace(spec.CertPEM) != "" || strings.TrimSpace(spec.KeyPEM) != "" {
		cert, err := tls.X509KeyPair([]byte(spec.CertPEM), []byte(spec.KeyPEM))
		if err != nil {
			return nil, fmt.Errorf("egress: load tls cert/key pem: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
	} else if strings.TrimSpace(spec.CertPath) != "" || strings.TrimSpace(spec.KeyPath) != "" {
		cert, err := tls.LoadX509KeyPair(spec.CertPath, spec.KeyPath)
		if err != nil {
			return nil, fmt.Errorf("egress: load tls cert/key files: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
	}

	clientCA := strings.TrimSpace(spec.ClientCA)
	clientCAPEM := strings.TrimSpace(spec.ClientCAPEM)
	if clientCA != "" || clientCAPEM != "" {
		pool := x509.NewCertPool()
		if clientCAPEM != "" {
			if !pool.AppendCertsFromPEM([]byte(spec.ClientCAPEM)) {
				return nil, errors.New("egress: invalid tls.client_ca_pem")
			}
		}
		if clientCA != "" {
			pemBytes, err := os.ReadFile(clientCA)
			if err != nil {
				return nil, fmt.Errorf("egress: read tls.client_ca %q: %w", clientCA, err)
			}
			if !pool.AppendCertsFromPEM(pemBytes) {
				return nil, fmt.Errorf("egress: invalid tls.client_ca %q", clientCA)
			}
		}
		tlsCfg.ClientCAs = pool
	}

	if spec.RequireClientCert {
		tlsCfg.ClientAuth = tls.RequireAndVerifyClientCert
	} else if tlsCfg.ClientCAs != nil {
		tlsCfg.ClientAuth = tls.VerifyClientCertIfGiven
	}

	return tlsCfg, nil
}

func loadX509KeyPairFromPathOrPEM(certSrc, keySrc string) (tls.Certificate, error) {
	if strings.Contains(certSrc, "-----BEGIN") || strings.Contains(keySrc, "-----BEGIN") {
		return tls.X509KeyPair([]byte(certSrc), []byte(keySrc))
	}
	return tls.LoadX509KeyPair(certSrc, keySrc)
}

func loadCertPoolFromPathOrPEM(caSrc string) (*x509.CertPool, error) {
	var pemBytes []byte
	if strings.Contains(caSrc, "-----BEGIN") {
		pemBytes = []byte(caSrc)
	} else {
		var err error
		pemBytes, err = os.ReadFile(caSrc)
		if err != nil {
			return nil, err
		}
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, errors.New("invalid CA PEM")
	}
	return pool, nil
}

func collectStaticSecrets(cfg GatewayConfig) []string {
	var out []string
	add := func(s string) {
		if s != "" {
			out = append(out, s)
		}
	}
	if cfg.Egress != nil {
		add(cfg.Egress.VaultToken)
		add(cfg.Egress.JWTSecret)
		for k := range cfg.Egress.APIKeys {
			add(k)
		}
	}
	for _, u := range cfg.Users {
		add(u.Token)
		add(u.Password)
	}
	if cfg.Auth != nil {
		for _, u := range cfg.Auth.Users {
			add(u.Token)
			add(u.Password)
		}
		for _, tok := range cfg.Auth.Tokens {
			add(tok)
		}
	}
	return out
}

func egressServicesFromSpec(in []inbound.EgressServiceSpec) []trectacore.EgressServiceConfig {
	if len(in) == 0 {
		return nil
	}
	out := make([]trectacore.EgressServiceConfig, len(in))
	for i, s := range in {
		var rl *trectacore.RateLimitConfig
		if s.RateLimit != nil {
			rl = &trectacore.RateLimitConfig{
				RequestsPerSecond: s.RateLimit.RequestsPerSecond,
				Burst:             s.RateLimit.Burst,
				MaxConcurrent:     s.RateLimit.MaxConcurrent,
				BandwidthBytesPS:  s.RateLimit.BandwidthBytesPS,
				MonthlyQuotaBytes: s.RateLimit.MonthlyQuotaBytes,
				Window:            s.RateLimit.Window,
			}
		}
		out[i] = trectacore.EgressServiceConfig{
			Name:               s.Name,
			PathPrefix:         s.PathPrefix,
			HostHeader:         s.HostHeader,
			TargetBaseURL:      s.TargetBaseURL,
			InjectHeaders:      cloneStringMap(s.InjectHeaders),
			StripHeaders:       slices.Clone(s.StripHeaders),
			MTLSClientCert:     s.MTLSClientCert,
			MTLSClientKey:      s.MTLSClientKey,
			MTLSCACert:         s.MTLSCACert,
			InsecureSkipVerify: s.InsecureSkipVerify,
			AllowedSubjects:    slices.Clone(s.AllowedSubjects),
			RateLimit:          rl,
			CacheTTL:           s.CacheTTL,
		}
	}
	return out
}

func egressConfigFromSpec(in *inbound.EgressSpec) *trectacore.EgressConfig {
	if in == nil {
		return nil
	}
	return &trectacore.EgressConfig{
		Services:      egressServicesFromSpec(in.Services),
		RedisAddr:     in.RedisAddr,
		RedisPassword: in.RedisPassword,
		RedisDB:       in.RedisDB,
		VaultAddr:     in.VaultAddr,
		VaultToken:    in.VaultToken,
		JWTIssuer:     in.JWTIssuer,
		JWTAudience:   in.JWTAudience,
		JWTSecret:     in.JWTSecret,
		JWKSURL:       in.JWKSURL,
		APIKeys:       cloneStringMap(in.APIKeys),
		AuditEnabled:  in.AuditEnabled,
		AuditLogPath:  in.AuditLogPath,
		OTelEndpoint:  in.OTelEndpoint,
		OTelService:   in.OTelService,
	}
}

func rateLimitPolicyFromConfig(in *trectacore.RateLimitConfig) RateLimitPolicy {
	if in == nil {
		return RateLimitPolicy{}
	}
	return RateLimitPolicy{
		RequestsPerSecond: in.RequestsPerSecond,
		Burst:             in.Burst,
		MaxConcurrent:     in.MaxConcurrent,
		BandwidthBytesPS:  in.BandwidthBytesPS,
		MonthlyQuotaBytes: in.MonthlyQuotaBytes,
		Window:            in.Window,
	}
}

func normalizePathPrefix(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || p == "/" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return strings.TrimRight(p, "/")
}

func matchPathPrefix(reqPath, prefix string) bool {
	if prefix == "" {
		return true
	}
	return reqPath == prefix || strings.HasPrefix(reqPath, prefix+"/")
}

func joinTargetURL(base *url.URL, prefix string, reqURL *url.URL) *url.URL {
	out := *base
	reqPath := reqURL.Path
	if prefix != "" {
		reqPath = strings.TrimPrefix(reqPath, prefix)
	}
	basePath := strings.TrimRight(base.Path, "/")
	remPath := strings.TrimLeft(reqPath, "/")
	switch {
	case basePath == "" && remPath == "":
		out.Path = "/"
	case basePath == "":
		out.Path = "/" + remPath
	case remPath == "":
		out.Path = basePath
	default:
		out.Path = basePath + "/" + remPath
	}
	out.RawPath = ""
	out.RawQuery = reqURL.RawQuery
	return &out
}

func resolveURLPort(u *url.URL) (uint16, error) {
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil {
			return 0, err
		}
		return uint16(n), nil
	}
	if strings.EqualFold(u.Scheme, "https") {
		return 443, nil
	}
	return 80, nil
}

func stripPort(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return strings.Trim(hostport, "[]")
}

func clientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	return stripPort(r.RemoteAddr)
}

func isHopByHopHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailers", "transfer-encoding", "upgrade":
		return true
	default:
		return false
	}
}

func cloneStringMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
