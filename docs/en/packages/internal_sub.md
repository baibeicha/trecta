# Package `internal/sub`

Import path: `github.com/baibeicha/trecta/internal/sub`

Fetches, parses, and merges proxy subscription feeds in `TRECTA` config URI, YAML/JSON config, and raw/Base64 proxy URI list formats.

## Constants

- `maxSubscriptionBytes = 4 << 20` (4 MiB)
- `defaultFetchTimeout = 30 * time.Second`

## Variables

- `driveConfirmFormActionRe`, `driveHiddenInputRe`, `htmlNameAttrRe`, `htmlValueAttrRe`, `driveConfirmHrefRe`: Regexes for Google Drive virus-scan confirmation pages.
- `allowedListExtensions`: `.txt`, `.list`, `.sub`, `.conf`, `""`.
- `directProxySchemes`: `vless`, `ss`, `shadowsocks`, `trojan`, `socks5`, `socks`, `socks5h`, `ssh`, `wg`, `wireguard`, `masque`, `trecta`.

## Types

### `LoadOptions`
Controls how `LoadSources` fetches, walks, and parses inputs.
Fields: `Recursive bool`, `IncludeYAML bool`, `Insecure bool`, `Timeout time.Duration`, `HTTPClient *http.Client`.

### `LoadedCandidate`
Represents a single proxy outbound parsed from a subscription source, retaining provenance and extracted fragment tag.
Fields: `Outbound trectacore.OutboundConfig`, `SourceName string`, `SourceKind string` (`"url" | "uri" | "file"`), `SourcePath string`, `Tag string`.

### `Parsed`
Holds outbounds, routes, and optional network settings extracted from a subscription payload.
Fields: `Outbounds []trectacore.OutboundConfig`, `Routes []trectacore.RouteConfig`, `DefaultOutbound string`, `SSRF *trectacore.SSRFConfig`, `DNS *trectacore.DNSConfig`.

### `SourceReport`
Summarizes the outcome of loading one input source.
Fields: `Input string`, `SourceName string`, `Kind string` (`"url" | "uri" | "file" | "dir"`), `Parsed int`, `Error string`.

### `Status`
Describes the runtime state and node inventory of a subscription feed.
Fields: `Name string`, `URL string`, `Enabled bool`, `UpdateInterval time.Duration`, `TagPrefix string`, `LastUpdated time.Time`, `LastError string`, `NodeCount int`, `Nodes []string`.

### Unexported Types
- `rawConfigDoc`, `rawConfigEnvelope`.

## Functions

- `DefaultTagPrefix(subName string) string`: Returns the deterministic outbound name prefix for `subName`.
- `FetchURL(ctx context.Context, client *http.Client, rawURL string, insecure bool) ([]byte, error)`: Downloads a subscription/config payload (up to 4 MiB), normalizing viewer links (Google Drive, Google Docs, GitHub/GitLab blob, Pastebin).
- `IsHTTPURL(raw string) bool`: Reports whether `raw` starts with `http://` or `https://`.
- `LoadSources(ctx context.Context, inputs []string, opts LoadOptions) ([]LoadedCandidate, []SourceReport, error)`: Loads proxy candidates from HTTP(S) URLs, direct proxy URIs, local files, and directories.
- `MergeOutbounds(cfg *trectacore.Config, subName string, nodes []trectacore.OutboundConfig) []string`: Replaces previously imported outbounds for `subName` while preserving manual outbounds.
- `MergeOutboundsWithPrefix(cfg *trectacore.Config, subName, tagPrefix string, nodes []trectacore.OutboundConfig) []string`: Like `MergeOutbounds` with custom `tagPrefix`.
- `NormalizeShareURL(rawURL string) (string, error)`: Converts web viewer URLs into direct raw-download URLs.
- `Parse(raw []byte, tagPrefix string) (*Parsed, error)`: Auto-detects format and parses outbounds/routes/DNS/SSRF.
- Unexported helpers: `cloneDNS`, `cloneOutbound`, `cloneRoutes`, `cloneSSRF`, `decodeBase64Flexible`, `doFetchOnce`, `extractGoogleDriveConfirmURL`, `filterBuiltinOutbounds`, `finalizeStructuredParsed`, `firstNonEmpty`, `hasTopLevelYAMLKey`, `isBuiltinOutbound`, `isGoogleDriveHost`, `isGoogleLoginPage`, `isTrectaConfigURI`, `isTruthy`, `loadDirSource`, `loadDirectURI`, `loadFileSource`, `loadURLSource`, `looksLikeHTML`, `newDirectHTTPTransport`, `nextUnnamed`, `normalizeGoogleDriveURL`, `normalizeHostPort`, `outboundsToCandidates`, `parseHTTPURI`, `parseMASQUEURI`, `parsePayload`, `parseProxyURI`, `parseSSHURI`, `parseShadowsocksURI`, `parseSocksURI`, `parseStructuredConfig`, `parseTrectaConfigURI`, `parseTrojanURI`, `parseURIList`, `parseURLWithFallback`, `parseVLESSURI`, `parseWireGuardURI`, `rewriteOutboundRefs`, `sanitizeNodeName`, `sanitizeSourceName`, `shouldSkipDirFile`, `sourceNameFromURL`, `splitCleanPath`, `splitNonEmptyCSV`, `splitSubscriptionURLs`, `stripWhitespace`, `tryDecodeBase64Payload`, `uniquePrefixedName`.
