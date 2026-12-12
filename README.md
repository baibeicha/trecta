# trecta

[Русский](README.ru.md)

Modular proxy daemon, CLI, interactive TUI (`flecta/goatui`), and headless VPS proxy server (`Apache-2.0`), built on [`trectacore`](https://github.com/baibeicha/trectacore) and [`flecta`](https://github.com/baibeicha/flecta).

> [!NOTE]
> The repository provides two binaries:
> - **`cmd/trecta`** — full client daemon, interactive GoatUI TUI, `sysproxy`, `autostart`, `tun`, `sub`, `sync`, and `share`.
> - **`cmd/trecta-server`** — slim headless VPS proxy server (`serve`, `validate`, `keygen reality`, `server init --mode vps`) with zero TUI, SQLite, or client-only dependencies (see [`deploy/README.md`](deploy/README.md)).
>
> The corporate Egress Gateway (`internal/egress`) has been extracted to the standalone `trecta-egress` repository.

## Installation

Requires Go 1.27.5+ (module targets Go 1.27.5).

```sh
# Install pinned release
go install github.com/baibeicha/trecta@v0.1.0-b.2

# Or install latest client binary
go install github.com/baibeicha/trecta@latest
go install github.com/baibeicha/trecta/cmd/trecta@latest

# Or install slim headless VPS server binary
go install github.com/baibeicha/trecta/cmd/trecta-server@latest
```

Make sure `$(go env GOPATH)/bin` is on your `PATH`.

## Quickstart (Windows & Linux)

```sh
# 1. Validate configuration (auto-discovers trecta.yaml or config.yaml if --config is omitted)
trecta validate --config trecta.yaml

# 2. Start proxy daemon, Control API, and interactive GoatUI dashboard in one process
trecta start --config trecta.yaml

# 2b. Or launch detached daemon in background + open TUI (closing TUI or console keeps daemon alive)
trecta start -d --config trecta.yaml

# 3. Or run headless daemon + Control API, and attach TUI separately
trecta serve --config trecta.yaml --listen 127.0.0.1:8080 --admin 127.0.0.1:9091
trecta tui --admin http://127.0.0.1:9091

# 3b. Run detached in the background (survives closing terminal on Linux & Windows)
trecta serve -d --config trecta.yaml
trecta status
trecta stop

# 4. Probe latency, exit IP, country, or check for IP/IPv6 leaks
trecta probe --config trecta.yaml
trecta probe --all
trecta probe --group corp-pool
trecta probe --leak

# 5. Export PAC script, listener/outbound URIs, and QR codes
trecta share --config trecta.yaml --qr --cols 2
trecta share --config trecta.yaml --qr --config-qr
trecta share --config trecta.yaml --pac
```

Common flags for `start` and `serve`:
- `--config <path|url>`: YAML/JSON config file or remote URL (auto-discovers `trecta.yaml` / `config.yaml`)
- `--env <path>`: `.env` file path (auto-discovers `.env` in working directory or config directory)
- `--listen <addr>`: proxy listen address (default `127.0.0.1:8080`)
- `--admin <addr>`: Control API / `flecta` HTTP address (default `127.0.0.1:9091`)
- `--admin-token <token>`: Control API auth token (or set `TRECTA_ADMIN_TOKEN`); required when binding `--admin` to a non-loopback address without `flecta.http.tls`
- `--sysproxy`: enable OS system proxy on start and restore on exit
- `--tun`: enable TUN virtual network adapter
- `--mitm`: enable MITM TLS inspection
- `--vcr-mode <off|record|replay|auto>` and `--vcr-db <path>`: VCR traffic recording/replay
- `--allow-local`: allow proxying to `127.0.0.1/32` (dev only)
- `-d` / `--daemon` (`start` and `serve`): run backend detached in the background (`DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP` on Windows, `Setsid` + `SIGHUP` ignored on Linux) so closing the terminal keeps `trecta` running; `start -d` then opens GoatUI attached to it (or reattaches if already running)
- `--pid-file <path>` and `--log-file <path>` (`start -d` / `serve -d` / `stop` / `status` / `tui`): custom PID state and log file paths (default under OS user cache dir `trecta/`)
- `--hidden`: detach console window on Windows / ignore `SIGHUP` on Unix (used by OS autostart)

## Headless VPS Server (`trecta-server`)

`cmd/trecta-server` is a minimal headless binary (`internal/servercli` + `internal/serverrt`) for VPS deployments without TUI, SQLite, or desktop client dependencies:

```sh
# Generate REALITY X25519 keypair, UUID, and ShortIDs
trecta-server keygen reality

# Initialize a VPS config (presets: all | reality | trojan | ss2022 | https-proxy | mixed)
trecta-server server init --mode vps --preset reality --host your-vps-ip-or-domain

# Validate and run
trecta-server validate --config trecta-server.yaml
trecta-server serve --config trecta-server.yaml --admin 127.0.0.1:9091
```

For Docker, Docker Compose, hardened `systemd` units, and kernel BBR tuning, see [`deploy/README.md`](deploy/README.md) and the [Documentation](docs/README.md).

## Remote `--config` URLs, `.env` Expansion, and Reload

`--config` in `start`, `serve`, `validate`, `exec`, `share`, `sub`, `import`, `sync`, `probe`, `mode`, and `switch` accepts both local paths and HTTP/HTTPS URLs:

- Direct raw HTTP/HTTPS URLs returning YAML or JSON
- Google Drive file links (`https://drive.google.com/file/d/<ID>/view`, `?id=<ID>`)
- Google Docs links (`https://docs.google.com/document/d/<ID>/edit` -> exported as plain text)
- GitHub blob links (`https://github.com/<owner>/<repo>/blob/<branch>/<path>` -> `raw.githubusercontent.com`)
- GitLab blob links (`/-/blob/` -> `/-/raw/`)
- Pastebin links (`https://pastebin.com/<id>` -> `/raw/<id>`)

Remote configs are validated (HTML error/login pages are rejected) and cached locally under `$TRECTA_CACHE_DIR/remote` (or OS user cache dir) with a `.source` sidecar so reloads re-fetch from upstream.

### `.env` Expansion

Configs support `${VAR}` and `${VAR:default}` placeholders:
- If `--env path/to/.env` is passed explicitly, variables from that file overwrite existing environment variables and missing files fail immediately.
- Otherwise, `trecta` auto-discovers `.env` in the current working directory or next to the config file, preserving variables already exported in the parent shell.

### Hot Reload

- In the TUI **Settings** tab, press `R` (or trigger **Reload Config & .env From Disk** in Omnibar `/` / `F2`) to reload config, `.env`, and `.routes.json` overrides without restarting.
- Via Control API: `POST /api/v1/reload`.

## Multi-Source Batch `trecta sync`

`trecta sync` loads proxy sources, deduplicates nodes, probes live latency concurrently, filters/ranks nodes, auto-builds proxy groups (`pool`), optionally seeds `route_groups` and `rule_profiles`, and merges the result into `trecta.yaml` (creating a `.bak` backup by default):

```sh
trecta sync \
  --config trecta.yaml \
  --out trecta.yaml \
  --max-latency 1200ms \
  --top 20 \
  --concurrency 32 \
  --group-by auto \
  https://example.com/sub.txt ./nodes_dir ./urls.txt
```

Supported inputs:
- Subscription URLs (HTTP/HTTPS, including Google Drive/Docs, GitHub/GitLab, Pastebin)
- Local files (`.txt`, `.list`, `.sub`, `.conf`, YAML/JSON) — `.txt` files may contain proxy URIs or a list of subscription URLs
- Local directories (use `--recursive` to walk subdirectories)
- Direct proxy URIs (`vless://`, `ss://`, `trojan://`, `socks5://`, `ssh://`, `wg://`, `masque://`, `trecta://`)

Key flags:
- `--config <path|url>`: base config to merge into
- `--out <path>`: output YAML path (defaults to `--config` or `trecta.yaml`)
- `--rules-file <path>` (alias `--rules`): YAML file with custom `route_groups` and `rule_profiles`
- `--max-latency <duration>`: maximum allowed probe RTT (default `1500ms`)
- `--top <N>`: keep only the `N` fastest nodes (`0` = unlimited)
- `--concurrency <N>`: concurrent probe workers (default `32`)
- `--group-by <auto|protocol|source|both>`: auto-grouping mode (default `auto`)
- `--prefix <str>`: name prefix for managed nodes (default `pub:`)
- `--with-rules`: seed starter `route_groups` and `rule_profiles` when empty (default `true`)
- `--no-check`: skip live latency probing
- `--no-backup`: skip creating `.bak` before overwriting output
- `--dry-run`: run load/dedup/probe/build without writing output file

## Multi-Config Hot-Switching

Switch the running daemon between local configs or remote URLs without restarting listeners:

```sh
# List discovered configs (* marks the active one; falls back to local discovery if daemon is offline)
trecta configs --control http://127.0.0.1:9091

# Hot-switch the running daemon to another config file or URL
trecta switch ./work.yaml
trecta switch https://example.com/travel.yaml --control http://127.0.0.1:9091
```

## TUN, SysProxy, and Autostart

### Linux TUN

```sh
# Check /dev/net/tun, sudo PATH, capabilities, and DNS permissions
trecta tun check

# Configure Linux TUN (self-elevates via sudo/pkexec once):
# - Creates /usr/local/bin/trecta symlink so `sudo trecta ...` works
# - Grants cap_net_admin,cap_net_raw+eip and installs systemd-resolved Polkit rule for rootless TUN
trecta tun install

# Run rootless (on systemd-resolved distros) or with sudo
trecta start --tun
sudo trecta serve --tun

# Remove symlink, Polkit rule, and capabilities
trecta tun uninstall
```

Pass `--rootless=false` to `trecta tun install` if you only want `sudo` mode without granting capabilities, or `--force` to replace a non-symlink `/usr/local/bin/trecta`.

### Windows TUN

```sh
# Check if wintun.dll is present
trecta tun check

# Download/ensure wintun.dll (also auto-downloaded on `trecta start --tun` if missing)
trecta tun install-wintun
```

Run `trecta start --tun` or `trecta serve --tun` from an Administrator shell on Windows.

### SysProxy & Shell Environment

- **Windows**: modifies per-user WinINet proxy settings and restores previous settings on `off` or daemon exit.
- **Linux**: supports GNOME (`org.gnome.system.proxy`), MATE (`org.mate.system.proxy`), and KDE (`kwriteconfig5`/`kwriteconfig6`), and writes `~/.config/trecta/proxy.env`.

```sh
trecta sysproxy on --addr 127.0.0.1:8080
trecta sysproxy status
trecta sysproxy off

# For terminals or WMs without GNOME/KDE proxy settings:
eval $(trecta env --addr 127.0.0.1:8080)
eval $(trecta env --off)
```

### Autostart (`trecta serve`)

- **Windows**: registers `trecta serve --hidden ...` under `HKCU\Software\Microsoft\Windows\CurrentVersion\Run\trecta` so no console window stays open on login.
- **Linux**: installs `~/.config/systemd/user/trecta.service` (`systemctl --user enable`) or falls back to `~/.config/autostart/trecta-serve.desktop` on non-systemd desktops.

```sh
trecta autostart on --config trecta.yaml
trecta autostart status
trecta autostart off
```

## TUI (`flecta/goatui`)

Tabs: `Traffic`, `Routes & Pools`, `Settings`, `Share`, and `Inspector` (`Logs`, `Health`, `Metrics`). Press `/` or `F2` anywhere to open the Omnibar command palette.

### `Routes & Pools` (3 Modes)

Switch modes with `1`, `2`, `3`/`V` (or header buttons):

1. **`[1] Proxies`**: Left pane lists proxy groups (`pool` / `ALL`); right pane shows node cards with live latency badges.
   - `Tab` / `h` / `l`: switch focus between groups and node cards
   - `Enter` / `Space`: select active member in a `select` pool (or inspect)
   - `b`: ping selected node; `B`: benchmark selected group; `T`: benchmark all outbounds
   - `/`: filter nodes; `a`/`n`: add outbound; `G`: add group; `e`: edit; `*`: set default outbound; `x`: delete
2. **`[2] Rules`**: Left pane lists `RouteGroups` (toggleable rule packs) and custom `Routes`; right pane inspects matched domains/processes/ports and rule details.
   - `[` / `]`: cycle `RuleProfiles`
   - `Space`: toggle selected `RouteGroup` on/off; `o`: cycle `RouteGroup` outbound
   - `n`/`a`: add rule; `e`: edit; `J`/`K` (or `Shift+Down`/`Shift+Up`): reorder custom rule; `x`: delete; `E`: What-If route explainer
3. **`[3] Diagram [V]`**: Interactive 3-column topology (`Routing Rules` -> `Proxy Groups` -> `Outbounds`) with draggable cards and wires.
   - `C`: wire/connect mode; `A`: auto-layout; `D`: hide dead nodes; `P`: toggle Metro/Braille wire style
   - `Arrows`: navigate; `Wheel` / `H`/`J`/`K`/`L`: pan; `N`: add rule; `G`: add group; `E`: What-If explainer

Global `Routes & Pools` keys: `M` cycles routing mode (`RULE` / `GLOBAL` / `DIRECT`), `S` edits SSRF policy, `w` / `W` saves live edits to the `.routes.json` override file, `r` refreshes.

## Example `trecta.yaml`

```yaml
trecta:
  version: 1
  mode: rule
  listeners:
    - name: main
      type: mixed
      listen: ${TRECTA_LISTEN:127.0.0.1:8080}
  ssrf:
    deny_private_networks: true
    allow_cidrs: []
    deny_cidrs: []
  dial_timeout: 10s
  idle_timeout: 90s
  outbounds:
    - name: direct
      type: direct
    - name: corp-pool
      type: pool
      pool:
        strategy: url-test
        fail_threshold: 3
        cooldown: 30s
        members: [direct]
  routes:
    - match:
        domain_suffix: [".example.com"]
      outbound: corp-pool
  default_outbound: direct

flecta:
  http:
    addr: ${TRECTA_ADMIN:127.0.0.1:9091}
  goatui:
    title: trecta
```

## Control API (default `http://127.0.0.1:9091`)

- `GET /api/v1/status` — `trectacore.Engine` telemetry counters
- `GET /api/v1/health` — structured backend & subsystem health (`TUN`, `SysProxy`, listeners)
- `GET /api/v1/connections` — recent traffic events from ring buffer (`?limit=N`)
- `GET /api/v1/stream` — live SSE stream of traffic events
- `GET /api/v1/routes` / `POST /api/v1/routes` — active routes, `route_groups`, `rule_profiles`, SSRF policy, and outbounds/pools
- `POST /api/v1/routes/save` — persist routes/overrides to `.routes.json`
- `POST /api/v1/routes/explain` — What-If route resolution for host/port/process/subject
- `POST /api/v1/rule-groups/{name}/toggle` — enable/disable a `RouteGroup` or change its outbound
- `POST /api/v1/rule-profiles/activate` — activate a `RuleProfile`
- `PUT /api/v1/diagram` — save diagram node coordinates
- `GET /api/v1/mode` / `PUT /api/v1/mode` — get/set routing mode (`rule` | `global` | `direct`)
- `POST /api/v1/groups/{name}/select` — select active member in a proxy group
- `POST /api/v1/groups/{name}/test` — benchmark all members of a proxy group
- `GET /api/v1/settings` / `POST /api/v1/settings` / `POST /api/v1/settings/save` — runtime settings (`SysProxy`, `TUN`, `MITM`, `VCR`, `DNS`, `SSRF`, timeouts)
- `GET /api/v1/configs` / `POST /api/v1/configs/switch` — list discovered configs and hot-switch active config
- `POST /api/v1/reload` — hot-reload config, `.env`, and overrides
- `POST /api/v1/shutdown` — graceful shutdown of a running daemon (loopback or `X-Trecta-Token`)
- `POST /api/v1/sysproxy` — toggle OS system proxy
- `POST /api/v1/autostart` — toggle OS autostart for `trecta serve`
- `POST /api/v1/ca/install` — install MITM Root CA into user trust store
- `GET /api/v1/captures` / `GET /api/v1/captures/export.har` / `GET /api/v1/captures/{id}/curl` — MITM HTTP captures, HAR export, and cURL generation
- `GET /api/v1/processes` — active local processes for process-based routing
- `GET /api/v1/share` / `GET /proxy.pac` — share bundle (URIs, `trecta://config`) and PAC script
- `GET /api/v1/probe` / `POST /api/v1/probe` / `POST /api/v1/outbounds/test` / `POST /api/v1/probe/leak` — latency, Geo/IP, outbound benchmarks, and leak checks
- `GET /api/v1/subscriptions` / `POST /api/v1/subscriptions` / `POST /api/v1/subscriptions/update` — manage and refresh URL subscriptions
- `GET /openapi.json` — OpenAPI 3.1 specification
- `GET /healthz`, `GET /readyz`, `GET /metrics` — `flecta` health checks and Prometheus metrics

## License

[Apache License 2.0](LICENSE)
