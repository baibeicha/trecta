# Пакет `internal/ca`

Путь импорта: `github.com/baibeicha/trecta/internal/ca`

Управляет локальными файлами сертификата и ключа MITM Root CA `trecta`, а также установкой в хранилище доверенных сертификатов ОС.

## Функции

- `DefaultDir() string`: Возвращает директорию по умолчанию для хранения Root CA `trecta`.
- `DefaultPaths(dir string) (string, string)`: Возвращает пути `(certPath, keyPath)` по умолчанию внутри `dir` (или `DefaultDir()`).
- `Init(certPath, keyPath string) (*mitm.CA, error)`: Генерирует и сохраняет новый Root CA по путям `certPath` и `keyPath`, если они отсутствуют.
- `InstallUserRoot(certPath string) error`: Устанавливает сертификат CA в хранилище доверенных корневых центров сертификации текущего пользователя Windows через `certutil`.
- `LoadOrCreate(certPath, keyPath string) (*mitm.CA, error)`: Загружает существующий Root CA или генерирует новый.
- Внутренние функции: `setHiddenCmdAttr(cmd *exec.Cmd)`.
