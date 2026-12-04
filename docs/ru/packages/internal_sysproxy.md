# Пакет `internal/sysproxy`

Путь импорта: `github.com/baibeicha/trecta/internal/sysproxy`

Управляет системным прокси ОС с резервным копированием и восстановлением в JSON на Windows (реестр WinINET) и Linux (GNOME/KDE/MATE).

## Константы

- `regProxyEnable`, `regProxyServer`, `regProxyOverride`
- `internetSettingsPath`, `internetOptionRefresh` (`37`), `internetOptionSettingsChanged` (`39`)

## Переменные

- `ErrUnsupported`: Возвращается на неподдерживаемых платформах.
- `wininetDLL`, `procInternetSetOptionW`: Ленивые привязки к `wininet.dll` в Windows.

## Интерфейсы

- `linuxCmdRunner`: Абстрагирует запуск команд, файловый ввод-вывод и чтение переменных окружения в Linux.
- `osProxyBackend`: `Enable`, `Restore`, `Disable`, `Status`.
- `registryStore`: Абстрагирует операции с реестром Windows и уведомление WinINET.

## Типы

### `Manager`
Управляет системным прокси ОС с резервным копированием в JSON.
Поля: `BackupPath string`, `store registryStore`, `backend osProxyBackend`.
Методы: `NewManager`, `Enable`, `Disable`, `Restore`, `Status`, внутр. `ensureBackup`.

### `Status`
Описывает текущее состояние системного прокси ОС.
Поля: `Enabled bool`, `Server string`, `Override string`, `Backend string`.

### Внутренние типы
- `backupState`, `linuxBackend`, `linuxBackupState`, `windowsRegistryStore`.

## Функции

- `FormatShellEnv(proxyAddr string, bypass []string, off bool) (string, error)`: Форматирует POSIX-команды `export` или `unset` для `eval $(trecta env)`.
- Внутренние функции: `defaultLinuxConfigPaths`, `formatGSettingsIgnoreHosts`, `newManagerWithStore`, `newOSProxyBackend`, `newOSRegistryStore`, `normalizeLinuxBypass`, `parseGSettingsIgnoreHosts`, `parseProxyHostPort`, `stripGSettingsQuotes`.
