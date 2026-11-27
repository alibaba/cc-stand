# 千问办公终端恢复验证（2026-10-10）

用户要求补上千问办公的终端恢复命令。运行时页、订阅详情及设置页会话入口已接入
后端返回的同一条 `cc-stand qwenwork resume` 命令；本地服务已更新。
这是工作区本地构建，没有提交、推送或发布正式版本。

## 恢复与身份边界

bridge 以记录中的 Agent 类型、原生 session ID、真实 cwd 及生效配置生成命令，固化
auth/config 目录、原生 CLI 路径、模型和权限模式。生成及复制命令不读凭据、不续签。
运行命令时 provider 复用同一 AuthManager 与跨进程刷新锁，必要时先续签，再 exec
原生 `qoderclicn`，直接继承终端；access token 只经环境传入，refresh token 不进入 CLI。

启动不发送 prompt、不创建 bridge turn、不写钉钉消息，也不取得跨客户端独占租约。
运行中会话拒绝从控制台启动；长时间人工续聊前应暂停对应订阅。
长驻交互进程不会热更新 token，遇到到期需退出后重新运行恢复命令。
完整不变量见[终端续聊设计](../session-terminal-resume-design.md)。

## L1 与构建

| 检查 | 结果 |
| --- | --- |
| provider、CLI、bridge 终端恢复定向 race | PASS |
| `make test-unit-ci` | 最终 PASS，全量明确包列表 |
| `make test-boundary-ci` | PASS，Linux/macOS/Windows 依赖边界 |
| `go vet ./agent/qwenwork ./cmd/cc-stand ./bridge` | PASS |
| Web build/test | PASS，37 文件、258 测试，另有 12 个脚本守卫 |
| `make build` | PASS，内嵌 Web 与用户指南 |
| `make test-integration-ci`，指向最终构建的备份候选 | PASS，2.766 秒，替身 DWS 与隔离配置 |

回归覆盖固定身份与 profile 解析、参数转义、原生 ID/cwd 校验、缺失 CLI 拒绝启动、
不读认证文件的命令生成，以及前端类型/ID/cwd 精确匹配与缺失命令空态。

第一次全量 Go 门禁因并行 Web 构建替换了编译器已枚举的内嵌资源而失败。
固定资源后重跑通过。另一次同 SHA 二进制在稳定候选路径的进程集成未通过：
4 个用例出现子进程 signal: killed、缺少替身 DWS 日志或服务未就绪。
宿主终止原因未完全定位，不能把候选路径的 PASS 推广为所有启动方式均通过。

## L2 原生终端回放

使用 `TestQwenWorkTerminalResumeReplay`，复用正常集团登录的共享凭据，采用隔离
cwd/config 目录和合成 nonce 提示词。先由生产 adapter 完成一次无工具模型轮次并取得
原生 session ID；关闭 headless 会话后，编译后的恢复命令在 PTY 中启动原生交互 CLI。

最终回放 PASS：原生 TUI 显示先前会话的 nonce，凭据文件前后哈希一致，交互子进程
退出和回收已确认。模型 tool call 为 0，TUI 提交 prompt 为 0，DWS 写入为 0。
测试用例耗时 15.17 秒，race 包总耗时 16.403 秒。
首轮回放只在退出回收等待上失败；补齐 PTY 输出 drain 和精确子进程回收后通过，
验证记录在回收完成后写入。[脱敏结果](qwenwork-terminal-resume-2026-10-10.json)。

本次 token 尚在有效期内，实测的是复用与原会话连续性；没有强制再次轮换 token。
续签路径复用已验证的认证模块，不以本次终端回放声称新增刷新实测。
没有新的真实消息投递，L3 不适用；不证明 App 任务列表或扣费明细。

## 本地安装与当前运行

- 版本 `v2.6.5+qwenwork.local`，构建标识 `32071f07-qwenwork-resume-local`，
  build time `2026-10-10T10:17:08Z`。
- 已安装二进制 SHA-256：
  `55d5af5d1719418815146c4b4c0143bd6b7d3d9ac24b8c55fe0aba581edc2481`。
- 最终由直接 shell 执行启动独立 server，日志采用追加；实际 API 确认
  runtime_owner=standalone、web_source=embedded、daemon 正常轮询。
  Python 子进程探针及 nohup 启动曾失败；没有安装开机 LaunchAgent，
  也未验证当前启动方式在工具会话或系统退出后的持久性。
- `/api/session-shortcuts` 返回千问办公恢复命令，blocked_reason 为空，命令不含凭据。
  页面 DOM 中已出现该命令，复制按钮未设 disabled。隐藏浏览器标签没有可用布局，
  本次未验证视觉呈现、实际剪贴板点击或 macOS Terminal 的 OS opener。
- 13 个订阅 ID 全保留；SQLite quick_check=ok；备份范围内 168 个私有文件全在、
  Markdown 记忆未改；配置和凭据哈希均未改变。DWS installed/authenticated/version_ok/
  self_ok 均为 true。细项来自本机私有备份目录，不将私有消息或凭据写入仓库。

## 操作事故

恢复旧服务时误用了覆盖式重定向，截断了原 `cc-stand.log`。没有找到当前日志备份，
不能恢复或声称保留了这段原日志；已告知用户。配置、消息库和记忆不受此日志覆盖影响，
已按上述备份核对。最终启动改用追加式重定向。
