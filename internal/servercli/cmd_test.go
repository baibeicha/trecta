package servercli

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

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

func TestServerInitPresets(t *testing.T) {
	presets := []struct {
		preset        string
		wantListeners []string
		wantURIs      []string
	}{
		{
			preset:        "all",
			wantListeners: []string{"vless-reality", "trojan", "ss2022"},
			wantURIs:      []string{"vless://", "trojan://", "ss://"},
		},
		{
			preset:        "reality",
			wantListeners: []string{"vless-reality"},
			wantURIs:      []string{"vless://"},
		},
		{
			preset:        "trojan",
			wantListeners: []string{"trojan"},
			wantURIs:      []string{"trojan://"},
		},
		{
			preset:        "ss2022",
			wantListeners: []string{"ss2022"},
			wantURIs:      []string{"ss://"},
		},
		{
			preset:        "https-proxy",
			wantListeners: []string{"http"},
			wantURIs:      nil,
		},
		{
			preset:        "mixed",
			wantListeners: []string{"mixed"},
			wantURIs:      nil,
		},
	}

	for _, tc := range presets {
		t.Run(tc.preset, func(t *testing.T) {
			outPath := filepath.Join(t.TempDir(), "trecta-server.yaml")
			var stdout, stderr bytes.Buffer
			err := runServerInit([]string{
				"--mode", "vps",
				"--preset", tc.preset,
				"--host", "203.0.113.10",
				"--listen", ":443",
				"--out", outPath,
				"--qr=true",
			}, &stdout, &stderr)
			if err != nil {
				t.Fatalf("runServerInit(%s): %v", tc.preset, err)
			}

			cfg, err := config.Load(outPath)
			if err != nil {
				t.Fatalf("config.Load(%s): %v", outPath, err)
			}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("cfg.Validate(%s): %v", tc.preset, err)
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
					t.Fatalf("preset %s missing listener type %q (got %v)", tc.preset, want, gotListeners)
				}
			}

			outText := stdout.String()
			for _, uriPrefix := range tc.wantURIs {
				if !strings.Contains(outText, uriPrefix) {
					t.Fatalf("preset %s expected %q in output:\n%s", tc.preset, uriPrefix, outText)
				}
			}
			if len(tc.wantURIs) > 0 && !strings.ContainsAny(outText, "█▀▄") {
				t.Fatalf("preset %s expected Unicode QR code in output:\n%s", tc.preset, outText)
			}
		})
	}

	t.Run("rejects_egress_and_hybrid", func(t *testing.T) {
		for _, badMode := range []string{"egress", "hybrid"} {
			var stdout, stderr bytes.Buffer
			err := runServerInit([]string{"--mode", badMode, "--stdout"}, &stdout, &stderr)
			if err == nil {
				t.Fatalf("expected error for --mode %s", badMode)
			}
		}
	})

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

func TestParseServeFlagsEnvFallback(t *testing.T) {
	t.Setenv("TRECTA_ADMIN_TOKEN", "env-secret-99")
	t.Setenv("TRECTA_ADMIN_CERT", "/tmp/env-cert.pem")
	t.Setenv("TRECTA_ADMIN_KEY", "/tmp/env-key.pem")
	t.Setenv("TRECTA_ADMIN_CLIENT_CA", "/tmp/env-ca.pem")
	opts, err := parseServeFlags([]string{
		"--listen", "127.0.0.1:0",
		"--admin", "0.0.0.0:9091",
	})
	if err != nil {
		t.Fatalf("parseServeFlags: %v", err)
	}
	if opts.AdminToken != "env-secret-99" {
		t.Fatalf("expected AdminToken from env, got %q", opts.AdminToken)
	}
	if opts.AdminCertPath != "/tmp/env-cert.pem" {
		t.Fatalf("expected AdminCertPath from env, got %q", opts.AdminCertPath)
	}
	if opts.AdminKeyPath != "/tmp/env-key.pem" {
		t.Fatalf("expected AdminKeyPath from env, got %q", opts.AdminKeyPath)
	}
	if opts.AdminClientCAPath != "/tmp/env-ca.pem" {
		t.Fatalf("expected AdminClientCAPath from env, got %q", opts.AdminClientCAPath)
	}
}

func TestParseServeFlagsTLSFlagsOverrideEnv(t *testing.T) {
	t.Setenv("TRECTA_ADMIN_CERT", "/tmp/env-cert.pem")
	t.Setenv("TRECTA_ADMIN_KEY", "/tmp/env-key.pem")
	t.Setenv("TRECTA_ADMIN_CLIENT_CA", "/tmp/env-ca.pem")
	opts, err := parseServeFlags([]string{
		"--admin-cert", "/etc/trecta/admin.crt",
		"--admin-key", "/etc/trecta/admin.key",
		"--admin-client-ca", "/etc/trecta/client-ca.crt",
	})
	if err != nil {
		t.Fatalf("parseServeFlags: %v", err)
	}
	if opts.AdminCertPath != "/etc/trecta/admin.crt" {
		t.Fatalf("AdminCertPath = %q, want /etc/trecta/admin.crt", opts.AdminCertPath)
	}
	if opts.AdminKeyPath != "/etc/trecta/admin.key" {
		t.Fatalf("AdminKeyPath = %q, want /etc/trecta/admin.key", opts.AdminKeyPath)
	}
	if opts.AdminClientCAPath != "/etc/trecta/client-ca.crt" {
		t.Fatalf("AdminClientCAPath = %q, want /etc/trecta/client-ca.crt", opts.AdminClientCAPath)
	}
}
