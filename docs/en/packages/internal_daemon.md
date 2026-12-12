# Package `internal/daemon`

Import path: `github.com/baibeicha/trecta/internal/daemon`

Integrates `trectacore.Engine` into the `flecta` application lifecycle, event bus, and web Control API.

Key runtime details:
- Registers transport/inbound registries from `trectacore/presets` (`presets.DefaultRegistry()`, `presets.DefaultInboundRegistry()`, `presets.WithProcessAttribution()`) and `xtransports`.
- Wraps the SQLite VCR store with `corevcr.NewRedactingStore(sq)` on both initial startup and live settings reload so sensitive headers/credentials are redacted before persistence.
- Supports `AdminToken` (`--admin-token` / `TRECTA_ADMIN_TOKEN`) authentication on Control API routes.
- Corporate Egress Gateway (`internal/egress`) was extracted to the standalone `trecta-egress` repository.

## Types

### `Daemon`
Wraps `trectacore.Engine` as a `flecta` lifecycle component and `web.Routable`.
Key methods:
- `New(opts Options, bus *events.Bus, log *slog.Logger) (*Daemon, error)`
- `Init`, `Start`, `Stop`, `Routes`: Lifecycle and HTTP Control API registration.
- `Addr() string`, `Addrs() []string`: Bound proxy listener addresses.
- `ActivateRuleProfile(profileName string) error`
- `ApplyRoutesUpdate(patch RoutesSnapshot) error`
- `ApplySettingsUpdate(patch SettingsSnapshot) error`
- `BenchmarkAll(ctx context.Context) []trectacore.ProbeResult`
- `ProbeOutbound(ctx context.Context, name string) trectacore.ProbeResult`
- `SwitchConfig(ctx context.Context, path string) error`
- `ReloadConfig(ctx context.Context) error`

### `Options`
Configures the `Daemon` service.

### Snapshot & API Types
- `BackendHealthStatus`: Summarizes backend readiness and runtime subsystems via `GET /api/v1/health`.
- `ProbeOverview`: Aggregates active exit probe, per-outbound latency map, and subscription states.
- `RoutesSnapshot`: Routing, SSRF, outbound configuration, and runtime mode indicators (`GET /api/v1/routes`).
- `SettingsSnapshot`: Live-tunable modes and configuration values (`GET/POST /api/v1/settings`).
- Unexported query types: `connectionsQuery`, `logsQuery`.

## Functions

- Unexported helpers: `cloneDiagram`, `cloneGeoConfig`, `cloneRouteGroups`, `cloneRuleProfiles`, `collectTUNExcludeCIDRs`, `equalTUNConfig`, `exchangeToInteraction`, `extractHostFromTarget`, `isLoopbackRemoteAddr`, `listenerAddresses`, `pathParam`, `syncSubStatuses`.
