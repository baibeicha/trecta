package serverrt

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/trecta/internal/auditlog"
	"github.com/baibeicha/trectacore"
)

func TestRunnerAuditLogEndToEnd(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("audit-e2e-ok"))
	}))
	defer target.Close()

	_, targetPortStr, err := net.SplitHostPort(strings.TrimPrefix(target.URL, "http://"))
	if err != nil {
		t.Fatalf("SplitHostPort target: %v", err)
	}
	targetPort, err := strconv.Atoi(targetPortStr)
	if err != nil {
		t.Fatalf("parse targetPort: %v", err)
	}

	auditDir := t.TempDir()
	cfg := trectacore.DefaultConfig()
	cfg.SSRF.DenyPrivateNetworks = false
	cfg.Listeners = []trectacore.ListenerConfig{
		{
			Name:   "proxy-mixed",
			Type:   "mixed",
			Listen: "127.0.0.1:0",
			Auth: &trectacore.ListenerAuthConfig{
				Required: true,
				Users: []trectacore.ListenerUserConfig{
					{ID: "u-audit-1", Username: "alice", Password: "p1"},
				},
			},
		},
	}

	app, err := BuildApp(Options{
		Config:             cfg,
		AdminAddr:          "127.0.0.1:0",
		AdminSet:           true,
		AuditDir:           auditDir,
		AuditRetentionDays: 365,
	})
	if err != nil {
		t.Fatalf("BuildApp: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() { _ = app.Close(context.Background()) }()

	runner, err := app.Container().Resolve[*Runner]()
	if err != nil {
		t.Fatalf("resolve Runner: %v", err)
	}
	proxyAddr := runner.Addrs()[0]

	// Open a real SOCKS5 TCP tunnel authenticated as alice/p1 to 127.0.0.1:targetPort.
	conn, err := net.DialTimeout("tcp", proxyAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	localClientAddr := conn.LocalAddr().String()
	_, clientPortStr, _ := net.SplitHostPort(localClientAddr)

	// Method negotiation: VER=5, NMETHODS=1, USERPASS=2
	if _, err := conn.Write([]byte{0x05, 0x01, 0x02}); err != nil {
		t.Fatal(err)
	}
	var mresp [2]byte
	if _, err := io.ReadFull(conn, mresp[:]); err != nil {
		t.Fatal(err)
	}
	if mresp != [2]byte{0x05, 0x02} {
		t.Fatalf("unexpected method reply: %v", mresp)
	}

	// RFC 1929 username/password auth: alice / p1
	authReq := []byte{0x01, byte(len("alice"))}
	authReq = append(authReq, "alice"...)
	authReq = append(authReq, byte(len("p1")))
	authReq = append(authReq, "p1"...)
	if _, err := conn.Write(authReq); err != nil {
		t.Fatal(err)
	}
	var aresp [2]byte
	if _, err := io.ReadFull(conn, aresp[:]); err != nil {
		t.Fatal(err)
	}
	if aresp != [2]byte{0x01, 0x00} {
		t.Fatalf("auth failed: %v", aresp)
	}

	// SOCKS5 CONNECT 127.0.0.1:targetPort
	var creq [10]byte
	creq[0] = 0x05
	creq[1] = 0x01 // CONNECT
	creq[2] = 0x00
	creq[3] = 0x01 // IPv4
	copy(creq[4:8], []byte{127, 0, 0, 1})
	binary.BigEndian.PutUint16(creq[8:10], uint16(targetPort))
	if _, err := conn.Write(creq[:]); err != nil {
		t.Fatal(err)
	}
	var creply [10]byte
	if _, err := io.ReadFull(conn, creply[:]); err != nil {
		t.Fatal(err)
	}
	if creply[1] != 0x00 {
		t.Fatalf("CONNECT reply code = %d, want 0", creply[1])
	}

	// Exchange an HTTP/1.0 request over the SOCKS5 tunnel and close cleanly.
	_, err = conn.Write([]byte("GET / HTTP/1.0\r\nHost: 127.0.0.1\r\n\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	respBytes, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if !bytes.Contains(respBytes, []byte("audit-e2e-ok")) {
		t.Fatalf("unexpected tunnel response: %q", string(respBytes))
	}

	// Allow engine trackedConn.Close() event to enter subscriber channel, then flush.
	var recs []auditlog.Record
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_ = runner.FlushAudit(context.Background())
		recs, err = auditlog.QueryAll(auditDir, auditlog.QueryFilter{User: "alice"})
		if err != nil {
			t.Fatalf("QueryAll: %v", err)
		}
		if len(recs) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	if len(recs) != 1 {
		t.Fatalf("expected 1 audit record for alice, got %d (writer stats=%+v)", len(recs), runner.AuditStats())
	}
	r := recs[0]
	if r.Username != "alice" || r.UserID != "u-audit-1" {
		t.Fatalf("unexpected user attribution: id=%q username=%q", r.UserID, r.Username)
	}
	if r.TargetIP.String() != "127.0.0.1" || int(r.TargetPort) != targetPort {
		t.Fatalf("unexpected target: %s", r.TargetAddrString())
	}
	if r.ClientIP.String() != "127.0.0.1" || strconv.Itoa(int(r.ClientPort)) != clientPortStr {
		t.Fatalf("unexpected client addr: got %s, want 127.0.0.1:%s", r.ClientAddrString(), clientPortStr)
	}
	if r.BytesIn == 0 || r.BytesOut == 0 {
		t.Fatalf("expected non-zero traffic counters, got in=%d out=%d", r.BytesIn, r.BytesOut)
	}
}
