# Deployment

Choose one process to manage a data directory. The foreground server, desktop app and macOS service can each manage cc-stand.

## Run from source {#本地开发}

On macOS or Linux, install Git, GNU Make, Go 1.25 or later and Node.js 24 with npm. From the repository root, build the console and server together.

```sh
make build CC_STAND_SKIP_BUNDLED_DWS=1
./cc-stand server --addr 127.0.0.1:8420 --open
```

Keep the terminal open. Install DWS in Settings and [check which chats are added automatically](./getting-started.md#先配置再启动可选) before starting the daemon. For a configured installation, use `./cc-stand server --start-daemon --open`.

## Run a macOS background service {#macos-launchd}

From a terminal that can find DWS and your agent CLI, run these commands in the source checkout.

```sh
make start
make status
make logs
```

The user LaunchAgent stores runtime files under `~/.cc-stand` and logs to `~/Library/Logs/cc-stand.log`. Use `make restart` after changing CLI paths. Use `make stop` before switching to another process manager.

## Use the desktop app {#桌面-app}

The app starts or reuses a compatible local server. It tries port 8420 first, then ports 8421–8499. Data lives in `~/.cc-stand` on macOS and `%APPDATA%\cc-stand` on Windows. Quitting the app leaves an external server running.

## Update your installation {#更新与回滚}

Before you upgrade, stop the service and back up the entire data directory. This version migrates the database to schema 15, which adds a history for matters. Earlier versions, including 4.0.0, cannot read that database. To roll back, restore the matching backup, binary and web assets together. If the upgraded service has processed messages, preserve the new database and reconcile delivery records first. Restoring stale records can cause duplicate sends.

Check Settings for the update action for your installation. For a launchd installation built from source, update the checkout and run `make restart`. For the desktop app, install the new desktop package. See [GitHub Releases](https://github.com/alibaba/cc-stand/releases/latest) for platform downloads.
