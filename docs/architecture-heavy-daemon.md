# 架构设计：重 Daemon / 无状态 Server

## 语义匹配的生命周期

匹配结果写入连续失败时，daemon 暂存已完成的判断，每秒尝试补写。补写沿用原尝试 ID、阶段和已用调用次数，成功后通过派发器按原顺序交付。每 5 秒检查已过期的判断，仅将无人处理且没有待写结果的记录标为超时。不重放正在聚合的消息。停机取消并等待恢复任务退出，进程重启后以 SQLite 中的调用预算和截止时间为准，未写入的内存结果可能丢失。

事件处理器将待判材料的引用写入 Store。daemon 启动时重建尚未完成的判断和聚合窗口，停机时取消调用并等待调度退出。推理期间不持有 worker 或数据库锁。独立并发闸限制同时运行的模型调用，超时不会提前回收尚未退出的调用名额。语义匹配使用 Agent 时会创建临时无工具 Session，目标 Stand 的对话 Session 按原规则复用。详见[事件派发](event-pipeline-design.md)。

## Codex 用量观测（L1）

Proxy、Execution、memory 和 A2A 的事件消费点接收 adapter 的结构化用量快照，交给独立
SQLite 账本；Store 拥有独立有界合并 writer，事件消费不等待用量写库。Server 按需只读查询。用量通知不进入模型上下文、业务 timeline 或发送状态机，
计量失败不重试模型。memory 的 trace 归属与 A2A 的独立 turn 归属由 bridge 确定。
生命周期退出只标记未完成用量，不改变原有业务结论，详见 [计量设计](codex-usage-design.md)。
server 另拥有一个独立于 daemon 开关的用量清理 worker：启动及每 24 小时按配置期限
（默认 90 天）分批删除 token_usage 过期终态行；Close 先取消并等待 worker，再释放运行时资源。
清理和后台计量通过 TryLock 退让业务写锁，小事务间释放锁；关闭采集来源后排空 writer（约 1 秒预算）再关闭 Store。
清理不得修改其他业务表或消息、会话、订阅、记忆文件，不新增备份或归档机制。

## DWS Stream 消费者的生命周期（L1）

消息事件消费者属于 daemon generation；adapter 工厂与单次 `PollOnce` 不创建后台资源。
daemon 启动安装 lifecycle，轮询按现有订阅/profile 规则对账目标；停止先取消消费者并 join，
再释放 generation。旧 lifecycle 的回调只修改自己的有界提示表，不能回写新 generation。
配置删除/禁用路由时清空提示并取消消费者；身份、历史和 dispatch 仍由 Engine 单 owner 管理。

同 profile 一个 DWS consume 同时接收单聊/群聊事件，不能停止共享 bus。stdin EOF 让 DWS
清理本 consumer 新建的订阅；复用的订阅由 DWS 保留，不使用 `--ephemeral` 或 `event stop --all`。
`os/exec` 管理两条输出管道并以 5 秒 WaitDelay 限制关闭等待，启动 ready 等待以 30 秒封顶。
错误和日志不带原始 stdout/stderr，以免消息或凭据泄漏。

本阶段对每个 profile 每代只尝试创建一次订阅，不自动重启失败的 consumer；终态条目保留，
配置的反复删除/添加不能在同一代重置预算。创建前在 data-dir 的 `message-event-holds/`
目录用 selector 的 SHA256 建立 0600 空文件，只有真实 ready 才删除；因此 ready 前失败、
取消或崩溃后，重启也不能重置创建预算。该目录为 0700，不保存 selector 明文、正文或凭据。
写保护文件失败则只轮询，不尝试远端创建。ready 之后的网络重连交给 DWS，consumer 退出
则降级轮询。相比 DWS 允许的有限补偿重试，这是有意保守的取舍：排障并确认订阅及授权
状态后，管理员才可显式清理对应 hold 再重启。不能循环清理或重启绕过 retryable/cooldown。
切换 DWS 二进制或重新启用已停用的 Stream 需要重启 daemon，期间轮询继续提供消息同步。

## 2026-09-15 平台插件边界

平台工厂、协议解码、安装和认证诊断位于 platform；bridge 拥有单写者状态和配置事务。候选实例创建失败不落盘、不发布。一个 Action Plan 在预检前固定适配器并保持到整组投递结束，调用期间不持有配置锁。工厂不得进行外部 I/O 或创建后台资源。

详细接口与失败不变量见 [插件设计](platform-plugin-design.md)。


### 启动恢复与持久化边界（L3）

订阅 ID 迁移和孤儿归属迁移先在 clone 上构造候选，再执行可回滚 resource rename，最后原子保存
state；state、message rename、workdir rename、orphan adoption 或 config save 任一步失败都会返回
error、增加 errors 统计并逆序回滚，内存只在磁盘提交成功后切换。重复启动从旧边界安全重试，不产生
action、审批或 DWS。

> 状态：已采纳（2026-06-12 讨论定稿）。本文档是后续演进的依据。
>
> 消息、Round、Proxy/Execution session 和并发事件的统一处理规则见
> `docs/message-processing-concurrency.md`。本文聚焦 daemon/server 权责、单写者和持久化方向。

## 2026-08-14：Session teardown 有界超时（issue #692878）

不变量：**`rt.mu` 永不因 session teardown 被永久持有**。此前
`runtimeSessionTeardown.close()` 无界等待 adapter `Close()`，而 claudecode
`Close()` 在组杀后对 `cs.done` 的最后等待也没有上限；进程组外的孙进程
（setsid 子进程、MCP bridge）持有 stdout 写端时 `cmd.Wait` 永不返回，
`Close` 挂死，持锁调用方（turn 入口、idle watchdog、配置替换）之后的该订阅
所有 turn 永久阻塞，只能整进程重启。

两层有界化：

1. adapter 层（`agent/claudecode/session.go`）：`Close()` 在 stdin EOF
   （graceful，默认 120s 对齐 Stop hook）、SIGTERM（`claudeCloseSIGTERMWait`，
   5s）之后做组 SIGKILL，最后等待 `cs.done` 以 `claudeCloseFinalWait`（10s）
   封顶；超时即放弃 reap 并记 ERROR。进程组已被 SIGKILL，残留只是无法回收的
   等待 goroutine，不再是活性问题。
2. bridge 层（`bridge/engine.go`）：`runtimeSessionTeardown.close()` 用
   `sessionTeardownJoinTimeout`（150s，高于所有在编 adapter 的有界总和）封顶
   join；`Close` 在 once 守护的 goroutine 内执行，超时返回错误，调用方照常
   清空 `rt.session`/`rt.sessionTeardown`，订阅下一条消息即可重建新 session。
   owner 晚到时其结果仍可被后续 join 观察，`Close` 全程只调用一次。

失败模式：超时放弃后旧进程树若仍存活会成为孤儿（组杀已尽力），bridge 记
ERROR 日志；相比旧行为（整订阅永久卡死）这是明确的取舍。任何新增 agent
adapter 的 `Close()` 必须有自身有界超时，bridge 封顶只是最后防线。

## 2026-08-14：Server 启动先 bind 后启 daemon，端口占用独立退出码（issue #692878）

背景：应用内更新 spawn 的孤儿继任进程抢占 :8420 后，watchdog/launchd 拉起的
新进程 bind 失败即 `log.Fatal` rc=1，supervisor 把它当崩溃做指数退避重试，
形成 5→120s 的崩溃循环；且旧实现在 `ListenAndServe` 之前就 `StartDaemon`，
bind 失败时 daemon goroutine 已在将死进程里空转。

规则：

1. `runServer` 先 `net.Listen` 成功，再 `StartDaemon`。bind 失败不产生任何
   daemon 副作用。
2. bind 失败时探测在位 `/api/status`：确认是 cc-stand 后打印其版本与 pid、
   明确的处置指引（先停旧进程），并以独立退出码 `exitCodeAddrInUse = 3`
   退出。supervisor 可据此区分「健康在位者」与真崩溃，停止退避重试。
3. 探测是 best-effort：非 cc-stand 应答或不可达都退回普通错误日志，退出码
   不变（仍是 3，因为地址确实被占）。

未覆盖：应用内更新的 spawn 继任机制（`startDelayedServerRestart`）本身保留，
交还 supervisor 的 marker 文件方案属于后续部署改造；本机 watchdog 脚本
`rm -f .lock` 破坏 flock 的问题在部署侧修复，不在本仓库范围。

## 2026-08-15：更新交接结果可观测——update-pending marker（issue #694432）

背景：spawn 继任的更新交接没有结果回执。继任进程若按退出码 3 放弃（在位者
健康）或始终未起来，继续服务的旧进程对此一无所知，WebUI 只能等到轮询超时，
更新静默不生效。

规则：

1. `/api/version/update` 替换二进制成功后、spawn 继任前，在数据目录写
   `update-pending.json`（期望版本 + 请求时间）。写失败只告警，不阻断更新。
2. `/api/status` 每次调用对账 marker：本进程核心版本 ≥ 期望版本即确认并删除
   marker；否则在响应中透出 `pending_update`，超过确认宽限
   （`pendingUpdateConfirmGrace`，默认 60s）置 `unconfirmed: true`。宽限覆盖
   继任 0.6s 延迟与 supervisor 退避，避免健康重启期间误报。
3. 状态归属：marker 是数据目录文件，跨进程交接存活；读写由 `Server.updateMu`
   串行化。无论最终是哪个进程在位（新二进制，或保住端口的旧实例），都由该
   进程如实上报。
4. WebUI 消费：更新等待流程命中 `unconfirmed` 或版本不符直到超时，均提示
   「更新未生效，请重试」；服务信息卡片对未确认更新展示常显横幅。

失败模式：marker 丢失（数据目录被清）退回旧行为（只能靠前端轮询超时）；
运行版本无法解析为 semver 时永不确认，marker 保留——宁可多报也不漏报。

## 2026-08-28：EADDRINUSE 进程内接管等待（SVIP-1）

背景：2026-08-14 的退出码 3 方案假设 supervisor 能区分「健康在位者」与崩溃。
生产实测不成立：用户侧外部 watchdog 不认任何退出码，一律无限重起。升级期间
旧实例还占着 :8420 时，新实例每轮启动即退 3，8/21、8/24 两次升级各循环
40~90 分钟；且自动更新会主动推版，无法要求用户手动升级（SVIP 反馈记录
issue 1）。

规则：

1. 核心语义从「立即退出、靠 supervisor 重起」改为**进程内等待接管**：
   不管外部 watchdog 是什么重启语义，等待中的进程持续存活，不再形成
   退出-重起打转。
2. `runServer` 现在在创建 Store/启动 daemon **之前**完成绑定。等待接管的
   进程不持有 data-dir 排他锁，在位者退出后端口与锁可一并接管；也避免
   data-dir 锁失败掩盖 EADDRINUSE 交接。先绑定后启 daemon 的既有不变量
   保持不变。
3. 绑定失败后先短超时探测在位者 `/api/health`（健康旁路，绕过 Store/引擎
   锁）：健康 cc-stand 以 Info 级别记录其在位版本（`/api/status` banner）；
   无响应或非 cc-stand 应答（可能将死的僵尸进程占着端口）以 Warn 级别
   记录。两类在位者进入同一条等待路径。
4. 等待是退避重试绑定：2s → 4s → … 封顶 30s，**每次重试前重新探测**并打
   一条进度日志；绑定成功即记录接管事件并正常继续（之后才创建 Store、
   按需启动 daemon）。总时长上限由 `runtime.handoff_wait` 控制，默认
   10 分钟（`DefaultHandoffWait`）；负值显式关闭等待、恢复立即退 3 的
   旧行为。
5. 等待全程响应 SIGINT/SIGTERM（干净退出 0）；探测带短超时，不会挂死。
6. 超过 `handoff_wait` 仍无法绑定，才以退出码 `exitCodeAddrInUse = 3`
   退出，保留原退出码契约供人介入；退出前再次探测并打印在位者信息。

退出码契约：`3` 的语义从「地址被占，立即放弃」收窄为「地址被占且进程内
等待预算耗尽」。对无法识别退出码的 watchdog，新语义下它看到的不再是每轮
秒退的进程，而是一个最多存活 `handoff_wait` 的等待进程；预算耗尽退 3 后
即使被再次拉起，也只是重复有界的等待而非崩溃风暴。

对应用内更新的衔接：继任进程若发现健康在位者，不再立即放弃，而是等待接管；
在位者一直健康时，继任在预算耗尽后仍按退出码 3 放弃，`update-pending`
marker 对账机制（2026-08-15 节）继续负责「更新未生效」的可观测性。代价是
这类放弃从秒级推迟到 `handoff_wait`，WebUI 更新等待窗口远短于此，结果不变。

对外部 watchdog 的建议：新机制不再依赖外部重启语义收敛升级窗口；外部
watchdog 如需进一步优化，可把退出码 3 视为「在位者健康，退避而非立即
重起」，升级流程应走其自身的 stop/start 而非另起进程。

失败模式与取舍：

- 同 data-dir 的重复启动不再在 data-dir 排他锁处秒退（bind 已移到取锁
  之前）：重复实例会先等满 `handoff_wait`，在位者一直健康则以退出码 3
  退出，在位者退出后接管端口才会在取锁时报「数据目录已被占用」。升级交接
  与误启动在等待期内无法区分，这是有意的取舍——代价是误启动的诊断从秒级
  推迟到预算耗尽，日志中的在位者信息仍可定位。
- 信号覆盖只作用于等待期：绑定成功（直接绑定或接管）后立即恢复默认
  SIGINT/SIGTERM 语义，服务期进程行为与本变更前一致；等待期收到信号则
  干净退出 0，不挂死。

## 已知局限（issue #692878）

- teardown 超时放弃后旧进程树若仍存活会成孤儿（组杀已尽力），靠 ERROR 日志
  可观测；150s 上限内持锁仍较长（claudecode graceful 120s 设计使然）。
- spawn 继任机制本身保留（`startDelayedServerRestart`），交还 supervisor 的
  marker 方案属部署改造；watchdog `rm -f .lock` 破坏 flock 需部署侧修。
- 退出码 3 不再是升级窗口的收敛手段：2026-08-28 起 EADDRINUSE 走进程内
  等待接管（见上文），外部 watchdog 无需识别退出码也不再崩溃打转；退出码 3
  仅在等待预算耗尽时出现，作为人工介入信号保留。

## 2026-08-31：服务期信号的有界 runtime 清理

持久 ACP transport 使 Agent child 不再天然随单轮结束。旧 `runServer` 只在端口接管等待期响应
SIGINT/SIGTERM；绑定成功后恢复默认信号行为，进程直接退出，不执行 `Server.Close`。因此正常的
launchd restart 也会留下由 PID 1 接管的 Qoder ACP child，持续占用连接和内存。

现在同一 signal context 覆盖服务期：收到信号后 HTTP server 先以 5 秒预算 shutdown，停止接收
新请求；`Server.Close` 以 `sync.Once` 执行，先取消 daemon、等待 daemon goroutine 最多 10 秒，
再调用 `Engine.ResetRuntimes` 关闭 live AgentSession 和 provider child。命令入口给整个资源清理
20 秒总预算，超时记录告警后允许进程退出。session id、agent type、prompt/config fingerprint
仍保留在 Store，下一次启动按原兼容性 fence resume，不因资源关闭清除会话历史。

这不是迁移路径 Phase 4 的“在途轮次完成后无损交接”：信号到来时允许中断当前 turn，持久 Round
由既有启动恢复/显式重跑规则收敛；也不覆盖 SIGKILL、OOM、宿主崩溃或 adapter Close 超过总预算。
目标只是让正常 supervisor stop/restart 不再系统性泄漏持久 Agent child，同时保持关停有界。

源码 launchd 部署因此不能在 `bootout` 后固定 sleep 0.5 秒就立即 bootstrap：正常关闭含 HTTP、daemon
join 和 runtime child 回收，实机约需数秒。install/restart 现在等待 LaunchAgent 已卸载且 HTTP 监听已
释放（约 30 秒有界）再启动新代；超时 fail closed 并保留日志。wrapper 同时把 launchd 默认 256 的
soft `RLIMIT_NOFILE` 提高到 65536，避免 provider transcript/session 扫描先耗尽 FD、再以无关的
initialize/chdir 错误暴露。该资源设置不改变 Engine 单写者或 restart recovery 语义。

## 订阅记录清理的重启边界

删除订阅配置不是数据清理。分类清理涉及 SQLite、消息缓存、记忆、附件和受管理备份，不能仅调用
`StopDaemon` 后删除：HTTP 延迟同步、用量写入器、记忆任务和持久 provider child 都可能继续写入。
因此清理采用已确认的进程重启，在新进程取得 data-dir 排他锁后、Engine/恢复/写入器启动前执行，
不增加一套与正常运行并存的数据写入编排。

清理 API 只接受本机同源控制台或本机 owner 凭据，拒绝 Proxy capability；预检凭据绑定订阅快照并
限时有效。提交必须同时确认不可恢复的类别范围和整个服务重启，以 request ID 保证网络重试幂等。
先持久化不含正文的任务元数据，再封闭新 HTTP 与 Agent 生命周期入口，并占住临时记忆 Agent 令牌。
运行中的 turn、外部执行和未处理的进程泄漏会阻止提交；投递不确定状态还需在启动清理前重新核验。

Unix 使用同一可执行文件的 `exec`，保留 PID、环境、显式 config/data-dir/监听地址和 daemon 开关，
不替换二进制、不复用版本更新的 spawn 继任、不修改 launchd/Desktop 归属。Windows 不安装该重启
能力，预检明确报告不支持并拒绝提交。HTTP request context 继承服务退出 context，让 SSE 长连接和
可取消请求先退出，再等待 HTTP Shutdown；连接仍未退出或 runtime 关停失败时禁止进入删除阶段，不把超时视为
“已经安全退出”。任务入队时 `shutdown_confirmed=false`；只有有界关停完成且确认没有运行时、
外部执行或泄漏进程后才能持久化关停确认。确认前崩溃或显式中止的任务在下次启动标记失败，
不执行删除；已确认任务才允许恢复分类清理。关停确认和中止必须仍持有 Store 排他锁；关闭 Store
后旧 owner 不能再修改任务。任务结果持久化，页面恢复连接后查询，而不是用断线推断成功。
中止只撤销该任务的删除授权，不恢复已关闭的 HTTP/Engine；失败路径返回顶层后进程退出。
因此本次进程的清理准入屏障和版本更新占位保留到退出，不能仅复位版本标志来假装恢复服务。
清理与版本更新在同一锁内争用占位，任一方先取得占位都会阻止另一方。
任务账本同时承担 request ID 的持久幂等证据；不能仅按条数裁剪终态记录，否则旧请求可能再次清理。
泄漏检查同时读取内存 registry 和持久化记录，不能假设尚未写盘就没有遗留进程。A2A 会话重置时的
Close/Stop 错误一直保留到最终关停，成功关闭替代会话不能抹去此前失败。Engine 同样保留本次运行中
的 Close/Stop 失败和 join 超时证据，包含丢弃污染会话、异步中断及已移出运行时表的旧会话；预检、
提交和关停确认均拒绝清理。即使旧 Close 后来成功，该 Engine 生命周期内也不清除此证据：选择保守
阻塞而非猜测旧写入者已经退出，需先检查诊断并重启服务后重新预检，不改变普通任务或会话重置结果。

类别选择相互独立；订阅配置、身份和同步进度不随内容删除。处理记录清理必须保留消息去重、投递
安全证据及历史 Proxy session 的排除身份，避免重放消息或把旧 Proxy 误发现成外部 Execution。
共享事项、跨订阅引用、全局日志、外部 Agent 历史和无法证明独占归属的文件不纳入自动删除。
已删除类别可以在崩溃恢复时幂等重试，跳过或失败必须明确报告，不能声称已经清除所有副本。

工作目录独占性按真实路径、祖先关系和文件身份核验，包括符号链接别名及尚未创建的路径后缀；
任一配置路径无法确认时保留默认工作目录内容。附件清理覆盖独占默认目录内的 `.cc-stand/images`
和 `.cc-stand/attachments` 暂存副本，不触碰自定义或共享 execution workspace；路径解析仅用于
归属判断，实际删除仍经固定 `os.Root` 和逐层不跟随符号链接的检查。

## 2026-08-08：配置保存事务与乐观并发（OCC）

配置写入统一走提交层：整份 `PUT /api/config` 必须携带 `If-Match`（缺失 428；
`*`/弱校验器/过期值一律 409 fail closed，无无条件写通道），ETag 是落盘形态
YAML 的 sha256 强校验器，跨重启恒等；引擎内部窄更新走锁内 clone-mutate。
整份 PUT 还必须显式携带全部顶层键：缺键 body 在任何 decode/默认值补齐/落盘
之前就 `400` 并点名缺失键（fail closed，配置零变化），显式空值
（`"subscriptions": []` 等）仍是合法清空；只改目标字段的整份提交保持不变。
提交短临界区只做纯校验、YAML 原子写和内容换页（`*e.cfg = *candidate`，
Server/Engine 共享指针身份不变），持久化成功前内存、adapter、ETag 全不变化；
options 变化的 platform adapter 在提交内即时重建，保存不调用全局
`ResetRuntimes`。外部 DWS 校验（变化 selector 的 `VerifyProfileTag`、变化
platform options 的有界自检）在锁外执行且 fail closed；确定性 routing 校验
先于一切外部调用。`pollMu` 保持为短时配置 authority RWMutex，慢 DWS 轮询
工作不再持有它的解耦由独立 `pollCycleMu` 承接。完整契约、失败模式与验证见
[`config-save-design.md`](./config-save-design.md)。

## 2026-08-06：运行时分发归属约束自更新

server 的二进制替换不能脱离启动器和 Web 资源所有权。独立二进制可以在受支持平台自更新；
`make start` 的 launchd、Desktop sidecar 和 custom external Web 必须交还各自 owner 更新。Web 挂载与
更新权限统一由 `RuntimeDistribution` 决定，managed 外部 Web 的 version/commit 不匹配时使用内嵌
资源。更新执行在任何发布网络和本地写入前重读 owner，使用 check/apply CAS token，并保持进程内
单飞到退出，不能因旧页面或并发请求启动第二次替换。完整不变量、legacy 自愈和失败模式见
[`runtime-distribution-update-design.md`](runtime-distribution-update-design.md)。

## 2026-08-05：Dream 全局资源令牌与持久熔断

Dream 仍由重 daemon 的现有 Poll/手动入口驱动，不拆成独立调度服务。subscription lock 保护各自
cursor/发布事务，daemon 级容量为 1 的令牌保护一次性 Agent/session 的完整资源生命周期；释放令牌前
必须关闭该 session 自有进程组并停止该 Agent 的 provider proxy，不能触碰 Proxy/Execution 常驻会话。

subscription `.state.json` 保存失败类别、attempt、next retry、circuit 和有效 Agent 配置指纹；data dir
根部 `dream-resource-state.json` 保存全局资源 cooldown/health 状态，两者都原子写入并在重启后恢复。
临时错误有界退避，确定性和未知错误 fail closed；全局资源 circuit 冷却后必须先通过当前平台可可靠
获得的健康信号才闭合。Linux cgroup headroom 是当前唯一启动前内存信号，其他平台明确降级为不可用；
进程自身被 OOM kill 无法事后提交状态，不得据此声称具备 OOM 检测。

daemon/caller context 的主动取消属于运行时生命周期终止，不是 provider 失败：只有 caller context
本身为 `context.Canceled`、本轮错误链也包含该取消且不存在 cleanup resource failure 时，才跳过
subscription failure/circuit/cursor 持久化；provider 独立返回 canceled/unknown 仍 fail closed，deadline
仍按 transient 处理。Unix 最终进程组 kill 的 `EPERM` 也不能直接忽略，必须在有界探测中确认原 PGID
已不存在；存活或探测不可确认继续作为资源清理失败并打开全局 cooldown。

## 2026-08-03：跨订阅 Mission 的持久状态与短时执行

跨订阅事项继续由重 daemon 单写，不引入远端 scheduler 或常驻“全局 Agent”进程。业务上长期存在的
Mission 与实际运行的 coordinator Turn 分离：等待联系人、审批或 Execution 结果时只保留 SQLite
状态；新事实到达后才提交按 `mission_id + requested_revision` 合并的 durable work，并占用一次短
coordinator Turn。等待本身不是新事实，不能周期性唤醒模型。

SQLite schema v2 为每个 MissionAggregate 保存独立行；aggregate 包含 Mission、Step、Observation 和
当前 CoordinatorWork。`InboxItem.MissionLink` 只保存 child round 的稳定关联。Mission 事实、work
revision 和确定性 child inbox item 必须在同一 Store transaction 内提交，磁盘提交成功后才能激活
worker；任一步失败都回滚 clone，内存、SQLite 和 worker 可见队列不能出现部分接受。旧 schema 仍按
既有规则 fail closed，升级由明确的 v1 -> v2 migration 完成，不能让旧进程忽略安全状态后继续运行。

每个 Mission 同一时刻最多一个 claimed revision。claim 记录带进程启动随机量的 generation，apply/settle
使用 revision CAS；内存 daemon 计数即使在重启后重复，也不能与旧进程 generation 相等。daemon stop
会取消并 join 已 claim 的短 Turn，旧 generation 的迟到 callback 不能清理或覆盖新 generation。
proposal 与 attention 持久化同时失败时不推进 coordinator cursor，而是释放为 pending；释放也失败时
保留旧 claim，由下一启动 generation 接管。启动恢复只扫描 pending work 和可证明已过期的 claim，不按长期 Waiting Mission 数量创建
goroutine，也不重放已经形成 ActionAttempt 投递事实的 child round。

恢复边界遵循“持久事实先于运行时”：

- Begin/Observe 与 durable pending work/requested revision 同事务；内存 wakeup 只在 commit 后发出，
  即使 wakeup 丢失或进程随即退出，启动恢复仍能看到待处理 revision；
- child item 与 Mission link 同事务，提交后激活失败只需恢复激活，不得再创建第二个 item；
- blocking attention 先形成 durable fact，再以 attention 内容散列出的确定性来源 child 通知请求人；
  若进程在两次提交间退出，启动扫描会补建同一 child，不能产生第二个通知 item；
- Action Plan 已 `sent` 时只回灌事实，`sending/unknown` 时停止并等待核实，不能由 coordinator 自动重发；
- Mission-linked action 的 `pending -> sending`、`sent/failed/unknown` 与对应 Step、blocking attention、
  来源最终完成在一个 SQLite transaction 中提交；Inbox 与 Mission 任一侧持久化失败都整体回滚；
- 全局 delivery blocker 会把尚未 claim 的 sibling 保存为带私有 hold 的 Draft。启动恢复先重建投递事实，
  再只恢复 lane 允许且没有 hold 的 pending plan；本人已手动回复形成的 hold 必须由账号本人明确审批，
  不能在重启时重新执行易失的检测并 fail-open 发送；
- Store 提交失败、来源硬开关关闭或 Turn capability 失效时零 child item、零 Action Plan、零外部写入；
- coordinator 没有新事实、可持久工作或明确 attention 时必须 settle，不能自行热循环。
- coordinator 输入若超过有界投影，Bridge 在调用 Agent 前持久化 blocking attention 并 park；当前切片
  不做自动压缩或续跑，账号本人只能分页检查详情并以简化事项重新发起。

Mission coordinator 只随 daemon/server 生命周期运行。`daemon stop` 取消并 join 已 claim coordinator，
尚未 `sending` 的 child 保持 durable pending/hold；已进入外部调用的 action 只允许结果落盘。单独
`poll-once`、HTTP poll-once 或 daemon 已停止时不创建临时 coordinator，也不向 Proxy 暴露可兑换的
Mission capability。启动时在 HTTP ready 后执行上述恢复，再启动固定 worker pool。

普通 Proxy 每个 Turn 用 `core.StartBoundSessionEnv` 建立带当前 capability 的新 transport；协议、模型、
options 和 workdir 兼容时仍 resume 相同持久 session ID。capability 因而只活在当前 invocation，不会被
旧的长生命周期 Agent 进程继承。订阅 ID 启动迁移除了 Inbox/Step/Observation 引用，还精确迁移
Begin/Observation intent key 的 subscription 前缀；迁移后的 Begin/Report replay 必须命中原记录。

Mission 的完整产品边界、当前实施切片和后续能力见
[`cross-subscription-mission-design.md`](cross-subscription-mission-design.md)。

## Agent turn 静默诊断（2026-09-17 更新）

普通 Proxy/Execution 不设默认总运行时限。bridge 每 15 分钟无实质 event 记录一次诊断，
不关闭 session、不标记失败、不自动重跑。Text、Thinking、ToolUse、ToolResult、非终态
Result 等实质事件重新启动诊断窗口，空 streaming marker 不刷新窗口。静默可能来自长工具
调用，不能据此声称卡死；持续事件也不等于业务取得有效进展。

调用方取消、人工 interrupt、明确断连和错误仍按原有逻辑处理。独立 Execution 由启动登记
与可续租心跳检查管理关系，和任务总时长分开；任务结束后的空闲进程回收继续保留。
维护操作、单次控制请求和关闭有各自预算，见 [进程所有权设计](agent-process-ownership-design.md)。

## 2026-07-22：Turn Context 启动恢复

重 daemon 启动获得 data-dir 排他锁后，在激活 worker 前恢复当前 ActionPlan/ActionAttempts 和
subscription worker 状态。旧回复计划字段不再解码、迁移或 quarantine。

恢复器把已明确 sent 的 continuation 视为有意 waiting，而不是僵死 processing。该规则现在适用于
user/group auto/always；恢复保持 Round、ActionPlanHistory 和 attempts，不调用 DWS。
`sending/unknown`（以及任何已标记 `DeliveryUncertain` 的 attempt）都进入人工对账，
startup recovery 与 retry API 均不自动重发。若确认 reply 与仍运行的
execution 同属 origin，reply 只记录发送事实，origin 在 execution 完成前保持 processing；完成后以
durable result Round 接管。人工 terminal 永远优先于迟到回调。

配置原子替换继承既有权限，新文件默认 `0600`；Windows 新文件显式设置为仅当前用户和
SYSTEM 的 protected DACL，替换以零 flags 调用 `ReplaceFileW`，ACL merge 失败即失败，并在返回成功
前校验目标安全描述符未变化。

Proxy 启动也有一个持久化握手：每轮在可能阻塞的 `StartSession` 前发布 cancel，人工 interrupt 在同一
mutex 下先持久化 `UserInterrupted`，再取消协议 turn；`StartSession` 返回后、`Send` 前再次读取该标记。
因此 interrupt 无论发生在 runtime 发布前、session 启动中还是发送前都不会被初始化覆盖，只有显式
reprocess 可以清除标记。任何 Proxy runtime 创建、resume、reset 或 rotate 前，还会检查 bridge state
目录和 Agent 实际 cwd 的 `memory/session-summary.md`；发现 bridge 旧格式 metadata 时，先清除持久
session，再原子改写模型可读文件，不能让已摄取旧 ID 的 session 继续 resume。

## 背景与决策

cc-stand 当前由 `cc-stand server`（API + Web UI + 引擎）和 `cc-stand daemon`（轮询 + 引擎）
两个进程组成，各自持有完整内存态、整体覆写 `state.json`——last-writer-wins。
2026-06-12 发生过一次真实事故：旧 daemon 进程用认领前的内存状态覆盖了
新 server 刚完成的 126 条 inbox 迁移。

未来形态是 daemon 在本机、server 在远端的分离架构。讨论过两个方向：

- **方案 A（否决）**：server 持有编排状态（inbox/轮次/审批），daemon 是无状态执行器。
  否决理由：本产品的执行能力（DWS 登录态、Claude Code、工程目录）天然在本机，
  daemon 离线时 server 端"可看可审"的价值是幻觉——没有新轮次产生、审批排队
  到开盖才能发送、对话内容本身在钉钉手机端就能看。三角色存储（归档/命令队列/
  活跃态副本）的复杂度买不回对应收益。

- **方案 B（采纳）**：重 daemon——单进程持有全部状态与能力；远端 server 无状态，
  仅作带鉴权的反向隧道头。本机模式与分离模式同构，只差 daemon 连接的地址。

## 核心模型：统一事件流

**不论他方还是我方发出的消息，都是事件。** 每个订阅一条 append-only 事件日志：

```
event := {
  seq:        单调递增序号（订阅内唯一）
  at:         时间戳
  type:       message_received | message_sent | agent_event |
              round_started | round_closed | user_command | ...
  payload:    类型相关数据
}
```

关键点：

1. **`message_sent` 是一等事件**。daemon 发出回复时立即追加事件并记录钉钉返回的
   message_id；后续轮询再见到同 id 的消息时按身份关联，不再"重新发现"。
   当前前端的回显去重（内容+10分钟时间窗启发式，见 timeline.tsx）是这个缺陷的
   补丁，事件模型落地后整体删除。
2. **append-only 取代整文件覆写**。`state.json` 的"全量覆写"操作从根上消失，
   双写覆盖类事故在数据模型层面不可能发生。
3. **daemon 是自己订阅的唯一事件生产者**。远端归档（如将来需要）只是把日志
   分段上推，消费端换位置，写模型不变——方案可逆。

## 四个必答题（讨论中确认的软肋及对策）

### 1. "无状态 server" 是近似说法——半死检测

反向隧道头必须维护"daemon 是否活着"的状态机，难点不是断连而是**半死**：
进程在、端口通、内存态是错的（2026-06-12 的旧 daemon 就是这样）。
对策：健康信号不能只看连接，必须带数据新鲜度——daemon 心跳携带
`last_poll_at`、`last_event_seq`，隧道头比对序号推进判断"连着且对着"。

### 2. 唯一进程 wedged 时的可观察性

单进程后，UI 由可能正卡在 15 分钟 agent turn 里的进程服务，故障时变黑盒。
对策：
- `/healthz` 轻量旁路：不经过 Store 锁，只读原子值（last_poll_at、
  in-flight turns 数、goroutine 数），agent turn 卡死也能响应；
- `/healthz` 是规范健康检查入口，`/api/health` 是返回相同 JSON 结构与
  `Content-Type` 的兼容别名；未注册的 `/api/*` 请求必须返回 JSON 404，
  不得落入 Web 控制台的 SPA fallback；
- DWS 运行状态由 backend 独占维护：`dwsStatus(ctx, cfg)` 及其配置的
  `dws_bin`/profile adapter 是唯一状态来源。Web、desktop 和健康路由不得
  复制认证状态、绕过 adapter 执行命令，或暴露 auth stdout、token 与进程环境；
- DWS 行为授权沿用同一状态来源。`/api/dws/status` 只返回 active profile 聚合摘要；scope、产品、
  风险和授权类型只在 `/api/dws/authorization` 按需读取。任何健康检查都不得带 `--yes`，授权
  POST 必须校验用户确认和最新 `plan_id`。完整状态与 DWS 上游兼容边界见
  [DWS 统一行为授权中心](./dws-authorization-center.md)；
- 结构化日志落盘（data_dir/logs/），进程外可查。

### 3. 升级即停机——优雅接管

每次升级都要重启唯一进程，在途 agent turn 全断。
对策：Claude Code 的 `--resume <session_id>` 已提供上下文续命
（store 持久化 session id + prompt hash）；需要补的是显式接管流程：
新进程启动 → 取得排他锁失败 → 向旧进程发关停信号 → 旧进程结束在途轮次
（或标记 interrupted 待重入）→ 释放锁 → 新进程接管。
当前先做到"fail-fast + 手动重启不丢轮次（重入机制已有）"。

### 4. 灾难持久性——唯一真实的结果差异

笔记本盘损坏时，agent 轨迹/审计/记忆文件全失（对话内容本身在钉钉服务器，
不受影响）。这与在线与否无关，是 stateless server 方案唯一真实的代价。
对策（廉价、本地、不引入远端状态）：
- data_dir 必须在持久位置（**不得在 /tmp**，macOS 重启即清空）；
- daemon 内置定期快照：事件日志分段 + 定期 tar 到备份目录，保留 N 份。

## 单写者强制（本次落地）

事件日志改造前，先用排他锁堵住双写：

- Store 启动时对 `<data_dir>/.lock` 取非阻塞排他文件锁，Unix 使用
  `flock(LOCK_EX|LOCK_NB)`，Windows 使用 `LockFileEx`，锁文件写入 pid；
- 取锁失败 → 启动失败，错误信息带占有者 pid——任何第二个写进程
  （旧 server、手动 `cc-stand daemon`、`cc-stand poll-once`）fail-fast；
- 进程退出（含 crash）由 OS 自动释放文件锁，无脏锁问题；
- `cc-stand daemon` 子命令保留（headless 场景），但与 server 互斥——
  标准部署是单个 `cc-stand server` 进程（轮询已 in-process，由
  /api/daemon/start|stop 控制 goroutine）。

配套修复：

- `dingconfig.Save("")` 此前静默 fallback 到 DefaultPath()（生产配置路径），
  是 2026-06-12 测试覆盖生产配置事故的根源——改为直接报错；
- `DefaultDataDir()` 从 `/tmp/cc-stand` 改为 `~/.cc-stand`（已有显式配置不受影响，
  但启动时若 data_dir 位于 /tmp 下打印强警告）。
- `PollOnce` 将处理 `poll_cursor`、本地最大时间 `sync_cursor`、profile 发现 checkpoint 和
  持久化的会话连续覆盖 `conversation_scan_cursor` 分离；只有分页 direct/history 的单写者能
  推进覆盖边界，避免较新发现消息把中间缺口误判成已完成。
  详见 [PollOnce Cursor 设计](./poll-cursor-design.md)。
- daemon 的轮询间隔从“固定 ticker”改为“本轮完成后再等待”。慢轮次不会消费已经到期的
  ticker 并立即追赶下一轮，避免 DWS 限流时形成无空档重试。
- PollOnce 登记后异步执行的自动 AddEmoji 归当前 daemon lifecycle 所有，而不是 detached
  background goroutine。任务在启动 goroutine 前登记 lifecycle owner；`/api/daemon/stop` 取消根
  context 后会取消并 join 这些任务；停止窗口内无法登记的 reaction add 保留为 worker deferred
  owner，由下一 lifecycle 接管。daemon 状态、schedule 和 pid 文件的启动/退出清理共用同一锁域，
  并由 generation 隔离；旧 lifecycle 的延迟退出不能清理随后 restart 创建的新 lifecycle，restart
  会恢复仍在 worker pending 的 round。
- 进程内 daemon 和 `/api/poll-once` 共用同一个 `PollOnce` single-flight 门
  （`pollCycleMu`）；手工测试不会和后台轮询并发修改 profile 退避、collector 指纹
  或订阅游标。`pollMu` 自 2026-08-08 起只作为短时配置 authority RWMutex：
  轮询周期只在取得/提交配置快照或窄增量时短暂持有它，任何 DWS、附件、消息
  读取不得持有；Server 的运行时配置写入因此不再等待整个轮询周期。轮询学习到
  的 conversation ID、旧 profile 自愈和默认自动订阅只提交窄增量，先持久化成功
  再发布内存和 broadcast，失败回滚且 cursor 不误推进；副作用前按 live 订阅重新
  授权。详见 [PollOnce Cursor 设计](./poll-cursor-design.md)。
- `POST /api/subscriptions/:id/fork` 与 CLI/Web/全局助手，以及未知群内当前账号发送的严格
  `/cc-stand fork`、`/cc-stand 分身`、`/cc-stand create` 命令，共用这把 single-flight 门；
  配置本身通过窄增量提交落库（写锁内 live 复查目标、先持久化后发布）。目标校验、state dir
  原子准备、配置保存和运行态切换仍在同一周期锁域完成；配置保存
  失败会回滚新目录。若进程在目录 rename 后、配置保存前退出，下次创建会把没有配置记录的同 ID
  目录视为孤儿并重建。释放写租约后才发送机器回执并启动首次 Proxy round，避免 Proxy internal
  API 回调被 `PollOnce` 自己阻塞。
- Server 的 HTTP 路径直接访问唯一进程内的 Store 内存态，不在每个请求前从
  `state.db` reload。排他目录锁已禁止其他进程写入，因此内存态是最新权威状态；
  reload 反而会让大型状态的反序列化长时间占用 Store 全局锁，阻塞 Web 硬刷新。

## DWS 登录身份缓存

DWS 登录身份是本机 daemon 的运行时身份，不是每条消息的实时依赖。`cc-stand`
启动时通过 DWS 自检当前登录用户，并将 `nick/name/userId/openId` 写入
`state.db` 的 `self_info`。后续触发范围、`{me}` 展开和自消息识别优先使用这份
缓存；只有启动自检、`/api/self` 懒加载或 `/api/dws/status` 显式诊断成功时才刷新。

刷新时不得用空字段覆盖同一账号已有字段，尤其是 `openId`。DWS 的 `get-self`
和人员搜索补全偶尔会缺字段或超时，如果把成功缓存的 `openId` 清空，单聊消息中
只有 `sender_open_id` 而没有 `sender_user_id` 时，触发层会失去可比较身份并误跳过
他人消息。若 DWS 登录账号发生变化，以新的 `userId` 为准重建缓存。

primary 身份缓存和 secondary profile 身份表分别使用读写锁保护。设备登录后的异步 profile
刷新可以与轮询并行，但不得让 `SetSelfInfo`、`{me}` 展开和 `IsSelf` 判定产生数据竞争；
secondary 身份持久化在 `profile_self_info`，刷新保留仍活跃组织的有效缓存，退出组织后从活跃表移除。
身份先持久化再发布内存，失败不消耗人工保存额度。写操作单独串行化，不持有身份读锁等待
Store I/O；触发读取可继续使用旧缓存。刷新提交时再合并当前缓存，避免覆盖并发人工保存。单组织显式 primary selector 也归一到空 tag，
避免已有公共账号身份在 ingest 路径失配；单聊联系人解析复用同一逐组织缓存。

扫描到触发之间保留 `FetchHistoryPages` 已确定的消息 tag，不能用订阅的显式 selector
覆盖主组织空 tag。身份读取对已发现的主组织 corpId/无歧义别名也使用 `self_info`，不在
该读取中调用 DWS；没有组织绑定证据时不回落。手填、自动补全、重启加载及触发由此读写
同一身份，扫描调度和退避共用同一归一键，详见 [身份补全设计](dws-self-identity-fallback.md)。

DWS 健康状态同时要求版本满足最低能力基线；统一行为授权将最低版本提升到 1.0.55。版本过低时不得继续调用新版本才有的 profile
命令，也不得把 `unknown command` 归因为登录失效。后台修复入口先升级官方实二进制，保留
`~/.local/bin/dws` wrapper 与 server/launchd 已继承的认证环境；随后刷新 cache/profile、按原状态
重启 in-process daemon，并以 profile、人员搜索和未读消息拉取成功作为恢复完成条件。升级流程
不读取、复制或迁移 DWS token。官方实二进制先安装到同目录 staging 文件，版本校验通过后再
原子替换 `dws-official`；安装或校验失败时直接清理 staging，旧版本保持不变。

健康状态查询只在 `get-self` 明确绑定到稳定 primary profile 时调用 `SetSelfInfo`。profile
list 不可用时取得的 current 身份仅供状态展示，不能污染 primary 缓存。轮询发现尚无身份的
新 secondary profile 时按 profile 单独惰性刷新，失败独立退避；已验证的真实提及可按下述规则触发。

公共账号 get-self 不可用时，可从未读双向单聊的唯一共同参与者补全 OpenID；证据不足提供
人工入口。`PUBLIC-ACCOUNT` 是占位值，不证明本人。身份缺失时，DWS 已验证的 `@我` 仍可
按 `others` 和原发送策略触发；普通文本不获得豁免。诊断分开显示组织数和可用身份数。
具体证据规则、预算和失败边界见 [身份补全设计](dws-self-identity-fallback.md)。

## Agent Session 身份元数据

`state.db` 中的 `sessions` 只记录 runtime key 到 session ID 的映射，例如
`subscription:{id}:proxy` 或 `execution:{workdir}`。不同 agent 的 session ID
不可互相恢复：Claude Code 的 session 必须用 `claude --resume`，Codex 的 session
必须用 `codex exec resume`。

因此 session 写入时同时维护：

- `prompt_hashes`：记录创建 session 时的兼容 system prompt hash。hash 不匹配时不复用旧 session。
  正常 user/group 订阅的 approval/auto/always 共用统一 Turn 协议，动态策略值不进入兼容 hash；
  只有模型可见工具协议、prompt/rules 或其他 session-bound 配置变化才拒绝复用。
- `session_agents`：记录创建 session 时实际使用的 agent type。Web 控制台生成恢复命令时以它为准，
  不能用当前配置里的 agent type 猜测。
- `session_config_hashes`：记录创建 session 时完整的 session-bound 配置指纹。指纹覆盖 agent type、
  model/options、实际 cwd、system prompt 和 rules；恢复时必须与当前有效配置完全一致。

`session_agents` 是后加字段。旧 state 缺少该字段时视为 legacy session，并按
`claudecode` 展示恢复命令；新建或下一次 agent 事件写入后会保存明确的 agent type。
这样用户把配置从 `claudecode` 切到 `codex` 时，旧 Claude session 不会被误显示成
Codex resume 命令。

`session_config_hashes` 与 session ID、prompt hash、agent type 在同一次 Store mutation 中写入。

运行时元数据迁移也以整组记录为单位：session ID、agent、prompt hash 和 config fingerprint
必须同源；真实 `subscription:<id>:proxy|execution` key 与 legacy key 都按完整记录迁移。目标
冲突会清除两侧并在下一安全边界 fresh start，避免拼接出无法证明兼容的会话。指纹拒绝会持久化
清理，写盘失败则回滚内存，保证重启不会反复尝试陈旧元数据。
进程重启、配置更新时没有 live runtime，或 adapter 尚未产生新事件，都不能绕过这道 fence。
当前配置指纹不匹配时，bridge 清除该 key 的整组 session metadata 并启动新 session；旧 state
缺少该字段时也保守地一次性轮换，不猜测旧 model、permission/backend 或 cwd 是否兼容。持久化
失败会回滚内存态，不能留下“新 ID + 旧指纹”的混合记录。
对 Proxy，清理旧 session metadata 前还会把旧 session ID、agent type 和切换原因原子写入
`memory/session-handoff.md`；fresh session 只把它当历史恢复线索。人工 reset、无法 resume 的
stored session 和 context-pressure rotate 服从同一交接不变量，写盘失败则本轮显式失败。

配置保存不能调用全局 `ResetRuntimes`。活动 Proxy 可能正通过 `cc-stand subs edit`
修改自己的订阅；全局 reset 会取消这次 turn，也会中断其他订阅和 Execution。

每个 runtime 也保存同一有效配置指纹。正常 user/group 的 approval/auto/always 共用统一
subscription Turn Context 工具协议，`send_policy` 只由 bridge 动态读取并裁决审批或直发，不参与
配置指纹，也不因策略变化轮换 session。只有模型可见工具协议或其他 session-bound 配置实际变化时，
下一次获取同一 runtime key 才因指纹不匹配进入替换路径：先等待当前 turn/run 释放该 key，不发送 interrupt，
再清除持久化 session metadata、关闭旧 `AgentSession` 和 adapter，最后按新配置创建 runtime。
因此当前 turn 使用开始时的 session-bound 配置完成；新配置从下一 turn 生效。其他 runtime key
不参与等待或替换。

`send_policy` 在配置落盘后立即成为 bridge 的裁决依据。每个后续 user turn（包括工具失败后的
内部恢复 turn）都带当前策略快照。plan commit 与每个外部 action 的
`pending -> sending` claim 都在配置读锁内重读当前订阅；配置 PUT 返回后尚未 claim 的动作必须按
新策略重新过审批门。claim 成功后，dispatch 使用同一份订阅快照，避免一次外部动作中途混用配置。
Agent 在同一 turn 内保存策略后调用 reply/act 时，bridge 已按新值裁决；模型仍使用同一套隐式
Turn Context 命令，普通 user/group reply 保持 anchorless，runtime/session 不因策略切换重建。

daemon 创建 Proxy/Execution Agent 时必须把服务实际加载的配置文件绝对路径作为
`CC_STAND_CONFIG` 注入子进程，并覆盖 Agent `options.env` 中的同名值。这样 Agent 调用
`cc-stand reply`、`ignore` 或 `execute` 时始终回到当前 daemon；不能因自定义 `--config`、
Agent 工作目录或默认端口不同而连接到另一个实例。该路径只用于本机进程环境，不写入配置文件
或日志。

订阅 ID 是消息、cursor、memory 和 agent session 的联合状态边界。配置更新不得让同一 ID
跨 platform/profile/source type/target 原地换绑；换组织或会话必须创建新订阅，防止旧状态
泄露到新的消息源。单聊运行时学习 `conversation_id` 不属于换绑，仍允许原地补全。

本机 Proxy 在 PID 可见后将 PID 与精确创建身份原子写入订阅的 `.proxy.pid`；回收时要求
身份完全匹配，不能用“比 server 年轻”代替所有权证明。旧整数记录中的活进程保留并告警，
已死进程的记录可删除。正常 Close 成功后删除匹配记录，失败则保留。

启动绑定权限的 Proxy 在真正 Done、结果及恢复 ID 保存后立即关闭 transport；Execution
沿用可复用会话的空闲策略。清理失败不重放已完成业务，当前 runtime 拒绝下一轮投递。
macOS/Linux 的 Codex App Server 与共享 ACP 使用独立 guardian、parent-only 存活管道及
持久化 owner/child 创建身份记录，覆盖 server SIGKILL 与可证明归属的跨重启回收；
其他存活 owner 不回收。不按名称扫描杀进程，不回收外部 Gateway。
详见 [Agent 进程所有权设计](agent-process-ownership-design.md)。

订阅级 `proxy.work_dir` 变更也是 proxy session 边界。配置落盘后，活动 turn 继续使用旧 cwd；
runtime 被标记为下一边界丢弃。下一 turn 获取 runtime 时清掉
`subscription:{id}:proxy` 的 session id、prompt hash 和 agent type metadata，再在新 cwd
创建 session。没有 live runtime 时可立即清 metadata。新 cwd 也参与 prompt hash，清理写盘
失败时仍拒绝 resume 旧 session。Proxy cwd、state dir 和记忆 snapshot 的详细规则见
`docs/proxy-workspace-design.md`。

## Turn/Round 故障隔离

单轮故障不得杀死 server 进程，这是 issue #696084 崩溃循环的根治约束，分三层：

- **turn 事件循环会话快照**：`runAgentTurnOnce` 在 Send 成功后把 `rt.session` 快照到局部
  变量，整个事件循环（Events 通道、CurrentSessionID、RespondPermission）只读快照。
  teardown 路径（runtime 重置、proxy session 重置、context 轮换、idle 看门狗）并发把
  `rt.session` 置 nil 时不再影响进行中的 turn；循环内任何对 `rt.session` 字段的新增读取
  都违反该不变量。
- **round worker recover 护垫**：claimed-round goroutine 带 recover。panic 时结构化记录
  （订阅 id、round id、panic 值、堆栈）写入 `slog` 并追加到
  `<data_dir>/logs/round-panics.jsonl`，该 round 标记 `failed`，round claim 由 goroutine
  级 defer 释放（`runClaimedRound` 自身不再释放 claim，`ProcessRound` 直接调用路径在调用方
  释放），进程不退。
- **pidfile 归属校验**：见上一节。panic 路径不再执行 `forgetProxyProcess` 属于已知泄漏面，
  由下一次创建新 session 前的带校验 cleanup 收敛。
- **恢复路径本身不得升级故障**（2026-08-18 补，实测触发）：`recoverRoundPanic` 会写 store 把轮次
  标记 `failed`。当 panic 的**起因**就是 store 已关闭时，这次写入撞上同一个 nil backend 并二次
  panic，recover 变成 repanic，**上面那层护垫反而把进程打死了**——本节约束的字面反例。现在恢复
  路径自带内层 recover，只结构化记录「恢复自身 panic + 原始 panic」，不再向上抛；nil backend 的
  根因另在持久化层修掉（`ErrStoreClosed`，见 `docs/sqlite-persistence-design.md`）。发现于
  2026-08-18 的 L3-draft 实跑（`docs/agent-interaction-verification.md`）：**关停与在飞轮次竞争
  是生产可达路径**，不只是测试现象。

失败模式与取舍：recover 只护住 claimed-round goroutine；引导/控制台直接派发轮次的
`go ProcessRound` 辅助 goroutine 仍无护垫，属遗留风险。归属校验在进程启动时间无法查明时
选择不杀，宁可留下一个旧 proxy 也不误杀无关进程组。

## Inbox 关注口径

`pending_reply` 表示 proxy agent 直接对订阅者说话，例如提问、澄清或汇报状态。
`queued` / `processing` 表示系统正在运行，或 user/group continuation 已发送、正在有意等待下一次 trigger。
它们都不是等待用户清理的开放待办：

- 不计入“全部/待处理”计数，也不计入订阅列表 badge；
- Web 前端的 `isOpenItem`、状态筛选“全部”、时间线命中导航都必须排除它们；
- `DismissAll` / “全部忽略”不会改变它们的状态；
- `pending_reply` 的单条 `Ignore` 也不能把它改成 `ignored` / “无需回复”；
- `pending_reply` 用户可以编辑后发送，也可以继续引导该轮次；运行中轮次应通过中断/完成路径收敛。

这条口径有**两份实现**：Go 侧 `bridge.InboxStatus.IsOpen()`（紧邻状态常量，供
`cc-stand inbox list -open`）与 TS 侧 `web/src/lib/labels.ts` 的 `isOpenItem`（供 badge、
sidebar 计数、时间线命中导航）。P9 就是这两份在 `pending_reply` 上分叉。两个守卫按不同
作用域钉住它们：`bridge/types_open_status_test.go` 从 `types.go` 源码扫出全部状态声明，
强制每个都在 Go 的 `openClass()` 里显式分类；`web/scripts/inbox-status-parity.test.mjs`
再从 `openClass()` 与 `isOpenItem` 各自**派生**开放集合（不重述清单）并断言两者相等，
因此只改一侧会让 `npm test` 失败。未知状态在两侧都落到「不算待办」——保守方向，
避免用本构建看不懂的状态造出无法处理的待办行。

`pending_reply` 必须包含非空 Agent 最终文本。proxy turn 仅以 `Done=true` 结束、没有最终文本且没有
reply、act、ignore、execute 或其他更高优先级状态动作时进入 `failed`，不生成空 `ReplyDraft`；用户
通过既有显式重跑入口决定是否重新执行，bridge 不自动重试。

失败的 `EventToolResult` 是 Agent 已观察到的工具结果，不是 turn 终态。OpenCode 等 adapter 必须
保留 `EventToolUse -> EventToolResult(failed)`，不能把权限拒绝合成为最终 `EventText`。bridge 继续读取同一
turn 的后续事件；若 adapter 随后直接 `Done=true` 且没有动作或文本，bridge 在同一 session
追加一次有界恢复提示。恢复短暂持有刚完成 turn 的 runtime/session 身份，即使 model/options/cwd
已经被并发 PUT 修改，也先在该 session 看见原失败结果并完成一次续轮；新 session-bound 配置在
恢复收敛后的下一个安全边界生效。恢复提示携带当前 `send_policy` 裁决语义；所有正常 Proxy 使用
同一 Turn Context 工具协议，因此策略或其他运行时配置变更不会产生旧 `command_mode` 分叉。
bridge 仍在 plan/action claim 按最新策略 gate。恢复产生的 reply、ignore、execute、Action Plan/Turn 决策或文本
覆盖先前工具失败。恢复再次以失败 ToolResult 空结束时，Round 进入 `failed`，事件里的失败审计保留，
并把该原始工具错误写入 Round error；只有用户显式重跑才会再次执行。

stale CAS 对应的 provider ToolResult 是例外：精确 Turn fence 将它归类为
`control=turn_superseded`，其 `error` 为空、`tool_status=superseded`，不进入上述工具失败恢复、前端
普通失败展示或失败统计。它与独立 `superseded_control_reentry_count` 原子持久化后才取消旧 Turn；
初次尝试后的第 4 次连续 stale 形成 Round error。合法输入重入和 provider 异常各自使用原有语义，
不读写该计数。

session/process 退出、channel 关闭、超时、cancel、`EventError`、不可恢复的 Start/Send/resume
错误和 provider 错误文本仍走失败路径。tool result 的失败信号包括 `ToolSuccess=false`、非零
退出码、失败状态或事件 `Error`；这些信号只归一化到事件记录。无可投递输入也不进入工具恢复。
已有 reply、ignore、execute、reaction、Action Plan/Turn 决策和 execution result 的状态优先。

批量忽略只处理真正等待用户清理的开放状态：`draft`、`failed`。
`sent`、`ignored`、`superseded`、`pending_reply`、`queued` 和 `processing` 都保持原状态。

`sent` 和 `ignored` 是用户终局动作。后台 execution callback 到达时必须尊重这两个
状态：只更新 execution session/run 的内部完成信息，不再创建 durable result round。
但“已发送确认回复且同一 Round 仍有 active execution”不是终局：ActionPlan attempt 和 `SentAt`
记录回复事实，item 保持 `processing`；execution 完成后 origin 转为 `superseded` 并创建 durable
result round。这样计划提交仍是消息 episode 的关闭点，后台结果作为下一 Round 的新内部证据进入。
`superseded` 只是“由后续 round 接管”的系统状态，不拦截同一原始轮次的其他 execution
结果。接管 external execution result 必须在 store 里原子完成：确认未被 `sent`/`ignored`
截断、收敛 origin 状态并写入确定 ID 的 durable result round；提交成功后再激活 Proxy。
启动恢复会重新激活仍为 queued 的 durable result round，不依赖 worker 内存 pending
队列。legacy in-process execution 仍沿用 worker pending queue；终局动作后的 execution
streaming events 也不再写入 item events。

`sent` 也包括没有文字回复的 reaction-only 收尾。普通/文字表情在 DWS 成功后先持久化
`reaction_sent_at`，保持 `processing` 让同 turn 的 reply/act/execute/ignore 优先；turn 正常
结束且没有更高优先级动作或模型错误时才复制为 `SentAt` 并进入 `sent`。启动恢复遇到
`processing/queued + reaction_sent_at` 时，先恢复更晚的 execution/draft；已提交的 `ReplyDraft`
优先于活跃 `AsyncExec`，活跃 execution 又优先于 item 上保留的历史 execution result。只有不存在这些状态时
才按已发生的外部副作用恢复为 `sent`，不重放表情。reaction-only 状态持久化失败不计作恢复成功。

user/group `auto/always` 的 `reply --continue` 是另一种有意保留的 `processing` 状态：当前 Action Plan
为 `ContinueTurn=true`、包含 reply 且 attempts 全部 `sent` 时，重启恢复必须继续保持 processing，
不能套用普通“进程已不存在所以 failed”的规则，也不能把 reply 重放。此时没有活跃 Agent goroutine；
只有下一条满足 trigger 的消息、人工引导或显式终态命令才重新启动/关闭该 Round。其 revision、历史
plans 和 attempts 仍以 daemon Store 为唯一权威。

execution result 被注入为新 round 后，状态动作仍必须由 proxy 通过 Bash 调
`cc-stand reply`、后续 `cc-stand execute --detach` 或 `cc-stand ignore` 完成。result
只是内部证据，不是新的用户指令；其中的建议不能扩大原始诉求，也不能被改写成没有实际
execution 支撑的“我部署一下”等对外承诺。后续 execute 只能处理原始诉求中已授权但尚未
完成的独立步骤，或订阅规则已授权的后续动作，不能重复刚完成或仍在运行的同一任务。短
`NO_REPLY` / “无需回复”只是文本，
不能被后端兜底解释成 `ignored`；如果 proxy 只输出这类文本，应标记为
`pending_reply`（对你说）。执行结果、exec id 和事件记录仍保留在该 item 上用于回看。
只有长篇结论才兜底转 `draft`，避免把有价值的执行结论静默吞掉。

每次 proxy turn 开始前，engine 会清零该 item 的 `AsyncExec`；本轮调用
`BeginExternalExecute` 后再把它设为 `true`。因此 turn 结束时仍处于 `processing` 且
`AsyncExec=true`，表示本轮新发起的 execution 还在运行。此前已投递的 `ExecResults` 或
兼容字段 `ExecutionResult` 不能被当成本次执行已经完成；兼容字段投递给 proxy 时必须同步
设置 `DeliveredExecutionResult`，只让本轮中新到达的结果触发重入。`auto` / `always` 下的
已发送回执不能把当前 item 状态降成 `draft`；完成回调必须先把当前 item 转为
`superseded`，再把结果注入下一 round。`approval` 下尚未发送的 `ReplyDraft` 继续保留
待审批状态；完成回调只清除 `AsyncExec`，不 supersede 这份草稿，执行结果仍进入下一 round。

## Reply 草稿归属

一个 `InboxItem` 在审批模式下最多持有一份对外 `ReplyDraft`。proxy agent 对同一
item 多次调用 `reply` 或 `quoted-reply` 时，后一次调用会以空行分隔追加到原草稿并
更新 `updated_at`，返回 `draft_updated`；不会创建 `{itemID}-dN` 子 item。这样分段
回复内容不会丢失，时间线、审批按钮和发送策略也始终只围绕原 item 运转，避免同一轮消息
出现多个彼此独立的待审批卡片。

若需要对同一订阅发起新的对外回复，应由新消息、新用户引导或 proactive flow 创建新的
item，而不是在旧 item 下挂子草稿。`pending_reply` 仍然是面向订阅者的交互状态，
不参与这条对外回复草稿规则。

## 迁移路径

| 阶段 | 内容 | 状态 |
|------|------|------|
| 1 | 排他锁 + Save("") 报错 + data_dir 出 /tmp + /healthz | 本次 |
| 1.5 | 持久化层从 `state.json` 全量覆写迁移到 SQLite 按行写入（`state.db`）；单次状态变更不再随历史总量线性放大。见 `docs/sqlite-persistence-design.md` | 已交付 |
| 2 | messages/*.json + inbox 合并为分段事件日志；message_sent 一等事件；删除前端回显去重启发式 | 待做 |
| 3 | 远端隧道头（daemon 出站长连，server 路由 UI 请求；心跳带 seq 新鲜度） | 分离架构启动时 |
| 4 | 优雅接管（锁竞争 → 信号 → 在途轮次移交） | 按需 |

## 订阅 ID 启动迁移事务

当前订阅 ID 迁移把 config、当前 schema 的 State、messages 文件、subscription workdir，以及
`Sessions`/`SessionAgents`/`PromptHashes`/`SessionConfigHashes` 四张 session map
视为一个启动事务。MR2 前曾通过
quarantine 隔离旧回复计划依赖；该兼容分支已删除，旧 Response Plan 状态和配置不再解码、迁移或
参与订阅迁移：

- 迁移只处理当前 schema 的 inbox item 和资源，不产生 legacy quarantine 统计或降级路径；
- session key 只迁移精确 `subscription:<id>:` 前缀，相似前缀保持不变；
- 订阅 ID 与 execution key 迁移必须在单次 Store mutation 中完成；Store 返回迁移统计与 error，
  调用方遇错必须保留该订阅旧配置 ID，不得只记录计数而吞掉 `saveLocked` 错误；
- Store 在 clone 上校验，资源 rename 或 state save 任一步失败都反向 rollback；Server 另保存完整
  State/config 字节快照，direct pair 与 orphan adoption 失败时恢复原 subscription ID；
- config 使用同目录临时文件、fsync 和 atomic replace。即使 saver 部分覆盖后返回错误，也恢复原文件
  字节；rollback 本身失败会并入启动错误，重复启动继续 fail-closed。

target 冲突（目标 session key、messages 文件或 workdir 已被占据）不再让整次启动 fail-closed，
而是按订阅隔离降级：两条订阅派生出同一确定性 ID 时（典型是路由身份近似、仅 profile 不同的重复
订阅），后迁移的一条跳过迁移、保留旧 ID，其 inbox、session 和资源原地不动；Server 记录包含双方
订阅名、ID 和处置指引的 Warn 日志，其余订阅照常迁移。取舍：被跳过的订阅每次启动都会重复告警，
根治依赖下面的加载查重和用户删除重复订阅；非冲突类错误（state 持久化失败、资源 stat/rename
失败、orphan adoption 失败）仍全事务回滚并 fail-closed。

启动迁移前先对加载的 config 做路由身份查重：platform、profile、type、target、target_open_id、
conversation_id 完全相同的订阅必然轮询同一会话并派生同一确定性 ID，是 target 冲突的前置入口。
启用中的订阅按 config 顺序保留第一条，其后的重复项被置为 `enabled: false` 并尽力持久化，同时记录
包含双方订阅名的 Warn 日志；已禁用的订阅不参与查重，避免“首条手动禁用、第二条启用中”的配置被
整体停掉。被禁用的重复项也不参与 ID 迁移，不能获得与保留订阅相同的确定性 ID；重新启用后下次
启动再迁移。取舍：加载查重只禁用不删除，config 文件里的重复条目仍需用户手工清理。

`40fbccf4` 前的群订阅在运行时按确定证据补写 secondary `source.profile` 时是一个迁移例外：若其
ID 正是空 profile source 的确定性 ID，启动迁移必须保留该 ID，不搬动上述任何状态或资源。只有
profile 字段通过原子配置保存更新；普通随机旧 ID 和其他 source 仍走完整启动迁移事务。

legacy session summary 只归档不含原文的 hash/长度/版本 commitment；commitment 成功后才清洗
summary/session。tool-capable Proxy 的自定义 `proxy.work_dir` 不得等于、包含或位于
`${data_dir}/audit` 下；配置校验和 runtime 创建前各有一道 fence，因此不安全 cwd 的 adapter 在构造
前即被拒绝。默认 subscription workdir 是 audit 的兄弟目录，但安全边界来自归档不含模型秘密。

## 消息摄取进展隔离（2026-09-16）

详见 [消息摄取进展与并发隔离](./poll-progress-isolation-design.md)。历史查询独立只读池，
SQL 完成后释放 rows 再解码；Store 的可取消互斥门在释放前发布固定大小的驻留健康投影。
`/healthz` 不再调用阻塞式 ResidencyStats，也不等待 daemonMu；业务裁决仍读取权威状态。
`poll` 投影包含开始、结束、成功、当前阶段及各阶段累计毫秒数。

会话元数据写入与 reset/rotate 通过 per-key commit gate 排序；指针校验后持有该 gate 完成
Store 事务，Engine.mu 只用于注册表访问。新 runtime 的 agent 工厂与 context 文件写入也在
Engine.mu 外完成，仍由 lifecycle barrier 保证单实例。Close 与 late-event 栅栏保持原契约。
本次可取消的 Store、runtime 与周期门使用 channel，因此等待主要见于 block profile；
普通 sync.Mutex 争用通过 mutex profile 查看。诊断接口要求本机 owner token，并只在请求期间采样。
