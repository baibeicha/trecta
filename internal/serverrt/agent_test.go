package serverrt

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/xtransports/reality"
)

func TestPanelAgentRegisterPersistAndReload(t *testing.T) {
	stateDir := t.TempDir()

	priv, pub, err := reality.GenerateX25519Keypair()
	if err != nil {
		t.Fatalf("GenerateX25519Keypair: %v", err)
	}

	var mu sync.Mutex
	var registerCalls int
	var lastRegisterReq panelRegisterRequest
	var lastRegisterAuth string
	var lastRegisterEnroll string

	var heartbeatCalls int
	var lastHBToken string

	panelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes/register":
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			var req panelRegisterRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			registerCalls++
			lastRegisterReq = req
			lastRegisterAuth = r.Header.Get("Authorization")
			lastRegisterEnroll = r.Header.Get("X-Enroll-Token")
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(panelAgentState{
				NodeID:     "node-42",
				AgentToken: "agent-secret-42",
			})

		case "/api/v1/nodes/node-42/heartbeat":
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			mu.Lock()
			heartbeatCalls++
			lastHBToken = r.Header.Get("X-Node-Token")
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(SyncUsersRequest{})

		default:
			http.NotFound(w, r)
		}
	}))
	defer panelSrv.Close()

	cfg := trectacore.DefaultConfig()
	cfg.Listeners = []trectacore.ListenerConfig{
		{
			Name:   "reality",
			Type:   "vless-reality",
			Listen: "127.0.0.1:0",
			Reality: &trectacore.RealityConfig{
				PrivateKey:  priv,
				PublicKey:   pub,
				ShortIDs:    []string{"0123456789abcdef"},
				Dest:        "www.microsoft.com:443",
				ServerNames: []string{"www.microsoft.com"},
				UUIDs:       []string{"11111111-1111-4111-8111-111111111111"},
			},
		},
		{
			Name:         "ss",
			Type:         "ss2022",
			Listen:       "127.0.0.1:0",
			Method:       "2022-blake3-aes-256-gcm",
			PreSharedKey: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
		},
		{
			Name:   "mixed",
			Type:   "mixed",
			Listen: "127.0.0.1:0",
		},
	}

	app1, err := BuildApp(Options{
		AdminAddr:              "127.0.0.1:0",
		AdminSet:               true,
		Config:                 cfg,
		PanelURL:               panelSrv.URL,
		PanelEnrollToken:       "enroll-tok-1",
		PanelStateDir:          stateDir,
		NodeName:               "edge-fra-01",
		NodeRegion:             "eu-central",
		NodePublicHost:         "203.0.113.55",
		PanelHeartbeatInterval: 30 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("BuildApp 1: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app1.Build(ctx); err != nil {
		t.Fatalf("app1.Build: %v", err)
	}
	app1Closed := false
	defer func() {
		if !app1Closed {
			_ = app1.Close(context.Background())
		}
	}()

	// Verify registration happened and state file persisted.
	mu.Lock()
	if registerCalls != 1 {
		mu.Unlock()
		t.Fatalf("registerCalls = %d, want 1", registerCalls)
	}
	if lastRegisterAuth != "Bearer enroll-tok-1" || lastRegisterEnroll != "enroll-tok-1" {
		mu.Unlock()
		t.Fatalf("unexpected register headers: auth=%q enroll=%q", lastRegisterAuth, lastRegisterEnroll)
	}
	if lastRegisterReq.Name != "edge-fra-01" || lastRegisterReq.Region != "eu-central" || lastRegisterReq.PublicHost != "203.0.113.55" {
		mu.Unlock()
		t.Fatalf("unexpected register metadata: %+v", lastRegisterReq)
	}
	if len(lastRegisterReq.Endpoints) != 3 {
		mu.Unlock()
		t.Fatalf("endpoints len = %d, want 3", len(lastRegisterReq.Endpoints))
	}
	for _, ep := range lastRegisterReq.Endpoints {
		if ep.Port <= 0 {
			mu.Unlock()
			t.Fatalf("expected bound port > 0 for endpoint %+v", ep)
		}
	}
	if lastRegisterReq.Endpoints[0].Protocol != "vless-reality" || lastRegisterReq.Endpoints[0].PublicKey != pub || lastRegisterReq.Endpoints[0].ShortID != "0123456789abcdef" || lastRegisterReq.Endpoints[0].SNI != "www.microsoft.com" {
		mu.Unlock()
		t.Fatalf("unexpected reality endpoint: %+v", lastRegisterReq.Endpoints[0])
	}
	if lastRegisterReq.Endpoints[1].Protocol != "ss2022" || lastRegisterReq.Endpoints[1].Method != "2022-blake3-aes-256-gcm" {
		mu.Unlock()
		t.Fatalf("unexpected ss2022 endpoint: %+v", lastRegisterReq.Endpoints[1])
	}
	mu.Unlock()

	statePath := filepath.Join(stateDir, "panel-agent.json")
	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("stat %s: %v", statePath, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("state file perm = %v, want 0600", info.Mode().Perm())
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		hb := heartbeatCalls
		tok := lastHBToken
		mu.Unlock()
		if hb >= 1 && tok == "agent-secret-42" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	if heartbeatCalls < 1 || lastHBToken != "agent-secret-42" {
		mu.Unlock()
		t.Fatalf("expected heartbeat with agent-secret-42, got calls=%d token=%q", heartbeatCalls, lastHBToken)
	}
	mu.Unlock()

	// Stop app1 cleanly.
	app1Closed = true
	if err := app1.Close(context.Background()); err != nil {
		t.Fatalf("app1.Close: %v", err)
	}

	// Start app2 using persisted stateDir and NO enroll token.
	app2, err := BuildApp(Options{
		AdminAddr:              "127.0.0.1:0",
		AdminSet:               true,
		ListenAddr:             "127.0.0.1:0",
		ListenOverride:         true,
		PanelURL:               panelSrv.URL,
		PanelEnrollToken:       "",
		PanelStateDir:          stateDir,
		PanelHeartbeatInterval: 30 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("BuildApp 2: %v", err)
	}
	if err := app2.Build(ctx); err != nil {
		t.Fatalf("app2.Build: %v", err)
	}
	defer func() { _ = app2.Close(context.Background()) }()

	mu.Lock()
	prevHB := heartbeatCalls
	mu.Unlock()

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		hb := heartbeatCalls
		reg := registerCalls
		mu.Unlock()
		if hb > prevHB {
			if reg != 1 {
				t.Fatalf("expected no additional register calls on reload, got %d", reg)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("expected heartbeat after reloading persisted panel-agent.json")
}

func TestPanelAgentHeartbeatSyncStatsAndRevocation(t *testing.T) {
	stateDir := t.TempDir()

	var mu sync.Mutex
	var heartbeatCalls int
	var lastHBReq panelHeartbeatRequest
	hbUsers := []SyncUserEntry{
		{
			ID:        "u-alice",
			Username:  "alice",
			MixedPass: "alice-pass",
			Protocols: []string{"mixed"},
		},
	}
	var hbRevoke []string
	var sawAliceStats atomic.Bool

	panelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes/register":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(panelAgentState{
				NodeID:     "node-sync",
				AgentToken: "agent-sync-tok",
			})
		case "/api/v1/nodes/node-sync/heartbeat":
			var req panelHeartbeatRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			heartbeatCalls++
			lastHBReq = req
			if st, ok := req.UsersStats["u-alice"]; ok && (st.Requests > 0 || st.Active > 0 || st.BytesIn > 0 || st.BytesOut > 0) {
				sawAliceStats.Store(true)
			}
			resp := SyncUsersRequest{
				Users:     hbUsers,
				RevokeIDs: hbRevoke,
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(resp)
		default:
			http.NotFound(w, r)
		}
	}))
	defer panelSrv.Close()

	cfg := trectacore.DefaultConfig()
	cfg.Listeners = []trectacore.ListenerConfig{
		{
			Name:   "mixed",
			Type:   "mixed",
			Listen: "127.0.0.1:0",
		},
	}

	app, err := BuildApp(Options{
		AdminAddr:              "127.0.0.1:0",
		AdminSet:               true,
		AllowLocal:             true,
		Config:                 cfg,
		PanelURL:               panelSrv.URL,
		PanelEnrollToken:       "enroll-sync",
		PanelStateDir:          stateDir,
		PanelHeartbeatInterval: 40 * time.Millisecond,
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

	// Wait for >= 2 heartbeats so heartbeat #1's ApplySyncedUsers has completed.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		hb := heartbeatCalls
		mu.Unlock()
		if hb >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	runner, err := app.Container().Resolve[*Runner]()
	if err != nil {
		t.Fatalf("resolve runner: %v", err)
	}
	mixedAddr := runner.Addrs()[0]

	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("echo listen: %v", err)
	}
	defer func() { _ = echoLn.Close() }()
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	conn, err := net.DialTimeout("tcp", mixedAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial mixed %s: %v", mixedAddr, err)
	}
	defer func() { _ = conn.Close() }()

	connectReq := "CONNECT " + echoLn.Addr().String() + " HTTP/1.1\r\nHost: " + echoLn.Addr().String() + "\r\nProxy-Authorization: Basic YWxpY2U6YWxpY2UtcGFzcw==\r\n\r\n"
	if _, err := conn.Write([]byte(connectReq)); err != nil {
		t.Fatalf("write CONNECT: %v", err)
	}
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read CONNECT status: %v", err)
	}
	if !contains200(statusLine) {
		bodyRest, _ := io.ReadAll(io.LimitReader(br, 1024))
		t.Fatalf("expected 200 Connection Established for alice, got %q body=%q", statusLine, string(bodyRest))
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil || line == "\r\n" {
			break
		}
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatalf("write tunnel ping: %v", err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(br, buf); err != nil {
		t.Fatalf("read tunnel pong: %v", err)
	}
	if string(buf) != "ping" {
		t.Fatalf("got %q, want ping", string(buf))
	}

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !sawAliceStats.Load() {
		time.Sleep(20 * time.Millisecond)
	}
	if !sawAliceStats.Load() {
		mu.Lock()
		stats := lastHBReq.UsersStats
		mu.Unlock()
		t.Fatalf("expected heartbeat users_stats to record u-alice traffic, got %+v", stats)
	}

	// Revoke u-alice via next heartbeat response.
	mu.Lock()
	hbUsers = nil
	hbRevoke = []string{"u-alice"}
	mu.Unlock()

	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	one := make([]byte, 1)
	if _, err := br.Read(one); err == nil {
		t.Fatal("expected active tunnel to close after u-alice revocation")
	}
}

func TestPanelAgentInsecureTLS(t *testing.T) {
	stateDir := t.TempDir()
	var gotHB atomic.Bool

	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes/register":
			_ = json.NewEncoder(w).Encode(panelAgentState{
				NodeID:     "tls-node",
				AgentToken: "tls-agent-tok",
			})
		case "/api/v1/nodes/tls-node/heartbeat":
			gotHB.Store(true)
			_ = json.NewEncoder(w).Encode(SyncUsersRequest{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer tlsSrv.Close()

	app, err := BuildApp(Options{
		ListenAddr:             "127.0.0.1:0",
		ListenOverride:         true,
		AdminAddr:              "127.0.0.1:0",
		AdminSet:               true,
		PanelURL:               tlsSrv.URL,
		PanelEnrollToken:       "tls-enroll",
		PanelStateDir:          stateDir,
		PanelInsecure:          true,
		PanelHeartbeatInterval: 30 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("BuildApp: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() { _ = app.Close(context.Background()) }()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !gotHB.Load() {
		time.Sleep(20 * time.Millisecond)
	}
	if !gotHB.Load() {
		t.Fatal("expected heartbeat over self-signed TLS with PanelInsecure=true")
	}
}

func contains200(line string) bool {
	return len(line) >= 12 && line[9:12] == "200"
}
