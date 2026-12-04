# Package `internal/vcr`

Import path: `github.com/baibeicha/trecta/internal/vcr`

Provides a zero-CGO SQLite implementation of `trectacore/vcr.Store` backed by `flecta/db` and `flecta/db/sqlite` (`modernc.org/sqlite`).

## Constants

- `createTableSQL`: SQL DDL creating `vcr_interactions` table and `idx_vcr_lookup` index.

## Interfaces

- `rowScanner`: Unexported interface with `Scan(dest ...any) error`.

## Types

### `SQLiteStore`
Persists VCR interactions in a SQLite database without CGO.
Fields: `mu sync.RWMutex`, `d *db.DB`.
Methods:
- `OpenSQLite(ctx context.Context, dsn string) (*SQLiteStore, error)`: Opens or creates a SQLite VCR database at `dsn` (file path or `:memory:`).
- `(s *SQLiteStore) Clear(ctx context.Context) error`: Deletes all stored interactions.
- `(s *SQLiteStore) Close() error`: Closes the underlying SQLite database.
- `(s *SQLiteStore) Find(ctx context.Context, key corevcr.MatchKey) (*corevcr.Interaction, error)`: Returns the most recent `Interaction` matching `key`, or `corevcr.ErrNotFound`.
- `(s *SQLiteStore) List(ctx context.Context, limit int) ([]corevcr.Interaction, error)`: Returns up to `limit` most recent interactions in chronological order.
- `(s *SQLiteStore) Save(ctx context.Context, item corevcr.Interaction) error`: Stores or updates an `Interaction` in SQLite.

## Functions

- Unexported helpers: `scanInteraction(rs rowScanner) (corevcr.Interaction, error)`.
