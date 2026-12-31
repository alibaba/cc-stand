# 安装、部署与升级

## 先确认安装归属

- 确认用户只要 CLI，还是也要启动工作台。已有服务时先判断谁在管理进程，复用它的监听地址、数据目录、配置与 Web 资源。不要让两个写进程管理同一目录。
- 在 macOS 或 Linux 用 `type -a cc-stand`，在 PowerShell 用 `Get-Command cc-stand -All` 查看实际命中路径。`npm ls -g --depth=0 cc-stand` 仅能说明当前 npm 前缀下的包。若命令属于另一安装，先确认归属，避免 `--force` 覆盖、卸载旧包或改动系统路径。
- 默认数据目录为 `~/.cc-stand`，Windows Desktop 为 `%APPDATA%\cc-stand`。检查服务实际的 `--config`、`--data-dir`、`CC_STAND_CONFIG`、`CC_STAND_DATA_DIR`、`CC_STAND_WEB_DIST` 和端口。不要打印整个进程环境。
- **发现 3.x 或存量数据时先读下方「升级与回滚」**。安装前核对可恢复备份。保留配置时不要重跑 `init-config` 覆盖文件。

## 从公网 npm 启动 4.0

用自带 npm 与 npx 的 Node.js 即可。命令中的 registry 只在本次生效，保留用户的全局设置。根据用户意图选择一种启动方式。

### 直接运行

用户希望同时启动 WebUI 和后台服务时，先核对监听范围和已有规则。此命令使用 `runtime.server_addr`，新配置默认 `:8420` 会监听所有网卡。只需本机访问时，在包名后加 `server --addr 127.0.0.1:8420 --start-daemon --open`。保持终端运行，已有自动发送规则可能立即生效。

```bash
npx --registry=https://registry.npmjs.org/ cc-stand@4.0.0
```

### 只配置 WebUI 并提供访问地址

用户让 Agent 安装 Skill 并配置 WebUI 时，先查现有服务。已有可用实例就复用。新实例用以下命令，仅启动控制台。以下示例适用于默认端口，已有配置时沿用实际地址与路径。

```bash
npx --registry=https://registry.npmjs.org/ cc-stand@4.0.0 server --addr 127.0.0.1:8420
```

1. 保持进程运行，使用环境提供的持久终端或服务管理方式。检查 `/healthz`、首页和运行中的服务版本。确认能加载工作台，参见下方「启动 WebUI」。
2. 同一台电脑上，返回带端口的实际链接，例如 `http://127.0.0.1:8420/`。在远程开发环境中，使用当前平台已授权、带访问控制的端口转发，验证转发后的页面。远程环境的回环地址仅在该环境可用。缺少转发权限时说明限制和所需的连接步骤，不把仅在服务器上可用的地址当作已交付。
3. 返回访问链接、进程保持运行的条件、停止方法，以及后台服务和登录状态。不要自动登录账号、开启后台处理或对公网开放端口。

需要处理钉钉时，在控制台登录个人账号，并在服务环境中准备至少一个能正常回答的 Agent。cc-stand 不代装这些 Agent。根据[配置参考](configuration.md)核对「全局设置 → Agent」和「新对话的默认规则」，再按用户要求启动 Daemon。

### 可选的全局安装

仅在用户需要长期通过 `cc-stand` 命令调用时全局安装。

```bash
npm install -g cc-stand@4.0.0 --registry=https://registry.npmjs.org/
```

只验证 CLI 时，在 macOS 或 Linux 运行 `CC_STAND_SKIP_BOOTSTRAP=1 cc-stand --version`，核对 `4.0.0`。Windows 可在独立的 cmd 子进程运行 `cmd /d /c "set CC_STAND_SKIP_BOOTSTRAP=1&& cc-stand --version"`。此变量仅跳过启动器的 DWS 准备，缺少主程序时仍可能触发下载。不要持久化该变量。

### 下载与数据

npx 只临时提供命令。打开旧数据目录时，数据库迁移会持久生效。不要在备份完成前用它试开旧库。

npm 安装脚本从 [GitHub Releases](https://github.com/alibaba/cc-stand/releases/tag/v4.0.0) 获取对应系统和架构的程序。下载失败时，先用 `npm view cc-stand@4.0.0 version --registry=https://registry.npmjs.org/` 检查包，再确认 GitHub 归档能否下载。不要切换到同名私有包、修改全局 registry 或绕过证书检查。

## 遥测

公开 npm 启动器的遥测钩子为空实现。下载程序、安装依赖、连接 DWS 和调用 Agent 仍可能访问网络。

## DWS bootstrap 与离线安装

npm 启动器默认在执行任何子命令前检查 DWS，包括帮助和版本查询。cc-stand 最低要求 DWS `1.0.55`。实际钉住版本由当前发布产物和 `cc-stand doctor` 报告；不要仅凭系统中另一个 `dws` 的版本判断运行中后端。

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

从「全局设置 → 服务与连接 → 钉钉 DWS」安装并登录。登录后先看运行中后端的权威状态：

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

先配置、后处理消息时，保持终端运行，在另一个终端做健康检查。

```bash
cc-stand server --addr 127.0.0.1:8420 --open
```

确认启用范围后，可以在「全局设置 → 服务与连接」启动 Daemon。若要一次启动控制台和后台处理，直接运行 `cc-stand`，或使用 `cc-stand server --start-daemon --open`。以上是不同启动方式，只选一种。保留原配置时沿用实际路径与地址。

```bash
cc-stand doctor
curl -fsS http://127.0.0.1:8420/healthz
cc-stand status --json
cc-stand daemon status --json
```

临时用 npx 时，在另一终端继续指定同一版本，避免调用 PATH 中的旧程序。以下示例针对默认配置。

```bash
npx --registry=https://registry.npmjs.org/ cc-stand@4.0.0 status --json
npx --registry=https://registry.npmjs.org/ cc-stand@4.0.0 daemon status --json
```

将示例地址换成实际服务地址。对非默认端口，客户端使用相同的 `CC_STAND_ADDR` 或配置。`doctor` 可能初始化配置和安装内置 DWS，仅在允许修改时执行。只要 CLI 就验证版本，不调用 `doctor` 或启动服务。

若端口被占用，先判断是否已有同一服务。确需并行试用时使用独立的配置、数据目录、端口并保持 Daemon 停止。只在用户明确需要且访问控制完备时更改回环绑定。`runtime.external_url` 仅帮助来源校验。

### 用副本试升级

停服后制作一致备份，另取副本试用。核对副本 YAML 中的工作目录、资源路径与环境变量，防止仍指向生产目录。为试用指定独立的 `--config`、`--data-dir` 和 `--addr`，验收命令用对应的 `CC_STAND_CONFIG`、`CC_STAND_DATA_DIR` 与 `CC_STAND_ADDR`。不要继承指向 3.x 的 `CC_STAND_WEB_DIST`。

先只启动控制台并验证 Daemon 已停止。不要在副本中执行会写回钉钉或其他外部系统的动作。副本里的本地忽略和编辑不会合并到原库。正式切换时重新核对原服务状态、备份和实际外发范围，再恢复原本需要运行的 Daemon。

## macOS launchd

仓库通过用户级 LaunchAgent 常驻。全局安装 npm 包不会替换原 LaunchAgent 的程序。`make start` 和 `make restart` 会启动 Daemon，仅在确认恢复监听时使用。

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

使用平台原有的进程管理器或容器入口，只托管一套 `cc-stand server`。明确需要后台处理时加 `--start-daemon`。保持数据卷持久化，核对运行用户、PATH、Agent 与 DWS 配置。远程访问优先使用 SSH 隧道或受控映射。无头登录采用上方设备流。

## 升级与回滚

1. 记录旧版本、进程管理方式、是否开启 Daemon、实际配置路径、数据目录和资源来源。从原入口停服，确认没有写进程。把**整个数据目录**备份到目录外的私有位置，包含 SQLite、WAL、配置、状态、订阅和记忆。另行保留外置配置、工作目录与对应版本的程序和 Web 资源。确认备份可读和磁盘空间充足。不要上传这些文件或导出 DWS 凭据。
2. npm 安装沿用本页公网命令。源码与 launchd 部署先确认上游是 [GitHub](https://github.com/alibaba/cc-stand)、工作树无未提交冲突，构建目标版本并用仓库脚本管理。Desktop 更新桌面包。自定义 supervisor 同时更新程序和 Web 资源。不要改写 `CC_STAND_RUNTIME_OWNER` 绕过更新归属。
3. 正式升级时用 4.0 打开原目录，保留原来的订阅、Agent 和发送策略，核实范围后按记录恢复启停状态。旧库会依次迁移到 schema 14。既有对话不会自动启用语义匹配。发现旧 coordinator 任务或关联轮次时会拒绝直接升级，保留原数据，在独立目录试用，勿删记录强行通过。
4. 首次启动会把 3.x 订阅的长期记忆复制到接管 CC 工作子目录的 `MEMORY.md`，摘要和交接记录放入 `memory/旧版资料/`。原订阅目录保留，已有长期记忆不会覆盖。多个订阅共用目录时查看启动告警，记忆仍保留在各自旧目录。复制中断先检查权限再重启。迁移完成后不要靠删除目标文件重导。
5. 检查服务版本、`/healthz`、Daemon、DWS、Agent 和原订阅。选一个已有对话核对 CC、历史与记忆，检查 Web 和服务构建是否一致。验证不需要发消息。
6. **旧版不能直接读取升级后的数据库**。确需回滚时停服，单独保留 4.0 目录及新增数据，说明回到备份时间点的影响。恢复升级前的整份备份、旧程序和配套 Web 资源，再从原入口验证。禁止只降级 npm 包后使用新库。

详见 [4.0 升级指南](https://github.com/alibaba/cc-stand/blob/v4.0.0/docs/user-guide/deployment.md#更新与回滚)。

## 安装完成回复

说明安装方式、实际命令路径和版本。已启动时附控制台地址、健康检查及 Daemon 状态。DWS 和 Agent 分别列明已验证、待登录或未检查。升级时补充备份位置和数据抽查结果。若需登录，请用户在控制台完成，避免要求粘贴凭据。
