package builder

import (
	"context"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/baibeicha/trecta/internal/sub"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/presets"
	"github.com/baibeicha/trectacore/transport"
	"github.com/baibeicha/trectacore/xtransports"
)

const (
	defaultProbeConcurrency = 32
	defaultProbeTimeout     = 4 * time.Second
	defaultProbeTestURL     = "https://www.gstatic.com/generate_204"
	defaultMaxLatency       = 1500 * time.Millisecond
	autoPrecheckThreshold   = 100
)

// ProbeOptions controls concurrent health probing and latency filtering.
type ProbeOptions struct {
	Concurrency int
	Timeout     time.Duration
	TestURL     string
	MaxLatency  time.Duration
	TopN        int
	SkipCheck   bool
	PrecheckTCP bool
}

// TestedCandidate pairs a LoadedCandidate with its measured probe result.
type TestedCandidate struct {
	Candidate sub.LoadedCandidate
	Result    trectacore.ProbeResult
	LatencyMS int64
}

// ProbeSummary reports counts and surviving candidates from ProbeCandidates.
type ProbeSummary struct {
	TotalParsed    int
	DedupRemoved   int
	ProbeFailed    int
	SlowRemoved    int
	TruncatedByTop int
	Kept           []TestedCandidate
}

func (o ProbeOptions) withDefaults() ProbeOptions {
	if o.Concurrency <= 0 {
		o.Concurrency = defaultProbeConcurrency
	}
	if o.Timeout <= 0 {
		o.Timeout = defaultProbeTimeout
	}
	if strings.TrimSpace(o.TestURL) == "" {
		o.TestURL = defaultProbeTestURL
	}
	if o.MaxLatency <= 0 {
		o.MaxLatency = defaultMaxLatency
	}
	return o
}

// ProbeCandidates runs an optional fast TCP dial pre-screen followed by a
// concurrent HTTP probe through trectacore.ProbeOutboundConfig, filters out
// failed or slow nodes, sorts survivors by ascending latency, and optionally
// truncates to TopN.
func ProbeCandidates(ctx context.Context, candidates []sub.LoadedCandidate, opts ProbeOptions) ProbeSummary {
	if ctx == nil {
		ctx = context.Background()
	}
	opts = opts.withDefaults()

	summary := ProbeSummary{
		TotalParsed: len(candidates),
	}
	if len(candidates) == 0 {
		return summary
	}

	if opts.SkipCheck {
		kept := make([]TestedCandidate, 0, len(candidates))
		for _, c := range candidates {
			kept = append(kept, TestedCandidate{
				Candidate: c,
				Result: trectacore.ProbeResult{
					Outbound: c.Outbound.Name,
					Type:     c.Outbound.Type,
					OK:       true,
				},
			})
		}
		if opts.TopN > 0 && len(kept) > opts.TopN {
			summary.TruncatedByTop = len(kept) - opts.TopN
			kept = kept[:opts.TopN]
		}
		summary.Kept = kept
		return summary
	}

	stage2 := candidates
	if opts.PrecheckTCP || len(candidates) > autoPrecheckThreshold {
		var preFailed int
		stage2, preFailed = precheckTCPCandidates(ctx, candidates, opts.Concurrency, opts.Timeout)
		summary.ProbeFailed += preFailed
	}

	if len(stage2) == 0 {
		return summary
	}

	reg := presets.DefaultRegistry()
	xtransports.RegisterAll(reg)

	results := runConcurrentProbe(ctx, reg, stage2, opts)
	maxMS := opts.MaxLatency.Milliseconds()

	var kept []TestedCandidate
	for _, tc := range results {
		if !tc.Result.OK {
			summary.ProbeFailed++
			continue
		}
		if tc.LatencyMS > maxMS {
			summary.SlowRemoved++
			continue
		}
		kept = append(kept, tc)
	}

	sort.Slice(kept, func(i, j int) bool {
		if kept[i].LatencyMS != kept[j].LatencyMS {
			return kept[i].LatencyMS < kept[j].LatencyMS
		}
		return kept[i].Candidate.Outbound.Name < kept[j].Candidate.Outbound.Name
	})

	if opts.TopN > 0 && len(kept) > opts.TopN {
		summary.TruncatedByTop = len(kept) - opts.TopN
		kept = kept[:opts.TopN]
	}

	summary.Kept = kept
	return summary
}

func precheckTCPCandidates(ctx context.Context, candidates []sub.LoadedCandidate, concurrency int, timeout time.Duration) ([]sub.LoadedCandidate, int) {
	preTimeout := timeout
	if preTimeout > 1500*time.Millisecond {
		preTimeout = 1500 * time.Millisecond
	}
	if concurrency > len(candidates) {
		concurrency = len(candidates)
	}
	if concurrency < 1 {
		concurrency = 1
	}

	okFlags := make([]bool, len(candidates))
	jobs := make(chan int, len(candidates))
	for i := range candidates {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	dialer := &net.Dialer{Timeout: preTimeout}
	for w := 0; w < concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				ob := candidates[idx].Outbound
				typ := strings.ToLower(strings.TrimSpace(ob.Type))
				addr := strings.TrimSpace(ob.Addr)
				// Skip TCP pre-check for UDP-only or non-addr outbounds.
				if addr == "" || typ == "wireguard" || typ == "wg" || typ == "masque" || typ == "direct" || typ == "block" {
					okFlags[idx] = true
					continue
				}
				dctx, cancel := context.WithTimeout(ctx, preTimeout)
				conn, err := dialer.DialContext(dctx, "tcp", addr)
				cancel()
				if err == nil {
					_ = conn.Close()
					okFlags[idx] = true
				}
			}
		}()
	}
	wg.Wait()

	passed := make([]sub.LoadedCandidate, 0, len(candidates))
	failed := 0
	for i, ok := range okFlags {
		if ok {
			passed = append(passed, candidates[i])
		} else {
			failed++
		}
	}
	return passed, failed
}

func runConcurrentProbe(ctx context.Context, reg *transport.Registry, candidates []sub.LoadedCandidate, opts ProbeOptions) []TestedCandidate {
	concurrency := opts.Concurrency
	if concurrency > len(candidates) {
		concurrency = len(candidates)
	}
	if concurrency < 1 {
		concurrency = 1
	}

	out := make([]TestedCandidate, len(candidates))
	jobs := make(chan int, len(candidates))
	for i := range candidates {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for w := 0; w < concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				c := candidates[idx]
				res := trectacore.ProbeOutboundConfig(ctx, reg, c.Outbound, opts.TestURL, opts.Timeout)
				out[idx] = TestedCandidate{
					Candidate: c,
					Result:    res,
					LatencyMS: res.LatencyMS,
				}
			}
		}()
	}
	wg.Wait()
	return out
}
