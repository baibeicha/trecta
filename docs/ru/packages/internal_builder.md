# Пакет `internal/builder`

Путь импорта: `github.com/baibeicha/trecta/internal/builder`

Дедуплицирует, тестирует задержку и группирует прокси-кандидаты в структурированную конфигурацию `trectacore`.

## Константы

- `defaultPrefix = "pub:"`, `defaultGroupBy = "auto"`, `maxTopNodes = 10`
- `defaultProbeConcurrency = 32`, `defaultProbeTimeout = 4 * time.Second`, `defaultProbeTestURL = "https://www.gstatic.com/generate_204"`, `defaultMaxLatency = 1500 * time.Millisecond`, `autoPrecheckThreshold = 100`

## Типы

### `BuildResult`
Содержит сгенерированные публичные outbounds, автоуправляемые пулы и стартовые группы маршрутов/профили.
Поля: `Prefix string`, `PublicNodes []TestedCandidate`, `Pools []trectacore.OutboundConfig`, `AutoPoolNames []string`, `GeneratedPersonal bool`, `RouteGroups []trectacore.RouteGroupConfig`, `RuleProfiles []trectacore.RuleProfileConfig`, `ActiveRuleProfile string`, `DefaultOutbound string`, `SeededRules bool`.

### `GroupOptions`
Управляет именованием, иерархией пулов и генерацией стартовых правил.
Поля: `Prefix string`, `GroupBy string` (`"auto" | "protocol" | "source" | "both"`), `WithRules bool`, `DefaultToProxy bool`, `TestURL string`, `CustomRules *RulesTemplate`.
Методы: `withDefaults()`.

### `ProbeOptions`
Управляет параллельным тестированием задержки и фильтрацией.
Поля: `Concurrency int`, `Timeout time.Duration`, `TestURL string`, `MaxLatency time.Duration`, `TopN int`, `SkipCheck bool`, `PrecheckTCP bool`.
Методы: `withDefaults()`.

### `ProbeSummary`
Сводка результатов `ProbeCandidates`.
Поля: `TotalParsed int`, `DedupRemoved int`, `ProbeFailed int`, `SlowRemoved int`, `TruncatedByTop int`, `Kept []TestedCandidate`.

### `RulesTemplate`
Определяет переиспользуемые группы маршрутов и профили правил из внешнего YAML.
Поля: `RouteGroups`, `RuleProfiles`, `ActiveRuleProfile`, `DefaultOutbound`.

### `TestedCandidate`
Связывает `sub.LoadedCandidate` с измеренным результатом проверки.
Поля: `Candidate sub.LoadedCandidate`, `Result trectacore.ProbeResult`, `LatencyMS int64`.

## Функции

- `Build(existing *trectacore.Config, kept []TestedCandidate, opts GroupOptions) *BuildResult`: Назначает уникальные имена, строит иерархию пулов и опционально добавляет стартовые `RouteGroups` и `RuleProfiles`.
- `CanonicalKey(ob trectacore.OutboundConfig) string`: Возвращает нормализованный ключ идентичности для дедупликации.
- `Deduplicate(candidates []sub.LoadedCandidate) (kept []sub.LoadedCandidate, dropped int)`: Удаляет дубликаты по `CanonicalKey`.
- `IsAutoPoolName(name string) bool`: Проверяет, является ли имя автоуправляемым пулом `builder`.
- `ProbeCandidates(ctx context.Context, candidates []sub.LoadedCandidate, opts ProbeOptions) ProbeSummary`: Выполняет опциональный TCP pre-screen, параллельный HTTP-зонд, фильтрацию и сортировку по задержке.
- Внутренние функции: `assignManagedName`, `candidateName`, `containsString`, `defaultRouteGroups`, `defaultRuleProfiles`, `fingerprintRank`, `isBetterCandidate`, `isGenericNodeName`, `normalizeTransport`, `precheckTCPCandidates`, `runConcurrentProbe`, `sanitizeIdentifier`, `transportRank`.
