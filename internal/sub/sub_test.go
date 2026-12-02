package sub

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/trecta/internal/share"
	"github.com/baibeicha/trectacore"
)

func TestParseTrectaConfigURIC1AndV1(t *testing.T) {
	src := trectacore.DefaultConfig()
	src.DefaultOutbound = "hk-pool"
	src.SSRF = trectacore.SSRFConfig{
		DenyPrivateNetworks: false,
		AllowCIDRs:          []string{"10.0.0.0/8"},
	}
	src.DNS = trectacore.DNSConfig{
		DefaultUpstreams: []string{"https://1.1.1.1/dns-query"},
		DoHUseGET:        true,
	}
	src.Outbounds = append(src.Outbounds,
		trectacore.OutboundConfig{
			Name:        "hk-vless",
			Type:        "vless",
			Addr:        "hk.example.com:443",
			UUID:        "11111111-1111-1111-1111-111111111111",
			PublicKey:   "pub-key",
			ShortID:     "abcd",
			Fingerprint: "chrome",
			ServerName:  "cdn.example.com",
		},
		trectacore.OutboundConfig{
			Name:       "hk-trojan",
			Type:       "trojan",
			Addr:       "tr.example.com:443",
			Password:   "top-secret",
			TLS:        true,
			ServerName: "tr.example.com",
		},
		trectacore.OutboundConfig{
			Name: "hk-pool",
			Type: "pool",
			Pool: &trectacore.PoolConfig{
				Strategy: "least-latency",
				Members:  []string{"hk-vless", "hk-trojan"},
			},
		},
	)
	src.Routes = []trectacore.RouteConfig{
		{Match: trectacore.MatchRule{DomainSuffix: []string{".internal"}}, Outbound: "direct"},
		{Match: trectacore.MatchRule{DomainSuffix: []string{".org"}}, Outbound: "hk-pool"},
	}

	c1URI, err := share.ExportConfigURI(src, true)
	if err != nil {
		t.Fatalf("ExportConfigURI: %v", err)
	}

	parsed, err := Parse([]byte("  \n"+c1URI+"\n"), "sub:corp:")
	if err != nil {
		t.Fatalf("Parse C1: %v", err)
	}
	if len(parsed.Outbounds) != 3 {
		t.Fatalf("expected 3 non-builtin outbounds, got %d: %+v", len(parsed.Outbounds), parsed.Outbounds)
	}
	if parsed.DefaultOutbound != "sub:corp:hk-pool" {
		t.Fatalf("DefaultOutbound = %q, want sub:corp:hk-pool", parsed.DefaultOutbound)
	}
	if parsed.SSRF == nil || parsed.SSRF.DenyPrivateNetworks || len(parsed.SSRF.AllowCIDRs) != 1 {
		t.Fatalf("unexpected SSRF: %+v", parsed.SSRF)
	}
	if parsed.DNS == nil || !parsed.DNS.DoHUseGET || len(parsed.DNS.DefaultUpstreams) != 1 {
		t.Fatalf("unexpected DNS: %+v", parsed.DNS)
	}
	if parsed.Outbounds[0].Name != "sub:corp:hk-vless" || parsed.Outbounds[1].Password != "top-secret" {
		t.Fatalf("unexpected outbounds: %+v", parsed.Outbounds)
	}
	if !reflect.DeepEqual(parsed.Outbounds[2].Pool.Members, []string{"sub:corp:hk-vless", "sub:corp:hk-trojan"}) {
		t.Fatalf("pool members not prefixed: %+v", parsed.Outbounds[2].Pool.Members)
	}
	if len(parsed.Routes) != 2 || parsed.Routes[0].Outbound != "direct" || parsed.Routes[1].Outbound != "sub:corp:hk-pool" {
		t.Fatalf("unexpected routes: %+v", parsed.Routes)
	}

	// Verify v1 trecta://config?v=1&data=... format as well.
	v1Payload := share.ConfigPayload{
		Version:         1,
		DefaultOutbound: "n1",
		Outbounds: []trectacore.OutboundConfig{
			{Name: "direct", Type: "direct"},
			{Name: "n1", Type: "socks5", Addr: "10.0.0.2:1080"},
		},
		Routes: []trectacore.RouteConfig{
			{Match: trectacore.MatchRule{ExactDomains: []string{"example.com"}}, Outbound: "n1"},
		},
	}
	rawJSON, err := json.Marshal(v1Payload)
	if err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	if _, err := gw.Write(rawJSON); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	v1URI := "trecta://config?v=1&data=" + base64.RawURLEncoding.EncodeToString(gz.Bytes())
	p1, err := Parse([]byte(v1URI), "v1-")
	if err != nil {
		t.Fatalf("Parse v1: %v", err)
	}
	if len(p1.Outbounds) != 1 || p1.Outbounds[0].Name != "v1-n1" {
		t.Fatalf("unexpected v1 outbounds: %+v", p1.Outbounds)
	}
	if p1.DefaultOutbound != "v1-n1" || len(p1.Routes) != 1 || p1.Routes[0].Outbound != "v1-n1" {
		t.Fatalf("unexpected v1 default/routes: %+v", p1)
	}
}

func TestParseYAMLAndJSONConfigs(t *testing.T) {
	yamlBody := `# Trecta YAML subscription
trecta:
  ssrf:
    deny_private_networks: false
  dns:
    default_upstreams: ["udp://9.9.9.9:53"]
    query_timeout: 4s
  outbounds:
    - name: direct
      type: direct
    - name: hop-a
      type: socks5
      addr: "127.0.0.1:1080"
    - name: hop-b
      type: http
      addr: "127.0.0.1:3128"
    - name: my-chain
      type: chain
      chain: [hop-a, hop-b]
    - name: my-pool
      type: pool
      pool:
        strategy: round-robin
        cooldown: 15s
        members: [hop-a, my-chain]
  routes:
    - match:
        domain_suffix: [".lan"]
      outbound: direct
    - match:
        domain_suffix: [".example.org"]
      outbound: my-pool
  default_outbound: my-pool
`
	p, err := Parse([]byte(yamlBody), "sub:y:")
	if err != nil {
		t.Fatalf("Parse YAML: %v", err)
	}
	if len(p.Outbounds) != 4 {
		t.Fatalf("expected 4 outbounds, got %d: %+v", len(p.Outbounds), p.Outbounds)
	}
	if p.SSRF == nil || p.SSRF.DenyPrivateNetworks {
		t.Fatalf("expected SSRF DenyPrivateNetworks=false, got %+v", p.SSRF)
	}
	if p.DNS == nil || p.DNS.QueryTimeout != 4*time.Second {
		t.Fatalf("unexpected DNS: %+v", p.DNS)
	}
	if !reflect.DeepEqual(p.Outbounds[2].Chain, []string{"sub:y:hop-a", "sub:y:hop-b"}) {
		t.Fatalf("chain hops not rewritten: %+v", p.Outbounds[2].Chain)
	}
	if !reflect.DeepEqual(p.Outbounds[3].Pool.Members, []string{"sub:y:hop-a", "sub:y:my-chain"}) {
		t.Fatalf("pool members not rewritten: %+v", p.Outbounds[3].Pool.Members)
	}
	if p.Outbounds[3].Pool.Cooldown != 15*time.Second {
		t.Fatalf("pool cooldown = %v, want 15s", p.Outbounds[3].Pool.Cooldown)
	}
	if p.Routes[0].Outbound != "direct" || p.Routes[1].Outbound != "sub:y:my-pool" {
		t.Fatalf("unexpected routes: %+v", p.Routes)
	}
	if p.DefaultOutbound != "sub:y:my-pool" {
		t.Fatalf("DefaultOutbound = %q, want sub:y:my-pool", p.DefaultOutbound)
	}

	// Top-level YAML outbounds: without trecta: wrapper.
	topYAML := `outbounds:
  - name: edge-1
    type: trojan
    addr: edge.example.com:443
    password: pw
    tls: true
`
	pTop, err := Parse([]byte(topYAML), "")
	if err != nil {
		t.Fatalf("Parse top-level YAML: %v", err)
	}
	if len(pTop.Outbounds) != 1 || pTop.Outbounds[0].Name != "edge-1" {
		t.Fatalf("unexpected top-level YAML result: %+v", pTop)
	}

	// JSON {outbounds:[...]} and {trecta:{outbounds:[...]}} formats.
	jsonDirect := `{"outbounds":[{"name":"j1","type":"http","addr":"10.0.0.5:8080"}],"default_outbound":"j1"}`
	pj1, err := Parse([]byte(jsonDirect), "j:")
	if err != nil {
		t.Fatalf("Parse JSON direct: %v", err)
	}
	if len(pj1.Outbounds) != 1 || pj1.Outbounds[0].Name != "j:j1" || pj1.DefaultOutbound != "j:j1" {
		t.Fatalf("unexpected JSON direct result: %+v", pj1)
	}

	jsonWrapped := `{"trecta":{"outbounds":[{"name":"j2","type":"socks5","addr":"10.0.0.6:1080"}]}}`
	pj2, err := Parse([]byte(jsonWrapped), "w:")
	if err != nil {
		t.Fatalf("Parse JSON wrapped: %v", err)
	}
	if len(pj2.Outbounds) != 1 || pj2.Outbounds[0].Name != "w:j2" {
		t.Fatalf("unexpected JSON wrapped result: %+v", pj2)
	}
}

func TestParseBase64MixedURIListAndProtocols(t *testing.T) {
	sip002UserInfo := base64.RawURLEncoding.EncodeToString([]byte("aes-256-gcm:sip-secret"))
	legacySS := base64.StdEncoding.EncodeToString([]byte("chacha20-ietf-poly1305:legacypw@198.51.100.40:8388"))

	lines := []string{
		"# comment line should be ignored",
		"vless://11111111-2222-3333-4444-555555555555@198.51.100.1:443?type=tcp&security=reality&sni=www.cloudflare.com&pbk=realityPubKey&sid=01ab&fp=chrome&flow=xtls-rprx-vision&path=/v&host=cdn.example.com#US%20Reality%2001",
		"vless://aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee@198.51.100.2:443?type=ws&security=tls&sni=ws.example.com&path=/ws&host=ws.example.com&allowInsecure=1#US%20Reality%2001",
		"trojan://tr-pass@tr.example.com:443?sni=tr.example.com&type=ws&path=/tr&host=cdn.tr.example.com&allowInsecure=1#HK%20Trojan",
		"ss://" + sip002UserInfo + "@198.51.100.3:8388#SS-SIP002",
		"ss://2022-blake3-aes-128-gcm:AAAAAAAAAAAAAAAAAAAAAA==@198.51.100.4:8388#SS-2022",
		"ss://" + legacySS + "#SS-Legacy",
		"socks5://alice:s3cr3t@198.51.100.5:1080#Socks%20Node",
		"socks://198.51.100.6:1081",
		"http://huser:hpw@198.51.100.7:8080#HTTP-Node",
		"https://198.51.100.8:443?sni=proxy.example.com#HTTPS-Node",
		"ssh://ubuntu@198.51.100.9:2222#SSH-Bastion",
		"wg://198.51.100.10:51820?publickey=wgPubKey&privatekey=wgPrivKey&address=10.0.0.2/32,fd00::2/128&mtu=1420&reserved=1,2,3#%F0%9F%9A%80",
		"wireguard://198.51.100.11:51820?publickey=wgPub2&privatekey=wgPriv2&address=10.0.0.3/32#WG-Alt",
		"masque://198.51.100.12:443?sni=masque.example.com&transport=h3#MASQUE-Edge",
		"unsupported://ignored.example.com:1234#skip",
	}
	rawList := strings.Join(lines, "\r\n")

	// Test raw list as well as Std, RawStd, URL, RawURL (including MIME line breaks).
	variants := []struct {
		name string
		data []byte
	}{
		{"raw", []byte(rawList)},
		{"base64-std", []byte(base64.StdEncoding.EncodeToString([]byte(rawList)))},
		{"base64-raw-std", []byte(base64.RawStdEncoding.EncodeToString([]byte(rawList)))},
		{"base64-url", []byte(base64.URLEncoding.EncodeToString([]byte(rawList)))},
		{"base64-raw-url", []byte(base64.RawURLEncoding.EncodeToString([]byte(rawList)))},
		{"base64-wrapped", []byte(wrapLines(base64.StdEncoding.EncodeToString([]byte(rawList)), 64))},
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			p, err := Parse(tc.data, "sub:mix:")
			if err != nil {
				t.Fatalf("Parse(%s): %v", tc.name, err)
			}
			if len(p.Outbounds) != 14 {
				t.Fatalf("got %d outbounds, want 14: %+v", len(p.Outbounds), p.Outbounds)
			}

			byName := make(map[string]trectacore.OutboundConfig, len(p.Outbounds))
			for _, ob := range p.Outbounds {
				byName[ob.Name] = ob
			}

			// 1. VLESS REALITY + duplicate name deduplication
			vReality, ok := byName["sub:mix:US-Reality-01"]
			if !ok {
				t.Fatalf("missing sub:mix:US-Reality-01 in %+v", p.Outbounds)
			}
			if vReality.Type != "vless" || vReality.UUID != "11111111-2222-3333-4444-555555555555" ||
				vReality.PublicKey != "realityPubKey" || vReality.ShortID != "01ab" ||
				vReality.Fingerprint != "chrome" || vReality.ServerName != "www.cloudflare.com" ||
				vReality.Flow != "xtls-rprx-vision" || vReality.Transport != "tcp" ||
				vReality.Path != "/v" || vReality.HostHeader != "cdn.example.com" || vReality.TLS {
				t.Fatalf("unexpected vless reality outbound: %+v", vReality)
			}

			vTLS, ok := byName["sub:mix:US-Reality-01-2"]
			if !ok {
				t.Fatalf("missing deduplicated sub:mix:US-Reality-01-2")
			}
			if vTLS.Type != "vless" || !vTLS.TLS || !vTLS.InsecureSkipVerify || vTLS.Transport != "ws" || vTLS.Path != "/ws" || vTLS.HostHeader != "ws.example.com" {
				t.Fatalf("unexpected vless tls outbound: %+v", vTLS)
			}

			// 2. Trojan
			tr := byName["sub:mix:HK-Trojan"]
			if tr.Type != "trojan" || tr.Password != "tr-pass" || !tr.TLS || !tr.InsecureSkipVerify ||
				tr.ServerName != "tr.example.com" || tr.Transport != "ws" || tr.Path != "/tr" || tr.HostHeader != "cdn.tr.example.com" {
				t.Fatalf("unexpected trojan outbound: %+v", tr)
			}

			// 3. Shadowsocks SIP002, SS2022, Legacy
			ss1 := byName["sub:mix:SS-SIP002"]
			if ss1.Type != "shadowsocks" || ss1.Method != "aes-256-gcm" || ss1.Password != "sip-secret" || ss1.Addr != "198.51.100.3:8388" {
				t.Fatalf("unexpected SIP002 outbound: %+v", ss1)
			}
			ss2022 := byName["sub:mix:SS-2022"]
			if ss2022.Type != "shadowsocks" || ss2022.Method != "2022-blake3-aes-128-gcm" ||
				ss2022.Password != "AAAAAAAAAAAAAAAAAAAAAA==" || ss2022.PreSharedKey != "AAAAAAAAAAAAAAAAAAAAAA==" {
				t.Fatalf("unexpected SS2022 outbound: %+v", ss2022)
			}
			ssLeg := byName["sub:mix:SS-Legacy"]
			if ssLeg.Type != "shadowsocks" || ssLeg.Method != "chacha20-ietf-poly1305" || ssLeg.Password != "legacypw" || ssLeg.Addr != "198.51.100.40:8388" {
				t.Fatalf("unexpected legacy SS outbound: %+v", ssLeg)
			}

			// 4. SOCKS5 / SOCKS
			s5 := byName["sub:mix:Socks-Node"]
			if s5.Type != "socks5" || s5.Addr != "198.51.100.5:1080" || s5.Username != "alice" || s5.Password != "s3cr3t" {
				t.Fatalf("unexpected socks5 outbound: %+v", s5)
			}
			sUnnamed := byName["sub:mix:node-1"]
			if sUnnamed.Type != "socks5" || sUnnamed.Addr != "198.51.100.6:1081" {
				t.Fatalf("unexpected unnamed socks outbound: %+v", sUnnamed)
			}

			// 5. HTTP / HTTPS
			h := byName["sub:mix:HTTP-Node"]
			if h.Type != "http" || h.TLS || h.Username != "huser" || h.Password != "hpw" || h.Addr != "198.51.100.7:8080" {
				t.Fatalf("unexpected http outbound: %+v", h)
			}
			hs := byName["sub:mix:HTTPS-Node"]
			if hs.Type != "https" || !hs.TLS || hs.ServerName != "proxy.example.com" || hs.Addr != "198.51.100.8:443" {
				t.Fatalf("unexpected https outbound: %+v", hs)
			}

			// 6. SSH
			sshOb := byName["sub:mix:SSH-Bastion"]
			if sshOb.Type != "ssh" || sshOb.Username != "ubuntu" || sshOb.Addr != "198.51.100.9:2222" {
				t.Fatalf("unexpected ssh outbound: %+v", sshOb)
			}

			// 7. WireGuard (emoji-only fragment -> node-2)
			wg1 := byName["sub:mix:node-2"]
			if wg1.Type != "wireguard" || wg1.Endpoint != "198.51.100.10:51820" ||
				wg1.PublicKey != "wgPubKey" || wg1.PrivateKey != "wgPrivKey" ||
				!reflect.DeepEqual(wg1.LocalIPs, []string{"10.0.0.2/32", "fd00::2/128"}) ||
				wg1.MTU != 1420 || wg1.Options["reserved"] != "1,2,3" {
				t.Fatalf("unexpected wg outbound: %+v", wg1)
			}
			wg2 := byName["sub:mix:WG-Alt"]
			if wg2.Type != "wireguard" || wg2.Endpoint != "198.51.100.11:51820" {
				t.Fatalf("unexpected wireguard:// outbound: %+v", wg2)
			}

			// 8. MASQUE
			mq := byName["sub:mix:MASQUE-Edge"]
			if mq.Type != "masque" || mq.Addr != "198.51.100.12:443" || mq.ServerName != "masque.example.com" || mq.Transport != "h3" {
				t.Fatalf("unexpected masque outbound: %+v", mq)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	cases := [][]byte{
		nil,
		[]byte("   \n\t  "),
		[]byte("# only comments\n// another comment"),
		[]byte("not-a-valid-uri-or-base64"),
		[]byte(base64.StdEncoding.EncodeToString([]byte("just plain text without schemes"))),
		[]byte("vless://@host:443#missing-uuid\nss://invalidbase64@host:8388#bad-ss"),
		[]byte("trecta:\n  default_outbound: direct\n"),
	}
	for i, c := range cases {
		if p, err := Parse(c, ""); err == nil {
			t.Fatalf("case %d: expected error, got %+v", i, p)
		}
	}
}

func TestMergeOutboundsPreservesManualAndOtherSubs(t *testing.T) {
	cfg := trectacore.DefaultConfig()
	cfg.Outbounds = append(cfg.Outbounds,
		trectacore.OutboundConfig{Name: "manual-socks", Type: "socks5", Addr: "127.0.0.1:1080"},
	)

	// Merge first subscription (unprefixed nodes -> MergeOutbounds adds sub:acme:).
	acmeV1 := []trectacore.OutboundConfig{
		{Name: "hk-1", Type: "http", Addr: "198.51.100.1:8080"},
		{Name: "jp-1", Type: "http", Addr: "198.51.100.2:8080"},
		{Name: "acme-pool", Type: "pool", Pool: &trectacore.PoolConfig{Strategy: "round-robin", Members: []string{"hk-1", "jp-1"}}},
	}
	namesA1 := MergeOutbounds(cfg, "acme", acmeV1)
	if !reflect.DeepEqual(namesA1, []string{"sub:acme:hk-1", "sub:acme:jp-1", "sub:acme:acme-pool"}) {
		t.Fatalf("unexpected namesA1: %+v", namesA1)
	}

	// Merge second subscription (already prefixed with sub:beta:).
	betaNodes := []trectacore.OutboundConfig{
		{Name: "sub:beta:us-1", Type: "socks5", Addr: "198.51.100.3:1080"},
	}
	namesB := MergeOutbounds(cfg, "beta", betaNodes)
	if !reflect.DeepEqual(namesB, []string{"sub:beta:us-1"}) {
		t.Fatalf("unexpected namesB (should not double prefix): %+v", namesB)
	}

	// Add another manual outbound later (should be moved ahead of subscription outbounds on next merge).
	cfg.Outbounds = append(cfg.Outbounds, trectacore.OutboundConfig{Name: "manual-http", Type: "http", Addr: "127.0.0.1:3128"})

	// Update acme with a different node list: old sub:acme:* replaced, manual and sub:beta:* preserved.
	acmeV2 := []trectacore.OutboundConfig{
		{Name: "sg-1", Type: "http", Addr: "198.51.100.9:8080"},
	}
	namesA2 := MergeOutbounds(cfg, "acme", acmeV2)
	if !reflect.DeepEqual(namesA2, []string{"sub:acme:sg-1"}) {
		t.Fatalf("unexpected namesA2: %+v", namesA2)
	}

	gotOrder := make([]string, len(cfg.Outbounds))
	for i, ob := range cfg.Outbounds {
		gotOrder[i] = ob.Name
	}
	wantOrder := []string{"direct", "manual-socks", "manual-http", "sub:beta:us-1", "sub:acme:sg-1"}
	if !reflect.DeepEqual(gotOrder, wantOrder) {
		t.Fatalf("outbound order = %v, want %v", gotOrder, wantOrder)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("merged config failed Validate(): %v", err)
	}
}

func TestFetchURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept"), "application/yaml") {
			t.Errorf("unexpected Accept header: %q", r.Header.Get("Accept"))
		}
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write([]byte("socks5://127.0.0.1:1080#local"))
		case "/err":
			http.Error(w, "forbidden", http.StatusForbidden)
		case "/huge":
			chunk := bytes.Repeat([]byte("a"), 1<<20)
			for range 5 {
				_, _ = w.Write(chunk)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	body, err := FetchURL(context.Background(), nil, srv.URL+"/ok", false)
	if err != nil || string(body) != "socks5://127.0.0.1:1080#local" {
		t.Fatalf("FetchURL /ok failed: err=%v body=%q", err, string(body))
	}

	if _, err := FetchURL(context.Background(), nil, srv.URL+"/err", false); err == nil {
		t.Fatalf("expected error for HTTP 403")
	}

	if _, err := FetchURL(context.Background(), nil, srv.URL+"/huge", false); err == nil {
		t.Fatalf("expected error for >4 MiB payload")
	}

	if _, err := FetchURL(context.Background(), nil, "ftp://example.com/sub", false); err == nil {
		t.Fatalf("expected error for unsupported scheme")
	}

	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("http://127.0.0.1:3128#tls-ok"))
	}))
	defer tlsSrv.Close()

	if _, err := FetchURL(context.Background(), nil, tlsSrv.URL, false); err == nil {
		t.Fatalf("expected TLS verification error when insecure=false")
	}
	tlsBody, err := FetchURL(context.Background(), nil, tlsSrv.URL, true)
	if err != nil || string(tlsBody) != "http://127.0.0.1:3128#tls-ok" {
		t.Fatalf("FetchURL insecure=true failed: err=%v body=%q", err, string(tlsBody))
	}
}

func wrapLines(s string, width int) string {
	var b strings.Builder
	for i := 0; i < len(s); i += width {
		end := i + width
		if end > len(s) {
			end = len(s)
		}
		b.WriteString(s[i:end])
		b.WriteByte('\n')
	}
	return b.String()
}
