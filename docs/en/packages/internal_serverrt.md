# Package `internal/serverrt`

Import path: `github.com/baibeicha/trecta/internal/serverrt`

Implements the slim headless VPS runtime for `trecta-server`, integrating `trectacore.Engine` with `flecta` lifecycle, `/healthz`, `/readyz`, `/metrics`, and token-protected `POST /api/v1/reload`.

## Types

### `Options`
Configures the headless VPS server runtime (`ConfigPath`, `EnvPath`, `EnvExplicit`, `ListenAddr`, `ListenOverride`, `AdminAddr`, `AdminSet`, `AdminToken`, `AllowLocal`, `Config`, `Logger`).

### `Runner`
Manages the headless `trectacore.Engine`, TCP proxy listeners, health checks, and protected reload endpoint.
Key methods:
- `New(opts Options) (*Runner, error)`: Registers `presets.DefaultRegistry()`, `presets.DefaultInboundRegistry()`, and `xtransports` protocols, then initializes `trectacore.Engine`.
- `Init(ctx context.Context) error`: Binds all configured proxy listeners and starts serving traffic.
- `Close(ctx context.Context) error`: Closes listeners and gracefully drains the proxy engine.
- `HealthCheck(ctx context.Context) error`: Implements `flecta` `lifecycle.Checker`.
- `RegisterHealthChecks(reg *health.Registry)`: Registers `"trecta"` and `"listeners"` readiness checks.
- `Addrs() []string`: Returns all bound proxy listener addresses.
- `ReloadConfig(cfg *trectacore.Config) error`: Atomically validates and applies `cfg`.
- `ReloadFromFile() error`: Re-fetches remote config if applicable, reloads `.env`, and reloads `ConfigPath`.
- `Routes(router *web.Router)`: Registers `adminAuthMiddleware` (when `AdminToken` is set) and `POST /api/v1/reload`.

### Unexported Types
- `hookDeps`, `healthHook`.

## Functions

- `BuildApp(opts Options, extra ...any) (*flecta.App, error)`: Resolves config/`.env`, enforces `config.ResolveAdminAddrAndTLS` + `config.IsLoopbackListenAddr` security checks (requiring `--admin-token`/`TRECTA_ADMIN_TOKEN` or `flecta.http.tls` on non-loopback `--admin`), and builds the `flecta.App`.
- `New(opts Options) (*Runner, error)`: Constructs a headless `Runner`.
- Unexported helpers: `newHealthHook`, `checkListenersHealth`, `serveListenerConfig`, `adminAuthMiddleware`.
