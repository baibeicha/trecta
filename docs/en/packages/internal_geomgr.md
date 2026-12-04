# Package `internal/geomgr`

Import path: `github.com/baibeicha/trecta/internal/geomgr`

Manages GeoIP and GeoSite database caching, downloads, validation, status inspection, and diagnostic lookups.

## Constants

- `DefaultGeoIPURL`: `"https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/geoip.dat"`
- `DefaultGeoSiteURL`: `"https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/geosite.dat"`
- `maxGeoFileBytes`: `64 << 20` (64 MiB)
- `defaultHTTPTimeout`: `60 * time.Second`
- `defaultDNSTimeout`: `800 * time.Millisecond`

## Variables

- `DefaultTestGeoIPCodes`: `[]string{"private", "by", "ru", "cn", "us"}`
- `DefaultTestGeoSiteCategories`: `[]string{"by", "ru", "youtube", "github", "telegram", "openai", "ads", "private", "minecraft", "opencode", "google", "cn"}`

## Types

### `StatusResult`
Describes active GeoIP/GeoSite file locations, cache state, and database stats.
Fields: `CacheDir string`, `GeoIPPath string`, `GeoIPExists bool`, `GeoIPSize int64`, `GeoIPModTime time.Time`, `GeoIPURL string`, `GeoSitePath string`, `GeoSiteExists bool`, `GeoSiteSize int64`, `GeoSiteModTime time.Time`, `GeoSiteURL string`, `DisableBuiltinFallback bool`, `ResolveForGeoIP bool`, `Stats *geo.Stats`, `LoadError string`.

### `TestResult`
Reports matched GeoIP codes and GeoSite categories for a target host or IP.
Fields: `Target string`, `Host string`, `IP string`, `IsIP bool`, `ResolvedIPs []string`, `GeoIPMatches []string`, `GeoSiteMatches []string`, `Stats geo.Stats`.

### `UpdateOptions`
Configures `Update` downloads.
Fields: `GeoIPURL string`, `GeoSiteURL string`, `SkipGeoIP bool`, `SkipGeoSite bool`.

### `UpdateResult`
Summarizes completed GeoIP and GeoSite downloads and validation stats.
Fields: `GeoIPPath string`, `GeoSitePath string`, `GeoIPURL string`, `GeoSiteURL string`, `GeoIPBytes int64`, `GeoSiteBytes int64`, `Stats geo.Stats`, `UpdatedAt time.Time`.

## Functions

- `ApplyDefaultGeoPaths(cfg *trectacore.Config)`: Fills empty `GeoIPPath` and `GeoSitePath` on `cfg` when readable cached files exist in `GeoCacheDir()`.
- `GeoCacheDir() string`: Returns cache directory (`TRECTA_GEO_DIR`, `os.UserCacheDir()/trecta/geo`, or `os.TempDir()/trecta-geo`).
- `InspectStatus(cfg *trectacore.Config) StatusResult`: Inspects active GeoIP and GeoSite files, cache state, and database stats.
- `TestLookup(cfg *trectacore.Config, target string) (TestResult, error)`: Tests `target` against all loaded GeoIP codes and GeoSite categories.
- `TestLookupContext(ctx context.Context, cfg *trectacore.Config, target string) (TestResult, error)`: Context-aware variant of `TestLookup`.
- `Update(ctx context.Context, cfg *trectacore.Config, opts UpdateOptions) (UpdateResult, error)`: Downloads `geoip.dat` and/or `geosite.dat` using a direct HTTP transport, validates with `geo.Load`, and atomically promotes them.
- Unexported helpers: `cfgGeoIPPath`, `cfgGeoIPURL`, `cfgGeoSitePath`, `cfgGeoSiteURL`, `downloadToTemp`, `effectiveGeoConfig`, `extractTargetHost`, `isReadableFile`, `newDirectHTTPTransport`, `resolveDestPath`, `resolveGeoIPDestPath`, `resolveGeoURL`, `validateHTTPURL`.
