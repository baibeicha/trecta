package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/core/cell"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/style"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/window"
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/pipeline"
)

type fieldKind uint8

const (
	fieldText fieldKind = iota
	fieldBool
	fieldSelect
)

type formField struct {
	key     string
	label   string
	kind    fieldKind
	value   string
	boolVal bool
	options []string
	hint    string
	cursor  int
}

type formModal struct {
	window.BaseScreen

	title         string
	fields        []formField
	focused       int
	scroll        int
	errText       string
	onSubmit      func(vals map[string]formField) error
	onFieldChange func(changedKey string, fields []formField)
	extraBtnLabel string
	extraBtnBox   buffer.Rect
	onExtraAction func(m *formModal) tea.Cmd
	applyBox      buffer.Rect
	cancelBx      buffer.Rect
	fieldY        []int
}

func newFormModal(title string, fields []formField, onSubmit func(vals map[string]formField) error) *formModal {
	for i := range fields {
		fields[i].cursor = len([]rune(fields[i].value))
		if fields[i].kind == fieldSelect && len(fields[i].options) > 0 && fields[i].value == "" {
			fields[i].value = fields[i].options[0]
		}
	}
	return &formModal{
		title:    title,
		fields:   fields,
		onSubmit: onSubmit,
	}
}

func (m *formModal) Bounds(area buffer.Rect) buffer.Rect {
	if area.IsEmpty() {
		return buffer.Rect{}
	}
	w := clampInt(area.Width*82/100, min(54, area.Width), max(1, area.Width-4))
	desiredH := min(area.Height-2, len(m.fields)+7)
	h := clampInt(desiredH, min(12, area.Height), max(1, area.Height-2))
	x := area.X + (area.Width-w)/2
	y := area.Y + (area.Height-h)/2
	return buffer.NewRect(x, y, w, h)
}

func (m *formModal) BackdropDim() bool { return true }

func (m *formModal) Update(msg tea.Msg) (window.Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		if msg.Key.IsRelease() {
			return m, nil
		}
		switch msg.Key.Type {
		case input.KeyEsc:
			return m, window.CloseModal
		case input.KeyEnter:
			return m.submit()
		case input.KeyUp, input.KeyBacktab:
			m.moveFocus(-1)
			return m, nil
		case input.KeyDown, input.KeyTab:
			if msg.Key.HasShift() {
				m.moveFocus(-1)
			} else {
				m.moveFocus(1)
			}
			return m, nil
		}

		if msg.Key.Type == input.KeyRune && msg.Key.HasCtrl() && msg.Key.Rune == 's' {
			return m.submit()
		}
		if msg.Key.Type == input.KeyRune && msg.Key.HasCtrl() && msg.Key.Rune == 'p' && m.onExtraAction != nil {
			if cmd := m.onExtraAction(m); cmd != nil {
				return m, cmd
			}
			return m, nil
		}

		if m.focused < 0 || m.focused >= len(m.fields) {
			return m, nil
		}
		f := &m.fields[m.focused]
		switch f.kind {
		case fieldBool:
			if msg.Key.Type == input.KeySpace || msg.Key.Type == input.KeyLeft || msg.Key.Type == input.KeyRight ||
				(msg.Key.Type == input.KeyRune && (msg.Key.Rune == ' ' || msg.Key.Rune == 't')) {
				f.boolVal = !f.boolVal
			}
		case fieldSelect:
			if len(f.options) > 0 {
				idx := slices.Index(f.options, f.value)
				if idx < 0 {
					idx = 0
				}
				changed := false
				switch {
				case msg.Key.Type == input.KeyLeft || (msg.Key.Type == input.KeyRune && msg.Key.Rune == 'h'):
					f.value = f.options[(idx-1+len(f.options))%len(f.options)]
					changed = true
				case msg.Key.Type == input.KeyRight || msg.Key.Type == input.KeySpace || (msg.Key.Type == input.KeyRune && (msg.Key.Rune == ' ' || msg.Key.Rune == 'l')):
					f.value = f.options[(idx+1)%len(f.options)]
					changed = true
				}
				if changed && m.onFieldChange != nil {
					m.onFieldChange(f.key, m.fields)
				}
			}
		case fieldText:
			m.editTextField(f, msg.Key)
		}

	case tea.MouseMsg:
		if msg.Action == input.MousePress && msg.Button == input.MouseLeft {
			if !m.applyBox.IsEmpty() && m.applyBox.Contains(msg.X, msg.Y) {
				return m.submit()
			}
			if !m.cancelBx.IsEmpty() && m.cancelBx.Contains(msg.X, msg.Y) {
				return m, window.CloseModal
			}
			if !m.extraBtnBox.IsEmpty() && m.extraBtnBox.Contains(msg.X, msg.Y) && m.onExtraAction != nil {
				if cmd := m.onExtraAction(m); cmd != nil {
					return m, cmd
				}
				return m, nil
			}
			for i, fy := range m.fieldY {
				if msg.Y == fy {
					m.focused = i
					switch m.fields[i].kind {
					case fieldBool:
						m.fields[i].boolVal = !m.fields[i].boolVal
					case fieldSelect:
						opts := m.fields[i].options
						if len(opts) > 0 {
							idx := slices.Index(opts, m.fields[i].value)
							m.fields[i].value = opts[(idx+1)%len(opts)]
							if m.onFieldChange != nil {
								m.onFieldChange(m.fields[i].key, m.fields)
							}
						}
					case fieldText:
						m.fields[i].cursor = len([]rune(m.fields[i].value))
					}
					break
				}
			}
		} else if msg.Button == input.MouseWheelUp {
			m.moveFocus(-1)
		} else if msg.Button == input.MouseWheelDown {
			m.moveFocus(1)
		}
	}
	return m, nil
}

func (m *formModal) moveFocus(delta int) {
	if len(m.fields) == 0 {
		return
	}
	m.focused = (m.focused + delta + len(m.fields)) % len(m.fields)
}

func (m *formModal) editTextField(f *formField, k input.Key) {
	runes := []rune(f.value)
	f.cursor = clampInt(f.cursor, 0, len(runes))

	switch k.Type {
	case input.KeyLeft:
		f.cursor = max(0, f.cursor-1)
	case input.KeyRight:
		f.cursor = min(len(runes), f.cursor+1)
	case input.KeyHome:
		f.cursor = 0
	case input.KeyEnd:
		f.cursor = len(runes)
	case input.KeyBackspace:
		if f.cursor > 0 {
			runes = append(runes[:f.cursor-1], runes[f.cursor:]...)
			f.cursor--
			f.value = string(runes)
		}
	case input.KeyDelete:
		if f.cursor < len(runes) {
			runes = append(runes[:f.cursor], runes[f.cursor+1:]...)
			f.value = string(runes)
		}
	case input.KeySpace:
		runes = insertRune(runes, f.cursor, ' ')
		f.cursor++
		f.value = string(runes)
	case input.KeyRune:
		if k.HasCtrl() {
			switch k.Rune {
			case 'u':
				f.value = ""
				f.cursor = 0
			case 'a':
				f.cursor = 0
			case 'e':
				f.cursor = len(runes)
			}
			return
		}
		if k.HasAlt() || k.Rune == 0 {
			return
		}
		runes = insertRune(runes, f.cursor, k.Rune)
		f.cursor++
		f.value = string(runes)
	}
}

func insertRune(rs []rune, idx int, r rune) []rune {
	rs = append(rs, 0)
	copy(rs[idx+1:], rs[idx:])
	rs[idx] = r
	return rs
}

func (m *formModal) submit() (window.Screen, tea.Cmd) {
	if m.onSubmit == nil {
		return m, window.CloseModal
	}
	vals := make(map[string]formField, len(m.fields))
	for _, f := range m.fields {
		vals[f.key] = f
	}
	if err := m.onSubmit(vals); err != nil {
		m.errText = err.Error()
		return m, nil
	}
	return m, window.CloseModal
}

func (m *formModal) View(f *tea.Frame) {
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
		BorderForeground(cell.ColorHex("#00FFAA"))
	box.Draw(f.Buffer, area, "")
	drawBorderTitle(f.Buffer, area, m.title, cell.ColorHex("#00FFAA"), cell.Color256(235))

	inner := area.Inset(1, 1)
	if inner.IsEmpty() {
		return
	}

	reserveBottom := 2
	if m.errText != "" {
		reserveBottom = 3
	}
	fieldsH := max(1, inner.Height-reserveBottom)

	if m.focused < m.scroll {
		m.scroll = m.focused
	}
	if m.focused >= m.scroll+fieldsH {
		m.scroll = m.focused - fieldsH + 1
	}

	m.fieldY = make([]int, len(m.fields))
	for i := range m.fieldY {
		m.fieldY[i] = -1
	}

	const labelW = 19
	valW := max(12, inner.Width-labelW-3)

	for row := 0; row < fieldsH; row++ {
		idx := m.scroll + row
		if idx >= len(m.fields) {
			break
		}
		fld := m.fields[idx]
		y := inner.Y + row
		m.fieldY[idx] = y

		isFocused := idx == m.focused
		lblColor := cell.ColorHex("#00D2FF")
		valColor := cell.ColorHex("#D0D0E0")
		rowBg := cell.Color256(235)
		prefix := "  "
		if isFocused {
			prefix = "> "
			lblColor = cell.ColorHex("#00FFAA")
			rowBg = cell.Color256(236)
			f.Buffer.SetString(inner.X, y, strings.Repeat(" ", inner.Width), valColor, rowBg, 0)
		}

		lbl := fld.label + ":"
		if len(lbl) < labelW-2 {
			lbl += strings.Repeat(" ", labelW-2-len(lbl))
		}
		f.Buffer.SetString(inner.X, y, prefix+lbl, lblColor, rowBg, cell.AttrBold)

		var disp string
		switch fld.kind {
		case fieldBool:
			if fld.boolVal {
				disp = "[x] enabled (Space to toggle)"
			} else {
				disp = "[ ] disabled (Space to toggle)"
			}
		case fieldSelect:
			disp = fmt.Sprintf("< %s >  (Left/Right/Space)", fld.value)
		case fieldText:
			disp = formatEditableText(fld.value, fld.cursor, isFocused, valW, fld.hint)
		}
		if len([]rune(disp)) > valW {
			rs := []rune(disp)
			disp = string(rs[:valW])
		}
		f.Buffer.SetString(inner.X+labelW, y, disp, valColor, rowBg, 0)
	}

	if m.errText != "" && inner.Height >= 3 {
		errY := inner.Bottom() - 3
		errMsg := "Error: " + m.errText
		if len([]rune(errMsg)) > inner.Width-2 {
			errMsg = string([]rune(errMsg)[:max(1, inner.Width-2)])
		}
		f.Buffer.SetString(inner.X+1, errY, errMsg, cell.ColorHex("#FF5555"), cell.Color256(235), cell.AttrBold)
	}

	btnY := inner.Bottom() - 2
	if btnY >= inner.Y {
		applyText := "[ Apply & Reload ]"
		cancelText := "[ Cancel ]"
		m.applyBox = buffer.NewRect(inner.X+2, btnY, len(applyText), 1)
		m.cancelBx = buffer.NewRect(inner.X+4+len(applyText), btnY, len(cancelText), 1)
		f.Buffer.SetString(m.applyBox.X, btnY, applyText, cell.ColorHex("#00FFAA"), cell.Color256(236), cell.AttrBold)
		f.Buffer.SetString(m.cancelBx.X, btnY, cancelText, cell.ColorHex("#FFB86C"), cell.Color256(236), 0)
		m.extraBtnBox = buffer.Rect{}
		if m.extraBtnLabel != "" {
			extraX := m.cancelBx.Right() + 2
			if extraX+len(m.extraBtnLabel) <= inner.Right() {
				m.extraBtnBox = buffer.NewRect(extraX, btnY, len(m.extraBtnLabel), 1)
				f.Buffer.SetString(m.extraBtnBox.X, btnY, m.extraBtnLabel, cell.ColorHex("#00D2FF"), cell.Color256(236), cell.AttrBold)
			}
		}
	}

	hintY := inner.Bottom() - 1
	hint := " [Up/Down/Tab] Field | [Space/Click] Toggle | [Ctrl+U/A/E] Edit | [Enter] Apply | [Esc] Cancel"
	drawFooterBar(f.Buffer, buffer.NewRect(inner.X, hintY, inner.Width, 1), hint)
}

func formatEditableText(val string, cursor int, focused bool, maxW int, hint string) string {
	if val == "" && !focused && hint != "" {
		return "(" + hint + ")"
	}
	rs := []rune(val)
	if !focused {
		return val
	}
	cursor = clampInt(cursor, 0, len(rs))
	out := make([]rune, 0, len(rs)+1)
	out = append(out, rs[:cursor]...)
	out = append(out, '|')
	out = append(out, rs[cursor:]...)
	if len(out) > maxW && maxW > 3 {
		start := max(0, cursor-maxW/2)
		end := min(len(out), start+maxW)
		if end-start < maxW && start > 0 {
			start = max(0, end-maxW)
		}
		out = out[start:end]
	}
	return string(out)
}

func newSSRFEditModal(snap daemon.RoutesSnapshot, onSave func(daemon.RoutesSnapshot) error) *formModal {
	obNames := collectOutboundChoices(snap)
	def := snap.DefaultOutbound
	if def != "" && !slices.Contains(obNames, def) {
		obNames = append([]string{def}, obNames...)
	}
	fields := []formField{
		{key: "deny_private", label: "DenyPrivateNet", kind: fieldBool, boolVal: snap.SSRF.DenyPrivateNetworks},
		{key: "default_outbound", label: "DefaultOutbound", kind: fieldSelect, value: def, options: obNames},
		{key: "allow_cidrs", label: "AllowCIDRs", kind: fieldText, value: strings.Join(snap.SSRF.AllowCIDRs, ", "), hint: "e.g. 127.0.0.1/32, 10.0.0.0/8"},
		{key: "deny_cidrs", label: "DenyCIDRs", kind: fieldText, value: strings.Join(snap.SSRF.DenyCIDRs, ", "), hint: "e.g. 169.254.169.254/32"},
	}
	return newFormModal(" Edit SSRF & Default Policy ", fields, func(vals map[string]formField) error {
		next := snap
		next.SSRF.DenyPrivateNetworks = vals["deny_private"].boolVal
		next.DefaultOutbound = strings.TrimSpace(vals["default_outbound"].value)
		next.SSRF.AllowCIDRs = splitCSV(vals["allow_cidrs"].value)
		next.SSRF.DenyCIDRs = splitCSV(vals["deny_cidrs"].value)
		return onSave(next)
	})
}

type routePreset struct {
	name         string
	exactDomains []string
	domainSuffix []string
	geoIP        []string
	geoSite      []string
}

var routePresets = []routePreset{
	{name: "custom"},
	{
		name:    "BY + RU (GeoSite)",
		geoSite: []string{"by", "ru"},
	},
	{
		name:  "BY + RU (GeoIP)",
		geoIP: []string{"by", "ru"},
	},
	{
		name:         "BY + RU (DomainSuffix)",
		domainSuffix: []string{".by", ".ru", ".su", ".xn--p1ai", ".xn--90ais"},
	},
	{
		name:    "RU (GeoSite)",
		geoSite: []string{"ru"},
	},
	{
		name:  "RU (GeoIP)",
		geoIP: []string{"ru"},
	},
	{
		name:  "LAN / Private (GeoIP)",
		geoIP: []string{"private"},
	},
	{
		name:    "LAN / Local (GeoSite)",
		geoSite: []string{"private"},
	},
	{
		name:    "AI Services (GeoSite)",
		geoSite: []string{"openai", "ai"},
	},
	{
		name:    "YouTube (GeoSite)",
		geoSite: []string{"youtube"},
	},
	{
		name:    "Telegram (GeoSite)",
		geoSite: []string{"telegram"},
	},
	{
		name:    "GitHub (GeoSite)",
		geoSite: []string{"github"},
	},
	{
		name:    "Ads Block (GeoSite)",
		geoSite: []string{"ads"},
	},
	{
		name: "AI (DomainSuffix)",
		domainSuffix: []string{
			".openai.com", ".chatgpt.com", ".oaistatic.com", ".oaiusercontent.com",
			".anthropic.com", ".claude.ai",
			".gemini.google.com", ".generativelanguage.googleapis.com", ".aistudio.google.com",
			".perplexity.ai", ".x.ai", ".grok.com",
		},
	},
	{
		name: "Streaming (DomainSuffix)",
		domainSuffix: []string{
			".youtube.com", ".youtu.be", ".ytimg.com", ".googlevideo.com",
			".netflix.com", ".nflxvideo.net", ".twitch.tv", ".ttvnw.net",
			".spotify.com", ".scdn.co",
		},
	},
	{
		name: "Telegram / Discord (Dom)",
		domainSuffix: []string{
			".telegram.org", ".t.me", ".telegra.ph", ".tdesktop.com",
			".discord.com", ".discord.gg", ".discordapp.com", ".discordapp.net",
		},
	},
	{
		name: "GitHub / Dev (Domain)",
		domainSuffix: []string{
			".github.com", ".githubusercontent.com", ".githubassets.com",
			".gitlab.com", ".npmjs.org", ".pkg.go.dev", ".pypi.org",
			".crates.io", ".docker.io", ".stackoverflow.com",
		},
	},
}

func routePresetNames() []string {
	names := make([]string, len(routePresets))
	for i, p := range routePresets {
		names[i] = p.name
	}
	return names
}

func findRoutePreset(name string) (routePreset, bool) {
	for _, p := range routePresets {
		if p.name == name {
			return p, true
		}
	}
	return routePreset{}, false
}

func presetFieldCSV(p routePreset, key string) string {
	switch key {
	case "exact_domains":
		return strings.Join(p.exactDomains, ", ")
	case "domain_suffix":
		return strings.Join(p.domainSuffix, ", ")
	case "geoip":
		return strings.Join(p.geoIP, ", ")
	case "geosite":
		return strings.Join(p.geoSite, ", ")
	default:
		return ""
	}
}

func isPresetFieldValue(key, val string) bool {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return true
	}
	for _, p := range routePresets {
		if p.name == "custom" {
			continue
		}
		if trimmed == presetFieldCSV(p, key) {
			return true
		}
	}
	return false
}

func newRouteEditModal(isNew bool, r trectacore.RouteConfig, outboundChoices []string, onSave func(trectacore.RouteConfig) error) *formModal {
	return newRouteEditModalWithApps(isNew, r, outboundChoices, nil, onSave)
}

func newRouteEditModalWithApps(
	isNew bool,
	r trectacore.RouteConfig,
	outboundChoices []string,
	appPickerFn func(current []string, apply func([]string)) window.Modal,
	onSave func(trectacore.RouteConfig) error,
) *formModal {
	title := " Edit Routing Rule "
	if isNew {
		title = " Add Routing Rule "
	}
	choices := append([]string(nil), outboundChoices...)
	if r.Outbound != "" && !slices.Contains(choices, r.Outbound) {
		choices = append([]string{r.Outbound}, choices...)
	}
	if len(choices) == 0 {
		choices = []string{"direct", "block"}
	}
	outVal := r.Outbound
	if outVal == "" {
		outVal = choices[0]
	}

	fields := []formField{
		{key: "outbound", label: "Outbound", kind: fieldSelect, value: outVal, options: choices},
		{key: "preset", label: "Preset", kind: fieldSelect, value: "custom", options: routePresetNames()},
		{key: "process_names", label: "ProcessNames", kind: fieldText, value: strings.Join(r.Match.ProcessNames, ", "), hint: "e.g. chrome.exe, curl.exe"},
		{key: "subjects", label: "Subjects", kind: fieldText, value: strings.Join(r.Match.Subjects, ", "), hint: "e.g. work, socks"},
		{key: "exact_domains", label: "ExactDomains", kind: fieldText, value: strings.Join(r.Match.ExactDomains, ", "), hint: "e.g. api.ipify.org"},
		{key: "domain_suffix", label: "DomainSuffix", kind: fieldText, value: strings.Join(r.Match.DomainSuffix, ", "), hint: "e.g. .google.com, .ru"},
		{key: "geoip", label: "GeoIP (CSV)", kind: fieldText, value: strings.Join(r.Match.GeoIP, ", "), hint: "e.g. private, by, ru"},
		{key: "geosite", label: "GeoSite (CSV)", kind: fieldText, value: strings.Join(r.Match.GeoSite, ", "), hint: "e.g. youtube, github, ru"},
		{key: "domain_regex", label: "DomainRegex", kind: fieldText, value: strings.Join(r.Match.DomainRegex, ", "), hint: "e.g. ^.*\\.internal$"},
		{key: "url_regex", label: "URLRegex", kind: fieldText, value: strings.Join(r.Match.URLRegex, ", "), hint: "e.g. ^https://.*/api/v1/.*"},
		{key: "ports", label: "Ports", kind: fieldText, value: joinUint16(r.Match.Ports), hint: "e.g. 80, 443"},
		{key: "methods", label: "Methods", kind: fieldText, value: strings.Join(r.Match.Methods, ", "), hint: "e.g. GET, POST, CONNECT"},
		{key: "headers", label: "Headers", kind: fieldText, value: formatKVMap(r.Match.Headers), hint: "e.g. X-Env=staging"},
	}

	modal := newFormModal(title, fields, func(vals map[string]formField) error {
		ports, err := parseUint16CSV(vals["ports"].value)
		if err != nil {
			return err
		}
		hdrs, err := parseKVMap(vals["headers"].value)
		if err != nil {
			return err
		}
		next := r
		next.Outbound = strings.TrimSpace(vals["outbound"].value)
		if next.Outbound == "" {
			return fmt.Errorf("outbound is required")
		}
		exactVal := vals["exact_domains"].value
		suffixVal := vals["domain_suffix"].value
		geoIPVal := vals["geoip"].value
		geoSiteVal := vals["geosite"].value
		if presetName := vals["preset"].value; presetName != "" && presetName != "custom" {
			if p, ok := findRoutePreset(presetName); ok {
				if isPresetFieldValue("exact_domains", exactVal) {
					exactVal = presetFieldCSV(p, "exact_domains")
				}
				if isPresetFieldValue("domain_suffix", suffixVal) {
					suffixVal = presetFieldCSV(p, "domain_suffix")
				}
				if isPresetFieldValue("geoip", geoIPVal) {
					geoIPVal = presetFieldCSV(p, "geoip")
				}
				if isPresetFieldValue("geosite", geoSiteVal) {
					geoSiteVal = presetFieldCSV(p, "geosite")
				}
			}
		}
		next.Match.ProcessNames = splitCSV(vals["process_names"].value)
		next.Match.Subjects = splitCSV(vals["subjects"].value)
		next.Match.ExactDomains = splitCSV(exactVal)
		next.Match.DomainSuffix = splitCSV(suffixVal)
		next.Match.GeoIP = splitCSV(geoIPVal)
		next.Match.GeoSite = splitCSV(geoSiteVal)
		next.Match.DomainRegex = splitCSV(vals["domain_regex"].value)
		next.Match.URLRegex = splitCSV(vals["url_regex"].value)
		next.Match.Ports = ports
		next.Match.Methods = splitCSV(vals["methods"].value)
		next.Match.Headers = hdrs
		return onSave(next)
	})

	modal.onFieldChange = func(changedKey string, flds []formField) {
		if changedKey != "preset" {
			return
		}
		var presetVal string
		for _, f := range flds {
			if f.key == "preset" {
				presetVal = f.value
				break
			}
		}
		if presetVal == "" || presetVal == "custom" {
			return
		}
		p, ok := findRoutePreset(presetVal)
		if !ok {
			return
		}
		for i := range flds {
			switch flds[i].key {
			case "exact_domains", "domain_suffix", "geoip", "geosite":
				if isPresetFieldValue(flds[i].key, flds[i].value) {
					flds[i].value = presetFieldCSV(p, flds[i].key)
					flds[i].cursor = len([]rune(flds[i].value))
				}
			}
		}
	}

	if appPickerFn != nil {
		modal.extraBtnLabel = "[ Pick Apps (Ctrl+P) ]"
		modal.onExtraAction = func(fm *formModal) tea.Cmd {
			var current []string
			for _, f := range fm.fields {
				if f.key == "process_names" {
					current = splitCSV(f.value)
					break
				}
			}
			picker := appPickerFn(current, func(picked []string) {
				joined := strings.Join(picked, ", ")
				for i := range fm.fields {
					if fm.fields[i].key == "process_names" {
						fm.fields[i].value = joined
						fm.fields[i].cursor = len([]rune(joined))
						break
					}
				}
			})
			if picker == nil {
				return nil
			}
			return window.ShowModal(picker)
		}
	}

	return modal
}

func newQuickRuleFromEventModal(
	ev pipeline.TrafficEvent,
	outboundChoices []string,
	defaultTarget string,
	onSave func(trectacore.RouteConfig) error,
) *formModal {
	const (
		matchHostExact    = "Host (exact)"
		matchDomainSuffix = "Domain suffix (*.domain)"
		matchProcess      = "Process (app.exe)"
	)
	matchOptions := []string{matchHostExact, matchDomainSuffix, matchProcess}

	host := strings.TrimSpace(ev.Request.Host)
	proc := strings.TrimSpace(ev.Request.ProcessName)
	suffix := domainSuffixFromHost(host)

	defaultMatch := matchHostExact
	defaultPattern := host
	if defaultPattern == "" && proc != "" {
		defaultMatch = matchProcess
		defaultPattern = proc
	}

	choices := append([]string(nil), outboundChoices...)
	if !slices.Contains(choices, "block") {
		choices = append(choices, "block")
	}
	if !slices.Contains(choices, "direct") {
		choices = append(choices, "direct")
	}
	outVal := strings.TrimSpace(defaultTarget)
	if outVal != "" && !slices.Contains(choices, outVal) {
		choices = append([]string{outVal}, choices...)
	}
	if outVal == "" && len(choices) > 0 {
		outVal = choices[0]
	}

	fields := []formField{
		{key: "match_by", label: "MatchBy", kind: fieldSelect, value: defaultMatch, options: matchOptions},
		{key: "outbound", label: "Outbound", kind: fieldSelect, value: outVal, options: choices},
		{key: "pattern", label: "Pattern", kind: fieldText, value: defaultPattern, hint: "domain, .suffix, or process.exe"},
	}

	modal := newFormModal(" Quick Route / Block Rule ", fields, func(vals map[string]formField) error {
		pat := strings.TrimSpace(vals["pattern"].value)
		if pat == "" {
			return fmt.Errorf("pattern is required")
		}
		ob := strings.TrimSpace(vals["outbound"].value)
		if ob == "" {
			return fmt.Errorf("outbound is required")
		}
		var r trectacore.RouteConfig
		r.Outbound = ob
		switch vals["match_by"].value {
		case matchHostExact:
			r.Match.ExactDomains = []string{pat}
		case matchDomainSuffix:
			if !strings.HasPrefix(pat, ".") && strings.Contains(pat, ".") {
				pat = "." + pat
			}
			r.Match.DomainSuffix = []string{pat}
		case matchProcess:
			r.Match.ProcessNames = []string{pat}
		default:
			r.Match.ExactDomains = []string{pat}
		}
		return onSave(r)
	})

	modal.onFieldChange = func(changedKey string, flds []formField) {
		if changedKey != "match_by" {
			return
		}
		var matchBy string
		for _, f := range flds {
			if f.key == "match_by" {
				matchBy = f.value
				break
			}
		}
		for i := range flds {
			if flds[i].key != "pattern" {
				continue
			}
			cur := strings.TrimSpace(flds[i].value)
			if cur == "" || cur == host || cur == suffix || cur == proc {
				switch matchBy {
				case matchHostExact:
					flds[i].value = host
				case matchDomainSuffix:
					flds[i].value = suffix
				case matchProcess:
					flds[i].value = proc
				}
				flds[i].cursor = len([]rune(flds[i].value))
			}
			break
		}
	}

	return modal
}

func domainSuffixFromHost(host string) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return ""
	}
	parts := strings.Split(host, ".")
	if len(parts) <= 2 {
		return "." + host
	}
	return "." + strings.Join(parts[len(parts)-2:], ".")
}

func newOutboundEditModal(isNew bool, ob trectacore.OutboundConfig, onSave func(trectacore.OutboundConfig) error) *formModal {
	title := " Edit Outbound "
	if isNew {
		title = " Add Outbound "
	}
	types := []string{
		"http", "https", "socks5", "direct", "block", "chain", "pool",
		"trojan", "vless", "vless-reality", "shadowsocks", "ss2022", "ssh", "wireguard", "masque",
	}
	typ := strings.ToLower(strings.TrimSpace(ob.Type))
	if typ == "" {
		typ = "http"
	}
	if !slices.Contains(types, typ) {
		types = append(types, typ)
	}

	strategies := []string{"round-robin", "least-latency", "consistent-hash", "sticky-session"}
	strat := ""
	var members []string
	if ob.Pool != nil {
		strat = ob.Pool.Strategy
		members = ob.Pool.Members
	}
	if strat == "" {
		strat = strategies[0]
	}
	membersOrChain := members
	if typ == "chain" || len(ob.Chain) > 0 {
		membersOrChain = ob.Chain
	}

	fields := []formField{
		{key: "name", label: "Name", kind: fieldText, value: ob.Name, hint: "e.g. my-vless-1"},
		{key: "type", label: "Type", kind: fieldSelect, value: typ, options: types},
		{key: "addr", label: "Addr", kind: fieldText, value: ob.Addr, hint: "host:port for http/socks5/trojan/vless/ss/ssh/masque"},
		{key: "username", label: "Username", kind: fieldText, value: ob.Username, hint: "proxy or SSH username"},
		{key: "password", label: "Password", kind: fieldText, value: ob.Password, hint: "leave *** to keep existing"},
		{key: "transport", label: "Transport", kind: fieldText, value: ob.Transport, hint: "tcp/tls/ws/splithttp/udp/ip"},
		{key: "method", label: "Method", kind: fieldText, value: ob.Method, hint: "SS cipher e.g. aes-256-gcm, 2022-blake3-aes-256-gcm"},
		{key: "uuid", label: "UUID", kind: fieldText, value: ob.UUID, hint: "VLESS UUID (leave *** to keep existing)"},
		{key: "server_name", label: "ServerName", kind: fieldText, value: ob.ServerName, hint: "TLS/REALITY SNI"},
		{key: "public_key", label: "PublicKey", kind: fieldText, value: ob.PublicKey, hint: "REALITY or WireGuard peer public key"},
		{key: "private_key", label: "PrivateKey", kind: fieldText, value: ob.PrivateKey, hint: "WireGuard/SSH key (leave *** to keep existing)"},
		{key: "endpoint", label: "Endpoint", kind: fieldText, value: ob.Endpoint, hint: "WireGuard endpoint host:port"},
		{key: "local_ips", label: "LocalIPs", kind: fieldText, value: strings.Join(ob.LocalIPs, ", "), hint: "WireGuard interface CIDRs"},
		{key: "members", label: "Chain/Pool", kind: fieldText, value: strings.Join(membersOrChain, ", "), hint: "hop/member names for chain/pool"},
		{key: "strategy", label: "PoolStrategy", kind: fieldSelect, value: strat, options: strategies},
	}

	return newFormModal(title, fields, func(vals map[string]formField) error {
		name := strings.TrimSpace(vals["name"].value)
		if name == "" {
			return fmt.Errorf("outbound name is required")
		}
		selType := strings.TrimSpace(vals["type"].value)
		next := ob
		next.Name = name
		next.Type = selType
		next.Addr = strings.TrimSpace(vals["addr"].value)
		next.Username = strings.TrimSpace(vals["username"].value)
		next.Password = vals["password"].value
		next.Transport = strings.TrimSpace(vals["transport"].value)
		next.Method = strings.TrimSpace(vals["method"].value)
		next.UUID = strings.TrimSpace(vals["uuid"].value)
		next.ServerName = strings.TrimSpace(vals["server_name"].value)
		next.PublicKey = strings.TrimSpace(vals["public_key"].value)
		next.PrivateKey = vals["private_key"].value
		next.Endpoint = strings.TrimSpace(vals["endpoint"].value)
		next.LocalIPs = splitCSV(vals["local_ips"].value)

		list := splitCSV(vals["members"].value)
		next.Chain = nil
		next.Pool = nil
		switch selType {
		case "chain":
			next.Chain = list
		case "pool":
			prevPool := ob.Pool
			if prevPool == nil {
				prevPool = &trectacore.PoolConfig{}
			}
			cp := *prevPool
			cp.Strategy = vals["strategy"].value
			cp.Members = list
			next.Pool = &cp
		}
		return onSave(next)
	})
}

func collectOutboundChoices(snap daemon.RoutesSnapshot) []string {
	out := make([]string, 0, len(snap.Outbounds)+1)
	for _, ob := range snap.Outbounds {
		if ob.Name != "" && !slices.Contains(out, ob.Name) {
			out = append(out, ob.Name)
		}
	}
	if !slices.Contains(out, "block") {
		out = append(out, "block")
	}
	if len(out) == 0 {
		out = append(out, "direct", "block")
	}
	return out
}

func splitCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func joinUint16(nums []uint16) string {
	if len(nums) == 0 {
		return ""
	}
	parts := make([]string, len(nums))
	for i, n := range nums {
		parts[i] = strconv.FormatUint(uint64(n), 10)
	}
	return strings.Join(parts, ", ")
}

func parseUint16CSV(raw string) ([]uint16, error) {
	parts := splitCSV(raw)
	if len(parts) == 0 {
		return nil, nil
	}
	out := make([]uint16, 0, len(parts))
	for _, p := range parts {
		v, err := strconv.ParseUint(p, 10, 16)
		if err != nil {
			return nil, fmt.Errorf("invalid port %q", p)
		}
		out = append(out, uint16(v))
	}
	return out, nil
}

func formatKVMap(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	parts := make([]string, 0, len(m))
	for k, v := range m {
		parts = append(parts, k+"="+v)
	}
	slices.Sort(parts)
	return strings.Join(parts, ", ")
}

func parseKVMap(raw string) (map[string]string, error) {
	parts := splitCSV(raw)
	if len(parts) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(parts))
	for _, p := range parts {
		k, v, ok := strings.Cut(p, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("expected Key=Value in %q", p)
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out, nil
}
