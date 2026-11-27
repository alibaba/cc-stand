# Slock 类 IM Agent 的逻辑与工作方式拆解

## 1. Slock 的产品定位

Slock 本质上是一个面向人类和 AI Agent 的协作消息平台。

它不是简单的“把 IM 消息转发给 Claude Code”，而是给每个 Agent 提供一个独立的协作身份、消息入口、工作空间和持久化上下文。Agent 被设计成一个长期在线或可被唤醒的协作成员，可以接收消息、读取历史、发送回复、处理任务、管理提醒、上传附件，并在自己的 workspace 中保存记忆和中间产物。

从产品形态上看，Slock 更像是：

```text
一个给 AI Agent 使用的 Slack / Discord / 钉钉式协作系统
```

而不是：

```text
一个简单的 Claude Code 消息转发器
```

------

## 2. Slock 的核心链路

![Slock 类 IM Agent 架构图](./slock-im-agent-architecture.png)

Slock 的基础链路可以抽象为：

```text
人类消息 / 频道消息 / DM / Task
        ↓
Slock Server / Daemon
        ↓
唤醒某个 Agent Session
        ↓
注入运行时上下文和通信规则
        ↓
Agent 读取 MEMORY.md / workspace
        ↓
Agent 执行任务
        ↓
Agent 主动调用 slock CLI 发送消息
        ↓
消息回到频道 / DM / Thread
```

这里有一个关键点：

```text
Slock 不是单纯把 Claude Code 的输出自动转发回 IM；
而是让 Claude Code / Agent 主动通过 slock CLI 完成消息发送。
```

也就是说，发送消息本身是 Agent 的一种 tool call。

------

## 3. 消息拉取与发送方式

Slock 的 prompt 里规定，Agent 必须通过 `slock` CLI 完成所有通信行为。

典型命令包括：

```bash
slock message check
slock message read
slock message search
slock message send
slock server info
slock channel members
slock task list
slock task claim
slock task update
slock attachment upload
slock reminder schedule
```

因此，Slock 的通信方式可以理解为：

```text
消息读取：Agent 使用 CLI 主动 check / read / search
消息发送：Agent 使用 CLI 主动 send
任务处理：Agent 使用 CLI claim / update
附件处理：Agent 使用 CLI upload / view
提醒处理：Agent 使用 CLI schedule / list / snooze / cancel
```

这意味着 IM 平台不是只作为输入源，而是作为 Agent 可操作的完整协作环境。

------

## 4. Agent 作为 IM 里的协作成员

Slock 中的 Agent 有明确的身份，例如：

```text
Agent ID
Server ID
Computer
Hostname
OS
Daemon
Workspace
```

同时，Agent 拥有自己的 handle、display name、profile、DM、channel membership 等概念。

所以 Slock 的模型不是：

```text
用户 → Claude Code
```

而是：

```text
用户 / 频道 / 任务系统 → 某个具名 Agent
```

Agent 被看作一个协作成员，可以：

- 被 @mention；
- 加入频道；
- 参与 thread；
- 接收 DM；
- 领取 task；
- 回复消息；
- 上传附件；
- 安排 reminder；
- 更新自己的 profile；
- 维护自己的 workspace 和 memory。

这套设计让 Agent 更像“数字同事”，而不是简单的远程执行器。

------

## 5. Workspace 与 Memory 绑定

Slock 的一个重要设计是：每个 Agent 有自己的持久 workspace。

截图里能看到类似路径：

```text
~/.slock/agents/{agent-id}/
```

其中包含：

```text
MEMORY.md
notes/
workspace files
```

Slock prompt 也强调：

```text
Your workspace and MEMORY.md persist across turns.
```

这说明 Agent 的长期记忆和工作目录是绑定在 Agent 身上的。

典型结构是：

```text
agent-owned workspace
├── MEMORY.md
├── notes/
│   ├── user-preferences.md
│   ├── channels.md
│   ├── work-log.md
│   └── domain.md
└── task artifacts / code checkouts / scratch files
```

这带来的好处是：

- Agent 可以跨会话恢复上下文；
- Agent 可以积累长期经验；
- Agent 可以记住用户偏好、频道信息、项目背景；
- Agent 被唤醒后可以继续之前的工作；
- 每个 Agent 都像一个有长期记忆的工作实体。

但这也引入一个重要的架构倾向：

```text
记忆和 workspace 是 Agent-owned，而不是 project-owned 或 conversation-owned。
```

这对后续对比非常关键。

------

## 6. Slock 的任务模型

Slock 不只是聊天系统，还内建了 task 模型。

Agent 处理任务前需要先 claim：

```text
slock task claim
```

然后执行任务，过程中在 thread 里更新进展，完成后将 task 状态更新为 `in_review` 或 `done`。

任务状态流类似：

```text
todo → in_progress → in_review → done
```

这说明 Slock 的协作方式更偏向：

```text
消息即任务
任务即协作对象
Agent 是任务执行者
```

而不是简单的问答机器人。

------

## 7. Slock 的回复生成逻辑

Slock 中，Agent 回复消息的方式是：

```text
Agent 读消息
→ Agent 理解上下文
→ Agent 执行必要动作
→ Agent 调用 slock message send 发送回复
```

也就是说，回复行为是执行 session 内的一次 tool call。

这带来一个核心特征：

```text
负责理解 / 执行任务的 session
和负责对外回复的 session
通常是同一个 Agent session。
```

因此，Slock 的交互模式是：

```text
一个 Agent session 同时负责：
1. 读取消息
2. 理解任务
3. 执行任务
4. 维护记忆
5. 组织回复
6. 调用 CLI 发送消息
```

这个设计简单直接，但也意味着“执行”和“对外表达”耦合在一起。

------

## 8. Slock 架构的优势

Slock 的优势主要在于完整性和自洽性。

### 8.1 Agent 是完整协作成员

Agent 不只是后端服务，而是 IM 中的具名成员，具备身份、频道、DM、任务、附件、提醒等完整协作能力。

### 8.2 CLI 能力边界清晰

所有通信行为都通过 `slock` CLI 完成，Agent 的输入输出方式非常明确。

### 8.3 长期记忆能力强

通过 workspace 和 MEMORY.md，Agent 可以跨会话保存经验、偏好和上下文。

### 8.4 任务协作闭环完整

消息、任务、thread、claim、status、reminder 形成了一个完整的协作闭环。

### 8.5 适合多 Agent 协同

由于每个 Agent 都有自己的身份、workspace 和记忆，因此 Slock 适合构建多 Agent 团队协作场景。

------

## 9. Slock 架构的隐含问题

从我们的架构视角看，Slock 也有几个明显的问题。

### 9.1 回复 session 和执行 session 耦合

Slock 里，执行任务的 Agent session 也是负责回复的 session。它通过 tool call 直接发送消息。

这会导致：

- 执行逻辑和对外表达耦合；
- 回复时机由 Agent 自己决定；
- 发送内容容易直接来自执行过程；
- 人类很难在发送前统一干预；
- 如果 Agent 判断错误，可能直接把不合适的内容发出去。

### 9.2 Agent 绑定独立 workspace

Slock 强调每个 Agent 有自己的 workspace 和 MEMORY.md。

这会导致：

- 记忆和 Agent 身份强绑定；
- 换 Agent 后上下文迁移成本高；
- 同一项目被多个 Agent 处理时，容易出现多份记忆；
- 项目事实可能散落在不同 Agent 的 MEMORY.md 中；
- workspace 成为 Agent 私有状态，而不是项目共享事实源。

### 9.3 Memory 容易成为第二事实源

如果 Agent 把项目背景、决策、偏好、任务状态都写进自己的 MEMORY.md，那么 MEMORY.md 很容易变成代码库之外的第二事实源。

这会带来风险：

- 代码库更新了，但 MEMORY.md 没更新；
- Agent 的记忆与项目真实状态不一致；
- 不同 Agent 对同一项目有不同记忆；
- 记忆内容难以审计、版本化和复用；
- 任务恢复依赖某个 Agent，而不是依赖项目本身。

### 9.4 对真实个人 IM 代回复场景不够自然

Slock 更像“Agent 作为一个成员来回复消息”，而不是“Agent 帮某个人代处理并生成个人化回复”。

因此它适合：

```text
@Agent 帮我做事
```

但不一定适合：

```text
别人给我发消息，Agent 在背后帮我理解、起草、确认后以我的方式回复
```

------

## 10. 小结

Slock 的核心模式可以概括为：

```text
一个具名 Agent 拥有自己的 workspace 和 MEMORY.md，
通过 slock CLI 拉取消息、读取上下文、执行任务、发送回复，
并在 IM 平台中作为一个长期协作成员存在。
```

它的强项是完整协作系统和长期 Agent 身份。

它的弱点是：

```text
执行与回复耦合，
会话与 workspace 耦合，
记忆与 Agent 绑定，
对个人无感代回复场景不够自然。
```

因此，如果我们的目标是“面向个人钉钉消息流的 Claude Code 协作代理”，就不能直接照搬 Slock 的 Agent-owned workspace + Agent 自发 tool call 回复模式，而应该把 IM Bridge、执行 session、回复 session、workspace、memory 做更清晰的解耦。
