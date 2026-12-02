package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/baibeicha/trecta/internal/sub"
	"github.com/baibeicha/trectacore"
)

// ProbeOverview aggregates the active exit probe, per-outbound latency map, and subscription states.
type ProbeOverview struct {
	Current       trectacore.ProbeResult            `json:"current"`
	Outbounds     map[string]trectacore.ProbeResult `json:"outbounds,omitempty"`
	Subscriptions []sub.Status                      `json:"subscriptions,omitempty"`
}

// ProbeVersion increments whenever probe metrics or subscription statuses change.
func (d *Daemon) ProbeVersion() uint64 {
	return d.probeVer.Load()
}

// ProbeInfo returns a thread-safe snapshot of current exit telemetry, outbound pings, and subscriptions.
func (d *Daemon) ProbeInfo() ProbeOverview {
	d.probeMu.RLock()
	cur := d.lastProbe
	obs := make(map[string]trectacore.ProbeResult, len(d.latencies))
	for k, v := range d.latencies {
		obs[k] = v
	}
	d.probeMu.RUnlock()

	return ProbeOverview{
		Current:       cur,
		Outbounds:     obs,
		Subscriptions: d.SubStatuses(),
	}
}

// ProbeNow actively measures RTT and optional exit Geo/IP through outboundName
// (or cfg.DefaultOutbound when empty) and stores the result.
func (d *Daemon) ProbeNow(ctx context.Context, outboundName string) trectacore.ProbeResult {
	cfg := d.Config()
	if cfg == nil {
		cfg = trectacore.DefaultConfig()
	}
	targetName := strings.TrimSpace(outboundName)
	if targetName == "" {
		targetName = cfg.DefaultOutbound
	}
	geoURL := cfg.LatencyTest.GeoURL
	if targetName == "block" {
		geoURL = ""
	}

	res := d.engine.ProbeOutbound(ctx, targetName, cfg.LatencyTest.URL, geoURL)
	d.probeMu.Lock()
	if d.latencies == nil {
		d.latencies = make(map[string]trectacore.ProbeResult)
	}
	if res.Outbound != "" {
		d.latencies[res.Outbound] = res
	}
	if strings.TrimSpace(outboundName) == "" || res.Outbound == cfg.DefaultOutbound {
		d.lastProbe = res
	}
	d.probeMu.Unlock()
	d.probeVer.Add(1)
	return res
}

// BenchmarkAll measures HTTP latency across all non-block outbounds in parallel
// and refreshes the active default outbound Geo/IP probe.
func (d *Daemon) BenchmarkAll(ctx context.Context) []trectacore.ProbeResult {
	cfg := d.Config()
	if cfg == nil {
		cfg = trectacore.DefaultConfig()
	}
	results := d.engine.BenchmarkOutbounds(ctx, cfg.LatencyTest.URL)

	var geoRes *trectacore.ProbeResult
	if strings.TrimSpace(cfg.LatencyTest.GeoURL) != "" && cfg.DefaultOutbound != "block" {
		r := d.engine.ProbeOutbound(ctx, cfg.DefaultOutbound, cfg.LatencyTest.URL, cfg.LatencyTest.GeoURL)
		geoRes = &r
	}

	d.probeMu.Lock()
	if d.latencies == nil {
		d.latencies = make(map[string]trectacore.ProbeResult)
	}
	for _, r := range results {
		if r.Outbound != "" {
			d.latencies[r.Outbound] = r
		}
		if r.Outbound == cfg.DefaultOutbound && geoRes == nil {
			d.lastProbe = r
		}
	}
	if geoRes != nil {
		if geoRes.Outbound != "" {
			d.latencies[geoRes.Outbound] = *geoRes
		}
		d.lastProbe = *geoRes
	}
	d.probeMu.Unlock()
	d.probeVer.Add(1)
	return results
}

func syncSubStatuses(prev []sub.Status, subs []trectacore.SubscriptionConfig) []sub.Status {
	prevMap := make(map[string]sub.Status, len(prev))
	for _, st := range prev {
		prevMap[st.Name] = st
	}
	out := make([]sub.Status, 0, len(subs))
	for _, sc := range subs {
		st := sub.Status{
			Name:           sc.Name,
			URL:            sc.URL,
			Enabled:        sc.Enabled,
			UpdateInterval: sc.UpdateInterval,
			TagPrefix:      sc.TagPrefix,
		}
		if old, ok := prevMap[sc.Name]; ok && old.URL == sc.URL {
			st.LastUpdated = old.LastUpdated
			st.LastError = old.LastError
			st.NodeCount = old.NodeCount
			st.Nodes = append([]string(nil), old.Nodes...)
		}
		out = append(out, st)
	}
	return out
}

// SubStatuses returns a copy of current subscription statuses.
func (d *Daemon) SubStatuses() []sub.Status {
	d.subMu.Lock()
	defer d.subMu.Unlock()
	out := make([]sub.Status, len(d.subStatuses))
	for i, st := range d.subStatuses {
		cp := st
		cp.Nodes = append([]string(nil), st.Nodes...)
		out[i] = cp
	}
	return out
}

// SetSubscriptions updates the active subscription list and optionally fetches enabled feeds now.
func (d *Daemon) SetSubscriptions(ctx context.Context, subs []trectacore.SubscriptionConfig, updateNow bool) ([]sub.Status, error) {
	base := d.Config()
	if base == nil {
		base = trectacore.DefaultConfig()
	}
	next := *base
	next.Subscriptions = append([]trectacore.SubscriptionConfig(nil), subs...)
	if err := next.Validate(); err != nil {
		return nil, err
	}
	if err := d.ReloadConfig(&next); err != nil {
		return nil, err
	}
	d.subMu.Lock()
	d.subStatuses = syncSubStatuses(d.subStatuses, next.Subscriptions)
	d.subMu.Unlock()
	d.probeVer.Add(1)
	d.wakeBackgroundLoop()

	if updateNow {
		return d.UpdateSubscriptions(ctx, "")
	}
	return d.SubStatuses(), nil
}

// UpdateSubscriptions downloads, parses, and merges matching subscriptions (or all enabled
// subscriptions when name is empty), reloading the engine when any outbounds update.
func (d *Daemon) UpdateSubscriptions(ctx context.Context, name string) ([]sub.Status, error) {
	cfg := d.Config()
	if cfg == nil {
		return nil, nil
	}
	name = strings.TrimSpace(name)
	targets := make([]trectacore.SubscriptionConfig, 0, len(cfg.Subscriptions))
	for _, sc := range cfg.Subscriptions {
		if name != "" {
			if sc.Name == name {
				targets = append(targets, sc)
			}
			continue
		}
		if sc.Enabled {
			targets = append(targets, sc)
		}
	}
	if name != "" && len(targets) == 0 {
		return d.SubStatuses(), fmt.Errorf("subscription %q not found", name)
	}
	if len(targets) == 0 {
		return d.SubStatuses(), nil
	}

	next := *cfg
	next.Outbounds = append([]trectacore.OutboundConfig(nil), cfg.Outbounds...)
	next.Routes = append([]trectacore.RouteConfig(nil), cfg.Routes...)
	next.Subscriptions = append([]trectacore.SubscriptionConfig(nil), cfg.Subscriptions...)

	var firstErr error
	updatedAny := false
	results := make(map[string]sub.Status, len(targets))

	for _, sc := range targets {
		st := sub.Status{
			Name:           sc.Name,
			URL:            sc.URL,
			Enabled:        sc.Enabled,
			UpdateInterval: sc.UpdateInterval,
			TagPrefix:      sc.TagPrefix,
		}
		raw, err := sub.FetchURL(ctx, d.subHTTPClient, sc.URL, sc.InsecureSkipVerify)
		if err != nil {
			st.LastError = err.Error()
			results[sc.Name] = st
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		parsed, err := sub.Parse(raw, "")
		if err != nil {
			st.LastError = err.Error()
			results[sc.Name] = st
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		names := sub.MergeOutboundsWithPrefix(&next, sc.Name, sc.TagPrefix, parsed.Outbounds)
		st.LastUpdated = time.Now()
		st.NodeCount = len(names)
		st.Nodes = names
		results[sc.Name] = st
		updatedAny = true
	}

	if updatedAny {
		if err := next.Validate(); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else if err := d.ReloadConfig(&next); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else {
			d.log.Info("subscriptions updated", "outbounds", len(next.Outbounds))
		}
	}

	d.subMu.Lock()
	d.subStatuses = syncSubStatuses(d.subStatuses, next.Subscriptions)
	for i := range d.subStatuses {
		if res, ok := results[d.subStatuses[i].Name]; ok {
			d.subStatuses[i] = res
		}
	}
	d.subMu.Unlock()
	d.probeVer.Add(1)
	d.configVer.Add(1)
	return d.SubStatuses(), firstErr
}

func (d *Daemon) wakeBackgroundLoop() {
	if d.subWakeCh == nil {
		return
	}
	select {
	case d.subWakeCh <- struct{}{}:
	default:
	}
}

func (d *Daemon) backgroundLoop(ctx context.Context) {
	// Wait briefly after listener/TUN startup before initial exit probe + subscription fetch.
	select {
	case <-ctx.Done():
		return
	case <-time.After(750 * time.Millisecond):
	}

	lastProbeAt := time.Time{}
	lastSubCheck := make(map[string]time.Time)
	lastGroupBench := make(map[string]time.Time)

	runOnce := func() {
		cfg := d.Config()
		if cfg == nil {
			return
		}
		now := time.Now()

		// 1. Auto-update enabled subscriptions whose UpdateInterval has elapsed (or initial run when interval > 0).
		for _, sc := range cfg.Subscriptions {
			if !sc.Enabled {
				continue
			}
			prevAt := lastSubCheck[sc.Name]
			if prevAt.IsZero() || (sc.UpdateInterval > 0 && now.Sub(prevAt) >= sc.UpdateInterval) {
				subCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
				_, _ = d.UpdateSubscriptions(subCtx, sc.Name)
				cancel()
				lastSubCheck[sc.Name] = time.Now()
			}
		}

		// 2. Periodic Latency/Geo probe on active DefaultOutbound.
		cfg = d.Config()
		if cfg == nil {
			return
		}
		probeInterval := cfg.LatencyTest.Interval
		if lastProbeAt.IsZero() || (probeInterval > 0 && now.Sub(lastProbeAt) >= probeInterval) {
			pCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			_ = d.ProbeNow(pCtx, "")
			cancel()
			lastProbeAt = time.Now()
		}

		// 3. Periodic BenchmarkGroup for url-test and fallback pool groups with Interval > 0.
		for _, ob := range cfg.Outbounds {
			if ob.Type != "pool" || ob.Pool == nil || ob.Pool.Interval <= 0 {
				continue
			}
			strategy := strings.ToLower(strings.TrimSpace(ob.Pool.Strategy))
			if strategy != "url-test" && strategy != "fallback" {
				continue
			}
			prevAt := lastGroupBench[ob.Name]
			if prevAt.IsZero() || now.Sub(prevAt) >= ob.Pool.Interval {
				timeout := 8 * time.Second
				if ob.Pool.Timeout > timeout {
					timeout = ob.Pool.Timeout + 2*time.Second
				}
				gCtx, cancel := context.WithTimeout(ctx, timeout)
				_, _ = d.BenchmarkGroup(gCtx, ob.Name)
				cancel()
				lastGroupBench[ob.Name] = time.Now()
			}
		}
	}

	runOnce()

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	var subWake <-chan struct{}
	if d.subWakeCh != nil {
		subWake = d.subWakeCh
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-subWake:
			// Trigger due subscriptions when configuration changes.
			cfg := d.Config()
			if cfg != nil {
				for _, sc := range cfg.Subscriptions {
					if sc.Enabled && !slices.ContainsFunc(d.SubStatuses(), func(st sub.Status) bool {
						return st.Name == sc.Name && !st.LastUpdated.IsZero()
					}) {
						delete(lastSubCheck, sc.Name)
					}
				}
			}
			runOnce()
		case <-ticker.C:
			runOnce()
		}
	}
}
