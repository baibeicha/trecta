package serverrt

import (
	"bufio"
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
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/trectacore"
)

func TestBuildAppNonLoopbackRequiresTokenOrTLS(t *testing.T) {
	_, err := BuildApp(Options{
		ListenAddr:     "127.0.0.1:0",
		ListenOverride: true,
		AdminAddr:      "0.0.0.0:9091",
		AdminSet:       true,
	})
	if err == nil {
		t.Fatal("expected error binding non-loopback admin without token or TLS")
	}
	if !strings.Contains(err.Error(), "admin-token") {
		t.Fatalf("expected error mentioning admin-token, got: %v", err)
	}
}

func TestBuildAppNonLoopbackRequiresTokenEvenWithTLSEnabled(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "server.yaml")
	const cfgYAML = `flecta:
  http:
    addr: "0.0.0.0:9091"
    tls: true
trecta:
  version: 1
  default_outbound: direct
`
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := BuildApp(Options{
		ConfigPath:     cfgPath,
		ListenAddr:     "127.0.0.1:0",
		ListenOverride: true,
	})
	if err == nil {
		t.Fatal("expected error binding non-loopback admin with TLS enabled but no admin-token")
	}
	if !strings.Contains(err.Error(), "admin-token") {
		t.Fatalf("expected error mentioning admin-token, got: %v", err)
	}
}

func TestRunnerRoutesCSRFProtection(t *testing.T) {
	app, err := BuildApp(Options{
		ListenAddr:     "127.0.0.1:0",
		ListenOverride: true,
		AdminAddr:      "127.0.0.1:0",
		AdminSet:       true,
	})
	if err != nil {
		t.Fatalf("BuildApp: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() {
		_ = app.Close(context.Background())
	}()

	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("resolve web.Server: %v", err)
	}
	baseURL := "http://" + srv.Addr()

	// Evil Origin -> 403
	reqEvil, _ := http.NewRequest(http.MethodPost, baseURL+"/api/v1/reload", bytes.NewReader([]byte(`{}`)))
	reqEvil.Header.Set("Origin", "https://evil.com")
	reqEvil.Header.Set("Content-Type", "application/json")
	respEvil, err := http.DefaultClient.Do(reqEvil)
	if err != nil {
		t.Fatalf("POST /api/v1/reload evil origin: %v", err)
	}
	_ = respEvil.Body.Close()
	if respEvil.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for evil Origin, got %d", respEvil.StatusCode)
	}

	// text/plain -> 403
	reqText, _ := http.NewRequest(http.MethodPost, baseURL+"/api/v1/reload", bytes.NewReader([]byte(`{}`)))
	reqText.Header.Set("Content-Type", "text/plain")
	respText, err := http.DefaultClient.Do(reqText)
	if err != nil {
		t.Fatalf("POST /api/v1/reload text/plain: %v", err)
	}
	_ = respText.Body.Close()
	if respText.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for text/plain, got %d", respText.StatusCode)
	}

	// CLI application/json without Origin -> 200
	respOK, err := http.Post(baseURL+"/api/v1/reload", "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatalf("POST /api/v1/reload CLI: %v", err)
	}
	_ = respOK.Body.Close()
	if respOK.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for CLI application/json, got %d", respOK.StatusCode)
	}
}

func TestBuildAppHealthMetricsAndProtectedReload(t *testing.T) {
	const token = "serverrt-secret-42"
	app, err := BuildApp(Options{
		ListenAddr:     "127.0.0.1:0",
		ListenOverride: true,
		AdminAddr:      "0.0.0.0:0",
		AdminSet:       true,
		AdminToken:     token,
	})
	if err != nil {
		t.Fatalf("BuildApp: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() {
		_ = app.Close(context.Background())
	}()

	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("resolve web.Server: %v", err)
	}

	port := srv.Addr()
	if idx := strings.LastIndex(port, ":"); idx >= 0 {
		port = port[idx+1:]
	}
	baseURL := "http://127.0.0.1:" + port

	for _, path := range []string{"/healthz", "/readyz", "/metrics"} {
		resp, err := http.Get(baseURL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, resp.StatusCode)
		}
	}

	// Missing token -> 401
	respNoAuth, err := http.Post(baseURL+"/api/v1/reload", "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatalf("POST /api/v1/reload without token: %v", err)
	}
	_ = respNoAuth.Body.Close()
	if respNoAuth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", respNoAuth.StatusCode)
	}

	// Wrong token -> 401
	reqWrong, _ := http.NewRequest(http.MethodPost, baseURL+"/api/v1/reload", nil)
	reqWrong.Header.Set("X-Trecta-Token", "wrong")
	respWrong, err := http.DefaultClient.Do(reqWrong)
	if err != nil {
		t.Fatalf("POST /api/v1/reload wrong token: %v", err)
	}
	_ = respWrong.Body.Close()
	if respWrong.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d", respWrong.StatusCode)
	}

	// Valid X-Trecta-Token -> 200
	reqOK, _ := http.NewRequest(http.MethodPost, baseURL+"/api/v1/reload", nil)
	reqOK.Header.Set("X-Trecta-Token", token)
	respOK, err := http.DefaultClient.Do(reqOK)
	if err != nil {
		t.Fatalf("POST /api/v1/reload valid token: %v", err)
	}
	_ = respOK.Body.Close()
	if respOK.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with valid X-Trecta-Token, got %d", respOK.StatusCode)
	}
}

func TestControlAPIStatusAndUserStats(t *testing.T) {
	const token = "status-secret-1"
	cfg := trectacore.DefaultConfig()
	cfg.Listeners = []trectacore.ListenerConfig{
		{
			Name:   "main-mixed",
			Type:   "mixed",
			Listen: "127.0.0.1:0",
		},
	}

	app, err := BuildApp(Options{
		Config:     cfg,
		AdminAddr:  "127.0.0.1:0",
		AdminSet:   true,
		AdminToken: token,
	})
	if err != nil {
		t.Fatalf("BuildApp: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() { _ = app.Close(context.Background()) }()

	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("resolve web.Server: %v", err)
	}
	baseURL := "http://" + srv.Addr()

	// Unauthorized without token
	respUnauth, err := http.Get(baseURL + "/api/v1/status")
	if err != nil {
		t.Fatalf("GET /api/v1/status: %v", err)
	}
	_ = respUnauth.Body.Close()
	if respUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", respUnauth.StatusCode)
	}

	// Authorized GET /api/v1/status
	reqStatus, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/status", nil)
	reqStatus.Header.Set("Authorization", "Bearer "+token)
	respStatus, err := http.DefaultClient.Do(reqStatus)
	if err != nil {
		t.Fatalf("GET /api/v1/status auth: %v", err)
	}
	defer respStatus.Body.Close()
	if respStatus.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/status = %d, want 200", respStatus.StatusCode)
	}
	var statusBody struct {
		UptimeSeconds int64            `json:"uptime_seconds"`
		ActiveConns   int64            `json:"active_conns"`
		ReloadCount   int64            `json:"reload_count"`
		Listeners     []statusListener `json:"listeners"`
	}
	if err := json.NewDecoder(respStatus.Body).Decode(&statusBody); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if statusBody.UptimeSeconds < 0 {
		t.Fatalf("unexpected negative uptime_seconds: %d", statusBody.UptimeSeconds)
	}
	if len(statusBody.Listeners) != 1 || statusBody.Listeners[0].Name != "main-mixed" || statusBody.Listeners[0].Type != "mixed" || statusBody.Listeners[0].Addr == "" {
		t.Fatalf("unexpected listeners in status: %+v", statusBody.Listeners)
	}

	// Authorized GET /api/v1/users/stats
	reqStats, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/users/stats", nil)
	reqStats.Header.Set("X-Trecta-Token", token)
	respStats, err := http.DefaultClient.Do(reqStats)
	if err != nil {
		t.Fatalf("GET /api/v1/users/stats: %v", err)
	}
	defer respStats.Body.Close()
	if respStats.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/users/stats = %d, want 200", respStats.StatusCode)
	}
	var statsBody struct {
		Users map[string]trectacore.SubjectTrafficStats `json:"users"`
	}
	if err := json.NewDecoder(respStats.Body).Decode(&statsBody); err != nil {
		t.Fatalf("decode stats: %v", err)
	}
	if statsBody.Users == nil {
		t.Fatal("expected non-nil users map in /api/v1/users/stats")
	}
}

func TestControlAPISyncUsersLiveAuthAndRevocation(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("hello-target"))
	}))
	defer target.Close()

	const adminToken = "sync-secret-42"
	cfg := trectacore.DefaultConfig()
	cfg.Listeners = []trectacore.ListenerConfig{
		{
			Name:   "proxy-mixed",
			Type:   "mixed",
			Listen: "127.0.0.1:0",
			Auth: &trectacore.ListenerAuthConfig{
				Required: true,
				Users: []trectacore.ListenerUserConfig{
					{ID: "u1", Username: "alice", Password: "p1"},
				},
			},
		},
	}

	app, err := BuildApp(Options{
		Config:     cfg,
		AdminAddr:  "127.0.0.1:0",
		AdminSet:   true,
		AdminToken: adminToken,
		AllowLocal: true,
	})
	if err != nil {
		t.Fatalf("BuildApp: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() { _ = app.Close(context.Background()) }()

	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("resolve web.Server: %v", err)
	}
	runner, err := app.Container().Resolve[*Runner]()
	if err != nil {
		t.Fatalf("resolve Runner: %v", err)
	}

	proxyAddr := runner.Addrs()[0]
	baseURL := "http://" + srv.Addr()

	doProxyReq := func(user, pass string) (int, error) {
		pu := &url.URL{
			Scheme: "http",
			User:   url.UserPassword(user, pass),
			Host:   proxyAddr,
		}
		client := &http.Client{
			Transport: &http.Transport{
				Proxy:             http.ProxyURL(pu),
				DisableKeepAlives: true,
			},
			Timeout: 5 * time.Second,
		}
		resp, err := client.Get(target.URL)
		if err != nil {
			return 0, err
		}
		_ = resp.Body.Close()
		return resp.StatusCode, nil
	}

	// Initial user alice works
	code, err := doProxyReq("alice", "p1")
	if err != nil || code != http.StatusOK {
		t.Fatalf("alice initial proxy request = (%d, %v), want (200, nil)", code, err)
	}

	// Sync users: replace alice with bob (using "http" protocol alias) and revoke u1
	syncPayload := `{"users":[{"id":"u2","username":"bob","mixed_pass":"p2","protocols":["http"]}],"revoke_ids":["u1"]}`
	reqSync, _ := http.NewRequest(http.MethodPut, baseURL+"/api/v1/users", strings.NewReader(syncPayload))
	reqSync.Header.Set("Content-Type", "application/json")
	reqSync.Header.Set("X-Trecta-Token", adminToken)
	respSync, err := http.DefaultClient.Do(reqSync)
	if err != nil {
		t.Fatalf("PUT /api/v1/users: %v", err)
	}
	defer respSync.Body.Close()
	if respSync.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/v1/users status = %d, want 200", respSync.StatusCode)
	}
	var syncResp struct {
		UpdatedListeners int `json:"updated_listeners"`
		ActiveUsers      int `json:"active_users"`
		RevokedTunnels   int `json:"revoked_tunnels"`
	}
	if err := json.NewDecoder(respSync.Body).Decode(&syncResp); err != nil {
		t.Fatalf("decode PUT /api/v1/users response: %v", err)
	}
	if syncResp.UpdatedListeners != 1 || syncResp.ActiveUsers != 1 {
		t.Fatalf("unexpected sync response: %+v", syncResp)
	}

	// Old user alice is now rejected
	code, err = doProxyReq("alice", "p1")
	if err != nil || code != http.StatusProxyAuthRequired {
		t.Fatalf("alice after sync = (%d, %v), want (407, nil)", code, err)
	}

	// New user bob succeeds
	code, err = doProxyReq("bob", "p2")
	if err != nil || code != http.StatusOK {
		t.Fatalf("bob after sync = (%d, %v), want (200, nil)", code, err)
	}

	// Open an active CONNECT tunnel as bob (u2), then check /api/v1/users/stats and revoke u2
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen echo: %v", err)
	}
	defer echoLn.Close()
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				buf := make([]byte, 256)
				for {
					n, err := conn.Read(buf)
					if n > 0 {
						_, _ = conn.Write(buf[:n])
					}
					if err != nil {
						return
					}
				}
			}(c)
		}
	}()

	tunConn, err := net.DialTimeout("tcp", proxyAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer tunConn.Close()
	connectReq := "CONNECT " + echoLn.Addr().String() + " HTTP/1.1\r\nHost: " + echoLn.Addr().String() + "\r\nProxy-Authorization: Basic Ym9iOnAy\r\n\r\n"
	if _, err := tunConn.Write([]byte(connectReq)); err != nil {
		t.Fatalf("write CONNECT: %v", err)
	}
	br := bufio.NewReader(tunConn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "200") {
		t.Fatalf("CONNECT response = %q, err=%v", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read CONNECT headers: %v", err)
		}
		if line == "\r\n" {
			break
		}
	}
	if _, err := tunConn.Write([]byte("ping")); err != nil {
		t.Fatalf("write tunnel ping: %v", err)
	}
	pong := make([]byte, 4)
	if _, err := br.Read(pong); err != nil {
		t.Fatalf("read tunnel pong: %v", err)
	}

	// Verify /api/v1/users/stats recorded u2 tunnel traffic
	reqStats, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/users/stats", nil)
	reqStats.Header.Set("X-Trecta-Token", adminToken)
	respStats, err := http.DefaultClient.Do(reqStats)
	if err != nil {
		t.Fatalf("GET /api/v1/users/stats: %v", err)
	}
	defer respStats.Body.Close()
	var statsBody struct {
		Users map[string]trectacore.SubjectTrafficStats `json:"users"`
	}
	if err := json.NewDecoder(respStats.Body).Decode(&statsBody); err != nil {
		t.Fatalf("decode stats: %v", err)
	}
	if st, ok := statsBody.Users["u2"]; !ok || st.Requests < 1 || st.Active < 1 {
		t.Fatalf("expected u2 stats with requests >= 1 and active >= 1, got %+v", statsBody.Users)
	}

	// Revoke u2
	reqRevoke, _ := http.NewRequest(http.MethodPut, baseURL+"/api/v1/users", strings.NewReader(`{"users":[],"revoke_ids":["u2"]}`))
	reqRevoke.Header.Set("Content-Type", "application/json")
	reqRevoke.Header.Set("X-Trecta-Token", adminToken)
	respRevoke, err := http.DefaultClient.Do(reqRevoke)
	if err != nil {
		t.Fatalf("PUT /api/v1/users revoke: %v", err)
	}
	defer respRevoke.Body.Close()
	var revokeResp struct {
		RevokedTunnels int `json:"revoked_tunnels"`
	}
	if err := json.NewDecoder(respRevoke.Body).Decode(&revokeResp); err != nil {
		t.Fatalf("decode revoke response: %v", err)
	}
	if revokeResp.RevokedTunnels < 1 {
		t.Fatalf("expected revoked_tunnels >= 1, got %d", revokeResp.RevokedTunnels)
	}
}

func TestControlAPITLSAndClientCA(t *testing.T) {
	dir := t.TempDir()
	caCert, caKey, caPEM := generateTestCA(t, "Test Control CA")
	caPath := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	srvCertPEM, srvKeyPEM := generateSignedCert(t, caCert, caKey, "127.0.0.1", []net.IP{net.ParseIP("127.0.0.1")}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	srvCertPath := filepath.Join(dir, "server.crt")
	srvKeyPath := filepath.Join(dir, "server.key")
	if err := os.WriteFile(srvCertPath, srvCertPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srvKeyPath, srvKeyPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	// Mismatched cert/key fails fast
	if _, err := BuildApp(Options{
		ListenAddr:     "127.0.0.1:0",
		ListenOverride: true,
		AdminAddr:      "127.0.0.1:0",
		AdminSet:       true,
		AdminCertPath:  srvCertPath,
	}); err == nil {
		t.Fatal("expected error when AdminCertPath is set without AdminKeyPath")
	}

	// Client CA without TLS fails fast
	if _, err := BuildApp(Options{
		ListenAddr:        "127.0.0.1:0",
		ListenOverride:    true,
		AdminAddr:         "127.0.0.1:0",
		AdminSet:          true,
		AdminClientCAPath: caPath,
	}); err == nil {
		t.Fatal("expected error when AdminClientCAPath is set without TLS")
	}

	// BuildApp with TLS cert + key serves HTTPS
	app, err := BuildApp(Options{
		ListenAddr:     "127.0.0.1:0",
		ListenOverride: true,
		AdminAddr:      "127.0.0.1:0",
		AdminSet:       true,
		AdminToken:     "tls-token",
		AdminCertPath:  srvCertPath,
		AdminKeyPath:   srvKeyPath,
	})
	if err != nil {
		t.Fatalf("BuildApp with TLS: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() { _ = app.Close(context.Background()) }()

	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("resolve web.Server: %v", err)
	}

	caPool := x509.NewCertPool()
	caPool.AppendCertsFromPEM(caPEM)
	tlsClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: caPool},
		},
	}
	req, _ := http.NewRequest(http.MethodGet, "https://"+srv.Addr()+"/api/v1/status", nil)
	req.Header.Set("X-Trecta-Token", "tls-token")
	resp, err := tlsClient.Do(req)
	if err != nil {
		t.Fatalf("HTTPS GET /api/v1/status: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTPS GET /api/v1/status = %d, want 200", resp.StatusCode)
	}

	// Verify clientCAMiddleware rejects missing/untrusted client certs and accepts trusted client cert
	runner, err := New(Options{
		ListenAddr:        "127.0.0.1:0",
		ListenOverride:    true,
		AdminClientCAPath: caPath,
	})
	if err != nil {
		t.Fatalf("New with AdminClientCAPath: %v", err)
	}
	defer func() { _ = runner.Close(context.Background()) }()

	router := web.NewRouter()
	runner.Routes(router)
	if err := router.FreezeDefault(); err != nil {
		t.Fatalf("FreezeDefault: %v", err)
	}

	// 1. No TLS PeerCertificates -> 401
	recNoCert := httptest.NewRecorder()
	router.ServeHTTP(recNoCert, httptest.NewRequest(http.MethodGet, "/api/v1/status", nil))
	if recNoCert.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without client cert, got %d", recNoCert.Code)
	}

	// 2. Untrusted client cert -> 401
	untrustedCA, untrustedKey, _ := generateTestCA(t, "Untrusted CA")
	badCertPEM, _ := generateSignedCert(t, untrustedCA, untrustedKey, "bad-client", nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
	badBlock, _ := pem.Decode(badCertPEM)
	badCert, _ := x509.ParseCertificate(badBlock.Bytes)
	reqBad := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	reqBad.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{badCert}}
	recBad := httptest.NewRecorder()
	router.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for untrusted client cert, got %d", recBad.Code)
	}

	// 3. Trusted client cert -> 200
	goodCertPEM, _ := generateSignedCert(t, caCert, caKey, "good-client", nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
	goodBlock, _ := pem.Decode(goodCertPEM)
	goodCert, _ := x509.ParseCertificate(goodBlock.Bytes)
	reqGood := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	reqGood.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{goodCert}}
	recGood := httptest.NewRecorder()
	router.ServeHTTP(recGood, reqGood)
	if recGood.Code != http.StatusOK {
		t.Fatalf("expected 200 for trusted client cert, got %d", recGood.Code)
	}
}

func generateTestCA(t *testing.T, cn string) (*x509.Certificate, *ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return cert, key, pemBytes
}

func generateSignedCert(t *testing.T, ca *x509.Certificate, caKey *ecdsa.PrivateKey, cn string, ips []net.IP, usages []x509.ExtKeyUsage) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  usages,
		IPAddresses:  ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM
}
