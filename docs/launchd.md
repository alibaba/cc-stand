# cc-stand 常驻部署（macOS / launchd）

把 cc-stand 装成 macOS 用户级常驻服务：**开机自启 + 崩溃自动重拉 + 自动开启消息轮询**，不再依赖手动 `nohup` 或浏览器开着控制台。

> Linux 请用 systemd（本指南只覆盖 macOS）。
> 桌面 App 不依赖本模式。launchd 主要用于开发、调试或无桌面壳后台部署；桌面 App 会自行管理内置 `cc-stand` sidecar，详见 [cc-stand 桌面 App 设计](./desktop-app.md)。

## 一键安装

```bash
cd <cc-stand 仓库目录>
make start                         # 构建并安装/启动 launchd 服务
```

脚本会：

1. `make start` / `make restart` 会先构建 `<repo>/cc-stand` 和 `web/dist`，再同步到 `~/.cc-stand/bin/cc-stand` 与 `~/.cc-stand/web-dist`；
   macOS 下会对仓库二进制和安装后二进制执行本地 ad-hoc 签名，并清理常见隔离属性，避免 launchd 以 `OS_REASON_CODESIGNING` 杀掉进程；
2. 生成启动包装 `~/.cc-stand/cc-stand-launchd.sh`：把软文件描述符上限提升到 65536、设置
   `DISABLE_AUTO_UPDATE=1`，拉起 `cc-stand server`，并在就绪后自动 `POST /api/daemon/start`
   开启轮询（幂等）；provider CLI 不应在 daemon 生命周期中自行替换正在使用的二进制；
3. 生成 LaunchAgent `~/Library/LaunchAgents/com.cc-stand.server.plist`，工作目录固定为 `~/.cc-stand`，并把**当前完整 `PATH` 与 DWS 认证相关环境变量烤进服务环境**（否则 launchd 找不到 `dws` / `qodercli` / `claude` / `codex` / `opencode` / `hermes`，或后台进程读不到交互式终端使用的 DWS 凭据目录；hermes 装在非标准路径时还可在配置里用 `options.hermes_bin` 显式指定）；
   plist 同时声明 `CC_STAND_RUNTIME_OWNER=source-launchd`，Web 目录带当前 version/commit marker；
4. `RunAtLoad=true`（登录即起）+ `KeepAlive=true`（崩溃必拉）；
5. 重装/重启时先让旧 server 走 SIGTERM 有界清理，等待 LaunchAgent 卸载且 HTTP 监听真正释放，
   再 bootstrap 新实例；默认最多等待约 30 秒，超时会保留现场并给出错误，而不是让两代进程争抢端口；
6. 立即加载并启动。

日志：`~/Library/Logs/cc-stand.log`

## 常用命令

```bash
make status                          # 查看 launchd 状态 + HTTP/轮询健康
make restart                         # 重建并重启服务
make stop                            # 卸载服务（保留 config 与日志）
make start                           # 重新构建、安装并启动（幂等）
make logs                            # 跟随服务日志
```

可选环境变量：

- `CC_STAND_ADDR`：监听地址，默认读 `~/.cc-stand/config.yaml` 的 `server_addr`，再退回 `:8420`。该变量同时决定 `cc-stand` 客户端命令（CLI/TUI）拨向的地址，且优先于 config 的 `server_addr`；shell 里残留一个旧值会让所有 CLI 命令静默改道到该地址
- `CC_STAND_BIN`：指定 `cc-stand` 二进制路径，默认 `<repo>/cc-stand`
- `CC_STAND_WEB_DIST`：指定 Web 静态资源目录，默认 `<repo>/web/dist`
- `DWS_DISABLE_KEYCHAIN`、`DWS_KEYCHAIN_DIR`、`DWS_CHANNEL`、`DINGTALK_DWS_AGENTCODE`、`DWS_REAL_BIN`：如果当前终端设置了这些变量，安装脚本会写入 LaunchAgent，让 launchd 后台进程和交互式终端使用同一套 DWS wrapper 与登录态配置。脚本只保存路径、渠道和开关，不复制 DWS token。

## DWS 登录态与 launchd 环境

launchd 启动的后台服务不会自动继承当前终端的全部环境。若 DWS 登录态依赖
`DWS_DISABLE_KEYCHAIN=1`、`DWS_KEYCHAIN_DIR`、`DWS_CHANNEL` 或
`DINGTALK_DWS_AGENTCODE`，只在终端里登录成功不代表后台服务也能读到同一套凭据。

当前代码默认渠道为 `7fc02261ecddc57e5e7d9a0616353407aea0b891`，AgentCode 为 `qwenwork`。
LaunchAgent 中显式设置的非空值优先于代码和 wrapper 默认值；旧渠道可能导致
`CHANNEL_NOT_AUTHORIZED`。需要覆盖时，在执行 `make restart` 的同一终端先设置：

```bash
export DWS_CHANNEL=7fc02261ecddc57e5e7d9a0616353407aea0b891
export DINGTALK_DWS_AGENTCODE=qwenwork
```

在能正常运行 DWS 的终端里刷新后台服务：

```bash
/Users/zcf/.local/bin/dws auth status --format json
make restart
plutil -p ~/Library/LaunchAgents/com.cc-stand.server.plist | grep -E 'DWS_|DINGTALK_DWS_AGENTCODE'
curl -s http://127.0.0.1:8420/api/dws/status
```

期望 `/api/dws/status` 返回 `authenticated=true`；如果配置了 self 检测，`self_ok=true`
表示后台服务已经能用当前 DWS 登录态读取用户信息。

Web 控制台顶部的“刷新连接”以后台进程实际看到的登录态为准。若终端与 launchd
使用不同的 DWS 凭据环境，修复弹窗会直接发起设备授权登录（支持扫码或打开授权链接），让官方 DWS CLI 把登录态
写入后台当前使用的环境；cc-stand 不读取或复制 token。登录完成后控制台会自动刷新缓存、
重启进程内 daemon 并复查 `authenticated` 与 `self_ok`，复查失败时展示真实原因和下一步。
因此普通用户不需要先执行下面的终端命令；它们只用于高级排障。

## 部署新版本

```bash
cd <repo>
git pull
make restart                          # 重建二进制 + 前端，并让 launchd 重启
```

`make restart` 会重新同步运行产物到 `~/.cc-stand` 并重写 LaunchAgent，避免服务从仓库目录或临时构建目录启动。

Web 设置页仍会检查新版本，但 launchd 模式不会执行“只替换二进制”的页面内更新，而是提示上述
`git pull && make restart`。如果旧版页面更新曾造成新后端配旧 Web，新版后端会识别默认 legacy
目录并自动改用内嵌页面；执行一次 `make restart` 后会恢复显式 owner 和匹配 marker。

> ⚠️ `KeepAlive=true` 开着时，**不要用 `pkill` 停服务**——launchd 会立刻把旧进程重拉。
> 要重启用 `make restart` 或 `deploy/install-launchd.sh restart`，它们都会执行有界的
> bootout/wait/bootstrap；要停用使用 `make stop` / `uninstall`。

## 订阅记录清理

订阅高级配置的“清理记录”会先要求确认整个服务短暂重启。macOS 清理使用同 PID 的
进程替换，保留当前二进制、环境、配置路径、数据目录、实际端口和 daemon 启停状态；
不会重写 LaunchAgent，不执行 `make restart`，也不会切换服务归属。只有 HTTP、daemon、
Agent 和存储安全关停后才允许新进程执行清理；关停失败或确认前崩溃时保留数据。
启动后弹窗恢复查询各类别结果；无法确认独占归属的资源会保留并报告部分完成。

## 排错

```bash
tail -f ~/Library/Logs/cc-stand.log
```

- `peerUid is required`：self（我自己）订阅的群拉取配置问题，非致命。
- `未登录，请先执行 dws auth login`：先在同一个终端运行 `dws auth status --format json`。如果终端也未登录，跑一次 `dws auth login` 重新登录；如果终端已登录但控制台仍显示未登录，说明 launchd 环境可能未同步，在该终端执行 `make restart`，让脚本把 `DWS_DISABLE_KEYCHAIN` / `DWS_KEYCHAIN_DIR` / `DWS_CHANNEL` / `DINGTALK_DWS_AGENTCODE` 写入 LaunchAgent。
- `claude/codex CLI not found in PATH`：launchd 没继承交互式 shell 的 PATH；在能找到 CLI 的终端里执行 `make restart`，让脚本重新把当前 PATH 写入 LaunchAgent。
- `qoder acp ... context deadline exceeded`，并伴随 `Cannot change directory` / `Unknown Error`：
  如果 workspace 在 Documents/Desktop 等 macOS 受保护目录，LaunchAgent 没有自动继承 Terminal 或
  Codex App 的 Files and Folders 授权。按[故障排查](./user-guide/troubleshooting.md#qoder-acp-初始化超时)
  给实际安装的 cc-stand/qodercli 授予该目录权限，或使用 Desktop/前台模式。持久 Qoder
  Proxy/Execution 必须从真实 workspace 启动，不能用临时空目录规避权限；重启不会自动重跑已失败任务。
- `possibly due to low max file descriptors`：先 `make restart` 重新生成 wrapper；新版启动时会执行
  `ulimit -n 65536`。若日志同时出现“无法把 launchd 文件描述符上限提升”，检查用户级 launchd
  hard limit 后再处理，不要反复扩大 ACP timeout。
- `http2: timeout`：钉钉 MCP 网关偶发超时，自动重试即可。
- `exit 137` 或 `last exit reason = OS_REASON_CODESIGNING`：二进制存在，但被 macOS 代码签名校验杀掉；重新执行 `make restart` 会重建、重新签名并安装。
- 日志出现 `waiting up to … for the current holder to release` / `took over listen address`：
  端口被上一个实例占着时，新实例不再秒退，而是在进程内退避等待并在端口释放后接管
  （默认最多等 `runtime.handoff_wait`，即 10 分钟）；等待期间响应 SIGTERM。只有等待预算
  耗尽才以退出码 3 退出，此时按日志提示先停掉在位实例再重试。外部脚本托管时建议升级走
  自己的 stop/start，不必依赖“进程退出即重拉”。
- 控制台：浏览器打开 `http://localhost:8420`。

### 本机终端续聊

设置页的「继续对话」在 macOS 用户桌面会话中通过 Terminal 启动原生 Agent TUI；需要本机回环地址访问。无桌面会话的部署不可使用此入口；启动失败不改变订阅或 daemon 状态。详见 [会话终端恢复设计](session-terminal-resume-design.md)。
