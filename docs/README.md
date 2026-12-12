# trecta Documentation

[Русская версия](README.ru.md)

Requires Go `1.27.5`. The repository provides two binaries: `cmd/trecta` (client daemon, TUI, `sysproxy`, `autostart`, `tun`, `sub`, `share`) and `cmd/trecta-server` (slim headless VPS proxy server with zero TUI/SQLite/client dependencies). The corporate Egress Gateway (`internal/egress`) has been extracted to the standalone `trecta-egress` repository.

## CLI & Deployment Reference

- [CLI Reference](en/cli/README.md) — Complete reference for all `trecta` and `trecta-server` commands, subcommands, flags, defaults, and examples.
- [VPS Deployment Runbook](../deploy/README.md) — Docker, Docker Compose, hardened `systemd` unit, and Linux kernel tuning for `trecta-server`.

## Package Reference

- [cmd/trecta](en/packages/cmd_trecta.md) — Client binary entrypoint.
- [cmd/trecta-server](en/packages/cmd_trecta_server.md) — Slim headless VPS server binary entrypoint.
- [internal/cli](en/packages/internal_cli.md) — Client CLI command handlers, daemon lifecycle, and TUN setup.
- [internal/daemon](en/packages/internal_daemon.md) — `flecta` lifecycle integration, Control API, and hot-reload.
- [internal/servercli](en/packages/internal_servercli.md) — Headless VPS server CLI (`serve`, `validate`, `keygen reality`, `server init`).
- [internal/serverrt](en/packages/internal_serverrt.md) — Slim headless VPS runtime (`Runner`, `BuildApp`, health checks, protected reload).
- [internal/config](en/packages/internal_config.md) — YAML/JSON/remote config loading, `.env`, admin/TLS resolution, `.routes.json` overrides, and AST YAML merge.
- [internal/builder](en/packages/internal_builder.md) — Candidate deduplication, latency probing, and pool hierarchy builder.
- [internal/geomgr](en/packages/internal_geomgr.md) — GeoIP/GeoSite cache, downloads, validation, and diagnostic lookups.
- [internal/sub](en/packages/internal_sub.md) — Subscription fetching, URL normalization, and multi-format parsing.
- [internal/ca](en/packages/internal_ca.md) — Local MITM Root CA management and OS trust-store installation.
- [internal/share](en/packages/internal_share.md) — PAC script, `TRECTA://` config URIs, and Unicode QR rendering.
- [internal/sysproxy](en/packages/internal_sysproxy.md) — OS system proxy automation (Windows WinINET, Linux GNOME/KDE/MATE).
- [internal/autostart](en/packages/internal_autostart.md) — OS login autostart (Windows Registry Run, Linux systemd/XDG).
- [internal/vcr](en/packages/internal_vcr.md) — Zero-CGO SQLite VCR store.
- [internal/tui](en/packages/internal_tui.md) — Interactive GoatUI terminal dashboard.
