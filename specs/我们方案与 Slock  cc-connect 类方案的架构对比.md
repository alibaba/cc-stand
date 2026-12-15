# 文档二：我们方案与 Slock / cc-connect 类方案的架构对比

## 1. 对比背景

![IM Agent 多架构对比图](./im-agent-architecture-comparison.png)

当前可以参考的 IM Agent 架构大致有两类。

第一类是 cc-connect：

```text
IM 机器人
→ 转发消息给 Claude Code
→ Claude Code 执行
→ 机器人返回结果
```

它的重点是“把聊天软件连接到 Claude Code”。

第二类是 Slock：

```text
Agent 作为 IM 平台中的协作成员
→ 拥有自己的 workspace 和 MEMORY.md
→ 通过 slock CLI 读取消息和发送消息
→ Agent 自己完成任务执行和消息回复
```

它的重点是“让 Agent 成为一个完整的数字同事”。

而我们的目标不是简单复刻这两类模式，而是构建：

```text
面向个人钉钉消息流的 Claude Code Bridge 架构
```

核心特征是：

```text
消息来源和 Claude Code 之间存在一个抽象 Bridge；
Bridge 内部有 input / output 两条通道；
Input Proxy 和 Output Proxy 是可选增强组件；
控制台挂载在 Bridge 上，负责观测、控制和引导；
回复 session 和执行 session 分离；
会话和 workspace 解耦；
记忆存在于代码库或文件夹，而不是 Agent 私有 workspace。
```

------

## 2. 我们的推荐架构

推荐架构如下：

```text
钉钉群 / 钉钉单聊 / 其他消息来源
        ⇅
Bridge 抽象交互层
   ├── Input Channel
   │     └── Input Proxy，可选
   │
   ├── Output Channel
   │     └── Output Proxy，可选
   │
   └── Console / Control Plane
         ├── 观测
         ├── 干预
         ├── 引导
         └── 发送控制
        ⇅
Claude Code 执行环境
```

这里最关键的抽象是 Bridge。

Bridge 不是一个简单 proxy，也不是 Claude Code 的附属工具，而是消息来源和 Claude Code 之间的交互中枢。

它负责：

- 管理输入通道；
- 管理输出通道；
- 建立消息和执行任务之间的映射；
- 管理回复草稿；
- 管理执行状态；
- 对接控制台；
- 支持人工干预；
- 支持 Claude Code session 调度；
- 控制最终是否发送回复。

------

## 3. 正例一：负责回复的 session 和负责执行的 session 分开

### 3.1 正例

推荐做法是：

```text
回复 session ≠ 执行 session
```

也就是说：

```text
负责对外沟通 / 生成回复 / 控制发送的 session
和
负责代码分析 / 问题定位 / 文件修改的 Claude Code session
应该分开。
```

可以抽象为：

```text
Message Reply Session
        ↓
Bridge
        ↓
Execution Session / Claude Code Worker
```

其中：

- Reply Session 负责理解消息语境、生成回复草稿、决定是否回复；
- Execution Session 负责真正执行代码任务，例如分析代码、定位问题、修改文件；
- Bridge 负责任务派发、状态同步和结果回收；
- 控制台负责人工确认、引导和干预。

### 3.2 为什么这是正例

因为真实 IM 回复和代码执行是两类不同任务。

回复任务关注：

- 对方是谁；
- 当前是群聊还是单聊；
- 应该用什么语气；
- 该不该直接回复；
- 回复应该多长；
- 是否需要保留模糊空间；
- 是否应该先问澄清问题；
- 是否适合代表个人发出。

执行任务关注：

- 代码仓库在哪里；
- 当前分支是什么；
- 错误在哪里；
- 需要读取哪些文件；
- 是否需要修改代码；
- 是否需要跑测试；
- 是否需要生成 patch。

这两类任务不应该由同一个 session 混在一起完成。

推荐链路是：

```text
用户消息
→ Reply Session 判断是否需要 Claude Code 执行
→ Bridge 派发执行任务
→ Execution Session 执行并返回结果
→ Reply Session 基于结果生成个人化回复
→ 用户确认 / 自动发送
```

这样可以保证：

- 执行结果不会直接裸奔到群里；
- 回复可以更自然、更像个人；
- 中间可以插入人工确认；
- 执行失败也可以被包装成合适的回复；
- Claude Code 的长过程不会污染 IM 对话；
- 可以同时管理多个执行 session。

### 3.3 反例

反例是：

```text
负责回复的 session 和负责执行的是同一个 session，
回复通过 tool call 直接发送。
```

典型链路是：

```text
Agent 读消息
→ Agent 执行任务
→ Agent 调用 send_message tool
→ 结果直接发到 IM
```

这个模式的问题是：

1. **执行和表达耦合**
   Agent 在执行过程中顺手回复，容易把技术过程直接暴露给用户。
2. **发送控制弱**
   一旦 tool call 发出，消息就已经进入 IM，很难做发送前确认。
3. **人工干预晚**
   人只能在消息发出去之后纠错，而不是发出去之前控制。
4. **输出风格不稳定**
   Agent 可能直接返回 AI 风格、工具日志风格、终端风格，而不是个人回复风格。
5. **风险边界不清晰**
   某些结论、责任判断、代码修改建议、事故分析不应该由执行 session 直接对外发送。

因此，直接让执行 session tool call 发消息，更适合作为 Agent 协作平台内部机制，不适合作为个人 IM 代回复的最终架构。

------

## 4. 正例二：会话和 workspace 解耦

### 4.1 正例

推荐做法是：

```text
Conversation / Session 与 Workspace 解耦
```

也就是说：

```text
会话只是一次交互上下文；
workspace 是项目 / 代码库 / 文件夹维度的事实载体；
Agent 不应该拥有绑定自身的独立执行记忆。
```

推荐结构是：

```text
Project Workspace
├── codebase
├── docs
├── task notes
├── repo-level memory
└── execution artifacts
```

而不是：

```text
Agent Workspace
├── MEMORY.md
├── notes/
├── private task records
└── agent-specific context
```

这里的原则是：

```text
记忆应该跟着项目走，而不是跟着 Agent 走。
```

如果 Claude Code 需要长期记忆，优先写入：

- 代码库文档；
- 项目目录；
- repo 内的说明文件；
- 当前任务文件夹；
- 可版本化的设计文档；
- 可审计的 ADR；
- 可共享的 issue / PR / task 记录。

而不是写入某个 Agent 私有的 MEMORY.md。

### 4.2 为什么这是正例

因为在工程场景中，真正稳定的事实源应该是代码库和项目文档，而不是某个 Agent 的私有记忆。

项目维度记忆的好处是：

1. **可共享**
   不同 Agent、不同人、不同 session 都可以读取同一份项目上下文。
2. **可审计**
   记忆变更可以通过 git、文档版本、任务记录进行追踪。
3. **可迁移**
   换 Agent、换机器、换模型，不会丢失项目上下文。
4. **可治理**
   企业可以控制哪些信息能进入项目记忆，哪些信息不能沉淀。
5. **不产生 Agent 私有事实源**
   避免多个 Agent 各自记一套不一致的背景。
6. **更符合 Claude Code 的工作方式**
   Claude Code 本来就是围绕代码库和文件系统工作，让上下文存在于 repo / folder 中更自然。

### 4.3 反例

反例是：

```text
Agent 绑定自己单独的 workspace；
所有记录和 Agent 绑定；
每个 Agent 都有自己的 MEMORY.md。
```

典型结构是：

```text
~/.slock/agents/{agent-id}/
├── MEMORY.md
├── notes/
└── workspace files
```

这个设计在“Agent 作为长期数字同事”的产品里是合理的，但放到“个人 IM + Claude Code 执行代理”场景中，会有几个问题。

### 4.4 反例的问题

#### 问题一：记忆跟 Agent 走，而不是跟项目走

如果一个项目被多个 Agent 处理，每个 Agent 都有自己的 MEMORY.md，就可能出现：

```text
Agent A 记得一套项目背景
Agent B 记得另一套项目背景
Agent C 完全不知道前两者做过什么
```

这会让项目上下文碎片化。

#### 问题二：换 Agent 之后上下文断裂

如果某个 Agent 被替换、重建、迁移，之前的私有 workspace 可能无法自然继承。

这会导致：

```text
任务历史丢失
项目偏好丢失
长期上下文丢失
历史决策不可见
```

#### 问题三：MEMORY.md 容易腐化

Agent 私有 MEMORY.md 很容易成为“影子知识库”。

它可能记录了很多旧信息，但没有和代码库真实状态同步。

例如：

```text
MEMORY.md 里说使用旧接口
代码库已经迁移到新接口
Agent 仍然根据旧记忆执行
```

这会带来明显的风险。

#### 问题四：不利于企业治理

Agent 私有 workspace 中可能包含：

- 用户偏好；
- 群聊上下文；
- 项目背景；
- 代码摘要；
- 故障记录；
- 操作历史。

如果这些信息散落在多个 Agent workspace 中，会增加审计、清理、权限控制和数据治理成本。

------

## 5. 我们方案中的 Bridge 角色

我们的 Bridge 不只是数据通道，而是整个架构的核心。

它把系统拆成几个清晰边界：

```text
消息来源
Bridge
Claude Code 执行 session
控制台
项目 workspace
```

Bridge 负责把这些模块连接起来，但不让它们互相强耦合。

### 5.1 输入通道

Input Channel 负责：

- 接收消息事件；
- 关联消息来源；
- 判断是否触发 Claude Code；
- 建立任务上下文；
- 调用可选 Input Proxy；
- 将输入转成 Claude Code 可执行请求。

Input Proxy 是可选组件，它可以做：

- 消息过滤；
- 上下文补充；
- 指令转换；
- 敏感信息处理；
- 任务改写；
- 多轮上下文压缩。

但它不应该是必需组件。

最简情况下：

```text
消息 → Bridge Input Channel → Claude Code
```

增强情况下：

```text
消息 → Bridge Input Channel → Input Proxy → Claude Code
```

### 5.2 输出通道

Output Channel 负责：

- 接收 Claude Code 的结果；
- 维护回复草稿；
- 决定是否进入个人回复流程；
- 调用可选 Output Proxy；
- 支持自动发送、确认后发送或仅辅助。

Output Proxy 是可选组件，它可以做：

- 结果摘要；
- 个人风格改写；
- 语气调整；
- Markdown / 卡片适配；
- 安全过滤；
- 发送前检查；
- 回复包装。

最简情况下：

```text
Claude Code → Bridge Output Channel → 回复草稿 / 消息发送
```

增强情况下：

```text
Claude Code → Bridge Output Channel → Output Proxy → 回复草稿 / 消息发送
```

------

## 6. 控制台应该挂载在 Bridge 上

控制台不应该直接挂在 Claude Code 上，也不应该只是 Output Proxy 的一部分。

更合理的设计是：

```text
Console 挂载在 Bridge 上
```

因为 Bridge 才是输入、输出、任务状态、回复草稿和执行 session 的交汇处。

控制台可以观察和干预：

- 输入消息；
- 触发原因；
- 当前执行 session；
- Claude Code 执行状态；
- 中间结果；
- 输出草稿；
- 是否发送；
- 发送到哪里；
- 是否需要改写；
- 是否需要继续引导。

这对应三个核心能力：

```text
可感测
可控制
可引导
```

### 6.1 可感测

控制台可以看到：

- 哪条钉钉消息触发了任务；
- 当前任务是否正在执行；
- Claude Code 正在做什么；
- 是否正在读代码；
- 是否正在生成 patch；
- 是否已经形成回复草稿；
- 是否等待人工确认；
- 是否发送失败。

### 6.2 可控制

控制台可以做：

- 暂停；
- 取消；
- 继续；
- 重试；
- 改写；
- 阻止发送；
- 确认发送；
- 切换自动 / 半自动 / 仅辅助模式；
- 控制 Claude Code 是否可以修改文件；
- 控制是否可以对外回复。

### 6.3 可引导

控制台可以中途输入：

- “不是这个仓库”；
- “只分析，不修改”；
- “回复不要太像 AI”；
- “压缩到三句话”；
- “先别发群里，只给我草稿”；
- “继续看昨天发布的 diff”；
- “这个结论太绝对，改委婉一点”。

这就是我们相比 cc-connect 和 Slock 更重要的体验差异。

------

## 7. 与 Slock 的核心对比

| 维度         | Slock 类方案                      | 我们的推荐方案                          |
| ------------ | --------------------------------- | --------------------------------------- |
| 产品定位     | Agent 作为 IM 协作成员            | Claude Code 接入个人消息流              |
| 消息发送     | Agent 主动 tool call 发送         | Bridge 控制输出通道和发送策略           |
| 回复 session | 执行 session 同时负责回复         | 回复 session 与执行 session 分离        |
| 执行 session | Agent 自己处理任务                | Claude Code worker 专注执行             |
| 控制台位置   | Agent workspace / IM 操作面板     | 控制台挂载在 Bridge 上                  |
| workspace    | Agent-owned workspace             | Project / repo / folder-owned workspace |
| memory       | Agent 私有 MEMORY.md              | 项目文件 / repo 文档 / 文件夹记忆       |
| 会话关系     | Agent 身份和长期 workspace 强绑定 | 会话与 workspace 解耦                   |
| 输出体验     | Agent 作为自己发言                | 可生成个人化回复 / 草稿 / 代发          |
| 治理方式     | 依赖 Agent prompt 和 CLI 规则     | Bridge 统一管控输入、输出和发送         |
| 风险点       | Agent 可能直接发送不合适结果      | 发送前可观测、可确认、可阻断            |

------

## 8. 与 cc-connect 的核心对比

| 维度             | cc-connect               | 我们的推荐方案                         |
| ---------------- | ------------------------ | -------------------------------------- |
| 钉钉接入         | 依赖钉钉机器人           | 无需钉钉机器人，也可连接钉钉           |
| 交互对象         | 用户和机器人对话         | 用户仍在个人消息流中协作               |
| Claude Code 调用 | 机器人转发给 Claude Code | Bridge 管理输入和输出通道              |
| 回复方式         | AI 结果直接返回          | 个人化回复草稿 / 确认后代发 / 自动代发 |
| 中间过程         | 要么刷屏，要么 quiet     | 控制台可观测过程                       |
| 干预能力         | 弱                       | 可暂停、取消、引导、改写               |
| 使用体验         | 像调用工具               | 像个人协作增强                         |
| 风险控制         | 主要靠配置               | Bridge + 控制台发送前治理              |
| 适合场景         | 显式调用机器人           | 个人单聊 / 群聊无感提效                |

------

## 9. 核心设计原则

### 原则一：Bridge 是中心，不是 Claude Code 是中心

Claude Code 只是执行引擎。真正管理消息、状态、回复和控制的是 Bridge。

```text
错误理解：
消息来源 → Claude Code → 消息来源

正确理解：
消息来源 ⇄ Bridge ⇄ Claude Code
              ↑
            控制台
```

### 原则二：Input Proxy / Output Proxy 是可选增强，不是架构本体

Proxy 是通道上的增强能力，不应该把整个架构讲成“Proxy 系统”。

准确表达应该是：

```text
Bridge 内部有 input / output 两条通道；
两条通道上可以按需挂载 Input Proxy 和 Output Proxy。
```

### 原则三：回复和执行要分离

执行 session 负责做事，回复 session 负责表达。

```text
Claude Code 负责干活；
Reply Session / Output Channel 负责怎么说；
Bridge 负责什么时候说、说给谁、能不能说。
```

### 原则四：workspace 跟项目走，不跟 Agent 走

长期记忆应该沉淀在代码库、项目文件夹或可审计文档里。

```text
不要让 Agent 私有 MEMORY.md 成为事实源；
要让 repo / folder / docs 成为事实源。
```

### 原则五：控制台挂在 Bridge 上

因为 Bridge 同时掌握：

- 输入；
- 输出；
- 执行状态；
- 回复草稿；
- session 映射；
- 发送控制。

所以控制台应该观测 Bridge，而不是只观测 Claude Code。

------

## 10. 推荐对外表达

如果要一句话讲清楚我们和 cc-connect / Slock 的区别，可以这样说：

```text
cc-connect 是把机器人接到 Claude Code；
Slock 是让 Agent 作为 IM 成员自己收发消息；
我们是用 Bridge 把个人消息流和 Claude Code 解耦连接起来，让 Claude Code 可以被观测、被控制、被引导地辅助个人回复。
```

更短的版本：

```text
我们不是让 Claude Code 自己去聊天，
而是让 Bridge 管理 Claude Code 如何参与我的聊天。
```

再产品化一点：

```text
Claude Code 负责执行，Bridge 负责协作，控制台负责治理，个人负责最终表达。
```

------

## 11. 最终结论

Slock 的架构证明了一个方向：

```text
Agent 可以通过 CLI 直接参与 IM 协作。
```

但它的问题是：

```text
Agent 既执行又回复；
Agent 绑定自己的 workspace 和 MEMORY.md；
记忆和 Agent 身份强绑定；
发送行为由 Agent tool call 直接完成。
```

我们的架构应该避免这些问题。

推荐架构是：

```text
消息来源 ⇄ Bridge ⇄ Claude Code
              ↑
           控制台
```

其中：

```text
Input Proxy / Output Proxy 是 Bridge 通道上的可选增强；
回复 session 和执行 session 分离；
会话和 workspace 解耦；
长期记忆沉淀在代码库或文件夹中；
控制台挂载在 Bridge 上，提供观测、控制和引导能力。
```

这套设计更适合“个人钉钉消息代理”场景，也更适合真实工作中的无感提效、风险控制和人机协作。
