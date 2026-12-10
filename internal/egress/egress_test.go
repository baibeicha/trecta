package egress

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta/audit"
	"github.com/baibeicha/flecta/auth/apikey"
	fjwt "github.com/baibeicha/flecta/auth/jwt"
	"github.com/baibeicha/flecta/web/metrics"
	ivcr "github.com/baibeicha/trecta/internal/vcr"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/inbound"
	"github.com/baibeicha/trectacore/pipeline"
	"github.com/baibeicha/trectacore/ssrf"
	"github.com/baibeicha/trectacore/vcr"
)

type captureAuditSink struct {
	mu     sync.Mutex
	events []audit.Event
}

func (s *captureAuditSink) Write(_ context.Context, ev audit.Event) error {
	s.mu.Lock()
	s.events = append(s.events, ev)
	s.mu.Unlock()
	return nil
}

func (s *captureAuditSink) Events() []audit.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]audit.Event, len(s.events))
	copy(out, s.events)
	return out
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type testPKI struct {
	caCert    *x509.Certificate
	caKey     *ecdsa.PrivateKey
	caCertPEM []byte
}

func newTestPKI(t *testing.T) *testPKI {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		t.Fatalf("generate CA serial: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "trecta-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}
	caCertPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	return &testPKI{
		caCert:    caCert,
		caKey:     caKey,
		caCertPEM: caCertPEM,
	}
}

func (p *testPKI) issueCert(t *testing.T, cn string, isServer bool) (certPEM, keyPEM []byte, tlsCert tls.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate cert key: %v", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		t.Fatalf("generate cert serial: %v", err)
	}
	extUsage := []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	if isServer {
		extUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  extUsage,
		DNSNames:     []string{"localhost", cn},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.caCert, &key.PublicKey, p.caKey)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	tlsCert, err = tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("load x509 keypair: %v", err)
	}
	return certPEM, keyPEM, tlsCert
}

func TestEgressCredentialInjectionAndStrictRedact(t *testing.T) {
	const (
		injectedSecret = "sk-live-super-secret-9999"
	)

	var (
		mu              sync.Mutex
		gotAuthHeader   string
		gotAPIKeyHeader string
		gotInternalHdr  string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuthHeader = r.Header.Get("Authorization")
		gotAPIKeyHeader = r.Header.Get("X-API-Key")
		gotInternalHdr = r.Header.Get("X-Trecta-Internal")
		mu.Unlock()

		if r.URL.Path == "/v1/err" {
			w.Header().Set("X-Upstream-Err", "upstream failed with token "+injectedSecret)
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"bad gateway"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Upstream-Debug", "used "+injectedSecret)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	apiAuth, err := apikey.New(apikey.NewMemoryStore(), nil)
	if err != nil {
		t.Fatalf("apikey.New: %v", err)
	}
	keyID, keySecret, err := apiAuth.Issue(context.Background(), "agent-alpha", nil, nil, 0)
	if err != nil {
		t.Fatalf("apikey.Issue: %v", err)
	}
	clientAPIKey := "flk_" + keyID + "_" + keySecret

	sqliteStore, err := ivcr.OpenSQLite(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("ivcr.OpenSQLite: %v", err)
	}
	defer func() { _ = sqliteStore.Close() }()

	var logBuf syncBuffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	auditSink := &captureAuditSink{}
	auditor := NewAuditor(auditSink, logger)

	var (
		eventsMu sync.Mutex
		events   []pipeline.TrafficEvent
	)

	secrets := NewMapSecretProvider(map[string]map[string]any{
		"kv/openai": {"api_key": injectedSecret},
	})

	gw, err := NewGateway(GatewayConfig{
		Services: []trectacore.EgressServiceConfig{
			{
				Name:          "openai",
				PathPrefix:    "/openai",
				TargetBaseURL: upstream.URL,
				InjectHeaders: map[string]string{
					"Authorization": "Bearer vault://kv/openai#api_key",
				},
			},
		},
		SecretProvider: secrets,
		APIKeyAuth:     apiAuth,
		Auditor:        auditor,
		VCRStore:       sqliteStore,
		VCRMode:        vcr.ModeRecord,
		Logger:         logger,
		OnEvent: func(ev pipeline.TrafficEvent) {
			eventsMu.Lock()
			events = append(events, ev)
			eventsMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	defer func() { _ = gw.Shutdown(context.Background()) }()

	// 1. Normal request: verify credential injection & stripping of X-API-Key / X-Trecta-Internal.
	req := httptest.NewRequest(http.MethodPost, "/openai/v1/chat", strings.NewReader(`{"prompt":"hi"}`))
	req.Header.Set("X-API-Key", clientAPIKey)
	req.Header.Set("X-Trecta-Internal", "drop-me")
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	if gotAuthHeader != "Bearer "+injectedSecret {
		t.Fatalf("upstream Authorization = %q, want %q", gotAuthHeader, "Bearer "+injectedSecret)
	}
	if gotAPIKeyHeader != "" {
		t.Fatalf("upstream unexpectedly received X-API-Key: %q", gotAPIKeyHeader)
	}
	if gotInternalHdr != "" {
		t.Fatalf("upstream unexpectedly received X-Trecta-Internal: %q", gotInternalHdr)
	}
	mu.Unlock()

	if strings.Contains(rec.Header().Get("X-Upstream-Debug"), injectedSecret) {
		t.Fatalf("response header leaked secret: %q", rec.Header().Get("X-Upstream-Debug"))
	}

	// 2. Error response from upstream echoing secret in header.
	errReq := httptest.NewRequest(http.MethodGet, "/openai/v1/err", nil)
	errReq.Header.Set("X-API-Key", clientAPIKey)
	errReq.Header.Set("X-Trecta-Internal", "drop-me")
	errRec := httptest.NewRecorder()
	gw.ServeHTTP(errRec, errReq)

	if errRec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", errRec.Code)
	}
	for _, forbidden := range []string{injectedSecret, clientAPIKey} {
		if strings.Contains(errRec.Header().Get("X-Upstream-Err"), forbidden) || strings.Contains(errRec.Body.String(), forbidden) {
			t.Fatalf("HTTP error response leaked %q", forbidden)
		}
	}

	// 3. Verify VCR SQLite store has no plaintext secrets.
	interactions, err := sqliteStore.List(context.Background(), 20)
	if err != nil {
		t.Fatalf("sqliteStore.List: %v", err)
	}
	if len(interactions) != 2 {
		t.Fatalf("expected 2 VCR interactions, got %d", len(interactions))
	}
	vcrJSON, err := json.Marshal(interactions)
	if err != nil {
		t.Fatalf("marshal VCR interactions: %v", err)
	}
	for _, forbidden := range []string{injectedSecret, clientAPIKey} {
		if strings.Contains(string(vcrJSON), forbidden) {
			t.Fatalf("VCR store leaked %q: %s", forbidden, string(vcrJSON))
		}
	}

	// 4. Verify audit events have no plaintext secrets.
	auditEvents := auditSink.Events()
	if len(auditEvents) != 2 {
		t.Fatalf("expected 2 audit events, got %d", len(auditEvents))
	}
	auditJSON, err := json.Marshal(auditEvents)
	if err != nil {
		t.Fatalf("marshal audit events: %v", err)
	}
	for _, forbidden := range []string{injectedSecret, clientAPIKey} {
		if strings.Contains(string(auditJSON), forbidden) {
			t.Fatalf("audit events leaked %q: %s", forbidden, string(auditJSON))
		}
	}

	// 5. Verify slog logs have no plaintext secrets.
	logsStr := logBuf.String()
	for _, forbidden := range []string{injectedSecret, clientAPIKey} {
		if strings.Contains(logsStr, forbidden) {
			t.Fatalf("slog logs leaked %q: %s", forbidden, logsStr)
		}
	}

	// 6. Verify TrafficEvents have no plaintext secrets.
	eventsMu.Lock()
	evCopy := append([]pipeline.TrafficEvent(nil), events...)
	eventsMu.Unlock()
	if len(evCopy) != 2 {
		t.Fatalf("expected 2 TrafficEvents, got %d", len(evCopy))
	}
	evJSON, err := json.Marshal(evCopy)
	if err != nil {
		t.Fatalf("marshal TrafficEvents: %v", err)
	}
	for _, forbidden := range []string{injectedSecret, clientAPIKey} {
		if strings.Contains(string(evJSON), forbidden) {
			t.Fatalf("TrafficEvents leaked %q: %s", forbidden, string(evJSON))
		}
	}
}

func TestEgressAuthModesAndAllowedSubjects(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()

	pki := newTestPKI(t)
	srvCertPEM, srvKeyPEM, _ := pki.issueCert(t, "egress.local", true)
	_, _, allowedClientCert := pki.issueCert(t, "svc-allowed", false)
	_, _, deniedClientCert := pki.issueCert(t, "svc-denied", false)

	jwtSigner, err := fjwt.NewSigner(fjwt.Key{
		Algorithm: fjwt.HS256,
		Secret:    []byte("0123456789abcdef0123456789abcdef"),
	})
	if err != nil {
		t.Fatalf("fjwt.NewSigner: %v", err)
	}

	apiAuth, err := apikey.New(apikey.NewMemoryStore(), nil)
	if err != nil {
		t.Fatalf("apikey.New: %v", err)
	}
	allowedID, allowedSecret, err := apiAuth.Issue(context.Background(), "svc-allowed", nil, nil, 0)
	if err != nil {
		t.Fatalf("apikey.Issue allowed: %v", err)
	}
	allowedKey := "flk_" + allowedID + "_" + allowedSecret
	deniedID, deniedSecret, err := apiAuth.Issue(context.Background(), "svc-denied", nil, nil, 0)
	if err != nil {
		t.Fatalf("apikey.Issue denied: %v", err)
	}
	deniedKey := "flk_" + deniedID + "_" + deniedSecret

	var (
		mu         sync.Mutex
		lastSubj   pipeline.Subject
		hasLastSub bool
	)
	gw, err := NewGateway(GatewayConfig{
		Services: []trectacore.EgressServiceConfig{
			{
				Name:            "restricted",
				PathPrefix:      "/api",
				TargetBaseURL:   upstream.URL,
				AllowedSubjects: []string{"svc-allowed", "apikey:" + allowedID},
			},
		},
		TLS: &inbound.TLSSpec{
			Enabled:           true,
			CertPEM:           string(srvCertPEM),
			KeyPEM:            string(srvKeyPEM),
			ClientCAPEM:       string(pki.caCertPEM),
			RequireClientCert: true,
		},
		APIKeyAuth: apiAuth,
		JWTSigner:  jwtSigner,
		OnEvent: func(ev pipeline.TrafficEvent) {
			mu.Lock()
			lastSubj = ev.Request.Subject
			hasLastSub = true
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	defer func() { _ = gw.Shutdown(context.Background()) }()

	// Missing / invalid auth -> 401
	for _, tc := range []struct {
		name   string
		header string
		value  string
	}{
		{name: "missing", header: "", value: ""},
		{name: "invalid_apikey", header: "X-API-Key", value: "flk_bad_secret"},
		{name: "invalid_jwt", header: "Authorization", value: "Bearer not-a-jwt"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
		if tc.header != "" {
			req.Header.Set(tc.header, tc.value)
		}
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: expected 401, got %d", tc.name, rec.Code)
		}
	}

	// JWT auth: allowed vs denied
	allowedJWT, err := jwtSigner.Sign(fjwt.Claims{
		Subject:   "svc-allowed",
		ExpiresAt: time.Now().Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("Sign allowed JWT: %v", err)
	}
	deniedJWT, err := jwtSigner.Sign(fjwt.Claims{
		Subject:   "svc-denied",
		ExpiresAt: time.Now().Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("Sign denied JWT: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
	req.Header.Set("Authorization", "Bearer "+allowedJWT)
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("allowed JWT: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	if !hasLastSub || lastSubj.ID != "svc-allowed" || lastSubj.AuthMethod != "jwt" {
		t.Fatalf("unexpected JWT subject: %+v", lastSubj)
	}
	mu.Unlock()

	req = httptest.NewRequest(http.MethodGet, "/api/ping", nil)
	req.Header.Set("Authorization", "Bearer "+deniedJWT)
	rec = httptest.NewRecorder()
	gw.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("denied JWT: expected 403, got %d", rec.Code)
	}

	// API key auth: allowed vs denied
	req = httptest.NewRequest(http.MethodGet, "/api/ping", nil)
	req.Header.Set("X-API-Key", allowedKey)
	rec = httptest.NewRecorder()
	gw.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("allowed apikey: expected 200, got %d", rec.Code)
	}
	mu.Lock()
	if lastSubj.ID != "apikey:"+allowedID || lastSubj.AuthMethod != "apikey" {
		t.Fatalf("unexpected apikey subject: %+v", lastSubj)
	}
	mu.Unlock()

	req = httptest.NewRequest(http.MethodGet, "/api/ping", nil)
	req.Header.Set("X-API-Key", deniedKey)
	rec = httptest.NewRecorder()
	gw.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("denied apikey: expected 403, got %d", rec.Code)
	}

	// Incoming mTLS listener with ClientCA + RequireClientCert
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- gw.Serve(ln)
	}()

	caPool := x509.NewCertPool()
	caPool.AppendCertsFromPEM(pki.caCertPEM)

	newMTLSClient := func(cert *tls.Certificate) *http.Client {
		tlsCfg := &tls.Config{
			RootCAs: caPool,
		}
		if cert != nil {
			tlsCfg.Certificates = []tls.Certificate{*cert}
		}
		return &http.Client{
			Transport: &http.Transport{TLSClientConfig: tlsCfg},
		}
	}

	// Allowed mTLS client
	resp, err := newMTLSClient(&allowedClientCert).Get("https://" + ln.Addr().String() + "/api/ping")
	if err != nil {
		t.Fatalf("mTLS allowed client request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mTLS allowed client: expected 200, got %d", resp.StatusCode)
	}
	mu.Lock()
	if lastSubj.ID != "svc-allowed" || lastSubj.AuthMethod != "mtls" {
		t.Fatalf("unexpected mTLS subject: %+v", lastSubj)
	}
	mu.Unlock()

	// Denied mTLS client -> 403
	resp, err = newMTLSClient(&deniedClientCert).Get("https://" + ln.Addr().String() + "/api/ping")
	if err != nil {
		t.Fatalf("mTLS denied client request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("mTLS denied client: expected 403, got %d", resp.StatusCode)
	}

	// Missing mTLS client cert -> TLS handshake error
	if _, err := newMTLSClient(nil).Get("https://" + ln.Addr().String() + "/api/ping"); err == nil {
		t.Fatal("expected TLS handshake error when client cert is missing")
	}

	_ = gw.Shutdown(context.Background())
	if err := <-serveErrCh; err != nil {
		t.Fatalf("gw.Serve returned error: %v", err)
	}
}

func TestEgressExternalMTLS(t *testing.T) {
	pki := newTestPKI(t)
	_, _, upstreamCert := pki.issueCert(t, "partner.local", true)
	gwClientCertPEM, gwClientKeyPEM, _ := pki.issueCert(t, "trecta-gateway-client", false)

	caPool := x509.NewCertPool()
	caPool.AppendCertsFromPEM(pki.caCertPEM)

	var seenCN string
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
			seenCN = r.TLS.PeerCertificates[0].Subject.CommonName
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("mtls-ok"))
	}))
	upstream.TLS = &tls.Config{
		Certificates: []tls.Certificate{upstreamCert},
		ClientCAs:    caPool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS12,
	}
	upstream.StartTLS()
	defer upstream.Close()

	tmpDir := t.TempDir()
	certFile := filepath.Join(tmpDir, "client.crt")
	keyFile := filepath.Join(tmpDir, "client.key")
	caFile := filepath.Join(tmpDir, "ca.crt")
	if err := os.WriteFile(certFile, gwClientCertPEM, 0o600); err != nil {
		t.Fatalf("write client cert: %v", err)
	}
	if err := os.WriteFile(keyFile, gwClientKeyPEM, 0o600); err != nil {
		t.Fatalf("write client key: %v", err)
	}
	if err := os.WriteFile(caFile, pki.caCertPEM, 0o600); err != nil {
		t.Fatalf("write ca cert: %v", err)
	}

	gw, err := NewGateway(GatewayConfig{
		Services: []trectacore.EgressServiceConfig{
			{
				Name:           "partner",
				PathPrefix:     "/partner",
				TargetBaseURL:  upstream.URL,
				MTLSClientCert: certFile,
				MTLSClientKey:  keyFile,
				MTLSCACert:     caFile,
			},
		},
		Auth: &inbound.AuthSpec{AllowAnonymous: true},
	})
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	defer func() { _ = gw.Shutdown(context.Background()) }()

	req := httptest.NewRequest(http.MethodGet, "/partner/status", nil)
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if seenCN != "trecta-gateway-client" {
		t.Fatalf("upstream saw client CN %q, want %q", seenCN, "trecta-gateway-client")
	}
}

func TestEgressSSRFBlocking(t *testing.T) {
	guard, err := ssrf.NewGuard(ssrf.Policy{DenyPrivateNetworks: true})
	if err != nil {
		t.Fatalf("ssrf.NewGuard: %v", err)
	}
	auditSink := &captureAuditSink{}
	auditor := NewAuditor(auditSink, slog.New(slog.NewTextHandler(io.Discard, nil)))
	tel, err := NewTelemetry(TelemetryConfig{
		ServiceName: "trecta-egress-ssrf-test",
		Metrics:     metrics.NewRegistry(),
	})
	if err != nil {
		t.Fatalf("NewTelemetry: %v", err)
	}
	defer func() { _ = tel.Shutdown(context.Background()) }()

	gw, err := NewGateway(GatewayConfig{
		Services: []trectacore.EgressServiceConfig{
			{
				Name:          "loopback",
				PathPrefix:    "/loopback",
				TargetBaseURL: "http://127.0.0.1:8080",
			},
			{
				Name:          "metadata",
				PathPrefix:    "/metadata",
				TargetBaseURL: "http://169.254.169.254",
			},
		},
		Guard:     guard,
		Auth:      &inbound.AuthSpec{AllowAnonymous: true},
		Auditor:   auditor,
		Telemetry: tel,
	})
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	defer func() { _ = gw.Shutdown(context.Background()) }()

	for _, path := range []string{"/loopback/admin", "/metadata/latest/meta-data/"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: expected 403 Forbidden, got %d: %s", path, rec.Code, rec.Body.String())
		}
	}

	events := auditSink.Events()
	if len(events) != 2 {
		t.Fatalf("expected 2 audit events, got %d", len(events))
	}
	for i, ev := range events {
		if ev.Metadata["ssrf_blocked"] != "true" {
			t.Fatalf("audit event %d ssrf_blocked = %q, want true", i, ev.Metadata["ssrf_blocked"])
		}
		if ev.Result != audit.ResultDenied {
			t.Fatalf("audit event %d result = %q, want %q", i, ev.Result, audit.ResultDenied)
		}
	}

	var ssrfMetricCount float64
	for _, s := range tel.Metrics().Snapshot() {
		if s.Name == "trecta_egress_ssrf_blocked_total" {
			ssrfMetricCount += s.Value
		}
	}
	if ssrfMetricCount != 2 {
		t.Fatalf("trecta_egress_ssrf_blocked_total = %v, want 2", ssrfMetricCount)
	}
}

func TestEgressRateLimitConcurrencyAndSingleflightCache(t *testing.T) {
	// 1. Token-bucket rate limit -> 429 with Retry-After after burst.
	t.Run("TokenBucket", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()

		gw, err := NewGateway(GatewayConfig{
			Services: []trectacore.EgressServiceConfig{
				{
					Name:          "rl",
					PathPrefix:    "/rl",
					TargetBaseURL: upstream.URL,
					RateLimit: &trectacore.RateLimitConfig{
						RequestsPerSecond: 1,
						Burst:             2,
					},
				},
			},
			Auth: &inbound.AuthSpec{AllowAnonymous: true},
		})
		if err != nil {
			t.Fatalf("NewGateway: %v", err)
		}
		defer func() { _ = gw.Shutdown(context.Background()) }()

		for i := range 2 {
			req := httptest.NewRequest(http.MethodGet, "/rl/item", nil)
			rec := httptest.NewRecorder()
			gw.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("burst request %d: expected 200, got %d", i, rec.Code)
			}
		}

		req := httptest.NewRequest(http.MethodGet, "/rl/item", nil)
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("over-burst request: expected 429, got %d", rec.Code)
		}
		if rec.Header().Get("Retry-After") == "" {
			t.Fatal("expected Retry-After header on 429 response")
		}
	})

	// 2. MaxConcurrent: 1 -> concurrent request gets 429.
	t.Run("MaxConcurrent", func(t *testing.T) {
		entered := make(chan struct{})
		releaseUpstream := make(chan struct{})
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-releaseUpstream
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()

		gw, err := NewGateway(GatewayConfig{
			Services: []trectacore.EgressServiceConfig{
				{
					Name:          "conc",
					PathPrefix:    "/conc",
					TargetBaseURL: upstream.URL,
					RateLimit: &trectacore.RateLimitConfig{
						MaxConcurrent: 1,
					},
				},
			},
			Auth: &inbound.AuthSpec{AllowAnonymous: true},
		})
		if err != nil {
			t.Fatalf("NewGateway: %v", err)
		}
		defer func() { _ = gw.Shutdown(context.Background()) }()

		firstDone := make(chan int, 1)
		go func() {
			req := httptest.NewRequest(http.MethodGet, "/conc/slow", nil)
			rec := httptest.NewRecorder()
			gw.ServeHTTP(rec, req)
			firstDone <- rec.Code
		}()

		<-entered
		secondReq := httptest.NewRequest(http.MethodGet, "/conc/slow", nil)
		secondRec := httptest.NewRecorder()
		gw.ServeHTTP(secondRec, secondReq)
		if secondRec.Code != http.StatusTooManyRequests {
			t.Fatalf("concurrent request: expected 429, got %d", secondRec.Code)
		}

		close(releaseUpstream)
		if code := <-firstDone; code != http.StatusOK {
			t.Fatalf("first request: expected 200, got %d", code)
		}
	})

	// 3. CacheTTL: 5s on GET -> 10 concurrent identical GETs hit upstream once, next GET returns X-Cache: HIT.
	t.Run("SingleflightAndCacheHit", func(t *testing.T) {
		var upstreamHits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upstreamHits.Add(1)
			time.Sleep(40 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"cached":"value"}`))
		}))
		defer upstream.Close()

		gw, err := NewGateway(GatewayConfig{
			Services: []trectacore.EgressServiceConfig{
				{
					Name:          "cached-svc",
					PathPrefix:    "/cache",
					TargetBaseURL: upstream.URL,
					CacheTTL:      5 * time.Second,
				},
			},
			Auth: &inbound.AuthSpec{AllowAnonymous: true},
		})
		if err != nil {
			t.Fatalf("NewGateway: %v", err)
		}
		defer func() { _ = gw.Shutdown(context.Background()) }()

		const workers = 10
		var wg sync.WaitGroup
		wg.Add(workers)
		start := make(chan struct{})
		for range workers {
			go func() {
				defer wg.Done()
				<-start
				req := httptest.NewRequest(http.MethodGet, "/cache/data?x=1", nil)
				rec := httptest.NewRecorder()
				gw.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("concurrent GET status = %d", rec.Code)
				}
				if rec.Body.String() != `{"cached":"value"}` {
					t.Errorf("unexpected body %q", rec.Body.String())
				}
			}()
		}
		close(start)
		wg.Wait()

		if hits := upstreamHits.Load(); hits != 1 {
			t.Fatalf("upstream hits = %d, want 1 (singleflight)", hits)
		}

		nextReq := httptest.NewRequest(http.MethodGet, "/cache/data?x=1", nil)
		nextRec := httptest.NewRecorder()
		gw.ServeHTTP(nextRec, nextReq)
		if nextRec.Code != http.StatusOK {
			t.Fatalf("cached GET status = %d", nextRec.Code)
		}
		if got := nextRec.Header().Get("X-Cache"); got != "HIT" {
			t.Fatalf("X-Cache = %q, want HIT", got)
		}
		if hits := upstreamHits.Load(); hits != 1 {
			t.Fatalf("upstream hits after cache hit = %d, want 1", hits)
		}
	})
}

func TestEgressObservabilityMetricsAndRegistry(t *testing.T) {
	reg := inbound.NewRegistry()
	tel, err := NewTelemetry(TelemetryConfig{
		ServiceName: "trecta-egress-obs-test",
		Metrics:     metrics.NewRegistry(),
	})
	if err != nil {
		t.Fatalf("NewTelemetry: %v", err)
	}
	defer func() { _ = tel.Shutdown(context.Background()) }()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("metrics-ok"))
	}))
	defer upstream.Close()

	RegisterInbound(reg, func(cfg *GatewayConfig) {
		cfg.Telemetry = tel
		cfg.Auth = &inbound.AuthSpec{AllowAnonymous: true}
	})

	for _, typ := range []string{"reverse-egress", "egress"} {
		if !reg.Has(typ) {
			t.Fatalf("expected inbound.Registry to have %q", typ)
		}
		srv, err := reg.Build(inbound.Spec{
			Type: typ,
			Services: []inbound.EgressServiceSpec{
				{
					Name:          "obs-" + typ,
					PathPrefix:    "/obs",
					TargetBaseURL: upstream.URL,
				},
			},
		})
		if err != nil {
			t.Fatalf("reg.Build(%q): %v", typ, err)
		}
		handler, ok := srv.(http.Handler)
		if !ok {
			t.Fatalf("built %q server does not implement http.Handler", typ)
		}
		req := httptest.NewRequest(http.MethodGet, "/obs/health", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%q request status = %d", typ, rec.Code)
		}
		_ = srv.Shutdown(context.Background())
	}

	var total float64
	for _, s := range tel.Metrics().Snapshot() {
		if s.Name == "trecta_egress_requests_total" {
			total += s.Value
		}
	}
	if total != 2 {
		t.Fatalf("trecta_egress_requests_total = %v, want 2", total)
	}
}
