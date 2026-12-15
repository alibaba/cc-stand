# 自订阅持久化写出重复 subscription id（v2.6.5）

> 状态：已修复。涉及配置写盘路径与 `Engine.cfg` 内存态，相关代码：
> `bridge/engine.go`（`EnsureSelfSubscription`、`selfSubscriptionIdentityMatches`、
> `selfSubscriptionPlatformMatches`、`selfSubscriptionForeignOpenID`、
> `selfSubscriptionPositiveEvidence`、`subscriptionIDHolderIndex`）、
> `dingconfig/config.go`（`Save`、`duplicateSubscriptionID`）。
> 回归：`bridge/self_subscription_duplicate_id_test.go`、
> `dingconfig/save_duplicate_id_test.go`。

## 现象

隔离沙箱里用同一二进制启动，config 中只保留一条带 `conversation_id` + `profile`
的「我」自订阅。启动约 20s 后 `config.yaml` 里同一个 `sub_...` ID 出现两次；
日志有 `INFO created self subscription profile=primary success=true`。

再次启动直接 `load config: duplicate subscription id "sub_..."`：

- daemon 每一轮 poll 都在配置装载阶段失败（`poll failed`、`succeeded_at` 恒为零），
  所有钉钉订阅停止摄取；
- 手工重启被拒绝，`cc-stand` 的 CLI/server 全部起不来，只能人肉删掉重复条目。

删除其中一条后恢复正常轮询——重复 ID 是唯一的故障源。

## 根因

订阅 ID 是**内容派生**的：`deriveSubscriptionID(source)` 取
`profile:type:coalesce(target_open_id, target)` 的 sha256。而 ID 一旦落盘就
不再跟着 source 走——修复引擎钉组织、旧版 target 写错纠正，都**保留 ID**
（inbox、timeline、memory、session 全部按 ID 索引，换 ID 等于丢历史，见
`docs/stock-blank-subscription-migration-design.md` 与
`preservesPreProfileSubscriptionID`）。于是存量配置里存在这样一种真实形状：

```
订阅 ID   = sub_x  （pre-profile 时代派生：user:<open_id>，没有组织段）
订阅 source.profile = dingd8e...（后来被修复引擎钉到显式组织，ID 原地保留）
```

`EnsureSelfSubscription` 认「我自己」用的是 **source 字段匹配**，不是 ID 匹配：

```go
if profile := strings.TrimSpace(sub.Source.Profile); profile != "" && profile != selfProfile {
    continue // 带其他显式组织的同工号订阅是另一个人，不能复用
}
```

`selfProfile` 来自 `explicitProfileSelector`，它在 **DWS 组织 discovery 不可用**
（探测超时、被禁用、零组织）时返回空串。此时任何显式组织的自订阅都被 profile 闸
跳过 → `existingIdx = -1` → 走新建分支，新条目的 source 带空 profile，派生出
`user:<open_id>` —— 正好等于那条 legacy 自订阅的 ID。两条同 ID 订阅一起
`dingconfig.Save` 落盘，写盘不查重，脏配置就此固化。

三个机制叠加才成立，缺一个都不会砖：

1. **保 ID 窄增量**让「ID 派生自的 source」与「当前 source」长期不一致；
2. **discovery 不可用时 selfProfile 为空**，把严格 profile 闸变成漏认；
3. **写盘路径不校验重复 ID**：`Save` 只 `ApplyDefaults` + 原子写，`Validate`
   只在 `Load` 时跑。破坏在下次启动才暴露，而那时已经起不来。

同类追加站点（`forkSubscriptionLocked`、`createDefaultGroupSubscriptionLocked`、
`commitAddedDefaultSubscriptions`）都按**存储 ID**查占位再追加，只有自订阅路径
按派生 source 判断，是本 bug 的唯一漏检点。

## 事件时序（沙箱复现，相对偏移）

```
T+0s     启动：DetectSelf 从 store/DWS 拿到本人身份（user id + open id）。
T+0.2s   EnsureSelfSubscription：explicitProfileSelector → DWS profile list 失败
         → selfProfile = ""。严格 profile 闸跳过那条 corp-primary 自订阅。
T+0.2s   新建分支：source{profile:"", user, open-self} → ID = sub_x（与旧条目相同）
         → append → Save → config.yaml 里 sub_x 出现两次。INFO created self
           subscription profile=primary success=true（日志把 selfProfile 硬编码成
           "primary"，掩盖了 discovery 失败）。
T+20s    下一轮 poll 重新装载配置 → duplicate subscription id → poll failed，
         succeeded_at 不推进；此后每轮同样失败。
重启     server 直接拒绝启动（load config 失败）。
```

## 修复

### 1. 兜底认亲（`bridge/engine.go` `EnsureSelfSubscription`）

严格档（现状）之后加一档，只在有**确定性证据**时把条目认回自订阅：

- 该订阅是默认 DWS 命名空间（`platform` 为空或 `dingtalkdws`）；
- 会话身份指向本人（`selfSubscriptionIdentityMatches`：user id / open id 两个方向
  都认，兼容旧版 userId 被误写进 `target_open_id`）；
- **且**持有「本人」的正向证据（`selfSubscriptionPositiveEvidence`）：open id 命中
  （open id 是账号级、跳组织唯一的），或 `owner_name` 非空（它一直是自订阅的
  老标记）。只有工号相同不算证据：外部组织同 user-id 是另一个人，严格档的
  profile 闸就是为它设的；discovery 不可用时把这种条目改名置顶成「我自己」是
  错绑，而错绑不可逆（见 `docs/bug-self-subscription-conversation-steal.md`）。
- 再满足下列之一：
  - `sub.ID == candidateID` —— 它已经占着我们要派生的那个 ID；
  - `selfProfile == ""` —— discovery 不可用时判不出「我自己」属于哪个组织，
    此时新建空白 profile 条目只会造出同账号孪生。

认亲分两遍扫，把「认哪一条」收敛成证据强弱而不是配置顺序：先认已经占着候选 ID
的那条（最强证据，也正是事故形状），再在 `selfProfile == ""` 时认 open id / 标记
命中的那条。

**两档共用一条硬拦：带别人 open id 的条目永远不是「我自己」**
（`selfSubscriptionForeignOpenID`）。这是评审时拓出来的发现，而且比最初报的
形状更宽：严格档只要 profile 对上就会接手条目，而 `selfSubscriptionIdentityMatches`
单独接受 `Target == selfInfo.UserID` —— 工号是**组织内**编号，两个组织里可以
有同一个工号。于是下面两种形状都会被严格档**就地错绑**（与 discovery 能不能用
无关）：

```go
// A. profile 为空 + 同工号 + 别人 open id（评审报的形状）
{Type: "user", Target: "<本人工号>", TargetOpenID: "<同事 open id>", Profile: ""}
// B. profile 已经对上当前主组织 + 同工号 + 别人 open id（discovery 正常也会中招）
{Type: "user", Target: "<本人工号>", TargetOpenID: "<同事 open id>", Profile: "<primary>"}
```

实测过两条：`EnsureSelfSubscription` 之后同事条目被改名成 `我(…)`、写上
`owner_name`、`target_open_id` 被改成本人 open id，而且总数仍是一条 —— 不是“多建
一条孪生”，而是**把别人的订阅就地变成自订阅**，同时它的存储 ID 还停在同事那个
会话上（ID 与 source 从此对不上）。`owner_name` 一旦写上，
`dingconfig.EffectiveAgentRole` 还会把它升成 global agent，污染面更大。拦法是用
open id 的账号级唯一性作反证：`target_open_id` 已经写了、且既不是本人 open id
也不是本人工号时，两档都直接 `continue`。保留两个不算外来的例外：

- `target_open_id` 等于本人**工号**且 `Target` 为空：那是旧版把 userId 误写进这个
  字段的自订阅，正是「纠旧版 target」负责修的形状，当成人会抢掉纠形能力并多建
  一条孪生（`TestEnsureSelfSubscriptionStillRepairsLegacyUserIDInOpenIDField` 钉住）；
- `owner_name` 非空：已被标成自订阅，按那条意图处理。

selfInfo 本身没有 open id 时下不了反证，保持旧行为（返回 false）。这一拦是
**存量行为修复**，本 MR 以前就存在；之所以在本 MR 里一并修，是因为本文把它写成了
不变量，而实现兑现不了。

认亲只做**置顶 + 改名**：`profile`、`target`、`ID` 是路由与存储身份，一律不动。
旧版 target 纠正（`src.Target/src.TargetOpenID = selfInfo...`）只对组织归属已经
对上当前身份的条目做——改写一个绑在别的组织上的条目，等于把那条路由悄悄搬到当前
账号，而它的 ID 又不会跟着变。

### 2. 追加前的最后一道 ID 占位闸（同函数）

两档都没认亲时，先查 `subscriptionIDHolderIndex(candidateID)`：如果这个 ID 已被
一条**认不出是「我自己」**的订阅占用（手改过 ID、历史脏数据），则
`slog.Error` 点名持有者并直接返回 `false`，不写盘。宁可不建这条自订阅，也绝不
写出重复 ID——后者会锁死整份配置的装载。方向是 fail-closed 且**功能延迟优于配置
损坏**：自订阅暂时缺席，比所有订阅停止摄取可恢复得多。

严格档现在也限定默认 DWS 命名空间（`selfSubscriptionPlatformMatches`，与兜底档
对称）：非默认平台实例的订阅 ID 走 `derivePlatformSubscriptionID`，不在这个键空间
里，不该被自订阅认亲抢走。

### 3. 写盘侧硬闸（`dingconfig.Save`）

`Save` 在**进 `ApplyDefaults` 之前**跑 `duplicateSubscriptionID`，命中即
返回错误且不写任何字节（`WriteFileAtomic` 不会被调用，磁盘保持上一份能装载的
配置，调用方的内存态也不被默认值补齐顺手改动）。这是 `Validate` 里同一条件的
写侧入口：读侧拒绝装载，写侧就绝不能把这种内容落盘。错误文案避开 `load config:`
这类子串，以免被 `cmd/cc-stand/action.go` 的 `classifyActionError`（按子串归类）
误判成另一类故障。

只查**重复**，不查空 ID —— 空 ID 仍由 `Validate` 在装载侧拦；写侧一并拦空 ID 会
弄坏存量调用方（测试夹具、初始化路径都允许先写空 ID 再由上层补）。

顺带把日志里硬编码的 `profile=primary` 改成真实的 `selfProfile`：discovery 失败
时它以前会谎报"已绑定主组织"，正是这次定位绕远路的原因之一。

## 不变量

1. **磁盘上的 `config.yaml` 永远不含重复 subscription id**。写侧由
   `dingconfig.Save` 保证，读侧由 `Validate` 兜底；两者是同一条件的两个入口。
2. **任何追加订阅的路径都必须先查存储 ID 占位**，不能只按派生 source 判重：
   ID 派生自写入时的 source，之后 source 会被有意保留 ID 地改写（钉组织、纠
   target），派生匹配和存储 ID 会长期不一致。
3. **保 ID 窄增量**不变：认亲、修复、置顶都不迁移 ID，不碰 `profile`/`target`
   路由身份；只有严格档命中且组织归属一致时才纠旧版 target。
4. **open id 是反证级证据**：一条 `target_open_id` 已写、且既不是本人 open id
   也不是本人工号的 user 订阅，两档都不认亲、不改名、不改写它的身份。
   工号相同不能单独构成「我自己」。
5. **自订阅物化（v2.5.3）不变**：discovery 可用时新建自订阅仍带显式主组织；
   discovery 不可用时不再新建空白 profile 自订阅，而是认回同账号已有条目——
   但只认带 open id 级证据或 `owner_name` 标记、且未被上条反证拦下的条目。
6. **认亲不跨过错绑红线**：置顶与改名只发生在「这条就是我自己」能被证实时；
   证据不足时宁可走新建，或者因 ID 占位而拒绝创建。错绑是不可逆的配置污染
   （见 `docs/bug-self-subscription-conversation-steal.md`），孪生只是多一条订阅。
7. `EnsureSelfSubscription` 的幂等方向：配置已收敛时返回 `false` 且零写盘。

## 失败模式

| 故障 | 行为 |
| --- | --- |
| DWS 组织 discovery 不可用 + 已有 legacy ID 自订阅 | 认亲该条目，只做改名，`changed` 视名字是否变化 |
| 只有工号相同、`target_open_id` 是别人的外部条目 | 两档都不认（open id 反证）；照走新建一条自订阅，外部条目零扰动。discovery 可用且 profile 对上时也一样 |
| 候选 ID 被非本人订阅占用 | `slog.Error` 点名持有者，不建、不写盘，返回 `false` |
| 任一写盘者构造出重复 ID | `Save` 返回错误、磁盘零改动，调用方按既有失败路径处理 |
| 存量已砖配置（重复 ID 已落盘） | `Load` 依旧 fail-closed 拒绝；本次修复只保证**不再产生**，不自动删重复 |
| 已收敛配置反复重启 | 不重排、不改名、不落盘 |

## 取舍

- **不自动清理磁盘上已有的重复条目**。给 `Load` 加自愈（留一条、删一条）会把
  "装载即校验"的 fail-closed 语义改成静默改配置，且无法判断哪条才是用户要的
  自订阅（两条可能一条 legacy ID、一条新派生）。事故里的恢复动作仍然是人工删
  一条——修复保证的是它不会再被写出来。
- **`selfProfile == ""` 时按身份证据认亲，而不是拒绝创建**。discovery 不可用是
  启动期常态（DWS 冷启动、网络抖动、单组织探测超时）。此时拒绝创建会让自订阅
  随机缺席；认回同账号已有条目既保住功能又消掉孪生。代价：多组织同账号且
  discovery 挂了的时候，自订阅会稳定落在配置里排在前面那条组织上，而不是
  "当前 primary"——这个信息 discovery 本身就给不出来，等下一轮修复引擎
  兜底显性上报。证据红线（open id 或 `owner_name`）保证被认回的只会是同一个人。
- **写侧闸只拦重复 ID，不跑整套 `Validate`**。全量校验会把历史宽松写入路径
  （先写不完整配置、再由 `ApplyDefaults` 补齐）变成硬失败，收益不抵回归风险。
- **`Save` 失败不上抛为致命错误**：`EnsureSelfSubscription` 记 `Error` 后继续，
  内存态与磁盘态的分叉由下一次窄增量收敛。因为追加前的占位闸已经保证了这条路径
  不会再写出重复 ID，这个分叉只剩"改名没落盘"这种非破坏性形态。

## 残留边界

- `owner_name` 非空是 open id 反证的**唯一合法例外**：配置校验允许
  `agent_role: global` 的 **user 型**订阅带 `owner_name`，所以一条手写的
  global + user + owner_name、Target 撞上本人工号、`target_open_id` 是别人的条目，
  仍会被认回并被改名置顶。意图上这是「用户自己标的自订阅优先」：全仓其它代码
  本来就按「owner_name 非空即自订阅」处理它（`EffectiveAgentRole` 升 global、
  `ApplyDefaults` 强制 `Enabled = nil`、owner-reply 闸）。真要把这个窗口也堵上，
  得先定义「owner_name 与 open id 矛盾时谁优先」，那是产品语义决策，不在本 MR。
- selfInfo 自己缺 `openId` 时（只有工号的老身份缓存），open id 反证无法工作，
  严格档回到旧行为。不能凭不完整信息反推「这条是外人」。
- 存量已砖配置不会被自动修：`Load` 仍 fail-closed 拒绝，需人工删重复条目（见
  「取舍」第一条）。
- `Save` 的写侧闸只管重复 ID，不管其它结构非法项；那些仍由 `Validate` 在装载侧拦。

## 回归测试

`bridge/self_subscription_duplicate_id_test.go`（fake DWS，`profileListJSON`
为空即模拟 discovery 不可用，无真实网络）：

- `TestEnsureSelfSubscriptionReusesLegacyIDProfileBoundSelf`：事故原样——单条
  `conversation_id` + 显式 profile + pre-profile ID 的自订阅，discovery 不可用。
  断言零重复 ID、ID 与 profile/cid 未被改写、**落盘后仍能 `Load`**。
- `TestEnsureSelfSubscriptionConvergesAfterSecondStart`：已收敛配置第二次启动
  `changed == false`，订阅集合不变，且**零写盘**（config 文件仍未创建）。
- `TestEnsureSelfSubscriptionStillMaterializesPrimarySelfWhenDiscoveryWorks`：
  v2.5.3 物化不变量没被改掉——discovery 可用、已有条目钉在别的组织时仍新建
  `corp-primary` 自订阅，两条 ID 不同，外部组织条目零扰动。
- `TestEnsureSelfSubscriptionRefusesToOverwriteForeignIDHolder`：最后一道闸——
  候选 ID 被非本人订阅占用时不建、不改名、config 文件不落盘。
- `TestEnsureSelfSubscriptionDoesNotAdoptSameUserIDPeerWhenDiscoveryUnavailable`：
  兜底认亲的反例——open id 不重叠、无 `owner_name` 标记时，只靠「工号相同」
  不得把外部组织同事改名置顶成「我自己」。
- `TestEnsureSelfSubscriptionNeverAdoptsForeignOpenIDPeer`（两个子用例）：评审
  指出的就地错绑——`target_open_id` 是别人时，无论 profile 为空（discovery
  不可用）还是 profile 已经对上当前主组织（discovery 正常），同事条目都不得被
  改名、写 `owner_name` 或被改写 `target_open_id`，自订阅另建一条。
  去掉 `selfSubscriptionForeignOpenID` 后两个子用例都红（实测输出
  `peer renamed to "我(Test owner·Owner)"`）。
- `TestEnsureSelfSubscriptionStillRepairsLegacyUserIDInOpenIDField`：上条的反方向
  守卫 —— 旧版把 userId 误写进 `target_open_id`（`Target` 为空）是自订阅自己的
  形状，必须继续被就地纠形，不得因 open id 反证而漏认并多建一条孪生。

`dingconfig/save_duplicate_id_test.go`：

- `TestSaveRefusesDuplicateSubscriptionID`：重复 ID 拒绝写盘，错误点名 ID，
  文件不存在（拒绝发生在序列化之前）；
- `TestSavePreservesPreviousConfigOnRefusedWrite`：拒绝写盘后磁盘仍是上一份
  能 `Load` 回来的配置；
- `TestSaveAllowsEmptyIDSkip`：写侧闸不管空 ID，仍由 `Validate` 负责。
