# Пакет `internal/vcr`

Путь импорта: `github.com/baibeicha/trecta/internal/vcr`

Реализует `trectacore/vcr.Store` на базе SQLite без CGO через `flecta/db` и `flecta/db/sqlite` (`modernc.org/sqlite`).

## Константы

- `createTableSQL`: SQL DDL для создания таблицы `vcr_interactions` и индекса `idx_vcr_lookup`.

## Интерфейсы

- `rowScanner`: Внутренний интерфейс с методом `Scan(dest ...any) error`.

## Типы

### `SQLiteStore`
Сохраняет VCR-взаимодействия в базе данных SQLite без CGO.
Поля: `mu sync.RWMutex`, `d *db.DB`.
Методы:
- `OpenSQLite(ctx context.Context, dsn string) (*SQLiteStore, error)`: Открывает или создаёт SQLite-базу VCR по `dsn` (путь к файлу или `:memory:`).
- `(s *SQLiteStore) Clear(ctx context.Context) error`: Удаляет все сохранённые взаимодействия.
- `(s *SQLiteStore) Close() error`: Закрывает базу данных SQLite.
- `(s *SQLiteStore) Find(ctx context.Context, key corevcr.MatchKey) (*corevcr.Interaction, error)`: Возвращает последнее `Interaction`, соответствующее `key`, или `corevcr.ErrNotFound`.
- `(s *SQLiteStore) List(ctx context.Context, limit int) ([]corevcr.Interaction, error)`: Возвращает до `limit` последних взаимодействий в хронологическом порядке.
- `(s *SQLiteStore) Save(ctx context.Context, item corevcr.Interaction) error`: Сохраняет или обновляет `Interaction` в SQLite.

## Функции

- Внутренние функции: `scanInteraction(rs rowScanner) (corevcr.Interaction, error)`.
