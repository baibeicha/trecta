# Package `internal/cli`

Import path: `github.com/baibeicha/trecta/internal/cli`

Implements the `trecta` CLI entrypoint (`Main`), daemon process lifecycle management (PID/log files, detached spawning, Windows console detachment, Unix/Windows process signaling), Linux TUN setup/teardown, and all subcommand handlers.

## Constants

- `envDaemonChild = "TRECTA_DAEMON_CHILD"`
- `version = "0.1.0-b.7"`
- `winStillActive uint32 = 259`

## Variables

- `kernel32DLL` (Windows)
- `launchTUI = tui.Run`

## Types

- `cliStatusReport`, `daemonFlags`, `daemonHealthHook`, `daemonHookDeps`, `daemonPIDState`, `daemonReadySignal`, `linuxTUNInstallConfig`, `teeSlogHandler`.

## Functions

- `Main()`: Parses `os.Args[1]` and dispatches to subcommand handlers.
- Command handlers: `runStart`, `runServe`, `runStop`, `runStatus`, `runTUI`, `runValidate`, `runSysProxy`, `runCA`, `runExec`, `runTun`, `runEnv`, `runAutostart`, `runShare`, `runSub`, `runImport`, `runSync`, `runSyncToWriter`, `runProbe`, `runMode`, `runConfigs`, `runSwitch`, `runGeo`, `runGeoToWriter`.
- Daemon & lifecycle helpers: `buildDaemonApp`, `parseDaemonFlags`, `ensureDetachedDaemon`, `readPIDState`, `resolveDaemonPaths`, `spawnDetachedServe`, `startDetachedCommand`, `signalProcessTerminate`, `waitForProcessExit`, `isProcessAlive`, `removePIDFileIfOwned`, `writeReadyOK`, `writeReadyErr`, `detachWindowsConsole`, `ignoreHangupSignal`.
- TUN & config helpers: `installLinuxTUN`, `uninstallLinuxTUN`, `buildSelfElevateArgs`, `formatPolkitResolvedRule`, `printLinuxTUNCheck`, `loadCLIConfig`, `resolveTUIControlURL`, `probeControlHealth`, `fetchControlSettings`, `printUsage`.
