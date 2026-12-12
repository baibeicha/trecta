# Пакет `internal/config`

Путь импорта: `github.com/baibeicha/trecta/internal/config`

Загружает конфигурацию `trecta` и `flecta` из YAML/JSON-файлов и удалённых URL, разрешает адрес Control/Admin API и статус TLS (`admin.go`), управляет `.env`, sidecar-переопределениями `.routes.json` и слиянием YAML с сохранением AST.

## Константы

- `defaultRemoteFetchTimeout = 30 * time.Second`

## Переменные

- `defaultConfigCandidates = []string{"trecta.yaml", "trecta.yml", "config.yaml", "config.yml"}`

## Типы

- `ConfigEntry`, `DiagramNodePos`, `EnvPair`, `MergeOptions`, `RoutesOverride`.
- Внутренние структуры для генерации автономного YAML: `standaloneDNSSection`, `standaloneFlectaHTTP`, `standaloneFlectaSection`, `standaloneSSRFSection`, `standaloneTrectaDoc`, `standaloneTrectaSection`.

## Функции

- `DiscoverConfigs(activePath string) []ConfigEntry`
- `FlectaOptions(configPath string) []flecta.Option`
- `IsLoopbackListenAddr(addr string) bool`
- `IsRemoteURL(path string) bool`
- `Load(path string) (*trectacore.Config, error)`
- `LoadDiagramLayout(configPath string) map[string]DiagramNodePos`
- `LoadDotEnv(explicit, configPath string) (string, int, error)`
- `LoadRulesTemplate(path string) (*builder.RulesTemplate, error)`
- `MaterializeRemoteConfig(ctx context.Context, rawURL string, client *http.Client) (string, error)`
- `MergeAndWriteYAML(targetPath string, result *builder.BuildResult, opts MergeOptions) error`
- `OverridePath(configPath string) string`
- `ParseDotEnv(data []byte) ([]EnvPair, error)`
- `RefreshRemoteConfig(ctx context.Context, localPath string) (bool, error)`
- `RemoteSourceURL(localPath string) string`
- `RenderMergedYAML(targetPath string, result *builder.BuildResult, opts MergeOptions) (data []byte, existed bool, err error)`
- `ResolveAdminAddrAndTLS(adminAddr string, adminSet bool, cfg *trectacore.Config, resolvedPath string, hasConfig bool) (string, bool)` (`admin.go`)
- `ResolveDotEnv(explicit, configPath string) (string, bool)`
- `ResolvePath(explicit string) (string, bool)`
- `ResolveSource(ctx context.Context, explicit string) (localPath string, sourceLabel string, hasConfig bool, err error)`
- `SaveRoutesOverride(configPath string, ov RoutesOverride) error`
- Внутренние функции: `applyRoutesOverride`, `canonicalConfigKey`, `detectConfigFormatAndValidate`, `encodeDocument`, `findOrCreateMappingKey`, `findOrCreateSequenceKey`, `isConfigCandidate`, `isManagedOutboundName`, `isRegularFile`, `mappingScalarValue`, `mergeExistingYAMLBytes`, `parseDotEnvValue`, `parseDoubleQuotedEnvValue`, `remoteConfigCacheDir`, `remoteSourceSidecarPath`, `renderFreshYAML`, `setMappingValue`, `toYAMLNode`, `writeFileAtomic`.
