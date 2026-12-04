# Package `internal/share`

Import path: `github.com/baibeicha/trecta/internal/share`

Generates PAC scripts, shareable proxy URIs, and Unicode QR codes for distributing `trecta` listeners and outbounds to other devices.

## Variables

- `base32NoPad`: `base32.StdEncoding.WithPadding(base32.NoPadding)`

## Types

### `Bundle`
Aggregates PAC script, PAC URL, full config URI, and shareable links.
Fields: `Host string`, `ProxyAddr string`, `PACURL string`, `PACScript string`, `ConfigURI string`, `LoopbackOnly bool`, `Links []LinkItem`.

### `ConfigPayload`
Portable routing/proxy configuration embedded in `trecta` config URIs.
Fields: `Version int`, `DefaultOutbound string`, `SSRF trectacore.SSRFConfig`, `DNS trectacore.DNSConfig`, `Outbounds []trectacore.OutboundConfig`, `Routes []trectacore.RouteConfig`, `Subjects []trectacore.SubjectConfig`.

### `LinkItem`
Describes a shareable endpoint or outbound URI.
Fields: `Name string`, `Kind string`, `Scope string` (`"listener"` or `"outbound"`), `URI string`.

### Unexported Compact Serialization Types
- `compactConfig`: Compact JSON representation for `TRECTA://C1/...` URIs.
- `compactDNS`, `compactOutbound`, `compactPool`, `compactRoute`, `compactSSRF`.

## Functions

- `BuildBundle(cfg *trectacore.Config, adminAddr, host string) Bundle`: Constructs a complete sharing bundle for `cfg`, `adminAddr`, and external `host`.
- `ExportConfigURI(cfg *trectacore.Config, includeSecrets bool) (string, error)`: Encodes `cfg` into a QR-Alphanumeric-friendly `TRECTA://C1/<base32(flate(json))>` URI.
- `ExportLinks(cfg *trectacore.Config, host string) []LinkItem`: Builds deduplicated shareable URIs for configured listeners and outbounds.
- `GeneratePAC(proxyAddr string, cfg *trectacore.Config) string`: Builds a standard `FindProxyForURL` script for `proxyAddr` and `cfg` routes.
- `ImportConfigURI(rawURI string) (*trectacore.Config, error)`: Decodes `TRECTA://C1/<base32>` (v2) or `trecta://config?v=1&data=<b64>` (v1).
- `RenderQRGrid(items []LinkItem, cols int) string`: Formats items into a side-by-side multi-column table of QR codes.
- `RenderQRUnicode(data string) (string, error)`: Encodes `data` into a compact UTF-8 half-block QR string.
- Unexported helpers: `allListenersLoopback`, `detectLANHost`, `exportLinksWithMode`, `formatHostForURL`, `isWildcardHost`, `outboundToURI`, `padRightRunes`, `primaryListenerForHost`, `truncateRunes`.
