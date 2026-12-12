# Package `internal/servercli`

Import path: `github.com/baibeicha/trecta/internal/servercli`

Implements the CLI entrypoint for the slim headless `trecta-server` binary (`serve`, `validate`, `keygen reality`, `server init --mode vps`, `version`, `help`).

## Constants

- `version = "0.1.0-b.8"`

## Types

- Unexported output/YAML structs: `realityKeygenOutput`, `serverYAMLDoc`, `serverTrectaSection`, `serverSSRFSection`, `serverFlectaSection`, `serverFlectaHTTP`.

## Functions

- `Main()`: Parses `os.Args[1]` and dispatches to `trecta-server` subcommand handlers.
- Command handlers: `runServe`, `runValidate`, `runKeygen`, `runKeygenReality`, `runServer`, `runServerInit`.
- Config & validation helpers: `parseServeFlags`, `validateEngineConfig` (registers `presets.DefaultRegistry()` + `xtransports.RegisterAll` and `presets.DefaultInboundRegistry()` + `xtransports.RegisterInboundAll`).
- URI & crypto helpers: `formatVLESSRealityURI`, `formatTrojanURI`, `formatSSURI`, `siblingListenAddr`, `extractPort`, `generateUUIDv4`, `generateRandomHex`, `generateBase64Key`, `printUsage`.
