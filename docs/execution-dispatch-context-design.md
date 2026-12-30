# Execution 派发上下文与轮次互链设计

> 状态：已采纳（2026-09-15）。本文档记录 execution 进程如何获得**受支持**的派发上下文
> （订阅、来源类型、发送人句柄），以及一次 detached execution 产生的多条 inbox item
> 如何互相关联。
>
> 来源：对端工作台 现场交接（P7、P8）。此前这两件事都只能靠解析 item ID
> 前缀这一实现细节完成，属于「静默失效」类风险。

## 背景

一个需要「按发送人授权」的 execution 工作流（例如：只回答当前对话者本人的数据）必须在
agent 侧确定性地知道三件事：任务来自哪个订阅、该订阅是单聊还是群聊、这轮是谁触发的。

改动前，execution 子进程只拿到：

```text
CC_STAND_CONFIG
CC_STAND_ADDR / CC_STAND_BIN
CC_STAND_EXEC_ITEM_ID
CC_STAND_EXEC_ID
CC_STAND_EXEC_SESSION_ID
```

`bridge.ProxySubscriptionEnv`（`CC_STAND_PROXY_SUBSCRIPTION_ID`）虽然出现在同一份
`SetSessionEnv` 列表里，但它以**裸键**形式传入，而 `core.MergeEnv` 对裸键的语义是
**从子进程环境删除它**（这是故意的：owner 权威不得进入 Agent 会话）。所以 execution
侧结构上拿不到订阅 id。

结果是唯一的确定性钩子变成了解析 `CC_STAND_EXEC_ITEM_ID` 的前缀
（`<sub_id>-<round>-<seq>`，或结果轮次的 `<sub_id>-exec-<hash>`）。这是轮次 ID
构造的实现细节，不是契约：ID 形态一旦变化，依赖它的身份链会**静默**断裂——要么全部
拒答，要么更糟，匹配到错误前缀后串号。

同时，一次 `execute --detach` 会产生两条 item：

```text
<sub>-exec-<hash>     承载执行结果与终态 decision
<sub>-<round>-<seq>   承载原始消息，可能停在 pending_reply
```

终态 decision 只挂在 `-exec-` 那条上。运维核对「这轮到底有没有外发」时两个视图互相
矛盾，而把它们关联起来的唯一办法又是解析 ID 前缀。

## 契约：execution 派发上下文

`bridge` 在 `ExternalExecuteStart` 上返回派发上下文，`cc-stand execute` 把它注入
execution 子进程环境。变量名由 `bridge` 侧常量持有（`ExecItemEnv`、`ExecIDEnv`、
`ExecSessionEnv`、`ExecSubscriptionEnv`、`ExecSourceEnv`、`ExecSenderEnv`），CLI 不再
硬编码字符串。

| 变量 | 含义 | 缺省语义 |
|---|---|---|
| `CC_STAND_EXEC_SUBSCRIPTION_ID` | 派发该任务的订阅 id | 空 = server 构建早于本契约 |
| `CC_STAND_EXEC_SOURCE_TYPE` | 订阅来源类型：`user` / `group` | 同上 |
| `CC_STAND_EXEC_SENDER_REF` | 触发本轮的稳定发送人句柄 | 空 = **本轮无法归因到唯一对端**，必须 fail closed |
| `CC_STAND_EXEC_ITEM_ID` | 轮次 item id | 不透明句柄，**不得**再被解析 |

三个变量总是被注入（值为空也注入空串），这样 agent 能区分「本轮无法归因」和
「这个构建不提供该契约」。反过来说，如果三者都为空而 server 又确实在跑，
应当怀疑 CLI 与 server 构建不配对——`cc-stand doctor` 的 build 一致性检查就是为
这类判断存在的。

### 发送人句柄的性质

`Engine.executionSenderRef` 生成，必须同时满足：

1. **稳定**：同一订阅里的同一个人，跨轮次、跨 daemon 重启得到同一个值，因此可以直接
   当绑定表的键。
2. **订阅内作用域且不可逆**：值是 `sha256(subscription_id ‖ 0x00 ‖ sender_id)` 截断
   16 字节（32 个十六进制字符）的摘要，不是 openId。cc-stand 不把通讯录标识交给
   第三方模型；某个订阅的句柄泄漏也推不出另一个订阅的句柄。

   碰撞边界：句柄是按人授权的键，所以宽度按「让碰撞无关紧要」而不是「足够小概率」
   来选。128 位下同一订阅内 50% 碰撞需要 ~2^64 个不同发送人；按现实的 10^4 量级，
   概率在 10^-31 数量级。（8 字节 / 64 位在该规模下已是 ~10^-12，也足够；多出的字节
   不花任何代价——它走环境变量而不是定长字段——而一旦碰撞就是把一个人的授权静默
   绑到另一个人身上。）宽度**故意不可配**：两个部署选不同宽度会为同一个人产生不可
   比对的句柄，比任一宽度本身都糟。
3. **无歧义**：只有当本轮能归因到**唯一**对端发送人时才产出句柄。群聊多发送人、
   聚合窗合并了多人消息、主动/控制台轮次没有对端来消息、消息只有显示昵称没有稳定
   id——这些情况一律返回空。
4. **fail closed**：按人授权的工作流必须把空句柄当作「未知」并拒绝，绝不能当作
   「任何人都行」。

### 为什么只接受 openId，不回退到 userId

`sender_id` 只取 `SenderOpenID`。**企业 userId 不作为回退**，尽管它看上去是合理的
第二选择，原因是这个摘要**无密钥**，而它的盐（subscription_id）是公开的——既随
`CC_STAND_EXEC_SUBSCRIPTION_ID` 一同下发，也出现在轮次 ID 前缀里。于是不可逆性完全
取决于输入空间的熵：

- `openId` 是高熵、跨应用不透明的串，穷举不可行，取摘要确实只是防直接暴露；
- 企业 `userId` 是低熵可枚举空间（工号 / 域账号 / 通讯录 id）。拿到一个句柄加一个
  subscription_id（两者在同一份元数据视图里都可见），对本组织 userId 空间做字典攻击
  即可反查到人。

加宽摘要**不能**解决这件事：截断长度约束的是碰撞概率，不是对可猜测输入的原像搜索。
若确实需要按人绑定到低熵标识，正确做法是换成 HMAC-SHA256 并引入每安装随机密钥
（与 DWS token 同级保管），而不是加长裸摘要。

返回空句柄与本文的 fail-closed 规则一致：无法归因就没有句柄，按人授权必须拒绝而不是
猜。实践上也不付代价——DWS 在单聊与群聊两条路径都会返回 openId，回退只会在异常来源
上触发，而那正是「错的身份比没有身份更糟」的场合。

代价是：只带 userId、不带 openId 的来源产不出句柄。这是有意的取舍，不是遗漏。

本人消息（`isSelfMessage`）永远不作为发送人来源——那是账号本人或同账号的另一个
消费方，不是被授权的对端。

### 与 Proxy 的边界

本契约只加在 execution 侧。Proxy 的结构化 turn context 仍然只暴露本轮别名
`sender_ref`（`sender-1` 形态）与显示昵称，不暴露 openId/userId：Proxy 是模型决策
面，把稳定标识放进去等于让模型参与身份判定。需要按人授权时，正确分层是
**execution 侧查表 + bridge 侧判定**，agent 只拿结论。

### 只读历史权限

轮次 ID 和 execution ID 可能出现在界面上，只能用于定位。本机 bridge 建立执行租约时单独签发随机的
`CC_STAND_EXEC_HISTORY_CAPABILITY`。内部启动结果通过 CLI 传给当前 execution 的环境，detach 沿用
标准输入传递启动数据。它不写入轮次、提示词、一般日志或命令参数。其他 Agent 子进程清除继承值。

`history` 仅向回环地址转交该凭据，禁止重定向。服务逐页核对凭据、活跃租约、轮次、订阅和 CC 归属。
执行结束、服务重启、租约过期或撤权后拒绝。没有凭据的旧进程不得借用本人入口。
凭据只准访问本次执行已获授权的来源，不扩展发送、审批或跨对话权限。

## 契约：轮次互链

`InboxItem.OriginItemID` 是执行结果轮次与进度轮次回指原始轮次的显式链接：

- `newExecutionResultRound` 取 `ResultRoundInput.Event.ItemID`；
- `newExecutionProgressRound` 取 `event.ItemID`，缺失时回退到传入的 origin 快照 id；
- 事件里没有 origin（恢复路径拿不到快照）时留空，**不猜**。

方向选择：只**存储** derived → origin 一个方向，不再往 origin item 上追加一个会随执行
次数增长的列表。反方向的**读取**不依赖 ID 形态：`resolveRelatedRounds` 对同订阅的兄弟
项做一次 `OriginItemID` 反向扇描，就能从 origin 轮次找到它的结果/进度轮次。进度轮次另有
`ExecutionProgressState.RoundIDs` 作为 origin 侧的持久游标，那是 fence 用途，不是展示链接。

因此两个方向都能自证，不需要解析任何 ID 前缀。

`cc-stand inbox show <id>` 会顺着这条链接把同轮的 origin / derived item 一起列出（含各自
状态与 decision action），使「这轮有没有外发」可以从任一条 item 一次问清。解析**只做一次**
（`resolveRelatedRounds`），四种输出共用同一份结果，既不充两套逻辑，也不会因为二次拉取
而与另一种视图不一致：

| 输出 | 字段 |
|---|---|
| 文本视图 | `related rounds:` 段，每行 `direction / id / status / decision=` |
| 文本视图 + `-metadata-only` | 同上，附在白名单投影的文本渲染之后（该视图不含正文，见 `inbox_metadata.go`） |
| `-json` | `related_items: [{id, status, decision_action, direction}]`（附加在原始 API 对象上，其余键逐字不变） |
| `-json -metadata-only` | 同上，位于白名单投影内 |

这是有意的：P8 要回答的问题本来就需要另一条 item，而元数据视图恰恰是为「可安全落日志、
可交给 agent」而生的；只给终端文本会让脚本化路径退回去自己扫兄弟项。`inbox list` 不附
关联项（那是 N 次额外拉取），但每行已带 `origin_item_id`，足以在本地做 join。

### 不变量

- `OriginItemID` 是**附加**字段：不改变任何状态机、投递或幂等语义，存量 item 为空
  属正常，不做迁移。
- 轮次 ID 形态仍然是实现细节。有了 `OriginItemID` 之后，任何新代码都不应再解析
  `-exec-` / `-progress-` / `-<round>-<seq>` 前缀来建立关联；反方向用
  `resolveRelatedRounds` 的 `OriginItemID` 反向扇描，而不是从 ID 反推。

## 失败模式

| 情况 | 行为 |
|---|---|
| server 构建早于本契约 | 三个变量注入为空串；agent 应 fail closed，`doctor` 报 build mismatch |
| 群聊多发送人 | `CC_STAND_EXEC_SENDER_REF` 为空；按人授权的工作流必须拒绝而不是选一个 |
| 主动/控制台轮次 | 同上（没有对端来消息可归因） |
| 消息只有显示昵称 | 同上；显示昵称不是稳定标识，不参与句柄 |
| 来源只报 userId、不报 openId | 句柄为空（按人授权 fail closed）。这是有意取舍：低熵标识取无密钥摘要等于可字典反查，见「为什么只接受 openId」 |
| origin item 已被逐出/归档 | `OriginItemID` 仍写在 derived item 上；`inbox show` 的关联列表只覆盖当前可查范围 |

## 尚未落地：契约对模型不可见

env 已注入，但 `bridge/prompts.go`（执行任务正文的唯一来源）**零命中**这三个变量名。
也就是说契约目前只对写 `execution_rules` 的人可见（本文 + `docs/user-guide/peer-handoff.md`
+ `skills/cc-stand/references/usage.md`），执行代理本身不会被告知它存在，只能靠
`env` 自行发现或由用户在规则里写明。

这是**有意的分期**，不是遗漏：

- 向任务正文/系统提示词加字属于模型可见上下文变更，按
  `docs/agent-interaction-verification.md` 归 **L2**，需要生产 agent adapter 的真实回放
  证据（提示词、结构化决策、事件、错误全部落盘并自动断言）。
- 本仓当前只能稳定提供 L1（确定性单测）。在没有 L2 证据的情况下把契约文本塞进提示词，
  会让一个模型可见变更带着未验证状态进入主干——比「契约暂时只写在文档里」更糟。

因此现阶段的执行代理接入方式是：用户在订阅的 `execution_rules` 里按需引用这三个变量名
（对端 对端工作台 今天就是这么做的，只是从解析 item id 前缀换成读 env）。

**跟进项**：把最小契约说明（三个 env 名 + 空 `SENDER_REF` 表示无法归因、按人授权必须
fail closed）注入 Execution 提示词面，并随该变更提供 L2 回放证据。落地前不要声称
「执行代理已被告知该契约」。

## 涉及文件

- `bridge/engine.go`：`Exec*Env` 常量、`executionSenderRef`、`stableSenderID`、
  `ExternalExecuteStart` 的派发上下文字段。
- `bridge/execution_sessions.go`：`prepareExecutionSessionStart` 填充派发上下文。
- `bridge/types.go`：`InboxItem.OriginItemID`。
- `bridge/worker.go`：结果轮次与进度轮次写入 `OriginItemID`。
- `cmd/cc-stand/action.go`：`executeStartResponse` 与 execution 子进程 env 注入。
- `cmd/cc-stand/inbox_cmd.go`：`inbox show` 的 related rounds 解析与四种输出的分派。
- `cmd/cc-stand/inbox_metadata.go`：白名单投影与它的**文本**渲染
  （`inbox show --metadata-only` 不带 `-json` 时走这条路径）。文本渲染只读投影结果，
  不读 `InboxItem`，因此该视图不可能长出投影已丢弃的字段——全文渲染
  （`renderInboxDetail`）会打印消息正文、发送人显示名、原始 error 串与整个 Decision
  （含 reasoning），这些都不允许出现在一个帮助文本承诺「safe to log」的视图里。
- `docs/peer-handoff-epic.md`：Proxy 通过 `handoff-id` 获取订阅 ID 与稳定请求 ID，
  任务交接不再依赖 Execution 派发上下文。
