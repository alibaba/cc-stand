# Pi Agent 接入方案

本方案设计 Pi Coding Agent 与 cc-stand 的接入架构，使订阅 Proxy 和 Execution 能够使用 Pi 的模型、工具与原生会话，同时沿用 cc-stand 的消息编排、审批和发送流程。

## 设计目标与选择

接入采用与 [Codex 接入](agent-adapter-integration.md)相同的分层方式：cc-stand 直接启动官方 CLI，通过双向结构化协议驱动会话；Pi 负责模型执行，bridge 负责业务决策。新增能力收敛到 Pi adapter，不增加第二套消息编排或认证体系。

按照 [ACP-first 规则](agent-adapter-integration.md#acp-first-接入规则)，生产传输优先选择能够满足会话、权限、终态和生命周期契约的稳定 ACP endpoint。Pi 没有官方 ACP mode，官方跨进程接口为 RPC；第三方 wrapper 的兼容性与生命周期契约仍需核验。因此本方案选择原生 RPC，保持单一生产传输，初始化、恢复或投递失败均不切换协议重放任务。

接入范围包括会话新建与恢复、bridge 上下文、流式事件、图片与文件、精确轮次中断、有界回收和无工具 Dream。外部会话接管、同轮追加输入、会话分叉、强制输出格式、用量账本及 bridge 主动上下文轮换不纳入本次设计。

当官方提供稳定 ACP 接口，或第三方路径通过相同的身份、上下文、终态、中断与回收验证时，重新评估传输选择；会话发现和外部接管仍需独立满足身份与并发契约。

## 总体架构

下图为 Pi 接入的目标架构。消息平台适配器、bridge 和进程监管沿用现有模块，Pi adapter 负责连接业务会话与原生 RPC。

```mermaid
flowchart TB
    Platform["消息平台"]
    Provider["模型服务"]
    subgraph Stand["cc-stand"]
        Control["配置与控制台"]
        Bridge["bridge：任务、会话、审批与发送"]
        Adapter["Pi adapter：身份、轮次与 RPC"]
        Guardian["进程监管：所有权与回收"]
    end
    subgraph Native["本机 Pi 运行环境"]
        Pi["Pi CLI"]
        Tools["原生工具"]
        Store[("私有会话历史")]
    end
    Control -->|配置与控制请求| Bridge
    Platform -->|输入消息| Bridge
    Bridge -->|经策略裁决的外发| Platform
    Bridge -->|角色、上下文与本轮输入| Adapter
    Adapter -->|RPC 命令| Pi
    Pi -.->|异步执行事件| Adapter
    Adapter -->|启动与关闭请求| Guardian
    Guardian -->|监管受管进程| Pi
    Adapter -->|恢复身份核验| Store
    Pi -->|读写原生历史| Store
    Pi -->|工具执行| Tools
    Pi -->|模型请求| Provider
```

### 模块职责

| 模块 | 持有的状态与职责 | 边界 |
| --- | --- | --- |
| bridge | Proxy/Execution 角色、origin 链、运行租约、输入 revision、上下文、会话元数据、Action Plan、审批与发送 | 决定业务恢复和结果投递，不解析 Pi 私有协议。 |
| Pi adapter | 原生会话身份、RPC 请求关联、轮次状态、事件转换、附件暂存和关闭协调 | 依赖最小 Agent 契约，不依赖 bridge 或配置模块，不持有消息发送权。 |
| Pi CLI | 模型选择、正常认证与刷新、工具执行、原生历史、重试与上下文压缩 | 不接管 bridge 的业务状态或审批流程。 |
| 进程监管 | 创建身份、受管进程组、父进程存活关系、回收与 leak 登记 | 复用已有所有权机制，不凭 PID 单独判断或终止进程。 |
| 配置与控制台 | Agent 选择、运行选项、会话展示和终端续聊入口 | 前端调用后端契约，不推导恢复参数或复制业务状态机。 |

bridge 到 adapter 的调用使用现有 [Agent 接入契约](agent-adapter-integration.md)，adapter 到 Pi 使用原生 RPC。协议差异留在 adapter，审批、发送和恢复始终只有 bridge 一个 owner。

## 会话与上下文流程

### 会话身份与恢复

会话身份由原生 ID、canonical 工作目录和私有存储位置共同确定。存储根目录随 runtime data dir 解析，再按 canonical 工作目录分区；用户配置只能覆盖根目录，不能取消分区或身份核验。

```mermaid
sequenceDiagram
    participant Bridge as bridge
    participant Adapter as Pi adapter
    participant Store as 私有会话存储
    participant Pi as Pi CLI
    Bridge->>Adapter: 请求会话：工作目录、角色、历史 ID
    Adapter->>Adapter: 固定 canonical 目录与存储分区
    alt 新建会话
        Adapter->>Adapter: 生成预期原生 ID
    else 恢复会话
        Adapter->>Store: 有界定位历史文件并读取 header
        Store-->>Adapter: 候选文件与身份信息
        Adapter->>Adapter: 核验历史 ID 与 canonical 目录
    end
    alt 允许新建或恢复核验通过
        Adapter->>Pi: 启动 RPC，使用预期身份与私有存储
        Adapter->>Pi: 有界握手，查询原生会话身份
        Pi-->>Adapter: 原生 ID 与会话文件位置
        Adapter->>Adapter: 对照预期身份与存储边界
        alt 身份一致
            Adapter-->>Bridge: 返回可用会话
        else 启动失败或握手不符
            Adapter->>Pi: 有界关闭启动进程
            Adapter-->>Bridge: 写入 prompt 前返回启动或身份失败
        end
    else 恢复文件缺失或核验失败
        Adapter-->>Bridge: 写入 prompt 前返回恢复失败
    end
    Note over Bridge,Adapter: 是否重建会话由 bridge 决定
```

新建会话的历史文件可能延迟到第一轮落盘，因此握手核验预期 ID 和文件位置，不以文件尚未生成作为拒绝理由。恢复则必须先找到既有文件、检查 header 的 ID 与目录，再启动并核对返回身份；查找范围、候选数和读取预算均有界，文件与目录不接受 symlink。

恢复文件不存在、身份漂移或返回会话不符时，adapter 不自行生成替代 ID。bridge 继续按已有恢复规则清除失效关联、生成 handoff 并决定是否重建；切换 provider 不跨协议复用 Pi ID。

### 角色与进程策略

- **Execution**：在业务会话有效时复用原生进程，由 Pi 保存历史并自动压缩上下文。
- **Proxy**：启动时绑定本轮 bridge 环境，终态后释放进程；下一轮启动新进程，恢复同一原生会话。历史连续性由 transcript 承载，代价是每轮一次冷启动。
- **Dream**：使用独立临时工作目录和无历史会话，结果返回后释放全部临时资源。

更换进程不等于无状态，也不触发 bridge 每轮重灌 bootstrap。adapter 不主动轮换上下文，不重复实现 Pi 的模型重试和 compaction。

### 上下文与政策

bridge system prompt 通过私有文件作为追加上下文交给 Pi，保留 Pi 自身工具说明；文件在进程生命周期内保留，回收完成后删除。新建与恢复都必须加载实际传入的上下文，不能仅用原生 ID 相同证明连续性。

启动上下文与每轮业务上下文承担不同职责：前者描述稳定角色和工具契约，后者承载当前消息、revision、发送政策与运行环境。发送政策变化不依赖重建 Agent；StartBound 重启 transport 仍沿用原 Agent 的启动选项，不能视为实时刷新 system prompt。bridge 的当前 Turn Context 和发送裁决共同保证 live policy 生效。

## 轮次执行流程

同一 adapter 会话只允许一个正在准备或执行的 bridge turn。输出读取在投递前就绪，RPC 命令与响应按唯一请求 ID 关联，执行事件异步流入；响应和事件不要求按请求顺序到达。

图中的异常信号须由所选发布版本的修复机制或经验证的可靠观测提供，不能以静默时长或一次状态查询推断。

```mermaid
stateDiagram-v2
    state "空闲" as Idle
    state "准备本轮" as Preparing
    state "已开始写入，等待确认" as AwaitingAck
    state "执行中" as Running
    state "明确未投递" as NotDelivered
    state "本轮成功" as Succeeded
    state "已投递或投递不明的失败" as Failed
    state "本轮已中断" as Interrupted
    state "回收会话" as Closing
    [*] --> Idle
    Idle --> Preparing: 接收本轮输入
    Preparing --> NotDelivered: 写前失败，确认零字节
    Preparing --> AwaitingAck: 登记轮次并开始写入
    AwaitingAck --> NotDelivered: 明确 preflight 拒绝且无执行证据
    AwaitingAck --> Running: started 确认
    AwaitingAck --> Failed: handled、queued 或确认前断流
    Running --> Succeeded: settled 且最终完整成功
    Running --> Failed: 错误终态、可靠异常信号或断流
    Preparing --> Interrupted: 捕获的本轮中断
    AwaitingAck --> Interrupted: 捕获的本轮中断
    Running --> Interrupted: 捕获的本轮中断
    NotDelivered --> [*]
    Succeeded --> [*]
    Failed --> Closing
    Interrupted --> Closing
    Closing --> [*]
```

### 投递与重放边界

“未收到确认”不等于“输入未投递”。adapter 必须把投递分类与业务终态分开，避免恢复机制重复执行工具任务。

| 观测结果 | 投递分类与后续处理 |
| --- | --- |
| 写前校验或启动失败，能证明正文零字节写入 | 明确未投递，交给 bridge 按既有恢复规则处理。 |
| 原生 preflight 拒绝，且没有工具执行等矛盾证据 | 按拒绝契约处理；存在矛盾证据时转为投递不明。 |
| 确认 started | 已投递，后续错误只能作为本轮执行结果返回。 |
| 输入被 handler 消费或进入队列 | 已接受，但不符合本方案的直接单轮执行契约；发布错误终态，不等待该输入的正常 settled，不重放。 |
| 部分或完整写入后确认丢失、坏响应或断流 | 投递不明，发布错误终态并回收，不自动重放。 |

现有 bridge 会把普通投递调用错误归类为未投递，也可能识别事件中的“恢复缺失”特征。adapter 因此在已投递或投递不明时采用“投递调用成功返回，再发布错误事件”的契约；恢复缺失诊断只出现在写前身份校验，写后错误使用固定、脱敏的描述与白名单原因码，不透传可能触发恢复分类的 provider 原文。

输入作为消息正文投递，不进入命令、skill 或模板入口；首字符为 `/` 时仅在入口前补换行，正文内部保持原样。这不限制用户信任的全局 input handler 改写输入，需以合成 handler 验证实际入口行为。

### 事件与终态

文本和思考事件用于流式展示，工具开始与结束通过同一调用 ID 关联。消息结束快照校正该条回复；最终结果只取本轮最后的权威文本，不累计重试前片段，也不沿用上一轮内容。

`agent_end`、`turn_end` 和中间工具失败不代表业务完成，之后仍可能发生模型重试或上下文压缩。只有 `agent_settled` 才能裁决成功，且最终回复必须完整正常结束；中断标记优先于旧成功内容。错误、截断、缺失最终消息和未知终态均作为失败，每轮只发布一次权威终态。

**启动确认后必须有可靠的故障闭环。** Pi v1.5.0 存在启动确认后持久化异常可能不再通知 settled 的协议缺口。选定版本必须修复该路径，或提供能够区分异常结束与正常长工具、compaction 的可靠观测；不能用静默时长或一次状态查询推断失败。检测到故障后只返回已投递错误并回收，不能借人工取消把该故障算作通过。

普通业务轮次不设默认总时限，确认前可能包含认证、compaction 和启动 handler。启动、握手及控制请求有独立有界预算；本轮中断和关闭必须解除确认等待。

### 中断与资源回收

中断捕获本地轮次 epoch，执行时核对同一轮次，先清空队列再中止执行。控制命令的串行化只覆盖核对与写入，不覆盖等待响应；迟到回调不得影响后继轮次。

```mermaid
sequenceDiagram
    participant Bridge as bridge
    participant Adapter as Pi adapter
    participant Pi as Pi CLI
    participant Guardian as 进程监管
    Bridge->>Bridge: 取消本轮业务 context
    Bridge-)Adapter: 通知捕获的轮次中断
    alt 捕获轮次仍有效
        Adapter->>Adapter: 拒绝继续投递，解除确认与背压等待
        Adapter->>Pi: 清空待执行队列
        Adapter->>Pi: 中止本轮
        Note over Adapter,Pi: 不持有控制锁等待原生响应
        par 原生中断通知
            Pi-->>Adapter: 中断或结束事件
        and 并发关闭
            Bridge-)Adapter: 请求关闭原生会话
            Adapter->>Guardian: 有界回收受管进程
            Guardian-->>Adapter: 回收结果
        end
    else 捕获轮次已过期
        Adapter-->>Bridge: 不操作当前轮次
    end
```

准备与等待确认阶段同样可中断。中断后的会话不再接受输入，原生 abort、关闭和 reader 退出幂等且可并发，不以 abort 确认作为关闭前提。新增消息沿用 bridge 的 interrupt/re-enter；队列接受不保证模型在本轮看到输入，因此不提供同轮 steer。

背压遵守 [流式背压设计](agent-stream-backpressure-design.md)：展示数据有界合并，工具、错误与终态前刷新；完整消费合法大帧，限制展示而非丢弃控制字段。确认前缓冲超预算时保留投递分类并错误终止，不能阻塞 reader 使确认无法读取。最终回复或控制数据超预算显式失败，关闭解除背压等待，事件通道只有一个关闭 owner。

进程关闭遵循 [进程所有权设计](agent-process-ownership-design.md)和[有界回收设计](bounded-close-leak-registry.md)。

```mermaid
flowchart TB
    Closing["停止投递，解除请求与背压等待"]
    Dispose["关闭输入，继续读取输出"]
    Exited{"清理窗口内主进程已退出？"}
    Kill["核验所有权后强制回收进程组"]
    Group["清理并确认受管进程组，有界等待 reader"]
    Confirmed{"进程组与 reader 均已确认退出？"}
    Released["释放 prompt 文件及临时资源"]
    Leak["登记回收异常，保留已完成业务结果"]
    Closing --> Dispose
    Dispose --> Exited
    Exited -->|是| Group
    Exited -->|否| Kill
    Kill --> Group
    Group --> Confirmed
    Confirmed -->|是| Released
    Confirmed -->|否| Leak
```

主进程提前退出也必须清理其受管工具后代，不能以直接 child 退出证明整个进程组已回收。关闭先给 Pi 有界窗口完成 extension 和认证清理，再按所有权强制回收；不在输入 EOF 后重复发送可能打断 dispose 的退出信号。调用终止不等于确认回收，失败须登记安全身份元数据；成功业务结果不因清理失败变成需要重做的任务。

仅在 guardian 启动故障且旧进程已确认回收时，允许一次保持同等启动配置的直接启动兜底。取消、业务错误和回收不明不能触发兜底；直接模式失去独立父死亡清理保证，需要可观测。主动脱离进程组的工具不在 Unix 整组回收保证内，Windows 使用既有平台机制独立验证。

## 运行与安全边界

### 版本与认证

版本门槛覆盖协议结构、启动竞态、终态和历史写盘语义。结构性下限为 Pi 1.2.0，运行时兼容性随所选 CLI 检查；例如 Pi 1.5.0 要求 Node `>=22.19.0`。当前生产准入固定为 `1.5.0-cc-stand.1`：adapter 在首次 RPC 或终端 Resume 前执行有界 `pi --version` 检查，官方 `1.5.0` 不得进入会话启动。该构建必须包含确认后 Promise 拒绝始终返回失败响应的修复；版本号不是终态可靠性的替代证据，仍须验证前述确认后故障路径。

认证由 Pi 自己管理，adapter 继承正常 provider 环境，不建立 cc-stand 凭据副本，也不读取或复制认证文件。密钥不进入命令参数、prompt、恢复命令、诊断和回放记录。

OAuth 支持要求退出流程在刷新凭据落盘后再结束，并验证 Proxy 频繁关闭与轮换刷新交叠的边界。必须确认所选发布版本包含相应修复，不能把未发布改动当作既有能力；即便正常关闭已修复，也不承诺强制终止始终能够保存认证。

### 工具权限与项目资源

Pi 没有逐工具调用的审批接口，本方案仅提供 `bypassPermissions` 工具模式，接受现有 `auto` / `yolo` 映射；其他模式明确拒绝，不生成虚构权限请求。该模式不是 OS 沙箱或网络限制，更不授予消息发送权：Execution 的外发仍经过 bridge 的审批与发送策略。

Proxy 忽略 trust-gated 项目资源，Execution 保留用户的 Pi trust 选择。项目 trust 与上下文发现是不同边界；全局 extension、skill 和 AGENTS.md 可能仍然加载，全局 extension 属于用户信任的执行代码，可修改上下文和输入。

原生 reader 就绪后的交互对话统一取消，无需响应的状态通知正常消费，未知需响应方法显式失败。启动阶段若 extension 在 reader 就绪前等待人工对话，则以启动期限失败并回收，不能把运行期取消机制描述成能够解除启动阻塞。

### 附件与无工具 Dream

图片经过边界校验后作为原生图片输入；文件使用安全名称暂存到工作区，全部写入成功后才构造文件引用并投递正文。任一暂存失败都保持零 prompt，不跳过失败文件继续执行；图片不被模型支持时显式失败。错误仅保留固定原因与安全计数，不记录 base64、正文、私有路径、原始 RPC 帧或工具参数。

Dream 与普通会话分离：使用私有临时目录，禁用工具、extension、skill、模板、上下文文件发现及 session 落盘。基础 system prompt 和追加 prompt 都明确指定受控文件，追加内容为空也使用显式空文件，避免全局 SYSTEM.md / APPEND_SYSTEM.md 被自动发现；正常 provider 和认证设置仍然继承。

Pi 1.5.0 在 `--no-session` 与 `--session-id` 或 `--model` 同用时可能让 RPC 启动持续等待，因此 Dream 不指定原生 ID，也不在启动参数中选择模型；握手后采用原生返回的临时 ID 并拒绝路径字符，再通过 `set_model` 选择配置的模型并核验返回身份。普通持久会话仍固定请求 ID 并核验握手身份。握手预算为 45 秒：真实探针观察到 provider / extension 初始化可让 RPC 握手约 30 秒才成功，原生 CLI 内部 15 秒的运行时初始化上限不代表整个 RPC 握手耗时，预算还需覆盖本地调度余量。

无工具注册是主隔离手段，若仍收到工具执行事件则判契约失败并回收。Dream 返回结果后有界释放进程与临时目录，输出格式由调用方校验。

## 配置与控制面

配置沿用现有 Agent 体系，不增加顶层 provider 配置。配置模块解析默认值并检查组合有效性，Pi adapter 在最终工作目录确定后固化会话分区与启动配置。

| 配置维度 | 设计约定 |
| --- | --- |
| Agent 选择 | 使用 `pi` 类型，展示名为 Pi；Proxy 与 Execution 使用相同 adapter，通过角色与生命周期策略区分。 |
| 模型与思考等级 | 交给 Pi 原生选择，adapter 仅传递显式配置。 |
| CLI 与运行环境 | 可指定 CLI 路径，继承正常私有环境；不通过 shell 拼接启动命令。 |
| 会话存储 | 默认根目录为 runtime data dir 下的 Pi 私有目录，按 canonical 工作目录分区。 |
| 权限与资源 | 创建 Agent 时检查工具权限与角色资源策略，不静默降级不支持的模式。 |
| 私有文件 | 存储目录仅属主可访问，prompt 文件仅属主可读写，拒绝 symlink；生命周期由 adapter 管理。 |

终端续聊复用后端入口，由后端固化实际工作目录、存储分区和完整会话文件，启动前重查会话 ID 与运行快照；前端不猜参数，不扫描或接管用户常用 Pi store，也不自动删除历史。

该入口的启动前校验不是跨终端启动的运行租约，不能保证 transcript 并发写互斥。终端续聊与 daemon 同时恢复的冲突需纳入验证；不能仅凭快照一致就宣称并发安全。

控制台增加 Agent 选择、恢复入口和能力展示；未接入本地用量账本时显示“未接入”，不能显示为零消耗。用量后续独立遵守[用量接入规范](agent-usage-integration-spec.md)。

产品接线保持单 CLI 入口与编译期插件边界，同步覆盖配置、构建集合、控制台和用户文档。Pi 是外部 CLI 执行依赖，核对其 MIT 声明，不引入 Node SDK 中转。回滚撤回 Pi 注册与配置选择，保留历史文件和既有 provider 切换规则。

## 验证与设计约束

依据[智能体交互验证规范](agent-interaction-verification.md)，本接入按 L2 风险验证：确定性机制测试与生产 adapter 模型回放使用同一批合成场景，所有关键结论通过自动断言，而非依据 ID 相同、进程退出或界面展示推断。

| 设计约束 | 需要证明的行为 |
| --- | --- |
| 身份与连续性 | 新建、懒写盘、同 ID 恢复、历史增长、nonce 记忆和实际 prompt 加载；跨目录、损坏身份及多候选均拒绝。 |
| 投递与终态 | 拒绝、handled、queued、部分写入、确认丢失、事件先于确认、无 ID 协议错误；经过真实 bridge 分类后没有第二次 prompt，每轮终态唯一。 |
| 确认后故障闭环 | 隔离存储中注入持久化异常，获得可判定错误终态且零重放；正常长工具与 compaction 不误判，人工取消不代替故障闭环。 |
| 生产编排与政策 | Proxy ignore/Turn Decision、Execution progress、启动环境、每轮释放/恢复和 live policy 切换；旧启动上下文不冒充实时政策刷新。 |
| 中断、背压与回收 | 准备阶段和长工具中断、迟到 epoch、大帧、慢消费者、并发关闭、leader 退出后仍有后代、guardian 兜底和 leak 登记。 |
| 资源隔离与附件 | 启动对话与运行期取消分别验证；Dream 不受全局 prompt 污染且不执行工具，图片真正被识别、文件引用可读，暂存失败保持零 prompt。 |
| 认证与终端 | 固定发布版本的 OAuth 刷新/退出边界，终端快照失效及与 daemon 同时恢复的冲突。 |

L1 使用可脚本化 fake RPC，覆盖协议异常、并发和故障注入；L2 复用生产原生适配器回放，固定 CLI、model、options 和输入契约版本，验证同一批行为。控制台选择与续聊另做实际使用验证，不能仅凭类型检查。

没有逐调用审批接口时，权限拒绝场景不适用，不能以 bypass 成功替代。回放只用合成消息与正常认证，保留脱敏的上下文、决策、事件和错误，不读取凭据或真实聊天。

验证环境使用 fail-closed 假 DWS，约束真实 DWS 写入为 **0**。验证真实消息链路需要单独授权和 L3 验证，不能由 L2 结果替代。

确认后终态缺口未闭环、身份连续性不成立或受管进程无法有界回收时，该路径不能获得生产准入；OAuth 的刷新退出边界也必须独立证明。验证结果、固定版本和执行记录放在验证材料中。

## 参考依据

- [Pi 官方 RPC 协议](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/rpc.md)、[输入确认与 disposition](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/rpc-commands.md)、[事件与 settled](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/json.md)。
- [会话格式](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/session-format.md)、[资源与 trust](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/security.md)、[extension UI](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/rpc-extension-ui.md)、[版本变更](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/CHANGELOG.md)。
- 传输选择依据：[RPC 外部 adapter 讨论](https://github.com/earendil-works/pi/issues/175)、[ACP PR #241](https://github.com/earendil-works/pi/pull/241)、[ACP PR #836](https://github.com/earendil-works/pi/pull/836)、[ACP 接入讨论](https://github.com/earendil-works/pi/issues/10389)。
- 终态可靠性依据：[v1.5.0 启动确认与 settlement](https://github.com/earendil-works/pi/blob/v1.5.0/packages/coding-agent/src/core/agent-session.ts#L1911-L1937)、[确认后异常处理](https://github.com/earendil-works/pi/blob/v1.5.0/packages/coding-agent/src/modes/rpc/rpc-mode.ts#L394-L412)。
- 生命周期兼容性依据：[启动中断竞态](https://github.com/earendil-works/pi/pull/10739)、[会话写盘一致性](https://github.com/earendil-works/pi/issues/11460)、[关闭次序](https://github.com/earendil-works/pi/issues/11599)、[OAuth 刷新与退出](https://github.com/earendil-works/pi/issues/11692)。
