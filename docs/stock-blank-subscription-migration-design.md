# 存量空白单聊订阅固化（统一修复追加阶段）

## 背景

7/15 多组织路由的兼容决策约定「空 profile = 主组织」：存量单聊订阅不带显式
组织标签，默认走主组织通道。这在单组织下无歧义，但在多组织账号下留下组织
归属歧义——同一条空 profile 单聊订阅，主组织与次组织可能都能读到该会话，
摄取侧无法确定该由哪个组织供数，表现为反复出现的警示三角
（`blank_profile_unresolved`）。

D1 profile 修复引擎（`docs/profile-repair-engine-design.md`）已经处理了
「新增/新发现的空 profile 单聊」：启动期 `resolveBlankProfileSubscriptions`
对无歧义的空订阅静默钉住，统一修复的新增触发器对无法判定的项
fail-closed 进手动清单。但存量中「多组织都可见、启动期不敢静默钉」的
空订阅仍然留在配置里，歧义三角无法收敛。

本阶段为该兼容决策收尾：把存量空 profile 单聊显式固化到组织，消灭歧义。
交互经历一次拍板演进：最初为「预填清单 + 一键确认」（不落盘、等确认），
实测确认步骤只是把主人已默认的结论再点一次，v2.5.3 面板 UX 简化后改为
**一键到底**——顶部「刷新连接」（`/api/dws/fix` 带 `one_click`）一个动作
完成预览生成与落盘，歧义订阅按默认主组织直接固化；确认端点保留为
兜底/脚本化入口。兜底：改绑保 ID，订阅页随时可改组织。

## 一轮流程

```text
POST /api/dws/fix          （可选 body {"one_click": true}）
    └─ 统一修复阶段（unified 触发）
         ├─ buildStockMigrationPreview：只读产出固化预览
         │    ├─ 摄取证据唯一 → basis=evidence，钉证据组织
         │    ├─ 摄取证据冲突 → 归入默认主组织（basis=default，
         │    │   evidence 摘要标注冲突候选）
         │    ├─ 无证据 → basis=default，预填当前主组织显式 selector
         │    └─ 无法判定主组织 → 进预览的手动清单
         ├─ 预览暂存 stockMigrationState（不落配置）
         ├─ one_click：take() 消费预览 → 立即走窄增量改绑落盘
         │   （summary.org_bound 计入本轮；落盘失败放回预览）
         └─ summary.stock_migration 返回给前端

前端修复弹窗（v2.2 单一弹窗）：修复前两分类计数；打开即 one_click 路径，
同一弹窗原地切换到修复后态（组织已绑定 / 跨组织权限已申请）

POST /api/dws/stock-migration/confirm   （兜底/脚本化入口）
    └─ 消费预览 → 重建窄增量改绑 → applyProfileRepairs（D1 同款）
         └─ 逐条汇总 confirmed / skipped，移除已确认订阅的警示三角
```

统一修复的 `unified` 触发器把存量空 profile 单聊从 D1 的静默处理路径上
延迟出来：`RunProfileRepair` 遇到这类订阅不改绑，只挂占位 issue（警示三角
保持可见，恢复动作指向顶部「刷新连接」弹窗）。这些订阅也不再折进汇总的
`manual_required`——它们有结构化去处（`stock_migration` 预览），
`unifiedRepairFromProfileRepair` 折叠时按预览覆盖集合过滤。

## 固化规则

按订阅逐条判定，优先级从高到低：

1. **摄取证据唯一**：按当前对话流的 `messages.profile` 索引统计所有已摄取消息，
   显式供数 profile 只有一个 → 钉该组织，`basis=evidence`，
   摘要形如「N 条已摄取消息由该组织供数」。
2. **摄取证据冲突**：多个显式供数组织 → 按既有语义归入当前主组织
   （`basis=default`），`evidence` 摘要标注「证据冲突（哪些组织都曾
   供数）」。歧义订阅由主人一键拍板归默认组织，不再单独进手动清单；
   主组织探测失败时才进手动清单。
3. **无摄取证据**：默认按既有语义钉当前主组织显式 selector，
   `basis=default`；单组织账号下空 profile 本就无歧义，不产生条目。
4. **无法判定主组织**（探测失败、discovery 关闭且显式 profiles 下空
   profile 无隐式主组织）→ 不钉，进手动清单。

证据优先于默认：只要摄取记录说明实际由次组织供数，就预填次组织，
而不是机械地钉主组织。

## 不变量

- **未确认不落盘（非 one_click 路径）**：不带 `one_click` 的修复只产出
  内存暂存预览（`stockMigrationState`），配置与消息层零变更；未确认的
  预览过期即弃（下一轮修复会重新生成）。`one_click` 路径在同一轮内
  生成即落盘，主人已拍板，不设二次确认。
- **保 ID、记忆/游标零损失**：确认落盘走 D1 同款 `applyProfileRepairs`
  窄增量，只补全 `source.profile`。订阅 ID 保持不变，归档流、记忆和游标原地保留。
  已确认的来源变更先写入迁移记录，启动时依据最终配置完成或放弃改绑。
  - 副作用（下游必须考虑的代价）：改绑后「存储 ID」与「当前 source 的派生
    ID」从此不再相等（legacy ID 没有组织段）。任何按 `deriveSubscriptionID
    (sub.Source)` 重新比对来认身份的代码都会漏认这类条目，`EnsureSelfSubscription`
    就因此在 discovery 不可用时重复建了自订阅并把 config 写成 `Load` 拒收的
    重复 ID。追加订阅一律先查**存储 ID** 占位；详见
    [`bug-self-subscription-duplicate-id.md`](./bug-self-subscription-duplicate-id.md)。
- **证据优先**：有摄取证据时预填证据组织；证据冲突时归入默认主组织
  并在 evidence 摘要中标注，唯一「不猜也不钉」的出口是主组织无法判定。
- **确认前订阅状态复核**：落盘时在 live 配置上逐条重建改绑，订阅已删除、
  已绑定组织或路由变化的条目跳过并如实汇总，不做陈旧写入。
- **one_click 不静默丢弃仍空白的 skipped（v2.5.4）**：conflict 守卫拦下
  （同 target 的显式孪生已占用路由，空白那条绑不上、仍空白）而进 `skipped`
  的订阅，必须经 `stockMigrationSkippedStillBlank` 折进统一汇总的
  `manual_required`，弹窗不得在仍有空白订阅时报「没有需要修复的问题」。
  良性 skipped（已被并发绑定到别的组织、或已删除）不上报，不打扰用户。
- **警示三角不提前消失**：确认落盘成功才 `clearRepairIssuesForSubscriptions`
  移除 issue；未确认期间占位 issue 保持可见。

## 状态归属

- 固化预览：`Server.stockMigrationState`（mutex 保护），仅统一修复阶段
  写入，确认端点 `take()` 消费。预览不是配置状态，不持久化。
- 配置改绑：引擎 `applyProfileRepairs`（pollMu + `commitConfigIncrement`
  窄增量落盘），与 D1 共用。
- 警示三角：`Server.repairIssues`（repairMu），确认成功后按订阅 ID 移除。

## 失败模式

- **未生成预览就确认**：400，提示先点顶部「刷新连接」。
- **预览生成后订阅被并发更新**：确认时逐条复核，不满足「仍是空 profile
  单聊」的条目进 `skipped`，原因提示重新点顶部「刷新连接」；全部失效时预览
  放回暂存，等待下一轮重新生成。
- **conflict 守卫拦下、skipped 后仍空白**（v2.5.4）：同 target 的显式孪生
  已占用路由，空白那条 `applyProfileRepairs` 放弃改绑（窄增量 no-op，不报
  错）→ 复核时 live profile 仍空 ≠ 预填 profile → 进 `skipped`。one_click
  把这类仍空白的 skipped 折进 `manual_required` 诚实上报，`org_bound` 不计
  入它，不再被「修复完成」掩盖。注：孪生本身已由 SVIP-5 启动合并消灭（见
  profile-repair-engine 设计），这里是合并折叠不掉的残留路由冲突的兜底。
- **落盘失败**（`applyProfileRepairs` 报错）：预览放回 `stockMigrationState`
  允许重试，配置保持原样；one_click 路径在汇总中如实记 `org_bound=0`。
- **主组织探测失败**：该订阅进预览的手动清单，其余条目不受影响。
- **组织名映射失败**：预览仍产出，组织名降级为空，前端展示 selector。
- **重复确认**：预览已被 `take()` 清空（含 one_click 一轮内消费），
  再次确认同 400 路径；已固化的订阅因 profile 已显式，下一轮修复不再
  出现在预览里。

## 边界

启动期 `resolveBlankProfileSubscriptions` 仍会对无歧义的空订阅静默钉住
（单组织或证据唯一），本阶段只处理启动期之后仍然空着的存量订阅——
即启动期不敢替用户决定的那部分。

## 取舍

- 初版选择预填清单 + 一键确认而不是静默钉：组织归属有用户语义，错钉
  次组织订阅到主组织会改变供数通道。面板 UX 简化后主人拍板一键到底：
  确认步骤只是把默认结论再点一次，改为同轮落盘；回退手段是保 ID 改绑、
  订阅页可改组织，确认端点保留给脚本化场景。
- 证据冲突归入默认主组织而不是进手动清单：7/15 既有语义即「空 profile
  = 主组织」，歧义时归主组织是延续而非猜测；手动清单只留给主组织
  无法判定的真未知。
- 预览按轮生成、确认即消费，不做跨轮持久化：预览是轻量只读产物，
  过期重新生成比维护持久化状态简单，也避免陈旧预览误导用户。
- 证据只看已摄取消息的供数 profile 分布，不做游标反推：消息标签是
  摄取时真实打上的，语义直接；游标证据只能说明「谁在拉」，不改变
  冲突即手动的保守边界。
