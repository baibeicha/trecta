# Пакет `internal/cli`

Путь импорта: `github.com/baibeicha/trecta/internal/cli`

Реализует точку входа клиентского CLI `trecta` (`Main`), управление жизненным циклом фонового демона (PID/логи, фоновый запуск, отсоединение консоли в Windows, сигналы Unix/Windows), настройку TUN в Linux и все обработчики клиентских подкоманд.

> [!NOTE]
> Команды headless VPS-сервера (`server init`, `keygen reality`) вынесены в `cmd/trecta-server` / `internal/servercli` (`server_cmd.go` удалён из `internal/cli`), а корпоративный шлюз исходящего трафика (`internal/egress`) вынесен в отдельный репозиторий `trecta-egress`.

## Константы

- `envDaemonChild = "TRECTA_DAEMON_CHILD"`
- `version = "0.1.0-b.8"`
- `winStillActive uint32 = 259`

## Переменные

- `kernel32DLL` (Windows)
- `launchTUI = tui.Run`

## Типы

- `cliStatusReport`, `daemonFlags`, `daemonHealthHook`, `daemonHookDeps`, `daemonPIDState`, `daemonReadySignal`, `linuxTUNInstallConfig`, `teeSlogHandler`.

## Функции

- `Main()`: Разбирает `os.Args[1]` и передаёт управление обработчикам подкоманд.
- Обработчики команд: `runStart`, `runServe`, `runStop`, `runStatus`, `runTUI`, `runValidate`, `runSysProxy`, `runCA`, `runExec`, `runTun`, `runEnv`, `runAutostart`, `runShare`, `runSub`, `runImport`, `runSync`, `runSyncToWriter`, `runProbe`, `runMode`, `runConfigs`, `runSwitch`, `runGeo`, `runGeoToWriter`.
- Управление демоном: `buildDaemonApp` (проверяет `config.ResolveAdminAddrAndTLS` и `config.IsLoopbackListenAddr`, требуя `--admin-token` / `TRECTA_ADMIN_TOKEN` или `flecta.http.tls` для не-loopback `--admin`), `parseDaemonFlags`, `ensureDetachedDaemon`, `readPIDState`, `resolveDaemonPaths`, `spawnDetachedServe`, `startDetachedCommand`, `signalProcessTerminate`, `waitForProcessExit`, `isProcessAlive`, `removePIDFileIfOwned`, `writeReadyOK`, `writeReadyErr`, `detachWindowsConsole`, `ignoreHangupSignal`.
- TUN и конфигурация: регистрация `trectacore/presets` (`presets.DefaultRegistry()`, `presets.DefaultInboundRegistry()`) и `xtransports`; `installLinuxTUN`, `uninstallLinuxTUN`, `buildSelfElevateArgs`, `formatPolkitResolvedRule`, `printLinuxTUNCheck`, `loadCLIConfig`, `resolveTUIControlURL`, `probeControlHealth`, `fetchControlSettings`, `printUsage`.
