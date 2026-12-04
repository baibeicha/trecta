package cli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/baibeicha/trecta/internal/config"
)

func TestRunSyncAndImportDelegation(t *testing.T) {
	dir := t.TempDir()
	feedPath := filepath.Join(dir, "nodes.txt")
	feedContent := `# test feed
vless://11111111-1111-1111-1111-111111111111@38.145.220.193:443?type=raw&security=reality&pbk=PK1&fp=&sni=yahoo.com&sid=01#US-1
vless://11111111-1111-1111-1111-111111111111@38.145.220.193:443?type=tcp&security=reality&pbk=PK1&fp=chrome&sni=yahoo.com&sid=01#US-1-chrome
ss://YWVzLTI1Ni1nY206c2VjcmV0cGFzcw@198.51.100.10:8388#SS-1
`
	if err := os.WriteFile(feedPath, []byte(feedContent), 0o600); err != nil {
		t.Fatal(err)
	}

	outYAML := filepath.Join(dir, "trecta.yaml")
	initialYAML := `trecta:
  version: 1
  outbounds:
    - name: direct
      type: direct
    - name: my-http
      type: http
      addr: ${MY_HTTP_ADDR}
  default_outbound: direct
flecta:
  http:
    addr: 127.0.0.1:9091
`
	if err := os.WriteFile(outYAML, []byte(initialYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("MY_HTTP_ADDR", "127.0.0.1:8888")

	var buf bytes.Buffer
	err := runSyncToWriter([]string{
		"--config", outYAML,
		"--no-check",
		"--group-by", "both",
		feedPath,
	}, &buf)
	if err != nil {
		t.Fatalf("runSyncToWriter failed: %v", err)
	}

	outStr := buf.String()
	for _, want := range []string{
		"Parsed=3",
		"Deduped=1",
		"Kept=2",
		"Groups built:",
		"Auto-Best",
		"Personal",
		"Public-VLESS",
		"Public-SS",
		"Src-nodes",
		"Proxy",
	} {
		if !strings.Contains(outStr, want) {
			t.Fatalf("sync output missing %q:\n%s", want, outStr)
		}
	}

	merged, err := os.ReadFile(outYAML)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(merged), "${MY_HTTP_ADDR}") {
		t.Fatalf("expected ${MY_HTTP_ADDR} preserved in %s", outYAML)
	}

	cfg, err := config.Load(outYAML)
	if err != nil {
		t.Fatalf("config.Load after sync failed: %v", err)
	}
	if cfg.DefaultOutbound != "Proxy" {
		t.Fatalf("expected DefaultOutbound=Proxy, got %q", cfg.DefaultOutbound)
	}

	// Verify runImport delegates cleanly to sync when --out and --no-check are passed.
	dryOut := filepath.Join(dir, "import_delegated.yaml")
	if err := runImport([]string{"--check", "--no-check", "--dry-run", "--out", dryOut, feedPath}); err != nil {
		t.Fatalf("runImport delegation failed: %v", err)
	}
	if _, err := os.Stat(dryOut); !os.IsNotExist(err) {
		t.Fatalf("expected --dry-run not to create %s", dryOut)
	}
}

func TestRunValidateRemoteConfigURL(t *testing.T) {
	t.Setenv("TRECTA_CACHE_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/yaml")
		_, _ = w.Write([]byte("trecta:\n  version: 1\n  outbounds:\n    - name: remote-node\n      type: direct\n  default_outbound: remote-node\n"))
	}))
	defer srv.Close()

	if err := runValidate([]string{"--config", srv.URL + "/cfg.yaml"}); err != nil {
		t.Fatalf("runValidate remote URL failed: %v", err)
	}
}
