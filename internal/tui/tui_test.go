package tui

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	fgui "github.com/baibeicha/flecta/goatui"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/health"
	"github.com/baibeicha/flecta/web/metrics"
	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/testkit"
	"github.com/baibeicha/goatui/pkg/widgets"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trectacore"
)

type screenWatcher struct {
	mock    *testkit.MockDriver
	harness *testkit.ScreenHarness
	offset  int
}

func newScreenWatcher(w, h int) (*testkit.MockDriver, *screenWatcher) {
	mock := testkit.NewMockDriver(w, h)
	return mock, &screenWatcher{
		mock:    mock,
		harness: testkit.NewScreenHarness(w, h),
	}
}

func (w *screenWatcher) feed() {
	if b := w.mock.OutBytes(); len(b) > w.offset {
		w.harness.Feed(b[w.offset:])
		w.offset = len(b)
	}
}

func (w *screenWatcher) waitText(t *testing.T, errCh <-chan error, substr string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-errCh:
			t.Fatalf("unexpected Run termination: %v", err)
		default:
		}
		w.feed()
		if w.harness.Contains(substr) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	w.feed()
	t.Fatalf("screen did not contain %q within 3s;\nscreen:\n%s", substr, w.harness.String())
}

func TestDirectDashboardTabsTrafficAndOmnibar(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer target.Close()

	cfg := trectacore.DefaultConfig()
	cfg.SSRF.AllowCIDRs = []string{"127.0.0.1/32"}
	cfg.Routes = []trectacore.RouteConfig{
		{
			Match:    trectacore.MatchRule{DomainSuffix: []string{".example.com"}},
			Outbound: "direct",
		},
	}

	mock, w := newScreenWatcher(110, 32)

	web.Enable()
	health.Enable()
	metrics.Enable()
	fgui.Enable(fgui.WithProgramOptions(tea.WithDriver(mock)))
	fgui.EnableInspector()

	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Set("flecta.goatui.title", "trecta"),
		flecta.Set("flecta.goatui.mode", fgui.ModeApp),
		flecta.Value(daemon.Options{
			ListenAddr: "127.0.0.1:0",
			Config:     cfg,
		}),
		flecta.Of(daemon.New),
		flecta.Of(NewDirectDashboard),
	)

	errCh := make(chan error, 1)
	go func() {
		errCh <- fgui.Run(app)
	}()

	// Wait for tabs and initial status to render.
	w.waitText(t, errCh, "Traffic")
	w.waitText(t, errCh, "Routes & Pools")
	w.waitText(t, errCh, "Inspector")
	w.waitText(t, errCh, "Status: ONLINE")

	// Send a proxied request through the daemon and verify it appears via fgui.Bridge.
	d, err := app.Container().Resolve[*daemon.Daemon]()
	if err != nil {
		t.Fatalf("Resolve Daemon: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for d.Addr() == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	proxyURL, _ := url.Parse("http://profile~dev@" + d.Addr())
	cli := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	resp, err := cli.Get(target.URL)
	if err != nil {
		t.Fatalf("proxied GET failed: %v", err)
	}
	_ = resp.Body.Close()

	u, _ := url.Parse(target.URL)
	w.waitText(t, errCh, u.Host)

	// Open Omnibar using '/'.
	mock.SendKey(input.KeyRune, '/', 0)
	w.waitText(t, errCh, "Switch to Routes & Pools")
	w.waitText(t, errCh, "Reload Config")

	// Select "Switch to Routes & Pools" (second item) and press Enter.
	mock.SendKey(input.KeyDown, 0, 0)
	mock.SendKey(input.KeyEnter, 0, 0)
	w.waitText(t, errCh, "SSRF:DenyPriv=ON")
	mock.SendKey(input.KeyRune, '2', 0)
	w.waitText(t, errCh, ".example.com")

	// Quit cleanly with Ctrl+Q.
	mock.SendKey(input.KeyRune, 'q', input.ModCtrl)
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("fgui.Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for fgui.Run to exit")
	}
}

func TestRemoteTUIRunAgainstDaemonControlAPI(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	// Start a standalone daemon Control API in background.
	cfg := trectacore.DefaultConfig()
	cfg.SSRF.AllowCIDRs = []string{"127.0.0.1/32"}
	web.Enable()
	srvApp := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Value(daemon.Options{
			ListenAddr: "127.0.0.1:0",
			Config:     cfg,
		}),
		flecta.Of(daemon.New),
	)
	if err := srvApp.Build(context.Background()); err != nil {
		t.Fatalf("srvApp.Build: %v", err)
	}
	defer func() { _ = srvApp.Close(context.Background()) }()

	srv, err := srvApp.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("Resolve web.Server: %v", err)
	}

	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	mock, w := newScreenWatcher(100, 30)
	errCh := make(chan error, 1)
	go func() {
		errCh <- Run(fmt.Sprintf("http://%s", srv.Addr()), fgui.WithProgramOptions(tea.WithDriver(mock)))
	}()

	w.waitText(t, errCh, "Status: ONLINE")
	w.waitText(t, errCh, "Traffic")

	mock.SendKey(input.KeyRune, 'q', input.ModCtrl)
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("remote Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for remote Run to exit")
	}
}

func (w *screenWatcher) waitAbsent(t *testing.T, errCh <-chan error, substr string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-errCh:
			t.Fatalf("unexpected Run termination: %v", err)
		default:
		}
		w.feed()
		if !w.harness.Contains(substr) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	w.feed()
	t.Fatalf("screen still contained %q after 3s;\nscreen:\n%s", substr, w.harness.String())
}

func TestTrafficDetailModalAndResizing(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer target.Close()

	cfg := trectacore.DefaultConfig()
	cfg.SSRF.AllowCIDRs = []string{"127.0.0.1/32"}

	mock, w := newScreenWatcher(120, 36)

	web.Enable()
	health.Enable()
	metrics.Enable()
	fgui.Enable(fgui.WithProgramOptions(tea.WithDriver(mock)))

	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Set("flecta.goatui.title", "trecta"),
		flecta.Set("flecta.goatui.mode", fgui.ModeApp),
		flecta.Value(daemon.Options{
			ListenAddr: "127.0.0.1:0",
			Config:     cfg,
		}),
		flecta.Of(daemon.New),
		flecta.Of(NewDirectDashboard),
	)

	errCh := make(chan error, 1)
	go func() {
		errCh <- fgui.Run(app)
	}()

	w.waitText(t, errCh, "Status: ONLINE")
	w.waitText(t, errCh, "No event selected")
	w.waitText(t, errCh, "Pane: Traffic (28%/54%)")
	w.waitText(t, errCh, "Col:  Proto (w=9)")

	// Cycle focused panel to Status, widen left panel, increase top-left height.
	mock.SendKey(input.KeyRune, 'p', 0)
	w.waitText(t, errCh, "Pane: Status (28%/54%)")
	mock.SendKey(input.KeyRune, ']', 0)
	mock.SendKey(input.KeyRune, '}', 0)
	w.waitText(t, errCh, "Pane: Status (31%/58%)")

	// Select Method column (default width 10) and widen it to 12.
	mock.SendKey(input.KeyRune, '.', 0)
	w.waitText(t, errCh, "Col:  Method (w=10)")
	mock.SendKey(input.KeyRune, '>', 0)
	w.waitText(t, errCh, "Col:  Method (w=12)")

	// Reset layout and column widths with '0'.
	mock.SendKey(input.KeyRune, '0', 0)
	w.waitText(t, errCh, "Pane: Status (28%/54%)")
	w.waitText(t, errCh, "Col:  Proto (w=9)")

	// Test mouse drag on the left-right divider (28% of 120 = x=34).
	mock.SendMouse(34, 10, input.MouseLeft, input.MousePress, 0)
	mock.SendMouse(48, 10, input.MouseLeft, input.MouseDrag, 0)
	mock.SendMouse(48, 10, input.MouseLeft, input.MouseRelease, 0)
	w.waitText(t, errCh, "Pane: Status (40%/54%)")

	// Send a proxied request and open detailModal with Enter.
	d, err := app.Container().Resolve[*daemon.Daemon]()
	if err != nil {
		t.Fatalf("Resolve Daemon: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for d.Addr() == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	proxyURL, _ := url.Parse("http://profile~dev@" + d.Addr())
	cli := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	resp, err := cli.Get(target.URL)
	if err != nil {
		t.Fatalf("proxied GET failed: %v", err)
	}
	_ = resp.Body.Close()

	u, _ := url.Parse(target.URL)
	w.waitText(t, errCh, u.Host)

	mock.SendKey(input.KeyEnter, 0, 0)
	w.waitText(t, errCh, "Traffic Event Details")
	w.waitText(t, errCh, u.Host)
	w.waitText(t, errCh, "direct")
	w.waitText(t, errCh, "dev")

	// Close detailModal with Esc.
	mock.SendKey(input.KeyEsc, 0, 0)
	w.waitAbsent(t, errCh, "Traffic Event Details")

	mock.SendKey(input.KeyRune, 'q', input.ModCtrl)
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("fgui.Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for fgui.Run to exit")
	}
}

func TestRoutesScreenResizeAndDetailModal(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	cfg := trectacore.DefaultConfig()
	cfg.Routes = []trectacore.RouteConfig{
		{
			Match:    trectacore.MatchRule{DomainSuffix: []string{".example.org"}},
			Outbound: "direct",
		},
	}

	mock, w := newScreenWatcher(110, 32)
	web.Enable()
	fgui.Enable(fgui.WithProgramOptions(tea.WithDriver(mock)))

	app := flecta.New(
		flecta.Set("flecta.http.addr", "127.0.0.1:0"),
		flecta.Set("flecta.goatui.title", "trecta"),
		flecta.Set("flecta.goatui.mode", fgui.ModeApp),
		flecta.Value(daemon.Options{
			ListenAddr: "127.0.0.1:0",
			Config:     cfg,
		}),
		flecta.Of(daemon.New),
		flecta.Of(NewDirectDashboard),
	)

	errCh := make(chan error, 1)
	go func() {
		errCh <- fgui.Run(app)
	}()

	w.waitText(t, errCh, "Status: ONLINE")

	// Switch to Routes & Pools via Omnibar.
	mock.SendKey(input.KeyRune, '/', 0)
	w.waitText(t, errCh, "Switch to Routes & Pools")
	mock.SendKey(input.KeyDown, 0, 0)
	mock.SendKey(input.KeyEnter, 0, 0)
	w.waitText(t, errCh, "Proxy Groups")

	// Switch to [2] Rules by clicking [2] Rules pill (X=18, Y=2) and open Routing Rule Details modal with Enter.
	mock.SendMouse(18, 2, input.MouseLeft, input.MousePress, 0)
	w.waitText(t, errCh, ".example.org")
	mock.SendKey(input.KeyEnter, 0, 0)
	w.waitText(t, errCh, "Rule #:")
	w.waitText(t, errCh, ".example.org")
	mock.SendKey(input.KeyEsc, 0, 0)
	w.waitAbsent(t, errCh, "Rule #:")

	// Switch to [1] Proxies by clicking [1] Proxies pill (X=4, Y=2) and open Outbound Details modal.
	mock.SendMouse(4, 2, input.MouseLeft, input.MousePress, 0)
	w.waitText(t, errCh, "Proxy Groups")
	mock.SendKey(input.KeyEnter, 0, 0)
	w.waitText(t, errCh, "Name:")
	w.waitText(t, errCh, "direct (default)")
	mock.SendKey(input.KeyEsc, 0, 0)
	w.waitAbsent(t, errCh, "Name:")

	// Switch back to [2] Rules (X=18, Y=2), press 'e' to edit, switch outbound to "block" and apply.
	mock.SendMouse(18, 2, input.MouseLeft, input.MousePress, 0)
	w.waitText(t, errCh, ".example.org")
	mock.SendKey(input.KeyRune, 'e', 0)
	w.waitText(t, errCh, "Edit Routing Rule")
	mock.SendKey(input.KeyRight, 0, 0) // direct -> block
	mock.SendKey(input.KeyEnter, 0, 0) // Apply & Reload
	w.waitAbsent(t, errCh, "Edit Routing Rule")

	d, err := app.Container().Resolve[*daemon.Daemon]()
	if err != nil {
		t.Fatalf("Resolve daemon: %v", err)
	}
	routes := d.RoutesInfo().Routes
	if len(routes) != 1 || routes[0].Outbound != "block" {
		t.Fatalf("expected live updated route outbound 'block', got %+v", routes)
	}

	// Test mouse dragging on Outbounds table column divider (header row).
	// Outbounds header is at Y=9 in 110x32 (SSRF=5 rows starting Y=2 -> Outbounds box Y=7 -> header Y=8, sep Y=9).
	// Wait: let's test resizableTable directly for exact deterministic pixel mouse drag too!
	mock.SendKey(input.KeyRune, 'q', input.ModCtrl)
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("fgui.Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for fgui.Run to exit")
	}
}

func TestResizableTableMouseColumnDrag(t *testing.T) {
	cols := []widgets.TableColumn{
		{Title: "Proto", Width: 9},
		{Title: "Method", Width: 10},
		{Title: "Target", Flex: 1, MinWidth: 10},
	}
	rt := newResizableTable(cols)
	area := buffer.NewRect(10, 3, 60, 12)
	colX, colW := rt.table.ComputeColumnLayout(area.Width)
	divX := area.X + colX[0] + colW[0]
	beforeW := colW[0]

	// Click on the header separator line (Y = area.Y + 1) and drag +4 columns right.
	handled, _ := rt.HandleMouse(tea.MouseMsg{Mouse: input.Mouse{
		X:      divX,
		Y:      area.Y + 1,
		Button: input.MouseLeft,
		Action: input.MousePress,
	}}, area)
	if !handled || !rt.IsDraggingCol() {
		t.Fatalf("expected mouse press on header separator divX=%d to start col drag", divX)
	}
	rt.HandleMouse(tea.MouseMsg{Mouse: input.Mouse{
		X:      divX + 4,
		Y:      area.Y + 1,
		Button: input.MouseLeft,
		Action: input.MouseDrag,
	}}, area)
	rt.HandleMouse(tea.MouseMsg{Mouse: input.Mouse{
		X:      divX + 4,
		Y:      area.Y + 1,
		Button: input.MouseLeft,
		Action: input.MouseRelease,
	}}, area)

	_, afterColW := rt.table.ComputeColumnLayout(area.Width)
	if afterColW[0] != beforeW+4 {
		t.Fatalf("expected col 0 width %d after drag, got %d", beforeW+4, afterColW[0])
	}

	// Also verify dragging on a body row exact separator X works.
	colX2, colW2 := rt.table.ComputeColumnLayout(area.Width)
	div1X := area.X + colX2[1] + colW2[1]
	beforeMethodW := colW2[1]
	handled, _ = rt.HandleMouse(tea.MouseMsg{Mouse: input.Mouse{
		X:      div1X,
		Y:      area.Y + 5,
		Button: input.MouseLeft,
		Action: input.MousePress,
	}}, area)
	if !handled || !rt.IsDraggingCol() {
		t.Fatalf("expected mouse press on body separator divX=%d to start col drag", div1X)
	}
	rt.HandleMouse(tea.MouseMsg{Mouse: input.Mouse{
		X:      div1X + 3,
		Y:      area.Y + 5,
		Button: input.MouseLeft,
		Action: input.MouseDrag,
	}}, area)
	rt.HandleMouse(tea.MouseMsg{Mouse: input.Mouse{
		X:      div1X + 3,
		Y:      area.Y + 5,
		Button: input.MouseLeft,
		Action: input.MouseRelease,
	}}, area)
	_, afterColW2 := rt.table.ComputeColumnLayout(area.Width)
	if afterColW2[1] != beforeMethodW+3 {
		t.Fatalf("expected col 1 width %d after body drag, got %d", beforeMethodW+3, afterColW2[1])
	}
}
