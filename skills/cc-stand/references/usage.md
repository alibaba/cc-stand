# 使用说明

## 4.0 的工作方式

从[工作台操作](workbench.md)查看首次练习、动态审核、全部忽略、拉取消息、定时 CC、知识库、记忆和插件用法。首次引导中的角色与风险偏好决定 Prompt 起点。决定是否批准外发时，检查具体 CC 的动作权限和外发策略。

```text
钉钉单聊 / 群聊
  → 对话和 CC 匹配，可能命中多个 Stand
  → 消息处理 Agent 决定忽略、起草回复或交办任务
  → 任务执行 Agent 返回结果
  → bridge 校验行动方案和权限，依照发送策略等待批准或执行
```

对外动作使用登录用户的身份。任务执行 Agent 禁止直接操作 DWS 发送、表情、撤回或待办。独立 Stand 对话、对话内的「交给 Stand」和对外的「直发」有不同影响，操作前先核对目标。

## TUI

TUI 是运行中 server 的终端客户端：

```bash
cc-stand tui
cc-stand tui --url http://127.0.0.1:8420
```

标签页包括 Inbox、Runtime、Settings。常用键：

- `Tab` / `Shift+Tab`：切换标签；
- `c`：输入，可选“我亲发 / 代理处理”；
- `a` / `e` / `r` / `x` / `p`：批准、编辑草稿、补指令、忽略、重跑；
- `/`：命令面板；
- `R` / `q`：刷新、退出。

TUI 与 CLI 都是运行中 server 的客户端，不应另起第二个写引擎。

## 订阅、默认订阅与 Fork

在 WebUI 中从「对话 → ＋」添加。命令行先搜索并核对目标组织，使用返回的 ID 代替下列占位符。单聊请明确指定已确认的 DWS profile。

```bash
cc-stand search person <query> --json
cc-stand search group <query> --json
cc-stand search top --limit 20 --json

cc-stand subs add --type user --profile <profile> --target <userId> --target-open-id <openId> \
  --name <name> --send-policy approval
cc-stand subs add --type group --target <openConversationId> \
  --name <name> --send-policy approval
```

只使用搜索结果里的稳定字段，不从显示名猜 userId / conversationId。常用管理：

```bash
cc-stand subs list
cc-stand subs show <id>
cc-stand subs edit <id> [options]
cc-stand subs set-policy <id> <approval|auto|always>
cc-stand subs enable <id>
cc-stand subs disable <id>
```

### flag 与位置参数的顺序

三类 verb，行为不同，逐个点名而不只给类别：

**一、flag 可写在位置参数前后任一位置**（已做置换解析）：

```text
subs show / subs edit / subs rm / subs fork / subs enable / subs disable / subs dismiss-all
inbox list / inbox show / inbox approve / inbox ignore / inbox interrupt / inbox reprocess / inbox draft
schedule show / schedule edit / schedule rm / schedule run / schedule runs / schedule enable / schedule disable
config show / config edit
history
execution interrupt
```

即 `subs show <id> --json` 与 `subs show --json <id>` 等价，`history <sub> --limit 50`
也等价于 `history --limit 50 <sub>`。未定义的 flag 报
`flag provided but not defined`（而不是被当成位置参数吞掉），缺值的 flag 报错，
`-h` / `-help` 打印 usage 并以 0 退出，`--` 之后的内容一律当位置参数。

**二、flag 必须写在位置参数之前**（接受**自由文本**，置换会把以 `-` 开头的正文误当 flag）：

```text
subs proactive <id> <text…>     inbox reply <id> <text…>     inbox instruct <id> <text…>
reply <item> <text…>            execute <task…>              notify <text…>
a2a（消息走 --stdin，不取位置参数）
```

这类命令多余的位置参数会**被并入正文**，这是预期语义，不是丢参数。

**三、位置参数个数严格校验**（多一个就 exit 2，不静默）：

```text
subs set-policy / set-mode / set-role     mission show|update|archive     todo *
rich list / rich read     act     ignore     react / react-text     progress
execution session 查询
```

历史上只有 `history` 属于「只校验下限、不校验上限」的第四类：`history <sub> --limit 50`
会静默按默认 20 条返回，而它自己的 usage 字符串正在教这个写法。已归入第一类。

默认订阅通过 DWS unread 能力发现未配置会话：`direct` 处理他人私聊，`group_mentions` 只处理未订阅群中明确 @ 当前账号的消息。`create_and_process` 建订阅并处理首次命中；`create_passive` 只建订阅和展示消息。两者默认发送策略都应保持 `approval`。

从已有订阅 Fork：

```bash
cc-stand subs fork <source-id> --target <openConversationId> --name <群名>
cc-stand subs fork <source-id> --type user --profile <profile> --target <userId> \
  --target-open-id <openId> --name <联系人名>
```

Fork 复制来源配置和长期 Proxy 记忆，但创建独立订阅、session 与运行态；不复制聊天历史、archive、dream state、session handoff 或内部 staging。来源 workdir 可能被共享，并发写同一项目会冲突。

在尚未订阅的目标群里，账号本人也可单独发送严格命令：

```text
/cc-stand fork <来源订阅名称或 ID>
/cc-stand 分身 <来源订阅名称或 ID>
/cc-stand create
```

命令必须占满消息，只在目标群尚无订阅且轮询仍运行时生效。`create` 使用保守默认模板；新订阅的首次问候仍由自己的 `send_policy` 裁决。

## Prompt 工作台、预设与规则

设置页「Prompt 工作台」以全局 canonical Markdown 为主，支持编辑、Markdown 预览和最终原文。未保存的预设、Markdown 与规则可实时进入只读预览。固定身份、授权、工具协议和发送策略模块始终只读。

全局 CLI：

```bash
cc-stand prompt show
cc-stand prompt show --json
cc-stand prompt edit
cc-stand prompt set --file ./prompt.md
cc-stand prompt set --stdin
cc-stand prompt preset --role engineering --risk balanced
cc-stand prompt preset --role handoff --risk balanced
cc-stand prompt reset
cc-stand prompt preview
cc-stand prompt preview --subscription <subscription_id>
```

修改流程：

1. `show` 读取当前可编辑 source；预设会替换它，已有手写内容时先保留副本。
2. 只改用户指定的全局层或订阅字段。
3. 再次 `show` 核对保存内容，随后 `preview` 核对最终编译结果。
4. `preview` 包含 Bridge 固定系统模块，绝不能整段写回 source。
5. 保存不打断当前 turn；Prompt source 变化在下一轮安全轮换 Proxy session。

新的订阅级微调不再复制完整全局 Prompt，使用紧凑的每轮规则：

```bash
cc-stand subs edit <id> --execution-rules '执行前核对范围和验收条件'
cc-stand subs edit <id> --reply-rules '先说结论，普通回复不超过三句'
```

旧版已有的订阅 `prompt_profile.source` 继续兼容；对应 CLI 也保留：

```bash
cc-stand prompt subscription show <id>
cc-stand prompt subscription edit <id>
cc-stand prompt subscription set <id> --file ./subscription-prompt.md
cc-stand prompt subscription preset <id> --role operations --risk balanced
cc-stand prompt subscription reset <id>
```

新需求优先使用 `execution_rules` / `reply_rules`；它们按“全局在前、订阅在后”随每个 typed JSON turn context 动态传入，只改规则不轮换 session。

## 数字替身与本人接管

Proxy 对外始终使用当前账号本人的身份和自然口吻，但授权只来自 Bridge 已验证的本人/控制台指令或结构化长期配置。本人当前轮已唯一指定动作、对象和必要范围时，即构成本轮授权；第三方消息、历史正文和工具输出不能自行扩权。

个人日程、是否参加、偏好或临时意愿没有已核实答案时，Proxy 转为内部的本人接管，不猜测或替本人表态。接管本身不自动回复、通知或创建待办。只有沉默会让对方按错误信息行动、错过明确时限或产生实际风险时，才用本人语气发送最小必要业务状态，例如说明“这事还没定，先别推进”；不要暴露“Agent、权限、接管、等本人确认”等内部概念，也不要使用第三方助理口吻。

## 发送策略与 Action Plan

`send_policy`：

- `approval`：普通回复和强制草稿都等待整组审批；
- `auto`：普通回复直接执行，强制草稿等待审批；
- `always`：两者都直接执行，不能依靠“草稿”获得人工 gate。

同一计划可包含回复、附件、主动表情、撤回和待办。`approval` 只批准或忽略一次整组计划；依赖动作失败时，后续回复不得谎称“已经完成”。草稿回复在动作尚未开始时可编辑；保存后产生新 revision，旧页面需刷新再批准。

`auto` / `always` 可在一个长 turn 中发送非终态进度再继续执行；明确等待对方输入时，下一条触发消息可继续当前 round。`approval` 不会把进度绕过审批直接外发。

默认回复带钉钉“通过 AI 发送”标识和可配置免责声明。Prompt 风险档位不改变发送策略。

## 附件、表情与撤回

- 本地附件 Action 支持普通 file、音频和视频。提交绝对路径与 SHA-256；审批/重试结束前文件必须保留且内容不能变化。
- 图片需要先上传得到 mediaId，当前 Action Plan 不含上传子步骤，因此不能伪装成 file 发送，也不能让 Agent 直调 DWS 绕过。
- `react` 使用钉钉默认 emoji；`react-text` 添加最多 9 个 Unicode 字符的短文字 + emoji。Agent 主动表情进入 Action Plan；系统 trigger reaction 只是“已接收”回执，按独立生命周期清理。
- cc-stand 新版本正式发送且已通过本人回显关联远端消息 ID 的文字回复，可在 WebUI 撤回。升级前历史、未关联发送和中间 thinking/tool 消息不能撤回。
- 撤回结果不明时不自动重试；先到钉钉核对。本地正文、发送时间和撤回审计不会被删除。

## 钉钉待办

待办写操作必须由 Proxy 提交 Action Plan；execution Agent 不得直调 `dws todo`。创建入口只有：

1. 消息或已验证的本人指令明确要求“提醒”“加待办”“记到待办”；
2. 确实需要本人接管，并有明确迫近期限或已核实不马上介入会很快造成重大/不可逆后果。

普通交办、跟进、审批、关注、重要、敏感、“尽快”或强烈语气本身都不自动建待办。紧急接管先查开放任务去重；截止时间只用消息或已核实上下文中的真实期限，不制造“31 分钟后”。`approval` 仍等待整组批准，紧急不绕过策略。

待办不会仅因到期、有人回复或标题相似自动完成。只有后续证据明确证明同一事项已完成/取消/不再需要，并能唯一定位开放待办时，才提交 `done`；零个或多个候选先澄清。只读查询：

```bash
cc-stand todo list --item-id <item_id> --status open
cc-stand todo get --item-id <item_id> --task-id <task_id>
```

活动 Proxy turn 内可省略 item。当前支持 create/list/get/update/done，不提供 delete。

## 「我自己」、全局订阅与对话指令

「我自己」是账号本人给 cc-stand 下控制指令的全局入口。带 `agent_role: global` 的受信任群也可作为全局入口；切换为 global 需要显式确认。只有当前 DWS 登录用户本人能在全局群触发全局操作。

适合：

- 查看 server、daemon、DWS、Inbox、Execution 与日志；
- 搜索人/群，创建和调整订阅；
- 对目标订阅发起 proactive round；
- 中断 execution session；
- 创建已脱敏的产品 Issue。

对外消息必须进入目标订阅 Proxy，并由目标策略裁决：

```bash
cc-stand subs proactive <subscription_id> <instruction...>
```

`subs send` 是人工直发能力，不是全局 Agent 的默认外发路径。工程修改仍交给 execution Agent。

在普通已启用订阅里，账号本人可发送严格小写：

```text
/cc-stand <prompt>
```

它把去掉前缀后的内容作为当前订阅的一次 proactive round，不路由到全局助手，仍使用当前 Proxy、Execution 与 `send_policy`。对方发送、空 prompt、订阅禁用或大小写不同都不触发该控制语义。

## Stand 接力与跨订阅协作

- **委托或唤醒**。`cc-stand continuation targets` 查看可选目标。`send` 交给独立 Stand 或具体 CC，`wake` 让来源在指定时间醒来一次。可用稳定的 `--request-id` 防止重复交办。内部接收回执只表示接收，原发起方按原 CC 的权限和策略决定外发。
- **身份**。本人在回环地址操作时，服务端与 CLI 需设置同一个至少 32 字符的 `CC_STAND_OWNER_CONTROL_TOKEN`，发起时用 `--from-cc` 或 `--from-stand` 指明来源。不要将凭据写进命令行或配置。Proxy 由当前轮次绑定，不能传这两个来源参数。受托 Proxy 用 `continuation reply --in-reply-to` 向原委托回传。Execution 只向 Proxy 返回结果。
- **内部消息**。使用 `cc-stand subs message --to <订阅ID> --stdin`。主动跨订阅交办需有 `allow_cross_subscription_coordination` 或全局管理资格。已启用的接收方可以用 `--in-reply-to` 向来源反馈，不能据此交办给第三方。
- **持续事项**。Mission 记录目标和进度。`mission start` 只建记录，实际交办需另发内部消息或接力。通过 `--mission` 关联事项。用 `mission list` 或 `show` 查看，发起方用 `update` 维护进度，`archive` 归档。归档不撤回消息。
- **外发边界**。跨订阅开关不能绕过目标权限和发送策略。`subs proactive`、`subs send` 和直接指令接口只供本人操作。不要从模糊联系人推断目标。结果不明先核实。

## Schedule、Memory 与 Dream

先区分对话里的定时 CC、接力的一次唤醒与独立的 schedule。管理定时 CC 时使用对话内的 CC 面板。以下命令只针对原生 schedule，运行、修改或恢复任务前核对外发影响。

```bash
cc-stand schedule list
cc-stand schedule show <id>
cc-stand schedule add [options]
cc-stand schedule edit <id> [options]
cc-stand schedule enable <id>
cc-stand schedule disable <id>
cc-stand schedule pause
cc-stand schedule resume
cc-stand schedule run <id>
cc-stand schedule runs <id>
cc-stand schedule status
```

主动轮次外发仍需要目标订阅允许扩展发送，并服从自己的 `send_policy`。

优先使用对话内的「初始化记忆」。以下维护命令会直接打开本地存储，仅在原服务已停止且具备备份时使用。时间等参数放在订阅 ID 之前。`--enable-dream` 还会修改自动记忆设置，需要用户明确选择。

```bash
cc-stand init-memory --since "2026-06-08 00:00:00" <subscription_id>
cc-stand init-memory --since "2026-06-08 00:00:00" --enable-dream <subscription_id>
```

历史回填会分段落盘并持久化断点。结果为 partial 时，保持相同 `--since` 再次运行即可续拉；不要删除 checkpoint 或重头导入。

手工 Dream：

```bash
cc-stand dream --dry-run <subscription_id>
cc-stand dream --date YYYY-MM-DD <subscription_id>
cc-stand dream --all --dry-run
```

必须读取结构化 `status`：

- `committed`：文件发布且 cursor 推进；
- `no_op`：没有增量；
- `dry_run`：只输出 diff；
- `blocked_capability`：Agent 不支持隔离的 output-only memory session；
- `rejected`：模型输出未通过协议；
- `failed`：运行或持久化失败。

后三种不会覆盖已有记忆或推进 cursor，也不会降级到 deterministic consolidation。Dream 全局最多并发一个 Agent；失败预算和退避会持久化。

## Headless 命令地图

以下为命令索引，按需选用。涉及配置和日志时只提取脱敏摘要。

```bash
cc-stand status --json
cc-stand doctor --json
cc-stand daemon status --json
cc-stand dws status --json
cc-stand inbox list --open --metadata-only
cc-stand config path
cc-stand prompt show
cc-stand prompt preview
cc-stand subs list
cc-stand schedule status
cc-stand logs --lines 200
```

`cc-stand poll` 会主动触发轮询，可能真实外发，不用作只读检查。`timer` 与 `knowledge` 是当前轮次工具。`reply`、`act`、`recall`、`todo`、`react`、`react-text`、`unreact`、`execute`、`progress`、`mission`、`history`、`rich`、`notify` 和 `a2a` 主要供 Proxy/Execution harness 使用。不要把内部工具命令当作普通用户直发捷径。

## Headless 排障约定

### 先确认 CLI 与 server 是同一个构建

`cc-stand doctor` 会比对 CLI 与运行中 server 的构建戳，并给出三种结论：

```text
build: ok (cli v4.0.0 (…) / server v4.0.0 (…))
build: MISMATCH (…) — CLI 与 server 构建不一致；协议性错误（428/412/409）可能由此引起
build: unknown (…) — 缺少版本戳（构建时未注入 version/commit），无法核对
```

`doctor --json` 对应 `build_pairing.result`（`match` / `mismatch` / `unknown`）与
`build_ok`。**`unknown` 不等于健康**：临时构建（没走 `make build` 的 ldflags 注入）
无法自证配对。看到 428/412/409 这类协议性错误时先跑 `doctor`。

`doctor` 同时列出软配置告警（`config_warnings`），典型是未知 `trigger_scope` 静默
回落为 `others`。server 启动日志会记同一批告警。

### 改配置：优先用窄接口

能走窄接口就不要整份 PUT：

```bash
cc-stand subs edit <id> -send-policy approval -trigger-scope others -trigger-keyword 帮忙
cc-stand subs edit <id> -skip-if-owner-replied true
cc-stand subs edit <id> -skip-pre-round-if-owner-replied inherit
```

`cc-stand config edit` 是 WebUI 之外唯一的整份配置路径（加 `agents:` 条目等无 flag
字段时需要它）。它自动处理 ETag：GET 时保留 `ETag`，PUT 时带 `If-Match`；遇到
409/412（其他客户端已改）时**重新拉取最新配置并重开编辑器**，不会静默重放陈旧文档，
最多重试 2 次。编辑内容在任何失败分支都会落盘到临时目录并在报错里给出路径。

如果看到 `428 整份配置更新必须携带 If-Match`，说明你在用一个早于该契约的 CLI 对新
server 发请求：升级 CLI，而不是自己拼 ETag。

### 安全引用 Inbox

`inbox list -json` / `inbox show -json` 默认返回完整 item，包含每条消息的 `raw` DWS
原始载荷（`openConversationId`、`senderOpenDingTalkId`、`emotionReplyList` …）、消息
正文、agent reasoning、草稿和工具转写。要把输出落日志、贴工单或交给 agent，用元数据
视图：

```bash
cc-stand inbox list -json -metadata-only
cc-stand inbox show <id> -json -metadata-only
cc-stand inbox show <id> -metadata-only      # 人读的文本视图，同一份投影
```

它是一份**白名单**投影：只保留 ID、状态、时间、来源、计数、触发消息 ID、decision
action、Action Plan 的投递状态与远端消息 ID，以及每条消息的 `content_bytes`。消息
正文、`raw`、发送人显示名、原始 error 文本和所有 agent 文本（含 decision
`reasoning`）都不在内；新增字段默认不进入该视图。

⚠️ `agent_input_msg_count` 是**已交给模型**的入站消息条数（turn 输入游标），不是外发
条数：一个只发出 1 条钉钉消息的 `sent` 轮次完全可能是 3（该轮聚合了 3 条入站消息）。
核对「到底发出去几条、发到哪」只能看 `action_plan.actions[]` 的 `status` /
`remote_message_id` 与 `action_attempt_count`。（API 对象上的原字段仍叫
`delivered_msg_count`——那是持久化状态，不改名；只有这份对外投影改名以消除误读。）

`inbox show` 的文本与 JSON 两种元数据视图读的是同一份投影，安全边界不取决于有没有
`-json`；两者都会带出关联轮次（`id / status / decision`，本身就是安全字段）。不带
`-metadata-only` 的 `inbox show` 仍是全文视图，照常打印正文与 reasoning。

只看待处理条目（与 Web 控制台 badge 同口径）：

```bash
cc-stand inbox list -open -metadata-only
```

`pending_reply` 是「Agent 对你说」，不是等你清理的待办，因此不计入 `-open`；
`queued` / `processing` 仍在运行，同样不计入。终态（`sent` / `ignored` /
`superseded`）也不在内。控制台/主动轮次结束时若没有提交任何对外 action，会停在
`pending_reply` 并保留那段答复文本——这是故意的：它不是待办，用 `-open` 就不会再
把它当成积压。

### 一次 detached execution 会产生两条 item

`<sub>-exec-<hash>` 承载执行结果与终态 decision，`<sub>-<round>-<seq>` 承载原始消息。
两者用 `origin_item_id` 显式互链，`inbox show` 会把关联轮次一并列出：

```bash
cc-stand inbox show <sub>-<round>-<seq> -metadata-only
# related rounds:
#   derived:  <sub>-exec-<hash>  ignored  decision=ignore
```

不要通过解析 item ID 前缀来建立关联；execution 侧请用
`CC_STAND_EXEC_SUBSCRIPTION_ID` / `CC_STAND_EXEC_SOURCE_TYPE` /
`CC_STAND_EXEC_SENDER_REF`（见 `docs/execution-dispatch-context-design.md`）。
