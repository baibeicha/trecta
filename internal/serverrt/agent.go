package serverrt

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/baibeicha/trectacore"
)

const (
	defaultPanelStateDir          = "/var/lib/trecta"
	defaultPanelHeartbeatInterval = 10 * time.Second
	panelStateFileName            = "panel-agent.json"
)

// PanelEndpoint describes a single proxy listener endpoint reported to the panel.
type PanelEndpoint struct {
	Protocol   string `json:"protocol"`
	Port       int    `json:"port"`
	SNI        string `json:"sni,omitempty"`
	PublicKey  string `json:"public_key,omitempty"`
	ShortID    string `json:"short_id,omitempty"`
	Method     string `json:"method,omitempty"`
	ServerPSK  string `json:"server_psk,omitempty"`
	ServerName string `json:"server_name,omitempty"`
	Flow       string `json:"flow,omitempty"`
	TLS        bool   `json:"tls,omitempty"`
}

type panelAgentState struct {
	NodeID     string `json:"node_id"`
	AgentToken string `json:"agent_token"`
}

type panelRegisterRequest struct {
	Name       string          `json:"name,omitempty"`
	Region     string          `json:"region,omitempty"`
	PublicHost string          `json:"public_host,omitempty"`
	Endpoints  []PanelEndpoint `json:"endpoints"`
}

type panelHeartbeatRequest struct {
	ActiveConns int64                                     `json:"active_conns"`
	Endpoints   []PanelEndpoint                           `json:"endpoints"`
	UsersStats  map[string]trectacore.SubjectTrafficStats `json:"users_stats"`
}

// PanelAgent manages pull-mode node self-registration and periodic heartbeats
// against a Trecta control panel.
type PanelAgent struct {
	runner            *Runner
	panelURL          string
	enrollToken       string
	stateDir          string
	nodeName          string
	nodeRegion        string
	nodePublicHost    string
	heartbeatInterval time.Duration
	client            *http.Client
	log               *slog.Logger

	mu     sync.Mutex
	state  panelAgentState
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewPanelAgent constructs a PanelAgent for r using the panel options in opts.
func NewPanelAgent(opts Options, r *Runner) (*PanelAgent, error) {
	if r == nil {
		return nil, errors.New("serverrt: nil runner for panel agent")
	}
	panelURL := strings.TrimRight(strings.TrimSpace(opts.PanelURL), "/")
	if panelURL == "" {
		return nil, errors.New("serverrt: empty panel URL")
	}
	stateDir := strings.TrimSpace(opts.PanelStateDir)
	if stateDir == "" {
		stateDir = defaultPanelStateDir
	}
	interval := opts.PanelHeartbeatInterval
	if interval <= 0 {
		interval = defaultPanelHeartbeatInterval
	}
	nodeName := strings.TrimSpace(opts.NodeName)
	if nodeName == "" {
		if host, err := os.Hostname(); err == nil {
			nodeName = strings.TrimSpace(host)
		}
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	if opts.PanelInsecure {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // explicitly requested via --panel-insecure
	}

	log := opts.Logger
	if r.log != nil {
		log = r.log
	}
	if log == nil {
		log = slog.Default()
	}

	return &PanelAgent{
		runner:            r,
		panelURL:          panelURL,
		enrollToken:       strings.TrimSpace(opts.PanelEnrollToken),
		stateDir:          stateDir,
		nodeName:          nodeName,
		nodeRegion:        strings.TrimSpace(opts.NodeRegion),
		nodePublicHost:    strings.TrimSpace(opts.NodePublicHost),
		heartbeatInterval: interval,
		client: &http.Client{
			Timeout:   15 * time.Second,
			Transport: transport,
		},
		log: log,
	}, nil
}

// Init loads persisted node credentials or self-registers with the panel, then
// starts the background heartbeat loop.
func (a *PanelAgent) Init(ctx context.Context) error {
	loaded, err := a.loadState()
	if err != nil {
		return err
	}
	if !loaded {
		if a.enrollToken == "" {
			return errors.New("serverrt: panel-agent.json not found and --panel-enroll-token is empty")
		}
		if err := a.register(ctx); err != nil {
			return err
		}
	} else {
		a.mu.Lock()
		nodeID := a.state.NodeID
		a.mu.Unlock()
		a.log.Info("loaded persisted panel agent credentials", "node_id", nodeID, "state_dir", a.stateDir)
	}

	hbCtx, cancel := context.WithCancel(context.Background())
	a.mu.Lock()
	a.cancel = cancel
	a.mu.Unlock()

	a.wg.Add(1)
	go a.heartbeatLoop(hbCtx)
	return nil
}

// Close stops the background heartbeat loop and waits for it to exit.
func (a *PanelAgent) Close(ctx context.Context) error {
	a.mu.Lock()
	cancel := a.cancel
	a.cancel = nil
	a.mu.Unlock()

	if cancel != nil {
		cancel()
	}

	done := make(chan struct{})
	go func() {
		a.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *PanelAgent) stateFilePath() string {
	return filepath.Join(a.stateDir, panelStateFileName)
}

func (a *PanelAgent) loadState() (bool, error) {
	data, err := os.ReadFile(a.stateFilePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("serverrt: read panel state: %w", err)
	}
	var st panelAgentState
	if err := json.Unmarshal(data, &st); err != nil {
		return false, fmt.Errorf("serverrt: decode panel state: %w", err)
	}
	if strings.TrimSpace(st.NodeID) == "" || strings.TrimSpace(st.AgentToken) == "" {
		return false, nil
	}
	a.mu.Lock()
	a.state = st
	a.mu.Unlock()
	return true, nil
}

func (a *PanelAgent) saveState(st panelAgentState) error {
	if err := os.MkdirAll(a.stateDir, 0o700); err != nil {
		return fmt.Errorf("serverrt: create panel state dir: %w", err)
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("serverrt: encode panel state: %w", err)
	}
	data = append(data, '\n')

	tmpFile, err := os.CreateTemp(a.stateDir, "panel-agent-*.tmp")
	if err != nil {
		return fmt.Errorf("serverrt: create temp panel state: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("serverrt: chmod temp panel state: %w", err)
	}
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("serverrt: write temp panel state: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("serverrt: close temp panel state: %w", err)
	}
	if err := os.Rename(tmpPath, a.stateFilePath()); err != nil {
		return fmt.Errorf("serverrt: persist panel state: %w", err)
	}
	cleanup = false
	return nil
}

func (a *PanelAgent) register(ctx context.Context) error {
	payload := panelRegisterRequest{
		Name:       a.nodeName,
		Region:     a.nodeRegion,
		PublicHost: a.nodePublicHost,
		Endpoints:  a.extractEndpoints(),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("serverrt: marshal register payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.panelURL+"/api/v1/nodes/register", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("serverrt: build register request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.enrollToken)
	req.Header.Set("X-Enroll-Token", a.enrollToken)

	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("serverrt: register with panel: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("serverrt: read register response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("serverrt: panel register failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var st panelAgentState
	if err := json.Unmarshal(respBytes, &st); err != nil {
		return fmt.Errorf("serverrt: decode register response: %w", err)
	}
	if strings.TrimSpace(st.NodeID) == "" || strings.TrimSpace(st.AgentToken) == "" {
		return errors.New("serverrt: panel register response missing node_id or agent_token")
	}

	if err := a.saveState(st); err != nil {
		return err
	}
	a.mu.Lock()
	a.state = st
	a.mu.Unlock()

	a.log.Info("registered node with panel", "node_id", st.NodeID, "endpoints", len(payload.Endpoints))
	return nil
}

func (a *PanelAgent) heartbeatLoop(ctx context.Context) {
	defer a.wg.Done()

	if err := a.heartbeatOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
		a.log.Warn("panel heartbeat failed", "err", err)
	}

	ticker := time.NewTicker(a.heartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := a.heartbeatOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
				a.log.Warn("panel heartbeat failed", "err", err)
			}
		}
	}
}

func (a *PanelAgent) heartbeatOnce(ctx context.Context) error {
	a.mu.Lock()
	st := a.state
	a.mu.Unlock()

	if st.NodeID == "" || st.AgentToken == "" {
		return errors.New("panel agent missing node credentials")
	}

	snap := a.runner.engine.Snapshot()
	payload := panelHeartbeatRequest{
		ActiveConns: snap.ActiveConns,
		Endpoints:   a.extractEndpoints(),
		UsersStats:  a.runner.engine.SubjectStats(),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal heartbeat: %w", err)
	}

	endpoint := fmt.Sprintf("%s/api/v1/nodes/%s/heartbeat", a.panelURL, st.NodeID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build heartbeat request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Node-Token", st.AgentToken)

	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("send heartbeat: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("read heartbeat response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("heartbeat returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	if len(bytes.TrimSpace(respBytes)) == 0 {
		return nil
	}

	var syncReq SyncUsersRequest
	if err := json.Unmarshal(respBytes, &syncReq); err != nil {
		return fmt.Errorf("decode heartbeat response: %w", err)
	}
	if _, _, _, err := a.runner.ApplySyncedUsers(syncReq.Users, syncReq.RevokeIDs); err != nil {
		return fmt.Errorf("apply synced users: %w", err)
	}
	return nil
}

func (a *PanelAgent) extractEndpoints() []PanelEndpoint {
	addrs := a.runner.Addrs()

	a.runner.mu.Lock()
	var listeners []trectacore.ListenerConfig
	if a.runner.cfg != nil && len(a.runner.cfg.Listeners) > 0 {
		listeners = make([]trectacore.ListenerConfig, len(a.runner.cfg.Listeners))
		copy(listeners, a.runner.cfg.Listeners)
	}
	a.runner.mu.Unlock()

	if len(listeners) == 0 {
		endpoints := make([]PanelEndpoint, 0, len(addrs))
		for _, addr := range addrs {
			endpoints = append(endpoints, PanelEndpoint{
				Protocol: "mixed",
				Port:     parsePortFromAddr(addr),
			})
		}
		return endpoints
	}

	endpoints := make([]PanelEndpoint, 0, len(listeners))
	for i, lcfg := range listeners {
		addr := lcfg.Listen
		if i < len(addrs) && addrs[i] != "" {
			addr = addrs[i]
		}
		normType := normalizeProtocolType(lcfg.Type)
		if strings.EqualFold(strings.TrimSpace(lcfg.Type), "http") && lcfg.TLS != nil && lcfg.TLS.Enabled {
			normType = "https-proxy"
		}

		ep := PanelEndpoint{
			Protocol: normType,
			Port:     parsePortFromAddr(addr),
		}
		if lcfg.TLS != nil && lcfg.TLS.Enabled {
			ep.TLS = true
			if sn := strings.TrimSpace(lcfg.TLS.ServerName); sn != "" {
				ep.ServerName = sn
				ep.SNI = sn
			}
		}

		switch normType {
		case "vless-reality":
			if lcfg.Reality != nil {
				ep.PublicKey = lcfg.Reality.PublicKey
				if len(lcfg.Reality.ShortIDs) > 0 {
					ep.ShortID = lcfg.Reality.ShortIDs[0]
				}
				if len(lcfg.Reality.ServerNames) > 0 {
					ep.SNI = lcfg.Reality.ServerNames[0]
					if ep.ServerName == "" {
						ep.ServerName = lcfg.Reality.ServerNames[0]
					}
				}
				ep.Flow = "xtls-rprx-vision"
			}
		case "ss2022":
			ep.Method = lcfg.Method
			ep.ServerPSK = lcfg.PreSharedKey
		}

		endpoints = append(endpoints, ep)
	}
	return endpoints
}

func parsePortFromAddr(addr string) int {
	_, portStr, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return 0
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 {
		return 0
	}
	return port
}
