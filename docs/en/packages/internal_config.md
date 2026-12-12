# Package `internal/config`

Import path: `github.com/baibeicha/trecta/internal/config`

Loads `trecta` and `flecta` configuration from YAML/JSON files and remote URLs, resolves Control/Admin API address and TLS state (`admin.go`), manages `.env` loading, sidecar `.routes.json` overrides, and AST-preserving YAML merges.

## Constants

- `defaultRemoteFetchTimeout = 30 * time.Second`

## Variables

- `defaultConfigCandidates = []string{"trecta.yaml", "trecta.yml", "config.yaml", "config.yml"}`

## Types

- `ConfigEntry`: `Name string`, `Path string`, `Active bool`.
- `DiagramNodePos`: `X int`, `Y int`.
- `EnvPair`: `Key string`, `Value string`.
- `MergeOptions`: `SourcePath string`, `Fresh bool`, `NoBackup bool`, `DryRun bool`.
- `RoutesOverride`: Non-secret runtime overrides (`Mode`, `DefaultOutbound`, `SSRF`, `Routes`, `RouteGroups`, `RuleProfiles`, `ActiveRuleProfile`, `Outbounds`, `Geo`, `DNS`, `MITM`, `VCR`, `TUN`, `SysProxy`, `LatencyTest`, `Subscriptions`, `Diagram`, `ChaosDisabled`, `DialTimeout`, `IdleTimeout`, `RingBufferSize`, `Listeners`).
- Unexported standalone YAML structs: `standaloneDNSSection`, `standaloneFlectaHTTP`, `standaloneFlectaSection`, `standaloneSSRFSection`, `standaloneTrectaDoc`, `standaloneTrectaSection`.

## Functions

- `DiscoverConfigs(activePath string) []ConfigEntry`: Scans candidate directories non-recursively for `trecta` config files.
- `FlectaOptions(configPath string) []flecta.Option`: Returns `flecta.New` options for `configPath`.
- `IsLoopbackListenAddr(addr string) bool`: Reports whether `addr` binds strictly to a loopback host (`localhost` or loopback IP).
- `IsRemoteURL(path string) bool`: Reports whether `path` is an HTTP or HTTPS URL.
- `Load(path string) (*trectacore.Config, error)`: Reads and validates `*trectacore.Config` from `path` (or `trectacore.DefaultConfig()` if empty).
- `LoadDiagramLayout(configPath string) map[string]DiagramNodePos`: Reads saved diagram coordinates from the sidecar override file.
- `LoadDotEnv(explicit, configPath string) (string, int, error)`: Resolves, parses, and exports `.env` variables.
- `LoadRulesTemplate(path string) (*builder.RulesTemplate, error)`: Reads reusable `route_groups` and `rule_profiles` from YAML.
- `MaterializeRemoteConfig(ctx context.Context, rawURL string, client *http.Client) (string, error)`: Downloads and caches a remote YAML/JSON config atomically with a `.source` sidecar.
- `MergeAndWriteYAML(targetPath string, result *builder.BuildResult, opts MergeOptions) error`: Merges `result` into `targetPath` using `yaml.Node` AST to preserve comments and `${ENV}` placeholders.
- `OverridePath(configPath string) string`: Returns the sidecar `.routes.json` override path.
- `ParseDotEnv(data []byte) ([]EnvPair, error)`: Parses dotenv-formatted bytes.
- `RefreshRemoteConfig(ctx context.Context, localPath string) (bool, error)`: Re-downloads `localPath` from its saved `.source` URL if remote.
- `RemoteSourceURL(localPath string) string`: Returns the original `http(s)` URL for a cached config, or `""`.
- `RenderMergedYAML(targetPath string, result *builder.BuildResult, opts MergeOptions) (data []byte, existed bool, err error)`: Produces merged YAML bytes without writing to disk.
- `ResolveAdminAddrAndTLS(adminAddr string, adminSet bool, cfg *trectacore.Config, resolvedPath string, hasConfig bool) (string, bool)`: Determines the effective Control/Admin API listen address and whether TLS (`flecta.http.tls` / `tls_cert` + `tls_key`) is enabled (`admin.go`).
- `ResolveDotEnv(explicit, configPath string) (string, bool)`: Locates `.env` file.
- `ResolvePath(explicit string) (string, bool)`: Resolves explicit or default local config path.
- `ResolveSource(ctx context.Context, explicit string) (localPath string, sourceLabel string, hasConfig bool, err error)`: Resolves local or remote config source.
- `SaveRoutesOverride(configPath string, ov RoutesOverride) error`: Writes non-secret routing overrides to the sidecar file.
- Unexported helpers: `applyRoutesOverride`, `canonicalConfigKey`, `detectConfigFormatAndValidate`, `encodeDocument`, `findOrCreateMappingKey`, `findOrCreateSequenceKey`, `isConfigCandidate`, `isManagedOutboundName`, `isRegularFile`, `mappingScalarValue`, `mergeExistingYAMLBytes`, `parseDotEnvValue`, `parseDoubleQuotedEnvValue`, `remoteConfigCacheDir`, `remoteSourceSidecarPath`, `renderFreshYAML`, `setMappingValue`, `toYAMLNode`, `writeFileAtomic`.
