package config

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRemoteConfigMaterializeLoadAndRefresh(t *testing.T) {
	t.Setenv("TRECTA_CACHE_DIR", t.TempDir())
	t.Setenv("REMOTE_PROXY_ADDR", "198.51.100.77:8080")

	var version atomic.Int32
	version.Store(1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/trecta.yaml":
			w.Header().Set("Content-Type", "text/yaml")
			if version.Load() == 1 {
				_, _ = w.Write([]byte(`trecta:
  version: 1
  outbounds:
    - name: remote-v1
      type: http
      addr: "${REMOTE_PROXY_ADDR}"
  default_outbound: remote-v1
`))
			} else {
				_, _ = w.Write([]byte(`trecta:
  version: 1
  outbounds:
    - name: remote-v2
      type: http
      addr: "${REMOTE_PROXY_ADDR}"
  default_outbound: remote-v2
`))
			}
		case "/bad.html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<!doctype html><html><body>Forbidden</body></html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	remoteURL := srv.URL + "/trecta.yaml"
	localPath, srcLabel, ok, err := ResolveSource(context.Background(), remoteURL)
	if err != nil {
		t.Fatalf("ResolveSource(%q) failed: %v", remoteURL, err)
	}
	if !ok || srcLabel != remoteURL || localPath == "" || IsRemoteURL(localPath) {
		t.Fatalf("unexpected ResolveSource output: local=%q src=%q ok=%v", localPath, srcLabel, ok)
	}
	if _, err := os.Stat(localPath); err != nil {
		t.Fatalf("expected cached config file on disk: %v", err)
	}
	if gotSrc := RemoteSourceURL(localPath); gotSrc != remoteURL {
		t.Fatalf("RemoteSourceURL = %q, want %q", gotSrc, remoteURL)
	}

	cfg, err := Load(remoteURL)
	if err != nil {
		t.Fatalf("config.Load(remoteURL) failed: %v", err)
	}
	if cfg.DefaultOutbound != "remote-v1" || len(cfg.Outbounds) != 1 || cfg.Outbounds[0].Addr != "198.51.100.77:8080" {
		t.Fatalf("unexpected loaded remote config: %+v", cfg)
	}

	// Update server payload and verify RefreshRemoteConfig pulls v2.
	version.Store(2)
	refreshed, err := RefreshRemoteConfig(context.Background(), localPath)
	if err != nil || !refreshed {
		t.Fatalf("RefreshRemoteConfig failed: refreshed=%v err=%v", refreshed, err)
	}
	cfg2, err := Load(localPath)
	if err != nil {
		t.Fatalf("Load after refresh failed: %v", err)
	}
	if cfg2.DefaultOutbound != "remote-v2" {
		t.Fatalf("expected refreshed DefaultOutbound=remote-v2, got %q", cfg2.DefaultOutbound)
	}

	// Non-YAML HTML URL should fail cleanly.
	if _, err := Load(srv.URL + "/bad.html"); err == nil || !strings.Contains(strings.ToLower(err.Error()), "html") {
		t.Fatalf("expected HTML rejection error, got: %v", err)
	}
}
