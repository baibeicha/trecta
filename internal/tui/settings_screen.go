package tui

import (
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/core/cell"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/layout"
	"github.com/baibeicha/goatui/pkg/style"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/widgets"
	"github.com/baibeicha/goatui/pkg/window"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trectacore"
)

const defaultSettingsLeftPct = 60

type settingRow struct {
	id          string
	category    string
	name        string
	value       func(s daemon.SettingsSnapshot) string
	badgeColor  func(s daemon.SettingsSnapshot) (cell.Color, bool)
	description string
	onToggle    func(s *settingsScreen) tea.Cmd
	onActivate  func(s *settingsScreen) tea.Cmd
}

type settingsScreen struct {
	window.BaseScreen

	onRefresh      func()
	onApply        func(daemon.SettingsSnapshot) error
	onSave         func() (string, error)
	onInstallCA    func() (string, error)
	onReload       func() error
	onSubUpdate    func() error
	onSaveSubs     func([]trectacore.SubscriptionConfig) error
	onProbe        func()
	onSetMode      func(string) error
	onSetAutostart func(bool) (daemon.SettingsSnapshot, error)
	onSwitchConfig func(path string) (daemon.SettingsSnapshot, error)

	snapshot   daemon.SettingsSnapshot
	hasSnap    bool
	errText    string
	statusNote string

	rows     []settingRow
	table    *resizableTable
	leftPct  int
	panes    paneLayout
	lastArea buffer.Rect
	dblClick doubleClickTracker
}

func newSettingsScreen(
	onRefresh func(),
	onApply func(daemon.SettingsSnapshot) error,
	onSave func() (string, error),
	onInstallCA func() (string, error),
	onReload func() error,
) *settingsScreen {
	s := &settingsScreen{
		onRefresh:   onRefresh,
		onApply:     onApply,
		onSave:      onSave,
		onInstallCA: onInstallCA,
		onReload:    onReload,
		leftPct:     defaultSettingsLeftPct,
		dblClick:    newDoubleClickTracker(),
	}
	s.rows = buildSettingRows()

	cols := []widgets.TableColumn{
		{Title: "Group", Width: 10, Align: widgets.AlignLeft},
		{Title: "Setting / Mode", Flex: 1, MinWidth: 22, Align: widgets.AlignLeft},
		{Title: "Current Value", Width: 24, Align: widgets.AlignLeft},
	}
	s.table = newResizableTable(cols).
		SetTotalRows(len(s.rows)).
		SetBorder(widgets.TableBorderClean).
		SetBorderStyle(style.NewStyle().Foreground(cell.ColorHex("#4A4B68"))).
		SetHeaderStyle(style.NewStyle().Bold(true).Foreground(cell.ColorHex("#00D2FF"))).
		SetRowStyle(style.NewStyle().Foreground(cell.ColorHex("#D0D0E0"))).
		SetSelectedStyle(style.NewStyle().Bold(true).Foreground(cell.ColorHex("#00FFAA")).Background(cell.Color256(236))).
		SetSelectionPrefix("> ").
		SetPadding(1)

	s.table.SetRowProvider(func(row int) []string {
		if row < 0 || row >= len(s.rows) {
			return []string{"", "", ""}
		}
		item := s.rows[row]
		val := "-"
		if s.hasSnap && item.value != nil {
			val = item.value(s.snapshot)
		}
		return []string{item.category, item.name, val}
	})

	s.table.SetCellRenderer(func(buf *buffer.Buffer, col widgets.TableColumn, cellRect buffer.Rect, rowIndex int, colIndex int, selected bool) bool {
		if rowIndex < 0 || rowIndex >= len(s.rows) {
			return false
		}
		item := s.rows[rowIndex]
		bg := cell.DefaultColor()
		mod := cell.AttrNone
		if selected {
			bg = cell.Color256(236)
			mod = cell.AttrBold
		}
		switch colIndex {
		case 0:
			fg := cell.ColorHex("#7D56F4")
			if item.category == "ACTION" {
				fg = cell.ColorHex("#FFB86C")
			}
			txt := item.category
			if selected {
				txt = "> " + txt
			}
			widgets.RenderCellText(buf, cellRect, txt, col.Align, 1, fg, bg, mod)
			return true
		case 2:
			if item.badgeColor == nil || !s.hasSnap {
				return false
			}
			fg, custom := item.badgeColor(s.snapshot)
			if !custom {
				return false
			}
			val := "-"
			if item.value != nil {
				val = item.value(s.snapshot)
			}
			widgets.RenderCellText(buf, cellRect, val, col.Align, 1, fg, bg, mod|cell.AttrBold)
			return true
		default:
			return false
		}
	})

	return s
}

func buildSettingRows() []settingRow {
	return []settingRow{
		{
			id:       "mode_sysproxy",
			category: "MODE",
			name:     sysProxySettingTitle(),
			value: func(s daemon.SettingsSnapshot) string {
				return onOffLabel(s.SysProxy.Enabled)
			},
			badgeColor:  boolBadgeColor(func(s daemon.SettingsSnapshot) bool { return s.SysProxy.Enabled }),
			description: sysProxySettingDescription(),
			onToggle: func(s *settingsScreen) tea.Cmd {
				return s.mutateAndApply(func(snap *daemon.SettingsSnapshot) {
					snap.SysProxy.Enabled = !snap.SysProxy.Enabled
				})
			},
			onActivate: func(s *settingsScreen) tea.Cmd {
				return s.mutateAndApply(func(snap *daemon.SettingsSnapshot) {
					snap.SysProxy.Enabled = !snap.SysProxy.Enabled
				})
			},
		},
		{
			id:       "mode_tun",
			category: "MODE",
			name:     tunSettingTitle(),
			value: func(s daemon.SettingsSnapshot) string {
				return onOffLabel(s.TUN.Enabled)
			},
			badgeColor:  boolBadgeColor(func(s daemon.SettingsSnapshot) bool { return s.TUN.Enabled }),
			description: tunSettingDescription(),
			onToggle: func(s *settingsScreen) tea.Cmd {
				return s.mutateAndApply(func(snap *daemon.SettingsSnapshot) {
					snap.TUN.Enabled = !snap.TUN.Enabled
				})
			},
			onActivate: func(s *settingsScreen) tea.Cmd {
				return s.mutateAndApply(func(snap *daemon.SettingsSnapshot) {
					snap.TUN.Enabled = !snap.TUN.Enabled
				})
			},
		},
		{
			id:       "mode_mitm",
			category: "MODE",
			name:     "MITM TLS Inspection",
			value: func(s daemon.SettingsSnapshot) string {
				return onOffLabel(s.MITM.Enabled)
			},
			badgeColor:  boolBadgeColor(func(s daemon.SettingsSnapshot) bool { return s.MITM.Enabled }),
			description: "Intercepts HTTPS CONNECT tunnels using trecta's local ECDSA P-256 Root CA for URLRegex/Header routing and /api/v1/captures HAR export.",
			onToggle: func(s *settingsScreen) tea.Cmd {
				return s.mutateAndApply(func(snap *daemon.SettingsSnapshot) {
					snap.MITM.Enabled = !snap.MITM.Enabled
				})
			},
			onActivate: func(s *settingsScreen) tea.Cmd {
				return s.mutateAndApply(func(snap *daemon.SettingsSnapshot) {
					snap.MITM.Enabled = !snap.MITM.Enabled
				})
			},
		},
		{
			id:       "mode_vcr",
			category: "MODE",
			name:     "VCR Record / Replay Mode",
			value: func(s daemon.SettingsSnapshot) string {
				return emptyOrOff(strings.ToUpper(s.VCR.Mode))
			},
			badgeColor: func(s daemon.SettingsSnapshot) (cell.Color, bool) {
				m := strings.ToLower(strings.TrimSpace(s.VCR.Mode))
				if m == "" || m == "off" {
					return cell.ColorHex("#7A7A9A"), true
				}
				return cell.ColorHex("#00D2FF"), true
			},
			description: "Cycles VCR HTTP persistence mode between off -> record -> replay -> auto using SQLite or JSON store.",
			onToggle: func(s *settingsScreen) tea.Cmd {
				return s.cycleVCRMode()
			},
			onActivate: func(s *settingsScreen) tea.Cmd {
				return s.cycleVCRMode()
			},
		},
		{
			id:       "mode_chaos",
			category: "MODE",
			name:     "Chaos Fault Injection",
			value: func(s daemon.SettingsSnapshot) string {
				if s.ChaosDisabled {
					return "OFF"
				}
				return fmt.Sprintf("ON (%d rules)", s.ChaosRulesCount)
			},
			badgeColor:  boolBadgeColor(func(s daemon.SettingsSnapshot) bool { return !s.ChaosDisabled }),
			description: "Enables or disables active chaos.rules (latency jitter, drops, HTTP 429/502/503 injection, rate limiting).",
			onToggle: func(s *settingsScreen) tea.Cmd {
				return s.mutateAndApply(func(snap *daemon.SettingsSnapshot) {
					snap.ChaosDisabled = !snap.ChaosDisabled
				})
			},
			onActivate: func(s *settingsScreen) tea.Cmd {
				return s.mutateAndApply(func(snap *daemon.SettingsSnapshot) {
					snap.ChaosDisabled = !snap.ChaosDisabled
				})
			},
		},
		{
			id:       "mode_autostart",
			category: "MODE",
			name:     "Autostart trecta serve on Login",
			value: func(s daemon.SettingsSnapshot) string {
				return checkboxLabel(s.AutostartEnabled, s.AutostartBackend)
			},
			badgeColor:  boolBadgeColor(func(s daemon.SettingsSnapshot) bool { return s.AutostartEnabled }),
			description: autostartSettingDescription(),
			onToggle: func(s *settingsScreen) tea.Cmd {
				return s.toggleAutostart()
			},
			onActivate: func(s *settingsScreen) tea.Cmd {
				return s.toggleAutostart()
			},
		},
		{
			id:       "core_routing_mode",
			category: "CORE",
			name:     "Routing Mode (rule / global / direct)",
			value: func(s daemon.SettingsSnapshot) string {
				m := strings.ToUpper(strings.TrimSpace(s.Mode))
				if m == "" {
					return "RULE"
				}
				return m
			},
			badgeColor: func(s daemon.SettingsSnapshot) (cell.Color, bool) {
				switch strings.ToLower(strings.TrimSpace(s.Mode)) {
				case trectacore.ModeGlobal:
					return cell.ColorHex("#00D2FF"), true
				case trectacore.ModeDirect:
					return cell.ColorHex("#FFB86C"), true
				default:
					return cell.ColorHex("#00FF88"), true
				}
			},
			description: "Cycles global routing mode between RULE (follow rules), GLOBAL (all traffic to DefaultOutbound), and DIRECT (bypass proxies).",
			onToggle: func(s *settingsScreen) tea.Cmd {
				return s.cycleRoutingMode()
			},
			onActivate: func(s *settingsScreen) tea.Cmd {
				return s.cycleRoutingMode()
			},
		},
		{
			id:       "core_default_outbound",
			category: "CORE",
			name:     "Default Outbound",
			value: func(s daemon.SettingsSnapshot) string {
				return emptyDash(s.DefaultOutbound)
			},
			badgeColor: func(daemon.SettingsSnapshot) (cell.Color, bool) {
				return cell.ColorHex("#00FFAA"), true
			},
			description: "Default outbound used when no routing rule matches. Press Space to cycle or Enter to select in a modal.",
			onToggle: func(s *settingsScreen) tea.Cmd {
				return s.cycleDefaultOutbound()
			},
			onActivate: func(s *settingsScreen) tea.Cmd {
				return window.ShowModal(s.openDefaultOutboundModal())
			},
		},
		{
			id:       "core_listeners",
			category: "CORE",
			name:     "Proxy Listeners",
			value: func(s daemon.SettingsSnapshot) string {
				return formatListenerSummary(s.Listeners)
			},
			description: "Inbound HTTP/SOCKS4/SOCKS5 listeners (e.g. 127.0.0.1:8080, [::1]:8080). Enter to edit and rebind live.",
			onActivate: func(s *settingsScreen) tea.Cmd {
				return window.ShowModal(s.openListenersModal())
			},
		},
		{
			id:       "core_timeouts",
			category: "CORE",
			name:     "Dial / Idle Timeouts & Ring Buffer",
			value: func(s daemon.SettingsSnapshot) string {
				return fmt.Sprintf("%s / %s / %d", s.DialTimeout, s.IdleTimeout, s.RingBufferSize)
			},
			description: "Engine dial_timeout, idle_timeout, and telemetry ring_buffer_size.",
			onActivate: func(s *settingsScreen) tea.Cmd {
				return window.ShowModal(s.openEngineTuningModal())
			},
		},
		{
			id:       "ssrf_private",
			category: "SSRF",
			name:     "Deny Private Networks",
			value: func(s daemon.SettingsSnapshot) string {
				return onOffLabel(s.SSRF.DenyPrivateNetworks)
			},
			badgeColor:  boolBadgeColor(func(s daemon.SettingsSnapshot) bool { return s.SSRF.DenyPrivateNetworks }),
			description: "Blocks dialing RFC1918/loopback/link-local targets after DNS resolution (unless listed in allow_cidrs).",
			onToggle: func(s *settingsScreen) tea.Cmd {
				return s.mutateAndApply(func(snap *daemon.SettingsSnapshot) {
					snap.SSRF.DenyPrivateNetworks = !snap.SSRF.DenyPrivateNetworks
				})
			},
			onActivate: func(s *settingsScreen) tea.Cmd {
				return s.mutateAndApply(func(snap *daemon.SettingsSnapshot) {
					snap.SSRF.DenyPrivateNetworks = !snap.SSRF.DenyPrivateNetworks
				})
			},
		},
		{
			id:       "ssrf_cidrs",
			category: "SSRF",
			name:     "Allow & Deny CIDRs",
			value: func(s daemon.SettingsSnapshot) string {
				return fmt.Sprintf("allow=%d deny=%d", len(s.SSRF.AllowCIDRs), len(s.SSRF.DenyCIDRs))
			},
			description: "Configure explicit SSRF allow_cidrs and deny_cidrs.",
			onActivate: func(s *settingsScreen) tea.Cmd {
				return window.ShowModal(s.openSSRFSettingsModal())
			},
		},
		{
			id:       "dns_config",
			category: "DNS",
			name:     "Split-DNS Upstreams & DoH",
			value: func(s daemon.SettingsSnapshot) string {
				if len(s.DNS.DefaultUpstreams) == 0 {
					return "system default"
				}
				return strings.Join(s.DNS.DefaultUpstreams, ", ")
			},
			description: "Configure DNS upstream servers (udp://, tcp://, tls://, https://), cache TTL bounds, query timeout, and DoH GET mode.",
			onActivate: func(s *settingsScreen) tea.Cmd {
				return window.ShowModal(s.openDNSModal())
			},
		},
		{
			id:       "sysproxy_cfg",
			category: "SYSPROXY",
			name:     "System Proxy Bypass List",
			value: func(s daemon.SettingsSnapshot) string {
				return emptyDash(strings.Join(s.SysProxy.Bypass, ", "))
			},
			description: "Semicolon/comma list of hosts bypassing Windows System Proxy (e.g. localhost, 127.*, 10.*, <local>).",
			onActivate: func(s *settingsScreen) tea.Cmd {
				return window.ShowModal(s.openSysProxyModal())
			},
		},
		{
			id:       "tun_cfg",
			category: "TUN",
			name:     "TUN Adapter & Routes Settings",
			value: func(s daemon.SettingsSnapshot) string {
				return fmt.Sprintf("%s %s mtu=%d", emptyDash(s.TUN.Name), emptyDash(s.TUN.Addr), s.TUN.MTU)
			},
			description: "Configure Wintun interface name, MTU, CIDR address, DNS IP, ExcludeCIDRs, Fake-IP prefix, and BypassDomains.",
			onActivate: func(s *settingsScreen) tea.Cmd {
				return window.ShowModal(s.openTUNModal())
			},
		},
		{
			id:       "mitm_cfg",
			category: "MITM",
			name:     "MITM CA Paths & Bypass List",
			value: func(s daemon.SettingsSnapshot) string {
				return fmt.Sprintf("bypass=%d cap=%dB", len(s.MITM.BypassDomains)+len(s.MITM.BypassSuffixes), s.MITM.MaxCaptureBytes)
			},
			description: "Configure MITM CA cert/key paths, bypass domains/suffixes (e.g. .apple.com, .bank), and max captured body size.",
			onActivate: func(s *settingsScreen) tea.Cmd {
				return window.ShowModal(s.openMITMModal())
			},
		},
		{
			id:       "vcr_cfg",
			category: "VCR",
			name:     "VCR SQLite & JSON Paths",
			value: func(s daemon.SettingsSnapshot) string {
				if s.VCR.DBPath != "" {
					return s.VCR.DBPath
				}
				return emptyDash(s.VCR.JSONPath)
			},
			description: "Configure VCR mode (off|record|replay|auto), SQLite db_path, and JSON cassette path.",
			onActivate: func(s *settingsScreen) tea.Cmd {
				return window.ShowModal(s.openVCRModal())
			},
		},
		{
			id:       "probe_cfg",
			category: "PROBE",
			name:     "Latency Test URL & Exit Geo/IP",
			value: func(s daemon.SettingsSnapshot) string {
				u := emptyFallback(s.LatencyTest.URL, "https://www.gstatic.com/generate_204")
				if s.LatencyTest.Interval > 0 {
					return fmt.Sprintf("%s (%s)", u, s.LatencyTest.Interval)
				}
				return u
			},
			description: "Configure HTTP URL for latency/ping checks, Geo/IP JSON endpoint for exit IP & country, auto-probe interval, and timeout.",
			onActivate: func(s *settingsScreen) tea.Cmd {
				return window.ShowModal(s.openLatencyTestModal())
			},
		},
		{
			id:       "subs_cfg",
			category: "SUBS",
			name:     "Proxy Subscriptions (URL Auto-Update)",
			value: func(s daemon.SettingsSnapshot) string {
				if len(s.Subscriptions) == 0 {
					return "none configured (Enter to add)"
				}
				totalNodes := 0
				for _, st := range s.SubStatuses {
					totalNodes += st.NodeCount
				}
				if totalNodes > 0 {
					return fmt.Sprintf("%d feeds (%d nodes)", len(s.Subscriptions), totalNodes)
				}
				return fmt.Sprintf("%d feeds", len(s.Subscriptions))
			},
			badgeColor: func(s daemon.SettingsSnapshot) (cell.Color, bool) {
				if len(s.Subscriptions) > 0 {
					return cell.ColorHex("#00FFAA"), true
				}
				return cell.ColorHex("#7A7A9A"), true
			},
			description: "Add, edit, or remove URL subscriptions (TRECTA://C1, YAML/JSON, or Base64/plain VLESS/Trojan/SS/WG/SOCKS5 lists) with auto-update.",
			onActivate: func(s *settingsScreen) tea.Cmd {
				return window.ShowModal(s.openSubscriptionModal())
			},
		},
		{
			id:       "act_sub_update",
			category: "ACTION",
			name:     "Update All Subscriptions Now",
			value: func(daemon.SettingsSnapshot) string {
				return "[Enter / U]"
			},
			badgeColor: func(daemon.SettingsSnapshot) (cell.Color, bool) {
				return cell.ColorHex("#00D2FF"), true
			},
			description: "Downloads enabled subscription feeds immediately, merges nodes, and hot-reloads active outbounds.",
			onToggle: func(s *settingsScreen) tea.Cmd {
				return s.triggerSubUpdate()
			},
			onActivate: func(s *settingsScreen) tea.Cmd {
				return s.triggerSubUpdate()
			},
		},
		{
			id:       "act_probe_now",
			category: "ACTION",
			name:     "Probe Active Latency & Exit IP",
			value: func(daemon.SettingsSnapshot) string {
				return "[Enter / T]"
			},
			badgeColor: func(daemon.SettingsSnapshot) (cell.Color, bool) {
				return cell.ColorHex("#00FF88"), true
			},
			description: "Tests active DefaultOutbound latency against Latency Test URL and updates Exit IP / Country on Traffic tab.",
			onToggle: func(s *settingsScreen) tea.Cmd {
				return s.triggerProbe()
			},
			onActivate: func(s *settingsScreen) tea.Cmd {
				return s.triggerProbe()
			},
		},
		{
			id:       "act_install_ca",
			category: "ACTION",
			name:     "Install MITM Root CA (Windows Root Store)",
			value: func(daemon.SettingsSnapshot) string {
				return "[Enter / I]"
			},
			badgeColor: func(daemon.SettingsSnapshot) (cell.Color, bool) {
				return cell.ColorHex("#FFB86C"), true
			},
			description: "Generates trecta ECDSA P-256 Root CA if missing and installs it into the current user's Trusted Root Certification Authorities store.",
			onToggle: func(s *settingsScreen) tea.Cmd {
				return s.triggerInstallCA()
			},
			onActivate: func(s *settingsScreen) tea.Cmd {
				return s.triggerInstallCA()
			},
		},
		{
			id:       "act_save",
			category: "ACTION",
			name:     "Save Settings & Routes Override (.routes.json)",
			value: func(s daemon.SettingsSnapshot) string {
				if s.OverridePath != "" {
					return s.OverridePath
				}
				return "[Enter / W]"
			},
			badgeColor: func(daemon.SettingsSnapshot) (cell.Color, bool) {
				return cell.ColorHex("#00FF88"), true
			},
			description: "Persists live settings, modes, outbounds, and rules to sidecar JSON without modifying YAML comments or .env secrets.",
			onToggle: func(s *settingsScreen) tea.Cmd {
				return s.triggerSave()
			},
			onActivate: func(s *settingsScreen) tea.Cmd {
				return s.triggerSave()
			},
		},
		{
			id:       "act_switch_config",
			category: "ACTION",
			name:     "Active Config File",
			value: func(s daemon.SettingsSnapshot) string {
				name := "default"
				if strings.TrimSpace(s.ConfigPath) != "" {
					name = filepath.Base(s.ConfigPath)
				}
				if len(s.AvailableConfigs) > 1 {
					return fmt.Sprintf("%s (%d)", name, len(s.AvailableConfigs))
				}
				return name
			},
			badgeColor: func(s daemon.SettingsSnapshot) (cell.Color, bool) {
				if strings.TrimSpace(s.ConfigPath) != "" {
					return cell.ColorHex("#00FFAA"), true
				}
				return cell.ColorHex("#00D2FF"), true
			},
			description: "Switches active trecta YAML/JSON config live (Space: cycle next, Enter: pick or enter path).",
			onToggle: func(s *settingsScreen) tea.Cmd {
				return s.cycleConfig()
			},
			onActivate: func(s *settingsScreen) tea.Cmd {
				return window.ShowModal(s.openSwitchConfigModal())
			},
		},
		{
			id:       "act_reload",
			category: "ACTION",
			name:     "Reload Config & .env From Disk",
			value: func(daemon.SettingsSnapshot) string {
				return "[Enter / R]"
			},
			badgeColor: func(daemon.SettingsSnapshot) (cell.Color, bool) {
				return cell.ColorHex("#00D2FF"), true
			},
			description: "Reloads trecta YAML, .env variables, and saved overrides from disk.",
			onToggle: func(s *settingsScreen) tea.Cmd {
				return s.triggerReload()
			},
			onActivate: func(s *settingsScreen) tea.Cmd {
				return s.triggerReload()
			},
		},
	}
}

func onOffLabel(b bool) string {
	if b {
		return "ON"
	}
	return "OFF"
}

func checkboxLabel(b bool, detail string) string {
	mark := "[ ] OFF"
	if b {
		mark = "[x] ON"
	}
	if strings.TrimSpace(detail) != "" {
		return mark + " (" + detail + ")"
	}
	return mark
}

func autostartSettingDescription() string {
	if runtime.GOOS == "linux" {
		return "Registers headless `trecta serve` on Linux login via `systemctl --user enable trecta.service` (or `~/.config/autostart/trecta-serve.desktop`)."
	}
	return "Registers headless `trecta serve --hidden` in Windows HKCU Run (`Software\\Microsoft\\Windows\\CurrentVersion\\Run`) on user login (no Admin required)."
}

func boolBadgeColor(fn func(daemon.SettingsSnapshot) bool) func(daemon.SettingsSnapshot) (cell.Color, bool) {
	return func(s daemon.SettingsSnapshot) (cell.Color, bool) {
		if fn(s) {
			return cell.ColorHex("#00FF88"), true
		}
		return cell.ColorHex("#7A7A9A"), true
	}
}

func (s *settingsScreen) cloneSnap() daemon.SettingsSnapshot {
	cp := s.snapshot
	cp.Listeners = append([]trectacore.ListenerConfig(nil), s.snapshot.Listeners...)
	cp.SSRF.AllowCIDRs = append([]string(nil), s.snapshot.SSRF.AllowCIDRs...)
	cp.SSRF.DenyCIDRs = append([]string(nil), s.snapshot.SSRF.DenyCIDRs...)
	cp.DNS.DefaultUpstreams = append([]string(nil), s.snapshot.DNS.DefaultUpstreams...)
	cp.DNS.Rules = append([]trectacore.DNSRuleConfig(nil), s.snapshot.DNS.Rules...)
	cp.MITM.BypassDomains = append([]string(nil), s.snapshot.MITM.BypassDomains...)
	cp.MITM.BypassSuffixes = append([]string(nil), s.snapshot.MITM.BypassSuffixes...)
	cp.TUN.ExcludeCIDRs = append([]string(nil), s.snapshot.TUN.ExcludeCIDRs...)
	cp.TUN.BypassDomains = append([]string(nil), s.snapshot.TUN.BypassDomains...)
	cp.SysProxy.Bypass = append([]string(nil), s.snapshot.SysProxy.Bypass...)
	cp.OutboundNames = append([]string(nil), s.snapshot.OutboundNames...)
	return cp
}

func (s *settingsScreen) applySnapshot(next daemon.SettingsSnapshot) error {
	if s.onApply != nil {
		if err := s.onApply(next); err != nil {
			s.errText = err.Error()
			s.statusNote = ""
			return err
		}
	}
	s.errText = ""
	s.statusNote = "Applied live (press W to save override)"
	s.snapshot = next
	s.hasSnap = true
	if s.onRefresh != nil {
		s.onRefresh()
	}
	return nil
}

func (s *settingsScreen) mutateAndApply(fn func(*daemon.SettingsSnapshot)) tea.Cmd {
	next := s.cloneSnap()
	fn(&next)
	_ = s.applySnapshot(next)
	return nil
}

func (s *settingsScreen) cycleVCRMode() tea.Cmd {
	modes := []string{"off", "record", "replay", "auto"}
	cur := strings.ToLower(strings.TrimSpace(s.snapshot.VCR.Mode))
	idx := slices.Index(modes, cur)
	nextMode := modes[(idx+1)%len(modes)]
	return s.mutateAndApply(func(snap *daemon.SettingsSnapshot) {
		snap.VCR.Mode = nextMode
	})
}

func (s *settingsScreen) cycleDefaultOutbound() tea.Cmd {
	choices := s.snapshot.OutboundNames
	if len(choices) == 0 {
		choices = []string{"direct", "block"}
	}
	idx := slices.Index(choices, s.snapshot.DefaultOutbound)
	nextOb := choices[(idx+1)%len(choices)]
	return s.mutateAndApply(func(snap *daemon.SettingsSnapshot) {
		snap.DefaultOutbound = nextOb
	})
}

func (s *settingsScreen) triggerSave() tea.Cmd {
	if s.onSave == nil {
		return nil
	}
	path, err := s.onSave()
	if err != nil {
		s.errText = err.Error()
		s.statusNote = ""
		return nil
	}
	s.errText = ""
	if path != "" {
		s.statusNote = "Saved: " + path
	} else {
		s.statusNote = "Saved override"
	}
	return nil
}

func (s *settingsScreen) triggerInstallCA() tea.Cmd {
	if s.onInstallCA == nil {
		return nil
	}
	path, err := s.onInstallCA()
	if err != nil {
		s.errText = err.Error()
		s.statusNote = ""
		return nil
	}
	s.errText = ""
	s.statusNote = "CA installed: " + path
	return nil
}

func (s *settingsScreen) triggerReload() tea.Cmd {
	if s.onReload == nil {
		if s.onRefresh != nil {
			s.onRefresh()
		}
		return nil
	}
	if err := s.onReload(); err != nil {
		s.errText = err.Error()
		s.statusNote = ""
		return nil
	}
	s.errText = ""
	s.statusNote = "Reloaded config from disk"
	if s.onRefresh != nil {
		s.onRefresh()
	}
	return nil
}

func (s *settingsScreen) openDefaultOutboundModal() window.Modal {
	choices := append([]string(nil), s.snapshot.OutboundNames...)
	if len(choices) == 0 {
		choices = []string{"direct", "block"}
	}
	fields := []formField{
		{key: "outbound", label: "DefaultOutbound", kind: fieldSelect, value: s.snapshot.DefaultOutbound, options: choices},
	}
	return newFormModal(" Default Outbound ", fields, func(vals map[string]formField) error {
		next := s.cloneSnap()
		next.DefaultOutbound = vals["outbound"].value
		return s.applySnapshot(next)
	})
}

func (s *settingsScreen) openListenersModal() window.Modal {
	fields := []formField{
		{
			key:   "listeners",
			label: "Listeners",
			kind:  fieldText,
			value: formatListenerSpecList(s.snapshot.Listeners),
			hint:  "CSV of name=type@addr or addr (e.g. mixed-v4=mixed@127.0.0.1:8080, mixed-v6=mixed@[::1]:8080)",
		},
	}
	return newFormModal(" Proxy Listeners ", fields, func(vals map[string]formField) error {
		parsed, err := parseListenerSpecList(vals["listeners"].value)
		if err != nil {
			return err
		}
		next := s.cloneSnap()
		next.Listeners = parsed
		return s.applySnapshot(next)
	})
}

func (s *settingsScreen) openEngineTuningModal() window.Modal {
	fields := []formField{
		{key: "dial", label: "DialTimeout", kind: fieldText, value: s.snapshot.DialTimeout.String(), hint: "e.g. 10s"},
		{key: "idle", label: "IdleTimeout", kind: fieldText, value: s.snapshot.IdleTimeout.String(), hint: "e.g. 90s"},
		{key: "ring", label: "RingBufferSize", kind: fieldText, value: strconv.Itoa(s.snapshot.RingBufferSize), hint: "e.g. 200"},
	}
	return newFormModal(" Engine Tuning ", fields, func(vals map[string]formField) error {
		dial, err := time.ParseDuration(strings.TrimSpace(vals["dial"].value))
		if err != nil || dial <= 0 {
			return fmt.Errorf("invalid dial_timeout %q", vals["dial"].value)
		}
		idle, err := time.ParseDuration(strings.TrimSpace(vals["idle"].value))
		if err != nil || idle <= 0 {
			return fmt.Errorf("invalid idle_timeout %q", vals["idle"].value)
		}
		ring, err := strconv.Atoi(strings.TrimSpace(vals["ring"].value))
		if err != nil || ring <= 0 {
			return fmt.Errorf("invalid ring_buffer_size %q", vals["ring"].value)
		}
		next := s.cloneSnap()
		next.DialTimeout = dial
		next.IdleTimeout = idle
		next.RingBufferSize = ring
		return s.applySnapshot(next)
	})
}

func (s *settingsScreen) SetModeHandler(fn func(string) error) {
	s.onSetMode = fn
}

func (s *settingsScreen) SetAutostartHandler(fn func(bool) (daemon.SettingsSnapshot, error)) {
	s.onSetAutostart = fn
}

func (s *settingsScreen) SetSwitchConfigHandler(fn func(string) (daemon.SettingsSnapshot, error)) {
	s.onSwitchConfig = fn
}

func (s *settingsScreen) switchConfig(targetPath string) error {
	target := strings.TrimSpace(targetPath)
	if target == "" {
		return fmt.Errorf("config path is required")
	}
	if s.onSwitchConfig == nil {
		return fmt.Errorf("config switch handler not configured")
	}
	updated, err := s.onSwitchConfig(target)
	if err != nil {
		s.errText = err.Error()
		s.statusNote = ""
		return err
	}
	s.snapshot = updated
	s.hasSnap = true
	s.errText = ""
	label := filepath.Base(updated.ConfigPath)
	if label == "" || label == "." {
		label = target
	}
	s.statusNote = "Switched config -> " + label
	return nil
}

func (s *settingsScreen) cycleConfig() tea.Cmd {
	configs := s.snapshot.AvailableConfigs
	if len(configs) < 2 {
		return window.ShowModal(s.openSwitchConfigModal())
	}
	activeIdx := -1
	for i, cfg := range configs {
		if cfg.Active || (s.snapshot.ConfigPath != "" && strings.EqualFold(cfg.Path, s.snapshot.ConfigPath)) {
			activeIdx = i
			break
		}
	}
	nextIdx := 0
	if activeIdx >= 0 {
		nextIdx = (activeIdx + 1) % len(configs)
	}
	_ = s.switchConfig(configs[nextIdx].Path)
	return nil
}

func (s *settingsScreen) openSwitchConfigModal() window.Modal {
	options := make([]string, 0, len(s.snapshot.AvailableConfigs))
	cur := ""
	for _, cfg := range s.snapshot.AvailableConfigs {
		options = append(options, cfg.Path)
		if cfg.Active || (cur == "" && s.snapshot.ConfigPath != "" && strings.EqualFold(cfg.Path, s.snapshot.ConfigPath)) {
			cur = cfg.Path
		}
	}
	if cur == "" && len(options) > 0 {
		cur = options[0]
	}

	var fields []formField
	if len(options) > 0 {
		fields = append(fields, formField{
			key:     "config",
			label:   "Discovered",
			kind:    fieldSelect,
			value:   cur,
			options: options,
			hint:    "Space/Left/Right to choose",
		})
		fields = append(fields, formField{
			key:   "custom",
			label: "Custom Path",
			kind:  fieldText,
			value: "",
			hint:  "Optional path override (.yaml/.yml/.json)",
		})
	} else {
		fields = append(fields, formField{
			key:   "custom",
			label: "Config Path",
			kind:  fieldText,
			value: s.snapshot.ConfigPath,
			hint:  "Path to trecta .yaml/.yml/.json",
		})
	}

	return newFormModal(" Switch Active Config ", fields, func(vals map[string]formField) error {
		target := strings.TrimSpace(vals["custom"].value)
		if target == "" {
			target = strings.TrimSpace(vals["config"].value)
		}
		return s.switchConfig(target)
	})
}

func (s *settingsScreen) toggleAutostart() tea.Cmd {
	nextVal := !s.snapshot.AutostartEnabled
	if s.onSetAutostart != nil {
		snap, err := s.onSetAutostart(nextVal)
		if err != nil {
			s.errText = err.Error()
			s.statusNote = ""
			return nil
		}
		s.snapshot = snap
		s.hasSnap = true
		s.errText = ""
		if snap.AutostartEnabled {
			s.statusNote = "Autostart enabled (" + emptyFallback(snap.AutostartBackend, "os") + ")"
		} else {
			s.statusNote = "Autostart disabled"
		}
		return nil
	}
	// Standalone UI fallback (when no backend handler is wired, e.g. unit test).
	next := s.cloneSnap()
	next.AutostartEnabled = nextVal
	_ = s.applySnapshot(next)
	return nil
}

func (s *settingsScreen) cycleRoutingMode() tea.Cmd {
	if s.onSetMode == nil {
		return nil
	}
	cur := strings.ToLower(strings.TrimSpace(s.snapshot.Mode))
	next := trectacore.ModeGlobal
	switch cur {
	case "", trectacore.ModeRule:
		next = trectacore.ModeGlobal
	case trectacore.ModeGlobal:
		next = trectacore.ModeDirect
	case trectacore.ModeDirect:
		next = trectacore.ModeRule
	}
	if err := s.onSetMode(next); err != nil {
		s.errText = err.Error()
		s.statusNote = ""
	} else {
		s.errText = ""
		s.snapshot.Mode = next
		s.statusNote = "Routing Mode -> " + strings.ToUpper(next)
	}
	return nil
}

func (s *settingsScreen) openSSRFSettingsModal() window.Modal {
	fields := []formField{
		{key: "deny_priv", label: "DenyPrivateNetworks", kind: fieldBool, boolVal: s.snapshot.SSRF.DenyPrivateNetworks},
		{key: "allow", label: "AllowCIDRs", kind: fieldText, value: strings.Join(s.snapshot.SSRF.AllowCIDRs, ", "), hint: "e.g. 127.0.0.1/32"},
		{key: "deny", label: "DenyCIDRs", kind: fieldText, value: strings.Join(s.snapshot.SSRF.DenyCIDRs, ", "), hint: "e.g. 169.254.169.254/32"},
	}
	return newFormModal(" SSRF Protection ", fields, func(vals map[string]formField) error {
		next := s.cloneSnap()
		next.SSRF.DenyPrivateNetworks = vals["deny_priv"].boolVal
		next.SSRF.AllowCIDRs = splitCSV(vals["allow"].value)
		next.SSRF.DenyCIDRs = splitCSV(vals["deny"].value)
		return s.applySnapshot(next)
	})
}

func (s *settingsScreen) openDNSModal() window.Modal {
	fields := []formField{
		{key: "upstreams", label: "DefaultUpstreams", kind: fieldText, value: strings.Join(s.snapshot.DNS.DefaultUpstreams, ", "), hint: "e.g. udp://1.1.1.1:53, https://dns.google/dns-query"},
		{key: "min_ttl", label: "MinTTL", kind: fieldText, value: s.snapshot.DNS.MinTTL.String(), hint: "e.g. 5s (0 for default)"},
		{key: "max_ttl", label: "MaxTTL", kind: fieldText, value: s.snapshot.DNS.MaxTTL.String(), hint: "e.g. 5m (0 for default)"},
		{key: "timeout", label: "QueryTimeout", kind: fieldText, value: s.snapshot.DNS.QueryTimeout.String(), hint: "e.g. 3s"},
		{key: "doh_get", label: "DoHUseGET", kind: fieldBool, boolVal: s.snapshot.DNS.DoHUseGET},
	}
	return newFormModal(" Split-DNS Settings ", fields, func(vals map[string]formField) error {
		minTTL, err := parseOptionalDuration(vals["min_ttl"].value)
		if err != nil {
			return fmt.Errorf("min_ttl: %w", err)
		}
		maxTTL, err := parseOptionalDuration(vals["max_ttl"].value)
		if err != nil {
			return fmt.Errorf("max_ttl: %w", err)
		}
		qt, err := parseOptionalDuration(vals["timeout"].value)
		if err != nil {
			return fmt.Errorf("query_timeout: %w", err)
		}
		next := s.cloneSnap()
		next.DNS.DefaultUpstreams = splitCSV(vals["upstreams"].value)
		next.DNS.MinTTL = minTTL
		next.DNS.MaxTTL = maxTTL
		next.DNS.QueryTimeout = qt
		next.DNS.DoHUseGET = vals["doh_get"].boolVal
		return s.applySnapshot(next)
	})
}

func (s *settingsScreen) openSysProxyModal() window.Modal {
	fields := []formField{
		{key: "enabled", label: "Enabled", kind: fieldBool, boolVal: s.snapshot.SysProxy.Enabled},
		{key: "bypass", label: "Bypass List", kind: fieldText, value: strings.Join(s.snapshot.SysProxy.Bypass, ", "), hint: "e.g. localhost, 127.*, 10.*, <local>"},
	}
	return newFormModal(" Windows System Proxy ", fields, func(vals map[string]formField) error {
		next := s.cloneSnap()
		next.SysProxy.Enabled = vals["enabled"].boolVal
		next.SysProxy.Bypass = splitCSV(vals["bypass"].value)
		return s.applySnapshot(next)
	})
}

func (s *settingsScreen) openTUNModal() window.Modal {
	mtuStr := "1500"
	if s.snapshot.TUN.MTU > 0 {
		mtuStr = strconv.Itoa(s.snapshot.TUN.MTU)
	}
	fields := []formField{
		{key: "enabled", label: "Enabled", kind: fieldBool, boolVal: s.snapshot.TUN.Enabled},
		{key: "name", label: "Adapter Name", kind: fieldText, value: emptyFallback(s.snapshot.TUN.Name, "trecta0"), hint: "e.g. trecta0"},
		{key: "mtu", label: "MTU", kind: fieldText, value: mtuStr, hint: "e.g. 1500"},
		{key: "addr", label: "Adapter CIDR", kind: fieldText, value: emptyFallback(s.snapshot.TUN.Addr, "198.18.0.1/15"), hint: "e.g. 198.18.0.1/15"},
		{key: "dns", label: "DNS IP", kind: fieldText, value: s.snapshot.TUN.DNS, hint: "blank = auto (198.18.0.2)"},
		{key: "exclude", label: "ExcludeCIDRs", kind: fieldText, value: strings.Join(s.snapshot.TUN.ExcludeCIDRs, ", "), hint: "e.g. 80.96.119.224/32"},
		{key: "bypass", label: "BypassDomains", kind: fieldText, value: strings.Join(s.snapshot.TUN.BypassDomains, ", "), hint: "domains bypassing Fake-IP"},
		{key: "fakeip", label: "FakeIPPrefix", kind: fieldText, value: s.snapshot.TUN.FakeIPPrefix, hint: "default 198.18.0.0/15"},
	}
	return newFormModal(" TUN Adapter (Wintun) ", fields, func(vals map[string]formField) error {
		mtu, err := strconv.Atoi(strings.TrimSpace(vals["mtu"].value))
		if err != nil || mtu <= 0 {
			return fmt.Errorf("invalid mtu %q", vals["mtu"].value)
		}
		next := s.cloneSnap()
		next.TUN.Enabled = vals["enabled"].boolVal
		next.TUN.Name = strings.TrimSpace(vals["name"].value)
		next.TUN.MTU = mtu
		next.TUN.Addr = strings.TrimSpace(vals["addr"].value)
		next.TUN.DNS = strings.TrimSpace(vals["dns"].value)
		next.TUN.ExcludeCIDRs = splitCSV(vals["exclude"].value)
		next.TUN.BypassDomains = splitCSV(vals["bypass"].value)
		next.TUN.FakeIPPrefix = strings.TrimSpace(vals["fakeip"].value)
		return s.applySnapshot(next)
	})
}

func (s *settingsScreen) openMITMModal() window.Modal {
	fields := []formField{
		{key: "enabled", label: "Enabled", kind: fieldBool, boolVal: s.snapshot.MITM.Enabled},
		{key: "cert", label: "CertPath", kind: fieldText, value: s.snapshot.MITM.CertPath, hint: "blank = auto managed CA"},
		{key: "key", label: "KeyPath", kind: fieldText, value: s.snapshot.MITM.KeyPath, hint: "blank = auto managed CA key"},
		{key: "domains", label: "BypassDomains", kind: fieldText, value: strings.Join(s.snapshot.MITM.BypassDomains, ", "), hint: "exact hosts not decrypted"},
		{key: "suffixes", label: "BypassSuffixes", kind: fieldText, value: strings.Join(s.snapshot.MITM.BypassSuffixes, ", "), hint: "e.g. .apple.com, .bank"},
		{key: "cap", label: "MaxCaptureBytes", kind: fieldText, value: strconv.Itoa(s.snapshot.MITM.MaxCaptureBytes), hint: "e.g. 65536"},
	}
	return newFormModal(" MITM TLS Inspection ", fields, func(vals map[string]formField) error {
		capBytes := 0
		if raw := strings.TrimSpace(vals["cap"].value); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v < 0 {
				return fmt.Errorf("invalid max_capture_bytes %q", raw)
			}
			capBytes = v
		}
		next := s.cloneSnap()
		next.MITM.Enabled = vals["enabled"].boolVal
		next.MITM.CertPath = strings.TrimSpace(vals["cert"].value)
		next.MITM.KeyPath = strings.TrimSpace(vals["key"].value)
		next.MITM.BypassDomains = splitCSV(vals["domains"].value)
		next.MITM.BypassSuffixes = splitCSV(vals["suffixes"].value)
		next.MITM.MaxCaptureBytes = capBytes
		return s.applySnapshot(next)
	})
}

func (s *settingsScreen) openVCRModal() window.Modal {
	modes := []string{"off", "record", "replay", "auto"}
	cur := strings.ToLower(strings.TrimSpace(s.snapshot.VCR.Mode))
	if cur == "" {
		cur = "off"
	}
	fields := []formField{
		{key: "mode", label: "Mode", kind: fieldSelect, value: cur, options: modes},
		{key: "db", label: "SQLite DBPath", kind: fieldText, value: s.snapshot.VCR.DBPath, hint: "e.g. trecta-vcr.sqlite"},
		{key: "json", label: "JSONPath", kind: fieldText, value: s.snapshot.VCR.JSONPath, hint: "optional JSON cassette path"},
	}
	return newFormModal(" VCR Record / Replay ", fields, func(vals map[string]formField) error {
		next := s.cloneSnap()
		next.VCR.Mode = vals["mode"].value
		next.VCR.DBPath = strings.TrimSpace(vals["db"].value)
		next.VCR.JSONPath = strings.TrimSpace(vals["json"].value)
		return s.applySnapshot(next)
	})
}

func (s *settingsScreen) SetProbeSubHandlers(
	onProbe func(),
	onSubUpdate func() error,
	onSaveSubs func([]trectacore.SubscriptionConfig) error,
) {
	s.onProbe = onProbe
	s.onSubUpdate = onSubUpdate
	s.onSaveSubs = onSaveSubs
}

func (s *settingsScreen) triggerProbe() tea.Cmd {
	if s.onProbe != nil {
		s.onProbe()
		s.errText = ""
		s.statusNote = "Latency & Geo probe started"
	}
	return nil
}

func (s *settingsScreen) triggerSubUpdate() tea.Cmd {
	if s.onSubUpdate == nil {
		return nil
	}
	if err := s.onSubUpdate(); err != nil {
		s.errText = err.Error()
		s.statusNote = ""
		return nil
	}
	s.errText = ""
	s.statusNote = "Subscriptions updated"
	return nil
}

func (s *settingsScreen) openLatencyTestModal() window.Modal {
	urlVal := emptyFallback(s.snapshot.LatencyTest.URL, "https://www.gstatic.com/generate_204")
	geoVal := s.snapshot.LatencyTest.GeoURL
	if geoVal == "" && s.snapshot.LatencyTest.URL == "" {
		geoVal = "http://ip-api.com/json/?fields=status,country,countryCode,query,isp"
	}
	intVal := "30s"
	if s.snapshot.LatencyTest.Interval > 0 {
		intVal = s.snapshot.LatencyTest.Interval.String()
	}
	toVal := "5s"
	if s.snapshot.LatencyTest.Timeout > 0 {
		toVal = s.snapshot.LatencyTest.Timeout.String()
	}
	fields := []formField{
		{key: "url", label: "Latency URL", kind: fieldText, value: urlVal, hint: "e.g. https://www.gstatic.com/generate_204"},
		{key: "geo", label: "Geo/IP URL", kind: fieldText, value: geoVal, hint: "optional JSON Geo/IP probe URL"},
		{key: "interval", label: "Auto Interval", kind: fieldText, value: intVal, hint: "e.g. 30s (0 = manual)"},
		{key: "timeout", label: "Timeout", kind: fieldText, value: toVal, hint: "e.g. 5s"},
	}
	return newFormModal(" Latency & Exit Probe Settings ", fields, func(vals map[string]formField) error {
		interval, err := parseOptionalDuration(vals["interval"].value)
		if err != nil {
			return err
		}
		timeout, err := parseOptionalDuration(vals["timeout"].value)
		if err != nil {
			return err
		}
		next := s.cloneSnap()
		next.LatencyTest = trectacore.LatencyConfig{
			URL:      strings.TrimSpace(vals["url"].value),
			GeoURL:   strings.TrimSpace(vals["geo"].value),
			Interval: interval,
			Timeout:  timeout,
		}
		return s.applySnapshot(next)
	})
}

func (s *settingsScreen) openSubscriptionModal() window.Modal {
	var first trectacore.SubscriptionConfig
	first = trectacore.SubscriptionConfig{
		Name:           "sub-1",
		Enabled:        true,
		UpdateInterval: time.Hour,
	}
	if len(s.snapshot.Subscriptions) > 0 {
		first = s.snapshot.Subscriptions[0]
	}
	intVal := "1h0m0s"
	if first.UpdateInterval > 0 {
		intVal = first.UpdateInterval.String()
	}
	actions := []string{"save & update", "save only", "remove"}
	fields := []formField{
		{key: "action", label: "Action", kind: fieldSelect, value: actions[0], options: actions},
		{key: "name", label: "Name", kind: fieldText, value: first.Name, hint: "subscription identifier e.g. sub-1"},
		{key: "url", label: "URL", kind: fieldText, value: first.URL, hint: "https://... subscription URL"},
		{key: "enabled", label: "Enabled", kind: fieldBool, boolVal: first.Enabled, hint: "auto-update enabled"},
		{key: "interval", label: "Update Every", kind: fieldText, value: intVal, hint: "e.g. 30m, 1h (0 = manual)"},
		{key: "prefix", label: "Tag Prefix", kind: fieldText, value: first.TagPrefix, hint: "optional outbound name prefix"},
		{key: "insecure", label: "Skip TLS Verify", kind: fieldBool, boolVal: first.InsecureSkipVerify, hint: "for self-signed feed HTTPS"},
	}
	return newFormModal(" Subscription Feed (Add / Edit / Remove) ", fields, func(vals map[string]formField) error {
		name := strings.TrimSpace(vals["name"].value)
		if name == "" {
			return fmt.Errorf("subscription name is required")
		}
		subs := append([]trectacore.SubscriptionConfig(nil), s.snapshot.Subscriptions...)
		action := vals["action"].value
		if action == "remove" {
			filtered := make([]trectacore.SubscriptionConfig, 0, len(subs))
			for _, sc := range subs {
				if sc.Name != name {
					filtered = append(filtered, sc)
				}
			}
			if s.onSaveSubs != nil {
				return s.onSaveSubs(filtered)
			}
			next := s.cloneSnap()
			next.Subscriptions = filtered
			return s.applySnapshot(next)
		}

		interval, err := parseOptionalDuration(vals["interval"].value)
		if err != nil {
			return err
		}
		item := trectacore.SubscriptionConfig{
			Name:               name,
			URL:                strings.TrimSpace(vals["url"].value),
			Enabled:            vals["enabled"].boolVal,
			UpdateInterval:     interval,
			TagPrefix:          strings.TrimSpace(vals["prefix"].value),
			InsecureSkipVerify: vals["insecure"].boolVal,
		}
		replaced := false
		for i := range subs {
			if subs[i].Name == name {
				subs[i] = item
				replaced = true
				break
			}
		}
		if !replaced {
			subs = append(subs, item)
		}
		if s.onSaveSubs != nil {
			if err := s.onSaveSubs(subs); err != nil {
				return err
			}
			if action == "save & update" && s.onSubUpdate != nil {
				return s.onSubUpdate()
			}
			return nil
		}
		next := s.cloneSnap()
		next.Subscriptions = subs
		return s.applySnapshot(next)
	})
}

func (s *settingsScreen) Init() tea.Cmd { return nil }

func (s *settingsScreen) Update(msg tea.Msg) (window.Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		if msg.Key.IsRelease() {
			return s, nil
		}
		switch msg.Key.Type {
		case input.KeyUp:
			s.table.ScrollUp(1)
		case input.KeyDown:
			s.table.ScrollDown(1)
		case input.KeyPgUp:
			s.table.ScrollUp(10)
		case input.KeyPgDown:
			s.table.ScrollDown(10)
		case input.KeySpace:
			if item, ok := s.selectedItem(); ok {
				if item.onToggle != nil {
					return s, item.onToggle(s)
				}
				if item.onActivate != nil {
					return s, item.onActivate(s)
				}
			}
		case input.KeyEnter:
			if item, ok := s.selectedItem(); ok {
				if item.onActivate != nil {
					return s, item.onActivate(s)
				}
				if item.onToggle != nil {
					return s, item.onToggle(s)
				}
			}
		case input.KeyRune:
			switch msg.Key.Rune {
			case 'k':
				s.table.ScrollUp(1)
			case 'j':
				s.table.ScrollDown(1)
			case 'w':
				return s, s.triggerSave()
			case 'i':
				return s, s.triggerInstallCA()
			case 'r':
				return s, s.triggerReload()
			case 'u', 'U':
				return s, s.triggerSubUpdate()
			case 't', 'T':
				return s, s.triggerProbe()
			case '[':
				s.leftPct = clampInt(s.leftPct-3, 35, 80)
			case ']':
				s.leftPct = clampInt(s.leftPct+3, 35, 80)
			case '0':
				s.leftPct = defaultSettingsLeftPct
				s.table.ResetCols()
			case ',':
				s.table.PrevCol()
			case '.':
				s.table.NextCol()
			case '<':
				s.table.ResizeActiveCol(-2)
			case '>':
				s.table.ResizeActiveCol(2)
			case '=':
				s.table.ResetCols()
			}
		}

	case tea.MouseMsg:
		if s.table.IsDraggingCol() {
			s.table.HandleMouse(msg, s.lastArea)
			return s, nil
		}
		if s.panes.handleMouse(msg, func(d paneDivider, x, _ int) {
			if d.id == "settings_split" && d.container.Width > 0 {
				s.leftPct = clampInt((x-d.container.X)*100/d.container.Width, 35, 80)
			}
		}) {
			return s, nil
		}
		if handled, clickedRow := s.table.HandleMouse(msg, s.lastArea); handled {
			if clickedRow >= 0 && s.dblClick.click(clickedRow) {
				if item, ok := s.selectedItem(); ok {
					if item.onActivate != nil {
						return s, item.onActivate(s)
					}
					if item.onToggle != nil {
						return s, item.onToggle(s)
					}
				}
			}
			return s, nil
		}

	case settingsMsg:
		if msg.err != "" {
			s.errText = msg.err
		} else {
			s.errText = ""
			s.snapshot = msg.settings
			s.hasSnap = true
		}
	}
	return s, nil
}

func (s *settingsScreen) selectedItem() (settingRow, bool) {
	idx := s.table.Selected()
	if idx < 0 || idx >= len(s.rows) {
		return settingRow{}, false
	}
	return s.rows[idx], true
}

func (s *settingsScreen) View(f *tea.Frame) {
	area := frameArea(f)
	if area.IsEmpty() {
		return
	}

	rows := layout.SplitVertical(area, layout.Flex(1), layout.Fixed(1))
	cols := layout.SplitHorizontal(rows[0], layout.Percent(s.leftPct), layout.Flex(1))

	s.panes.resetDividers()
	div := paneDivider{
		id:          "settings_split",
		orientation: dividerVertical,
		rect:        buffer.NewRect(cols[1].X, cols[0].Y, 1, cols[0].Height),
		container:   rows[0],
	}
	s.panes.addDivider(div)

	leftBox := style.NewStyle().Border(style.BorderRounded).BorderForeground(cell.ColorHex("#00FFAA"))
	leftBox.Draw(f.Buffer, cols[0], "")
	drawBorderTitle(f.Buffer, cols[0], " Settings & Operating Modes ", cell.ColorHex("#00FFAA"))
	s.lastArea = cols[0].Inset(1, 1)
	if !s.lastArea.IsEmpty() {
		s.table.Draw(f.Buffer, s.lastArea)
	}

	rightBox := style.NewStyle().Border(style.BorderRounded).BorderForeground(cell.ColorHex("#7D56F4"))
	rightBox.Draw(f.Buffer, cols[1], "")
	drawBorderTitle(f.Buffer, cols[1], " Inspector & Live Summary ", cell.ColorHex("#7D56F4"))
	rightInner := cols[1].Inset(1, 1)
	if !rightInner.IsEmpty() {
		s.renderInspector(f.Buffer, rightInner)
	}

	if s.panes.isDragging("settings_split") {
		drawDividerHighlight(f.Buffer, div)
	}

	footerText := " Space:Toggle | Enter:Edit | U:UpdSubs | T:Probe | W:Save | R:Reload | [/]:Split | 0:Reset | /:Omni"
	drawFooterBar(f.Buffer, rows[1], footerText)
}

func (s *settingsScreen) renderInspector(buf *buffer.Buffer, r buffer.Rect) {
	var lines []renderedLine
	add := func(text string, color cell.Color, bold bool) {
		for _, w := range wrapText(text, max(12, r.Width-2)) {
			lines = append(lines, renderedLine{text: w, color: color, bold: bold})
		}
	}

	if s.hasSnap {
		add("ACTIVE MODES", cell.ColorHex("#00D2FF"), true)
		add(fmt.Sprintf("  SysProxy: %-4s | TUN:  %s", onOffLabel(s.snapshot.SysProxy.Enabled), onOffLabel(s.snapshot.TUN.Enabled)), cell.ColorHex("#00FF88"), false)
		if s.snapshot.SysProxyError != "" {
			add("  SysProxy Err: "+s.snapshot.SysProxyError, cell.ColorHex("#FF5555"), false)
		}
		if s.snapshot.TUNError != "" {
			add("  TUN Err:      "+s.snapshot.TUNError, cell.ColorHex("#FF5555"), false)
		}
		add(fmt.Sprintf("  MITM:     %-4s | VCR:  %s", onOffLabel(s.snapshot.MITM.Enabled), emptyOrOff(s.snapshot.VCR.Mode)), cell.ColorHex("#00D2FF"), false)
		add(fmt.Sprintf("  Chaos:    %-4s | Def:  %s", onOffLabel(!s.snapshot.ChaosDisabled), emptyDash(s.snapshot.DefaultOutbound)), cell.ColorHex("#FFB86C"), false)
		autoCol := cell.ColorHex("#7A7A9A")
		if s.snapshot.AutostartEnabled {
			autoCol = cell.ColorHex("#00FF88")
		}
		add("  Autostart:"+checkboxLabel(s.snapshot.AutostartEnabled, s.snapshot.AutostartBackend), autoCol, false)
		if s.snapshot.AutostartTarget != "" && s.snapshot.AutostartEnabled {
			add("    Entry: "+s.snapshot.AutostartTarget, cell.ColorHex("#D0D0E0"), false)
		}
		if s.snapshot.AutostartError != "" {
			add("  Autostart Err: "+s.snapshot.AutostartError, cell.ColorHex("#FF5555"), false)
		}
		add("", cell.DefaultColor(), false)
		add("FILES & RUNTIME", cell.ColorHex("#00D2FF"), true)
		add("  Config:   "+emptyDash(s.snapshot.ConfigPath), cell.ColorHex("#D0D0E0"), false)
		if len(s.snapshot.AvailableConfigs) > 1 {
			add(fmt.Sprintf("  Available Configs: %d", len(s.snapshot.AvailableConfigs)), cell.ColorHex("#D0D0E0"), false)
		}
		add("  Override: "+emptyDash(s.snapshot.OverridePath), cell.ColorHex("#D0D0E0"), false)
		add("  Env File: "+emptyDash(s.snapshot.EnvPath), cell.ColorHex("#D0D0E0"), false)
		add("  Listen:   "+formatListenerSummary(s.snapshot.Listeners), cell.ColorHex("#D0D0E0"), false)
		if s.snapshot.LatencyTest.URL != "" {
			add("  ProbeURL: "+s.snapshot.LatencyTest.URL, cell.ColorHex("#D0D0E0"), false)
		}
		if len(s.snapshot.SubStatuses) > 0 {
			add("", cell.DefaultColor(), false)
			add("SUBSCRIPTIONS", cell.ColorHex("#00D2FF"), true)
			for _, st := range s.snapshot.SubStatuses {
				lbl := fmt.Sprintf("  %s (%d nodes)", st.Name, st.NodeCount)
				clr := cell.ColorHex("#00FF88")
				if st.LastError != "" {
					lbl = fmt.Sprintf("  %s: ERR %s", st.Name, st.LastError)
					clr = cell.ColorHex("#FF5555")
				} else if !st.Enabled {
					lbl = fmt.Sprintf("  %s (disabled)", st.Name)
					clr = cell.Color256(245)
				}
				add(lbl, clr, false)
			}
		}
	} else {
		add("Loading settings...", cell.Color256(245), false)
	}

	if item, ok := s.selectedItem(); ok {
		add("", cell.DefaultColor(), false)
		add("SELECTED SETTING", cell.ColorHex("#00FFAA"), true)
		add("  "+item.name, cell.ColorHex("#FFFFFF"), true)
		if s.hasSnap && item.value != nil {
			add("  Value: "+item.value(s.snapshot), cell.ColorHex("#00FFAA"), false)
		}
		add("  "+item.description, cell.ColorHex("#D0D0E0"), false)
		if s.hasSnap && item.id == "act_switch_config" {
			add("  Active Path: "+emptyDash(s.snapshot.ConfigPath), cell.ColorHex("#D0D0E0"), false)
			if len(s.snapshot.AvailableConfigs) > 0 {
				add("  Discovered:", cell.ColorHex("#00D2FF"), false)
				for _, cfg := range s.snapshot.AvailableConfigs {
					mark := "  "
					if cfg.Active || (s.snapshot.ConfigPath != "" && strings.EqualFold(cfg.Path, s.snapshot.ConfigPath)) {
						mark = "* "
					}
					add("  "+mark+cfg.Name+" -> "+cfg.Path, cell.ColorHex("#D0D0E0"), false)
				}
			}
		}
	}

	if s.errText != "" {
		add("", cell.DefaultColor(), false)
		add("ERROR: "+s.errText, cell.ColorHex("#FF5555"), true)
	} else if s.statusNote != "" {
		add("", cell.DefaultColor(), false)
		add("STATUS: "+s.statusNote, cell.ColorHex("#00FF88"), true)
	}

	maxW := max(1, r.Width-2)
	for i := 0; i < r.Height && i < len(lines); i++ {
		mod := cell.AttrNone
		if lines[i].bold {
			mod = cell.AttrBold
		}
		drawClippedLine(buf, r.X+1, r.Y+i, maxW, lines[i].text, lines[i].color, cell.DefaultColor(), mod)
	}
}

func formatListenerSummary(listeners []trectacore.ListenerConfig) string {
	if len(listeners) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(listeners))
	for _, ln := range listeners {
		if ln.Listen != "" {
			parts = append(parts, ln.Listen)
		}
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ", ")
}

func formatListenerSpecList(listeners []trectacore.ListenerConfig) string {
	parts := make([]string, 0, len(listeners))
	for _, ln := range listeners {
		t := emptyFallback(ln.Type, "mixed")
		n := emptyFallback(ln.Name, t)
		parts = append(parts, fmt.Sprintf("%s=%s@%s", n, t, ln.Listen))
	}
	return strings.Join(parts, ", ")
}

func parseListenerSpecList(raw string) ([]trectacore.ListenerConfig, error) {
	items := splitCSV(raw)
	if len(items) == 0 {
		return nil, fmt.Errorf("at least one listener is required")
	}
	out := make([]trectacore.ListenerConfig, 0, len(items))
	for i, item := range items {
		name := fmt.Sprintf("listener-%d", i+1)
		typ := "mixed"
		addr := item
		if lhs, rhs, ok := strings.Cut(item, "="); ok {
			if trimmed := strings.TrimSpace(lhs); trimmed != "" {
				name = trimmed
			}
			addr = strings.TrimSpace(rhs)
		}
		if tPart, aPart, ok := strings.Cut(addr, "@"); ok {
			if trimmed := strings.TrimSpace(tPart); trimmed != "" {
				typ = strings.ToLower(trimmed)
			}
			addr = strings.TrimSpace(aPart)
		}
		if addr == "" {
			return nil, fmt.Errorf("empty listener address in %q", item)
		}
		out = append(out, trectacore.ListenerConfig{
			Name:   name,
			Type:   typ,
			Listen: addr,
		})
	}
	return out, nil
}

func parseOptionalDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "0" || s == "0s" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid duration %q", raw)
	}
	return d, nil
}

func emptyFallback(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func sysProxySettingTitle() string {
	if runtime.GOOS == "linux" {
		return "Linux System Proxy (GNOME/KDE)"
	}
	return "Windows System Proxy"
}

func sysProxySettingDescription() string {
	if runtime.GOOS == "linux" {
		return "Toggles desktop system proxy via GNOME gsettings or KDE kioslaverc + writes ~/.config/trecta/proxy.env (no root required). Restored automatically on trecta shutdown."
	}
	return "Toggles WinINET system proxy in HKCU and broadcasts InternetSetOptionW immediately (no Admin required). Restored automatically on trecta shutdown."
}

func tunSettingTitle() string {
	if runtime.GOOS == "linux" {
		return "TUN Virtual Interface (Linux Netlink)"
	}
	return "TUN Virtual Interface (Wintun)"
}

func tunSettingDescription() string {
	if runtime.GOOS == "linux" {
		return "Starts or stops zero-CGO /dev/net/tun + Netlink + gVisor + Fake-IP (198.18.0.0/15) adapter live. Run `trecta tun install` once for rootless/sudo TUN setup."
	}
	return "Starts or stops the zero-CGO Wintun + gVisor + Fake-IP (198.18.0.0/15) adapter live. Requires Administrator privileges on Windows."
}
