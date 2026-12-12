# trecta

[English](README.md)

Модульный прокси-демон, CLI, интерактивный TUI (`flecta/goatui`) и облегчённый headless VPS-сервер (`Apache-2.0`), построенный поверх сетевого ядра [`trectacore`](https://github.com/baibeicha/trectacore) и микросервисного фреймворка [`flecta`](https://github.com/baibeicha/flecta).

> [!NOTE]
> В репозитории собираются два бинарных файла:
> - **`cmd/trecta`** — полноценный клиентский демон, интерактивный TUI GoatUI, `sysproxy`, `autostart`, `tun`, `sub`, `sync` и `share`.
> - **`cmd/trecta-server`** — облегчённый headless VPS прокси-сервер (`serve`, `validate`, `keygen reality`, `server init --mode vps`) без зависимостей TUI, SQLite и клиентских модулей (см. [`deploy/README.md`](deploy/README.md)).
>
> Корпоративный шлюз исходящего трафика (`internal/egress`) вынесен в отдельный репозиторий `trecta-egress`.

## Установка

Требуется Go 1.27.5+ (в `go.mod` указан Go 1.27.5).

```sh
# Фиксированная версия
go install github.com/baibeicha/trecta@v0.1.0-b.2

# Или последняя клиентская сборка
go install github.com/baibeicha/trecta@latest
go install github.com/baibeicha/trecta/cmd/trecta@latest

# Или облегчённый headless VPS-сервер
go install github.com/baibeicha/trecta/cmd/trecta-server@latest
```

Убедитесь, что `$(go env GOPATH)/bin` добавлен в `PATH`.

## Быстрый старт (Windows и Linux)

```sh
# 1. Проверка конфигурации (без --config автоматически ищет trecta.yaml / config.yaml)
trecta validate --config trecta.yaml

# 2. Запуск прокси-демона, Control API и TUI-дашборда GoatUI в одном процессе
trecta start --config trecta.yaml

# 2b. Либо запуск демона в фоне + открытие TUI (при закрытии TUI или консоли демон продолжит работу)
trecta start -d --config trecta.yaml

# 3. Либо headless-демон + Control API и отдельное подключение TUI
trecta serve --config trecta.yaml --listen 127.0.0.1:8080 --admin 127.0.0.1:9091
trecta tui --admin http://127.0.0.1:9091

# 3b. Запуск в фоне (продолжает работать после закрытия консоли на Linux и Windows)
trecta serve -d --config trecta.yaml
trecta status
trecta stop

# 4. Замер задержки, Exit IP, страны или проверка утечек IP/IPv6
trecta probe --config trecta.yaml
trecta probe --all
trecta probe --group corp-pool
trecta probe --leak

# 5. Экспорт PAC-скрипта, URI-ссылок и QR-кодов
trecta share --config trecta.yaml --qr --cols 2
trecta share --config trecta.yaml --qr --config-qr
trecta share --config trecta.yaml --pac
```

Основные флаги `start` и `serve`:
- `--config <path|url>`: путь к YAML/JSON-конфигу или удалённый URL (автопоиск `trecta.yaml` / `config.yaml`)
- `--env <path>`: путь к `.env` файлу (автопоиск `.env` в рабочей директории или рядом с конфигом)
- `--listen <addr>`: адрес прокси-слушателя (по умолчанию `127.0.0.1:8080`)
- `--admin <addr>`: адрес Control API / `flecta` HTTP (по умолчанию `127.0.0.1:9091`)
- `--admin-token <token>`: токен аутентификации Control API (или переменная `TRECTA_ADMIN_TOKEN`); обязателен при привязке `--admin` к не-loopback адресу без `flecta.http.tls`
- `--sysproxy`: включить системный прокси ОС при старте и восстановить при выходе
- `--tun`: включить виртуальный сетевой адаптер TUN
- `--mitm`: включить MITM TLS-инспекцию
- `--vcr-mode <off|record|replay|auto>` и `--vcr-db <path>`: режим VCR-записи/воспроизведения трафика
- `--allow-local`: разрешить проксирование на `127.0.0.1/32` (только для разработки)
- `-d` / `--daemon` (`start` и `serve`): запустить бэкенд в фоне (`DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP` на Windows, `Setsid` + игнорирование `SIGHUP` на Linux), чтобы закрытие терминала не останавливало демон; `start -d` сразу открывает GoatUI (либо переподключается к уже запущенному демону)
- `--pid-file <path>` и `--log-file <path>` (`start -d` / `serve -d` / `stop` / `status` / `tui`): явные пути PID-файла и лога (по умолчанию в пользовательском каталоге кэша `trecta/`)
- `--hidden`: отсоединить консольное окно в Windows / игнорировать `SIGHUP` в Unix (используется автозапуском ОС)

## Headless VPS-сервер (`trecta-server`)

`cmd/trecta-server` — минимальный headless-бинарник (`internal/servercli` + `internal/serverrt`) для развёртывания на VPS без TUI, SQLite и десктопных зависимостей:

```sh
# Генерация ключей REALITY X25519, UUID и ShortID
trecta-server keygen reality

# Генерация конфига VPS (пресеты: all | reality | trojan | ss2022 | https-proxy | mixed)
trecta-server server init --mode vps --preset reality --host your-vps-ip-or-domain

# Проверка и запуск
trecta-server validate --config trecta-server.yaml
trecta-server serve --config trecta-server.yaml --admin 127.0.0.1:9091
```

Инструкции по Docker, Docker Compose, systemd-юнитам и настройке BBR см. в [`deploy/README.md`](deploy/README.md) и в [Документации](docs/README.ru.md).

## Удалённый `--config` по URL, `.env` и перезагрузка (`Reload`)

Флаг `--config` в `start`, `serve`, `validate`, `exec`, `share`, `sub`, `import`, `sync`, `probe`, `mode` и `switch` принимает не только локальные файлы, но и HTTP/HTTPS URL:

- Обычные raw HTTP/HTTPS URL с YAML или JSON
- Ссылки Google Drive (`/file/d/<ID>/view`, `?id=<ID>`)
- Ссылки Google Docs (`https://docs.google.com/document/d/<ID>/edit` — экспорт в plain text)
- Ссылки GitHub (`https://github.com/<owner>/<repo>/blob/<branch>/<path>` -> `raw.githubusercontent.com`)
- Ссылки GitLab (`/-/blob/` -> `/-/raw/`)
- Ссылки Pastebin (`https://pastebin.com/<id>` -> `/raw/<id>`)

Удалённые конфиги проверяются на валидный YAML/JSON (HTML-страницы ошибок и авторизации отклоняются) и кэшируются локально в `$TRECTA_CACHE_DIR/remote` (или системном каталоге кэша) вместе с файлом `.source` для последующего обновления.

### Подстановка переменных `.env`

В конфигах поддерживаются шаблоны `${VAR}` и `${VAR:default}`:
- При явном `--env path/to/.env` переменные из файла перезаписывают текущее окружение, а отсутствие файла приводит к ошибке.
- Без `--env` выполняется автопоиск `.env` в текущей директории или каталоге конфига без перезаписи уже экспортированных переменных.

### Горячая перезагрузка

- Во вкладке TUI **Settings** нажмите `R` (или выберите **Reload Config & .env From Disk** в Omnibar по `/` или `F2`) для перезагрузки конфига, `.env` и `.routes.json` без перезапуска.
- Через Control API: `POST /api/v1/reload`.

## Пакетная синхронизация `trecta sync`

`trecta sync` загружает источники прокси, удаляет дубликаты, параллельно замеряет задержку, фильтрует и сортирует узлы, автоматически собирает группы (`pool`), при необходимости инициализирует `route_groups` и `rule_profiles` и объединяет результат с `trecta.yaml` (по умолчанию создаётся резервная копия `.bak`):

```sh
trecta sync \
  --config trecta.yaml \
  --out trecta.yaml \
  --max-latency 1200ms \
  --top 20 \
  --concurrency 32 \
  --group-by auto \
  https://example.com/sub.txt ./nodes_dir ./urls.txt
```

Поддерживаемые источники:
- URL подписок (HTTP/HTTPS, включая Google Drive/Docs, GitHub/GitLab, Pastebin)
- Локальные файлы (`.txt`, `.list`, `.sub`, `.conf`, YAML/JSON) — файлы `.txt` могут содержать как прокси-URI, так и список URL подписок
- Локальные директории (с `--recursive` для рекурсивного обхода)
- Прямые прокси-URI (`vless://`, `ss://`, `trojan://`, `socks5://`, `ssh://`, `wg://`, `masque://`, `trecta://`)

Основные флаги:
- `--config <path|url>`: базовый конфиг для слияния
- `--out <path>`: выходной YAML-файл (по умолчанию `--config` или `trecta.yaml`)
- `--rules-file <path>` (алиас `--rules`): YAML-файл с пользовательскими `route_groups` и `rule_profiles`
- `--max-latency <duration>`: максимальная допустимая задержка (по умолчанию `1500ms`)
- `--top <N>`: оставить только `N` самых быстрых узлов (`0` = без ограничения)
- `--concurrency <N>`: число параллельных воркеров проверки (по умолчанию `32`)
- `--group-by <auto|protocol|source|both>`: режим автогруппировки (по умолчанию `auto`)
- `--prefix <str>`: префикс имён управляемых узлов (по умолчанию `pub:`)
- `--with-rules`: создать базовые `route_groups` и `rule_profiles`, если они пустые (по умолчанию `true`)
- `--no-check`: пропустить живую проверку задержки
- `--no-backup`: не создавать `.bak` перед перезаписью YAML
- `--dry-run`: выполнить загрузку, дедупликацию, проверку и сборку без записи файла

## Горячее переключение конфигов

Переключение работающего демона на другой локальный конфиг или URL без перезапуска слушателей:

```sh
# Список найденных конфигов (* отмечает активный; при выключенном демоне — локальный поиск)
trecta configs --control http://127.0.0.1:9091

# Горячее переключение работающего демона на другой файл или URL
trecta switch ./work.yaml
trecta switch https://example.com/travel.yaml --control http://127.0.0.1:9091
```

## TUN, SysProxy и автозапуск

### Linux TUN

```sh
# Диагностика /dev/net/tun, пути sudo, capabilities и прав DNS
trecta tun check

# Настройка TUN в Linux (однократно запрашивает повышение прав через sudo/pkexec):
# - Создаёт симлинк /usr/local/bin/trecta для работы `sudo trecta ...`
# - Выдаёт cap_net_admin,cap_net_raw+eip и устанавливает правило Polkit для systemd-resolved (rootless TUN)
trecta tun install

# Запуск без sudo (в дистрибутивах с systemd-resolved) или через sudo
trecta start --tun
sudo trecta serve --tun

# Удаление симлинка, правила Polkit и capabilities
trecta tun uninstall
```

Флаг `--rootless=false` в `trecta tun install` отключает выдачу capabilities (оставляя только режим `sudo`), а `--force` перезаписывает обычный файл `/usr/local/bin/trecta`.

### Windows TUN

```sh
# Проверка наличия wintun.dll
trecta tun check

# Скачивание wintun.dll (также загружается автоматически при `trecta start --tun`)
trecta tun install-wintun
```

В Windows запускайте `trecta start --tun` или `trecta serve --tun` от имени администратора.

### SysProxy и переменные окружения

- **Windows**: настраивает WinINet-прокси текущего пользователя и восстанавливает исходные параметры при `off` или выходе из демона.
- **Linux**: поддерживает GNOME (`org.gnome.system.proxy`), MATE (`org.mate.system.proxy`) и KDE (`kwriteconfig5`/`kwriteconfig6`), а также записывает `~/.config/trecta/proxy.env`.

```sh
trecta sysproxy on --addr 127.0.0.1:8080
trecta sysproxy status
trecta sysproxy off

# Для терминалов и оконных менеджеров без GNOME/KDE:
eval $(trecta env --addr 127.0.0.1:8080)
eval $(trecta env --off)
```

### Автозапуск (`trecta serve`)

- **Windows**: добавляет `trecta serve --hidden ...` в `HKCU\Software\Microsoft\Windows\CurrentVersion\Run\trecta` (без открытия окна консоли при входе).
- **Linux**: создаёт `~/.config/systemd/user/trecta.service` (`systemctl --user enable`) или `~/.config/autostart/trecta-serve.desktop` на системах без `systemd --user`.

```sh
trecta autostart on --config trecta.yaml
trecta autostart status
trecta autostart off
```

## Интерфейс TUI (`flecta/goatui`)

Вкладки: `Traffic`, `Routes & Pools`, `Settings`, `Share` и `Inspector` (`Logs`, `Health`, `Metrics`). Клавиши `/` или `F2` открывают палитру команд Omnibar.

### `Routes & Pools` (3 режима)

Переключение режимов клавишами `1`, `2`, `3`/`V` (или кнопками в шапке):

1. **`[1] Proxies`**: левая панель — группы прокси (`pool` / `ALL`), правая — сетка карточек узлов с индикаторами задержки.
   - `Tab` / `h` / `l`: переключение фокуса между группами и карточками
   - `Enter` / `Space`: выбор активного узла в группе `select` (или просмотр деталей)
   - `b`: пинг выбранного узла; `B`: тест выбранной группы; `T`: тест всех outbounds
   - `/`: фильтр узлов; `a`/`n`: добавить outbound; `G`: добавить группу; `e`: редактировать; `*`: сделать outbound по умолчанию; `x`: удалить
2. **`[2] Rules`**: левая панель — `RouteGroups` (переключаемые наборы правил) и пользовательские `Routes`, правая — инспектор доменов, процессов и портов.
   - `[` / `]`: переключение `RuleProfiles`
   - `Space`: включить/выключить выбранную `RouteGroup`; `o`: сменить outbound для `RouteGroup`
   - `n`/`a`: добавить правило; `e`: редактировать; `J`/`K` (или `Shift+Down`/`Shift+Up`): переместить правило; `x`: удалить; `E`: What-If проверка маршрута
3. **`[3] Diagram [V]`**: интерактивная 3-колоночная топология (`Routing Rules` -> `Proxy Groups` -> `Outbounds`) с перетаскиванием карточек и связей.
   - `C`: режим соединения узлов; `A`: авто-раскладка; `D`: скрыть недоступные узлы; `P`: стиль линий Metro/Braille
   - `Стрелки`: навигация; `Колесо мыши` / `H`/`J`/`K`/`L`: панорамирование; `N`: добавить правило; `G`: добавить группу; `E`: What-If проверка

Общие клавиши в `Routes & Pools`: `M` — переключить режим маршрутизации (`RULE` / `GLOBAL` / `DIRECT`), `S` — политика SSRF, `w` / `W` — сохранить изменения в `.routes.json`, `r` — обновить.

## Пример `trecta.yaml`

```yaml
trecta:
  version: 1
  mode: rule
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
        strategy: url-test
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

- `GET /api/v1/status` — счётчики `trectacore.Engine`
- `GET /api/v1/health` — состояние подсистем (`TUN`, `SysProxy`, слушатели)
- `GET /api/v1/connections` — последние события трафика из кольцевого буфера (`?limit=N`)
- `GET /api/v1/stream` — живой SSE-поток событий трафика
- `GET /api/v1/routes` / `POST /api/v1/routes` — активные маршруты, `route_groups`, `rule_profiles`, политика SSRF и outbounds/пулы
- `POST /api/v1/routes/save` — сохранение маршрутов и overrides в `.routes.json`
- `POST /api/v1/routes/explain` — What-If проверка маршрутизации для host/port/process/subject
- `POST /api/v1/rule-groups/{name}/toggle` — включение/отключение `RouteGroup` или смена outbound
- `POST /api/v1/rule-profiles/activate` — активация `RuleProfile`
- `PUT /api/v1/diagram` — сохранение координат узлов диаграммы
- `GET /api/v1/mode` / `PUT /api/v1/mode` — получение/смена режима (`rule` | `global` | `direct`)
- `POST /api/v1/groups/{name}/select` — выбор активного узла в группе
- `POST /api/v1/groups/{name}/test` — бенчмарк всех участников группы
- `GET /api/v1/settings` / `POST /api/v1/settings` / `POST /api/v1/settings/save` — настройки (`SysProxy`, `TUN`, `MITM`, `VCR`, `DNS`, `SSRF`, таймауты)
- `GET /api/v1/configs` / `POST /api/v1/configs/switch` — список конфигов и горячее переключение
- `POST /api/v1/reload` — горячая перезагрузка конфига, `.env` и overrides
- `POST /api/v1/shutdown` — штатная остановка запущенного демона (loopback или `X-Trecta-Token`)
- `POST /api/v1/sysproxy` — управление системным прокси ОС
- `POST /api/v1/autostart` — управление автозапуском `trecta serve`
- `POST /api/v1/ca/install` — установка MITM Root CA в пользовательское хранилище доверенных сертификатов
- `GET /api/v1/captures` / `GET /api/v1/captures/export.har` / `GET /api/v1/captures/{id}/curl` — перехваченные HTTP-запросы MITM, экспорт HAR и cURL
- `GET /api/v1/processes` — список локальных процессов для правил по процессам
- `GET /api/v1/share` / `GET /proxy.pac` — JSON-бандл ссылок (`trecta://config`, URI) и PAC-скрипт
- `GET /api/v1/probe` / `POST /api/v1/probe` / `POST /api/v1/outbounds/test` / `POST /api/v1/probe/leak` — проверка задержки, Geo/IP, бенчмарк outbounds и проверка утечек
- `GET /api/v1/subscriptions` / `POST /api/v1/subscriptions` / `POST /api/v1/subscriptions/update` — управление URL-подписками и обновление
- `GET /openapi.json` — спецификация OpenAPI 3.1
- `GET /healthz`, `GET /readyz`, `GET /metrics` — проверки здоровья и Prometheus-метрики (`flecta`)

## Лицензия

[Apache License 2.0](LICENSE)
