# Deployment

Choose one process to manage a data directory. The foreground server, desktop app and macOS service can each manage cc-stand.

## Run from source {#本地开发}

On macOS or Linux, install Git, GNU Make, Go 1.25 or later and Node.js 24 with npm. From the repository root, build the console and server together.

```sh
make build CC_STAND_SKIP_BUNDLED_DWS=1
./cc-stand server --addr 127.0.0.1:8420 --open
```

Keep the terminal open. Install DWS in Settings and [check which chats are added automatically](./getting-started.md#先配置再启动可选) before starting the daemon. For a configured installation, use `./cc-stand server --start-daemon --open`.

## Enable A2UI sharing {#a2ui-分享端口}

Local cards work without a sharing port. To invite other people, keep your server online and give their cc-stand clients a way to reach the separate sharing service. It serves the install page and handles card reads and actions.

### Use a gateway {#使用已有网关}

For a gateway running on the same computer, replace `forms.example.org` with an internal host your participants can reach.

```sh
cc-stand server --addr 127.0.0.1:8420 --start-daemon \
  --share-addr 127.0.0.1:8431 --share-url https://forms.example.org
```

Forward HTTPS traffic for this host to `http://127.0.0.1:8431`. **Keep the console port private.** Preserve the `/cc-stand/a2ui/` path, query parameters and the `Origin`, `Authorization` and `X-CC-Participant` headers. Allow GET, POST and OPTIONS. The gateway handles certificates and network access. Set `--share-url` to an HTTP or HTTPS origin with an optional port and no path, credentials or query string.

### Connect over a trusted LAN {#局域网直连}

Set `--share-addr` to a specific LAN address such as `192.168.1.20:8431`. By default, links use this address over plain HTTP. Share only non-sensitive information. If participants can resolve your hostname, you can set `--share-url http://host.local:8431`.

On a participant’s computer, open `/cc-stand/a2ui/` on the sharing host without a token. The page should report an incomplete link. Check that `/api/status` on that host returns 404. If it shows the console or management data, check the gateway destination.

Restart without the sharing flags to stop serving cards. Responses and invitations remain on file. To invalidate a link permanently, [revoke it on the card](./a2ui.md#分享一张卡片). Copy a fresh link if the hostname changes.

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

Before you upgrade from 3.x, stop the service and back up the entire data directory. Version 4.0 migrates the database to schema 14. The previous version cannot read that database. To roll back, restore the matching backup, binary and web assets together. If the upgraded service has processed messages, preserve the new database and reconcile delivery records first. Restoring stale records can cause duplicate sends.

Check Settings for the update action for your installation. For a launchd installation built from source, update the checkout and run `make restart`. For the desktop app, install the new desktop package. See [GitHub Releases](https://github.com/alibaba/cc-stand/releases/latest) for platform downloads.
