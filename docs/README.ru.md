# Документация trecta

[English version](README.md)

## Справочник CLI

- [Справочник CLI](ru/cli/README.md) — Полный справочник по всем командам, подкомандам, флагам, значениям по умолчанию и примерам использования `trecta`.

## Справочник пакетов

- [cmd/trecta](ru/packages/cmd_trecta.md) — Точка входа исполняемого файла.
- [internal/cli](ru/packages/internal_cli.md) — Обработчики команд CLI, жизненный цикл демона и настройка TUN.
- [internal/daemon](ru/packages/internal_daemon.md) — Интеграция с `flecta`, Control API и горячая перезагрузка.
- [internal/config](ru/packages/internal_config.md) — Загрузка YAML/JSON/удалённых конфигов, `.env`, переопределения `.routes.json` и слияние YAML AST.
- [internal/builder](ru/packages/internal_builder.md) — Дедупликация, проверка задержки и построение иерархии пулов.
- [internal/geomgr](ru/packages/internal_geomgr.md) — Кэш, загрузка, валидация и диагностика баз GeoIP/GeoSite.
- [internal/sub](ru/packages/internal_sub.md) — Загрузка подписок, нормализация URL и парсинг форматов.
- [internal/ca](ru/packages/internal_ca.md) — Управление локальным MITM Root CA и установка в ОС.
- [internal/share](ru/packages/internal_share.md) — PAC-скрипт, URI `TRECTA://` и рендеринг Unicode QR-кодов.
- [internal/sysproxy](ru/packages/internal_sysproxy.md) — Системный прокси ОС (Windows WinINET, Linux GNOME/KDE/MATE).
- [internal/autostart](ru/packages/internal_autostart.md) — Автозапуск ОС (реестр Windows Run, Linux systemd/XDG).
- [internal/vcr](ru/packages/internal_vcr.md) — SQLite-хранилище VCR без CGO.
- [internal/tui](ru/packages/internal_tui.md) — Интерактивный терминальный дашборд GoatUI.
