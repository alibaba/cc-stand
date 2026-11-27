# 设置页会话与终端续聊

## 背景与展示

原 Session 映射只展示状态目录和 provider ID，不能识别任务，也没有恢复入口。
设置页改为紧凑的 Agent 会话列表：会话名称、来源、类型、真实 cwd、继续对话。
ID 和状态目录保留在详情；没有元数据的旧映射不猜测 Agent/cwd，禁用恢复。
列表取 managed execution registry 与当前 proxy 映射，按最近活动排序，默认 8 条可展开，不触发 provider discovery。

## 归属与不变量

bridge 根据记录中的 Agent 类型、provider ID 和真实 cwd 生成固定白名单命令。
POST 只接受映射 key 和预期 provider ID；重新查询并校验，拒绝过期、运行中、未知或缺失记录。
终端入口不修改 bridge 状态，不发送 prompt，不创建 session，不自动回群，也不取得独占租约。
它只打开原生交互客户端，用户在该客户端继续；后续原生客户端与 daemon 的并发不由此入口控制。
运行中置灰只是启动时检查，不宣称跨客户端互斥。需要长时间人工处理时先暂停相关订阅。

支持 Codex resume、Claude --resume、Qoder -r、OpenCode --session、Hermes --tui --resume、
OpenClaw tui --session（使用完整 Gateway key，不加 --deliver），以及千问办公的原生终端恢复。Loop.at 明确置灰。
自定义二进制通过配置解析；含自定义 env 的配置不自动启动，避免切到错误账号/Gateway，且不把
凭证写入命令、响应或脚本。env 的空映射、run_as_env 的空列表视为未覆盖环境；非空容器和非法类型仍拒绝。恢复时配置 Agent 类型与记录不符也拒绝启动。

千问办公的认证环境由 provider 管理，因此命令使用当前 cc-stand 二进制的
`qwenwork resume --session ... --cwd ...`。bridge 解析生效的 Agent 配置与 runtime data dir，
固化同一 auth/config 目录、原生 CLI 路径、模型和权限模式，命令不包含凭据。
`GET /api/session-shortcuts` 返回校验后的 `resume_command`，运行时页和订阅详情按类型、
原生 ID、cwd 精确匹配，避免前端从默认 home 或另一个 profile 猜账号；Terminal 按同一命令启动。
生成或复制命令不读取认证文件、不触发登录或续签；实际运行时 provider 复用共享凭据及刷新锁，
必要时先续签，再以 exec 替换为原生 `qoderclicn`，继承当前终端，不做协议转发。
这个交互进程由用户终端持有，不属于 daemon guardian；不自动投递 prompt，也不创建 bridge turn。
启动前验证 ID 与已有绝对 cwd，认证/目录/二进制错误直接失败；长时间保持终端仍可能遇到 token
到期，退出后重新运行命令取得最新 token。并发边界沿用本节规则，不新建跨客户端租约。

## 本机启动与失败模式

首版自动启动支持 macOS Terminal，只允许本机 loopback 请求且 Origin 必须匹配 Host。
通过权限 0700 的临时 .command 文件调用 open -a Terminal，脚本启动即删除自身；启动器失败也清理文件。所有 shell 参数单引号转义。拒绝 NUL、换行符和以 - 开头的 ID。
其他系统或远程访问显示不支持原因，不把服务器终端误当成浏览器本机终端。
终端启动成功只代表命令已交给终端，不代表 Agent 恢复成功；原生 CLI 错误在终端中可见。
不停止既有任务、不重试启动、不写入外部消息；失败保留原记录。

## 验证

L1：命令矩阵、参数转义、Loop.at/未知 Agent、过期 ID、缺失 cwd、运行中、非本机与跨 Origin 请求，
前端加载/错误/空态、展开、禁用原因和点击。真实模型连续性与各 provider 的 TUI 恢复属于 L2，
未执行时必须在 CR 明示；本入口不自动发送 prompt，不产生 DWS 写入，L3 不适用。

OpenClaw TUI 参数来源：[官方 CLI 文档](https://docs.openclaw.ai/cli/tui)（2026-09-20 查阅）。

### 2026-09-20 验证记录

- 前端全量：36 个测试文件、232 个测试及 10 个文档脚本测试通过。
- `make test-boundary-ci`、`make build` 通过；真实组件在浏览器以合成数据核对紧凑布局。
- `go test -race ./bridge -run 'Test(Shortcut|TerminalArg|LocalTerminal|SessionTerminal|ManagedSessionShortcut)' -count=1` 通过。
- `CC_STAND_TERMINAL_SMOKE=1 go test ./bridge -run '^TestSessionTerminalSmoke$' -count=1` 通过：原生 Terminal 执行合成 printf 并回读断言；没有启动用户会话或真实模型。
- 默认 `make test-integration-ci` 与 `CC_STAND_TEST_BIN` 指向 make build 产物的重跑均失败，子进程 signal: killed；macOS AMFI 日志确认临时 cc-stand 产物签名校验失败。不得宣称进程集成门禁通过。
- L2 各 provider 真实会话连续性未跑；完整 CI 结果以 CR 门禁为准。

### 后端增量覆盖补充

终端启动器只抽出文件生命周期与 OS opener 的窄测试接缝，生产仍调用同一 open -a Terminal。
常规 Linux CI 通过替身 opener + 合成 shell 命令验证 0700 权限、内容转义、自删、启动失败清理及临时目录不可用；无需开启 macOS 实机测试。
新增列表 GET 的本机/远程分支、Loop.at 禁用与未知映射、稳定排序和最近活动、运行中请求拒绝，
以及方法/JSON/来源错误、启动器错误传播与自定义二进制、远程配置门禁。测试断言无效请求不会启动终端。
本地定向覆盖：列表 GET、恢复 POST、命令生成均为 100%，会话汇总为 98.4%；这是函数级定向结果，CR 增量覆盖率以远端报告为准。

### 2026-10-10 千问办公恢复验证

共享凭据、原生 CLI TUI 的原会话连续性与回收已完成 L2 回放；本地服务已提供恢复命令。
构建、门禁、宿主启动失败及日志截断事故详见[验证记录](verification/qwenwork-terminal-resume-2026-10-10.md)。
