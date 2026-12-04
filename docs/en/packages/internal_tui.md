# Package `internal/tui`

Import path: `github.com/baibeicha/trecta/internal/tui`

Implements the interactive terminal dashboard for `trecta` powered by `flecta/goatui`.

## Constants

- `TabTraffic = "traffic"` (and sibling tab constants)
- Layout & diagram constants: `diagramRuleW`, `dirN`, `prioNone`, `defaultSSRFHeight`, `defaultMaxTrafficEvents`, `defaultProxiesLeftPct`, `defaultRulesLeftPct`, `defaultSettingsLeftPct`, `defaultShareLeftPct`, `minTableColWidth`.

## Variables

- `colCyan` (and palette color variables)
- `routePresets`: Built-in route preset definitions.

## Interfaces

- `DataSource`: Abstracts direct in-process daemon access (`DirectSource`) vs HTTP Control API access (`RemoteSource`).
- Unexported: `healthCheckRegistrar`, `logBufferSetter`.

## Types

- `Dashboard`: Main GoatUI dashboard (`NewDashboard`, `NewDirectDashboard`).
- `DirectSource` (`NewDirectSource`): In-process `DataSource` backed by `*daemon.Daemon` and `*events.Bus`.
- `RemoteSource` (`NewRemoteSource`): HTTP `DataSource` backed by `controlURL`.
- `BackendHealthHookDeps`, `BackendHealthRegistrar` (`NewBackendHealthRegistrar`).
- Screens & views: `trafficScreen`, `routesScreen`, `proxiesViewState`, `rulesViewState`, `diagramView`, `settingsScreen`, `shareScreen`, `tabRouterScreen`.
- Modals: `detailModal`, `formModal`, `appPickerModal`, `omnibarModal`, `shareModal`.
- Tables & layout: `resizableTable`, `paneDivider`, `paneLayout`, `doubleClickTracker`.

## Functions

- `Run(controlURL string, opts ...fgui.Option) error`: Launches the standalone GoatUI dashboard connected to `controlURL`.
- Formatting, parsing, and rendering helpers: `buildEventCURL`, `matchesTrafficFilter`, `qrArtLines`, `copyToClipboard`, `formatMatchSummary`, `summarizeRouteMatch`, `summarizeRuleMatch`, `buildSettingRows`, `findRoutePreset`, `routePresetNames`.
