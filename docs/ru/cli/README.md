# Справочник CLI trecta

`trecta` — модульный прокси-демон и TUI-монитор на базе `trectacore` и `flecta`. В репозитории также поставляется `trecta-server` (`cmd/trecta-server`) — облегчённый headless VPS прокси-сервер без зависимостей TUI, SQLite и клиентских модулей (см. [Headless VPS-сервер (`trecta-server`)](#headless-vps-сервер-trecta-server)). Корпоративный шлюз исходящего трафика (`internal/egress`) вынесен в отдельный репозиторий `trecta-egress`.

## Общий синтаксис

```text
trecta <команда> [флаги]
```

## Команды демона и интерфейса

### `start`

Запуск прокси-демона, Control API и интерактивного дашборда GoatUI. Используйте `-d`/`--daemon` для фонового запуска.

Флаги:
- `--config <path>`: Путь к YAML/JSON-конфигурации или удалённому URL (по умолчанию автопоиск `trecta.yaml` / `config.yaml`).
- `--env <path>`: Путь к файлу `.env` (автопоиск `.env` в рабочей директории или директории конфига).
- `--listen <addr>`: Адрес прокси-слушателя (по умолчанию `127.0.0.1:8080`).
- `--admin <addr>`: Адрес Control API / flecta HTTP (по умолчанию `127.0.0.1:9091`).
- `--admin-token <token>`: Токен аутентификации Control API (или переменная `TRECTA_ADMIN_TOKEN`). Обязателен при привязке `--admin` к не-loopback адресу без `flecta.http.tls`.
- `--allow-local`: Разрешить проксирование на `127.0.0.1/32` (по умолчанию `false`, только для разработки).
- `--sysproxy`: Включить системный прокси ОС при старте и восстановить при выходе (по умолчанию `false`).
- `--tun`: Включить виртуальный сетевой адаптер TUN (требуются права администратора/Wintun или `CAP_NET_ADMIN`, по умолчанию `false`).
- `--mitm`: Включить MITM-инспекцию TLS (по умолчанию `false`).
- `--hidden`: Скрыть окно консоли в Windows (используется автозапуском ОС, по умолчанию `false`).
- `-d`, `--daemon`: Запустить демон в фоне (по умолчанию `false`).
- `--pid-file <path>`: Путь к PID-файлу состояния для `-d`/`--daemon`.
- `--log-file <path>`: Путь к файлу логов для `-d`/`--daemon`.
- `--vcr-mode <mode>`: Переопределение режима VCR (`off|record|replay|auto`).
- `--vcr-db <path>`: Путь к SQLite-базе VCR.

Примеры:
```bash
# Интерактивный запуск с автопоиском trecta.yaml
trecta start

# Фоновый запуск на Linux/Windows
trecta start -d --config /etc/trecta/trecta.yaml --sysproxy

# Запуск с удалённым конфигом
trecta start --config https://example.com/trecta.yaml
```

### `serve`

Запуск headless-прокси и flecta Control API без TUI. Принимает те же флаги, что и `start`.

Примеры:
```bash
trecta serve --config trecta.yaml --listen 127.0.0.1:8080 --admin 127.0.0.1:9091
trecta serve -d --tun --mitm
```

### `stop`

Корректная остановка фонового демона `trecta`.

Флаги:
- `--pid-file <path>`: Путь к PID-файлу состояния.
- `--admin <addr>`: Адрес Control API (для остановки без PID-файла).
- `--timeout <duration>`: Максимальное время ожидания корректного завершения (по умолчанию `15s`).
- `--force`: Принудительное завершение процесса, если HTTP/SIGTERM не сработали (по умолчанию `false`).

### `status`

Показать статус фонового или доступного демона `trecta`.

Флаги:
- `--pid-file <path>`: Путь к PID-файлу состояния.
- `--admin <addr>`: Адрес Control API.
- `--json`: Вывод в формате JSON (по умолчанию `false`).

### `tui`

Запуск автономного монитора GoatUI, подключающегося к Control API (автоматически находит PID-файл, если `--admin` не указан).

Флаги:
- `--admin <url>`: URL Control API `trecta` (по умолчанию `http://127.0.0.1:9091`).
- `--pid-file <path>`: Путь к PID-файлу состояния.

## Интеграция с ОС и окружением

### `sysproxy`

Управление системным прокси ОС в Windows и Linux (GNOME/KDE).

Подкоманды:
- `on`: Включить системный прокси.
- `off`: Выключить системный прокси.
- `status`: Показать текущий статус системного прокси.

Флаги:
- `--addr <addr>`: Адрес прокси для `on` (по умолчанию `127.0.0.1:8080`).

### `autostart`

Управление автозапуском `trecta serve` при входе в систему в Windows (реестр Run) и Linux (systemd user service / XDG autostart).

Подкоманды:
- `on`: Включить автозапуск.
- `off`: Отключить автозапуск.
- `status`: Показать статус автозапуска.

Флаги:
- `--config <path>`: Путь к YAML/JSON-конфигурации `trecta`.
- `--env <path>`: Путь к файлу `.env`.
- `--admin <addr>`: Нестандартный адрес Control API.

### `env`

Вывод команд экспорта переменных окружения прокси (`HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY` и т.д.).

Флаги:
- `--addr <addr>`: Адрес прокси для экспорта (по умолчанию `127.0.0.1:8080`).
- `--off`: Вывести команды `unset` вместо экспорта (по умолчанию `false`).

Примеры:
```bash
eval $(trecta env)
eval $(trecta env --off)
```

### `ca`

Управление локальным корневым сертификатом MITM (Root CA).

Подкоманды:
- `init`: Сгенерировать пару ключей Root CA, если она отсутствует.
- `install`: Установить Root CA в хранилище доверенных сертификатов ОС.
- `path`: Вывести путь к директории CA.

Флаги:
- `--dir <path>`: Директория CA (по умолчанию стандартная директория CA `trecta`).

### `tun`

Проверка и настройка TUN-бэкенда.

Подкоманды:
- `check`: Проверить возможности и зависимости TUN.
- `install`: Настроить бинарный файл и права TUN в Linux.
- `uninstall`: Удалить настройку TUN в Linux.
- `install-wintun`: Скачать/установить `wintun.dll` в Windows.

Флаги:
- `--setcap`: Выдать `cap_net_admin,cap_net_raw+eip` бинарному файлу в Linux (`tun install`, по умолчанию `false`).
- `--rootless`: Настроить rootless `CAP_NET_ADMIN` + правило polkit для `systemd-resolved` в Linux (по умолчанию `true`).
- `--force`: Перезаписать не-симлинк `/usr/local/bin/trecta` (`tun install`, по умолчанию `false`).

Примеры:
```bash
# Настройка rootless TUN в Linux
sudo trecta tun install --setcap

# Установка Wintun в Windows
trecta tun install-wintun
```

### `exec`

Запуск команды через `trecta` с записью/воспроизведением VCR.

Флаги:
- `--record`: Записывать HTTP-трафик в хранилище VCR (по умолчанию `false`).
- `--replay`: Воспроизводить HTTP-трафик из хранилища VCR (по умолчанию `false`).
- `--vcr-db <path>`: Путь к SQLite-базе VCR (по умолчанию `trecta-vcr.sqlite`).
- `--config <path>`: Опциональный файл конфигурации.
- `--env <path>`: Путь к файлу `.env`.
- `--allow-local`: Разрешить проксирование на `127.0.0.1/32` (по умолчанию `false`).

## Конфигурация, подписки и обмен

### `share`

Генерация PAC-скрипта, URI для шаринга, QR-кода полного конфига и таблицы QR-кодов.

Флаги:
- `--config <path>`: Путь к YAML/JSON-конфигурации `trecta`.
- `--env <path>`: Путь к файлу `.env`.
- `--host <host>`: LAN/публичный IP или хост для ссылок и PAC.
- `--pac`: Вывести PAC-скрипт.
- `--qr`: Отобразить QR-код в терминале.

### `sub`

Управление подписками на прокси-узлы.

Подкоманды:
- `list`: Список настроенных подписок.
- `add <name> <url>`: Добавить подписку.
- `update [name]`: Обновить подписку(и).
- `remove <name>`: Удалить подписку.

Флаги:
- `--config <path>`: Путь к YAML/JSON-конфигурации `trecta`.
- `--env <path>`: Путь к файлу `.env`.

### `import`

Импорт прокси-конфига, share URI или подписки (или делегирование в `sync` при наличии `--check`/`--out`/путей).

Флаги:
- `--config <path>`: Целевой путь конфигурации.
- `--env <path>`: Путь к файлу `.env`.
- `--save`: Сохранить импортированные outbounds/routes в `.routes.json` (по умолчанию `false`).
- `--insecure`: Пропустить проверку TLS при загрузке по URL (по умолчанию `false`).

### `sync`

Загрузка, дедупликация, проверка задержки, группировка и слияние прокси-источников в `trecta.yaml`.

Флаги:
- `--config <path>`: Путь к существующей YAML-конфигурации `trecta`.
- `--env <path>`: Путь к файлу `.env`.
- `--out <path>`: Выходной путь `trecta` YAML (по умолчанию `--config` или `trecta.yaml`).
- `--max-latency <duration>`: Максимально допустимая задержка (по умолчанию `1500ms`).
- `--top <n>`: Оставить только N самых быстрых узлов (`0` = без ограничений, по умолчанию `0`).
- `--concurrency <n>`: Количество параллельных воркеров проверки (по умолчанию `32`).
- `--timeout <duration>`: Таймаут проверки одного узла (по умолчанию `4s`).
- `--test-url <url>`: URL для измерения задержки (по умолчанию `https://www.gstatic.com/generate_204`).
- `--group-by <mode>`: Режим автогруппировки (`auto|protocol|source|both`, по умолчанию `auto`).
- `--prefix <str>`: Префикс имён для управляемых публичных outbounds (по умолчанию `pub:`).
- `--with-rules`: Добавить стартовые `route_groups` и `rule_profiles`, если они пусты (по умолчанию `true`).
- `--rules-file <path>` / `--rules <path>`: Путь к YAML-файлу с пользовательскими `route_groups` и `rule_profiles`.
- `--recursive`: Рекурсивный обход директорий (по умолчанию `false`).
- `--insecure`: Пропустить проверку TLS при загрузке подписок (по умолчанию `false`).
- `--no-check`: Пропустить проверку задержки и сохранить все дедуплицированные узлы (по умолчанию `false`).
- `--no-backup`: Не создавать `.bak` перед перезаписью YAML (по умолчанию `false`).
- `--fresh`: Игнорировать существующие outbounds в конфиге и сгенерировать автономный конфиг (по умолчанию `false`).
- `--dry-run`: Выполнить загрузку/дедупликацию/проверку без записи выходного файла (по умолчанию `false`).

Примеры:
```bash
# Генерация нового автономного trecta.yaml из URL подписки
trecta sync --fresh --out trecta.yaml https://example.com/sub.txt

# Слияние локальных подписок, оставить 20 самых быстрых узлов
trecta sync --config trecta.yaml --top 20 --max-latency 800ms ./subs/
```

### `probe`

Измерение задержки прокси, выходного IP, бенчмарк групп (`--group`) или проверка утечек (`--leak`).

Флаги:
- `--config <path>`: Путь к YAML/JSON-конфигурации `trecta`.
- `--env <path>`: Путь к файлу `.env`.
- `--outbound <name>`: Конкретный outbound для проверки (по умолчанию `DefaultOutbound`).
- `--group <name>`: Протестировать всех участников группы / пула.
- `--leak`: Сравнить прямой и проксированный выходной IP для выявления утечек IP/IPv6 (по умолчанию `false`).
- `--all`: Протестировать все настроенные outbounds (по умолчанию `false`).
- `--url <url>`: Переопределить URL проверки задержки.
- `--geo-url <url>`: Переопределить URL сервиса Geo/IP JSON.

### `mode`

Получить или установить глобальный режим маршрутизации (`rule|global|direct`).

Флаги:
- `--config <path>`: Путь к YAML/JSON-конфигурации `trecta`.
- `--env <path>`: Путь к файлу `.env`.
- `--admin <addr>`: Адрес Control API для обновления на лету (по умолчанию `127.0.0.1:9091`).

### `configs`

Список обнаруженных файлов конфигурации (`*` = активный).

Флаги:
- `--control <url>`: URL Control API `trecta` (по умолчанию `http://127.0.0.1:9091`).

### `switch`

Горячее переключение работающего демона на другой файл конфигурации.

Флаги:
- `--control <url>`: URL Control API `trecta` (по умолчанию `http://127.0.0.1:9091`).

### `geo`

Проверка, обновление или тестирование баз данных GeoIP/GeoSite.

Подкоманды:
- `status`: Показать пути и метаданные установленных баз GeoIP/GeoSite.
- `update`: Скачать/обновить `geoip.dat` и `geosite.dat`.
- `test <domain-or-ip>`: Проверить совпадение домена или IP по базам GeoIP/GeoSite.

Флаги:
- `--config <path>`: Путь к YAML/JSON-конфигурации `trecta`.
- `--env <path>`: Путь к файлу `.env`.
- `--geoip-url <url>`: Переопределить URL загрузки `geoip.dat`.
- `--geosite-url <url>`: Переопределить URL загрузки `geosite.dat`.
- `--skip-geoip`: Пропустить загрузку `geoip.dat` (по умолчанию `false`).
- `--skip-geosite`: Пропустить загрузку `geosite.dat` (по умолчанию `false`).
- `--json`: Вывести результат в формате JSON (по умолчанию `false`).

Примеры:
```bash
trecta geo status
trecta geo update
trecta geo test google.com
```

### `validate`

Проверка корректности YAML/JSON-конфигурации `trecta`.

Флаги:
- `--config <path>`: Путь к YAML/JSON-файлу конфигурации.
- `--env <path>`: Путь к файлу `.env`.

### `version`

Вывод версии `trecta` (`version`, `-v`, `--version`).

---

## Headless VPS-сервер (`trecta-server`)

`trecta-server` (`cmd/trecta-server`) — облегчённый headless-бинарник для развёртывания на VPS без TUI, SQLite и десктопных клиентских зависимостей. Инструкции по Docker, Docker Compose и `systemd` см. в [`deploy/README.md`](../../../deploy/README.md).

```text
trecta-server <команда> [флаги]
```

### `trecta-server serve`

Запуск headless VPS прокси-слушателей и HTTP-эндпоинтов администрирования/здоровья (`/healthz`, `/readyz`, `/metrics`, `POST /api/v1/reload`).

Флаги:
- `--config <path>`: Путь к YAML/JSON-конфигурации или удалённому URL (по умолчанию автопоиск `trecta.yaml` / `config.yaml`).
- `--env <path>`: Путь к файлу `.env` (автопоиск `.env` в рабочей директории или каталоге конфига).
- `--listen <addr>`: Переопределение адреса прокси-слушателя (по умолчанию `:443`).
- `--admin <addr>`: Адрес Control API / `flecta` HTTP (по умолчанию `127.0.0.1:9091`).
- `--admin-token <token>`: Токен аутентификации Admin API (или переменная `TRECTA_ADMIN_TOKEN`). Передаётся через `X-Trecta-Token` или `Authorization: Bearer <token>`.
- `--allow-local`: Разрешить проксирование на `127.0.0.1/32` (по умолчанию `false`, только для разработки).

> [!IMPORTANT]
> `trecta-server serve` отклоняет запуск при привязке `--admin` (или `flecta.http.addr` / `control_api_addr`) к не-loopback адресу, если не задан `--admin-token` / `TRECTA_ADMIN_TOKEN` или не включён TLS через `flecta.http.tls` (`tls: true`, `tls.enabled: true` или `tls_cert` + `tls_key`).

Примеры:
```bash
trecta-server serve --config trecta-server.yaml
TRECTA_ADMIN_TOKEN=secret trecta-server serve --config trecta-server.yaml --admin 0.0.0.0:9091
```

### `trecta-server validate`

Проверка корректности YAML/JSON-конфигурации `trecta-server` (включая удалённые URL и подстановку `.env`).

Флаги:
- `--config <path>`: Путь к YAML/JSON-файлу конфигурации.
- `--env <path>`: Путь к файлу `.env` (автопоиск `.env`, если не указан).

### `trecta-server keygen reality`

Генерация пары ключей REALITY X25519, UUIDv4 и hex ShortID.

Флаги:
- `--short-ids <n>`: Количество 8-байтовых hex ShortID (по умолчанию `2`).
- `--json`: Вывод в формате JSON (по умолчанию `false`).

Примеры:
```bash
trecta-server keygen reality
trecta-server keygen reality --short-ids 4 --json
```

### `trecta-server server init`

Генерация конфигурации VPS-сервера (`trecta-server.yaml`) и клиентских share URI (с опциональным Unicode QR-кодом).

Флаги:
- `--mode <mode>`: Режим сервера (поддерживается `vps`, по умолчанию `vps`).
- `--preset <preset>`: Пресет слушателей VPS (`all|reality|trojan|ss2022|https-proxy|mixed`, по умолчанию `all`).
- `--host <host>`: Публичный IP или домен сервера (по умолчанию `example.com`).
- `--listen <addr>`: Адрес основного слушателя (по умолчанию `:443`).
- `--dest <host:port>`: Целевой адрес fallback для REALITY (по умолчанию `www.microsoft.com:443`).
- `--sni <name>`: Server Name (SNI) для REALITY (по умолчанию `www.microsoft.com`).
- `--out <path>`: Путь для записи YAML (по умолчанию `trecta-server.yaml`; `-` для вывода в stdout).
- `--stdout`: Вывести YAML в stdout вместо записи в файл (по умолчанию `false`).
- `--qr`: Вывести Unicode QR-код для основного share URI (по умолчанию `true`).

Примеры:
```bash
# Полный набор VPS (:443 VLESS+REALITY, :8443 Trojan, :8388 SS2022)
trecta-server server init --mode vps --host your-vps-ip-or-domain

# Отдельные пресеты слушателей
trecta-server server init --mode vps --preset reality --host your-vps-ip-or-domain
trecta-server server init --mode vps --preset trojan --host your-vps-ip-or-domain
trecta-server server init --mode vps --preset ss2022 --host your-vps-ip-or-domain
trecta-server server init --mode vps --preset https-proxy --listen :8443
trecta-server server init --mode vps --preset mixed --listen :1080
```

### `trecta-server version` / `help`

Вывод версии `trecta-server` (`version`, `-v`, `--version`) или справки (`help`, `-h`, `--help`).
