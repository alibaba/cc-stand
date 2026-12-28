# cc-stand 桌面 App 设计

本文档固化 cc-stand 桌面 App 的首版产品和工程边界。目标是让普通用户像使用本地应用一样运行 cc-stand，同时保留现有 Web 控制台和 `make start` 工作流。

## 目标

- 同时支持 macOS 和 Windows。
- 使用 Tauri 桌面壳，内置 Go `cc-stand` sidecar 和现有 `web/dist`。
- App 启动后自动拉起或复用本机 cc-stand 服务，窗口打开现有 Web 控制台。
- 提供托盘常驻能力，关闭窗口不停止后台轮询。
- 内置 DWS 可用性检查、安装引导和登录修复入口。
- 版本、日志、数据目录和诊断信息可在 App 内查看。

## 非目标

- 首版不使用 Electron。
- 首版不做 Windows Service，也不做无用户登录状态下的后台运行。
- 首版不静默安装 DWS，不读取、不复制、不迁移 DWS token。
- 首版不做自动更新安装，只做检查更新和打开下载页。
- Tauri 不直接读写 cc-stand 业务配置。

## 技术路线

桌面 App 放在当前 repo 的 `desktop/` 目录：

```text
desktop/
  package.json
  src/
  src-tauri/
    Cargo.toml
    tauri.conf.json
    src/
```

推荐构建链路：

```text
make build
  -> 构建 cc-stand
  -> 构建 web/dist
  -> 复制 cc-stand 和 web/dist 到 desktop/src-tauri 约定目录
  -> tauri build
```

窗口不直接嵌入静态资源，而是打开本机 cc-stand URL：

```text
Tauri App
  -> 启动/复用 cc-stand server
  -> WebView 打开 http://127.0.0.1:{port}
```

这样浏览器版和桌面版共用同一套后端 API、SSE、静态资源和调试路径。

## 数据目录

数据和配置不放安装目录，避免权限和升级覆盖问题。

- macOS：继续使用 `~/.cc-stand`，兼容现有用户数据。
- Windows：使用 `%APPDATA%\cc-stand`。

数据目录包含：

```text
config.yaml
state.json
messages/
memory/
logs/
```

配置创建、默认值和迁移都由 Go `cc-stand server` 负责。Tauri 只负责计算平台数据目录并传入启动参数。

建议服务启动参数：

```bash
cc-stand server \
  --config <data_dir>/config.yaml \
  --data-dir <data_dir> \
  --addr 127.0.0.1:<port>
```

如果当前 CLI 缺少 `--data-dir` 或 `--addr`，桌面化实现时补齐；不要让 Tauri 修改 `config.yaml` 里的业务字段来改变端口。

## 服务生命周期

桌面 App 完全托管生产模式下的后台服务生命周期。

启动流程：

1. 探测 `http://127.0.0.1:8420/healthz`。
2. 如果已有 cc-stand 服务且版本兼容，默认复用。
3. 如果 8420 被非 cc-stand 进程占用，从 `8421-8499` 找空闲端口。
4. 如果没有可复用服务，启动内置 `cc-stand` sidecar。
5. WebView 打开实际服务地址。

不要默认强杀已有进程。

如果检测到已有 cc-stand 但不是当前 App 内置 sidecar：

- 版本兼容：默认复用，并在设置页显示“外部 cc-stand 服务”。
- 版本过旧或缺桌面必需 API：提示“检测到旧版 cc-stand”，提供：
  - 重启为 App 内置服务
  - 继续使用外部服务

### 订阅记录清理

macOS 中，订阅“清理记录”确认后由 server 安全关停并同 PID 替换进程，保留当前实际端口、
配置路径、数据目录及 daemon 原启停状态。sidecar 的进程归属不变，不创建 launchd 服务，
也不将复用的外部服务接管为 sidecar。所有订阅会短暂中断，WebView 断线后继续查询持久化
清理结果。无法确认 Agent 完整退出时不清理；共享或外部 Agent 资料不会自动删除。

Windows 尚未实现此安全重启路径，弹窗会说明自动重启不可用并禁止提交，不降级为在线删除。

## 端口策略

- 默认端口：`8420`。
- fallback 范围：`8421-8499`。
- App 内部记录本次实际端口。
- 设置页显示当前服务地址、PID、sidecar 路径和版本。
- “复制诊断信息”包含端口、PID、版本、数据目录和 DWS 状态。

## 窗口与托盘

窗口关闭默认隐藏到托盘，服务继续运行。

- macOS 红色关闭按钮：隐藏窗口，不退出 App。
- Windows 点 X：最小化到托盘，不退出 App。
- 托盘“退出 cc-stand”才停止 App 管理的 sidecar 并退出。
- 如果当前复用外部 cc-stand，退出 App 时不停止外部服务。

托盘菜单：

- 打开 cc-stand
- 重启服务
- 查看日志
- 打开数据目录
- 检查更新
- 退出 cc-stand

桌面壳体验参考 Pake，但保留 cc-stand 专用 sidecar 架构：

- `Cmd/Ctrl+R`：刷新控制台。
- `Cmd/Ctrl+W`：隐藏窗口到托盘。
- `Cmd/Ctrl+Shift+L`：打开日志目录。
- `Cmd/Ctrl+Shift+D`：复制脱敏诊断信息。
- `Cmd/Ctrl+Shift+R`：重启 cc-stand 服务。
- `Cmd/Ctrl+Shift+I`：debug 构建中打开 DevTools。
- 本机 cc-stand URL 在 WebView 内打开；外部链接交给系统浏览器。
- `codex://` 等外部应用深链交给操作系统处理，以便从控制台打开对应桌面 App。打开
  Codex thread 前，后端先按平台打开 `<session cwd>` 对应的本地项目，再导航到
  `codex://threads/<thread-id>`。macOS 使用 Bundle ID `com.openai.codex` 和带 `path`
  参数的官方深链，兼容 App 显示名从 Codex 变为 ChatGPT 的版本。
- Web 控制台通过 `desktopBridge` 调用 Tauri command；浏览器环境自动隐藏桌面增强操作。
- 使用 Tauri single-instance 插件保证重复启动时聚焦已有窗口。

### 从邀请打开本机卡片

桌面安装包通过 [Tauri 深链插件](https://v2.tauri.app/plugin/deep-linking/) 声明 `cc-stand` 协议。邀请页上的「已有客户端，打开邀请」使用 `cc-stand://a2ui/join#<编码后的完整邀请>`。客户端解码一次，只接受路径为 `/cc-stand/a2ui/` 的 HTTP(S) 邀请。地址不能带用户信息或查询参数，片段为 32 个 URL 安全字符。

冷启动时等本机服务就绪，再用实际端口打开 `/a2ui/join`。应用已打开时，单实例插件和系统打开事件把邀请交给原窗口，恢复显示并聚焦。两种入口都只把邀请放在本机页面的 URL 片段里，由控制台读取卡片。无效邀请不会触发跳转。系统未能唤起客户端时，可以复制完整邀请到控制台粘贴。

## 开机自启

首版做“登录后启动 App”，不直接注册后台服务。

macOS：

- 使用 Login Item 或 Tauri 插件注册登录启动 App。
- App 启动后再拉起或复用 `cc-stand server`。
- 不额外创建 launchd server plist。

Windows：

- 使用 Startup 文件夹或注册表 Run 项启动 App。
- App 启动后拉起或复用 sidecar。
- 首版不做 Windows Service。

设置页提供开关：“登录后启动 cc-stand”。默认关闭，首次引导提示用户开启。

## DWS 安装与诊断

cc-stand 的核心依赖是 DWS。桌面 App 必须把 DWS 状态放在用户能看见的位置。

首版能力：

- 检测 `dws` 是否存在。
- 检测 `dws auth status --format json`。
- 检测 `dws version --format json`。
- 检测 `dws contact user get-self --format json`。
- 显示明确错误分类：未安装、未登录、权限拒绝、source 无效、超时、其他错误。
- 提供“重新检测”、“安装 DWS”、“登录 DWS”、“打开日志”。

DWS 安装不打进 App 包，运行时引导安装官方 CLI。

macOS / Linux 官方安装命令：

```bash
curl -fsSL https://raw.githubusercontent.com/DingTalk-Real-AI/dingtalk-workspace-cli/main/scripts/install.sh | sh
```

常见路径：

- wrapper：`~/.local/bin/dws`
- official CLI：`~/.local/bin/dws-official`

登录命令：

```bash
dws auth login --format json
```

安全边界：

- 不读取 token。
- 不复制 `.dws`。
- 不打印敏感 stdout 原文。
- 登录、刷新、导入导出登录态都交给官方 `dws auth ...`。

Windows 的官方安装命令需要等 DWS 文档确认。首版可以先提供手动安装说明和登录入口，终端打开能力按 Windows PowerShell 实现。

## 日志与诊断

日志统一放 cc-stand 数据目录：

- macOS：`~/.cc-stand/logs/`
- Windows：`%APPDATA%\cc-stand\logs\`

建议文件：

- `app.log`：Tauri 生命周期、端口选择、sidecar 启停。
- `server.log`：Go server stdout。
- `server.err`：Go server stderr。
- `dws-diagnostics.log`：DWS 命令结果摘要和错误分类，不记录 token、不记录敏感 stdout 原文。

App 提供：

- 查看日志
- 打开数据目录
- 复制诊断信息

诊断信息应脱敏，包含：

- OS 和架构
- App 版本
- `cc-stand` sidecar 版本
- DWS 版本
- 端口和 PID
- 数据目录
- DWS 状态分类
- 最近错误摘要

## 更新策略

首版不做自动安装更新，但要按未来 Tauri updater 兼容的方式设计更新源。

更新源使用项目 GitHub Releases（`latest.json` 作为 release 资产上传）。

建议结构：

```text
https://github.com/alibaba/cc-stand/releases/latest/download/
  latest.json
  releases/
    v0.1.0/
      cc-stand_0.1.0_aarch64.dmg
      cc-stand_0.1.0_x64.dmg
      cc-stand_0.1.0_x64-setup.exe
      cc-stand_0.1.0_x64.msi
      changelog.md
```

首版 `latest.json`：

```json
{
  "version": "0.1.0",
  "notes": "修复 DWS 可用性检测，新增桌面 App。",
  "pub_date": "2026-06-22T10:00:00Z",
  "downloads": {
    "darwin-aarch64": "https://github.com/alibaba/cc-stand/releases/download/v0.1.0/cc-stand_0.1.0_aarch64.dmg",
    "darwin-x64": "https://github.com/alibaba/cc-stand/releases/download/v0.1.0/cc-stand_0.1.0_x64.dmg",
    "windows-x64": "https://github.com/alibaba/cc-stand/releases/download/v0.1.0/cc-stand_0.1.0_x64-setup.exe"
  }
}
```

触发方式：

- App 启动后后台检查一次。
- 设置页和托盘提供“检查更新”按钮。
- 有新版本时轻提示，并打开下载页。

后续接入 Tauri updater 时，在 `latest.json` 中补签名字段，由 Tauri 校验签名并安装。

## 开发模式与生产模式

开发模式：

- Tauri 可加载本地前端开发服务器，例如 `http://localhost:5173`。
- 后端可复用手动启动的 `cc-stand server`。
- 不自动抢占 launchd 或已有服务，除非显式点击“重启为内置服务”。
- 支持前端热更新和后端调试。

生产模式：

- Tauri 启动内置 `cc-stand` sidecar。
- WebView 打开 sidecar 提供的本机 URL。
- 数据目录按平台规范。
- 托盘、日志、更新、DWS 向导全部生效。

建议脚本：

```bash
make desktop-dev
make desktop-build
make desktop-package-mac
make desktop-package-mac-arm64
make desktop-package-mac-x64
make desktop-package-mac-universal
make desktop-package-win-x64
```

`desktop-prepare` 会构建 Go sidecar、构建 Web 控制台，并把 `cc-stand` 与 `web/dist` 复制到 Tauri resources。生产模式启动 sidecar 时会注入 `CC_STAND_WEB_DIST` 指向随 App 打包的 `web-dist`，并声明 `CC_STAND_RUNTIME_OWNER=desktop`。Web 资源带与 sidecar 相同的 version/commit marker；不匹配时后端使用内嵌页面。后端设置页只提示下载新版 Desktop，不允许绕过 App 生命周期单独替换 sidecar。打包产物统一归档到 `dist/desktop/<version>/`，包含安装包、`latest.json` 草稿和 `checksums.txt`。

macOS host 只负责 DMG；Windows 的 NSIS/MSI 需要在 Windows host 或 Windows CI runner 上执行，`desktop-package-win*` 会在非 Windows host 上直接退出并给出提示。

## 与 launchd / make start 的关系

`make start` / `make restart` 的 launchd 模式继续保留，但定位为开发或后台部署模式，不作为桌面 App 的依赖。

- `make start`：构建并安装 macOS 用户级 launchd 服务，适合开发、调试、无桌面壳后台运行。
- 桌面 App：普通用户图形化入口，自行管理 sidecar 生命周期。
- App 检测到 launchd 启动的 cc-stand 时，将其视为“外部 cc-stand 服务”，按版本兼容策略复用或提示切换。

两套生命周期不能同时争抢端口。生产桌面 App 不应再创建 launchd server plist。

## 首版里程碑

1. 补齐 `cc-stand server` 的 `--addr` / `--data-dir` 参数能力。
2. Scaffold `desktop/` Tauri 工程。
3. 实现 sidecar 探测、启动、复用和重启。
4. 实现托盘菜单、窗口关闭到托盘、退出确认。
5. 接入平台数据目录和日志目录。
6. 接入 DWS 可用性 API、安装/登录终端入口。
7. 接入检查更新 UI 和内网静态 `latest.json`。
8. 完成 macOS / Windows 打包脚本。
9. 补充桌面 App 使用文档和故障排查文档。
