# 部署指南

cc-stand 支持本地前台运行、macOS 用户级 launchd 和 Tauri 桌面 App。不同方式不要同时管理
同一个 data dir；标准配置依靠数据目录锁防止多个写进程并行运行。

## 本地开发

```bash
go run ./cmd/cc-stand init-config
go run ./cmd/cc-stand doctor
go run ./cmd/cc-stand server --start-daemon --open
```

构建并运行：

```bash
make build
./cc-stand server --start-daemon --open
```

`make build` 会先构建 `web/dist`，再构建 `cmd/cc-stand`。

## macOS launchd

支持的后台方式是用户级 LaunchAgent：

```bash
make start
make status
make restart
make logs
make stop
```

安装脚本会把运行产物同步到 `~/.cc-stand`，创建
`~/Library/LaunchAgents/com.cc-stand.server.plist`，启动 server 并调用
`/api/daemon/start`。日志位于 `~/Library/Logs/cc-stand.log`。

launchd 不继承交互 shell 的完整环境。应在能正常找到 `dws` 和 Agent CLI 的终端执行
`make start` 或 `make restart`，让脚本同步 PATH 和 DWS 路径类环境变量。脚本不会复制 DWS token。

不要对 launchd 管理的进程使用 `pkill`；`KeepAlive` 会立即重新拉起它。使用 `make restart`
或 `make stop`。

## 桌面 App

桌面 App 是 Tauri 壳，会启动或复用本地 `cc-stand` server 并打开 Web 控制台。生产桌面模式
管理自己的 sidecar，不创建或依赖 launchd。默认尝试端口 `8420`，被占用时使用 `8421-8499`。

- macOS data dir：`~/.cc-stand`
- Windows data dir：`%APPDATA%\cc-stand`
- 如果复用兼容的外部 server，退出 App 不停止该外部进程。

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

## 发布产物

CLI/server 发布：

```bash
make release TARGET=linux/amd64
make release-all
```

公开 release 由 `.github/workflows/release.yml` 从 tag 构建，产物与 `latest.json` 上传到
GitHub Releases。静态发布页可用 `scripts/build-public-pages.sh` 在本地生成到
`build/release-pages/`。

## 更新与回滚

设置页会按当前安装方式给出更新动作：

- 独立发布二进制或 npx/npm 启动：支持的平台可以直接在页面更新并重启；
- `make start` / launchd 源码部署：在仓库目录执行 `git pull && make restart`，页面不会只替换后端；
- Desktop：下载新版桌面安装包覆盖安装；
- 自定义 `CC_STAND_WEB_DIST` 或 supervisor：按原安装方式同步更新二进制和 Web 资源。

`make build` 会给 Web 产物写入与二进制相同的版本和 commit 标记。managed 外部资源不匹配时，
server 自动改用二进制内嵌页面，避免出现“后端已更新、页面仍是旧版”。

升级前请停服并备份完整数据目录（默认为 `~/.cc-stand`）。若状态库格式兼容，可以一起恢复上一版本二进制和 Web 资源。
升级到事项台账 schema 15 后，旧版不能直接打开新库。不要删除消息、memory 或状态目录。运行时分发细节见
[运行时分发归属与更新一致性设计](../runtime-distribution-update-design.md)。

## 升级到事项台账 schema 15

本版为事项增加归属和只追加的经过记录，并在同一个事务中更新版本号。更早的数据库依次完成前面的升级。已有事项照常查看、更新和归档；它们没有来源 CC，不会要求你确认由谁接着跟。升级之前被覆盖过的进展找不回来，之后每一版都会留下。请在停服并备份完整数据目录后升级。

## 从 3.x 升级时保留订阅记忆

停服并备份完整数据目录后，使用同一数据目录启动 4.0 服务。首次启动会把每个订阅的长期记忆复制到该对话接管 CC 的工作子目录 `MEMORY.md`。旧会话摘要和交接记录放在同一目录的 `memory/旧版资料/`，供需要时回查。旧订阅目录仍然保留。

只有空白模板且没有摘要或交接记录时会跳过。新建工作目录与已有文件重名时，目录名会加上短 ID。已有长期记忆不会被覆盖。多个订阅共用同一工作目录时，旧记忆仍保存在各自的订阅目录中，启动日志会提示。若复制中断，请保留数据目录，按报错检查文件或目录权限后重新启动。迁移完成后，即使手动删除已迁入的记忆，重启也不会再次导入。

## 升级到语义匹配 schema 14

本版在接力 schema 13 之后增加语义匹配的判断与交付记录，并在同一个事务中更新版本号。更早的数据库依次完成消息归档、接力和本次升级。已有对话和 CC 不会自动开启语义匹配。请在停服并备份完整数据目录后升级。

## 升级到接力 schema 13

本版继续使用 schema 12 的消息归档。在同一个数据库事务中为事件增加到期时间、幂等请求摘要和到期索引，并更新版本号。更早的数据库先完成消息归档升级。请在停服并备份完整数据目录后升级。

现行事项记录和内部消息继续可用。如果数据目录里有旧 coordinator 的任务或关联轮次，服务会拒绝直接升级。保留原目录并使用独立数据目录试用。请勿删除旧记录来绕过检查。回滚时一并还原备份、旧二进制和对应的 Web 资源。

## 升级到消息归档 schema 12

首次启动时服务持有数据目录排他锁，逐个导入旧消息文件。请预留能容纳数据库备份、旧消息、
索引和 WAL 的空间。旧消息文件留作备份，升级成功后新消息只写入 `state.db`。数据库、备份和
消息文件都含个人数据，请限制访问。升级前不需要上传聊天记录，也不需要导出 DWS 登录凭据。

如遇冲突，保留整个数据目录并查看[消息迁移故障排查](troubleshooting.md)。已有新写入时
不要用旧快照覆盖当前库。恢复一次过期的处理记录可能导致重复外发。

launchd 服务使用项目部署脚本停止或重启，不使用 `pkill`。真实钉钉外发验收需要单独授权。
