# Pi setup

Use Pi through its JSONL RPC interface for message processing or task execution.

## Verify the build {#安装与登录}

Use Node.js 22.19.0 or later and run `pi --version`. This adapter requires **1.5.0-cc-stand.1**, which reports RPC prompt failures after startup. The stock Pi 1.5.0 package does not contain that fix. Authenticate with the provider through Pi.

## Configure the agent {#配置}

Set the agent type to `pi`. Set `options.cli_path` to the absolute path of the verified build. Choose a working directory you trust. Pi has no per-tool approval RPC. The supported `auto` and `yolo` modes let tools run without individual prompts. Message delivery still follows the [subscription policy](./configuration.md#发送策略).

## Resume in a terminal {#会话与终端恢复}

Finish or cancel the active turn first. Use the terminal resume command from the run record. Keep the same working directory, private session root and native session ID. Changing the directory changes the session identity.
