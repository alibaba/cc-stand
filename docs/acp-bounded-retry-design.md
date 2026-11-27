# ACP 有界初始化重试与执行恢复

## 背景与取舍

初始化偶发超时、断连或返回没有细节的 `-32603`；另有 `session/prompt` 在工具已经执行后返回
ACP code `500`，以及 OpenCode 把模型服务错误封装成 prompt `-32603` 的情况。ACP 不保证保留
HTTP 429 等底层状态；两个错误码都不能证明故障暂时存在。允许有界恢复是产品选择，500 是 ACP
响应码，不推断为 HTTP 状态码。四个 ACP provider 复用共享实现，不增加配置项或 Gateway 管理。

2026-09-18 起，prompt 内部错误每次随机等待 1～3 秒，最多额外恢复两次（初次加重试共三次）。
这只用于短暂故障的恢复机会，不能解决持续的配额不足或长期限流；不通过解析 provider 原文、
扫描原生日志或复制 HTTP headers 推断原因。initialize 请求预算保持独立；guardian 启动恢复与其共用下述进程启动上限。

## 状态归属与不变量

- `agent/acpsession` 只在 initialize 内循环：每次 45 秒，最多两次，中间等待 250 毫秒。
  超时来自请求 context，断连来自连接 Done；不解析 provider message/data。明确认证、参数、
  方法、版本及明确本地配置错误立即返回。每次失败必须确认 ACP child 回收，回收失败停止。
- guardian 暂时性启动失败在清理确认后随机等待 1～3 秒，最多补试两次；与 initialize 共用
  最多 3 次监管进程启动预算，initialize 请求仍最多 2 次，避免嵌套重试相乘。
  guardian 恢复耗尽或监管设施明确不可用、且已确认清理时，额外尝试一次直接启动 Agent；
  此兜底只发生在协议投递前，不因 initialize/session/prompt 错误触发。具体分类与清理
  不变量见 [进程所有权设计](agent-process-ownership-design.md)。该恢复发生在 session/prompt
  投递前，独立于 Round 的 prompt 恢复额度。
- session/new、resume/load、set_model/mode 在 initialize 循环之外。provider 前置操作不重做。
  Send 仍同步报告未投递错误；session/prompt 不在 transport 重放。
- bridge 在当前 runtime mutex、turn epoch、item 和 capability 内处理 typed prompt 500，以及
  分类为 `internal` 的 prompt `-32603`；后者明确排除断连、超时和取消。普通工具错误、文本中的
  错误码和其他 ACP 方法不触发恢复。
  `InboxItem.ACPPromptRecoveryCount` 持久化且只增不减，同一 Round 的两种错误共用两次恢复额度，
  更换错误码、重新进入该 Round 或重启不能重置计数。历史已用一次的 Round 仅剩一次额度。
  先持久化额度和等待进度，再等待 1～3 秒；等待支持 context 取消，结束后重新检查活动轮次、
  人工裁决和外部写入状态。取消/持久化失败不继续；已预留的额度不返还。
  已消费额度的 Round 不能再借工具失败、missing-resume 或 context rotation 自动重放。
- 原连接可用时直接续接；失效时确认关闭失败 child，再按捕获的原 session ID 恢复。
  此路径不进行 session 元数据失配清空、ghost-session 新建、bootstrap 或原任务重投。
  原会话不能可靠恢复即失败。OpenClaw 仅关闭 ACP child，不管理已有 Gateway。
- 保留同一 Round、事件审计、投递游标、ActionPlan/ActionAttempts。恢复发生在当前 Send
  已投递后的事件循环，游标仍由原 Round 的投递端点在退出时推进；恢复指令本身不新增输入端点。
  失败后不再成为 errNotDelivered，也不能调用 /reprocess。
- sending/unknown/DeliveryUncertain 与已有隐式投递未知标记阻止恢复；已审批、发送、ignore 等
  持久裁决继续优先。恢复提示不是幂等保障，实际发送仍通过 TurnCommit、ActionAttempt claim。
- 每次发送及恢复前检查 context、epoch/item、持久 UserInterrupted 和 stale fence。
  重建后更新当前 turn 捕获的 session；旧事件通道不再消费，迟到回调不得写入后继轮次。

## 安全错误与进度

transport 只保存安全 method、code、分类、尝试次数；不保留可 unwrap 的 provider 原始错误。
超时、断连与未知内部错误分别展示，最终原因来自最后一次实际失败。取消保留标准 context 身份。
Prompt 进度显示实际错误码、等待秒数和下一次尝试序号（2/3、3/3），不把通用内部错误标成限流。
完成或失败显示本次调用实际投递的次数；启动失败不算已经执行过一次 prompt。

启动进度的阶段只描述最近一次失败：guardian 错误标为 `process_start`，initialize 错误标为
`initialize`；最后直接启动标为 `process_fallback`，次数为本次最终尝试（最多 4/4）。
共享监管启动预算一旦扩为三次仍保持三次，但不能把后续 initialize 错误改标为
启动故障；最终错误及退避取消也沿用最近失败的阶段。bridge 接收上述已知阶段，校验
`2 <= Attempt <= MaxAttempts`，不以 initialize 原有的两次预算过滤混合场景的 3/3。
成功提示使用最后一条有效进度的阶段和次数，避免沿用之前的 2/3。

可选的 SendWithProgress 接口接收仅在本次 Send 有效的 context 和同步进度回调。它不保存回调，
不向 Session.Events 塞入启动提示，也不建立第二个事件消费者。bridge 把进度记录为独立 control，
Runtime 仅放行明确的 ACP 初始化/恢复 control；它们不参与 thinking、最终文本、草稿或失败统计。

## 失败与验证

进度/额度持久化失败时停止恢复。取消期间仍回收已启动 child，但不会等完退避再启动下一次。
最终失败保留实际尝试次数及最后原因；成功保留重试审计并显示恢复完成。

验证等级 L2：确定性 fake ACP 覆盖方法计数、进程回收、取消、敏感 payload、原会话续接、
Round 共享额度、重启持久化、等待中的取消/新轮次/人工裁决和发送幂等；并发路径运行 race。
真实模型回放使用隔离的合成任务和 fake DWS，在真实工具完成后注入两次 `-32603`，验证模型
遵守“依据已有结果完成剩余工作，不重复已完成操作”。没有新增真实钉钉副作用，L3 不适用。

2026-09-18 的 L1 结果、L2 环境失败和未验证范围见
[验证记录](verification/acp-prompt-internal-retry-2026-09-18.md)。
