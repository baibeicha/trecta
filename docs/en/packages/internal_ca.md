# Package `internal/ca`

Import path: `github.com/baibeicha/trecta/internal/ca`

Manages the local `trecta` MITM Root CA certificate and key files and optional OS trust-store installation.

## Functions

- `DefaultDir() string`: Returns the default directory for storing `trecta`'s Root CA.
- `DefaultPaths(dir string) (string, string)`: Returns the default `(certPath, keyPath)` under `dir` (or `DefaultDir()`).
- `Init(certPath, keyPath string) (*mitm.CA, error)`: Generates and saves a new Root CA at `certPath` and `keyPath` if not already present.
- `InstallUserRoot(certPath string) error`: Installs the CA certificate into the current user's Windows Trusted Root Certification Authorities store via `certutil` (or OS-specific handler).
- `LoadOrCreate(certPath, keyPath string) (*mitm.CA, error)`: Loads an existing Root CA from `certPath`/`keyPath` or generates a new one.
- Unexported helpers: `setHiddenCmdAttr(cmd *exec.Cmd)`.
