# Пакет `internal/tui`

Путь импорта: `github.com/baibeicha/trecta/internal/tui`

Реализует интерактивный терминальный дашборд `trecta` на базе `flecta/goatui`.

## Константы

- `TabTraffic = "traffic"` (и константы остальных вкладок)
- Константы разметки и диаграммы: `diagramRuleW`, `dirN`, `prioNone`, `defaultSSRFHeight`, `defaultMaxTrafficEvents`, `defaultProxiesLeftPct`, `defaultRulesLeftPct`, `defaultSettingsLeftPct`, `defaultShareLeftPct`, `minTableColWidth`.

## Переменные

- `colCyan` (и цвета палитры)
- `routePresets`: Встроенные пресеты маршрутов.

## Интерфейсы

- `DataSource`: Абстрагирует прямой доступ к демону (`DirectSource`) и удалённый доступ через Control API (`RemoteSource`).
- Внутренние: `healthCheckRegistrar`, `logBufferSetter`.

## Типы

- `Dashboard`: Главный дашборд GoatUI (`NewDashboard`, `NewDirectDashboard`).
- `DirectSource` (`NewDirectSource`): Внутрипроцессный `DataSource` поверх `*daemon.Daemon` и `*events.Bus`.
- `RemoteSource` (`NewRemoteSource`): HTTP `DataSource` для `controlURL`.
- `BackendHealthHookDeps`, `BackendHealthRegistrar` (`NewBackendHealthRegistrar`).
- Экраны и представления: `trafficScreen`, `routesScreen`, `proxiesViewState`, `rulesViewState`, `diagramView`, `settingsScreen`, `shareScreen`, `tabRouterScreen`.
- Модальные окна: `detailModal`, `formModal`, `appPickerModal`, `omnibarModal`, `shareModal`.
- Таблицы и разметка: `resizableTable`, `paneDivider`, `paneLayout`, `doubleClickTracker`.

## Функции

- `Run(controlURL string, opts ...fgui.Option) error`: Запускает автономный дашборд GoatUI с подключением к `controlURL`.
- Вспомогательные функции форматирования, парсинга и отрисовки: `buildEventCURL`, `matchesTrafficFilter`, `qrArtLines`, `copyToClipboard`, `formatMatchSummary`, `summarizeRouteMatch`, `summarizeRuleMatch`, `buildSettingRows`, `findRoutePreset`, `routePresetNames`.
