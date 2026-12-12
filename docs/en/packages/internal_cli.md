# Package `internal/cli`

Import path: `github.com/baibeicha/trecta/internal/cli`

Implements the `trecta` client CLI entrypoint (`Main`), daemon process lifecycle management (PID/log files, detached spawning, Windows console detachment, Unix/Windows process signaling), Linux TUN setup/teardown, and all client subcommand handlers.

> [!NOTE]
> Headless VPS server commands (`server init`, `keygen reality`) were moved to `cmd/trecta-server` / `internal/servercli` (removing `server_cmd.go` from `internal/cli`), and the corporate Egress Gateway (`internal/egress`) was extracted to the standalone `trecta-egress` repository.

## Constants

- `envDaemonChild = "TRECTA_DAEMON_CHILD"`
- `version = "0.1.0-b.8"`
- `winStillActive uint32 = 259`

## Variables

- `kernel32DLL` (Windows)
- `launchTUI = tui.Run`

## Types

- `cliStatusReport`, `daemonFlags`, `daemonHealthHook`, `daemonHookDeps`, `daemonPIDState`, `daemonReadySignal`, `linuxTUNInstallConfig`, `teeSlogHandler`.

## Functions

- `Main()`: Parses `os.Args[1]` and dispatches to subcommand handlers.
- Command handlers: `runStart`, `runServe`, `runStop`, `runStatus`, `runTUI`, `runValidate`, `runSysProxy`, `runCA`, `runExec`, `runTun`, `runEnv`, `runAutostart`, `runShare`, `runSub`, `runImport`, `runSync`, `runSyncToWriter`, `runProbe`, `runMode`, `runConfigs`, `runSwitch`, `runGeo`, `runGeoToWriter`.
- Daemon & lifecycle helpers: `buildDaemonApp` (enforces `config.ResolveAdminAddrAndTLS` + `config.IsLoopbackListenAddr` security check for `--admin-token` / `TRECTA_ADMIN_TOKEN` or `flecta.http.tls` on non-loopback `--admin`), `parseDaemonFlags`, `ensureDetachedDaemon`, `readPIDState`, `resolveDaemonPaths`, `spawnDetachedServe`, `startDetachedCommand`, `signalProcessTerminate`, `waitForProcessExit`, `isProcessAlive`, `removePIDFileIfOwned`, `writeReadyOK`, `writeReadyErr`, `detachWindowsConsole`, `ignoreHangupSignal`.
- Transport & config helpers: registers `trectacore/presets` (`presets.DefaultRegistry()`, `presets.DefaultInboundRegistry()`) and `xtransports`; `installLinuxTUN`, `uninstallLinuxTUN`, `buildSelfElevateArgs`, `formatPolkitResolvedRule`, `printLinuxTUNCheck`, `loadCLIConfig`, `resolveTUIControlURL`, `probeControlHealth`, `fetchControlSettings`, `printUsage`.
