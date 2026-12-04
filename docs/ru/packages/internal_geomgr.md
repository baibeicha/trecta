# Пакет `internal/geomgr`

Путь импорта: `github.com/baibeicha/trecta/internal/geomgr`

Управляет кэшированием, загрузкой, валидацией, проверкой статуса и диагностическим поиском баз GeoIP и GeoSite.

## Константы

- `DefaultGeoIPURL`: `"https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/geoip.dat"`
- `DefaultGeoSiteURL`: `"https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/geosite.dat"`
- `maxGeoFileBytes`: `64 << 20` (64 МиБ)
- `defaultHTTPTimeout`: `60 * time.Second`
- `defaultDNSTimeout`: `800 * time.Millisecond`

## Переменные

- `DefaultTestGeoIPCodes`: `[]string{"private", "by", "ru", "cn", "us"}`
- `DefaultTestGeoSiteCategories`: `[]string{"by", "ru", "youtube", "github", "telegram", "openai", "ads", "private", "minecraft", "opencode", "google", "cn"}`

## Типы

### `StatusResult`
Описывает пути активных файлов GeoIP/GeoSite, состояние кэша и статистику базы.
Поля: `CacheDir string`, `GeoIPPath string`, `GeoIPExists bool`, `GeoIPSize int64`, `GeoIPModTime time.Time`, `GeoIPURL string`, `GeoSitePath string`, `GeoSiteExists bool`, `GeoSiteSize int64`, `GeoSiteModTime time.Time`, `GeoSiteURL string`, `DisableBuiltinFallback bool`, `ResolveForGeoIP bool`, `Stats *geo.Stats`, `LoadError string`.

### `TestResult`
Отчёт о совпадениях GeoIP-кодов и GeoSite-категорий для целевого хоста или IP.
Поля: `Target string`, `Host string`, `IP string`, `IsIP bool`, `ResolvedIPs []string`, `GeoIPMatches []string`, `GeoSiteMatches []string`, `Stats geo.Stats`.

### `UpdateOptions`
Параметры загрузки для `Update`.
Поля: `GeoIPURL string`, `GeoSiteURL string`, `SkipGeoIP bool`, `SkipGeoSite bool`.

### `UpdateResult`
Сводка завершённых загрузок GeoIP/GeoSite и статистики валидации.
Поля: `GeoIPPath string`, `GeoSitePath string`, `GeoIPURL string`, `GeoSiteURL string`, `GeoIPBytes int64`, `GeoSiteBytes int64`, `Stats geo.Stats`, `UpdatedAt time.Time`.

## Функции

- `ApplyDefaultGeoPaths(cfg *trectacore.Config)`: Заполняет пустые `GeoIPPath` и `GeoSitePath` в `cfg`, если в `GeoCacheDir()` есть читаемые файлы.
- `GeoCacheDir() string`: Возвращает директорию кэша (`TRECTA_GEO_DIR`, `os.UserCacheDir()/trecta/geo` или `os.TempDir()/trecta-geo`).
- `InspectStatus(cfg *trectacore.Config) StatusResult`: Проверяет активные файлы GeoIP/GeoSite, состояние кэша и статистику.
- `TestLookup(cfg *trectacore.Config, target string) (TestResult, error)`: Проверяет `target` по всем загруженным GeoIP-кодам и GeoSite-категориям.
- `TestLookupContext(ctx context.Context, cfg *trectacore.Config, target string) (TestResult, error)`: Вариант `TestLookup` с поддержкой контекста.
- `Update(ctx context.Context, cfg *trectacore.Config, opts UpdateOptions) (UpdateResult, error)`: Загружает `geoip.dat` и/или `geosite.dat` напрямую, валидирует через `geo.Load` и атомарно перемещает на целевые пути.
- Внутренние функции: `cfgGeoIPPath`, `cfgGeoIPURL`, `cfgGeoSitePath`, `cfgGeoSiteURL`, `downloadToTemp`, `effectiveGeoConfig`, `extractTargetHost`, `isReadableFile`, `newDirectHTTPTransport`, `resolveDestPath`, `resolveGeoIPDestPath`, `resolveGeoURL`, `validateHTTPURL`.
