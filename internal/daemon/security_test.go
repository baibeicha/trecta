package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/trectacore"
)

func TestControlAPICSRFProtection(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	web.Enable()
	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(Options{
			ListenAddr:     "127.0.0.1:0",
			ListenOverride: true,
			Config:         trectacore.DefaultConfig(),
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

	// 1. Cross-origin Origin header must be rejected on mutating endpoints even with adminToken == "".
	reqEvilOrigin, _ := http.NewRequest(http.MethodPut, baseURL+"/api/v1/mode", strings.NewReader(`{"mode":"global"}`))
	reqEvilOrigin.Header.Set("Origin", "https://evil.com")
	reqEvilOrigin.Header.Set("Content-Type", "application/json")
	respEvilOrigin, err := client.Do(reqEvilOrigin)
	if err != nil {
		t.Fatalf("PUT with evil Origin: %v", err)
	}
	_ = respEvilOrigin.Body.Close()
	if respEvilOrigin.StatusCode != http.StatusForbidden {
		t.Fatalf("evil Origin status = %d, want 403", respEvilOrigin.StatusCode)
	}

	// 2. Sec-Fetch-Site: cross-site must be rejected.
	reqCrossSite, _ := http.NewRequest(http.MethodPost, baseURL+"/api/v1/routes", strings.NewReader(`{}`))
	reqCrossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	reqCrossSite.Header.Set("Content-Type", "application/json")
	respCrossSite, err := client.Do(reqCrossSite)
	if err != nil {
		t.Fatalf("POST with Sec-Fetch-Site cross-site: %v", err)
	}
	_ = respCrossSite.Body.Close()
	if respCrossSite.StatusCode != http.StatusForbidden {
		t.Fatalf("Sec-Fetch-Site cross-site status = %d, want 403", respCrossSite.StatusCode)
	}

	// 3. Browser no-cors simple Content-Type (text/plain) must be rejected without token.
	reqTextPlain, _ := http.NewRequest(http.MethodPut, baseURL+"/api/v1/mode", strings.NewReader(`{"mode":"global"}`))
	reqTextPlain.Header.Set("Content-Type", "text/plain")
	respTextPlain, err := client.Do(reqTextPlain)
	if err != nil {
		t.Fatalf("PUT with text/plain: %v", err)
	}
	_ = respTextPlain.Body.Close()
	if respTextPlain.StatusCode != http.StatusForbidden {
		t.Fatalf("text/plain Content-Type status = %d, want 403", respTextPlain.StatusCode)
	}

	// 4. Same-origin with application/json is allowed.
	reqSameOrigin, _ := http.NewRequest(http.MethodPut, baseURL+"/api/v1/mode", strings.NewReader(`{"mode":"global"}`))
	reqSameOrigin.Header.Set("Origin", baseURL)
	reqSameOrigin.Header.Set("Content-Type", "application/json")
	respSameOrigin, err := client.Do(reqSameOrigin)
	if err != nil {
		t.Fatalf("PUT same-origin: %v", err)
	}
	_ = respSameOrigin.Body.Close()
	if respSameOrigin.StatusCode != http.StatusOK {
		t.Fatalf("same-origin PUT status = %d, want 200", respSameOrigin.StatusCode)
	}

	// 5. CLI request with no Origin and application/json is allowed.
	reqCLI, _ := http.NewRequest(http.MethodPut, baseURL+"/api/v1/mode", strings.NewReader(`{"mode":"rule"}`))
	reqCLI.Header.Set("Content-Type", "application/json")
	respCLI, err := client.Do(reqCLI)
	if err != nil {
		t.Fatalf("PUT CLI: %v", err)
	}
	_ = respCLI.Body.Close()
	if respCLI.StatusCode != http.StatusOK {
		t.Fatalf("CLI PUT status = %d, want 200", respCLI.StatusCode)
	}
}

func TestSettingsInfoRedactsListenerSecretsAndPreservesOnUpdate(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	cfg := trectacore.DefaultConfig()
	cfg.Listeners = []trectacore.ListenerConfig{
		{
			Name:         "mixed-in",
			Type:         "mixed",
			Listen:       "127.0.0.1:0",
			Password:     "listener-pass-secret",
			PreSharedKey: "listener-psk-secret",
			Users: []trectacore.ListenerUserConfig{
				{Username: "alice", Password: "alice-password", Token: "alice-token", UUID: "alice-uuid"},
			},
			Auth: &trectacore.ListenerAuthConfig{
				Required: true,
				Mode:     "bearer",
				Tokens:   []string{"auth-bearer-secret"},
				Users: []trectacore.ListenerUserConfig{
					{Username: "bob", Password: "bob-password", Token: "bob-token", UUID: "bob-uuid"},
				},
			},
			TLS: &trectacore.ListenerTLSConfig{
				Enabled: false,
				CertPEM: "-----BEGIN CERTIFICATE-----\nCERT\n-----END CERTIFICATE-----",
				KeyPEM:  "-----BEGIN PRIVATE KEY-----\nSECRET\n-----END PRIVATE KEY-----",
			},
			Reality: &trectacore.RealityConfig{
				PrivateKey: "reality-priv-secret",
				PublicKey:  "reality-pub-ok",
			},
		},
	}

	web.Enable()
	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(Options{
			ListenAddr:     "127.0.0.1:0",
			ListenOverride: true,
			Config:         cfg,
		}),
		flecta.Of(New),
	)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() { _ = app.Close(context.Background()) }()

	d, err := app.Container().Resolve[*Daemon]()
	if err != nil {
		t.Fatalf("Resolve Daemon: %v", err)
	}
	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("Resolve web.Server: %v", err)
	}

	resp, err := http.Get("http://" + srv.Addr() + "/api/v1/settings")
	if err != nil {
		t.Fatalf("GET /api/v1/settings: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/settings status = %d", resp.StatusCode)
	}
	var snap SettingsSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode /api/v1/settings: %v", err)
	}
	if len(snap.Listeners) != 1 {
		t.Fatalf("expected 1 listener, got %d", len(snap.Listeners))
	}
	ln := snap.Listeners[0]
	if ln.Password != "***" || ln.PreSharedKey != "***" {
		t.Fatalf("expected Password/PreSharedKey redacted, got %q / %q", ln.Password, ln.PreSharedKey)
	}
	if ln.Users[0].Password != "***" || ln.Users[0].Token != "***" || ln.Users[0].UUID != "***" {
		t.Fatalf("expected Users secrets redacted, got %+v", ln.Users[0])
	}
	if ln.Auth.Tokens[0] != "***" || ln.Auth.Users[0].Password != "***" || ln.Auth.Users[0].Token != "***" || ln.Auth.Users[0].UUID != "***" {
		t.Fatalf("expected Auth secrets redacted, got %+v", ln.Auth)
	}
	if ln.TLS.KeyPEM != "***" {
		t.Fatalf("expected TLS.KeyPEM redacted, got %q", ln.TLS.KeyPEM)
	}
	if ln.Reality.PrivateKey != "***" || ln.Reality.PublicKey != "reality-pub-ok" {
		t.Fatalf("expected Reality.PrivateKey redacted and PublicKey preserved, got %+v", ln.Reality)
	}

	// Ensure original in-memory config was not mutated and ApplySettingsUpdate preserves secrets.
	if err := d.ApplySettingsUpdate(snap); err != nil {
		t.Fatalf("ApplySettingsUpdate with redacted snapshot: %v", err)
	}
	stored := d.Config().Listeners[0]
	if stored.Password != "listener-pass-secret" || stored.PreSharedKey != "listener-psk-secret" ||
		stored.TLS.KeyPEM == "***" || stored.Reality.PrivateKey != "reality-priv-secret" ||
		stored.Auth.Tokens[0] != "auth-bearer-secret" || stored.Users[0].Password != "alice-password" {
		t.Fatalf("expected stored listener secrets to be preserved after ApplySettingsUpdate, got %+v", stored)
	}
}

func TestShareEndpointCredentialProtection(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	web.Enable()
	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(Options{
			ListenAddr:     "127.0.0.1:0",
			ListenOverride: true,
			Config:         trectacore.DefaultConfig(),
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

	reqEvil, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/share?include_creds=1", nil)
	reqEvil.Header.Set("Origin", "https://evil.com")
	respEvil, err := client.Do(reqEvil)
	if err != nil {
		t.Fatalf("GET /api/v1/share evil origin: %v", err)
	}
	_ = respEvil.Body.Close()
	if respEvil.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin include_creds=1 status = %d, want 403", respEvil.StatusCode)
	}

	reqCLI, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/share?include_creds=1", nil)
	respCLI, err := client.Do(reqCLI)
	if err != nil {
		t.Fatalf("GET /api/v1/share CLI: %v", err)
	}
	_ = respCLI.Body.Close()
	if respCLI.StatusCode != http.StatusOK {
		t.Fatalf("CLI include_creds=1 status = %d, want 200", respCLI.StatusCode)
	}
}
