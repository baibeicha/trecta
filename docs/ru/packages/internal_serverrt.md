# Пакет `internal/serverrt`

Путь импорта: `github.com/baibeicha/trecta/internal/serverrt`

Реализует облегчённый headless VPS рантайм для `trecta-server`, интегрируя `trectacore.Engine` с жизненным циклом `flecta`, `/healthz`, `/readyz`, `/metrics` и защищённым `POST /api/v1/reload`.

## Типы

### `Options`
Конфигурирует headless VPS рантайм (`ConfigPath`, `EnvPath`, `EnvExplicit`, `ListenAddr`, `ListenOverride`, `AdminAddr`, `AdminSet`, `AdminToken`, `AllowLocal`, `Config`, `Logger`).

### `Runner`
Управляет headless-движком `trectacore.Engine`, TCP-слушателями прокси, проверками здоровья и защищённым эндпоинтом перезагрузки.
Основные методы:
- `New(opts Options) (*Runner, error)`: Регистрирует `presets.DefaultRegistry()`, `presets.DefaultInboundRegistry()` и протоколы `xtransports`, затем инициализирует `trectacore.Engine`.
- `Init(ctx context.Context) error`: Открывает все настроенные слушатели прокси и запускает обработку трафика.
- `Close(ctx context.Context) error`: Закрывает слушатели и корректно останавливает движок.
- `HealthCheck(ctx context.Context) error`: Реализует `flecta` `lifecycle.Checker`.
- `RegisterHealthChecks(reg *health.Registry)`: Регистрирует проверки `"trecta"` и `"listeners"`.
- `Addrs() []string`: Возвращает адреса всех активных слушателей прокси.
- `ReloadConfig(cfg *trectacore.Config) error`: Атомарно валидирует и применяет `cfg`.
- `ReloadFromFile() error`: Обновляет удалённый конфиг (при наличии), `.env` и перезагружает `ConfigPath`.
- `Routes(router *web.Router)`: Регистрирует `adminAuthMiddleware` (если задан `AdminToken`) и `POST /api/v1/reload`.

### Внутренние типы
- `hookDeps`, `healthHook`.

## Функции

- `BuildApp(opts Options, extra ...any) (*flecta.App, error)`: Разрешает конфиг/`.env`, проверяет безопасность экспозиции Control API через `config.ResolveAdminAddrAndTLS` и `config.IsLoopbackListenAddr` (требуя `--admin-token`/`TRECTA_ADMIN_TOKEN` или `flecta.http.tls` для не-loopback адресов) и собирает `flecta.App`.
- `New(opts Options) (*Runner, error)`: Создаёт headless `Runner`.
- Внутренние функции: `newHealthHook`, `checkListenersHealth`, `serveListenerConfig`, `adminAuthMiddleware`.
