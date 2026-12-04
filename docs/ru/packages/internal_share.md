# Пакет `internal/share`

Путь импорта: `github.com/baibeicha/trecta/internal/share`

Генерирует PAC-скрипты, URI для обмена конфигурациями и Unicode QR-коды для распространения слушателей и исходящих прокси `trecta`.

## Переменные

- `base32NoPad`: `base32.StdEncoding.WithPadding(base32.NoPadding)`

## Типы

### `Bundle`
Объединяет PAC-скрипт, PAC URL, URI полной конфигурации и ссылки для обмена.
Поля: `Host string`, `ProxyAddr string`, `PACURL string`, `PACScript string`, `ConfigURI string`, `LoopbackOnly bool`, `Links []LinkItem`.

### `ConfigPayload`
Переносимая конфигурация маршрутизации/прокси, встраиваемая в URI конфигурации `trecta`.
Поля: `Version int`, `DefaultOutbound string`, `SSRF trectacore.SSRFConfig`, `DNS trectacore.DNSConfig`, `Outbounds []trectacore.OutboundConfig`, `Routes []trectacore.RouteConfig`, `Subjects []trectacore.SubjectConfig`.

### `LinkItem`
Описывает URI слушателя или исходящего прокси для обмена.
Поля: `Name string`, `Kind string`, `Scope string` (`"listener"` или `"outbound"`), `URI string`.

### Внутренние типы компактной сериализации
- `compactConfig`, `compactDNS`, `compactOutbound`, `compactPool`, `compactRoute`, `compactSSRF`.

## Функции

- `BuildBundle(cfg *trectacore.Config, adminAddr, host string) Bundle`: Формирует полный набор данных для обмена.
- `ExportConfigURI(cfg *trectacore.Config, includeSecrets bool) (string, error)`: Кодирует `cfg` в URI формата `TRECTA://C1/<base32(flate(json))>`.
- `ExportLinks(cfg *trectacore.Config, host string) []LinkItem`: Формирует дедуплицированные URI для слушателей и outbounds.
- `GeneratePAC(proxyAddr string, cfg *trectacore.Config) string`: Генерирует скрипт `FindProxyForURL`.
- `ImportConfigURI(rawURI string) (*trectacore.Config, error)`: Декодирует `TRECTA://C1/<base32>` (v2) или `trecta://config?v=1&data=<b64>` (v1).
- `RenderQRGrid(items []LinkItem, cols int) string`: Форматирует элементы в многоколоночную таблицу QR-кодов.
- `RenderQRUnicode(data string) (string, error)`: Кодирует `data` в компактный UTF-8 QR-код.
- Внутренние функции: `allListenersLoopback`, `detectLANHost`, `exportLinksWithMode`, `formatHostForURL`, `isWildcardHost`, `outboundToURI`, `padRightRunes`, `primaryListenerForHost`, `truncateRunes`.
