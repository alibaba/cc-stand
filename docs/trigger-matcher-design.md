# 结构化触发条件（trigger_match）设计

## 对话 CC 的语义匹配

`when.semantic_trigger.description` 仅在对话 CC 上生效。描述须为 1 至 500 个字符。缺省时保留现有规则。仅填写描述时，缺少关键词表示只判断描述，不继承全量触发。两者都有时，规则命中跳过该 CC 的模型判断。非空的 `trigger_match`、身份和发送人限制始终先判断。仅语义配置写入持久层时将旧读取器可见的 scope 收窄为 none，用版本标记恢复真实范围。

同一消息的候选按相同可见材料合批，每批最多 16 条。只提供消息、获准引用、平台提及事实、最近 5 分钟最多 10 条前文和本 CC 在办任务的首末触发输入。引用和在办输入可早于时间窗。文本预算共 4,000 字符，按原消息身份冻结范围并核对指纹。模型只返回批内条件和背景引用，不得生成背景正文、选择真实收件人或调用工具。按条件逐一校验，同一消息允许命中多条 CC。

额外 CC 命中后，选中的背景随命中消息交给 Stand，其余前文不带入，也不能通过 `history` 查到，见[历史查询](history-coverage-design.md#会话范围)。

判断从入队起共用 30 秒，网络中断、限流、服务端错误和格式错误最多退避重试一次。超时、鉴权失败、无效目标和越权输出不自动重试。已确认的其他批次与普通规则继续执行。符合条件的失败仅由本人在动态页重判，重新校验原材料、配置和消费记录。相同输入下，正常未命中不重试。

平台稍后确认同一消息 @ 本人时，仍先检查规则。`{me}` 命中无需模型。否则仅对原候选中在判或未命中的记录更新一次提及事实，保留原上下文和通道顺序，换用新尝试 ID 隔离旧回调。配置、来源和消息指纹必须一致，仍须满足发送人和结构化限制。接管已消费时只检查其他 CC。已命中、已交付或已失败的语义判断不自动重判。

默认钉钉实例的历史消息可能缺少平台标记。语义匹配只在消息所属会话与订阅绑定一致时，为内存副本补齐平台。当前消息、引用、前文和重试使用相同规则。保留原始组织标记和正文校验，不改写历史。若旧记录在调用模型前失效，只有补齐平台后原指纹完全一致、配置和绑定仍有效且未消费时，才允许本人在重试窗口内手动重判。来源变更、条件失效和正常未命中均不显示失败。

## 背景

订阅当前的进 LLM 前置过滤只有 `trigger_keywords`：一串关键词，命中任意一个就算触发。
它表达不了「含 X **且** 含 Y」——外发通知类群里这一点尤其明显。实测一个仓库的 CR
通知群里，一条订阅会收到约 80 条 CR 通知，其中只有约 18 条与本账号有关；其余 62 条
都要经过一次 Proxy（LLM）轮次才被模型自己判断为无关。这些判断不需要模型：正文里明
写着仓库名和评审人，属于确定性字符串判断。

`trigger_match` 就是把这部分判断搬到 Proxy 之前：用**已经摄取到内存里**的消息字段
做一次结构化匹配，不命中就不唤醒 agent。

## 目标与非目标

目标：

- 表达「含 X 且 含 Y」「含 X 或 含 Y」，以及一层嵌套（合取里套析取等）。
- 支持正则匹配正文/字段，支持发送人白名单与黑名单。
- 只使用 `platformapi.Message` 上真实存在、取值稳定的字段。
- `{me}` 身份展开与 `trigger_keywords` 的 `{me}` 同义，继续可用。
- 只配了 `trigger_keywords` 的存量订阅行为逐字不变。

非目标：

- 不做通用表达式引擎：没有嵌套 2 层以上的组，没有否定组，没有跨字段引用。
- 不改变消息摄取、去重、cursor、入库、pending 上下文与轮次语义。
- 不新增真实发送能力，也不让 execution 路径绕过 bridge 审批。
- 本轮不做 Web 控制台界面（见「后续工作」）。

## 判定位置

`trigger_match` 是 `Engine.enqueueMessage` 里既有触发闸门的**一段**，不是新的门。判定
顺序（`bridge/worker.go`）：

```text
enqueueMessage(sub, msg, verifiedMention)
  1. trigger_scope=none            -> 直接返回，不进 worker（只读订阅）
  2. 身份判定 + scope 开关（others/me/all）
  3. agent-sent 自发消息规则       -> scope != me 时抑制
  4. matchesTrigger(sub, msg, verifiedMention)     <-- 本设计
        =  trigger_keywords（OR 列表，若有）
           AND trigger_match（必须为真，若配置）
  5. shouldReact := shouldTrigger && reaction_scope 判定
  6. 拿 worker 锁：去重、pending 上下文、pendingTriggerIDs、表情队列、
     hasTrigger、重置批量窗
```

两点必须记住：

- **它只决定「是否唤醒 agent」**。不命中的消息照旧进入 `pendingMsgs`（上下文），
  只是不重置批量窗、不启动轮次。这是既有的「上下文 vs 触发」切分，不是存储过滤。
- 它在 `shouldReact` **之前**。被 `trigger_match` 拦下的消息，即使
  `reaction_scope: triggered` 且配了表情，也不会贴表情。

## 配置契约

```yaml
subscriptions:
  - id: cr-watch
    source:
      type: group
      target: cidXXXXXXXX
    trigger_keywords: ["新建CR"]      # 可选；与 trigger_match 按 AND 叠加
    trigger_match:                    # 可选；nil = 不配置，行为与旧配置逐字相同
      all:
        - contains: "仓库：example-org/payments-service"
        - contains: "{me}"            # 「评审人是我」：整条只写 {me}，见下「{me} 的见证边界」
        - any:
            - contains: "邀请您评审"
            - field: sender_user_id
              in: ["reviewer-bot"]
```

一个节点二选一：

- **组**：恰好 `all` 或 `any` 之一，非空；子节点递归。
- **条件**：恰好 `contains` / `matches` / `in` / `not_in` 之一。

`field` 可省略，省略等价 `content`。合法字段（全部取自 `platformapi.Message`）：
`content`、`sender`、`sender_user_id`、`sender_open_id`、`conversation_id`、
`open_message_id`、`platform`、`profile`。

匹配语义：

| 操作 | 语义 |
| --- | --- |
| `contains` | 子串匹配，**不区分大小写**；支持 `{me}` |
| `matches` | RE2 正则，按原样编译（默认区分大小写，需要时自己写 `(?i)`） |
| `in` | 取值集合精确匹配（两端去空白、不区分大小写） |
| `not_in` | 取值集合黑名单，命中集合内则条件为假 |

### `{me}` 与 DWS 权威 @ 信号

`{me}` 展开成 `@{当前 profile 真名}`，只用 in-memory 的 `SelfInfo`，语义与
`trigger_keywords` 的 `{me}` 一致。

`trigger_keywords` 里含 `{me}` 时，DWS 的 `verifiedMention`（list-mentions 权威结果）
可以替代正文中的 `@真名` 文本——卡片这类正文不带 @ 占位。`trigger_match` 沿用同一
规则，但**只在条件本身就是 `{me}` 时生效**：

- `contains: "{me}"` + `verifiedMention` → 命中（等价旧短路）。
- `contains: "评审人：{me}"` + `verifiedMention` → 仍要看正文。`verifiedMention` 只回答
  「这条消息 @ 了我」，对「正文是否写了『评审人：』」一无所知；让它放宽等于把条件变宽。

调用点契约：`matchesTrigger` 的第三个参数必须是 DWS 的**原始** `verifiedMention`，不是
`verifiedMention && subscriptionHasMeKeyword(sub)`（旧代码里的局部变量 `verifiedMe`）。
两条腿对它的要求不同——关键词腿只在触发词列表含 `{me}` 时接受它，`trigger_match` 腿对
「条件本身就是 `{me}`」独立接受——在调用点先合取会把关键词腿的条件泄漏进
`trigger_match` 腿，只配 `trigger_match` 的订阅（没有任何触发词可言）会因此永远等不到
见证：正文不含 `@真名` 的卡片恒不命中。该缺陷在 2026-09-25 复核时实测到（当时调用点传
的正是 `verifiedMe`），修法是把原始值传进去，并由
`TestTriggerMatchMeOnlySubscriptionReachesTheWitnessBranch` 经 `enqueueMessage` 门禁钉住；
缺陷只在调用点、不在匹配函数里，所以直接调 `matchesTrigger` 的用例对它零区分力
（变异验证：把调用点改回 `verifiedMe` 后，`go test ./bridge -run 'Trigger'` 全套只有该
用例转红）。

带前缀的写法不是错误：群里确实有人写「评审人：@某某」时它有用，所以它走 warning 而不是
`Validate` 拒绝——`TriggerMatchMeWitnessWarnings` 在保存与启动两条路径上都点名节点路径，
让「看起来正常但恒不触发」变成可见的。要「含 X 且 评审人是我」，用两条 `all` 子条件：
`{"contains":"X"}` 与 `{"contains":"{me}"}`。

### CLI

```bash
cc-stand subs add --type group --target cidXXX --name 群名 \
  --trigger-match '{"all":[{"contains":"新建CR"},{"contains":"{me}"}]}'

cc-stand subs edit <id> --trigger-match '<JSON>'   # 整棵树替换
cc-stand subs edit <id> --clear-trigger-match      # 清除
```

`--trigger-match` 是**替换**语义（和 `--trigger-keyword` 一样：给了就覆盖全部），
两者同时给出时直接报错而不是让后者胜出——歧义下猜错会静默丢掉一项编辑。
JSON 走 `dingconfig` 的严格解码并在本地校验，作者错误在发起请求前就以非零码结束。
`subs show` 直接输出 YAML，所以配置好之后能原样看到这棵树。

## 不变量

1. **存量零扰动**：`trigger_match == nil` 时，`matchesTrigger` 必须等价于原来的关键词
   门禁表达式，包括 `trigger_scope`、关键词腿对 DWS 权威 @ 的短路与 `reaction_scope`
   的相对顺序。
2. **fail-closed**：任何无法判定的条件都不得变成「全命中」。方向固定为「不命中」，
   并且必须留下证据（`slog.Warn`）。
3. **零外部调用**：匹配器只读 `msg` 上已存在的字段和进程内 `SelfInfo`，不调用
   LLM、网络、DWS 或磁盘。
4. **成本有界**：模式数量、模式长度、条件总数都有上限，正则编译结果有界缓存。
5. **门禁不改变存储语义**：不命中的消息仍进入 pending 上下文与消息仓库。
6. **保存即合法**：能在保存前判定的错误一律在 `dingconfig.Validate` 拒绝；运行时
   只剩「身份缺失」这一类真正动态的不可判定。
7. **调用点只传原始判定**：`matchesTrigger` 的第三个参数只能是 DWS 的原始
   `verifiedMention`；需要 `verifiedMention && subscriptionHasMeKeyword(sub)` 的两条腿
   各自在函数内部合取。违反该契约的历史缺陷与钉住它的测试见「`{me}` 与 DWS 权威 @
   信号」小节末尾。

## 状态归属

- **配置**：`dingconfig.SubscriptionConfig.TriggerMatch`（`*dingconfig.TriggerMatch`）。
  随订阅一起持久化、校验、克隆；`Clone()` 深拷贝到叶子切片，调用方改副本不会污染
  引擎快照。服务器 PUT 替换整个订阅并跑 `ApplyDefaults` + `Validate`，Web 控制台
  GET→spread→PUT 的写法会让新字段原样回传。
- **编译缓存**：`Engine.triggerRegexes`（`triggerRegexCache`），进程内存、按 pattern
  索引、`sync.Mutex` 保护、上限 256 条，满了整体重置。不持久化，重启重建。
- **判定结果**：不落盘。与既有触发判定一样，是每条消息进入 worker 时算一次的内存值；
  cursor 与轮次状态不受影响。

## 失败模式

| 场景 | 方向 | 证据 |
| --- | --- | --- |
| 配置里正则编译失败 | `Validate` 拒绝保存；运行时兜底为不命中 | 保存错误带节点路径；运行时 `slog.Warn` |
| 键名拼错（如 `conteins`） | 严格解码直接报错（**不是**忽略该键） | 解码错误，含已知键列表 |
| 空组 / 空条件 / 同时给 all 和 any | `Validate` 拒绝 | 保存错误带节点路径 |
| 未知 `field` | `Validate` 拒绝；运行时兜底为不命中 | 同上 |
| 组嵌套超过 2 层 | `Validate` 拒绝 | 同上 |
| 阈值超限（条件数/取值数/长度） | `Validate` 拒绝 | 同上 |
| `{me}` 但缺 self identity | 运行时**不命中** + Warn；原因会从 `all` / `any` 组里逐层带出，组内条件判不出来也不会变成零日志 | `reason="no self identity for {me}"` |
| `matches` 里写了 `{me}` 或 `\{me\}` | `Validate` 拒绝 | 见下 |
| 未经 Validate 的配置进入运行时 | 不命中 + Warn，绝不 panic | `reason="empty condition"` 等 |
| `{me}` 嵌在更长的 `contains` 里（如 `评审人：{me}`） | **照写的执行**（正文真写了 `@真名` 时会命中），但拿不到权威 @ 判定，卡片类消息静默恒不命中 | `ConfigWarning`：`subs add/edit --trigger-match` 当场打印到 stderr，`Config.Lint()` 在 server 启动日志与 `cc-stand doctor` 里点名节点路径 |

两条值得单独说明：

- **严格解码而不是宽松解码**。宽松解码会把 `conteins: 新建CR` 这个条件悄悄丢掉，让
  合取变少、订阅被放宽——放宽触发是 fail-open 方向，与工单要求相反。
- **`matches` 里的 `{me}` 一律拒绝**，包括转义写法 `\{me\}`。前者需要「先替换再转义」
  的模糊语义；后者看起来像 token，实际会被当字面量正则，永远匹配不到 `@真名`，
  属于本设计要消灭的「静默不触发」。确实要匹配字面量大括号时写 `[{]me[}]`。

「不命中」而不是「命中」作为兜底方向的理由：结构化条件是收窄手段，作者写它的目的
就是少触发一些轮次。兜底命中会让一次配置失误变成「所有消息都唤醒 agent」，在群里
表现为噪音和 token 消耗；兜底不命中最多表现为「该触发的没触发」，而它有 WARN 可查。

## 成本上界

`dingconfig` 里的常量同时也是文档契约：

| 限制 | 值 |
| --- | --- |
| 组嵌套层数 `MaxTriggerMatchDepth` | 2（根节点算第 1 层） |
| 单个订阅条件总数 `MaxTriggerMatchConditions` | 32 |
| 单个 `in` / `not_in` 取值数 `MaxTriggerMatchSetValues` | 32 |
| `matches` 模式长度 `MaxTriggerMatchPatternBytes` | 512 字节 |
| `contains` / 取值长度 `MaxTriggerMatchValueBytes` | 512 字节 |
| 正则编译缓存 `maxTriggerRegexCacheEntries` | 256 条（满了整体重置） |

单条消息的判定成本上界 = O(条件数 × 单条件成本)，其中 `contains` 是子串扫描，
`matches` 是 RE2（无回溯、线性时间）匹配，`in`/`not_in` 是至多 32 次字符串比较。
判定在轮询 goroutine 上同步执行，不进 agent 子进程。

## 与既有配置的关系

- `trigger_scope`：仍然先判。`none` 在步骤 1 就返回，`trigger_match` 根本看不到这类订阅。
- `trigger_keywords`：**AND 叠加**。两者都配时更窄；只配一个时另一个不生效。选 AND
  而不是 OR：OR 会让订阅比作者预期更宽，而放宽触发正是这个功能要消灭的失败方向。
  代价是「关键词 OR 结构化」这种组合表达不了，需要拆成两条订阅。
- `reaction_scope`：不改变触发规则，但受触发结论约束（见「判定位置」）。

## CC 复用触发字段

CC 的对话消息来源把触发条件放在 `when` 中，直接复用 `trigger_scope`、`trigger_keywords`、
`trigger_match` 和 `reaction_emoji`，不另建一套匹配语言。四个字段的取值、关键词 OR、关键词与
结构化条件的 AND 叠加、`{me}` 的权威 @ 见证、正则限制及 fail-closed 方向都与订阅相同；
`trigger_match` 保存前仍使用同一个 `ValidateTriggerMatch` 校验。

这种复用只共享判定契约，不改变两条处理体系的归属：没有接管 CC 的订阅仍读取 `config.yaml`
中的原字段并走旧路径；CC 路径读取 `state.db` 中该条 CC 的 `when`。同一条消息命中多条 CC 时，
各条独立判定，不能用一条 CC 的结果代替另一条，也不能共享缓存会话。`reaction_emoji` 仍只是
命中后的反应配置，是否真正执行继续受 CC 的允许动作和发送策略约束。

未来非对话来源可以按自己的事件字段扩展 `when`，但不能借复用字段悄悄改变现有对话条件的语义。
详见 [Workspace 树与 CC 设计](workspace-tree-design.md)。

## 取舍

- **小而够用的 schema，而不是表达式语言**：一层嵌套已经覆盖工单里的形状；通用表达式
  引擎会把校验、错误信息和成本上界的复杂度全部拉高，收益停留在别处。
- **字段只取真实存在的 8 个**：没有昵称、部门、@列表这些 `Message` 上不存在的东西。
  需要按发送人过滤时用稳定 ID（`sender_user_id` / `sender_open_id`），不要用会改的显示名。
- **`not_in` 是黑名单，不是白名单**：字段值缺失（不在名单里）时条件是**真**。要拦住
  身份未知的消息请用 `in`。
- **未做每订阅独立的匹配开关**：`trigger_match` 缺省即关闭，没有 `enabled: false`。

## Owner 决策（2026-09-25，秦粤）

四条范围裁决，记录在此以免后来者重新翻案：

1. **Web 控制台不做可视化编辑**。新字段经控制台的 GET → 展开 → PUT 路径原样保留，不会
   丢配置，但界面上看不到也改不了。等真实使用形态明确后单独排一轮（很可能一个带服务端
   校验回显的 JSON 文本框就够，比表单便宜）。
2. **`trigger_keywords` 与 `trigger_match` 保持 AND，不加 `trigger_mode: or`**。放宽方向
   的开关一旦缺省值选错就是静默放宽或静默收紧；而 OR 本来就能用 `any` 组表达，缺的只是
   文档指引（已写进用户指南）。
3. **`{me}` 的见证边界不放宽**，复合条件不认权威 @ 判定；改用 `ConfigWarning` 把坑填平
   （见上）。要按真实卡片正文再评估是否需要显式开关，不在本轮臆造。
4. **正则缓存上限 256 不动**。它只影响性能不影响正确性，满了整体重置的代价是最多多编译
   一次；按订阅分桶或 LRU 属于给尚未发生的瓶颈加复杂度。

## 验证

按 `docs/agent-interaction-verification.md` 定级。

**L1（本轮覆盖）**：

- `dingconfig`：形状解析（YAML + JSON）、未知键拒绝、非法形状表、各项上限、
  往返序列化、`Clone` 深拷贝、存量订阅不序列化新字段。
- `bridge`：目标形状（合取 + `{me}`）、过滤后的通知仍进上下文、与关键词的 AND 叠加、
  组语义、各操作符、`{me}` 与 `verifiedMention` 的见证边界、缺身份与非法正则的
  fail-closed、反应门禁跟随、缓存上限、`-race` 并发。
- 变异验证：放宽 `{me}` 见证规则、跳过 `all` 组处理、把门禁退回纯关键词、
  把调用点的原始判定换成 `verifiedMention && subscriptionHasMeKeyword(sub)`
  （2026-09-25 复核缺陷），四种改动都被测试捕获。
- 表征测试：`bridge/worker_trigger_keyword_characterization_test.go` 在
  `enqueueMessage` 层钉住只配关键词订阅的现有行为（含关键词腿对 DWS 权威 @ 的短路与
  上下文切分），并额外用旧公式逐字比对。
- 调用点回归测试：`TestTriggerMatchMeOnlySubscriptionReachesTheWitnessBranch` 只经
  `enqueueMessage` 观察（不直接调 `matchesTrigger`）——缺陷在调用点，直接调匹配函数的
  用例对它零区分力。

**需要 L2/L3 的部分**：

- `verifiedMention` 的真实取值分布（卡片消息到底带不带权威 @ 标记）只有真实 DWS
  数据能证明；L1 用的是合成 `verifiedMention`。落地到生产订阅前，建议先在一台真实
  机器上用 `cc-stand subs edit` 试配一条通知类订阅，观察 `trigger_match condition
  could not be evaluated` 与「该触发没触发」两类 WARN。
- 「拦住 62/80 条通知」这个收益数字需要用真实通知流量验证，本地测试只能证明判定
  逻辑与配置形状正确。
- 本轮不涉及系统提示词、工具协议、消息路由与会话并发变更，故不触发 L2/L3 的强制要求。

## 后续工作

- **Web 控制台界面**：本轮按范围要求未改 `web/`。新字段会由现有的
  GET→spread→PUT 路径原样保留，控制台不会丢配置，但界面上无法可视化编辑这棵树。
  若要让非 CLI 用户配置，需要单独一轮做表单或 JSON 编辑器（含校验错误回显）。
- 若将来需要「关键词 OR 结构化」，应显式引入 `trigger_mode: or` 之类的字段，
  而不是把现在的 AND 改掉——那会静默改变已保存订阅的语义。
