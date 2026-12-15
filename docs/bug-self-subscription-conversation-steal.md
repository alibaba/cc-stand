# 自订阅偷绑他人单聊会话 Bug 分析与修复

> 状态：已修复（2026-08-20）。涉及 `bridge` 单聊路由回退匹配与 learned
> conversation ID 提交，相关代码：`bridge/engine.go`
> `subscriptionIndexForConversation` / `subscriptionIndexForActiveConversation`、
> `bridge/poll_cycle.go` `commitLearnedConversationIDs`。

## 问题现象

订阅者与某个同事的单聊消息，全部串进了「我自己」（owner self）订阅；同事自己的
单聊订阅收不到消息，替身还把回复发去了自聊会话。

实际案例：自订阅（owner self）与某位同事的单聊订阅在 config 中出现了**相同的
`conversation_id`**（该同事单聊的 cid），自订阅排在配置最前，于是该单聊的全部
消息都路由到自订阅。

## 根因

三个机制叠加：

1. **回退匹配对自订阅天然歧义**。单聊订阅没有 `conversation_id` 时，路由回退到
   「会话快照里存在 sender == 订阅 target 的消息」。自订阅的 target 是账号本人，
   而本人发出的消息（出站回声）出现在**每一个单聊**里——本人刚回复过的任何单聊
   都能命中自订阅。
2. **learned conversation ID 无唯一性检查**。第一次命中后，
   `ingestProfileConversationForSubscription` 会把该会话的 cid 通过
   `commitLearnedConversationIDs` 永久写进订阅配置，旧实现只检查目标订阅的
   cid 为空，不检查这个 cid 是否已被别的订阅绑定。
3. **conversation_id 匹配按配置顺序先到先得**。`EnsureSelfSubscription` 会把
   自订阅置顶（index 0），且创建时不带 conversation_id。一旦学到错误的 cid，
   自订阅永久优先命中整个会话，真正的对端订阅再也收不到消息。

## 事件时序（真实案例，时间为相对偏移）

```
T+0s    对端发问。自订阅 conversation_id 为空、sender 不匹配本人
        → 正确路由到对端订阅，对端订阅学到 cid。
T+24s   替身自动回复出现在会话快照，sender = 本人。
        下一轮 poll 遍历订阅：自订阅排最前、cid 为空
        → 回退匹配命中「本人消息 sender == 自订阅 target」
        → 错误路由 + 把对端单聊 cid 写进自订阅配置。   ← 污染点
T+100s+ 该单聊所有消息按 conversation_id 命中自订阅；
        本人消息被当成对全局助手说话，回复发去自聊会话。
```

## 修复

### 1. 出站回声不作为对端身份证据（`bridge/engine.go`）

- `singleChatMatchesUserSubscription`：普通单聊订阅的回退匹配跳过**可证明是
  本人发出**的消息；自身份不可用（`classifySelfMessage` 出错或无 selfInfo）时
  保持旧行为，避免路由回归。
- 自订阅（`owner_name` 非空）需要**自聊的正面证据**才能绑定，两个条件同时成立：
  快照中每条消息都可证明是本人发出；**且** Title 非空并包含本人称呼
  （`owner_name` / SelfInfo 姓名 / 花名）。「全量自发」单独不构成证据：本人刚
  开、对端尚未回复的对端单聊就是这个形状，而 listAll 的
  `conversationMessagesList` 报文对 title **没有任何兜底**（对比
  `normalizeUnreadConversation` 需要三层 title 兜底），所以 Title 缺失必须计作
  「无法证明」而不是「无害」。
- `subscriptionIndexForActiveConversation` 同样收紧：`LastMessage` 的 sender
  只有在可证明不是本人时才作为证据；自订阅完全不通过 sender 匹配，只认解析出
  的会话身份（`Source` 字段）。

### 2. learned conversation ID 唯一性围栏（`bridge/poll_cycle.go`）

`commitLearnedConversationIDs` 在提交前收集所有订阅已占用的会话身份
（user 订阅的 `Source.ConversationID` + group 订阅的 `Source.Target`），
待学习的 cid 已被占用时拒绝提交并打 `slog.Warn`。同批学习内部也去重。
即使路由侧再出现误命中，错误绑定也不会持久化，下一轮仍可被正确订阅认领。

## 不变量

1. 本人发出的消息永远不能作为「这个单聊属于哪个对端」的身份证据。
2. 自订阅只能绑定自聊会话；绑定需要正面证据 = 全量自发消息 **且** 标题命中本人称呼。
   无法证明时一律不绑定。
3. 一个 conversation_id 至多被一个订阅持有；learned 提交是唯一性围栏的
   执行点，用户手动保存的值不受影响（learn 只填空值）。
4. 自身份不可用时，普通订阅回退匹配保持旧语义（可用性优先）；自订阅则
   拒绝绑定（正确性优先，自订阅本就依赖自身份工作）。

## 取舍

自订阅在无 Title 快照下会多等几轮才学到 `conversation_id`，这是有意为之：
错绑他人会话是**不可逆的配置污染**（需人工修复，且期间对端订阅收不到消息、
回复还发错地方），而自订阅暂时没有 cid 只是功能延迟，下一个带 Title 的快照
就会补上。

## 残留边界

- 已被污染的存量配置需要人工修复：把自订阅的 `conversation_id` 改回真实
  自聊 cid（或清空重学）。
- 标题匹配用**完全相等**，不是子串包含。子串包含曾被当作可接受的残留边界，理由是
  「全量自发仍需同时成立，两层不会同时失效」—— 这个理由是错的：本人刚开、对端
  尚未回复的对端单聊本身就是「全量自发」，第一层必然通过，此时只要对端姓名包含
  本人称呼（如本人「张三」、对端「张三丰」），第二层也通过，两层恰好在这个守卫
  要拦的形状上同时失效。改为完全相等后代价是：带装饰的自聊标题（若存在）会多等
  几轮才绑定，符合本节既有取舍 —— 晚绑是功能延迟，错绑是不可逆污染。

## 回归测试

`bridge/single_chat_routing_test.go`：

- `TestSingleChatFallbackIgnoresOwnerEchoInPeerChat`：含本人回声的对端单聊
  路由到对端订阅；仅剩本人回声 + 对端标题的快照不绑定任何订阅。
- `TestSelfSubscriptionStillMatchesPureSelfChat`：带标题的纯自聊绑定自订阅；
  SelfInfo 无显示名时仅凭 `owner_name` 也能识别。
- `TestSelfSubscriptionRefusesUntitledSnapshot`：无 Title 的「全量自发」快照
  一律不绑定 —— 对端单聊（防盗绑）和自聊（取舍代价）两个子用例都钉住。
- `TestSelfSubscriptionRefusesPeerTitledOwnerBurst`：原始污染形状（对端标题 +
  只剩本人消息）不绑定。
- `TestSelfSubscriptionRefusesPeerTitleContainingOwnerName`：对端姓名包含本人称呼
  （「订阅者本人的同事」）+ 只剩本人消息不绑定；标题与本人称呼完全相等的自聊仍绑定。
- `TestActiveConversationFallbackIgnoresOwnerEcho`：ActiveConversation 路径
  同样忽略本人 LastMessage。
- `TestCommitLearnedConversationIDsRejectsDuplicate`：重复 cid 拒绝提交，
  新 cid 正常提交。

## 相关但不同的故障

本文处理的是自订阅**偷绑他人会话**（一个 conversation_id 被两条订阅持有）。
自订阅持久化还会写出**重复 subscription id**（一个 ID 被两条订阅持有），成因
是保 ID 窄增量叠加 discovery 不可用时的 profile 闸漏认亲，见
[`bug-self-subscription-duplicate-id.md`](./bug-self-subscription-duplicate-id.md)。
两者共同提醒：`EnsureSelfSubscription` 置顶与认亲的判据必须同时看路由身份和
存储 ID，单看其中一个都会误判。
