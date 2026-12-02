# trecta

Универсальный прокси-демон, CLI, интерактивный TUI (`flecta/goatui`) и Egress Gateway (`Apache-2.0`), построенный поверх сетевого ядра [`trectacore`](../trectacore) и микросервисного фреймворка [`flecta`](https://github.com/baibeicha/flecta).

## Команды CLI

```sh
# Запуск прокси-демона, Control API и интерактивного GoatUI-дашборда в одном процессе
go run ./cmd/trecta start --config trecta.yaml

# Headless-запуск прокси-демона и Control API (на базе flecta)
go run ./cmd/trecta serve --listen 127.0.0.1:8080 --admin 127.0.0.1:9091

# Запуск автономного GoatUI-монитора с подключением к Control API (HTTP + SSE)
go run ./cmd/trecta tui --admin http://127.0.0.1:9091

# Проверка YAML/JSON-конфигурации (по умолчанию ищет trecta.yaml / config.yaml)
go run ./cmd/trecta validate --config trecta.yaml

# Экспорт PAC-скрипта, URI-ссылок, QR-таблицы и QR полного конфига (TRECTA://C1/...)
go run ./cmd/trecta share --config trecta.yaml --qr --cols 2
go run ./cmd/trecta share --config trecta.yaml --qr --config-qr

# Управление подписками по URL, импорт конфигов и замер задержки / Exit IP / страны
go run ./cmd/trecta sub add --name my-sub --interval 1h https://example.com/sub.txt
go run ./cmd/trecta sub update
go run ./cmd/trecta import --save "TRECTA://C1/..."
go run ./cmd/trecta probe --all

# Проверка / автозагрузка wintun.dll (Windows TUN) и управление системным прокси / CA
go run ./cmd/trecta tun check
go run ./cmd/trecta sysproxy status
go run ./cmd/trecta ca path

# Версия
go run ./cmd/trecta version
```

### Возможности TUI (`flecta/goatui`)

- **Traffic**: карточка активного подключения (`Proxy`, `Exit IP`, `Country`, `Ping`), живой поток событий (`fgui.Bridge` в `start` или SSE `/api/v1/stream` в `tui`), навигация `j`/`k`/стрелки, фильтр `f`, тест задержки `T`, детали `Enter`, перетаскивание границ столбцов и панелей мышью.
- **Routes & Pools**: активные правила маршрутизации, политика SSRF (`DenyPrivateNetworks`, `AllowCIDRs`, `DenyCIDRs`), список outbounds (`http`, `https`, `socks5`, `trojan`, `vless`, `vless-reality`, `shadowsocks`, `ss2022`, `ssh`, `wireguard`, `masque`, `chain`, `pool`) со столбцом `Ping` (`B`/`T` — замер всех апстримов), редактор правил и апстримов.
- **Settings**: переключение режимов (`SysProxy`, `TUN`, `MITM`, `VCR`), задание URL для теста задержки и Geo/IP, управление URL-подписками с автообновлением (`U`), редактирование DNS/SSRF/таймаутов, установка CA и сохранение конфигурации.
- **Share**: отдельная вкладка с `PAC Auto-Config`, ссылками слушателей/апстримов (`O`), компактным QR полного конфига (`TRECTA://C1/...`), ресайзом панелей, `Zoom` (`Z`) и 2D-скроллом QR.
- **Inspector**: встроенная вкладка `flecta/goatui` (`Logs`, `Health`, `Metrics`).
- **Omnibar** (`/` или `F2`): быстрая палитра команд для всех экранов, тестов задержки, подписок, `Share Proxy / PAC & QR`, `Reload Config` и сохранения overrides.

## Пример конфигурации (`trecta.yaml`)

Поддерживается подстановка переменных окружения `${ENV_VAR}` и `${ENV_VAR:default}`, а также автоматическая загрузка `.env` из рабочей директории (или каталога конфига) и явный флаг `--env path/to/.env` в `start`, `serve`, `validate` и `exec`.

```yaml
trecta:
  version: 1
  listeners:
    - name: main
      type: mixed
      listen: ${TRECTA_LISTEN:127.0.0.1:8080}
  ssrf:
    deny_private_networks: true
    allow_cidrs: []
    deny_cidrs: []
  dial_timeout: 10s
  idle_timeout: 90s
  outbounds:
    - name: direct
      type: direct
    - name: corp-pool
      type: pool
      pool:
        strategy: round-robin
        fail_threshold: 3
        cooldown: 30s
        members: [direct]
  routes:
    - match:
        domain_suffix: [".example.com"]
      outbound: corp-pool
  default_outbound: direct

flecta:
  http:
    addr: ${TRECTA_ADMIN:127.0.0.1:9091}
  goatui:
    title: trecta
```

## Control API (по умолчанию `http://127.0.0.1:9091`)

- `GET /api/v1/status` — текущие счётчики `trectacore.Engine`
- `GET /api/v1/connections` — последние события трафика из кольцевого буфера
- `GET /api/v1/routes` / `POST /api/v1/routes` — активные маршруты, политика SSRF и outbounds/пулы
- `GET /api/v1/settings` / `POST /api/v1/settings` — настройки режимов (`SysProxy`, `TUN`, `MITM`, `VCR`, `DNS`)
- `GET /api/v1/share` / `GET /proxy.pac` — JSON-бандл ссылок и PAC-скрипт для клиентов
- `GET/POST /api/v1/probe` и `POST /api/v1/outbounds/test` — замер задержки (Ping), Exit IP/страны и бенчмарк всех outbounds
- `GET/POST /api/v1/subscriptions` и `POST /api/v1/subscriptions/update` — управление подписками по URL и мгновенное обновление
- `POST /api/v1/reload` — горячая перезагрузка конфигурации (из JSON-тела или файла `--config`)
- `GET /api/v1/stream` — живой SSE-поток событий трафика
- `GET /openapi.json` — OpenAPI 3.1 спецификация Control API
- `GET /healthz`, `GET /readyz`, `GET /metrics` — проверки здоровья и Prometheus-метрики (`flecta`)

## Лицензия

[Apache License 2.0](LICENSE)
