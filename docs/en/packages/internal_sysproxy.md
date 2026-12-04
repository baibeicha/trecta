# Package `internal/sysproxy`

Import path: `github.com/baibeicha/trecta/internal/sysproxy`

Manages OS-level system proxy settings with JSON backup/restore on Windows (WinINET registry) and Linux (GNOME/KDE/MATE).

## Constants

- `regProxyEnable`, `regProxyServer`, `regProxyOverride`
- `internetSettingsPath`, `internetOptionRefresh` (`37`), `internetOptionSettingsChanged` (`39`)

## Variables

- `ErrUnsupported`: Returned on platforms where OS-level system proxy automation is not implemented.
- `wininetDLL`, `procInternetSetOptionW`: Windows `wininet.dll` lazy bindings.

## Interfaces

- `linuxCmdRunner`: Abstracts Linux command execution, file I/O, and environment lookup.
- `osProxyBackend`: `Enable(proxyAddr string, bypass []string) error`, `Restore() error`, `Disable() error`, `Status() (Status, error)`.
- `registryStore`: Abstracts Windows registry operations and WinINET notification.

## Types

### `Manager`
Manages OS system proxy settings with JSON backup/restore.
Fields: `BackupPath string`, `store registryStore`, `backend osProxyBackend`.
Methods:
- `NewManager(backupPath string) *Manager`
- `(m *Manager) Enable(proxyAddr string, bypass []string) error`
- `(m *Manager) Disable() error`
- `(m *Manager) Restore() error`
- `(m *Manager) Status() (Status, error)`
- Unexported: `ensureBackup()`.

### `Status`
Describes the current OS system proxy state.
Fields: `Enabled bool`, `Server string`, `Override string`, `Backend string`.

### Unexported Types
- `backupState`, `linuxBackend`, `linuxBackupState`, `windowsRegistryStore`.

## Functions

- `FormatShellEnv(proxyAddr string, bypass []string, off bool) (string, error)`: Formats POSIX shell `export` or `unset` commands for `eval $(trecta env)`.
- Unexported helpers: `defaultLinuxConfigPaths`, `formatGSettingsIgnoreHosts`, `newManagerWithStore`, `newOSProxyBackend`, `newOSRegistryStore`, `normalizeLinuxBypass`, `parseGSettingsIgnoreHosts`, `parseProxyHostPort`, `stripGSettingsQuotes`.
