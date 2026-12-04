# Пакет `internal/daemon`

Путь импорта: `github.com/baibeicha/trecta/internal/daemon`

Интегрирует `trectacore.Engine` в жизненный цикл приложения `flecta`, шину событий и веб Control API.

## Типы

### `Daemon`
Оборачивает `trectacore.Engine` как компонент жизненного цикла `flecta` и `web.Routable`.
Основные методы: `New`, `Init`, `Start`, `Stop`, `Routes`, `Addr`, `Addrs`, `ActivateRuleProfile`, `ApplyRoutesUpdate`, `ApplySettingsUpdate`, `BenchmarkAll`, `ProbeOutbound`, `SwitchConfig`, `ReloadConfig`.

### `Options`
Конфигурирует сервис `Daemon`.

### Типы снимков и API
- `BackendHealthStatus`: Сводка готовности бэкенда и подсистем (`GET /api/v1/health`).
- `ProbeOverview`: Агрегирует активный зонд, задержки по outbounds и статусы подписок.
- `RoutesSnapshot`: Конфигурация маршрутизации, SSRF, outbounds и режимов (`GET /api/v1/routes`).
- `SettingsSnapshot`: Настройки и режимы, изменяемые на лету (`GET/POST /api/v1/settings`).
- Внутренние типы запросов: `connectionsQuery`, `logsQuery`.

## Функции

- Внутренние функции: `cloneDiagram`, `cloneGeoConfig`, `cloneRouteGroups`, `cloneRuleProfiles`, `collectTUNExcludeCIDRs`, `equalTUNConfig`, `exchangeToInteraction`, `extractHostFromTarget`, `isLoopbackRemoteAddr`, `listenerAddresses`, `pathParam`, `syncSubStatuses`.
