package sub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseVLESSRawNormalizedToTCP(t *testing.T) {
	uri := "vless://11111111-1111-1111-1111-111111111111@38.145.220.193:443?type=raw&security=reality&pbk=abc123&fp=chrome&sni=example.com&sid=01#node1"
	parsed, err := Parse([]byte(uri), "")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if len(parsed.Outbounds) != 1 {
		t.Fatalf("expected 1 outbound, got %d", len(parsed.Outbounds))
	}
	ob := parsed.Outbounds[0]
	if ob.Transport != "tcp" {
		t.Fatalf("expected Transport=tcp for type=raw, got %q", ob.Transport)
	}
	if ob.PublicKey != "abc123" || ob.Fingerprint != "chrome" || ob.ShortID != "01" {
		t.Fatalf("unexpected reality fields: %+v", ob)
	}
}

func TestLoadSourcesMixedFixture(t *testing.T) {
	dir := t.TempDir()

	// Create a fixture file matching @vlesstrojan style: # comments, unpadded SS base64,
	// VLESS REALITY with fp=, fp=random, fp=chrome, and type=raw vs type=tcp.
	subContent := `# @vlesstrojan channel export
# another comment line
vless://aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@38.145.220.193:443?type=raw&security=reality&pbk=PUBKEY1&fp=&sni=yahoo.com&sid=aa#US-1
vless://aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@38.145.220.193:443?type=tcp&security=reality&pbk=PUBKEY1&fp=random&sni=yahoo.com&sid=aa#US-1-dup
vless://aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@38.145.220.193:443?type=tcp&security=reality&pbk=PUBKEY1&fp=chrome&sni=yahoo.com&sid=aa#US-1-chrome
ss://YWVzLTI1Ni1nY206c2VjcmV0cGFzcw@198.51.100.10:8388#SS-Unpadded
`
	listFile := filepath.Join(dir, "vlesstrojan_nodes.txt")
	if err := os.WriteFile(listFile, []byte(subContent), 0o600); err != nil {
		t.Fatal(err)
	}

	// Files that must be skipped in dir walk by default:
	if err := os.WriteFile(filepath.Join(dir, "trecta.yaml"), []byte("version: 1\noutbounds:\n  - name: x\n    type: direct\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "trecta.yaml.bak"), []byte("bak"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".hidden.txt"), []byte("vless://bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb@1.2.3.4:443#Hidden"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Subdirectory for recursive vs non-recursive check
	subDir := filepath.Join(dir, "nested")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "extra.list"), []byte("trojan://pass123@203.0.113.5:443#NestedTrojan\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// HTTP server source
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("socks5://192.0.2.20:1080#WebSocks\n"))
	}))
	defer srv.Close()

	// Non-recursive directory + URL + direct URI
	cands, reports, err := LoadSources(context.Background(), []string{
		dir,
		srv.URL + "/feed.txt",
		"vless://cccccccc-cccc-cccc-cccc-cccccccccccc@198.51.100.99:443?security=tls&sni=cdn.example#DirectURI",
	}, LoadOptions{
		Recursive: false,
		Timeout:   5 * time.Second,
	})
	if err != nil {
		t.Fatalf("LoadSources failed: %v", err)
	}
	if len(reports) != 3 {
		t.Fatalf("expected 3 source reports, got %d", len(reports))
	}
	// 4 from vlesstrojan_nodes.txt + 1 from URL + 1 from direct URI = 6
	if len(cands) != 6 {
		t.Fatalf("expected 6 candidates (non-recursive), got %d", len(cands))
	}
	if cands[0].SourceName != "vlesstrojan_nodes" {
		t.Fatalf("expected SourceName=vlesstrojan_nodes, got %q", cands[0].SourceName)
	}
	if cands[0].Outbound.Transport != "tcp" {
		t.Fatalf("expected normalized transport=tcp, got %q", cands[0].Outbound.Transport)
	}
	if cands[3].Outbound.Type != "shadowsocks" || cands[3].Outbound.Method != "aes-256-gcm" || cands[3].Outbound.Password != "secretpass" {
		t.Fatalf("unexpected unpadded SS parse: %+v", cands[3].Outbound)
	}

	// Recursive directory check
	recCands, _, err := LoadSources(context.Background(), []string{dir}, LoadOptions{Recursive: true})
	if err != nil {
		t.Fatalf("LoadSources recursive failed: %v", err)
	}
	if len(recCands) != 5 {
		t.Fatalf("expected 5 candidates with Recursive=true, got %d", len(recCands))
	}
}

func TestLoadSourcesFileWithSubscriptionURLs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/part1.txt":
			_, _ = w.Write([]byte("ss://YWVzLTI1Ni1nY206c2VjcmV0cGFzcw==@198.51.100.10:443#sub-node-1\n"))
		case "/part2.txt":
			_, _ = w.Write([]byte("vless://07a4351f-f5c8-4739-b70a-f76c08c9c9a0@198.51.100.11:443?type=raw#sub-node-2\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	listFile := filepath.Join(dir, "subs.txt")
	content := "# list of subscription URLs + direct proxy URI\n" +
		srv.URL + "/part1.txt?ts=123\n" +
		srv.URL + "/part2.txt\n" +
		srv.URL + "/part1.txt?ts=123\n" +
		"socks5://198.51.100.12:1080#inline-socks\n"
	if err := os.WriteFile(listFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	cands, reports, err := LoadSources(context.Background(), []string{listFile}, LoadOptions{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("LoadSources file with URLs failed: %v", err)
	}
	if len(reports) != 1 || reports[0].Parsed != 3 {
		t.Fatalf("expected 1 report with 3 parsed nodes, got %+v", reports)
	}
	if len(cands) != 3 {
		t.Fatalf("expected 3 candidates (2 from URLs + 1 inline), got %d", len(cands))
	}
	if cands[1].Outbound.Transport != "tcp" {
		t.Fatalf("expected type=raw normalized to tcp, got %q", cands[1].Outbound.Transport)
	}
}
