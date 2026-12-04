# Пакет `internal/sub`

Путь импорта: `github.com/baibeicha/trecta/internal/sub`

Загружает, парсит и объединяет подписки на прокси в форматах `TRECTA` config URI, YAML/JSON и списков прокси URI (raw/Base64).

## Константы

- `maxSubscriptionBytes = 4 << 20` (4 МиБ)
- `defaultFetchTimeout = 30 * time.Second`

## Переменные

- `driveConfirmFormActionRe`, `driveHiddenInputRe`, `htmlNameAttrRe`, `htmlValueAttrRe`, `driveConfirmHrefRe`: Регулярные выражения для страниц подтверждения Google Drive.
- `allowedListExtensions`: `.txt`, `.list`, `.sub`, `.conf`, `""`.
- `directProxySchemes`: `vless`, `ss`, `shadowsocks`, `trojan`, `socks5`, `socks`, `socks5h`, `ssh`, `wg`, `wireguard`, `masque`, `trecta`.

## Типы

- `LoadOptions`: Параметры загрузки для `LoadSources`.
- `LoadedCandidate`: Отдельный прокси-кандидат с информацией об источнике и тегом.
- `Parsed`: Извлечённые outbounds, routes и опциональные настройки DNS/SSRF.
- `SourceReport`: Итог загрузки одного источника.
- `Status`: Состояние и список узлов подписки в рантайме.
- Внутренние типы: `rawConfigDoc`, `rawConfigEnvelope`.

## Функции

- `DefaultTagPrefix(subName string) string`
- `FetchURL(ctx context.Context, client *http.Client, rawURL string, insecure bool) ([]byte, error)`
- `IsHTTPURL(raw string) bool`
- `LoadSources(ctx context.Context, inputs []string, opts LoadOptions) ([]LoadedCandidate, []SourceReport, error)`
- `MergeOutbounds(cfg *trectacore.Config, subName string, nodes []trectacore.OutboundConfig) []string`
- `MergeOutboundsWithPrefix(cfg *trectacore.Config, subName, tagPrefix string, nodes []trectacore.OutboundConfig) []string`
- `NormalizeShareURL(rawURL string) (string, error)`
- `Parse(raw []byte, tagPrefix string) (*Parsed, error)`
- Внутренние функции: `cloneDNS`, `cloneOutbound`, `cloneRoutes`, `cloneSSRF`, `decodeBase64Flexible`, `doFetchOnce`, `extractGoogleDriveConfirmURL`, `filterBuiltinOutbounds`, `finalizeStructuredParsed`, `firstNonEmpty`, `hasTopLevelYAMLKey`, `isBuiltinOutbound`, `isGoogleDriveHost`, `isGoogleLoginPage`, `isTrectaConfigURI`, `isTruthy`, `loadDirSource`, `loadDirectURI`, `loadFileSource`, `loadURLSource`, `looksLikeHTML`, `newDirectHTTPTransport`, `nextUnnamed`, `normalizeGoogleDriveURL`, `normalizeHostPort`, `outboundsToCandidates`, `parseHTTPURI`, `parseMASQUEURI`, `parsePayload`, `parseProxyURI`, `parseSSHURI`, `parseShadowsocksURI`, `parseSocksURI`, `parseStructuredConfig`, `parseTrectaConfigURI`, `parseTrojanURI`, `parseURIList`, `parseURLWithFallback`, `parseVLESSURI`, `parseWireGuardURI`, `rewriteOutboundRefs`, `sanitizeNodeName`, `sanitizeSourceName`, `shouldSkipDirFile`, `sourceNameFromURL`, `splitCleanPath`, `splitNonEmptyCSV`, `splitSubscriptionURLs`, `stripWhitespace`, `tryDecodeBase64Payload`, `uniquePrefixedName`.
