package share

import (
	"strings"
	"testing"

	"github.com/baibeicha/trectacore"
)

func TestBuildBundlePACLinksAndQR(t *testing.T) {
	cfg := trectacore.DefaultConfig()
	cfg.Listeners = []trectacore.ListenerConfig{
		{Name: "main", Type: "mixed", Listen: "127.0.0.1:8080"},
	}
	cfg.Routes = []trectacore.RouteConfig{
		{Match: trectacore.MatchRule{DomainSuffix: []string{".internal"}}, Outbound: "direct"},
	}
	cfg.Outbounds = append(cfg.Outbounds,
		trectacore.OutboundConfig{Name: "my-trojan", Type: "trojan", Addr: "t.example.com:443", Password: "pw", ServerName: "t.example.com"},
		trectacore.OutboundConfig{Name: "my-vless", Type: "vless", Addr: "v.example.com:443", UUID: "11111111-1111-1111-1111-111111111111", PublicKey: "pub", Fingerprint: "chrome"},
		trectacore.OutboundConfig{Name: "my-wg", Type: "wireguard", Endpoint: "wg.example.com:51820", PublicKey: "wgpub", LocalIPs: []string{"10.0.0.2/32"}, MTU: 1420},
	)

	b := BuildBundle(cfg, "127.0.0.1:9091", "192.168.1.50")
	if b.PACURL != "http://192.168.1.50:9091/proxy.pac" {
		t.Fatalf("PACURL = %q", b.PACURL)
	}
	if !strings.Contains(b.PACScript, "PROXY 192.168.1.50:8080") || !strings.Contains(b.PACScript, "*.internal") {
		t.Fatalf("unexpected PACScript:\n%s", b.PACScript)
	}
	if len(b.Links) < 5 {
		t.Fatalf("expected listener + outbound links, got %+v", b.Links)
	}

	var foundVLESS, foundWG bool
	for _, ln := range b.Links {
		if strings.HasPrefix(ln.URI, "vless://") && strings.Contains(ln.URI, "security=reality") {
			foundVLESS = true
		}
		if strings.HasPrefix(ln.URI, "wg://wg.example.com:51820") {
			foundWG = true
		}
	}
	if !foundVLESS || !foundWG {
		t.Fatalf("missing expected exported links: %+v", b.Links)
	}

	qr, err := RenderQRUnicode(b.PACURL)
	if err != nil || !strings.Contains(qr, "█") {
		t.Fatalf("expected non-empty Unicode QR, err=%v len=%d", err, len(qr))
	}

	// Loopback-only listeners without explicit host stay on loopback and flag LoopbackOnly.
	loopBundle := BuildBundle(cfg, "127.0.0.1:9091", "")
	if !loopBundle.LoopbackOnly || !strings.HasPrefix(loopBundle.ProxyAddr, "127.0.0.1:") {
		t.Fatalf("expected LoopbackOnly on 127.0.0.1, got %+v", loopBundle)
	}

	// RenderQRGrid produces side-by-side columns.
	grid := RenderQRGrid(b.Links[:2], 2)
	if !strings.Contains(grid, "main (HTTP)") || !strings.Contains(grid, "main (SOCKS5)") {
		t.Fatalf("expected both column headers in RenderQRGrid, got:\n%s", grid)
	}

	// Full config URI round-trip (compact TRECTA://C1/... QR-Alphanumeric format).
	secURI, err := ExportConfigURI(cfg, true)
	if err != nil || !strings.HasPrefix(secURI, "TRECTA://C1/") {
		t.Fatalf("ExportConfigURI failed: %v %q", err, secURI)
	}
	restored, err := ImportConfigURI(secURI)
	if err != nil {
		t.Fatalf("ImportConfigURI failed: %v", err)
	}
	if len(restored.Outbounds) != len(cfg.Outbounds) || len(restored.Routes) != len(cfg.Routes) {
		t.Fatalf("restored config mismatch: got outbounds=%d routes=%d want=%d/%d", len(restored.Outbounds), len(restored.Routes), len(cfg.Outbounds), len(cfg.Routes))
	}
	if _, err := RenderQRUnicode(secURI); err != nil {
		t.Fatalf("expected full config URI to fit in QR code, err=%v (len=%d)", err, len(secURI))
	}
}
