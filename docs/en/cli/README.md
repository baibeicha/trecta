# trecta CLI Reference

`trecta` is a modular proxy daemon and TUI monitor backed by `trectacore` and `flecta`. This repository also ships `trecta-server` (`cmd/trecta-server`), a slim headless VPS proxy server without TUI, SQLite, or client-only dependencies (see [Headless VPS Server (`trecta-server`)](#headless-vps-server-trecta-server)). The corporate Egress Gateway (`internal/egress`) has been extracted to the standalone `trecta-egress` repository.

## Global Usage

```text
trecta <command> [flags]
```

## Daemon & UI Commands

### `start`

Start the proxy daemon, Control API, and interactive GoatUI dashboard. Use `-d`/`--daemon` to run detached in the background.

Flags:
- `--config <path>`: Path to YAML/JSON config file or remote URL (auto-discovers `trecta.yaml` / `config.yaml` if omitted).
- `--env <path>`: Path to `.env` file (auto-discovers `.env` in working or config directory).
- `--listen <addr>`: Proxy listen address (default `127.0.0.1:8080`).
- `--admin <addr>`: Control API / flecta HTTP listen address (default `127.0.0.1:9091`).
- `--admin-token <token>`: Control API auth token (or set `TRECTA_ADMIN_TOKEN`). Required when binding `--admin` to a non-loopback address without `flecta.http.tls`.
- `--allow-local`: Allow proxying to `127.0.0.1/32` (default `false`, dev only).
- `--sysproxy`: Enable OS system proxy on start and restore on exit (default `false`).
- `--tun`: Enable TUN virtual network adapter (requires admin/Wintun or `CAP_NET_ADMIN`, default `false`).
- `--mitm`: Enable MITM TLS inspection (default `false`).
- `--hidden`: Detach console window on Windows (used by OS autostart, default `false`).
- `-d`, `--daemon`: Run backend detached in the background (default `false`).
- `--pid-file <path>`: PID state file path for `-d`/`--daemon`.
- `--log-file <path>`: Log output file path for `-d`/`--daemon`.
- `--vcr-mode <mode>`: VCR mode override (`off|record|replay|auto`).
- `--vcr-db <path>`: SQLite VCR database path.

Examples:
```bash
# Start interactively with auto-discovered trecta.yaml
trecta start

# Start detached in background on Linux/Windows
trecta start -d --config /etc/trecta/trecta.yaml --sysproxy

# Start with a remote config URL
trecta start --config https://example.com/trecta.yaml
```

### `serve`

Start headless proxy listener and flecta Control API without launching the TUI. Accepts the same flags as `start`.

Examples:
```bash
trecta serve --config trecta.yaml --listen 127.0.0.1:8080 --admin 127.0.0.1:9091
trecta serve -d --tun --mitm
```

### `stop`

Stop a running background `trecta` daemon cleanly.

Flags:
- `--pid-file <path>`: PID state file path.
- `--admin <addr>`: Control API address (for stopping without PID file).
- `--timeout <duration>`: Maximum wait for graceful shutdown (default `15s`).
- `--force`: Force terminate process if graceful HTTP/SIGTERM shutdown fails (default `false`).

Examples:
```bash
trecta stop
trecta stop --admin 127.0.0.1:9091 --timeout 10s --force
```

### `status`

Show status of the background or reachable `trecta` daemon.

Flags:
- `--pid-file <path>`: PID state file path.
- `--admin <addr>`: Control API address.
- `--json`: Output JSON (default `false`).

Examples:
```bash
trecta status
trecta status --json
```

### `tui`

Launch standalone GoatUI monitor connected to Control API (auto-discovers PID file if `--admin` is omitted).

Flags:
- `--admin <url>`: `trecta` Control API URL (default `http://127.0.0.1:9091`).
- `--pid-file <path>`: PID state file path.

Examples:
```bash
trecta tui
trecta tui --admin http://127.0.0.1:9091
```

## OS & Environment Integration

### `sysproxy`

Manage OS system proxy on Windows and Linux (GNOME/KDE).

Subcommands:
- `on`: Enable system proxy.
- `off`: Disable system proxy.
- `status`: Print current system proxy status.

Flags:
- `--addr <addr>`: Proxy address for `on` (default `127.0.0.1:8080`).

Examples:
```bash
trecta sysproxy on --addr 127.0.0.1:8080
trecta sysproxy status
trecta sysproxy off
```

### `autostart`

Manage login autostart for `trecta serve` on Windows (Registry Run key) and Linux (systemd user service / XDG autostart).

Subcommands:
- `on`: Enable autostart.
- `off`: Disable autostart.
- `status`: Show autostart status.

Flags:
- `--config <path>`: Path to `trecta` YAML/JSON config.
- `--env <path>`: Path to `.env` file.
- `--admin <addr>`: Optional non-default Control API address.

### `env`

Print shell proxy exports (`HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY`, etc.).

Flags:
- `--addr <addr>`: Proxy listen address for shell exports (default `127.0.0.1:8080`).
- `--off`: Print `unset` commands instead of exports (default `false`).

Examples:
```bash
eval $(trecta env)
eval $(trecta env --off)
```

### `ca`

Manage local MITM Root CA.

Subcommands:
- `init`: Generate Root CA keypair if not present.
- `install`: Install Root CA into the OS trust store.
- `path`: Print CA directory path.

Flags:
- `--dir <path>`: CA directory (defaults to trecta CA dir).

### `tun`

Inspect or set up TUN backend.

Subcommands:
- `check`: Inspect TUN capabilities and prerequisites.
- `install`: Set up TUN binary/permissions on Linux.
- `uninstall`: Remove Linux TUN setup.
- `install-wintun`: Download/install `wintun.dll` on Windows.

Flags:
- `--setcap`: Grant `cap_net_admin,cap_net_raw+eip` on Linux binary (`tun install`, default `false`).
- `--rootless`: Configure rootless `CAP_NET_ADMIN` + `systemd-resolved` polkit rule on Linux (default `true`).
- `--force`: Overwrite non-symlink `/usr/local/bin/trecta` (`tun install`, default `false`).

Examples:
```bash
# Linux rootless TUN setup
sudo trecta tun install --setcap

# Windows Wintun setup
trecta tun install-wintun
```

### `exec`

Run a command through `trecta` with VCR record/replay.

Flags:
- `--record`: Record HTTP traffic to VCR store (default `false`).
- `--replay`: Replay HTTP traffic from VCR store (default `false`).
- `--vcr-db <path>`: SQLite VCR database path (default `trecta-vcr.sqlite`).
- `--config <path>`: Optional config file.
- `--env <path>`: Path to `.env` file.
- `--allow-local`: Allow proxying to `127.0.0.1/32` (default `false`).

Examples:
```bash
trecta exec --record --vcr-db test.sqlite -- curl https://api.example.com/v1/health
trecta exec --replay --vcr-db test.sqlite -- go test ./...
```

## Config, Subscriptions & Sharing

### `share`

Generate PAC script, outbound share URIs, full config QR, and table QR.

Flags:
- `--config <path>`: Path to `trecta` YAML/JSON config.
- `--env <path>`: Path to `.env` file.
- `--host <host>`: LAN/public host IP or hostname for shared links and PAC.
- `--pac`: Output PAC script.
- `--qr`: Render QR code in terminal.

### `sub`

Manage proxy URL subscriptions.

Subcommands:
- `list`: List configured subscriptions.
- `add <name> <url>`: Add a subscription.
- `update [name]`: Fetch and update subscription(s).
- `remove <name>`: Remove a subscription.

Flags:
- `--config <path>`: Path to `trecta` YAML/JSON config.
- `--env <path>`: Path to `.env` file.

### `import`

Import proxy config, share URI, or subscription (or delegate to `sync` with `--check`/`--out`/paths).

Flags:
- `--config <path>`: Target config path.
- `--env <path>`: Path to `.env` file.
- `--save`: Persist imported outbounds/routes to `.routes.json` (default `false`).
- `--insecure`: Skip TLS verification when fetching URL (default `false`).

### `sync`

Load, deduplicate, probe, group, and merge proxy sources into `trecta.yaml`.

Flags:
- `--config <path>`: Path to existing `trecta` YAML config.
- `--env <path>`: Path to `.env` file.
- `--out <path>`: Output `trecta` YAML path (defaults to `--config` or `trecta.yaml`).
- `--max-latency <duration>`: Maximum allowed probe latency (default `1500ms`).
- `--top <n>`: Keep only top N fastest nodes (`0` = unlimited, default `0`).
- `--concurrency <n>`: Number of concurrent probe workers (default `32`).
- `--timeout <duration>`: Per-node probe timeout (default `4s`).
- `--test-url <url>`: URL used for latency probing (default `https://www.gstatic.com/generate_204`).
- `--group-by <mode>`: Auto-grouping mode (`auto|protocol|source|both`, default `auto`).
- `--prefix <str>`: Name prefix for managed public outbounds (default `pub:`).
- `--with-rules`: Seed starter `route_groups` and `rule_profiles` when empty (default `true`).
- `--rules-file <path>` / `--rules <path>`: Path to YAML file with custom `route_groups` and `rule_profiles`.
- `--recursive`: Recursively walk directory inputs (default `false`).
- `--insecure`: Skip TLS verification when fetching subscription URLs (default `false`).
- `--no-check`: Skip live latency probing and keep all deduplicated nodes (default `false`).
- `--no-backup`: Do not create `.bak` before overwriting YAML (default `false`).
- `--fresh`: Ignore existing config outbounds and generate a standalone config (default `false`).
- `--dry-run`: Run load/dedup/probe/build without writing output file (default `false`).

Examples:
```bash
# Generate a fresh standalone trecta.yaml from a subscription URL
trecta sync --fresh --out trecta.yaml https://example.com/sub.txt

# Merge local subscription files, keep top 20 fastest nodes
trecta sync --config trecta.yaml --top 20 --max-latency 800ms ./subs/
```

### `probe`

Measure proxy latency, exit IP, group benchmarks (`--group`), or leaks (`--leak`).

Flags:
- `--config <path>`: Path to `trecta` YAML/JSON config.
- `--env <path>`: Path to `.env` file.
- `--outbound <name>`: Specific outbound to probe (default = `DefaultOutbound`).
- `--group <name>`: Benchmark all members of a proxy group / pool.
- `--leak`: Compare direct vs proxy exit IP to detect IP/IPv6 leaks (default `false`).
- `--all`: Benchmark all configured outbounds (default `false`).
- `--url <url>`: Override latency test URL.
- `--geo-url <url>`: Override exit Geo/IP JSON URL.

### `mode`

Get or set global routing mode (`rule|global|direct`).

Flags:
- `--config <path>`: Path to `trecta` YAML/JSON config.
- `--env <path>`: Path to `.env` file.
- `--admin <addr>`: Control API address for live update (default `127.0.0.1:9091`).

Examples:
```bash
trecta mode
trecta mode global
```

### `configs`

List discovered configuration files (`*` = active).

Flags:
- `--control <url>`: `trecta` Control API URL (default `http://127.0.0.1:9091`).

### `switch`

Hot-switch the running daemon to another config file.

Flags:
- `--control <url>`: `trecta` Control API URL (default `http://127.0.0.1:9091`).

Examples:
```bash
trecta switch /etc/trecta/work.yaml
```

### `geo`

Inspect, update, or test GeoIP/GeoSite databases.

Subcommands:
- `status`: Show installed GeoIP/GeoSite database paths and metadata.
- `update`: Download/update `geoip.dat` and `geosite.dat`.
- `test <domain-or-ip>`: Test GeoIP/GeoSite matching for a domain or IP.

Flags:
- `--config <path>`: Path to `trecta` YAML/JSON config.
- `--env <path>`: Path to `.env` file.
- `--geoip-url <url>`: Override `geoip.dat` download URL.
- `--geosite-url <url>`: Override `geosite.dat` download URL.
- `--skip-geoip`: Skip downloading `geoip.dat` (default `false`).
- `--skip-geosite`: Skip downloading `geosite.dat` (default `false`).
- `--json`: Output result as JSON (default `false`).

Examples:
```bash
trecta geo status
trecta geo update
trecta geo test google.com
```

### `validate`

Validate `trecta` YAML/JSON configuration.

Flags:
- `--config <path>`: Path to YAML/JSON config file.
- `--env <path>`: Path to `.env` file.

### `version`

Print `trecta` version (`version`, `-v`, `--version`).

---

## Headless VPS Server (`trecta-server`)

`trecta-server` (`cmd/trecta-server`) is a slim headless binary for VPS deployments with zero TUI, SQLite, or desktop client dependencies. See [`deploy/README.md`](../../../deploy/README.md) for Docker, Docker Compose, and `systemd` packaging.

```text
trecta-server <command> [flags]
```

### `trecta-server serve`

Start headless VPS proxy listeners and admin/health HTTP endpoints (`/healthz`, `/readyz`, `/metrics`, `POST /api/v1/reload`).

Flags:
- `--config <path>`: Path to YAML/JSON config file or remote URL (defaults to `trecta.yaml` / `config.yaml` if present).
- `--env <path>`: Path to `.env` file (auto-discovers `.env` in working or config directory).
- `--listen <addr>`: Proxy listen address override (default `:443`).
- `--admin <addr>`: Control API / `flecta` HTTP listen address (default `127.0.0.1:9091`).
- `--admin-token <token>`: Admin API auth token (or set `TRECTA_ADMIN_TOKEN`). Sent via `X-Trecta-Token` or `Authorization: Bearer <token>`.
- `--allow-local`: Allow proxying to `127.0.0.1/32` (default `false`, dev only).

> [!IMPORTANT]
> `trecta-server serve` refuses to bind `--admin` (or `flecta.http.addr` / `control_api_addr`) to a non-loopback address unless `--admin-token` / `TRECTA_ADMIN_TOKEN` is set or TLS is configured via `flecta.http.tls` (`tls: true`, `tls.enabled: true`, or `tls_cert` + `tls_key`).

Examples:
```bash
trecta-server serve --config trecta-server.yaml
TRECTA_ADMIN_TOKEN=secret trecta-server serve --config trecta-server.yaml --admin 0.0.0.0:9091
```

### `trecta-server validate`

Validate `trecta-server` YAML/JSON configuration (including remote URLs and `.env` expansion).

Flags:
- `--config <path>`: Path to YAML/JSON config file.
- `--env <path>`: Path to `.env` file (auto-discovers `.env` if omitted).

### `trecta-server keygen reality`

Generate a REALITY X25519 keypair, UUIDv4, and hex ShortIDs.

Flags:
- `--short-ids <n>`: Number of 8-byte hex short IDs to generate (default `2`).
- `--json`: Output as JSON (default `false`).

Examples:
```bash
trecta-server keygen reality
trecta-server keygen reality --short-ids 4 --json
```

### `trecta-server server init`

Bootstrap a VPS server configuration (`trecta-server.yaml`) and print client share URIs (and optional Unicode QR code).

Flags:
- `--mode <mode>`: Server mode (currently `vps`, default `vps`).
- `--preset <preset>`: VPS listener preset (`all|reality|trojan|ss2022|https-proxy|mixed`, default `all`).
- `--host <host>`: Server public IP or domain (default `example.com`).
- `--listen <addr>`: Primary listener address (default `:443`).
- `--dest <host:port>`: REALITY fallback destination (default `www.microsoft.com:443`).
- `--sni <name>`: REALITY server name / SNI (default `www.microsoft.com`).
- `--out <path>`: Output YAML path (default `trecta-server.yaml`; use `-` for stdout).
- `--stdout`: Write YAML to stdout instead of a file (default `false`).
- `--qr`: Print Unicode QR code for the primary share URI (default `true`).

Examples:
```bash
# Full VPS bundle (:443 VLESS+REALITY, :8443 Trojan, :8388 SS2022)
trecta-server server init --mode vps --host your-vps-ip-or-domain

# Single listener presets
trecta-server server init --mode vps --preset reality --host your-vps-ip-or-domain
trecta-server server init --mode vps --preset trojan --host your-vps-ip-or-domain
trecta-server server init --mode vps --preset ss2022 --host your-vps-ip-or-domain
trecta-server server init --mode vps --preset https-proxy --listen :8443
trecta-server server init --mode vps --preset mixed --listen :1080
```

### `trecta-server version` / `help`

Print `trecta-server` version (`version`, `-v`, `--version`) or usage (`help`, `-h`, `--help`).
