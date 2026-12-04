# Пакет `internal/autostart`

Путь импорта: `github.com/baibeicha/trecta/internal/autostart`

Управляет автозапуском `trecta serve` для текущего пользователя в Windows (`HKCU\...\Run`) и Linux (`systemd --user` или XDG autostart).

## Константы

- `ValueName = "trecta"`
- `DefaultAdminAddr = "127.0.0.1:9091"`
- Внутренние: `systemdUnitName = "trecta.service"`, `xdgDesktopName = "trecta-serve.desktop"`, `winRunRegPath`.

## Переменные

- `ErrUnsupported`: Возвращается, если для ОС нет реализации автозапуска.

## Интерфейсы

- `Backend`: `Enable(opts Options) error`, `Disable() error`, `Status() (Status, error)`.
- Внутренние: `linuxRunner`, `windowsRunStore`.

## Типы

### `Manager`
Управляет записями автозапуска ОС без изменения конфигурации маршрутизации.
Поля: `backend Backend`.
Методы: `NewManager`, `NewManagerWithBackend`, `Enable`, `Disable`, `Status`.

### `Options`
Настраивает команду `trecta serve` для автозапуска.
Поля: `BinaryPath string`, `ConfigPath string`, `EnvPath string`, `AdminAddr string`, `Hidden bool`.

### `Status`
Описывает текущее состояние автозапуска ОС.
Поля: `Enabled bool`, `Backend string`, `Target string`, `Command string`.

### Внутренние типы
- `linuxBackend`, `winRegistryRunStore`, `windowsBackend`.

## Функции

- `BuildServeArgs(opts Options) []string`: Формирует детерминированный список аргументов (`serve` + флаги).
- `FormatSystemdUnit(opts Options) string`: Генерирует `~/.config/systemd/user/trecta.service`.
- `FormatWindowsRunCommand(opts Options) string`: Форматирует команду для реестра Windows Run.
- `FormatXDGDesktop(opts Options) string`: Генерирует `~/.config/autostart/trecta-serve.desktop`.
- Внутренние функции: `extractINIField`, `formatExecLine`, `newManagerWithBackend`, `newOSBackend`, `quotePOSIXExecArg`, `quoteWindowsArg`.
