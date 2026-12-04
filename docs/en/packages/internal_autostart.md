# Package `internal/autostart`

Import path: `github.com/baibeicha/trecta/internal/autostart`

Manages OS per-user autostart registration for `trecta serve` on Windows (`HKCU\...\Run`) and Linux (`systemd --user` or XDG autostart).

## Constants

- `ValueName = "trecta"`
- `DefaultAdminAddr = "127.0.0.1:9091"`
- Unexported: `systemdUnitName = "trecta.service"`, `xdgDesktopName = "trecta-serve.desktop"`, `winRunRegPath`.

## Variables

- `ErrUnsupported`: Returned when the host OS has no autostart implementation.

## Interfaces

- `Backend`: `Enable(opts Options) error`, `Disable() error`, `Status() (Status, error)`.
- Unexported: `linuxRunner`, `windowsRunStore`.

## Types

### `Manager`
Manages OS autostart entries without altering proxy routing config.
Fields: `backend Backend`.
Methods:
- `NewManager() *Manager`
- `NewManagerWithBackend(b Backend) *Manager`
- `(m *Manager) Enable(opts Options) error`
- `(m *Manager) Disable() error`
- `(m *Manager) Status() (Status, error)`

### `Options`
Configures the `trecta serve` command registered for autostart.
Fields: `BinaryPath string`, `ConfigPath string`, `EnvPath string`, `AdminAddr string`, `Hidden bool`.

### `Status`
Describes the current OS autostart state.
Fields: `Enabled bool`, `Backend string`, `Target string`, `Command string`.

### Unexported Types
- `linuxBackend`, `winRegistryRunStore`, `windowsBackend`.

## Functions

- `BuildServeArgs(opts Options) []string`: Builds deterministic argv (`serve` + config/env/admin flags).
- `FormatSystemdUnit(opts Options) string`: Renders `~/.config/systemd/user/trecta.service`.
- `FormatWindowsRunCommand(opts Options) string`: Formats a quoted Windows Run registry command line.
- `FormatXDGDesktop(opts Options) string`: Renders `~/.config/autostart/trecta-serve.desktop`.
- Unexported helpers: `extractINIField`, `formatExecLine`, `newManagerWithBackend`, `newOSBackend`, `quotePOSIXExecArg`, `quoteWindowsArg`.
