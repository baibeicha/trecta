package serverrt

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/web"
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
