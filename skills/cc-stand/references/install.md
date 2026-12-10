# 安装、部署与升级

## 先确认安装归属

不要混用多个运行方式管理同一个 data dir：

- npm/npx 或独立二进制：由 `cc-stand server` 管理本地 WebUI 与 daemon；
- 源码 + macOS launchd：由仓库 `make start/restart/stop` 管理；
- Desktop：由 Tauri App 管理 sidecar，不能再要求 launchd；
- Linux、容器或自定义 supervisor：属于自定义进程管理，仍只托管一个 `cc-stand server --start-daemon`。

默认 data dir 是 `~/.cc-stand`；Windows Desktop 使用 `%APPDATA%\cc-stand`。同一 data dir 只允许一个写进程。

## 前置条件

- macOS、Linux 或 Windows；
- 可登录的钉钉账号；
- DWS CLI，或包含内置 DWS 的 cc-stand 发布产物；
- 至少一个可用 Agent。当前入口注册 `antigravity`、`claudecode`、`codex`、`cursor`、`deepseek`、`hermes`、`loopat`、`openclaw`、`opencode`、`qoder`、`pi`、`qwenwork`。

cc-stand 不安装这些 Agent CLI。使用某类 Agent 前，确保运行 server 的同一用户与 PATH 能找到并登录对应 CLI；Loop.at 没有本地 CLI 依赖。

`cc-stand doctor` 会按当前配置逐 Agent 检查依赖，结果比只运行 `command -v claude` 更完整。

## npm / npx

Ali NPM 全局安装：

```bash
npm install -g @ali/cc-stand --registry=https://registry.anpm.alibaba-inc.com
cc-stand init-config
cc-stand doctor
cc-stand
```

直接 npx 启动：

```bash
npx --registry=https://registry.anpm.alibaba-inc.com @ali/cc-stand
```

只诊断：

```bash
npx --registry=https://registry.anpm.alibaba-inc.com @ali/cc-stand doctor
```

重要语义：

- 包名必须是 `@ali/cc-stand`。
- `npm install -g` 的 postinstall 主要下载 cc-stand；第一次执行任一 cc-stand 命令才会完成 DWS bootstrap。
- 安装后不要停在 npm 成功。至少运行 `init-config`、`doctor`、无子命令启动或 `server --start-daemon` 之一。
- 无子命令运行 `cc-stand` 等价于启动本地 WebUI、daemon 并打开浏览器。
- `CC_STAND_SKIP_BOOTSTRAP=1`、`CC_STAND_SKIP_DWS_INSTALL=1` 和构建期 `CC_STAND_SKIP_BUNDLED_DWS=1` 只用于明确的排障/构建场景，不是普通安装参数。

## 匿名使用统计

npx 启动器默认只上报安装、更新和启动成功等最小事件。客户端 ID 是本地随机安装 ID 的 SHA-256 摘要，不读取员工身份、用户名、主机名、DWS 凭据、消息正文或 data dir 路径。

禁用：

```bash
export CC_STAND_TELEMETRY=0
```

禁用后不创建或修改统计 ID。重置设备标识需要在 cc-stand 停止后删除 data dir 下的 `telemetry-installation-id`；这不影响业务配置、DWS 登录或消息数据。

## DWS bootstrap 与离线安装

cc-stand 最低要求 DWS `1.0.55`。实际钉住版本由当前发布产物和 `cc-stand doctor` 报告；不要仅凭系统中另一个 `dws` 的版本判断运行中后端。

linux/amd64、darwin/arm64 与 windows/amd64、windows/arm64 的 npm 包、release 归档和 Desktop 产物可内置钉住版本的官方 DWS。DWS 缺失或低于门禁时，unix 的 npx 启动器、`doctor` 和 daemon 会优先校验 SHA-256 后离线落盘到 `~/.local/bin/dws-official` 并安装 wrapper；Windows 的 npx 启动器当前不自动安装，需在 WebUI 点「一键安装」从内嵌 payload 落盘到配置的 `dws.exe`。手工触发：

```bash
cc-stand dws install-bundled
```

产物没有内置 DWS（例如未支持的平台或构建时显式跳过）时，使用 WebUI 或：

```bash
cc-stand dws install
cc-stand dws fix
```

Windows 发布产物内嵌固定版本的官方 DWS。「一键安装」从内嵌 payload 落盘
`dws.exe`，校验 SHA256 与版本后原子替换，失败保留旧版本；不执行 PowerShell、不下载。
安装状态（installing/success/failed、实际版本与路径）由 `/api/dws/install` 返回并在
WebUI 展示。落盘的 `dws.exe` 仍须被企业 AppLocker/WDAC/EDR 允许执行；被阻止时按失败
提示联系 IT，不修改执行策略或注册表。开发构建未内嵌时会明确报错，请改用 Windows
发布产物。

bootstrap 不读取、复制或迁移 DWS token。达标的现有官方二进制不会被无条件覆盖。

## DWS 登录、profile 与行为授权

默认从 WebUI 设置页的「DWS 可用性」完成登录和授权。登录后先看运行中后端的权威状态：

```bash
cc-stand dws status --json
cc-stand doctor
```

WebUI 会列出 active DWS profile 的真实组织、账号、exact selector 以及 Current/Primary 状态。它不预先检测或展示具体 PAT scope。每个 active profile 的「一键授权」会调用当前 DWS 服务端推荐计划并授予该 profile 的长期能力，可能读取、创建或修改真实业务数据；必须先让用户核对 profile、风险说明和实际命令并确认。刷新、健康检查和 daemon 轮询不得自动授权。

删除 profile 只清理该账号的 DWS 本地登录态，不删除 cc-stand 消息；仍被订阅 `source.profile` 引用时先迁移或删除订阅。

WebUI 不可用或用户明确要求命令行时：

```bash
dws auth login
```

容器或无头环境避免 OAuth loopback，使用持续终端会话：

```bash
dws auth login --device --no-browser
```

设备流授权完成前 CLI 进程必须保持存活。不要用短超时的一次性命令启动后立即杀掉，也不要读取或转述认证输出中的敏感信息。

单独的 `dws auth status` 可能使用另一 profile 或数据目录，不能推翻 `cc-stand dws status --json` 对运行中后端的报告。

## 启动 WebUI

普通交互启动：

```bash
cc-stand
```

显式启动 server + in-process daemon：

```bash
cc-stand server --start-daemon --open
```

指定路径和地址：

```bash
cc-stand server \
  --config /path/to/config.yaml \
  --data-dir /path/to/data \
  --addr 127.0.0.1:8420 \
  --start-daemon
```

健康检查：

```bash
curl -fsS http://127.0.0.1:8420/healthz
curl -fsS http://127.0.0.1:8420/api/status
```

`/api/health` 仍兼容，但 `/healthz` 是规范健康入口。端口冲突时改用 `8421`；Desktop 会自动在 `8421-8499` 中选择。

只有用户明确需要局域网访问时才绑定：

```bash
cc-stand server --addr 0.0.0.0:8420 --start-daemon
```

`0.0.0.0` 会暴露个人消息控制面。配合防火墙、可信网络、VPN、SSH 隧道或带鉴权的反向代理；`runtime.external_url` 只帮助来源校验，不提供访问鉴权。

## macOS launchd

仓库支持的后台部署是用户级 LaunchAgent：

```bash
make start
make status
make restart
make logs
make stop
```

安装脚本构建/同步产物到 `~/.cc-stand`，创建 `~/Library/LaunchAgents/com.cc-stand.server.plist`，启动 server 并启动 daemon。日志位于 `~/Library/Logs/cc-stand.log`。

launchd 不继承交互 shell 的完整环境。在能找到 `dws` 和所选 Agent CLI 的终端运行 `make start` / `make restart`，让脚本同步 PATH 与相关路径。不要对 launchd 服务使用 `pkill`，`KeepAlive` 会再次拉起它。

## Desktop

Desktop 管理自己的 sidecar，不创建或依赖 launchd。若发现兼容的外部 server，会复用并标为外部服务；退出 App 不停止该外部进程。不要同时让 Desktop 与另一个服务争用同一 data dir。

常用构建：

```bash
make desktop-dev
make desktop-build
make desktop-package-mac-arm64
make desktop-package-mac-x64
make desktop-package-mac-universal
make desktop-package-win-x64
```

Windows 安装包必须在 Windows host 或 Windows CI runner 构建。

## Linux、容器与云端沙箱

这些环境没有仓库内置的统一部署脚本。使用平台原生 supervisor、容器入口或长期终端，只托管一个：

```bash
cc-stand server --start-daemon
```

临时保活才使用：

```bash
nohup cc-stand server --start-daemon > /tmp/cc-stand.log 2>&1 &
```

云端沙箱如提供端口映射 API，可在确认本地健康后查询映射，例如：

```bash
curl -s "http://localhost:58596/api/port-mapping?port=8420" | python3 -m json.tool
```

映射接口是环境特有能力，不保证所有平台存在。登录优先走映射后的 WebUI；命令行设备流只作备选。

## 升级与回滚

设置页会根据 runtime owner 给出更新动作：

- npm/npx 或独立发布二进制：使用页面支持的更新，或按原包管理方式升级；
- 源码 + launchd：在原仓库执行 `git pull && make restart`；
- Desktop：安装新版 Desktop；
- 自定义 `CC_STAND_WEB_DIST` / supervisor：同步更新二进制与 Web 资源。

managed Web 资源与二进制版本/commit 不一致时，新 server 会回退到内嵌页面。不要伪造 `CC_STAND_RUNTIME_OWNER=standalone` 绕过归属判断。

升级前备份 `~/.cc-stand`。回滚时恢复上一版本二进制和匹配的 Web 资源；不要删除配置、消息、memory、SQLite 或状态目录。

## 安装完成回复

给用户实际 WebUI URL、实际验证结果和下一步登录提示。默认下一步是打开 WebUI 完成 DWS 登录/授权，而不是让用户复制认证输出：

```markdown
cc-stand 已安装并运行，WebUI：<实际 URL>

已验证：

- cc-stand / DWS bootstrap：<结果>
- `cc-stand doctor`：<摘要>
- `/healthz`：<结果>
- daemon：<running/stopped>

下一步：打开 WebUI 的「DWS 可用性」，登录对应组织；需要行为授权时，核对目标 profile、风险说明和实际命令后再确认。
```
