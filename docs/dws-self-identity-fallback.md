# DWS Self Identity Fallback 设计

## 2026-09-15：扫描、触发与身份修复使用同一个 profile tag

v2.6.1 的 `5f0d99e44` 将单组织显式 primary selector 也归一为 `""`，但 conversation
scan 仍把空 tag 当成缺省值，重新填入订阅的 corpId。普通账号因此也会出现 history 有
消息而 Inbox 没有 turn：身份探测复用了 `self_info`，扫描却按 corpId 查空的
`profile_self_info`。在同一合成场景中，父提交 `99a6d3b70` 可触发，`5f0d99e44` 不可
触发；仅恢复旧归一函数即可恢复，确认了引入点。旧扫描代码是此前已存在的隐患。

修复遵守以下边界：

- 订阅 `source.profile` 是 DWS 请求的组织 selector，配置继续保存显式组织。
  `FetchHistoryPages` 先解析并固定请求 selector，再为每一页消息写入可信 tag；主组织
  为 `""`、次组织为 corpId。wire payload 自带的 profile 不参与判定。
- conversation scan 消费这份 tag，不能把空 tag 再补成订阅 selector。未读、定时补扫、
  list-all 和 list-mentions 共用这一出口；旧群改绑后重新按更新后的 source 拉取、打标。
- `selfInfoForProfile` 用 adapter 已发现的绑定解析身份缓存键。已确认的主组织 corpId
  及无歧义别名与空 tag 共用 `self_info`；次组织只用自己的缓存。该读取不调用 DWS。
  discovery 暂时失败保留已有绑定；冷启动尚未确认的组织、歧义别名、关闭 discovery 的
  显式 profiles 模式均不能凭空获得主账号身份。
- 未读指纹、会话扫描调度、退避和限流使用归一后的 tag，与周期补扫一致，避免为同一
  主组织维护空串和 corpId 两套状态键。

状态归属没有新增：绑定属于 adapter 的 discovery cache，身份仍属于现有 SQLite KV
及 Engine 身份缓存，扫描进度仍由既有 cursor 管理。不写重复主账号映射，不清空订阅
profile，不重置 Seen/cursor，也不自动重放之前漏触发的消息。人工填写和自动补全成功后，
下一条符合订阅规则的入站消息使用同一身份；重启后重新发现组织并复用持久化身份。
启动时 `DetectSelf` 仍会通过 `replaceProfileSelfInfo` 清理重复的主组织 corpId 键以及
已退出的次组织身份。主组织只有 `self_info` 一份权威身份；清理重复键不能影响显式
primary 的读取和后续触发，不能用永久保留所有旧组织键代替正确的身份归一。
真实跨组织未授权仍是独立错误，不通过主账号身份回落绕过组织隔离。

回归入口为 `TestProfileIngressPollOnce`：从生产 `PollOnce` 经假 DWS 的原始响应进入
history、worker、Inbox 和替身 proxy，断言消息 tag、真实入站来源、触发 message ID、
去重及发送策略。另覆盖 discovery 失败、人工/自动补全后入站及 SQLite 重启后的新消息。
重启用例先注入重复主组织和已退出组织键，再执行生产 `DetectSelf`，在 get-self 报错时
分别复用手填身份或从两个未读单聊补全身份；断言旧键已清理、显式 primary/别名仍能
读取主身份、已退出组织不能借用主身份，最后确认新消息创建真实 Inbox 且旧消息不重放。
L2 的 `TestProfileIngressModelReplay` 复用其中普通单聊、公共账号群聊和缺身份真实提及
三种输入，走生产 Codex adapter 与内部 API，只允许审批草稿；其他路由组合由 L1 验证。
此变更按 L3 风险对待；真实钉钉发送或 @ 链路验证须另有授权，不能把假 DWS 回放报告为 L3。

## 2026-09：公共账号的检测、自动补全与人工兜底

公共账号可以读取和发送消息，但通讯录 get-self 可能不支持该账号。身份接口失败不等于
消息能力不可用。单组织的显式 primary selector 必须与 legacy 空 tag 使用同一份身份；
配置仍保存显式组织，次组织身份不能回退到主账号。

自动补全先复用当前 profile 的持久身份；没有可比较 ID 时，get-self 的未读 fallback 在
有界预算内读取最多四个服务端明确标记为单聊的会话，每个最多二十条消息。只有至少两个
不同单聊都观察到两名发送者、且各会话发送者集合的交集唯一时，才能把该共同参与者认作
本人。群聊、单向消息、单个会话、相同参与者重复会话和互相冲突的证据均不能建立身份。
不按姓名、会话标题或“最近一条消息的发送者”猜本人；不保存原始消息作为诊断证据。
OpenID 只在同一 profile 内比较；跨会话 ID 不稳定时自动补全会失败，由手填兜底。

身份来源保存在 SelfInfo.source（dws / conversations / manual），次组织身份单独持久化。
PUBLIC-ACCOUNT 是兼容输入，不作为可比较工号；只有该值、姓名或花名不能说明身份已就绪。
手填入口接受明确的 profile 与 open_id，不要求公共账号有工号。身份保存失败不宣称成功；
探测失败不清除已有有效缓存，账号 OpenID 冲突时不拼接旧身份字段。

doctor 与修复结果分开报告 profile 数、已解析身份数和逐 profile 的身份来源/状态。修复
遇到身份能力缺失时返回结构化待补全结果，在同一弹窗给出说明及手填入口，而不是把所有
问题归因为登录失败。身份缺失不阻止后续订阅组织修复。

触发规则：有可比较身份时仍严格执行 others / me；无身份但 DWS list-mentions 已确认
“@我”时，others 允许该消息进入 proxy，仍走原审批/发送策略和回显/重复过滤。me 不能靠
mention 证明本人发送。账号身份缺失与消息缺少发送者 ID 分别处理；已知账号但发送者
证据不足时，不能借真实提及绕过原本人过滤。普通文本 @、缺姓名以及任意自称本人不能获得同样的例外。此变更
不回放历史、不重置 Seen/cursor，也不引入身份阻塞消息的持久重放队列。

验证等级 L3：L1 覆盖单/多组织归一、自动补全正反例及预算、缓存重启、手填、状态提示、
真实 mention 与普通消息、自消息和重复摄取；L2 使用同一合成场景走生产 adapter 与隔离
DWS；L3 需在授权的测试会话验证真实 @ 到 proxy/审批链路，不能用 console reply 代替。

## 背景

cc-stand 的 `classifySelfMessage`(`bridge/engine.go`) 需要当前用户的
`openDingTalkId` 来判断一条消息是不是自己发的(避免回显重复处理)。这个身份
来自 `dingtalkdws.Adapter.GetSelf()`,底层调 `dws contact user get-self`。

2026 年 Q2 起,部分组织(实习生/外包/非正式组织)的 `get-self` 接口开始返回
`business error: success=false`(组织未开启 CLI 数据访问权限),导致:

- `DetectSelf()` 拿不到身份 → `e.selfInfo` 为空
- 每条群消息进来都报 `self identity missing user/open id`(`engine.go:564`)
- `worker.go:74` 把所有群消息 skip trigger → **agent 完全不工作**

本设计描述 GetSelf 失败时的 fallback 链路 + 用户手动 override 自救机制。

## 不变量

1. **`e.selfInfo` 只能被"非空且可信"的数据覆盖**。GetSelf fallback 返回的空
   SelfInfo 不能污染缓存(否则 override 数据会被清空)。
2. **openDingTalkId 必须是本会话语境的**。aisearch 返回的 openId 可能是
   per-conversation 或索引不准,跨会话用时拉不到消息;cid fallback 从本会话
   消息反推的 openId 才可靠。
3. **override 端点必须有安全防护**。本机 HTTP 无鉴权时,同机任意进程可 POST
   伪造身份,需要 user_id 正则 + Origin 同源 + 速率限制。

## 状态归属

| 状态 | 位置 | 谁写 | 谁读 |
|------|------|------|------|
| `e.selfInfo` | `Engine.selfInfo` (内存) | `SetSelfInfo` (合并写入) | `classifySelfMessage`, `SelfInfo()`, `handleDWSStatus`, proxy prompt 身份上下文 |
| 持久化 selfInfo | `store.SetSelfInfo` | `SetSelfInfo` 同步写入 | 启动时 `selfInfoFromConfig` + store 加载 |
| 「我自己」订阅 | `dingconfig.Config.Subscriptions` | `EnsureSelfSubscription` | sidebar、poll、global agent |
| `SelfDegraded` | `DWSStatusResponse` (per-request) | `dwsStatus` 每次 GetSelf 后设 | 前端 `needsOverride` 判断 |
| 次组织身份 | `profile_self_info` SQLite KV + Engine map | 自动补全或人工保存，先落盘后发布 | scoped trigger、本人识别、状态检查 |
| 人工保存额度 | `Server.overrideProfiles`（内存，主账号兼容 `overrideUsed`） | 按 profile claim，失败回滚 | 同进程每账号一次 |

## Fallback 链路

### GetSelf fallback(认证验证)

`platform/dingtalkdws/dws.go:GetSelf`:

```text
contact user get-self
  ├─ 成功 → 解析 SelfInfo,返回 (*SelfInfo, nil)
  └─ 失败 → fallback: chat message list-unread-conversations
      ├─ success=true + conversations 是数组 → 有界读取单聊消息
      │    ├─ 至少两个不同双向单聊的参与者交集唯一 → 返回自动补全身份
      │    └─ 无充分证据 → 返回 (nil, nil)，保留既有缓存
      └─ 失败 → 返回 (nil, err)
```

返回 `(nil, nil)` 表示"认证 OK 但身份未知"。调用方据此标记 `SelfDegraded`,
不写缓存(保留已有 override 数据)。

### resolveUnreadDirectConversations cid fallback(对方身份反推)

`platform/dingtalkdws/dws.go:resolveUnreadDirectConversations`:

```text
对每个置顶/未读 singleChat 会话(conv.Source.Target 和 TargetOpenID 任一为空):
  0. 每批先从当前 profile 缓存取本人 openDingTalkId；无缓存才限时 GetSelf
  1. 先 cid fallback: lookupPeerOpenIDByCID(conv.ID, conv.Title, selfOpenID)
     a. 首选 chat +chat-messages --conversation-id <cid> --limit 5(DWS 1.0.57/1.0.58 支持)
        ├─ 按 cid 精确过滤,出参 messages[] 的 senderId 即 openDingTalkId
        ├─ 排除 senderId == selfOpenID 的消息,取对方 senderId
        └─ 拿不到自身身份(selfOpenID 为空)时谨慎跳过此路径,不猜身份
     b. 兜底 search-advanced --conversation-ids <cid> 拉本会话消息
        ├─ 二次过滤 openConversationId == cid(search-advanced 不一定按 cid 过滤)
        └─ 找 sender == title 的消息 → 取 senderOpenDingTalkId(本会话语境)
     c. 成功 → 填 conv.Source.TargetOpenID(覆盖 aisearch 的错值)
  2. cid fallback 失败 → SearchPeople(title)
     ├─ aisearch search → 搜到则填 UserID + OpenDingTalkID
     └─ 纯数字 keyword → lookupContactByUserID(list-direct + conversation-info 反推)
```

**为什么首选 chat-messages**:DWS 1.0.58 下 search-advanced 会扫几十页全局消息流
(实测 28.6s 且可能 0 命中),基本失效;chat-messages 按 cid 精确过滤、只拉 5 条,
快且准。search-advanced 保留作兜底(旧 DWS 版本、chat-messages 无对方消息等场景)。

**独立超时**:链路上每次 DWS 调用(get-self、chat-messages、search-advanced、
SearchPeople/aisearch)各套 `searchResolveTimeout`(默认 4s,
`Adapter.SearchResolveTimeout` 可覆盖),超时即放弃该路径,不拖垮轮询
(F1 issue #694784:aisearch 曾用裸 poll-cycle ctx,hang 住即吃光轮询预算)。

**cid fallback 优先级高于 aisearch**:即使 aisearch 搜到返回 openId,也用 cid
fallback 的覆盖(aisearch 的 openId 曾导致小陟订阅拉不到消息——per-conversation
或索引不准)。

### LookupSelfByUserID(用户手动 override)

`platform/dingtalkdws/dws.go:LookupSelfByUserID`:

```text
用户填自己工号 → findSingleChat(从置顶/未读找 singleChat=true 的会话)
  → search-advanced 拉本会话消息
  → 找 sender != title 的消息(当前用户发的)
  → 取 senderOpenDingTalkId 作 SelfInfo.OpenID
  → SelfInfo.UserID = 用户填的工号(仅展示,不参与反推)
```

`userID` 不参与 OpenID 反推链路,填错不影响反推结果；但下游也会用 UserID
识别自己的消息和构造自订阅，因此有真实工号时仍应准确填写。

### open_id 手填（公共账号与反推失败兜底）

`handleSelfOverride` 接受可选的 `profile`、`open_id` 和 `name` 字段。显式 profile 必须经 DWS 确认，主组织 selector 归一到主账号缓存。**提供 `open_id` 时跳过
`LookupSelfByUserID` 反推，直接以该值构造 `SelfInfo`**（`UserID` 可为空、
`OpenID`=传入值；`name` 提供时去掉首尾空白写入 `Name`，未提供时 `Name/Nick`
保持为空），适用于反推链路全部失败的
兜底场景：公共账号无工号、用户无置顶/未读单聊、在所有单聊都没发过消息、
或同名 collision。提供 `open_id` 时 `user_id` 可省略。

```text
POST /api/self/override  {"open_id":"<openDingTalkId>","name":"<可选账号名称>"}
  → 跳过 findSingleChat / search-advanced
  → SelfInfo{UserID, OpenID, Name=trim(name), Nick=""}
  → SetSelfInfo 持久化
  → 身份 prompt 上下文变化时丢弃 live proxy runtime；旧 session 由 prompt hash 隔离
  → EnsureSelfSubscription 立即创建/修复「我自己」订阅（未知姓名显示为「我」）
  → Broadcast self_info_updated + subscriptions_changed
```

Web 一键修复弹窗、设置页和首次引导页复用同一逐组织工号反推与 `openDingTalkId` 直填入口；直填时可选填
账号名称。TUI 暂只提供工号反推。脚本也可直接调用 API。`open_id` 同样受
`overrideUsed` 速率限制和 Origin 同源校验约束。`name` 不能单独建立身份，只在同时提供
`open_id` 时作为展示名称使用；只传 `user_id` 的反推路径仍以 DWS 返回姓名为准。

### Prompt 与自消息展示链路

- `selfNick()` 只返回 DWS 已核验的 `Nick/Name`；历史版本持久化的
  `"(manual, please verify)"` 和自订阅标记「我」都不是人名，不能注入 prompt。
- 只有 openDingTalkId 时，普通订阅 prompt 明确写为「稳定账号标识已确认、姓名未核验」，
  不虚构订阅者姓名。身份上下文变化会移除 live proxy runtime；下一次创建 runtime 时重新
  计算 system prompt hash，旧 hash 的 session 不会恢复。
- openDingTalkId 同时带用户填写的账号名称时，`selfNick()` 使用该名称，普通订阅 prompt
  注入可读身份，自订阅显示为 `我(名称)`；名称变化同样触发 live proxy runtime 刷新和
  prompt hash 隔离。
- 「我自己」仍需非空 `owner_name` 作为 legacy global-agent 标记；未知姓名时使用语义标签
  「我」，显示名也保持「我」，不复用操作提示文本。
- DWS `normalizeMessage` 保留 `senderOpenDingTalkId` 等兼容字段；`bridge` 用缓存的
  `OpenID/UserID` 计算 `is_self`。订阅消息 API 对历史消息和 pending round 都重新标记，Web
  时间线只消费 `is_self` 决定 `MyBubble`，不根据联系人 target 在前端再次猜身份。

## 失败模式

| 场景 | 结果 | 用户感知 |
|------|------|----------|
| get-self 成功 | SelfInfo 完整 | DwsCard 绿色"DWS 正常:XX" |
| get-self 失败 + unread fallback 成功 + 有 override 缓存 | 用缓存 selfInfo | DwsCard 绿色(缓存) |
| get-self 失败 + 单聊证据唯一 | 自动补全，Source=conversations | 修复弹窗说明身份已确认 |
| get-self 失败 + unread 成功但证据不足 | SelfDegraded=true | 已登录、身份待补全；真实 @ 可触发，同弹窗提供手填入口 |
| get-self 失败 + unread fallback 失败 | SelfError | DwsCard 红色 + 工号输入框(self_error 也触发) |
| override 反推成功 | SetSelfInfo 持久化、刷新 proxy 身份上下文并确保自订阅存在 | DwsCard 绿色且 sidebar 立即出现「我自己」；未知姓名不显示占位提示 |
| override 反推失败 | overrideUsed 回滚,允许重试 | toast.error |
| 用户无置顶/未读单聊 | findSingleChat 返回 error | toast.error"no single-chat found" |
| 用户在所有单聊没发过消息 | sender == title 全匹配,反推失败 | toast.error"cannot derive self openDingTalkId" |
| 同名场景(对方和当前用户同名) | sender == title 误判,反推到错的 openId | toast 显示的 name 不对,用户应重启重新反推 |
| 自身 openDingTalkId 拿不到(get-self 失败/降级/OpenID 空) | chat-messages 路径被跳过,回落 search-advanced 兜底 | 无感知,反推成功率回到旧链路水平 |

## 安全

`POST /api/self/override`(`bridge/server.go:handleSelfOverride`):

1. **身份输入校验**：`user_id` 与 `open_id` 至少提供一个，`name` 不能单独提交。提供
   `user_id` 时按 `^[A-Za-z0-9\-]{1,20}$` 校验；`open_id` 限制为 256 字符且不允许控制
   空白；`name` 去掉首尾空白后最多 80 个 Unicode 字符，原始输入不得包含控制字符。
2. **Origin 同源校验**:浏览器请求 Origin 必须和 Host 同源(防 CSRF);curl 等
   无 Origin 的允许。
3. **逐账号速率限制**：每 cc-stand 服务进程、每个规范化 profile 只允许一次成功 override；
   反推或持久化失败回滚（允许重试），再次保存同账号返回 429，
   需重启 cc-stand 服务重置。

## 取舍

- **cid fallback 优先覆盖 aisearch**:牺牲"aisearch 搜到时"的额外一次
  search-advanced 调用(性能),换"openId 必须本会话语境"的可靠性(正确性)。
- **override 永驻不自动 reset**:牺牲"用户填错工号时无法立即重试"的 UX,
 换"防同机进程反复伪造身份"的安全性。用户可重启 cc-stand 服务重置。
- **limit cap 25**:`handleTopConversations` 每条单聊最坏 2 次串行调用,
  25 × 2 = 50 次网络调用控制在 15s 超时内;并发化后再放宽。

## 未来方向

- `resolveUnreadDirectConversations` 并发化(加 semaphore),cap 可放宽到 50
- override 端点加 `force=true` 旁路参数,UI 显式确认二次 override(替代重启)
- 同名场景用 openId 交叉验证(同一会话内 openId 唯一,同名 sender 的 openId 不同)
