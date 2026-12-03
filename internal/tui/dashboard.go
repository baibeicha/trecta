package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/baibeicha/flecta/events"
	fgui "github.com/baibeicha/flecta/goatui"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/goatui"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/window"
	"github.com/baibeicha/trecta/internal/config"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trecta/internal/share"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/process"
	"github.com/baibeicha/trectacore/router"
)

const (
	TabTraffic  = "traffic"
	TabRoutes   = "routes"
	TabSettings = "settings"
	TabShare    = "share"
)

// Dashboard implements fgui.TabProvider and coordinates trecta's Traffic,
// Routes & Pools, Settings, Share, and Omnibar screens inside a flecta/goatui Host.
type Dashboard struct {
	source DataSource
	sender fgui.Sender

	traffic  *trafficScreen
	routes   *routesScreen
	settings *settingsScreen
	share    *shareScreen

	mu          sync.Mutex
	app         *goatui.App
	diagSaveMu  sync.Mutex
	diagSaveSeq uint64
}

// NewDashboard constructs a Dashboard backed by source and sender.
func NewDashboard(source DataSource, sender fgui.Sender) *Dashboard {
	d := &Dashboard{
		source: source,
		sender: sender,
	}
	refresh := func() {
		if d.source != nil && d.sender != nil {
			go d.source.Refresh(context.Background(), d.sender)
		}
	}
	d.traffic = newTrafficScreen(source.Label(), refresh)
	d.routes = newRoutesScreen(refresh, func(patch daemon.RoutesSnapshot) error {
		if d.source == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := d.source.UpdateRoutes(ctx, patch); err != nil {
			d.mu.Lock()
			app := d.app
			d.mu.Unlock()
			if app != nil {
				app.ToastError("Update failed", err.Error())
			}
			return err
		}
		if d.sender != nil {
			go d.source.Refresh(context.Background(), d.sender)
		}
		d.mu.Lock()
		app := d.app
		d.mu.Unlock()
		if app != nil {
			app.ToastSuccess("Routes updated", "Configuration applied live")
		}
		return nil
	})
	d.routes.SetSaveHandler(func() (string, error) {
		if d.source == nil {
			return "", nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		path, err := d.source.SaveRoutes(ctx)
		d.mu.Lock()
		app := d.app
		d.mu.Unlock()
		if err != nil {
			if app != nil {
				app.ToastError("Save failed", err.Error())
			}
			return "", err
		}
		if d.sender != nil {
			go d.source.Refresh(context.Background(), d.sender)
		}
		if app != nil {
			desc := "Saved routes override"
			if path != "" {
				desc = path
			}
			app.ToastSuccess("Routes saved", desc)
		}
		return path, nil
	})
	d.settings = newSettingsScreen(
		refresh,
		d.applySettingsSync,
		func() (string, error) {
			if d.source == nil {
				return "", nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			path, err := d.source.SaveSettings(ctx)
			d.toastResult(err, "Save failed", "Settings saved", path, "Saved override file")
			if err == nil && d.sender != nil {
				go d.source.Refresh(context.Background(), d.sender)
			}
			return path, err
		},
		func() (string, error) {
			if d.source == nil {
				return "", nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			path, err := d.source.InstallCA(ctx)
			d.toastResult(err, "CA install failed", "Root CA installed", path, "User Trusted Root updated")
			return path, err
		},
		func() error {
			if d.source == nil {
				return nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := d.source.Reload(ctx)
			d.toastResult(err, "Reload failed", "Config reloaded", "", "Active routes and settings updated")
			return err
		},
	)
	d.traffic.SetProbeHandler(d.triggerProbeAsync)
	d.traffic.SetPhase3Handlers(d.setModeSync, d.quickAddRouteSync, d.triggerLeakCheckAsync)
	d.routes.SetBenchmarkHandler(d.triggerBenchmarkAsync)
	d.routes.SetPhase3Handlers(d.setModeSync, d.explainRouteSync, d.selectGroupMemberSync, d.benchmarkGroupSync, d.saveDiagramSync, d.openAppPickerModal)
	d.routes.SetRuleGroupHandlers(d.toggleRuleGroupSync, d.activateRuleProfileSync)
	d.settings.SetProbeSubHandlers(d.triggerProbeAsync, d.updateSubscriptionsSync, d.saveSubscriptionsSync)
	d.settings.SetModeHandler(d.setModeSync)
	d.settings.SetAutostartHandler(d.setAutostartSync)
	d.settings.SetSwitchConfigHandler(d.switchConfigSync)
	d.share = newShareScreen(func(host string) (share.Bundle, error) {
		if d.source == nil {
			return share.Bundle{}, nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return d.source.Share(ctx, host)
	})
	return d
}

func (d *Dashboard) setModeSync(mode string) error {
	if d.source == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := d.source.SetMode(ctx, mode)
	d.toastResult(err, "Mode switch failed", "Routing Mode", mode, "Updated")
	if err == nil && d.sender != nil {
		go d.source.Refresh(context.Background(), d.sender)
	}
	return err
}

func (d *Dashboard) toggleRuleGroupSync(name string, enabled bool, outbound string) error {
	if d.source == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := d.source.ToggleRuleGroup(ctx, name, enabled, outbound)
	state := "disabled"
	if enabled {
		state = "enabled"
	}
	detail := state
	if outbound != "" {
		detail = fmt.Sprintf("%s -> %s", state, outbound)
	}
	d.toastResult(err, "Rule group update failed", "Rule Group "+name, detail, "Updated")
	if err == nil && d.sender != nil {
		go d.source.Refresh(context.Background(), d.sender)
	}
	return err
}

func (d *Dashboard) activateRuleProfileSync(profile string) error {
	if d.source == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := d.source.ActivateRuleProfile(ctx, profile)
	d.toastResult(err, "Profile switch failed", "Rule Profile", profile, "Activated")
	if err == nil && d.sender != nil {
		go d.source.Refresh(context.Background(), d.sender)
	}
	return err
}

func (d *Dashboard) setAutostartSync(enable bool) (daemon.SettingsSnapshot, error) {
	if d.source == nil {
		return daemon.SettingsSnapshot{}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	snap, err := d.source.SetAutostart(ctx, enable)
	title := "Autostart disabled"
	detail := "Removed login entry for trecta serve"
	if enable {
		title = "Autostart enabled"
		if snap.AutostartBackend != "" {
			detail = fmt.Sprintf("Registered trecta serve (%s)", snap.AutostartBackend)
		} else {
			detail = "Registered trecta serve on login"
		}
	}
	d.toastResult(err, "Autostart failed", title, detail, "")
	if err == nil && d.sender != nil {
		go d.source.Refresh(context.Background(), d.sender)
	}
	return snap, err
}

func (d *Dashboard) switchConfigSync(path string) (daemon.SettingsSnapshot, error) {
	if d.source == nil {
		return daemon.SettingsSnapshot{}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	snap, err := d.source.SwitchConfig(ctx, path)
	detail := filepath.Base(snap.ConfigPath)
	if detail == "" || detail == "." {
		detail = path
	}
	d.toastResult(err, "Config switch failed", "Config switched", detail, "Active config updated")
	if err == nil && d.sender != nil {
		go d.source.Refresh(context.Background(), d.sender)
	}
	return snap, err
}

func (d *Dashboard) quickAddRouteSync(rule trectacore.RouteConfig) error {
	if d.source == nil || d.routes == nil {
		return nil
	}
	next := cloneSnapshot(d.routes.snapshot)
	next.Routes = append([]trectacore.RouteConfig{rule}, next.Routes...)
	return d.routes.applyPatch(next)
}

func (d *Dashboard) explainRouteSync(in router.Input) (trectacore.RouteExplanation, error) {
	if d.source == nil {
		return trectacore.RouteExplanation{}, fmt.Errorf("no active source")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return d.source.ExplainRoute(ctx, in)
}

func (d *Dashboard) selectGroupMemberSync(group, member string) error {
	if d.source == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := d.source.SelectGroupMember(ctx, group, member)
	d.toastResult(err, "Group select failed", "Group "+group, "Selected "+member, "Updated")
	if err == nil && d.sender != nil {
		go d.source.Refresh(context.Background(), d.sender)
	}
	return err
}

func (d *Dashboard) benchmarkGroupSync(group string) (trectacore.GroupBenchmarkResult, error) {
	if d.source == nil {
		return trectacore.GroupBenchmarkResult{}, fmt.Errorf("no active source")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, err := d.source.BenchmarkGroup(ctx, group)
	if err != nil {
		d.toastResult(err, "Group benchmark failed", "", "", "")
		return res, err
	}
	desc := fmt.Sprintf("%d tested", len(res.Results))
	if res.Leader != "" {
		desc = fmt.Sprintf("Leader: %s (%d tested)", res.Leader, len(res.Results))
	}
	d.toastResult(nil, "", "Group Benchmark ("+group+")", desc, "Updated")
	if d.sender != nil {
		go d.source.Refresh(context.Background(), d.sender)
	}
	return res, nil
}

func (d *Dashboard) saveDiagramSync(layout map[string]config.DiagramNodePos) error {
	if d.source == nil {
		return nil
	}
	cp := cloneDiagramLayoutMap(layout)
	d.diagSaveMu.Lock()
	d.diagSaveSeq++
	seq := d.diagSaveSeq
	d.diagSaveMu.Unlock()

	go func() {
		time.Sleep(150 * time.Millisecond)
		d.diagSaveMu.Lock()
		latest := d.diagSaveSeq == seq
		d.diagSaveMu.Unlock()
		if !latest {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = d.source.SaveDiagram(ctx, cp)
	}()
	return nil
}

func (d *Dashboard) triggerLeakCheckAsync() {
	if d.source == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		res, err := d.source.CheckLeaks(ctx)
		if err != nil {
			d.toastResult(err, "Leak check failed", "", "", "")
			return
		}
		summary := fmt.Sprintf("Direct:%s -> Proxy:%s", emptyDash(res.DirectProbe.ExitIP), emptyDash(res.ProxyProbe.ExitIP))
		if res.PotentialIPLeak {
			d.toastResult(fmt.Errorf("%s (IPv6 direct=%v proxy=%v)", summary, res.IPv6Direct, res.IPv6Proxy), "Leak Detected", "", "", "")
		} else {
			d.toastResult(nil, "", "Leak Check OK", summary, "No IP leak detected")
		}
	}()
}

func (d *Dashboard) openAppPickerModal(selected []string, onPick func([]string)) window.Modal {
	var observed []string
	if d.traffic != nil {
		observed = d.traffic.observedProcesses()
	}
	var running []process.Info
	if d.source != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		running, _ = d.source.ListProcesses(ctx)
	}
	return newAppPickerModal(observed, running, selected, onPick)
}

func (d *Dashboard) triggerProbeAsync() {
	if d.source == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		ov, err := d.source.ProbeNow(ctx, "")
		if err != nil {
			d.toastResult(err, "Probe failed", "", "", "")
			return
		}
		if d.sender != nil {
			d.sender.Send(probeMsg{probe: ov})
		}
		if ov.Current.OK {
			desc := fmt.Sprintf("%s  |  %d ms", emptyDash(ov.Current.ExitIP), ov.Current.LatencyMS)
			if ov.Current.CountryCode != "" {
				desc = ov.Current.CountryCode + "  |  " + desc
			}
			d.toastResult(nil, "", "Probe OK ("+ov.Current.Outbound+")", desc, "Connection verified")
		} else {
			d.toastResult(fmt.Errorf("%s", ov.Current.Error), "Probe failed ("+ov.Current.Outbound+")", "", "", "")
		}
	}()
}

func (d *Dashboard) triggerBenchmarkAsync() {
	if d.source == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		results, err := d.source.BenchmarkOutbounds(ctx)
		if err != nil {
			d.toastResult(err, "Benchmark failed", "", "", "")
			return
		}
		ov, _ := d.source.ProbeNow(ctx, "")
		if d.sender != nil {
			d.sender.Send(probeMsg{probe: ov})
			d.source.Refresh(ctx, d.sender)
		}
		okCount := 0
		for _, r := range results {
			if r.OK {
				okCount++
			}
		}
		d.toastResult(nil, "", "Latency Benchmark", fmt.Sprintf("%d/%d outbounds reachable", okCount, len(results)), "Latency updated")
	}()
}

func (d *Dashboard) updateSubscriptionsSync() error {
	if d.source == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	statuses, err := d.source.UpdateSubscriptions(ctx, "")
	d.toastResult(err, "Subscription update failed", "Subscriptions updated", fmt.Sprintf("%d feeds synced", len(statuses)), "Subscriptions synced")
	if d.sender != nil {
		go d.source.Refresh(context.Background(), d.sender)
	}
	return err
}

func (d *Dashboard) saveSubscriptionsSync(subs []trectacore.SubscriptionConfig) error {
	if d.source == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := d.source.SetSubscriptions(ctx, subs, false)
	d.toastResult(err, "Subscriptions failed", "Subscriptions saved", fmt.Sprintf("%d feeds configured", len(subs)), "Saved")
	if err == nil && d.sender != nil {
		go d.source.Refresh(context.Background(), d.sender)
	}
	return err
}

func (d *Dashboard) applySettingsSync(patch daemon.SettingsSnapshot) error {
	if d.source == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := d.source.UpdateSettings(ctx, patch)
	d.toastResult(err, "Settings update failed", "Settings applied", "", "Modes and engine updated live")
	return err
}

func (d *Dashboard) toastResult(err error, errTitle, okTitle, okDesc, fallbackDesc string) {
	d.mu.Lock()
	app := d.app
	d.mu.Unlock()
	if app == nil {
		return
	}
	if err != nil {
		app.ToastError(errTitle, err.Error())
		return
	}
	if okDesc == "" {
		okDesc = fallbackDesc
	}
	app.ToastSuccess(okTitle, okDesc)
}

// NewDirectDashboard constructs a Dashboard for `trecta start` using the
// in-process *daemon.Daemon, *events.Bus, and optional *web.Server.
func NewDirectDashboard(d *daemon.Daemon, bus *events.Bus, sender fgui.Sender, srv *web.Server) *Dashboard {
	var addrFn func() string
	if srv != nil {
		addrFn = srv.Addr
	}
	return NewDashboard(NewDirectSource(d, bus, addrFn), sender)
}

// RegisterTabs implements fgui.TabProvider.
func (d *Dashboard) RegisterTabs(app *goatui.App) {
	d.mu.Lock()
	d.app = app
	d.mu.Unlock()

	app.AddTabScreen(TabTraffic, "Traffic", d.wrapTab(d.traffic))
	app.AddTabScreen(TabRoutes, "Routes & Pools", d.wrapTab(d.routes))
	app.AddTabScreen(TabSettings, "Settings", d.wrapTab(d.settings))
	app.AddTabScreen(TabShare, "Share", d.wrapTab(d.share))

	app.SetStatus("trecta", d.source.Label())
	app.OnKeyRune('/', func() {
		d.OpenOmnibar()
	})
	app.OnKey(input.KeyF2, func() {
		d.OpenOmnibar()
	})
}

func (d *Dashboard) dispatchDataMsg(msg tea.Msg) bool {
	switch msg.(type) {
	case trafficEventMsg, trafficSnapshotMsg, clearTrafficMsg, routesMsg, settingsMsg, statusMsg, probeMsg:
		if d.traffic != nil {
			updated, _ := d.traffic.Update(msg)
			if ts, ok := updated.(*trafficScreen); ok {
				d.traffic = ts
			}
		}
		if d.routes != nil {
			updated, _ := d.routes.Update(msg)
			if rs, ok := updated.(*routesScreen); ok {
				d.routes = rs
			}
		}
		if d.settings != nil {
			updated, _ := d.settings.Update(msg)
			if ss, ok := updated.(*settingsScreen); ok {
				d.settings = ss
			}
		}
		if d.share != nil {
			updated, _ := d.share.Update(msg)
			if sh, ok := updated.(*shareScreen); ok {
				d.share = sh
			}
		}
		return true
	default:
		return false
	}
}

type tabRouterScreen struct {
	window.BaseScreen
	inner    window.Screen
	dispatch func(tea.Msg) bool
}

func (d *Dashboard) wrapTab(inner window.Screen) window.Screen {
	return &tabRouterScreen{
		inner:    inner,
		dispatch: d.dispatchDataMsg,
	}
}

func (w *tabRouterScreen) Init() tea.Cmd {
	if w.inner != nil {
		return w.inner.Init()
	}
	return nil
}

func (w *tabRouterScreen) Update(msg tea.Msg) (window.Screen, tea.Cmd) {
	if w.dispatch != nil && w.dispatch(msg) {
		return w, nil
	}
	if w.inner != nil {
		var cmd tea.Cmd
		w.inner, cmd = w.inner.Update(msg)
		return w, cmd
	}
	return w, nil
}

func (w *tabRouterScreen) View(f *tea.Frame) {
	if w.inner != nil {
		w.inner.View(f)
	}
}

func (w *tabRouterScreen) ConsumesKey(k input.Key) bool {
	if kc, ok := w.inner.(interface{ ConsumesKey(input.Key) bool }); ok {
		return kc.ConsumesKey(k)
	}
	return false
}

// Init implements flecta lifecycle initialization by starting the DataSource.
func (d *Dashboard) Init(ctx context.Context) error {
	if d.source == nil {
		return nil
	}
	return d.source.Start(ctx, d.sender)
}

// Shutdown implements flecta lifecycle shutdown by stopping the DataSource.
func (d *Dashboard) Shutdown(context.Context) error {
	if d.source != nil {
		d.source.Stop()
	}
	return nil
}

// ClearTraffic clears the buffered traffic events in the Traffic tab.
func (d *Dashboard) ClearTraffic() {
	if d.sender != nil {
		d.sender.Send(clearTrafficMsg{})
	}
}

// OpenOmnibar opens the global command palette modal.
func (d *Dashboard) OpenOmnibar() {
	d.mu.Lock()
	app := d.app
	d.mu.Unlock()
	if app == nil {
		return
	}

	toggleSysEnable := true
	sysTitle := "Enable Windows System Proxy"
	if d.routes != nil && d.routes.snapshot.SysProxy {
		toggleSysEnable = false
		sysTitle = "Disable Windows System Proxy"
	}

	tunTitle := "Enable TUN Virtual Interface (Wintun)"
	mitmTitle := "Enable MITM TLS Inspection"
	if d.settings != nil && d.settings.hasSnap {
		if d.settings.snapshot.TUN.Enabled {
			tunTitle = "Disable TUN Virtual Interface (Wintun)"
		}
		if d.settings.snapshot.MITM.Enabled {
			mitmTitle = "Disable MITM TLS Inspection"
		}
	}

	items := []window.OmniItem{
		{
			Title:       "Switch to Traffic",
			Description: "Show live proxied traffic and engine counters",
			Route:       "/traffic",
			Action: func() tea.Cmd {
				app.SetActiveTab(TabTraffic)
				return nil
			},
		},
		{
			Title:       "Switch to Routes & Pools",
			Description: "Inspect routing rules, SSRF policy, and outbound pools",
			Route:       "/routes",
			Action: func() tea.Cmd {
				app.SetActiveTab(TabRoutes)
				return nil
			},
		},
		{
			Title:       "Switch to Settings",
			Description: "Configure modes (SysProxy/TUN/MITM/VCR/Chaos), DNS, SSRF, and listeners",
			Route:       "/settings",
			Action: func() tea.Cmd {
				app.SetActiveTab(TabSettings)
				return nil
			},
		},
		{
			Title:       "Switch to Share",
			Description: "View PAC URL, listener/outbound links, full config URI, and QR codes",
			Route:       "/share",
			Action: func() tea.Cmd {
				app.SetActiveTab(TabShare)
				return nil
			},
		},
		{
			Title:       "Switch to Inspector",
			Description: "Open flecta Inspector (logs, health, metrics)",
			Route:       fgui.DefaultInspectorRoute,
			Action: func() tea.Cmd {
				app.SetActiveTab(fgui.DefaultInspectorTabID)
				return nil
			},
		},
		{
			Title:       "Switch Config File",
			Description: "Jump to Settings to switch active .yaml config",
			Action: func() tea.Cmd {
				app.SetActiveTab(TabSettings)
				if d.settings != nil && d.settings.hasSnap {
					return window.ShowModal(d.settings.openSwitchConfigModal())
				}
				return nil
			},
		},
		{
			Title:       "Reload Config",
			Description: "Reload trectacore routing and SSRF configuration",
			Action: func() tea.Cmd {
				return d.reloadCmd(app)
			},
		},
		{
			Title:       sysTitle,
			Description: "Toggle OS system proxy configuration live",
			Action: func() tea.Cmd {
				return d.toggleSysProxyCmd(app, toggleSysEnable)
			},
		},
		{
			Title:       "Toggle Autostart (trecta serve on Login)",
			Description: "Enable or disable OS autostart for trecta serve (Windows Run / Linux systemd-user)",
			Action: func() tea.Cmd {
				app.SetActiveTab(TabSettings)
				if d.settings != nil && d.settings.hasSnap {
					return d.settings.toggleAutostart()
				}
				return nil
			},
		},
		{
			Title:       tunTitle,
			Description: "Start or stop Wintun virtual adapter + Fake-IP routing live",
			Action: func() tea.Cmd {
				if d.settings != nil && d.settings.hasSnap {
					return d.settings.mutateAndApply(func(snap *daemon.SettingsSnapshot) {
						snap.TUN.Enabled = !snap.TUN.Enabled
					})
				}
				app.SetActiveTab(TabSettings)
				return nil
			},
		},
		{
			Title:       mitmTitle,
			Description: "Enable or disable HTTPS MITM interception using local CA",
			Action: func() tea.Cmd {
				if d.settings != nil && d.settings.hasSnap {
					return d.settings.mutateAndApply(func(snap *daemon.SettingsSnapshot) {
						snap.MITM.Enabled = !snap.MITM.Enabled
					})
				}
				app.SetActiveTab(TabSettings)
				return nil
			},
		},
		{
			Title:       "Cycle VCR Mode (off/record/replay/auto)",
			Description: "Switch HTTP VCR recording and replay mode live",
			Action: func() tea.Cmd {
				if d.settings != nil && d.settings.hasSnap {
					return d.settings.cycleVCRMode()
				}
				app.SetActiveTab(TabSettings)
				return nil
			},
		},
		{
			Title:       "Install MITM Root CA (Windows)",
			Description: "Initialize and install trecta Root CA into User Trusted Root",
			Action: func() tea.Cmd {
				if d.settings != nil {
					return d.settings.triggerInstallCA()
				}
				return nil
			},
		},
		{
			Title:       "Add Routing Rule",
			Description: "Create a new host/process/regex routing rule on Routes & Pools",
			Action: func() tea.Cmd {
				app.SetActiveTab(TabRoutes)
				if d.routes == nil {
					return nil
				}
				return window.ShowModal(d.routes.openAddRuleModal())
			},
		},
		{
			Title:       "Add Outbound / Pool / Chain",
			Description: "Create a new upstream outbound transport on Routes & Pools",
			Action: func() tea.Cmd {
				app.SetActiveTab(TabRoutes)
				if d.routes == nil {
					return nil
				}
				return window.ShowModal(d.routes.openAddOutboundModal())
			},
		},
		{
			Title:       "Edit SSRF & Default Policy",
			Description: "Edit private network blocking, allow/deny CIDRs, and default outbound",
			Action: func() tea.Cmd {
				app.SetActiveTab(TabRoutes)
				if d.routes == nil {
					return nil
				}
				return window.ShowModal(d.routes.openSSRFModal())
			},
		},
		{
			Title:       "Save Routes Override",
			Description: "Persist live routes, outbounds, and SSRF policy to sidecar JSON",
			Action: func() tea.Cmd {
				return d.saveRoutesCmd(app)
			},
		},
		{
			Title:       "Mode: Rule (Follow Routing Rules)",
			Description: "Switch global routing mode to RULE",
			Action: func() tea.Cmd {
				_ = d.setModeSync(trectacore.ModeRule)
				return nil
			},
		},
		{
			Title:       "Mode: Global (All Traffic via Default)",
			Description: "Switch global routing mode to GLOBAL",
			Action: func() tea.Cmd {
				_ = d.setModeSync(trectacore.ModeGlobal)
				return nil
			},
		},
		{
			Title:       "Mode: Direct (Bypass All Proxies)",
			Description: "Switch global routing mode to DIRECT",
			Action: func() tea.Cmd {
				_ = d.setModeSync(trectacore.ModeDirect)
				return nil
			},
		},
		{
			Title:       "Toggle Visual Topology Diagram",
			Description: "Switch Routes & Pools between Table and Drag&Drop Diagram",
			Action: func() tea.Cmd {
				app.SetActiveTab(TabRoutes)
				if d.routes != nil {
					d.routes.toggleDiagramMode()
				}
				return nil
			},
		},
		{
			Title:       "New Proxy Group (select / url-test / fallback)",
			Description: "Create a smart proxy group with auto-filter or latency selection",
			Action: func() tea.Cmd {
				app.SetActiveTab(TabRoutes)
				if d.routes == nil {
					return nil
				}
				return window.ShowModal(d.routes.openAddGroupModal())
			},
		},
		{
			Title:       "Explain Route (What-If Simulator)",
			Description: "Test which rule, proxy group, and outbound will handle a host/process",
			Action: func() tea.Cmd {
				app.SetActiveTab(TabRoutes)
				if d.routes == nil {
					return nil
				}
				return window.ShowModal(d.routes.openExplainRouteModal())
			},
		},
		{
			Title:       "Check IP & IPv6 Leaks",
			Description: "Compare Direct Exit IP vs Proxy Exit IP to detect leaks",
			Action: func() tea.Cmd {
				d.triggerLeakCheckAsync()
				return nil
			},
		},
		{
			Title:       "Reset Layout & Columns",
			Description: "Restore default panel split ratios and column widths",
			Action: func() tea.Cmd {
				if d.routes != nil {
					d.routes.resetLayout()
				}
				if d.settings != nil {
					d.settings.leftPct = defaultSettingsLeftPct
					d.settings.table.ResetCols()
				}
				if d.traffic != nil {
					_, _ = d.traffic.Update(tea.KeyMsg{Key: input.Key{Type: input.KeyRune, Rune: '0'}})
				}
				if d.share != nil {
					d.share.resetLayout()
				}
				return nil
			},
		},
		{
			Title:       "Probe Exit IP, Country & Ping",
			Description: "Test active proxy latency, exit IP, and country right now",
			Action: func() tea.Cmd {
				d.triggerProbeAsync()
				return nil
			},
		},
		{
			Title:       "Benchmark All Outbounds Latency",
			Description: "Ping all configured outbounds concurrently and update Ping column",
			Action: func() tea.Cmd {
				app.SetActiveTab(TabRoutes)
				d.triggerBenchmarkAsync()
				return nil
			},
		},
		{
			Title:       "Configure Latency Test URL",
			Description: "Change latency test URL, Geo/IP URL, and auto-probe interval",
			Action: func() tea.Cmd {
				app.SetActiveTab(TabSettings)
				if d.settings == nil {
					return nil
				}
				return window.ShowModal(d.settings.openLatencyTestModal())
			},
		},
		{
			Title:       "Manage Subscription URL Feeds",
			Description: "Add, edit, remove, or auto-update proxy subscription URLs",
			Action: func() tea.Cmd {
				app.SetActiveTab(TabSettings)
				if d.settings == nil {
					return nil
				}
				return window.ShowModal(d.settings.openSubscriptionModal())
			},
		},
		{
			Title:       "Update Subscriptions Now",
			Description: "Download enabled subscription URLs and hot-reload outbounds",
			Action: func() tea.Cmd {
				go func() { _ = d.updateSubscriptionsSync() }()
				return nil
			},
		},
		{
			Title:       "Share Proxy / PAC & QR",
			Description: "Show PAC URL, proxy share links, and Unicode QR codes",
			Action: func() tea.Cmd {
				if d.source == nil {
					return nil
				}
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				bundle, err := d.source.Share(ctx, "")
				if err != nil {
					app.ToastError("Share failed", err.Error())
					return nil
				}
				return window.ShowModal(newShareModal(bundle))
			},
		},
		{
			Title:       "Clear Traffic Buffer",
			Description: "Clear buffered rows from the Traffic table",
			Action: func() tea.Cmd {
				d.ClearTraffic()
				return nil
			},
		},
		{
			Title:       "Refresh Telemetry",
			Description: "Refresh status, routes, and recent connections",
			Action: func() tea.Cmd {
				if d.source != nil && d.sender != nil {
					go d.source.Refresh(context.Background(), d.sender)
				}
				return nil
			},
		},
	}

	app.CustomModal(newOmnibarModal(items, app.ActiveTab(), d.dispatchDataMsg))
}

func (d *Dashboard) toggleSysProxyCmd(app *goatui.App, enable bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		active, err := d.source.SetSysProxy(ctx, enable)
		if err != nil {
			app.ToastError("System proxy failed", err.Error())
			return nil
		}
		d.source.Refresh(ctx, d.sender)
		state := "disabled"
		if active {
			state = "enabled"
		}
		app.ToastSuccess("System proxy "+state, "OS proxy configuration updated")
		return nil
	}
}

func (d *Dashboard) saveRoutesCmd(app *goatui.App) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		path, err := d.source.SaveRoutes(ctx)
		if err != nil {
			app.ToastError("Save failed", err.Error())
			return nil
		}
		d.source.Refresh(ctx, d.sender)
		desc := "Saved non-secret routes override"
		if path != "" {
			desc = path
		}
		app.ToastSuccess("Routes saved", desc)
		return nil
	}
}

func (d *Dashboard) reloadCmd(app *goatui.App) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		err := d.source.Reload(ctx)
		if err != nil {
			app.ToastError("Reload failed", err.Error())
			return reloadResultMsg{err: err}
		}
		d.source.Refresh(ctx, d.sender)
		app.ToastSuccess("Config reloaded", "Active routes and policies updated")
		return reloadResultMsg{}
	}
}
