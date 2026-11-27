# 全局助手统一内部消息入口验证

本文保留入口收敛阶段的历史验证结果。后续主动/被动权限语义与最终动作回传修复的当前结论，
见 [9 月 11 日 Prompt 修复验证](coordination-prompt-fix-2026-09-11.md)；不要把本记录中的早期
双开关场景说明当作当前被动回复的权限要求。

基线：`0281e405f`。本次全局助手与普通订阅统一使用 `subs message`；简单通知和单次问答
无需 Mission，持续事项可关联 Mission。没有增加 `--temporary`、`mission report` 或创建即投递。
风险等级为 L3：权限及模型选路变化可能间接影响目标订阅的外发。

## 场景与工程验证

合成场景覆盖：

- 管理员在双方协作开关关闭时交办，接收方沿原消息或管理员发起的 Mission 回传。
- 回传授权不扩展到第三个订阅，不修改保存的开关。
- 管理员授权事实持久化后可恢复；角色撤销、订阅路由改绑在提交、执行和 Action Plan claim
  再次检查。配置升权不提升旧普通 Turn，也不追溯授予旧普通请求管理员权限。
- 普通与全局 Proxy 都不能使用 proactive、send、控制台指令、轮次补充/直发和 Execution
  续接指令。去掉身份头也不能在活动全局 Turn 期间获得本人控制权限。
- 本人凭据和同源控制台继续可用；全局助手的配置、审批和调度管理保留原管理权限。
- 接收管理员消息的普通订阅在新消息到来时重新进入 Turn，不原地 steer 过期 revision。
- 配置面板显示管理员权限提示，恢复普通角色后保留原来的关闭设置，不隐式提交配置变更。

加入回归后、修改实现前，以下两个场景失败：管理员发送返回
`cross_subscription_messages_disabled`，全局 Prompt 仍推荐一次性 proactive。

```sh
go test ./bridge -run '^TestGlobalSubscriptionMessage(DelegationAndScopedReplies|PromptAndProjection)$' -count=1
```

修复后的定向回归通过：bridge 1.813s、CLI 1.127s、dingconfig 1.477s。

```sh
go test ./bridge ./cmd/cc-stand ./dingconfig \
  -run 'GlobalSubscriptionMessage|GlobalProxyConversation|ConversationControlCLI|ProactiveServerAuthorization|SubscriptionControlRejects|CrossSubscriptionCoordination' -count=1
go test -race ./bridge ./cmd/cc-stand ./dingconfig \
  -run 'GlobalSubscriptionMessage|GlobalProxyConversation|ConversationControlCLI|MissionRecord|SubscriptionMessage|ProactiveServerAuthorization|SubscriptionControlRejects|CrossSubscriptionCoordination' -count=1
make test-boundary-ci
make test-integration-ci
make test-vet-ci
make build
```

race 三包通过（bridge 21.857s）；边界、进程集成（4.392s）、vet 和 Web/Go 构建通过。
日志分别保存在 `/tmp/cc-stand-global-final-regression.log`、`/tmp/cc-stand-global-race.log`、
`/tmp/cc-stand-global-integration.log`、`/tmp/cc-stand-global-vet.log`。

配置面板 7 项组件测试通过（3.25s），其中新增管理员提示及角色撤销后保存值恢复的回归；
随后重新执行 `make build`，Web 和嵌入资源的 Go 构建通过。

```sh
cd web
npx vitest run src/components/inspector/subscription-inspector.test.tsx
```

日志：`/tmp/cc-stand-global-web-tests.log`、`/tmp/cc-stand-global-final-build.log`。

## 完整单测的首次失败与隔离重跑

`make test-unit-ci` 首次未全绿，bridge 436.968s，仅已有测试
`TestL3ReadOnlyDWSShimEnforcesAllowlist` 失败：allowlisted read 的子进程退出码为 -1，输出为空。
其他产品包通过。这是使用假 DWS 的确定性隔离屏障测试，不是真实钉钉 L3。

未修改该测试及 shim，随后原样单独重跑通过（测试 1.03s、包 1.692s）：

```sh
go test ./bridge -run '^TestL3ReadOnlyDWSShimEnforcesAllowlist$' -count=1 -v
```

保留首次失败，不将隔离通过等同于整套测试首次全绿。日志：
`/tmp/cc-stand-global-unit.log`、`/tmp/cc-stand-global-shim-rerun.log`。

## L2：9 月 10 日启动阻塞，9 月 11 日原回放通过

新增 opt-in 回放通过生产 Codex adapter（exec、gpt-5.5、low）、实际 Prompt、CLI、HTTP 和 Store，
分别安排简单问答、Mission 核验各三个 Turn。自动断言消息方向、数量、事实回传、事项关联、摘要
更新与归档、终态关闭、不循环确认、不外发及不修改协作开关。只使用合成订阅和 fake DWS，复用
现有 Darwin 进程 sandbox。CLI 地址和数据目录显式固定到临时服务，运行模型前先检查 CLI 路由。

```sh
CC_STAND_MODEL_REPLAY=1 \
CC_STAND_MODEL_REPLAY_OUT=/tmp/cc-stand-global-l2 \
go test ./bridge -run '^TestGlobalSubscriptionMessagesModelReplay$' -count=1 -v
```

可用 `CC_STAND_MODEL_REPLAY_BIN` 指定由当前源码构建的 CLI；默认使用仓库 `./cc-stand`。

首次真实模型运行未通过：两个发起 Turn 均停留在 `pending_reply`；实际选择了 `subs message`
或 `mission start`，但 CLI 子进程多次退出 137，未完成闭环。模型没有使用 proactive/send。
证据保存在 `/tmp/cc-stand-global-l2.hixwpJ/`，含两轮实际 Prompt、工具事件和失败状态。

随后修正回放配置的全局群名称，并显式固定 `CC_STAND_ADDR`，避免配置校验失败时回落到
默认地址。增加预检后，两个场景都在 CLI 启动阶段以 `signal: killed` 终止，没有继续消耗模型
轮次。日志：`/tmp/cc-stand-global-l2-routed-20260910.log`。

独立执行当前构建产物的 `version` 也退出 137，磁盘签名校验通过。将未修改的基线 `0281e405f`
导出到临时目录后重新构建，`version` 同样退出 137；Go 1.26.5 和仓库声明的 Go 1.25.0 构建均
遇到该现象。已安装的旧版本可正常输出版本。这说明启动失败不依赖本次源码变更，尚未确定
本机终止新二进制的具体原因；没有关闭 OS 安全检查或放宽回放隔离。

9 月 10 日的 L2 状态为 **未通过，受 CLI 启动阻塞**。当日未执行真实钉钉 L3，未更新运行中的
服务、修改真实订阅开关或发送验证消息。以上首次失败记录保留。

9 月 11 日，同一仓库构建产物可以正常执行 `version`，未重建二进制、未修改 OS 安全设置。
原因尚未确定，不能据此宣称系统终止问题已修复。显式隔离地址的原回放完整通过：

```sh
CC_STAND_MODEL_REPLAY=1 \
CC_STAND_MODEL_REPLAY_OUT=/tmp/cc-stand-global-l2-20260911 \
go test ./bridge -run '^TestGlobalSubscriptionMessagesModelReplay$' -count=1 -v
```

简单问答 97.87s、Mission 52.95s，六轮全部通过，总测试 150.82s。两个场景各产生两条内部消息，
简单问答零 Mission，持续事项一条 Mission，结果更新并归档；协作开关保持关闭，没有确认循环、
外发动作或真实 DWS 写入。证据为上述目录内的六份 Turn 记录和两份 manifest，日志为
`/tmp/cc-stand-global-l2-20260911.log`。仍属于合成场景与 fake DWS 的 L2。

## 9 月 11 日：独立运行实例的四种协作验收

按用户要求启动当前源码的独立 server，监听 `127.0.0.1:18420`，使用生产 Web、CLI、Codex exec
adapter 与 gpt-5.5/low。真实 HTTP/worker 自行唤醒、串行处理并将消息和事项写入 SQLite，
没有测试程序手动调度接收轮次。测试从控制台本人指令入口进入，使用独立工作目录和明确标识的
验收内容；复用三条选定订阅的路由，不加载其历史记忆，不启动轮询或定时任务。

| 场景 | 保存的协作开关 | 内部消息 | 新建 Mission | 结果 |
| --- | --- | --- | --- | --- |
| 普通订阅临时问答 | 双方开启 | 2 | 0 | 询问、回传 24/24 通过、接收后结束 |
| 普通订阅持续事项 | 双方开启 | 4 | 1 | 先核验兼容测试，再核验回滚；更新进展并归档 |
| 全局助手临时问答 | 双方关闭 | 2 | 0 | 管理员交办、普通订阅沿原请求回传 |
| 全局助手持续事项 | 双方关闭 | 4 | 1 | 两步核验均沿同一 Mission 往返、更新并归档 |

自动检查消息数量、方向、关联 ID、内部消息终态、两个参与者、验收进展、归档时间，以及外发
Action Plan/attempt 为零。没有修改关闭的开关来使全局场景通过。S1 的控制台发起轮按默认
`console_origin` 直接输出，保留为 `pending_reply`；两条内部消息均 `ignored`，没有发送或审批
动作。其余三个场景另明确要求本人指令轮也标记无需回复，所有轮次均 `ignored`。

浏览器实际打开普通和全局事项详情，确认顶部关联事项、已归档摘要、两个参与订阅和四条往来
可见；不是用手工构造的页面数据替代后端结果。归档事项通过 `?mission=<id>` 查看，默认无活动
事项时顶部整栏仍隐藏。运行实例保留，供用户打开验收页面。

在活动全局 Turn 期间，真实 HTTP 的 proactive/send/console agent、轮次 instruction/reply、
Execution command、owner Mission start 七个入口，分别携带 Proxy 头和省略身份头测试，共
14 个请求全部返回 403。再验证关闭开关的普通接收方不能向第三方或管理员另发无关联请求，
两个请求均返回 `cross_subscription_messages_disabled`。正常交办/回传与拒绝请求并行发生，
没有额外创建负例消息。更细的旧 Turn 升权、路由/角色撤销、恢复和 Action claim 边界仍以
上面的确定性及 race 证据为准，不把所有负例都称为真实模型执行。

验收脚本、原始运行快照和逐项断言在 `/tmp/cc-stand-coordination-acceptance-20260911/`。
这些本地文件含实际路由和本机路径，不提交到仓库。前四个场景没有真实外部写入，单独看并不
构成钉钉 L3；外部链路结果另行记录。

## 9 月 11 日：本人单聊真实发送与回传（L3 通过）

用户明确要求 L3 后，在上述 L2 通过的基础上，增加一个仅指向本人单聊的验收接收订阅。
全局助手建立 Mission、用 `subs message --mission` 交办；接收方使用生产 `reply --continue`
取得 `sent` 回执，再以 `subs message --mission --in-reply-to` 回传，发起方更新进展并归档。
普通接收方保存的协作开关为 false，发送策略为 auto；全局助手本身为 approval。

Agent 仍处于既有 Darwin 进程 sandbox，不能直接执行真实 DWS。server 的 DWS 包装只允许
指定本人 endpoint、组织与完整正文的一次发送；以独占创建的 claim 文件阻止第二次发送。
本机官方 DWS CLI 执行发送和独立回读，没有复制或读取认证文件。正文与收件目标的限制只属于
验收隔离，不更改产品授权和发送检查。

保留三次尝试的真实结果：

1. 首次验证正文含 `Mission` 内部术语，`reply --continue` 未完成操作，随后显式 Action Plan
   返回 `internal_metadata_in_visible_content`。接收方回传失败；DWS 写入和回读匹配数均为零。
2. 将正文改为普通收件消息后，验收脚本只改了兼容 `rules` 字段，生效的 `reply_rules` 仍限定
   旧标记。Agent 正确拒绝并回传未发送，DWS 写入和回读匹配数仍为零。修正验收脚本涉及的生效
   字段并回读确认；没有修改产品代码、放宽检查或删除失败事项。
3. 第三次成功。标记为 `CC-COOP-L3-20260911-1000`，正文为
   `这是一条发给我自己的验收消息，收到后无需回复。`（包含前置方括号标记）。

最终自动断言：一次真实 DWS send、一个本地 `sent` attempt、两条同 Mission 的内部消息，
三个轮次为 `ignored / sent / ignored`。独立 DWS 回读恰好一条标记消息，正文完整匹配；正文
SHA256 与本地 outbound_content_hash 均为
`530f4ea09208f76134833443a4e8113f24d61d5698630552d8dda7f7398bcd7f`。
Mission 进展明确记录已发送并已归档。浏览器打开详情，确认真实发送状态、内部回传和结果摘要
同时可见，接收方页面也保留对应发送动作。

本地有 delivery UUID 和 remote task ID，但没有 remote message ID。通过唯一标记、时间窗和
完整正文核对下游，不声称本地/远端消息 ID 一一对应或端到端 exactly-once。

为避免正式运行实例处理本人测试回显，只将正式本人订阅的 `trigger_scope` 暂时从 all 改为
others，发送策略一直保持 auto。每次尝试均在 finally 中读取最新订阅、只恢复该字段并回读确认；
最终为 all/auto，正式本人订阅没有因成功标记产生额外 Agent 轮次。正式 server 仍为
`v2.6.0 / dfbfffbb`，没有部署开发版或重启该服务。

收尾还在独立运行实例验证了三个负例：撤销全局角色后不能新发请求、旧管理员请求不能再授权
关闭开关的接收方回传、管理员不能唤醒停用订阅。均在落盘前拒绝，没有产生新轮次，角色与启用
状态已恢复。合计 19 个真实 HTTP 负例通过。

本轮 L3 范围是控制台本人指令 → 生产 Codex exec/gpt-5.5 → 内部交办 → 本人单聊一次真实出站
→ 内部回传 → Mission 更新归档，不包含真实 DWS 入站轮询、Qoder/其他 provider、群聊发送或
approval/unknown 的真实故障注入；后两者保留既有确定性/race 证据。

脱敏结果为验收目录的 `evidence/l3-proof.json`，含两次发送前失败的原始记录、最终工具事件和
匹配的 DWS 回读均另行保留。`evidence/agent-commands.md` 汇集四种协作场景及成功 L3 中 Agent
实际执行的命令；这些命令依赖运行中的 Proxy Turn 身份，不是匿名终端的发送授权。
