package daemon

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/trectacore"
)

func TestDaemonExtensionCORSPreflightAndHeaders(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	web.Enable()
	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(Options{
			ListenAddr:     "127.0.0.1:0",
			ListenOverride: true,
			Config:         trectacore.DefaultConfig(),
			AllowedExtensionIDs: []string{
				"abcdefghijklmnopabcdefghijklmnop",
				"12345678-1234-1234-1234-1234567890ab",
			},
		}),
		flecta.Of(New),
	)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() { _ = app.Close(context.Background()) }()

	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("Resolve web.Server: %v", err)
	}
	baseURL := "http://" + srv.Addr()
	client := &http.Client{Timeout: 3 * time.Second}

	allowedOrigins := []string{
		"chrome-extension://abcdefghijklmnopabcdefghijklmnop",
		"moz-extension://12345678-1234-1234-1234-1234567890ab",
	}

	for _, origin := range allowedOrigins {
		// 1. OPTIONS preflight with X-Trecta-Token requested
		req, err := http.NewRequest(http.MethodOptions, baseURL+"/api/v1/mode", nil)
		if err != nil {
			t.Fatalf("NewRequest OPTIONS: %v", err)
		}
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", "PUT")
		req.Header.Set("Access-Control-Request-Headers", "content-type, x-trecta-token")

		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("OPTIONS %s: %v", origin, err)
		}
		_ = resp.Body.Close()

		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("OPTIONS %s status = %d, want 204", origin, resp.StatusCode)
		}
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != origin {
			t.Fatalf("OPTIONS %s Allow-Origin = %q, want %q", origin, got, origin)
		}
		if got := resp.Header.Get("Access-Control-Allow-Headers"); !strings.Contains(got, "X-Trecta-Token") {
			t.Fatalf("OPTIONS %s Allow-Headers = %q, want X-Trecta-Token", origin, got)
		}
		if got := resp.Header.Get("Access-Control-Allow-Methods"); !strings.Contains(got, "PUT") {
			t.Fatalf("OPTIONS %s Allow-Methods = %q, want PUT", origin, got)
		}

		// 2. Actual GET request with extension Origin and X-Trecta-Token
		getReq, err := http.NewRequest(http.MethodGet, baseURL+"/api/v1/health", nil)
		if err != nil {
			t.Fatalf("NewRequest GET: %v", err)
		}
		getReq.Header.Set("Origin", origin)
		getReq.Header.Set("X-Trecta-Token", "secret-token")

		getResp, err := client.Do(getReq)
		if err != nil {
			t.Fatalf("GET %s: %v", origin, err)
		}
		_ = getResp.Body.Close()

		if getResp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", origin, getResp.StatusCode)
		}
		if got := getResp.Header.Get("Access-Control-Allow-Origin"); got != origin {
			t.Fatalf("GET %s Allow-Origin = %q, want %q", origin, got, origin)
		}
	}

	// 3. Disallowed web origin must NOT receive Access-Control-Allow-Origin
	webReq, err := http.NewRequest(http.MethodGet, baseURL+"/api/v1/health", nil)
	if err != nil {
		t.Fatalf("NewRequest web origin: %v", err)
	}
	webReq.Header.Set("Origin", "https://evil.example.com")
	webResp, err := client.Do(webReq)
	if err != nil {
		t.Fatalf("GET web origin: %v", err)
	}
	_ = webResp.Body.Close()
	if got := webResp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("unexpected Allow-Origin for web origin: %q", got)
	}

	// 4. Unpinned extension origin must NOT receive Access-Control-Allow-Origin
	unpinnedReq, err := http.NewRequest(http.MethodGet, baseURL+"/api/v1/health", nil)
	if err != nil {
		t.Fatalf("NewRequest unpinned extension origin: %v", err)
	}
	unpinnedReq.Header.Set("Origin", "chrome-extension://zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz")
	unpinnedResp, err := client.Do(unpinnedReq)
	if err != nil {
		t.Fatalf("GET unpinned extension origin: %v", err)
	}
	_ = unpinnedResp.Body.Close()
	if got := unpinnedResp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("unexpected Allow-Origin for unpinned extension origin: %q", got)
	}
}

func TestDaemonExtensionCORSRejectsByDefaultAndAllowsOptInWildcard(t *testing.T) {
	if isAllowedExtensionOriginWithList("chrome-extension://abcdefghijklmnopabcdefghijklmnop", nil) {
		t.Fatal("expected empty allowlist to reject extension origin")
	}
	if isAllowedExtensionOriginWithList("moz-extension://12345678-1234-1234-1234-1234567890ab", nil) {
		t.Fatal("expected empty allowlist to reject moz-extension origin")
	}
	if !isAllowedExtensionOriginWithList("chrome-extension://abcdefghijklmnopabcdefghijklmnop", []string{"*"}) {
		t.Fatal("expected explicit wildcard '*' to allow valid extension origin")
	}
}
