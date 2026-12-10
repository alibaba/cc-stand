# Agent 进程所有权与 Proxy 终态释放

## 背景与范围

Proxy 的启动绑定权限要求下一轮重建 child，因此本轮结束后保温无收益。普通 Codex 已统一
App Server；Qoder 等 ACP 使用持久连接。仅在 Go defer 中关闭进程无法覆盖 server 被 SIGKILL。
本设计不更改 Dream、业务重放或发送策略。

## 所有权与不变量

- bridge 在真正 Done、session ID/运行指纹已保存后释放启动绑定的 Proxy transport，保留逻辑
  session ID。checkpoint、工具执行中和权限等待都不是终态。Execution 保留已有空闲策略。
- Close 失败不删除进程记录，也不把旧 session 当成已回收；完成结果与清理错误分开，避免重跑
  已执行的业务动作；当前 runtime 的下一轮拒绝投递，要求显式处理清理故障。
- macOS/Linux 的 Codex App Server 和共享 ACP 优先通过独立 guardian 启动。guardian 是进程组 leader，
  provider 和未主动脱组的工具继承该组；stdin/stdout 协议原样转发为继承的文件描述符。
- 千问办公原生 stream-json 同样使用独立 guardian，但不选择下述无 guardian 兜底；
  guardian 启动失败即停止本轮，保持该 provider 已验证的进程监管契约。
- guardian 启动 provider 前写入自己的 PID、精确创建身份、owner PID/身份和二进制路径，且先
  建立 parent-only 存活管道。server 被 SIGKILL 后写端由内核关闭，guardian 收到 EOF 清理整组。
  管道不传给 provider，不依赖下一次启动。正常取消仍使用 adapter 有界关闭。
- registry 位于用户私有 cache 的 cc-stand/owned-processes，可用 CC_STAND_PROCESS_REGISTRY
  指定隔离目录。记录不含参数、prompt、凭据或消息。0700 目录、0600 原子记录。
- 新实例按记录核对 guardian 的创建身份及进程组，并确认原 owner 已不存在/身份已更换，才
  回收旧组。ID 不匹配绝不发信号；活跃的其他 cc-stand 实例不受影响。死亡记录逐次清理。
- 旧 .proxy.pid 仅有整数，不能补造出生身份；活 PID 一律保留并告警。新 .proxy.pid 原子保存
  PID 与精确创建身份；不再将“比 server 年轻”当作所有权证明。guardian registry 另外保存 owner 身份以支持跨重启核查。

## 失败模式与取舍

监管路径中，登记先于 provider 启动，避免启动后才登记的窗口。自 2026-09-30 起，
产品选择 Agent 可用性优先：guardian 无法使用且旧进程确认回收后，允许一次无 guardian 的直接启动。guardian 被单独 SIGKILL 时依赖仍存活 server 的 adapter 清理；
registry 不会在 guardian 已消失后仅凭旧组号杀进程，因此不保证同时单独杀掉 server 与 guardian
而保留 provider 的场景。整个进程组同时被杀时不留下运行进程。
脱离进程组/切换用户的工具不在本组清理保证内；宿主重启会由 OS 清理进程。Windows 本轮
保持既有有界 taskkill，不宣称已具备 Unix guardian 的父死亡保证。

## 验证

### Guardian 启动诊断与有界恢复（2026-09-18，L1）

本节原有的“guardian 必需”策略由下方 2026-09-30 的可用性兜底取代。监管路径成功确认仍使用
单字节协议；失败通过独立就绪管道返回白名单阶段和数字 errno，不读取 provider stderr，
不传递路径、argv、环境变量或原始错误。阶段区分 guardian/owner 身份、进程组、登记、
存活管道和 provider 启动；未收到确认时分别记录 timeout、closed、protocol、canceled。
超时只表示 10 秒就绪等待到期，不推断具体内部阶段或上游限流。记录每次失败的等待耗时、
退出码和清理结果；退出码 -1 表示未取得正常退出码，不能据此推断退出信号。

失败后关闭存活管道、向原进程组发送 SIGKILL，并有界等待 guardian 回收。只有整组终止
请求成功（或组已不存在）且 Wait 已收敛，才确认清理；发送失败、管道收尾超时或等待超时
都停止恢复，保留登记供后续核查。启动等待支持 context 取消；成功后的存活期仍由原 lease
与 adapter Close 管理，不绑定启动 context。

共享 ACP 在确认清理后，对就绪超时、确认前断连及 EAGAIN/EINTR/ENOMEM/ETXTBSY
等待随机 1、2 或 3 秒再启动。缺少程序、权限、磁盘空间、非法协议或未知系统错误不重试。
单次 Send 的 guardian 与 initialize 共用最多 3 次进程启动预算，initialize 请求本身仍最多
2 次；纯 initialize 失败保留原 250 毫秒退避。session/new/load 和 prompt 不进入此循环，
不消耗 bridge 的 prompt 恢复额度。Codex App Server 共用诊断和清理，不新增自动启动重试。

此修改不改变模型输入、会话续接或工具语义，按 L1 验证：真实子进程覆盖缺少 provider、
进程组不成立、就绪超时及回收；fake ACP 覆盖两次失败后恢复、三次耗尽、与 initialize
交错失败、明确错误不重试、清理失败阻断、取消退避，以及零提前投递。bridge 覆盖 2/3、
3/3 进度及一次 prompt，旧父死亡和跨重启登记回收测试继续作为门禁。

确定性回归覆盖 Proxy Done/checkpoint、恢复 ID、清理失败隔离；真实子进程覆盖 server
SIGKILL、正常关闭、provider 自退、创建身份不匹配、活跃 owner 不误杀与跨实例孤儿回收。
生产 adapter L2 验证 Qoder/Codex 恢复连续性。仅使用合成数据，DWS 写入为 0。

## Guardian 不可用时直接启动（2026-09-30，L1）

macOS 可在进程已有 PID、程序入口尚未执行时等待系统执行审批。固定 10 秒的 guardian
就绪等待加三次重建不能覆盖持续的系统级阻塞。用户明确选择可用性优先：guardian 是首选
监管层，不能成为 Agent 启动的绝对前提。此决定覆盖此前“失败后禁止无监管启动”的约束。

- 共享 ACP 保留原有 guardian/initialize 恢复预算；最后一次仍为 guardian 失败时，额外尝试
  一次直接启动。registry 等明确无法使用的 guardian 设施不需要重复等待，直接进入兜底。
  Codex App Server 的一次 guardian 启动失败后同样可直接启动。
- 降级只允许 typed guardian 错误，且不存在未确认回收的 child。取消、provider 自身启动错误、
  ACP initialize/session/prompt 错误和孤儿组回收不确定均不触发降级，不重放已投递的输入。
- 直接启动必须重建 exec.Cmd、stdin/stdout/stderr 管道，沿用同一程序、参数、cwd、env、
  进程组与协议初始化；失败 guardian 的 Wait 已关闭旧管道，禁止在旧 Cmd 上再次 Start。
- 直接启动只做一次；成功后仅投递原 prompt 一次，失败保留实际直接启动/协议错误。
  共享 ACP 初始化请求仍不超过两次，prompt 恢复额度不变。
- 独立 guardian 缺失时，adapter 仍负责正常取消、Close、provider 退出后的进程组清理。
  macOS 对仅剩 zombie 的进程组可能返回 EPERM；共享 ACP 仅额外等待最多 100ms，且仅在
  后续探测明确为 ESRCH 时认定已清理，持续权限错误仍记录 leak 并让 Close 返回失败。
  server 被 SIGKILL 时失去 guardian 的父死亡独立清理保证，不能声称该模式与监管模式等价。
  系统也可能阻塞直接启动 provider，此兜底不承诺绕过 OS 执行检查或保证启动成功。
- 日志记录白名单阶段、原因与数字 errno；ACP Runtime 明示“启动监管不可用，正在直接启动”
  及成功后的无独立监管状态。状态不进入模型上下文，不改变发送、审批与工具权限。

验证使用合成 provider：三次超时后一次直接启动、registry 不可用、原参数/环境/cwd 和新管道、
取消/回收未确认/provider 错误阻止兜底、直接启动失败、仅一次业务 prompt、正常 Close 和
provider 自退后的工具清理。无需模型约定变更，L2/L3 不涉及。

## 普通任务不设默认总时限（2026-09-17）

普通 Proxy/Execution 的累计运行时间不能证明任务失效，静默工具调用也不等于卡死。
取消 bridge 普通回合的 30 分钟、旧异步 Execution 的 15 分钟和独立 Execution 的默认
60 分钟总时限；旧 options.timeout_mins 忽略，不让历史配置继续截断任务。
已有明确 deadline 的协议响应仍兼容执行，调用者的取消/deadline 仍被尊重。

独立 Execution 的无 PID 阶段改用 30 秒启动登记 lease；登记后每次续租刷新 30 秒 lease，
不因运行总时长到期。保留 child 每 5 秒续租、单请求 3 秒、连续 3 次失败停止的管理关系。
启动登记失败与心跳丢失分别报告，不伪装成任务耗时过长。

bridge 的 15 分钟无事件计时只记录一次诊断，等待实质事件后重新计时；不关闭 session、
不写业务失败、不触发重试。正常完成、明确断连/退出、用户取消及管理 lease 丢失仍收敛。
空闲 session 回收仅作用于没有活动 turn 的会话；启动、控制请求和 Close 的有界限制保留。
Dream/init-memory 等独立维护操作预算不在此次普通任务修改范围。

验证等级 L1：修改 harness 计时/取消逻辑，不修改模型提示词、工具或发送权限。通过手动
时钟跨越无事件阈值、无 deadline 执行、显式取消、未登记 lease、持续续租和失联回收测试验证。

Linux 容器若 PID 1 不回收被收养的后代，整组 SIGKILL 后可能留下 zombie PID。此时进程已
退出，不能继续执行工具；回收测试检查 ESRCH 或 /proc 明确的 Z 状态，不将 kill(pid, 0)
成功单独当成存活证据。非 Z 状态、读取或解析失败仍不能通过退出断言。容器应使用具备
reaping 能力的 init；guardian 不承担宿主 PID 1 的僵尸回收职责。

登记文件原子写入单独验证成功替换、0600 权限、目标冲突与临时文件清理；非法 registry、
额外 FD 和 provider 启动失败必须阻止监管路径继续；registry 失败可按下述规则直接启动。macOS 查询已消失 PID 可能返回 EIO，
仅在 kill(pid, 0) 再次明确返回 ESRCH 时归一化为不存在，使已死亡登记能被清理；其他错误
继续保守保留，不放宽创建身份与 owner 检查。

Codex Close 同时遇到进程组清理失败与等待收尾超时时，返回组合错误，保留原始错误的
errors.Is/As 语义与超时信息；重复 Close 返回相同结果，泄漏登记只记录一次。组合失败
测试覆盖这两个错误同时发生的情况，不改变关闭预算或任务运行策略。
