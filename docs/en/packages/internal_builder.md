# Package `internal/builder`

Import path: `github.com/baibeicha/trecta/internal/builder`

Deduplicates, probes, and groups proxy candidates into a structured `trectacore` configuration.

## Constants

- `defaultPrefix = "pub:"`, `defaultGroupBy = "auto"`, `maxTopNodes = 10`
- `defaultProbeConcurrency = 32`, `defaultProbeTimeout = 4 * time.Second`, `defaultProbeTestURL = "https://www.gstatic.com/generate_204"`, `defaultMaxLatency = 1500 * time.Millisecond`, `autoPrecheckThreshold = 100`

## Types

### `BuildResult`
Holds the generated public outbounds, auto-managed pools, and optional starter route groups/profiles ready for YAML merging.
Fields: `Prefix string`, `PublicNodes []TestedCandidate`, `Pools []trectacore.OutboundConfig`, `AutoPoolNames []string`, `GeneratedPersonal bool`, `RouteGroups []trectacore.RouteGroupConfig`, `RuleProfiles []trectacore.RuleProfileConfig`, `ActiveRuleProfile string`, `DefaultOutbound string`, `SeededRules bool`.

### `GroupOptions`
Controls outbound naming, pool hierarchy generation, and starter route group seeding.
Fields: `Prefix string`, `GroupBy string` (`"auto" | "protocol" | "source" | "both"`), `WithRules bool`, `DefaultToProxy bool`, `TestURL string`, `CustomRules *RulesTemplate`.
Methods: `withDefaults() GroupOptions`.

### `ProbeOptions`
Controls concurrent health probing and latency filtering.
Fields: `Concurrency int`, `Timeout time.Duration`, `TestURL string`, `MaxLatency time.Duration`, `TopN int`, `SkipCheck bool`, `PrecheckTCP bool`.
Methods: `withDefaults() ProbeOptions`.

### `ProbeSummary`
Reports counts and surviving candidates from `ProbeCandidates`.
Fields: `TotalParsed int`, `DedupRemoved int`, `ProbeFailed int`, `SlowRemoved int`, `TruncatedByTop int`, `Kept []TestedCandidate`.

### `RulesTemplate`
Defines reusable route groups and rule profiles loaded from an external YAML file.
Fields: `RouteGroups []trectacore.RouteGroupConfig`, `RuleProfiles []trectacore.RuleProfileConfig`, `ActiveRuleProfile string`, `DefaultOutbound string`.

### `TestedCandidate`
Pairs a `sub.LoadedCandidate` with its measured probe result.
Fields: `Candidate sub.LoadedCandidate`, `Result trectacore.ProbeResult`, `LatencyMS int64`.

## Functions

- `Build(existing *trectacore.Config, kept []TestedCandidate, opts GroupOptions) *BuildResult`: Assigns unique managed names, constructs the pool hierarchy while preserving manual/personal outbounds, and optionally seeds starter `RouteGroups` and `RuleProfiles`.
- `CanonicalKey(ob trectacore.OutboundConfig) string`: Returns a normalized identity key for deduplication.
- `Deduplicate(candidates []sub.LoadedCandidate) (kept []sub.LoadedCandidate, dropped int)`: Collapses candidates with identical `CanonicalKey`.
- `IsAutoPoolName(name string) bool`: Reports whether `name` is an auto-generated pool name managed by `builder`.
- `ProbeCandidates(ctx context.Context, candidates []sub.LoadedCandidate, opts ProbeOptions) ProbeSummary`: Runs optional TCP pre-screen and concurrent HTTP probing, filters failed/slow nodes, sorts by latency, and truncates to `TopN`.
- Unexported helpers: `assignManagedName`, `candidateName`, `containsString`, `defaultRouteGroups`, `defaultRuleProfiles`, `fingerprintRank`, `isBetterCandidate`, `isGenericNodeName`, `normalizeTransport`, `precheckTCPCandidates`, `runConcurrentProbe`, `sanitizeIdentifier`, `transportRank`.
