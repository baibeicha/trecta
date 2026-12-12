# Документация trecta

[English version](README.md)

Требуется Go `1.27.5`. Репозиторий предоставляет два бинарных файла: `cmd/trecta` (клиентский демон, TUI, `sysproxy`, `autostart`, `tun`, `sub`, `share`) и `cmd/trecta-server` (облегчённый headless VPS прокси-сервер без зависимостей TUI/SQLite/клиента). Корпоративный шлюз исходящего трафика (`internal/egress`) вынесен в отдельный репозиторий `trecta-egress`.

## Справочник CLI и развёртывания

- [Справочник CLI](ru/cli/README.md) — Полный справочник по всем командам, подкомандам, флагам, значениям по умолчанию и примерам использования `trecta` и `trecta-server`.
- [Руководство по развёртыванию VPS](../deploy/README.md) — Docker, Docker Compose, защищённый юнит `systemd` и настройка ядра Linux для `trecta-server`.

## Справочник пакетов

- [cmd/trecta](ru/packages/cmd_trecta.md) — Точка входа клиентского исполняемого файла.
- [cmd/trecta-server](ru/packages/cmd_trecta_server.md) — Точка входа облегчённого headless VPS-сервера.
- [internal/cli](ru/packages/internal_cli.md) — Обработчики команд клиентского CLI, жизненный цикл демона и настройка TUN.
- [internal/daemon](ru/packages/internal_daemon.md) — Интеграция с `flecta`, Control API и горячая перезагрузка.
- [internal/servercli](ru/packages/internal_servercli.md) — CLI headless VPS-сервера (`serve`, `validate`, `keygen reality`, `server init`).
- [internal/serverrt](ru/packages/internal_serverrt.md) — Облегчённый headless VPS рантайм (`Runner`, `BuildApp`, проверки здоровья, защищённая перезагрузка).
- [internal/config](ru/packages/internal_config.md) — Загрузка YAML/JSON/удалённых конфигов, `.env`, разрешение admin/TLS, переопределения `.routes.json` и слияние YAML AST.
- [internal/builder](ru/packages/internal_builder.md) — Дедупликация, проверка задержки и построение иерархии пулов.
- [internal/geomgr](ru/packages/internal_geomgr.md) — Кэш, загрузка, валидация и диагностика баз GeoIP/GeoSite.
- [internal/sub](ru/packages/internal_sub.md) — Загрузка подписок, нормализация URL и парсинг форматов.
- [internal/ca](ru/packages/internal_ca.md) — Управление локальным MITM Root CA и установка в ОС.
- [internal/share](ru/packages/internal_share.md) — PAC-скрипт, URI `TRECTA://` и рендеринг Unicode QR-кодов.
- [internal/sysproxy](ru/packages/internal_sysproxy.md) — Системный прокси ОС (Windows WinINET, Linux GNOME/KDE/MATE).
- [internal/autostart](ru/packages/internal_autostart.md) — Автозапуск ОС (реестр Windows Run, Linux systemd/XDG).
- [internal/vcr](ru/packages/internal_vcr.md) — SQLite-хранилище VCR без CGO.
- [internal/tui](ru/packages/internal_tui.md) — Интерактивный терминальный дашборд GoatUI.
