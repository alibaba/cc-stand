# 新建单聊订阅必须显式组织（require-org-on-subscribe）

## 2026-09-15 平台插件边界

组织物化现在由选定实例的 SourceResolver 实现。DWS 保留新建单聊显式主组织门禁；其他平台不会调用默认 DWS 探测。Fork 继承来源平台；新非默认实例的订阅 ID 包含实例，默认 DWS 历史派生 ID 保持不变。

详细接口与失败不变量见 [插件设计](platform-plugin-design.md)。


## 背景

多组织路由上线时（7/15 兼容决策）约定「空 profile = 主组织」：主组织的订阅、
游标和候选会话都用空 tag 表示，只有次组织带显式 corpId。这个约定在单聊订阅上
留下一个歧义三角：一条空 profile 的单聊订阅既可能是「主组织的订阅」，也可能
是「组织归属不明的订阅」。D1 profile 修复引擎（见
`docs/profile-repair-engine-design.md`）会对这类订阅做证据探测，一旦证据冲突
或不足，订阅就停留在 `blank_profile_unresolved`，在控制台长期挂着警示三角。

存量空 profile 订阅属于 D1 的修复领地，本变更不动它们。本变更的目标是把
**新增**空 profile 单聊订阅的产生路径全部封死，让警示三角不再新增：

1. `POST /api/subscriptions` 新建订阅；
2. `PUT /api/config` 整份配置保存中新增的订阅；
3. `POST /api/subscriptions/:id/fork` fork 出的新订阅。

群订阅本期不改：空 profile 群的「主组织」语义没有单聊的同款歧义三角，
且存量群游标大面积依赖空 tag，收窄收益不成比例。

## 规则

新建单聊订阅（`source.type == "user"`）按同一门禁处理，入口是
`Server.requireOrgOnNewDirectSource`（`bridge/require_org_on_subscribe.go`）：

- 请求已带非空 `source.profile`：不动，后续走既有的
  `canonicalizeSubscriptionProfiles` 规范化（别名 → 稳定 corpId，
  未知组织在保存路径上报错）。
- 请求 `source.profile` 为空：探测 `dws profile list`
  （`ActiveProfileSelectors`，10s 超时），把空 profile **物化**为当前主组织的
  稳定 selector（`selectors[0]`，与 D1 `explicitProfileSelector` 的
  「第一个 = 主组织」约定一致），显式落库。
- 探测失败或没有任何活跃组织：`400`，文案提示从候选列表选择带组织标签的
  会话或显式填写 `source.profile` 后重试。**配置不落盘**。

「新增」按订阅 ID 判定：`PUT /api/config` 里 ID 已在 baseline 的订阅跳过门禁
（它们的路由身份本来就被 `validateSubscriptionRoutingUpdates` 冻结，
改 profile 会 409）；只有 ID 不在 baseline 的新订阅接受门禁。

`fork` 在构造目标 `SourceConfig` 之后、`canonicalizeSubscriptionProfiles`
之前执行同一门禁；拒绝时不落任何订阅。

## 规范化不再折叠回空 tag

此前 `canonicalizeSubscriptionProfiles` 在保存路径用 `VerifyProfileTag`，
它把主组织显式 selector 折叠回空 tag（`sourceTagForProfile` 的主组织折叠
约定）。这会让本变更的物化结果在落库前被改回空，也会在启动时搅动 D1 已经
钉好的显式主组织绑定。

现在规范化改走 selector 形态（`platform/dingtalkdws` 新增
`CanonicalProfileSelector` / `VerifyProfileSelector`，`VerifyProfileTag`
委托后者）：**非空输入恒得到非空的显式组织**；空输入仍返回空（存量空订阅、
群订阅的空 tag 约定不受影响）。运行时匹配层本来就在匹配时经
`CanonicalProfileTag` 消化显式主组织选择子，D1 也早已创建显式主组织订阅，
所以该变化对消息匹配没有行为风险。

## 候选列表展示与多组织并排

- `GET /api/dws/active-profiles`（`handleDWSActiveProfiles`）返回
  `ActiveProfiles`：每条含 `profile`（tag）、`organization`（组织名）、
  `primary`、`current`。前端候选弹窗据此给每条候选打组织标签；主组织候选
  显示为 `[组织名·当前]`，不再显示为无标签。
- 多组织都能发现的单聊候选本来就由 `fanOutProfiles` 分 profile 查询、
  去重键含 profile（`profile + "\x00" + identity"`），天然返回并排两行；
  前端按各自组织标签展示，不合并去重，让用户显式二选一。
- 前端 `fetchActiveProfiles` 失败时静默降级为旧标签（后端门禁是兜底，
  展示层失败不能挡住订阅创建）。

## 不变量

1. **新建单聊订阅落库后 `source.profile` 恒非空**（三条入口统一）。
2. **存量订阅零扰动**：门禁只作用于 ID 不在 baseline 的新订阅；
   存量空 profile 订阅的改绑只由 D1 修复引擎经显式证据完成。
3. **无法判定组织时 fail-closed**：宁可 400 拒绝创建，也不落空 profile 订阅。
4. **群订阅行为不变**：空 profile 群仍按旧约定创建与规范化。
5. **规范化保非空**：非空显式组织经规范化后仍是非空显式组织，
   不再折叠回主组织空 tag。
6. **物化不改变订阅身份推导的自洽性**：`deriveSubscriptionID` 在物化后的
   显式 profile 上推导，ID 与落库内容一致。

## 失败模式

- **探测慢/卡死**：物化探测带 10s context 超时；超时按「无法确认主组织」
  处理，返回 400，不阻塞请求线程。
- **主组织在创建与探测之间切换**：物化结果是探测时刻的主组织。这是可接受
  的——它仍然是显式、可路由的组织绑定，比空 tag 强；后续主组织切换由
  D1 的证据流程处理。
- **次组织会话被误当主组织候选添加**：候选列表每条都带组织标签后，
  用户是显式点选某一行；点选主组织行即物化主组织。若该会话实际在次组织
  才有消息，D1 会按摄取证据改绑（存量流程），不会静默丢消息。
- **`GET /api/dws/active-profiles` 失败**：前端降级为无组织名标签
  （`[当前组织]` / `[tag]`），后端门禁不受影响。
- **EDR/环境杀掉 dws 子进程**：探测失败等价于「DWS 不可用」，按 400 拒绝；
  属于可恢复的操作指引，不是数据损坏。

## 验证

回归测试在 `bridge/require_org_on_subscribe_test.go`（fake dws 双组织脚本）：

- 新建空 profile 单聊物化为 `corp-primary` 显式落库，ID 与物化后来源一致；
- DWS 不可用时新建空 profile 单聊 400，配置不变更；
- 群订阅空 profile 仍允许创建；
- `PUT /api/config` 新增空 profile 单聊 400 且整份配置不落盘；
- 存量空 profile 单聊保存原样保留；
- fork 空 profile 单聊物化主组织 / DWS 不可用时拒绝；
- 显式次组织订阅创建后保持显式；
- `GET /api/dws/active-profiles` 返回双组织、主组织名正确。

前端标签断言在 `web/src/components/sidebar/add-subscription-dialog.test.tsx`：
主组织候选标 `[组织名·当前]`；多组织候选并排两行各自标签、点选次组织行
落显式次组织。
