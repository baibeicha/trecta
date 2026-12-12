# Пакет `internal/servercli`

Путь импорта: `github.com/baibeicha/trecta/internal/servercli`

Реализует точку входа CLI для облегчённого headless-бинарника `trecta-server` (`serve`, `validate`, `keygen reality`, `server init --mode vps`, `version`, `help`).

## Константы

- `version = "0.1.0-b.8"`

## Типы

- Внутренние структуры вывода и YAML: `realityKeygenOutput`, `serverYAMLDoc`, `serverTrectaSection`, `serverSSRFSection`, `serverFlectaSection`, `serverFlectaHTTP`.

## Функции

- `Main()`: Разбирает `os.Args[1]` и передаёт управление обработчикам подкоманд `trecta-server`.
- Обработчики команд: `runServe`, `runValidate`, `runKeygen`, `runKeygenReality`, `runServer`, `runServerInit`.
- Конфигурация и валидация: `parseServeFlags`, `validateEngineConfig` (регистрирует `presets.DefaultRegistry()` + `xtransports.RegisterAll` и `presets.DefaultInboundRegistry()` + `xtransports.RegisterInboundAll`).
- Генерация URI и ключей: `formatVLESSRealityURI`, `formatTrojanURI`, `formatSSURI`, `siblingListenAddr`, `extractPort`, `generateUUIDv4`, `generateRandomHex`, `generateBase64Key`, `printUsage`.
