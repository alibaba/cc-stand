# 千问办公 provider

状态：已实现，L2 通过，2026-10-10 已本地部署；尚未发布正式产物。
部署验证见[本地部署记录](verification/qwenwork-local-deployment-2026-10-10.md)。
终端恢复与最新本地构建见[终端验证记录](verification/qwenwork-terminal-resume-2026-10-10.md)。
新增 `qwenwork` AgentType，用户明确选择千问办公集团身份和额度路由。

## 背景与传输选择

2026-10-09，本机千问办公 CN 1.2.5 内置 `qoderclicn` 1.1.59 的隐藏 `--acp`
入口实际返回 ACP v1、new/load/resume/list/close、图片及 MCP 能力。但携带有效集团 job token
的 `session/new` 实测返回 ACP -32000 Authentication required；内置源码的 ACP bootstrap
只接受 Qoder browser auth 或 PAT，没有 job/device token 认证入口。这不满足本 provider 的
身份及会话契约。生产任务采用原生二进制的双向 stream-json 协议，不经 SDK 转发，不调用
App 创建任务。原生协议保留 stdin 权限裁决、工具事件、取消及 session ID 恢复。

这是 ACP-first 规则的实测例外：当 CN ACP 提供可用的集团 job/device token 认证方法，且
通过相同 cwd、权限、恢复与 bridge L2 场景时，重新评估迁回共享 ACP transport。

独立 PKCE 登录和 `/api/v1/deviceToken/refresh` 已实测能够产生集团 access token，刷新
返回 `device_token` 和轮换后的 `refresh_token`。原生 jobToken refresh 在该 gateway 实测
HTTP 404，因此刷新由本 provider 管理，不能把 device refresh token 交给原生 CLI 自动续签。
这些是当前版本的观测，并非稳定公开 API 承诺；接口变化显式失败并要求重新验证。

## 状态与不变量

- `agent/qwenwork` 持有认证及原生会话；bridge 持有 Proxy/Execution、派发、审批、发送和恢复。
- `cc-stand qwenwork login` 使用正常 device PKCE 流程，不读取 App 缓存、Keychain 或 cookies。
  登录验证 nonce/challenge，要求集团身份；多集团时必须指定 team，不猜测组织。
- 同一 `auth_dir` 的所有 profile/进程共用一份凭据。私有目录和文件禁止 symlink，凭据文件
  仅属主可读写。跨进程文件锁覆盖 read/refresh/write；刷新轮换后的完整凭据原子落盘。
- 用户、组织和 team 三元组是身份边界；刷新后账户核对不一致则停用，不切到个人额度。
- factory、注册和 doctor 不发网络请求；每轮在投递 prompt 前获取凭据，提前五分钟刷新。
  refresh 401/403、响应丢失、身份不符或持久化失败均显式停止，不盲目重放 refresh。
- access token 只经子进程环境 `QODERCN_JOB_TOKEN={"token":...}` 传入；不进 YAML、argv、
  prompt、诊断、回放记录或日志。refresh token 只由认证模块使用，不进入任务子进程。
- 每个 turn 启动原生 stream-json child，终态后有界关闭，下一 turn 用同一个 session ID resume。
  这样子进程总能获得最新认证和启动绑定的 bridge 环境；代价是每轮一次冷启动。
  new/resume 失败不会静默换新会话；prompt 提交后的失败不因刷新自动重执行。
  回收失败保留原业务终态，附加清理失败元数据并登记 leak，停用出错会话并禁止该 Agent 新建会话；
  不把已经完成的工具结果改成待重做的业务失败。
- 长任务执行中不重启进程换 token；若中途过期则保留失败结果，由上层决定后续操作。
- transport 校验 OS cwd 与 CLI 初始化 cwd 一致，权限默认由 bridge 裁决；每次启动显式指定权限
  模式，权限请求 ID 按轮次隔离。macOS/Linux 复用 runtime guardian 和创建身份登记，父死亡
  清理整组；启动失败不绕过监管，正常关闭有界。继承 stdio 仍由原生 CLI 处理，监管不执行模型任务。
  细节及主动脱离进程组的工具边界见[进程所有权设计](agent-process-ownership-design.md)。
  外部任务发现和列表暂不 opt-in，避免接管 App 会话；没有 tool-less 能力时 dream 按既有规则降级。

## 配置与退出

默认 `auth_dir=<runtime.data_dir>/qwenwork`，`config_dir=<auth_dir>/cli`，可在 agent options
覆盖目录和 `qoderclicn_bin`。macOS 自动发现 CN App 内置 binary，其余系统使用 PATH 或显式路径。
显式配置千问办公 A2A backend 时也从同一 runtime data dir 解析认证目录，不因入口变化切换凭据。
认证 endpoint 和 client ID 固定于 CN 产品，运行时不允许把凭据发送给自定义 gateway。
`status` 只读本地到期元数据，不刷新；`refresh` 明确执行一次续签；`logout` 仅删除本地凭据。
不撤销远端会话、不影响 App 登录，也不声称 CLI 任务会进入 App 任务列表。

`cc-stand qwenwork resume` 用相同 AuthManager 按需刷新，再 exec 原生交互 CLI；认证仍仅通过环境
传入，refresh token 不进入 CLI。真实 cwd 和原生 ID 为必需恢复参数，启动不发送 prompt。
终端进程属于用户终端，关闭 daemon 不终止它，也不自动获取 bridge 会话租约。
后端固化认证与 CLI 目录、原生 binary、模型/权限参数并返回无凭据的恢复命令，前端不猜认证配置。
具体校验、运行中禁用与人工续聊并发边界见[终端续聊设计](session-terminal-resume-design.md)。

## 验证场景

L1：PKCE binding、集团选择、错误脱敏、token 到期、轮换保存、身份漂移、并发只刷新一次、
锁取消/异常权限；fake native CLI 的 multi-turn resume、终态清理、权限和中断、失败不重放。
L2：复用 bridge 原生模型回放的 nonce 记忆、close/resume、双 cwd、权限拒绝与中断、生产 Proxy ignore 和
Execution progress，使用私有 auth/config 目录、合成消息和 fail-closed DWS。
本次不修改外部消息投递契约；不做真实 DWS 写入，不以 L2 代替 L3。
结果与版本范围记入 `docs/verification/qwenwork-provider-2026-10-09.md`。
