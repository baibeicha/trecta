package tui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/baibeicha/flecta/events"
	fgui "github.com/baibeicha/flecta/goatui"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trecta/internal/share"
	"github.com/baibeicha/trecta/internal/sub"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/pipeline"
	"github.com/baibeicha/trectacore/process"
	"github.com/baibeicha/trectacore/router"
)

// DataSource abstracts telemetry, routes, and reload operations for the TUI
// across in-process (`trecta start`) and remote (`trecta tui`) modes.
type DataSource interface {
	Label() string
	Start(ctx context.Context, sender fgui.Sender) error
	Stop()
	Refresh(ctx context.Context, sender fgui.Sender)
	Reload(ctx context.Context) error
	UpdateRoutes(ctx context.Context, patch daemon.RoutesSnapshot) error
	SaveRoutes(ctx context.Context) (string, error)
	SetSysProxy(ctx context.Context, enable bool) (bool, error)
	UpdateSettings(ctx context.Context, patch daemon.SettingsSnapshot) error
	SaveSettings(ctx context.Context) (string, error)
	InstallCA(ctx context.Context) (string, error)
	Share(ctx context.Context, host string) (share.Bundle, error)
	ProbeNow(ctx context.Context, outbound string) (daemon.ProbeOverview, error)
	BenchmarkOutbounds(ctx context.Context) ([]trectacore.ProbeResult, error)
	UpdateSubscriptions(ctx context.Context, name string) ([]sub.Status, error)
	SetSubscriptions(ctx context.Context, subs []trectacore.SubscriptionConfig, updateNow bool) ([]sub.Status, error)
	SetMode(ctx context.Context, mode string) error
	ExplainRoute(ctx context.Context, in router.Input) (trectacore.RouteExplanation, error)
	SelectGroupMember(ctx context.Context, group, member string) error
	BenchmarkGroup(ctx context.Context, group string) (trectacore.GroupBenchmarkResult, error)
	CheckLeaks(ctx context.Context) (trectacore.LeakCheckResult, error)
	ListProcesses(ctx context.Context) ([]process.Info, error)
	SaveDiagram(ctx context.Context, layout map[string]config.DiagramNodePos) error
}

// DirectSource reads telemetry directly from an in-process *daemon.Daemon and
// bridges pipeline.TrafficEvent messages from *events.Bus via fgui.Bridge.
type DirectSource struct {
	daemon      *daemon.Daemon
	bus         *events.Bus
	adminAddrFn func() string

	mu     sync.Mutex
	sub    *events.Subscription
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewDirectSource constructs an in-process DataSource.
func NewDirectSource(d *daemon.Daemon, bus *events.Bus, adminAddrFn ...func() string) *DirectSource {
	var fn func() string
	if len(adminAddrFn) > 0 {
		fn = adminAddrFn[0]
	}
	return &DirectSource{daemon: d, bus: bus, adminAddrFn: fn}
}

func (s *DirectSource) Label() string { return "in-process" }

func (s *DirectSource) Start(ctx context.Context, sender fgui.Sender) error {
	if s.bus != nil && sender != nil {
		sub, err := fgui.Bridge[pipeline.TrafficEvent](s.bus, sender, func(ev pipeline.TrafficEvent) tea.Msg {
			return trafficEventMsg{ev: ev}
		})
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.sub = sub
		s.mu.Unlock()
	}

	s.Refresh(ctx, sender)

	runCtx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		var (
			havePrev     bool
			lastSnap     trectacore.StatsSnapshot
			lastVer      uint64
			lastProbeVer uint64
		)
		if s.daemon != nil {
			lastSnap = s.daemon.Snapshot()
			lastVer = s.daemon.ConfigVersion()
			lastProbeVer = s.daemon.ProbeVersion()
			havePrev = true
		}
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				if sender == nil || s.daemon == nil {
					continue
				}
				snap := s.daemon.Snapshot()
				ver := s.daemon.ConfigVersion()
				pVer := s.daemon.ProbeVersion()
				if !havePrev || !statsSnapshotsEqual(snap, lastSnap) {
					sender.Send(statusMsg{snap: snap})
					lastSnap = snap
				}
				if !havePrev || ver != lastVer {
					sender.Send(routesMsg{routes: s.daemon.RoutesInfo()})
					sender.Send(settingsMsg{settings: s.daemon.SettingsInfo()})
					lastVer = ver
				}
				if !havePrev || pVer != lastProbeVer {
					sender.Send(probeMsg{probe: s.daemon.ProbeInfo()})
					if pVer != lastProbeVer {
						sender.Send(routesMsg{routes: s.daemon.RoutesInfo()})
						sender.Send(settingsMsg{settings: s.daemon.SettingsInfo()})
					}
					lastProbeVer = pVer
				}
				havePrev = true
			}
		}
	}()
	return nil
}

func (s *DirectSource) Stop() {
	s.mu.Lock()
	sub := s.sub
	cancel := s.cancel
	s.sub = nil
	s.cancel = nil
	s.mu.Unlock()

	if sub != nil {
		_ = sub.Close()
	}
	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
}

func (s *DirectSource) Refresh(_ context.Context, sender fgui.Sender) {
	if sender == nil || s.daemon == nil {
		return
	}
	sender.Send(statusMsg{snap: s.daemon.Snapshot()})
	sender.Send(routesMsg{routes: s.daemon.RoutesInfo()})
	sender.Send(settingsMsg{settings: s.daemon.SettingsInfo()})
	sender.Send(probeMsg{probe: s.daemon.ProbeInfo()})
	if eng := s.daemon.Engine(); eng != nil {
		sender.Send(trafficSnapshotMsg{events: eng.RecentEvents(200)})
	}
}

func (s *DirectSource) Reload(_ context.Context) error {
	if s.daemon == nil {
		return fmt.Errorf("no active daemon")
	}
	return s.daemon.ReloadFromFile()
}

func (s *DirectSource) UpdateRoutes(_ context.Context, patch daemon.RoutesSnapshot) error {
	if s.daemon == nil {
		return fmt.Errorf("no active daemon")
	}
	return s.daemon.ApplyRoutesUpdate(patch)
}

func (s *DirectSource) SaveRoutes(_ context.Context) (string, error) {
	if s.daemon == nil {
		return "", fmt.Errorf("no active daemon")
	}
	return s.daemon.SaveRoutesOverride()
}

func (s *DirectSource) SetSysProxy(_ context.Context, enable bool) (bool, error) {
	if s.daemon == nil {
		return false, fmt.Errorf("no active daemon")
	}
	return s.daemon.ToggleSysProxy(enable)
}

func (s *DirectSource) UpdateSettings(_ context.Context, patch daemon.SettingsSnapshot) error {
	if s.daemon == nil {
		return fmt.Errorf("no active daemon")
	}
	return s.daemon.ApplySettingsUpdate(patch)
}

func (s *DirectSource) SaveSettings(_ context.Context) (string, error) {
	if s.daemon == nil {
		return "", fmt.Errorf("no active daemon")
	}
	return s.daemon.SaveRoutesOverride()
}

func (s *DirectSource) InstallCA(_ context.Context) (string, error) {
	if s.daemon == nil {
		return "", fmt.Errorf("no active daemon")
	}
	return s.daemon.InstallUserCA()
}

func (s *DirectSource) Share(_ context.Context, host string) (share.Bundle, error) {
	if s.daemon == nil {
		return share.Bundle{}, fmt.Errorf("no active daemon")
	}
	adminAddr := ""
	if s.adminAddrFn != nil {
		adminAddr = strings.TrimSpace(s.adminAddrFn())
	}
	if adminAddr == "" {
		adminAddr = "127.0.0.1:9091"
	}
	return share.BuildBundle(s.daemon.Config(), adminAddr, host), nil
}

func (s *DirectSource) ProbeNow(ctx context.Context, outbound string) (daemon.ProbeOverview, error) {
	if s.daemon == nil {
		return daemon.ProbeOverview{}, fmt.Errorf("no active daemon")
	}
	s.daemon.ProbeNow(ctx, outbound)
	return s.daemon.ProbeInfo(), nil
}

func (s *DirectSource) BenchmarkOutbounds(ctx context.Context) ([]trectacore.ProbeResult, error) {
	if s.daemon == nil {
		return nil, fmt.Errorf("no active daemon")
	}
	return s.daemon.BenchmarkAll(ctx), nil
}

func (s *DirectSource) UpdateSubscriptions(ctx context.Context, name string) ([]sub.Status, error) {
	if s.daemon == nil {
		return nil, fmt.Errorf("no active daemon")
	}
	return s.daemon.UpdateSubscriptions(ctx, name)
}

func (s *DirectSource) SetSubscriptions(ctx context.Context, subs []trectacore.SubscriptionConfig, updateNow bool) ([]sub.Status, error) {
	if s.daemon == nil {
		return nil, fmt.Errorf("no active daemon")
	}
	return s.daemon.SetSubscriptions(ctx, subs, updateNow)
}

func (s *DirectSource) SetMode(_ context.Context, mode string) error {
	if s.daemon == nil {
		return fmt.Errorf("no active daemon")
	}
	return s.daemon.SetMode(mode)
}

func (s *DirectSource) ExplainRoute(_ context.Context, in router.Input) (trectacore.RouteExplanation, error) {
	if s.daemon == nil {
		return trectacore.RouteExplanation{}, fmt.Errorf("no active daemon")
	}
	return s.daemon.ExplainRoute(in), nil
}

func (s *DirectSource) SelectGroupMember(_ context.Context, group, member string) error {
	if s.daemon == nil {
		return fmt.Errorf("no active daemon")
	}
	return s.daemon.SetGroupSelected(group, member)
}

func (s *DirectSource) BenchmarkGroup(ctx context.Context, group string) (trectacore.GroupBenchmarkResult, error) {
	if s.daemon == nil {
		return trectacore.GroupBenchmarkResult{}, fmt.Errorf("no active daemon")
	}
	return s.daemon.BenchmarkGroup(ctx, group)
}

func (s *DirectSource) CheckLeaks(ctx context.Context) (trectacore.LeakCheckResult, error) {
	if s.daemon == nil {
		return trectacore.LeakCheckResult{}, fmt.Errorf("no active daemon")
	}
	return s.daemon.CheckLeaks(ctx, "")
}

func (s *DirectSource) ListProcesses(_ context.Context) ([]process.Info, error) {
	return process.ListRunning()
}

func (s *DirectSource) SaveDiagram(_ context.Context, layout map[string]config.DiagramNodePos) error {
	if s.daemon == nil {
		return fmt.Errorf("no active daemon")
	}
	return s.daemon.SetDiagramLayout(layout)
}

// RemoteSource connects to a running trecta Control API over HTTP + SSE.
type RemoteSource struct {
	controlURL string
	client     *http.Client
	streamCli  *http.Client

	mu              sync.Mutex
	cancel          context.CancelFunc
	wg              sync.WaitGroup
	haveStatus      bool
	lastStatus      trectacore.StatsSnapshot
	lastStatusErr   string
	lastRoutesRaw   []byte
	lastSettingsRaw []byte
	lastProbeRaw    []byte
}

// NewRemoteSource constructs a remote Control API DataSource.
func NewRemoteSource(controlURL string) *RemoteSource {
	if controlURL == "" {
		controlURL = "http://127.0.0.1:9091"
	}
	tr := &http.Transport{
		MaxIdleConns:        8,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     30 * time.Second,
	}
	return &RemoteSource{
		controlURL: strings.TrimRight(controlURL, "/"),
		client:     &http.Client{Timeout: 1500 * time.Millisecond, Transport: tr},
		streamCli:  &http.Client{},
	}
}

func (s *RemoteSource) Label() string { return s.controlURL }

func (s *RemoteSource) Start(ctx context.Context, sender fgui.Sender) error {
	runCtx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()

	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		s.Refresh(runCtx, sender)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				s.pollStatusAndRoutes(runCtx, sender)
			}
		}
	}()

	go func() {
		defer s.wg.Done()
		s.streamLoop(runCtx, sender)
	}()

	return nil
}

func (s *RemoteSource) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
}

func (s *RemoteSource) Refresh(ctx context.Context, sender fgui.Sender) {
	if sender == nil {
		return
	}
	s.pollStatusAndRoutes(ctx, sender)

	reqCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	var conns struct {
		Events []pipeline.TrafficEvent `json:"events"`
	}
	if err := s.getJSON(reqCtx, "/api/v1/connections?limit=200", &conns); err == nil {
		sender.Send(trafficSnapshotMsg{events: conns.Events})
	}
}

func (s *RemoteSource) pollStatusAndRoutes(ctx context.Context, sender fgui.Sender) {
	if sender == nil {
		return
	}
	reqCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()

	var snap trectacore.StatsSnapshot
	if err := s.getJSON(reqCtx, "/api/v1/status", &snap); err != nil {
		errMsg := err.Error()
		s.mu.Lock()
		changed := !s.haveStatus || s.lastStatusErr != errMsg
		s.lastStatusErr = errMsg
		s.haveStatus = true
		s.mu.Unlock()
		if changed {
			sender.Send(statusMsg{err: errMsg})
		}
		return
	}
	s.mu.Lock()
	statusChanged := !s.haveStatus || s.lastStatusErr != "" || !statsSnapshotsEqual(snap, s.lastStatus)
	s.lastStatus = snap
	s.lastStatusErr = ""
	s.haveStatus = true
	s.mu.Unlock()
	if statusChanged {
		sender.Send(statusMsg{snap: snap})
	}

	routesRaw, err := s.getBytes(reqCtx, "/api/v1/routes")
	if err != nil {
		sender.Send(routesMsg{err: err.Error()})
		return
	}
	s.mu.Lock()
	routesChanged := !bytes.Equal(routesRaw, s.lastRoutesRaw)
	if routesChanged {
		s.lastRoutesRaw = append(s.lastRoutesRaw[:0], routesRaw...)
	}
	s.mu.Unlock()
	if routesChanged {
		var routes daemon.RoutesSnapshot
		if err := json.Unmarshal(routesRaw, &routes); err == nil {
			sender.Send(routesMsg{routes: routes})
		}
	}

	settingsRaw, err := s.getBytes(reqCtx, "/api/v1/settings")
	if err != nil {
		sender.Send(settingsMsg{err: err.Error()})
		return
	}
	s.mu.Lock()
	settingsChanged := !bytes.Equal(settingsRaw, s.lastSettingsRaw)
	if settingsChanged {
		s.lastSettingsRaw = append(s.lastSettingsRaw[:0], settingsRaw...)
	}
	s.mu.Unlock()
	if settingsChanged {
		var settings daemon.SettingsSnapshot
		if err := json.Unmarshal(settingsRaw, &settings); err == nil {
			sender.Send(settingsMsg{settings: settings})
		}
	}

	probeRaw, err := s.getBytes(reqCtx, "/api/v1/probe")
	if err == nil {
		s.mu.Lock()
		probeChanged := !bytes.Equal(probeRaw, s.lastProbeRaw)
		if probeChanged {
			s.lastProbeRaw = append(s.lastProbeRaw[:0], probeRaw...)
		}
		s.mu.Unlock()
		if probeChanged {
			var probe daemon.ProbeOverview
			if err := json.Unmarshal(probeRaw, &probe); err == nil {
				sender.Send(probeMsg{probe: probe})
			}
		}
	}
}

func (s *RemoteSource) Reload(ctx context.Context) error {
	return s.postJSON(ctx, "/api/v1/reload", nil, nil)
}

func (s *RemoteSource) UpdateRoutes(ctx context.Context, patch daemon.RoutesSnapshot) error {
	return s.postJSON(ctx, "/api/v1/routes", patch, nil)
}

func (s *RemoteSource) SaveRoutes(ctx context.Context) (string, error) {
	var out struct {
		Path string `json:"path"`
	}
	if err := s.postJSON(ctx, "/api/v1/routes/save", nil, &out); err != nil {
		return "", err
	}
	return out.Path, nil
}

func (s *RemoteSource) SetSysProxy(ctx context.Context, enable bool) (bool, error) {
	var out struct {
		Enabled bool `json:"enabled"`
	}
	if err := s.postJSON(ctx, "/api/v1/sysproxy", map[string]bool{"enabled": enable}, &out); err != nil {
		return false, err
	}
	return out.Enabled, nil
}

func (s *RemoteSource) UpdateSettings(ctx context.Context, patch daemon.SettingsSnapshot) error {
	return s.postJSON(ctx, "/api/v1/settings", patch, nil)
}

func (s *RemoteSource) SaveSettings(ctx context.Context) (string, error) {
	var out struct {
		Path string `json:"path"`
	}
	if err := s.postJSON(ctx, "/api/v1/settings/save", nil, &out); err != nil {
		return "", err
	}
	return out.Path, nil
}

func (s *RemoteSource) InstallCA(ctx context.Context) (string, error) {
	var out struct {
		CertPath string `json:"cert_path"`
	}
	if err := s.postJSON(ctx, "/api/v1/ca/install", nil, &out); err != nil {
		return "", err
	}
	return out.CertPath, nil
}

func (s *RemoteSource) Share(ctx context.Context, host string) (share.Bundle, error) {
	var out share.Bundle
	path := "/api/v1/share"
	if strings.TrimSpace(host) != "" {
		path += "?host=" + strings.TrimSpace(host)
	}
	if err := s.getJSON(ctx, path, &out); err != nil {
		return share.Bundle{}, err
	}
	return out, nil
}

func (s *RemoteSource) ProbeNow(ctx context.Context, outbound string) (daemon.ProbeOverview, error) {
	var out daemon.ProbeOverview
	path := "/api/v1/probe"
	if strings.TrimSpace(outbound) != "" {
		path += "?outbound=" + strings.TrimSpace(outbound)
	}
	if err := s.postJSON(ctx, path, nil, &out); err != nil {
		return daemon.ProbeOverview{}, err
	}
	return out, nil
}

func (s *RemoteSource) BenchmarkOutbounds(ctx context.Context) ([]trectacore.ProbeResult, error) {
	var out []trectacore.ProbeResult
	if err := s.postJSON(ctx, "/api/v1/outbounds/test", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *RemoteSource) UpdateSubscriptions(ctx context.Context, name string) ([]sub.Status, error) {
	var out []sub.Status
	path := "/api/v1/subscriptions/update"
	if strings.TrimSpace(name) != "" {
		path += "?name=" + strings.TrimSpace(name)
	}
	if err := s.postJSON(ctx, path, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *RemoteSource) SetSubscriptions(ctx context.Context, subs []trectacore.SubscriptionConfig, updateNow bool) ([]sub.Status, error) {
	var out []sub.Status
	path := "/api/v1/subscriptions"
	if updateNow {
		path += "?update=1"
	}
	if err := s.postJSON(ctx, path, subs, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *RemoteSource) SetMode(ctx context.Context, mode string) error {
	return s.doJSON(ctx, http.MethodPut, "/api/v1/mode", map[string]string{"mode": mode}, nil)
}

func (s *RemoteSource) ExplainRoute(ctx context.Context, in router.Input) (trectacore.RouteExplanation, error) {
	var out trectacore.RouteExplanation
	err := s.postJSON(ctx, "/api/v1/routes/explain", in, &out)
	return out, err
}

func (s *RemoteSource) SelectGroupMember(ctx context.Context, group, member string) error {
	path := "/api/v1/groups/" + url.PathEscape(group) + "/select"
	return s.postJSON(ctx, path, map[string]string{"selected": member}, nil)
}

func (s *RemoteSource) BenchmarkGroup(ctx context.Context, group string) (trectacore.GroupBenchmarkResult, error) {
	var out trectacore.GroupBenchmarkResult
	path := "/api/v1/groups/" + url.PathEscape(group) + "/test"
	err := s.postJSON(ctx, path, nil, &out)
	return out, err
}

func (s *RemoteSource) CheckLeaks(ctx context.Context) (trectacore.LeakCheckResult, error) {
	var out trectacore.LeakCheckResult
	err := s.postJSON(ctx, "/api/v1/probe/leak", map[string]string{}, &out)
	return out, err
}

func (s *RemoteSource) ListProcesses(ctx context.Context) ([]process.Info, error) {
	var out []process.Info
	err := s.getJSON(ctx, "/api/v1/processes", &out)
	return out, err
}

func (s *RemoteSource) SaveDiagram(ctx context.Context, layout map[string]config.DiagramNodePos) error {
	return s.doJSON(ctx, http.MethodPut, "/api/v1/diagram", layout, nil)
}

func (s *RemoteSource) postJSON(ctx context.Context, path string, reqBody any, dst any) error {
	return s.doJSON(ctx, http.MethodPost, path, reqBody, dst)
}

func (s *RemoteSource) doJSON(ctx context.Context, method, path string, reqBody any, dst any) error {
	var body io.Reader
	if reqBody != nil {
		data, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.controlURL+path, body)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}
	if dst != nil {
		return json.NewDecoder(resp.Body).Decode(dst)
	}
	return nil
}

func (s *RemoteSource) streamLoop(ctx context.Context, sender fgui.Sender) {
	for {
		if ctx.Err() != nil {
			return
		}
		_ = s.consumeSSE(ctx, sender)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (s *RemoteSource) consumeSSE(ctx context.Context, sender fgui.Sender) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.controlURL+"/api/v1/stream", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := s.streamCli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var eventName string
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			eventName = ""
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if strings.HasPrefix(line, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if eventName == "" || eventName == "traffic" {
				var ev pipeline.TrafficEvent
				if err := json.Unmarshal([]byte(data), &ev); err == nil && sender != nil {
					sender.Send(trafficEventMsg{ev: ev})
				}
			}
		}
	}
	return scanner.Err()
}

func (s *RemoteSource) getBytes(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.controlURL+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
}

func (s *RemoteSource) getJSON(ctx context.Context, path string, dst any) error {
	raw, err := s.getBytes(ctx, path)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

func statsSnapshotsEqual(a, b trectacore.StatsSnapshot) bool {
	return reflect.DeepEqual(a, b)
}
