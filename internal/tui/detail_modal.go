package tui

import (
	"fmt"
	"net"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/core/cell"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/style"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/window"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/pipeline"
)

type detailField struct {
	label string
	value string
	color cell.Color
}

type renderedLine struct {
	text  string
	color cell.Color
	bold  bool
}

type detailModal struct {
	window.BaseScreen
	title      string
	fields     []detailField
	scroll     int
	lines      []renderedLine
	lastW      int
	onEdit     func() window.Modal
	curlText   string
	statusNote string
}

func newTrafficDetailModal(ev pipeline.TrafficEvent) *detailModal {
	status := "-"
	statusColor := cell.ColorHex("#D0D0E0")
	if ev.State == pipeline.EventStateOpen && ev.Error == "" && ev.BlockedReason == "" {
		status = "OPEN"
		statusColor = cell.ColorHex("#00D2FF")
	} else if ev.StatusCode > 0 {
		status = strconv.Itoa(ev.StatusCode)
		if ev.StatusCode >= 400 {
			statusColor = cell.ColorHex("#FFB86C")
		} else {
			statusColor = cell.ColorHex("#00FF88")
		}
	} else if ev.BlockedReason != "" {
		status = "BLOCKED"
		statusColor = cell.ColorHex("#FF5555")
	} else if ev.Error != "" {
		status = "ERROR"
		statusColor = cell.ColorHex("#FF5555")
	}

	startedAt := "-"
	if !ev.Request.StartedAt.IsZero() {
		startedAt = ev.Request.StartedAt.Format(time.RFC3339Nano)
	}

	fields := []detailField{
		{label: "ID", value: emptyDash(ev.Request.ID)},
		{label: "StartedAt", value: startedAt},
		{label: "Protocol", value: emptyDash(ev.Request.Protocol)},
		{label: "Method", value: emptyDash(ev.Request.Method)},
		{label: "Host:Port", value: fmt.Sprintf("%s:%d", ev.Request.Host, ev.Request.Port), color: cell.ColorHex("#00D2FF")},
		{label: "Path", value: emptyDash(ev.Request.Path)},
		{label: "TargetIP", value: emptyDash(ev.TargetIP)},
		{label: "ClientAddr", value: emptyDash(ev.Request.ClientAddr)},
		{label: "Process", value: formatProcess(ev.Request)},
		{label: "Subject ID", value: emptyDash(ev.Request.Subject.ID)},
		{label: "Subject Profile", value: emptyDash(ev.Request.Subject.Profile)},
		{label: "Subject Pool", value: emptyDash(ev.Request.Subject.Pool)},
		{label: "Subject StickyKey", value: emptyDash(ev.Request.Subject.StickyKey)},
		{label: "Subject Tags", value: formatTags(ev.Request.Subject.Tags)},
		{label: "Outbound", value: emptyDash(ev.Outbound), color: cell.ColorHex("#00FFAA")},
		{label: "StatusCode", value: status, color: statusColor},
		{label: "Duration", value: ev.Duration.String()},
		{label: "BytesIn", value: strconv.FormatInt(ev.BytesIn, 10)},
		{label: "BytesOut", value: strconv.FormatInt(ev.BytesOut, 10)},
		{label: "BlockedReason", value: emptyDash(ev.BlockedReason), color: cell.ColorHex("#FFB86C")},
		{label: "Error", value: emptyDash(ev.Error), color: cell.ColorHex("#FF5555")},
	}

	return &detailModal{
		title:    " Traffic Event Details ",
		fields:   fields,
		curlText: buildEventCURL(ev),
	}
}

func formatProcess(r pipeline.RequestMeta) string {
	if r.ProcessName == "" && r.ProcessPID == 0 {
		return "-"
	}
	if r.ProcessPath != "" {
		return fmt.Sprintf("%s (pid=%d) [%s]", r.ProcessName, r.ProcessPID, r.ProcessPath)
	}
	return fmt.Sprintf("%s (pid=%d)", r.ProcessName, r.ProcessPID)
}

func newOutboundDetailModal(ob trectacore.OutboundConfig, isDefault bool, onEdit ...func() window.Modal) *detailModal {
	name := ob.Name
	if isDefault {
		name += " (default)"
	}
	fields := []detailField{
		{label: "Name", value: emptyDash(name), color: cell.ColorHex("#00FFAA")},
		{label: "Type", value: emptyDash(ob.Type), color: cell.ColorHex("#00D2FF")},
		{label: "Addr", value: emptyDash(ob.Addr)},
		{label: "LocalAddr", value: emptyDash(ob.LocalAddr)},
		{label: "Username", value: emptyDash(ob.Username)},
		{label: "TLS", value: strconv.FormatBool(ob.TLS)},
		{label: "ServerName", value: emptyDash(ob.ServerName)},
		{label: "Chain Hops", value: joinOrDash(ob.Chain)},
	}
	if ob.Transport != "" {
		fields = append(fields, detailField{label: "Transport", value: ob.Transport})
	}
	if ob.Method != "" {
		fields = append(fields, detailField{label: "Method", value: ob.Method})
	}
	if ob.UUID != "" {
		fields = append(fields, detailField{label: "UUID", value: ob.UUID})
	}
	if ob.Flow != "" {
		fields = append(fields, detailField{label: "Flow", value: ob.Flow})
	}
	if ob.Fingerprint != "" {
		fields = append(fields, detailField{label: "Fingerprint", value: ob.Fingerprint})
	}
	if len(ob.ALPN) > 0 {
		fields = append(fields, detailField{label: "ALPN", value: strings.Join(ob.ALPN, ", ")})
	}
	if ob.PublicKey != "" {
		fields = append(fields, detailField{label: "PublicKey", value: ob.PublicKey})
	}
	if ob.Endpoint != "" {
		fields = append(fields, detailField{label: "Endpoint", value: ob.Endpoint})
	}
	if len(ob.LocalIPs) > 0 {
		fields = append(fields, detailField{label: "LocalIPs", value: strings.Join(ob.LocalIPs, ", ")})
	}
	if len(ob.DNSServers) > 0 {
		fields = append(fields, detailField{label: "DNS", value: strings.Join(ob.DNSServers, ", ")})
	}
	if ob.MTU > 0 {
		fields = append(fields, detailField{label: "MTU", value: strconv.Itoa(ob.MTU)})
	}
	if ob.Pool != nil {
		fields = append(fields,
			detailField{label: "Pool Strategy", value: emptyDash(ob.Pool.Strategy)},
			detailField{label: "Pool Members", value: strings.Join(ob.Pool.Members, ", ")},
			detailField{label: "FailThreshold", value: strconv.Itoa(ob.Pool.FailThreshold)},
			detailField{label: "Cooldown", value: ob.Pool.Cooldown.String()},
			detailField{label: "StickyTTL", value: ob.Pool.StickyTTL.String()},
		)
	}
	if ob.Graph != nil {
		fields = append(fields,
			detailField{label: "Graph Entry", value: emptyDash(ob.Graph.Entry)},
			detailField{label: "Graph Nodes", value: strconv.Itoa(len(ob.Graph.Nodes))},
		)
	}
	var editFn func() window.Modal
	if len(onEdit) > 0 {
		editFn = onEdit[0]
	}
	return &detailModal{
		title:  " Outbound Details ",
		fields: fields,
		onEdit: editFn,
	}
}

func newRouteDetailModal(idx int, r trectacore.RouteConfig, onEdit ...func() window.Modal) *detailModal {
	ports := "-"
	if len(r.Match.Ports) > 0 {
		ps := make([]string, 0, len(r.Match.Ports))
		for _, p := range r.Match.Ports {
			ps = append(ps, strconv.Itoa(int(p)))
		}
		ports = strings.Join(ps, ", ")
	}
	fields := []detailField{
		{label: "Rule #", value: strconv.Itoa(idx + 1)},
		{label: "Outbound", value: emptyDash(r.Outbound), color: cell.ColorHex("#00FFAA")},
		{label: "Next Node", value: emptyDash(r.Next)},
		{label: "Subjects", value: joinOrAny(r.Match.Subjects)},
		{label: "ProcessNames", value: joinOrDash(r.Match.ProcessNames)},
		{label: "ProcessPaths", value: joinOrDash(r.Match.ProcessPaths)},
		{label: "ExactDomains", value: joinOrDash(r.Match.ExactDomains), color: cell.ColorHex("#00D2FF")},
		{label: "DomainSuffix", value: joinOrDash(r.Match.DomainSuffix), color: cell.ColorHex("#00D2FF")},
		{label: "DomainKeywords", value: joinOrDash(r.Match.DomainKeywords)},
		{label: "DomainRegex", value: joinOrDash(r.Match.DomainRegex)},
		{label: "GeoIP", value: joinOrDash(r.Match.GeoIP), color: cell.ColorHex("#00D2FF")},
		{label: "GeoSite", value: joinOrDash(r.Match.GeoSite), color: cell.ColorHex("#00D2FF")},
		{label: "URLRegex", value: joinOrDash(r.Match.URLRegex)},
		{label: "PathPrefixes", value: joinOrDash(r.Match.PathPrefixes)},
		{label: "Ports", value: ports},
		{label: "Methods", value: joinOrAny(r.Match.Methods)},
		{label: "Headers", value: formatTags(r.Match.Headers)},
		{label: "DestCIDRs", value: joinOrDash(r.Match.DestCIDRs)},
		{label: "ClientCIDRs", value: joinOrDash(r.Match.ClientCIDRs)},
	}
	var editFn func() window.Modal
	if len(onEdit) > 0 {
		editFn = onEdit[0]
	}
	return &detailModal{
		title:  " Routing Rule Details ",
		fields: fields,
		onEdit: editFn,
	}
}

func (m *detailModal) Bounds(area buffer.Rect) buffer.Rect {
	if area.IsEmpty() {
		return buffer.Rect{}
	}
	w := clampInt(area.Width*85/100, min(50, area.Width), max(1, area.Width-4))
	h := clampInt(area.Height*80/100, min(14, area.Height), max(1, area.Height-2))
	x := area.X + (area.Width-w)/2
	y := area.Y + (area.Height-h)/2
	return buffer.NewRect(x, y, w, h)
}

func (m *detailModal) BackdropDim() bool {
	return true
}

func (m *detailModal) Update(msg tea.Msg) (window.Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		if msg.Key.IsRelease() {
			return m, nil
		}
		switch msg.Key.Type {
		case input.KeyEsc, input.KeyEnter:
			return m, window.CloseModal
		case input.KeyUp:
			m.scrollBy(-1)
		case input.KeyDown:
			m.scrollBy(1)
		case input.KeyPgUp:
			m.scrollBy(-10)
		case input.KeyPgDown:
			m.scrollBy(10)
		case input.KeyHome:
			m.scroll = 0
		case input.KeyEnd:
			m.scroll = len(m.lines)
		case input.KeyRune:
			switch msg.Key.Rune {
			case 'q':
				return m, window.CloseModal
			case 'e':
				if m.onEdit != nil {
					if next := m.onEdit(); next != nil {
						return m, window.ShowModal(next)
					}
				}
			case 'c':
				if m.curlText != "" {
					if err := copyToClipboard(m.curlText); err != nil {
						m.statusNote = "Clipboard err: " + err.Error()
					} else {
						m.statusNote = "Copied cURL to clipboard!"
					}
				}
			case 'k':
				m.scrollBy(-1)
			case 'j':
				m.scrollBy(1)
			case 'g':
				m.scroll = 0
			case 'G':
				m.scroll = len(m.lines)
			}
		}
	case tea.MouseMsg:
		if msg.Button == input.MouseWheelUp {
			m.scrollBy(-3)
		} else if msg.Button == input.MouseWheelDown {
			m.scrollBy(3)
		}
	}
	return m, nil
}

func (m *detailModal) scrollBy(delta int) {
	m.scroll += delta
	if m.scroll < 0 {
		m.scroll = 0
	}
}

func (m *detailModal) ensureLines(innerW int) {
	if innerW <= 0 || m.lastW == innerW {
		return
	}
	m.lastW = innerW
	m.lines = m.lines[:0]

	const labelW = 19
	valW := max(10, innerW-labelW-2)

	for _, f := range m.fields {
		c := f.color
		if c == (cell.Color{}) {
			c = cell.ColorHex("#D0D0E0")
		}
		wrapped := wrapText(f.value, valW)
		for i, part := range wrapped {
			prefix := strings.Repeat(" ", labelW)
			if i == 0 {
				lbl := f.label + ":"
				if len(lbl) < labelW {
					lbl += strings.Repeat(" ", labelW-len(lbl))
				}
				prefix = lbl
			}
			m.lines = append(m.lines, renderedLine{
				text:  prefix + part,
				color: c,
				bold:  i == 0,
			})
		}
	}
}

func (m *detailModal) View(f *tea.Frame) {
	area := frameArea(f)
	if area.IsEmpty() {
		return
	}

	blankRow := strings.Repeat(" ", area.Width)
	for y := area.Y; y < area.Bottom(); y++ {
		f.Buffer.SetString(area.X, y, blankRow, cell.ColorHex("#D0D0E0"), cell.Color256(235), 0)
	}

	box := style.NewStyle().
		Border(style.BorderRounded).
		BorderForeground(cell.ColorHex("#00D2FF"))
	box.Draw(f.Buffer, area, "")
	drawBorderTitle(f.Buffer, area, m.title, cell.ColorHex("#00D2FF"), cell.Color256(235))

	inner := area.Inset(1, 1)
	if inner.IsEmpty() {
		return
	}

	viewH := max(1, inner.Height-1)
	m.ensureLines(inner.Width)

	maxScroll := max(0, len(m.lines)-viewH)
	if m.scroll > maxScroll {
		m.scroll = maxScroll
	}

	for row := 0; row < viewH; row++ {
		idx := m.scroll + row
		if idx >= len(m.lines) {
			break
		}
		ln := m.lines[idx]
		drawClippedLine(f.Buffer, inner.X+1, inner.Y+row, max(1, inner.Width-2), ln.text, ln.color, cell.Color256(235), 0)
	}

	footerY := inner.Bottom() - 1
	extra := ""
	if m.onEdit != nil {
		extra += " | [E] Edit"
	}
	if m.curlText != "" {
		extra += " | [C] Copy cURL"
	}
	if m.statusNote != "" {
		extra += " | " + m.statusNote
	}
	hint := fmt.Sprintf(" [Up/Down/PgUp/PgDn] Scroll (%d/%d)%s | [Esc/Enter/Q] Close", min(m.scroll+viewH, len(m.lines)), len(m.lines), extra)
	drawFooterBar(f.Buffer, buffer.NewRect(inner.X, footerY, inner.Width, 1), hint)
}

func buildEventCURL(ev pipeline.TrafficEvent) string {
	host := ev.Request.Host
	if host == "" {
		return ""
	}
	scheme := "http"
	if ev.Request.Port == 443 || strings.EqualFold(ev.Request.Protocol, "connect") {
		scheme = "https"
	}
	path := ev.Request.Path
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	hostPort := host
	if (scheme == "http" && ev.Request.Port != 80) || (scheme == "https" && ev.Request.Port != 443) {
		if ev.Request.Port > 0 {
			hostPort = net.JoinHostPort(host, strconv.Itoa(int(ev.Request.Port)))
		}
	}
	method := strings.ToUpper(strings.TrimSpace(ev.Request.Method))
	if method == "" || method == "CONNECT" {
		method = "GET"
	}
	return fmt.Sprintf("curl -x http://127.0.0.1:8080 -X %s '%s://%s%s'", method, scheme, hostPort, path)
}

func copyToClipboard(text string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("clip")
	case "darwin":
		cmd = exec.Command("pbcopy")
	default:
		cmd = exec.Command("xclip", "-selection", "clipboard")
	}
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

func wrapText(s string, maxW int) []string {
	if maxW <= 0 || len(s) <= maxW {
		return []string{s}
	}
	var out []string
	for _, raw := range strings.Split(s, "\n") {
		if raw == "" {
			out = append(out, "")
			continue
		}
		for len(raw) > maxW {
			out = append(out, raw[:maxW])
			raw = raw[maxW:]
		}
		out = append(out, raw)
	}
	return out
}

func formatTags(tags map[string]string) string {
	if len(tags) == 0 {
		return "-"
	}
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%s", k, tags[k]))
	}
	return strings.Join(parts, ", ")
}

func joinOrDash(items []string) string {
	if len(items) == 0 {
		return "-"
	}
	return strings.Join(items, ", ")
}
