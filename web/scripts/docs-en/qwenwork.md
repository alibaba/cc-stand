# QwenWork setup

Run the native qoderclicn CLI with a QwenWork CN organization account on macOS or Linux.

## Sign in {#安装与登录}

Install the macOS QwenWork CN app or place `qoderclicn` on PATH. Sign in and check the account.

```sh
cc-stand qwenwork login
cc-stand qwenwork status
```

Use `--team-id` to choose an organization. For a remote terminal, use `--no-browser` and open the printed link yourself. Keep the login URL private.

## Select a profile {#配置}

Choose type `qwenwork` and select the named agent in your subscription. If necessary set `options.qoderclicn_bin` to the CLI path. When using a custom authentication directory, pass the same `--config` and `--agent` to both login and status.

## Resume in a terminal {#终端继续会话}

Copy the resume command from Runtime or the subscription details. It uses the original working directory and session ID, refreshes shared credentials as needed and starts the native CLI.
