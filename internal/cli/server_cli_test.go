package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/trecta/internal/config"
)

func TestKeygenReality(t *testing.T) {
	var jsonBuf bytes.Buffer
	if err := runKeygenReality([]string{"--short-ids", "3", "--json"}, &jsonBuf); err != nil {
		t.Fatalf("runKeygenReality --json: %v", err)
	}

	var out realityKeygenOutput
	if err := json.Unmarshal(jsonBuf.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal keygen json: %v\nraw:\n%s", err, jsonBuf.String())
	}

	privBytes, err := base64.RawURLEncoding.DecodeString(out.PrivateKey)
	if err != nil || len(privBytes) != 32 {
		t.Fatalf("expected 32-byte base64url private key, got %q (len=%d, err=%v)", out.PrivateKey, len(privBytes), err)
	}
	pubBytes, err := base64.RawURLEncoding.DecodeString(out.PublicKey)
	if err != nil || len(pubBytes) != 32 {
		t.Fatalf("expected 32-byte base64url public key, got %q (len=%d, err=%v)", out.PublicKey, len(pubBytes), err)
	}

	uuidRe := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	if !uuidRe.MatchString(out.UUID) {
		t.Fatalf("invalid UUID v4: %q", out.UUID)
	}

	if len(out.ShortIDs) != 3 {
		t.Fatalf("expected 3 short IDs, got %d (%v)", len(out.ShortIDs), out.ShortIDs)
	}
	for _, sid := range out.ShortIDs {
		raw, err := hex.DecodeString(sid)
		if err != nil || len(raw) != 8 {
			t.Fatalf("expected 8-byte hex short ID, got %q (err=%v)", sid, err)
		}
	}

	var textBuf bytes.Buffer
	if err := runKeygenReality(nil, &textBuf); err != nil {
		t.Fatalf("runKeygenReality text: %v", err)
	}
	text := textBuf.String()
	for _, want := range []string{"PrivateKey:", "PublicKey:", "UUID:", "ShortIDs:"} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in text output:\n%s", want, text)
		}
	}
}

func TestServerInitModes(t *testing.T) {
	modes := []struct {
		mode          string
		wantListeners []string
		wantURIs      []string
	}{
		{
			mode:          "vps",
			wantListeners: []string{"vless-reality", "trojan", "ss2022"},
			wantURIs:      []string{"vless://", "trojan://", "ss://"},
		},
		{
			mode:          "egress",
			wantListeners: []string{"reverse-egress"},
			wantURIs:      nil,
		},
		{
			mode:          "hybrid",
			wantListeners: []string{"vless-reality", "trojan", "ss2022", "reverse-egress"},
			wantURIs:      []string{"vless://", "trojan://", "ss://"},
		},
	}

	for _, tc := range modes {
		t.Run(tc.mode, func(t *testing.T) {
			outPath := filepath.Join(t.TempDir(), "trecta-server.yaml")
			var stdout, stderr bytes.Buffer
			err := runServerInit([]string{
				"--mode", tc.mode,
				"--host", "203.0.113.10",
				"--listen", ":443",
				"--out", outPath,
				"--qr=true",
			}, &stdout, &stderr)
			if err != nil {
				t.Fatalf("runServerInit(%s): %v", tc.mode, err)
			}

			cfg, err := config.Load(outPath)
			if err != nil {
				t.Fatalf("config.Load(%s): %v", outPath, err)
			}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("cfg.Validate(%s): %v", tc.mode, err)
			}
			if !cfg.SSRF.DenyPrivateNetworks {
				t.Fatalf("expected ssrf.deny_private_networks=true")
			}
			if cfg.ControlAPIAddr != "127.0.0.1:9091" {
				t.Fatalf("expected control_api_addr=127.0.0.1:9091, got %q", cfg.ControlAPIAddr)
			}

			gotListeners := make(map[string]bool, len(cfg.Listeners))
			for _, ln := range cfg.Listeners {
				gotListeners[ln.Type] = true
			}
			for _, want := range tc.wantListeners {
				if !gotListeners[want] {
					t.Fatalf("mode %s missing listener type %q (got %v)", tc.mode, want, gotListeners)
				}
			}

			if tc.mode == "egress" || tc.mode == "hybrid" {
				rawYAML, err := os.ReadFile(outPath)
				if err != nil {
					t.Fatalf("read %s: %v", outPath, err)
				}
				if !strings.Contains(string(rawYAML), "vault://") {
					t.Fatalf("expected vault:// placeholder in %s YAML:\n%s", tc.mode, string(rawYAML))
				}
			}

			outText := stdout.String()
			for _, uriPrefix := range tc.wantURIs {
				if !strings.Contains(outText, uriPrefix) {
					t.Fatalf("mode %s expected %q in output:\n%s", tc.mode, uriPrefix, outText)
				}
			}
			if len(tc.wantURIs) > 0 && !strings.ContainsAny(outText, "█▀▄") {
				t.Fatalf("mode %s expected Unicode QR code in output:\n%s", tc.mode, outText)
			}
		})
	}

	t.Run("stdout", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		err := runServerInit([]string{"--mode", "vps", "--stdout", "--qr=false"}, &stdout, &stderr)
		if err != nil {
			t.Fatalf("runServerInit --stdout: %v", err)
		}
		if !strings.Contains(stdout.String(), "vless-reality") {
			t.Fatalf("expected YAML on stdout, got:\n%s", stdout.String())
		}
		if !strings.Contains(stderr.String(), "vless://") {
			t.Fatalf("expected share URIs on stderr, got:\n%s", stderr.String())
		}
	})
}

func TestAdminAPIProtection(t *testing.T) {
	t.Run("non-loopback_without_token_fails", func(t *testing.T) {
		t.Setenv("TRECTA_ADMIN_TOKEN", "")
		flags, err := parseDaemonFlags("serve", []string{
			"--listen", "127.0.0.1:0",
			"--admin", "0.0.0.0:9091",
		})
		if err != nil {
			t.Fatalf("parseDaemonFlags: %v", err)
		}
		_, err = buildDaemonApp(flags)
		if err == nil {
			t.Fatal("expected error binding non-loopback --admin without token or TLS, got nil")
		}
		if !strings.Contains(err.Error(), "admin-token") {
			t.Fatalf("expected error mentioning admin-token, got: %v", err)
		}
	})

	t.Run("non-loopback_with_token_and_daemon_auth", func(t *testing.T) {
		const token = "test-secret-token-42"
		flags, err := parseDaemonFlags("serve", []string{
			"--listen", "127.0.0.1:0",
			"--admin", "0.0.0.0:0",
			"--admin-token", token,
		})
		if err != nil {
			t.Fatalf("parseDaemonFlags: %v", err)
		}
		if flags.adminToken != token {
			t.Fatalf("expected adminToken=%q, got %q", token, flags.adminToken)
		}

		app, err := buildDaemonApp(flags)
		if err != nil {
			t.Fatalf("buildDaemonApp with token: %v", err)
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

		// Connect over loopback to the bound server.
		_, port, _ := strings.Cut(srv.Addr(), ":")
		if idx := strings.LastIndex(srv.Addr(), ":"); idx >= 0 {
			port = srv.Addr()[idx+1:]
		}
		statusURL := "http://127.0.0.1:" + port + "/api/v1/status"

		// 1. Missing token -> 401
		resp, err := http.Get(statusURL)
		if err != nil {
			t.Fatalf("GET without token: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
		}

		// 2. Wrong token -> 401
		reqWrong, _ := http.NewRequest(http.MethodGet, statusURL, nil)
		reqWrong.Header.Set("X-Trecta-Token", "wrong-token")
		respWrong, err := http.DefaultClient.Do(reqWrong)
		if err != nil {
			t.Fatalf("GET with wrong token: %v", err)
		}
		_ = respWrong.Body.Close()
		if respWrong.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 with wrong token, got %d", respWrong.StatusCode)
		}

		// 3. Valid X-Trecta-Token -> 200
		reqOK, _ := http.NewRequest(http.MethodGet, statusURL, nil)
		reqOK.Header.Set("X-Trecta-Token", token)
		respOK, err := http.DefaultClient.Do(reqOK)
		if err != nil {
			t.Fatalf("GET with valid X-Trecta-Token: %v", err)
		}
		_ = respOK.Body.Close()
		if respOK.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 with valid X-Trecta-Token, got %d", respOK.StatusCode)
		}

		// 4. Valid Authorization: Bearer -> 200
		reqBearer, _ := http.NewRequest(http.MethodGet, statusURL, nil)
		reqBearer.Header.Set("Authorization", "Bearer "+token)
		respBearer, err := http.DefaultClient.Do(reqBearer)
		if err != nil {
			t.Fatalf("GET with valid Bearer token: %v", err)
		}
		_ = respBearer.Body.Close()
		if respBearer.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 with valid Bearer token, got %d", respBearer.StatusCode)
		}
	})

	t.Run("env_var_fallback", func(t *testing.T) {
		t.Setenv("TRECTA_ADMIN_TOKEN", "env-secret-99")
		flags, err := parseDaemonFlags("serve", []string{
			"--listen", "127.0.0.1:0",
			"--admin", "0.0.0.0:9091",
		})
		if err != nil {
			t.Fatalf("parseDaemonFlags: %v", err)
		}
		if flags.adminToken != "env-secret-99" {
			t.Fatalf("expected adminToken from env, got %q", flags.adminToken)
		}
	})
}
