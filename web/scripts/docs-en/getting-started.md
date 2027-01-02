# Getting started

Draft a reply in a DingTalk chat with cc-stand 4.0. Set the limits on what Stand can do, review the draft, then choose **No reply needed** to finish without sending a message.

## Requirements {#准备环境}

- A personal DingTalk account. Install the official DingTalk CLI (DWS) and sign in from the console.
- A local agent such as Codex or Claude Code. Sign in and ask a simple question in the terminal to check that it works. For Antigravity, [check ACP support and sign in](./configuration.md#antigravity).
- For Skill or CLI on macOS, Linux or Windows, install [Node.js](https://nodejs.org/) with npm and npx.

## Start cc-stand {#最快启动}

If cc-stand 4.0 is already running, open the console. **When upgrading from 3.x, stop the service and back up the entire data directory first.** Older versions cannot open the upgraded database. See the [upgrade and rollback guide](./deployment.md#更新与回滚).

### Skill

From the project where you use your agent, install the [cc-stand instructions](https://github.com/alibaba/cc-stand/tree/main/skills/cc-stand).

```bash
npx skills add alibaba/cc-stand --skill cc-stand
```

The installer can detect agents. Append `--agent codex claude-code` to select both explicitly. Start a new chat in the same project and use `$cc-stand` in Codex or `/cc-stand` in Claude Code. For example, ask “Set up the local WebUI and share the link. Leave the background service stopped.”

Installing the skill only adds instructions. To update them, run `npx skills update cc-stand` in the same project.

### CLI

Start the latest 4.x release from public npm in your terminal.

```bash
npx cc-stand@4
```

If you normally use another registry, run `npx --registry=https://registry.npmjs.org/ cc-stand@4`. Accept the platform download on first launch. This starts the console and the background service (Daemon). Keep the terminal open. If the browser doesn’t open automatically, visit the [local console](http://127.0.0.1:8420).

### Desktop

[Download the macOS 4.0.0 DMG](https://github.com/alibaba/cc-stand/releases/download/v4.0.0/cc-stand-4.0.0-macos-universal.dmg) ([SHA-256](https://github.com/alibaba/cc-stand/releases/download/v4.0.0/cc-stand-4.0.0-macos-universal.dmg.sha256)). Apple Silicon and Intel use the same installer. Drag cc-stand to Applications and open it. This build is not notarized by Apple. If macOS blocks it, use the CLI. On Windows or Linux, use the CLI above or [download a standalone binary](./getting-started.md#其他安装方式).

### Check settings before startup (optional) {#先配置再启动可选}

For a trial limited to one chat, use this command instead to start the console alone.

```bash
npx --registry=https://registry.npmjs.org/ cc-stand@4 server --addr 127.0.0.1:8420 --open
```

Above the chat list, open **新对话的默认规则** (Defaults for new chats). In both **新私聊** (New direct chats) and **新群聊** (New group chats), turn off **自动建立对话** (Automatically add chats) and save each change. Existing chats keep their own CC rules. Pause any unrelated chats in the list.

### Choose an agent {#确认所用的-agent}

Open **全局设置 → Agent** (Global settings → Agent) at the bottom left. Under **全局默认** (Global defaults), set **消息处理** (Message processing) to the signed-in agent. If needed, select **＋ 新建 Agent** (New agent), choose **Agent 类型** (Agent type), save, and select the new entry under Global defaults.

The same agent can handle **任务执行** (Task execution). This exercise uses a direct instruction, so **语义匹配** (Semantic matching) can stay unchanged.

## Sign in to DWS {#完成-dws-登录}

1. Open **全局设置 → 服务与连接** (Global settings → Services and connections). Expand **钉钉 DWS** (DingTalk DWS) and select **一键安装** (Install) if needed.
2. Select **登录** (Sign in), scan the QR code in DingTalk or open the authorization link, then check the account and organization. If already signed in, check the active account.
3. On the same page, look for **运行中** (Running) next to Daemon. If it shows **已停止** (Stopped), select **启动** (Start).

## Add the first chat {#添加第一个对话}

1. On first use, leave the defaults in place and select **＋** in the **动态** (Activity) setup panel. If other chats are already present, select **＋** beside **对话** (Chats). If the intended chat is already listed, open it directly.
2. In **添加对话** (Add chat), select **人** (Person), enter a name and select **搜索** (Search). Check the name and department, then select a contact who agreed to take part.
3. Confirm the chat name. To skip the initial history review, clear **先读一遍最近的消息** (Read recent messages first). Select **添加** (Add).

### Set CC boundaries {#设置-cc-边界}

Open **CC** at the top right of the chat. Select the Stand at the top of the panel to edit the existing rule for this chat.

1. Check that the chat is active and the rule is enabled.
2. Under **边界 → 动作** (Boundaries → Actions), allow only **回复** (Reply).
3. Set **外发** (Outbound) to **请求批准** (Request approval) and select **保存** (Save). Back in the CC list, check for **外发请求批准** under the Stand’s name.

A chat can have multiple CC rules. These settings apply only to the edited rule. For the first exercise, pick a chat with just the default rule.

## Review the first draft {#核对第一条草稿}

Enter this instruction in the chat and select **交给 Stand** (Hand to Stand).

> Reply to this contact about collecting exhibition photos at the east gate from 16:00 tomorrow with a pickup code. Submit the draft for my approval first.

The instruction stays private in the console. **直发** (Direct send) sends the text in the input box to the contact.

1. **Review.** A draft might read “Pick up the photos at the east gate from 16:00 tomorrow with a pickup code.” Check the recipient, time, location and pickup requirement.
2. **Edit.** Select the draft text, change “photos” to “exhibition photos” and select **保存修改** (Save changes). The draft still needs approval.
3. **Finish.** Select **无需回复** (No reply needed) to discard the draft. To send a real message from the signed-in DingTalk account, select **批准发送** (Approve and send) and look for **已发送** (Sent).

If only a private answer appears, check that the instruction explicitly asks for a reply to the contact and that the CC rule allows Reply. If a plan lists several actions, review each one before selecting **批准并执行** (Approve and execute), which approves the entire plan.

### Role and risk preferences {#工作角色与风险偏好}

The initial **通用** (General) and **适当** (Moderate) settings guide the agent’s priorities and caution. **CC → Boundaries → Outbound** determines whether replies require approval.

## Inspect the agent’s work {#查看-agent-执行过程}

Expand **处理过程** (Process) below the draft to inspect the steps. Open **参考** (References) when available to check the sources. While Stand is still working, add a detail in the same input box and select Hand to Stand again. Once the draft appears, select its text to edit it.

Select the copy icon beside a message’s timestamp to copy its text. **复制消息** (Copy message) below an agent reply preserves the original Markdown and all code blocks. **复制代码块** (Copy code block) copies a single block with indentation and blank lines intact, without the Markdown fences. Copying never approves a draft or sends a message.

## Other installation options {#其他安装方式}

The following command selects public npm for this installation only, keeping your default registry unchanged. Install globally to run `cc-stand` directly.

```bash
npm install -g cc-stand@4 --registry=https://registry.npmjs.org/
cc-stand
```

Alternatively, download the archive for the operating system and processor from [GitHub Releases](https://github.com/alibaba/cc-stand/releases/latest). Extract the executable and rename it `cc-stand`, keeping the `.exe` extension on Windows. From that directory, run `./cc-stand` on macOS or Linux, or `.\cc-stand.exe` in Windows PowerShell.

### Build from source with Go {#用-go-工具链从源码构建}

On macOS or Linux, install Git, GNU Make, [Go 1.25 or later](https://go.dev/dl/) and Node.js 24 with npm. The commands below build the 4.0.0 release and web console without bundling DWS. Install DWS later under Services and connections.

```bash
git clone --branch v4.0.0 --single-branch https://github.com/alibaba/cc-stand.git
cd cc-stand
make build CC_STAND_SKIP_BUNDLED_DWS=1
./cc-stand server --addr 127.0.0.1:8420 --open
```

This starts the console alone. Leave the terminal open, configure the agent and DingTalk, then start Daemon under Services and connections.

To use the CLI outside the repository, install it in `~/.cc-stand` from the repository root and add its directory to the current shell’s `PATH`.

```bash
make install-runtime CC_STAND_SKIP_BUNDLED_DWS=1
export PATH="$HOME/.cc-stand/bin:$PATH"
cc-stand doctor
```

For a configured environment, run directly from the repository root with Go.

```bash
go run ./cmd/cc-stand init-config
go run ./cmd/cc-stand doctor
go run ./cmd/cc-stand server --addr 127.0.0.1:8420 --start-daemon --open
```

## Supported agents {#可用的-agent}

Message processing and task execution support Antigravity, Claude Code, Codex, Cursor, DeepSeek Harness, Hermes, Kimi CLI, OpenClaw, OpenCode, [Pi](./pi.md), Qoder, Qoder CN, Qwen Code, QwenWork and Trae CLI. See [Configuration](./configuration.md) for agent setup.

## DWS commands and permissions {#dws-命令与授权}

If `dws` is on the shell’s path, check the sign-in status below. Run `dws auth login` if signed out.

```bash
dws auth status --format json
```

DWS manages credentials. Leave tokens and cookies out of the cc-stand configuration. For a permissions error, check the account under Global settings → Services and connections → DingTalk DWS. Select **申请授权** (Request authorization) to review the warning and command before deciding whether to proceed.

## Useful commands {#常用用户命令}

When running the local binary in the repository, replace `cc-stand` with `./cc-stand`.

```text
cc-stand init-config   Generate the default YAML configuration
cc-stand doctor        Check dependencies and service status
cc-stand server        Start the local server and console
cc-stand daemon        Process messages without the console
cc-stand poll-once     Poll once
cc-stand status        Show service status
cc-stand logs          Show recent logs
cc-stand tui           Open the terminal interface
```

### Inspect, resume or fork an execution session {#查看继续和分叉-execution-session}

Run `cc-stand execution list` to find a session. Run these commands in an active agent task, replacing the angle-bracketed placeholders with actual values.

```text
cc-stand execute --new --agent <agent> --name <name> "<task>"
cc-stand execute --id <session_id> "<task>"
cc-stand execute --fork <session_id> --name <name> "<task>"
```

## Telemetry {#遥测}

The open-source npm launcher collects no usage telemetry. A cloud model may still receive message context. Check data handling requirements before connecting an account.

## Next steps {#下一步}

- [Chat privately with a Stand](./stand-chat.md)
- [Correct a memory and edit the work guide](./configuration.md#更正记忆与编辑工作指南)
- [Set up group chat triggers](./group-mentions.md)
- [Run in the background or install the desktop app](./deployment.md)
- [Troubleshoot DWS sign-in](./troubleshooting.md#dws-未安装或未登录) · [Troubleshoot agent startup](./troubleshooting.md#agent-不可用)
