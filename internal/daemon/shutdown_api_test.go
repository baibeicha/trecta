package daemon

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/trectacore"
)

func TestDaemonShutdownEndpoint(t *testing.T) {
	t.Setenv("TRECTA_GEO_DIR", filepathJoinTempGeo(t))

	var calls atomic.Int32
	doneCh := make(chan struct{}, 2)

	web.Enable()
	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(Options{
			ListenAddr:    "127.0.0.1:0",
			Config:        trectacore.DefaultConfig(),
			ShutdownToken: "secret-shutdown-token",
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
		t.Fatal(err)
	}
	d.SetShutdownFunc(func() {
		calls.Add(1)
		select {
		case doneCh <- struct{}{}:
		default:
		}
	})

	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatal(err)
	}
	endpoint := "http://" + srv.Addr() + "/api/v1/shutdown"

	// 1. Missing token -> 401.
	resp, err := http.Post(endpoint, "application/json", nil)
	if err != nil {
		t.Fatalf("POST without token: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status without token = %d, want 401", resp.StatusCode)
	}

	// 2. Wrong token -> 401.
	reqBad, _ := http.NewRequest(http.MethodPost, endpoint, nil)
	reqBad.Header.Set("X-Trecta-Token", "wrong-token")
	respBad, err := http.DefaultClient.Do(reqBad)
	if err != nil {
		t.Fatalf("POST with wrong token: %v", err)
	}
	_ = respBad.Body.Close()
	if respBad.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status with wrong token = %d, want 401", respBad.StatusCode)
	}
	if calls.Load() != 0 {
		t.Fatalf("shutdown func must not be called on 401")
	}

	// 3. Valid token -> 200 and triggers shutdown callback.
	reqOK, _ := http.NewRequest(http.MethodPost, endpoint, nil)
	reqOK.Header.Set("X-Trecta-Token", "secret-shutdown-token")
	respOK, err := http.DefaultClient.Do(reqOK)
	if err != nil {
		t.Fatalf("POST with valid token: %v", err)
	}
	_ = respOK.Body.Close()
	if respOK.StatusCode != http.StatusOK {
		t.Fatalf("status with valid token = %d, want 200", respOK.StatusCode)
	}

	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for shutdown callback")
	}

	if !isLoopbackRemoteAddr("127.0.0.1:4567") || !isLoopbackRemoteAddr("[::1]:9999") || isLoopbackRemoteAddr("203.0.113.5:1234") {
		t.Fatal("unexpected isLoopbackRemoteAddr behavior")
	}
}

func filepathJoinTempGeo(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}
