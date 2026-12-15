# 默认订阅回复规则设计

更新：2026-10-24。状态：已实现。

## 背景

全局设置的「默认订阅」卡片管理两类自动创建：私聊（`runtime.default_subscriptions.direct`）与
群 @ 我（`runtime.default_subscriptions.group_mentions`）。每类只有三项配置：开关、首次命中、
发送策略。自动创建的订阅（`bridge/engine.go` 默认发现路径）规则面全部为空，用户想让新私聊和
新群 @ 我订阅带上一致的回复风格，只能等订阅出现后逐个打开 inspector 填写回复规则；在填写之前，
这些订阅的首轮回复已经按无规则生成。

可选方向曾有三个：服务端模板库、在默认订阅配置里内联规则、引用一个现有订阅作为模板。本设计选
**内联规则**：不新增存储与 API，不触碰 `docs/subscription-rule-template-design.md` 中「模板文件不进
服务端、参数必须显式填值」的约定。

## 目标与非目标

目标：

1. 私聊、群 @ 我两类默认订阅各配置一段**默认回复规则**；
2. 自动创建订阅时，把对应类别的默认回复规则写入新订阅的 `reply_rules`；
3. 在 Web 全局设置的「默认订阅」卡片里查看和编辑。

非目标（有意不做）：

- 不作用于手动新建订阅：Web 表单与 `subs add`（`/api/subscriptions` 新建）、`subs fork` 与群内
  `fork`/`分身`（复制源订阅规则面）。前者有组织门禁（`docs/require-org-on-subscribe-design.md`）
  与候选解析，不在本轮混入预填逻辑。
- 不作用于群内快捷命令 `create`（`bridge/subscription_commands.go` 的
  `createDefaultGroupSubscriptionLocked`）。它是本人在群里显式下达的创建指令，使用一套硬编码默认值
  （发送策略固定 `approval`，不读 `group_mentions.send_policy`），与 `default_subscriptions` 互不
  相关；本轮保持这一边界，不让它只读一半配置。其回执文案「已使用默认模板…」中的「默认模板」指这套
  硬编码值，与本设计无关；如后续要让快捷命令也读取默认订阅配置，应整体（发送策略 + 回复规则）
  一起评估。
- 只做回复规则；Proxy 规则（`rules`）、执行规则、`trigger_match` 与 Prompt Profile 不在本轮。
  字段命名与 `SubscriptionConfig` 保持一致，后续按同一模式扩展。
- 不支持 `{{param}}` 参数：自动创建没有人填参，文本按字面量写入。
- 不提供从模板文件导入，不新增 CLI/TUI 入口；YAML 可直接编辑。
- 不回写已存在的订阅。

## 配置

```yaml
runtime:
  default_subscriptions:
    direct:
      enabled: true
      first_match: create_and_process
      send_policy: approval
      reply_rules: "私聊回复简短，先给结论"
    group_mentions:
      enabled: true
      first_match: create_and_process
      send_policy: approval
      reply_rules: "群里回复不超过三句，不展开技术细节"
```

`dingconfig.DefaultSubscriptionRule` 新增：

```go
ReplyRules string `yaml:"reply_rules,omitempty" json:"reply_rules"`
```

- 自定义的 `UnmarshalYAML` / `UnmarshalJSON` 需同步解出该字段（两者都经由 raw 结构体解码）。
- 缺省为空字符串：旧配置读入后行为与当前完全一致；`ApplyDefaults` 与旧字段迁移
  （`migrateLegacyDefaultSubscriptions`、`disabledDefaultSubscriptionsConfig`）都不赋值。
- YAML 带 `omitempty`，未配置时保存不写出空键；JSON 总是输出，前端无需区分缺键与空串。
- `applyDefaults` 中对 `ReplyRules` 做 `strings.TrimSpace`，全空白视为空。
- 校验与订阅级 `reply_rules` 一致：当前无长度上限，本设计不单独引入。

## 生效语义

**创建时快照写入，不做实时引用。**

| 场景 | 行为 |
| --- | --- |
| 默认发现新建私聊订阅 | `sub.ReplyRules = live.Direct.ReplyRules` |
| 默认发现新建群 @ 我订阅 | `sub.ReplyRules = live.GroupMentions.ReplyRules` |
| 修改默认回复规则 | 只影响之后创建的订阅，已存在的订阅不变 |
| 已存在的自动订阅再次命中（`isRetryableDefaultSubscription`） | 不回写规则，不覆盖用户在 inspector 的修改 |
| 关闭某类默认订阅 | 不再创建；配置中的规则文本保留 |
| 发现周期进行中用户修改默认回复规则 | 以写盘提交时的 live 配置为准（见下节） |

不做实时引用的理由：

1. 订阅创建后回复规则归订阅所有。实时引用要么覆盖用户修改，要么需要追踪「是否被改过」，两者都
   引入新状态。
2. 「改一处、所有订阅立即生效」已有 `global_reply_rules`（`docs/global-rules-design.md`），
   不再造第二个同义层级。

## 写入点与状态归属

- 配置字段、默认值、规范化：`dingconfig`。
- 写入订阅：`bridge/poll_cycle.go` 的 `commitAddedDefaultSubscriptions`。该函数已在
  `commitConfigIncrement` 回调里用 live 快照 `next` 重新求值 `ProxyAgent` / `ExecutionAgent`，
  并用 `defaultSubscriptionRuleForConfig(next, sub.Source)` 做开关闸门。回复规则在同一处取值：

  ```go
  rule, _, allowed := defaultSubscriptionRuleForConfig(next, sub.Source)
  if !allowed { continue }
  sub.ReplyRules = rule.ReplyRules
  ```

  `bridge/engine.go` 构造候选订阅时不填 `ReplyRules`，只在提交回调里赋值，避免发现周期快照与
  提交快照不一致。
- daemon 仍是配置唯一写者；Web 通过现有 `PUT /api/config` 保存，带 `If-Match` 版本冲突检测。

## 与 Prompt 的关系

不新增 Prompt 层级。最终回复规则仍是：

```text
全局回复规则（global_reply_rules） + 订阅回复规则（reply_rules，创建时已含默认值）
```

默认值写进订阅后，和用户手填的订阅回复规则走同一通道：`bridge/turn_input.go` 以
`source=configuration` 的 `reply_rules` turn directive 逐轮传入；`bridge/prompts.go` 的
`appendPromptRules` 负责全局在前、订阅在后的拼接；Prompt 预览、session 轮换判据均不变。

## Web 控制台

`web/src/routes/settings.tsx` 的 `DefaultSubscriptionRulePanel`：

- 「发送策略」下方新增「默认回复规则」`Textarea`，提示文案：「仅在自动创建订阅时复制到新订阅的
  回复规则；之后修改不影响已有订阅。所有订阅都生效的规则请用全局回复规则。」
- 本地草稿 + 「保存」按钮，内容与已保存值不同时才可点；不在每次输入时提交整份配置。保存走现有
  `patchRule`，成功提示沿用「私聊默认订阅已更新」/「群 @ 我默认订阅已更新」。
- 类别开关关闭时置灰，与首次命中、发送策略一致。
- 保存成功后，若回执 `default_subscriptions.<kind>.reply_rules` 与提交的规范化值不一致，报错
  「服务端未保存回复规则，请升级 cc-stand server」。桌面 App 可能复用旧版本外部 server，旧 server
  的 JSON 解码会静默丢弃未知字段。
- `web/src/types/api.ts` 的 `DefaultSubscriptionRule` 增加 `reply_rules?: string`；
  `DEFAULT_DEFAULT_SUBSCRIPTIONS` 两栏补 `reply_rules: ""`。

## 不变量

1. 默认回复规则只在默认发现**新建**订阅时写入一次；任何路径都不回写已存在的订阅。
2. 写入值来自提交时的 live 配置，与开关闸门同一快照。
3. 手动新建、fork、群快捷命令 `create` 都不读取默认回复规则；`CreatedBy` 为
   `default_subscription` 的订阅才可能带默认值。
4. 默认回复规则不携带任何发送权限；发送策略仍只由同栏 `send_policy` 决定。
5. 规则文本原样写入（仅去首尾空白），不做占位符解析。

## 失败模式

| 情况 | 行为 |
| --- | --- |
| 旧配置无 `reply_rules` | 读为空串，自动创建行为不变 |
| 写盘失败 | 沿用 `commitAddedDefaultSubscriptions` 的回滚：零内存发布、清理已准备的工作目录，不留下带规则的半成品订阅 |
| 提交时类别已被关闭 | 闸门跳过，不创建、不写规则 |
| Web 保存遇到 409 版本冲突 | 沿用现有冲突提示，本地草稿保留 |
| 旧版 server 丢弃字段 | Web 比对回执后报错，不提示成功 |
| 规则文本含 `{{x}}` | 按字面量写入，不做参数替换 |

## 取舍

- **内联 vs 模板库**：内联无法跨类别、跨人复用，但零新存储、零新 API，语义一眼可懂；需要共享时
  再评估服务端模板库。
- **快照 vs 引用**：快照让「默认值」与「订阅自有规则」边界清晰，代价是修改默认值不惠及存量订阅；
  存量需求由全局回复规则覆盖。
- **只做回复规则**：回复风格是自动订阅最常见的统一诉求；Proxy/执行规则影响路由与执行决策，
  风险更高，单独评估。

## 验证

模型可见的只是操作员文本，经既有 directive 通道进入，无新 Prompt 层、无工具协议变更，按
`docs/agent-interaction-verification.md` 定为 **L1**。

- `dingconfig`：
  - YAML/JSON 往返保留 `reply_rules`；旧配置缺键时为空；YAML 空值不写出键；
  - `ApplyDefaults` 不覆盖已有值、全空白规范化为空；旧字段迁移结果 `reply_rules` 为空。
- `bridge`：
  - 私聊、群 @ 我分别写入各自类别的规则；
  - 发现周期快照与提交时 live 配置不同，以 live 为准；
  - 修改默认值后已存在订阅不变；已存在的自动订阅再次命中不回写；
  - `/api/subscriptions` 新建与群快捷命令 `create` 创建的订阅不带默认规则；
  - 写盘失败零写入（沿用 `TestPollCycleConfigSaveFailureZeroDivergence` 的注入方式）；
  - 新建订阅首轮 Proxy turn input 含 `reply_rules` directive。
- Web：`pnpm build`、`pnpm test`；浏览器内验证保存、置灰、草稿脏状态、回执不一致报错。
- 上线后操作员用 `cc-stand prompt preview --subscription <id>` 复核一个新建自动订阅。
- L2/L3：不涉及，不执行。

### 实现验证记录（2026-10-24）

- 新增测试：
  - `dingconfig/config_test.go`：字段往返、缺键兼容、空值不写出、trim。
  - `bridge/default_subscription_reply_rules_test.go`：按类别快照、提交时 live 配置、再次命中
    不回写；群快捷命令 `create` 与 `/api/subscriptions` 新建不套用（这两项在改动前也通过，
    作为回归护栏，防止日后误接默认值）。
  - `web/src/routes/settings.test.tsx`：保存 trim 且不动兄弟字段、关闭面板置灰、旧 server
    丢字段时报错。
- 复用既有测试，不另写：
  - 写盘失败零写入：沿用 `TestPollCycleConfigSaveFailureZeroDivergence`。规则在
    `commitConfigIncrement` 内、写盘前赋值，失败路径未改。
  - 首轮 turn input 含 `reply_rules` directive：沿用 `bridge/prompts_test.go`。
    `Subscription.ReplyRules` 进 directive 的链路未改。
- 门禁：
  - `make test-boundary-ci` 通过。
  - `make test-unit-ci` 中 `dingconfig`、`bridge` 本特性相关测试全部通过。另有两项失败，与本变更无关：
    - `agent/codex` `TestClose_ForceKillsProcessGroupAfterGracefulTimeout` 在高负载下超时，
      单独 `-count=3` 重跑通过，属偶发；
    - `bridge` `TestL3ReadOnlyDWSShimEnforcesAllowlist` 在基线 `2c0e90c5d` 上同样失败，属本机环境。
  - `make test-integration-ci`：4 项因子进程被 `signal: killed` 或 server 未就绪而失败。
    基线 `2c0e90c5d` 以 `-tags=integration` 复现同样失败，属本机环境：新构建的独立二进制会被系统
    SIGKILL。
  - Web：`pnpm build` 成功，vitest 298/298、`scripts/*.test.mjs` 12/12 通过。本机 pnpm 9
    无法识别 workspace，改用与 CI 一致的 pnpm 10。
  - `make build` 退出码 0。
- 浏览器（独立 data dir，因本机独立二进制被 SIGKILL，改用 `go run ./cmd/cc-stand server`
  监听 `127.0.0.1:8431`）：
  - 两个面板均出现「默认回复规则」文本框，未改动时保存按钮置灰；
  - 输入「  私聊先给结论  」保存后 `config.yaml` 写入 `reply_rules: 私聊先给结论`（已 trim），
    刷新后文本保留、保存按钮回到置灰；
  - 清空保存后出现「私聊默认订阅已更新」，`config.yaml` 不再写出该键；
  - 群 @ 我保存出现「群 @ 我默认订阅已更新」；关闭该面板后文本框与保存按钮置灰，
    文本与 `config.yaml` 中的规则均保留；
  - 切换「跨订阅协作」全局开关正常保存，默认订阅规则不受影响。
- 验证等级：L1。

## 文档同步

实现合入时：

- `AGENTS.md` 设计文档清单加入本文；
- `docs/user-guide/configuration.md`、`README.md`、`skills/cc-stand/references/configuration.md`
  的 `default_subscriptions` 示例补 `reply_rules` 并说明快照语义；
- 本文状态改为「已实现」并补验证记录。
