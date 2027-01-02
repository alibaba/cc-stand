# 统一订阅问题修复（一轮收敛，状态 chip + 单一弹窗）

状态：v2.5.3 已实现（`bridge/unified_repair.go`、`bridge/server.go`、
`web/src/components/layout/header.tsx`）。
关联：`docs/profile-repair-engine-design.md`（D1 空 profile 修复，本期复用的
manual 触发路径）、`docs/user-guide/troubleshooting.md`「外部组织会话拉不到
消息」（跨组织授权范围与回滚约束）。

## 背景

v2.5.2 之前，订阅侧问题有两套独立修复路径：

1. 空 profile 归属问题：`/api/dws/fix`（右上角刷新/一键修复）尾部跑 D1
   全量探测改绑。
2. 跨组织隔离（`cross_org_unauthorized`）：只能在订阅行或提示条上逐条点
   「一键授权」，单账号单订阅人工操作。

用户体验问题：出现多个订阅问题时，用户需要逐个点击、逐个等待，且不知道
一轮操作到底解决了多少、还剩多少。产品决策（v2.5.3）：

- 订阅行的警示三角**保持只读**，不加逐条点击入口。
- 状态 chip 显示问题数（「在线 · N 个问题」）+ 刷新图标 = 一轮统一修复：
  两者打开同一个弹窗，批量处理所有待处理的订阅问题，跑完在弹窗里给一份
  结构化汇总。
- 修复完成后三角自动消失（问题解除 → `/api/dws/status` 的 issue/隔离行
  变化 → 前端刷新）。

## 公共账号身份补全

`/api/dws/fix` 将身份问题作为逐组织修复结果 `identity_repair` 返回，包含 ready、source、
cached、organization 与可操作的 message。身份缺失不提前终止 D1/跨组织修复；未全部确认时
整体返回 `status=needs_identity`，health 中保留实际身份与错误。弹窗明确展示待补全说明、
人工 openDingTalkId 表单和组织选择；保存后重新检查，全部就绪才显示“修复完成”。
主账号身份缺失显示“身份待补全”，次组织缺失计入右上角问题数。

自动补全先复用逐组织缓存，再尝试未读单聊证据；不把最近一条消息的发送者当本人。
详细规则和副作用边界见 [身份补全设计](dws-self-identity-fallback.md)。

## 一轮统一修复的构成

`handleDWSFix` 在既有连接修复（安装/登录态/cache refresh/daemon 重启/
身份复检）与 D1 profile 修复之后，追加统一修复汇总阶段
（`Server.runUnifiedSubscriptionRepair`）：

```text
/api/dws/fix            （可选 body {"one_click": true}）
  ├─ 既有连接修复（不变）
  ├─ D1 空 profile 全量探测改绑（不变，30s HTTP 预算）
  └─ 统一修复（本文件新增）
       ├─ profile_repair 结果折入汇总（rebound N、unresolved → 手动清单）
       ├─ 存量固化（one_click 时直接落盘；见
       │   docs/stock-blank-subscription-migration-design.md）
       ├─ 跨组织隔离批量授权（只对有 active 隔离的账号）
       └─ 返回 unified_repair 结构化汇总（org_bound、cross_org_applied）

GET /api/dws/repair-preview   （只读，不触发修复）
  └─ 修复前态两分类计数：订阅组织不明确（空 profile 按摄取证据拆
     可直接确定 / 归入默认组织）与跨组织权限未开通（隔离中的订阅数）
```

跨组织批量授权流程（`runCrossOrgRepairBatch`）：

1. `pendingCrossOrgIssues()`：按订阅配置的 profile 写法（空 = 主账号、
   精确 selector、corpId）归组当前 active 的 `cross_org_unauthorized`
   隔离；同账号多订阅归一组；组间与组内排序保证确定性。
2. `ManagedProfiles`（30s 上限）读账号清单；读取失败 → 全部待解订阅进入
   手动清单，不发任何授权。
3. `resolveCrossOrgTarget` 把每个 profile 写法解析为唯一 active 精确账号
   （与单条授权端点共用，语义不漂移）；解析不到 → 该组订阅进入手动清单，
   不猜账号。
4. 按账号去重后，逐账号调用 `adapter.GrantCrossOrgDataAuth(selector,
   timed, "24h")`（单次 2min 上限）：
   - 成功 → `status=submitted`、`message=已提交，待宿主确认`，
     `ClearCrossOrgIngestQuarantine` 解除该账号全部隔离并调度
     `SchedulePostGrantReplay` 回补。
   - 失败 → `status=failed` 记入 `cross_org_failed`，该组订阅进入手动
     清单（带命令错误原因），隔离保持；单账号失败不阻断其余账号。

## 不变量

- **无隔离不触碰 DWS**：没有 active 跨组织隔离时，批量阶段直接返回，
  不发 profile-list / grant 命令，无关修复零外部调用。
- **授权只读**：`scope=chat.data:cross-org`、`grantCategory=data`，不含
  发送/撤回/群管理。
- **空 profile / 主账号解析**：隔离行的空 profile 写法表示主账号；
  主账号识别与 `discoverProfiles` 一致——DWS 省略 `primaryProfile` 且仅有
  一个 active 精确账号时回退到该唯一账号，避免 DWS 1.0.67 响应导致全部
  订阅被静默判为「账号不可用」。
- **非交互显式确认**：DWS 在 agent/非交互环境要求 `--yes`，否则以 exit 3
  `confirmation_required` 拒绝；`GrantCrossOrgDataAuth` 固定带 `--yes`，
  人工确认由用户点击顶部「刷新连接」这一动作承担，宿主二次确认不受影响。
- **账号级全量**：`--all`（`targetOrgId=*`）——一次授权覆盖该账号对所有
  外部组织的 chat 数据读取。单订阅级收窄不可行（消息/会话数据中拿不到
  对端组织 ID），见 troubleshooting 文档。
- **固定 24h timed**：到期自动失效是 DWS 唯一的自助回滚，批量路径永不
  `permanent`。`ttl` 与 `expires_at` 如实写入汇总。
- **命令成功 ≠ 生效**：钉钉宿主可能弹二次确认。汇总只承诺「已提交」，
  Note 提示去钉钉客户端确认；生效以隔离解除后的回补为准。
- **与单条授权端点共用实现**：`resolveCrossOrgTarget`、
  `GrantCrossOrgDataAuth`、`ClearCrossOrgIngestQuarantine` 均与
  `/api/dws/cross-org/authorize` 同路径，两条入口语义不漂移。
- **确定性顺序**：账号组按 profile 写法排序、组内订阅排序、授权按
  去重后的遍历顺序下发；同一输入下汇总可复现。
- **不绕过发送策略**：本路径只做授权与隔离解除，不触碰发送、审批与
  agent 执行。
- **一键到底（`one_click`）**：修复弹窗打开即带 `one_click` 调 fix，存量
  固化预览生成后直接走窄增量改绑落盘（保 ID），不设二次确认步骤。
  歧义订阅（多个组织都曾供数）在预览生成阶段即按既有语义归入当前主
  组织（两模式一致），不再单独进手动清单。兜底是保 ID 改绑、订阅页
  可改回。不带 `one_click` 时保持预填不落盘，
  `/api/dws/stock-migration/confirm` 仍消费暂存预览（两入口不破坏）。
- **预览计数只读且免探测**：`/api/dws/repair-preview` 只按本地配置与
  已摄取消息证据计数，不发任何 DWS 命令，保证 chip 计数与弹窗态 1 轻量。

## 状态归属

| 状态 | 归属 | 说明 |
| --- | --- | --- |
| 跨组织隔离行 | `Store`（`SubscriptionIngestIssue`） | 持久化；解除只发生在授权提交成功后 |
| 修复汇总 | 一次性响应值 | 不持久化；后续可见性经 `/api/dws/status` 隔离行与 issue |
| 存量固化预览暂存 | `Server.stockMigration`（mutex） | one_click 直接消费；否则等确认端点；落盘失败放回 |
| 修复前态计数 | 现算（`repairPreviewCounts`） | 只读，不落盘、不探测 |
| D1 修复 issues | `Server.repairIssues`（repairMu） | 统一修复只读取其 message 补全手动清单原因 |
| 回补调度 | `Engine`（postGrantReplayPending 单槽） | 任一组解除隔离后调度一次 |

## HTTP 预算与后台降级

- `unifiedRepairHTTPTimeout = 30s`：内联等待批量授权。超时或客户端断开 →
  响应返回 `status=background`，goroutine 在
  `unifiedRepairBackgroundTimeout = 5min` 内续跑。
- 隔离解除与回补调度在 goroutine 内完成，不依赖响应是否送达；进度经
  `/api/dws/status` 隔离行消失可见。
- 与 D1 profile 修复的后台降级模式一致（`profile_repair.status =
  background`），前端对两种 `background` 都有对应文案。
- 并发手动修复由既有 `repairRunning` 守卫（`already_running`）统一拦截。

## 前端呈现（v2.2 单一弹窗）

- 唯一入口、唯一反馈面：状态 chip 与刷新图标打开**同一个弹窗**。
  - 状态 chip：有问题时显示「在线 · N 个问题」（warning 色，可点击）；
    hover tooltip 只有一行（「N 个订阅问题，点按查看并修复」），清单不
    塞 tooltip。无问题时保持「在线」与既有 tooltip。
  - 刷新图标 tooltip：无问题「刷新连接」，有问题「刷新连接并修复 N 个
    问题」；DWS 未装/未登录时用 `dwsRepairLabel`（安装/升级/登录引导）。
- 弹窗原地三态切换（不开第二个窗、不弹 toast）：
  - **态 1 打开即修复**（不设二次确认）：两分类计数（「组织不明确」
    「跨组织未授权」，来自 `/api/dws/repair-preview`）+「正在修复…」。
  - **态 2 完成**：「修复完成」——「组织已绑定」（rebound + org_bound）、
    「跨组织权限已申请 N → 钉钉弹确认就点一下」；仍有手动项时追加一行
    「N 个需手动处理，见订阅页」（细节在订阅页）。本来就没问题时直接
    显示「没有需要修复的问题」。v2.5.4：`manual_required` 现在也含 one_click
    固化被 conflict 守卫拦下、仍空白的 skipped，故「N 个需手动处理」覆盖
    残留空白；只有 org_bound、cross_org_applied 均为 0 且 `manual_required`
    为空时才显示「没有需要修复的问题」，不再假成功。
  - **态 3 前置缺失或失败**：DWS 未安装 → 安装引导；未登录 → 扫码登录；
    修复失败 →「修复失败：原因」+ 重试。
- 一键到底：弹窗打开即以 `one_click` 调 `/api/dws/fix`，统一修复与存量
  固化一个动作完成；chip 计数随修复后的 repair-preview 刷新同步归零。
- 修复成功后前端 invalidate dwsStatus / subscriptions / inbox /
  repair-preview，chip 回到「在线」不依赖下一次手动轮询。
- 历史形态（v2.5.3 初版）曾是「右上角警示三角徽标 + hover 两态面板 +
  结果 toast + 独立修复模态」三个反馈面；主人质询「为啥要特殊化」后
  收敛为单一弹窗，徽标/toast/独立模态全部删除。

## 失败模式

- 宿主未二次确认 → 回补仍被拒 → 该会话重新隔离、提示条再次出现；用户
  确认后下一轮回补自动补齐。这是「命令成功 ≠ 生效」的兜底路径。
- 授权命令失败（DWS 报错/超时）→ `cross_org_failed` + 手动清单带原始
  错误；隔离保持，不误解除。
- 账号解析不到（登出、账号列表变化）→ 手动清单提示重新登录或改绑；
  不猜账号，不向错误账号下发授权。
- 账号列表读取失败 → 本轮不发任何授权，全部进入手动清单。
- 超预算 → `background`；汇总如实标注，不虚报完成。
- D1 profile 修复转后台 → `rebound_pending`：汇总不给出改绑数字，避免
  用未核实结果凑数。

## 取舍

- **统一入口而非逐条入口**：跨组织授权天然是账号级全量（`targetOrgId=*`），
  逐条点击只是把同一条账号级命令重复执行；统一入口把「一轮 = 一次账号级
  授权」讲清楚，也把汇总收敛到一个地方。
- **复用一键到底语义**：`/api/dws/fix` 不设二次确认，弹窗打开即修；
  批量授权不额外加 `confirmed` 参数。单条授权端点保留为 API 契约，
  v2.2 起提示条不再提供独立授权按钮入口。
- **24h 而非 permanent**：`dws` 无列举/撤销授权子命令，到期失效是唯一
  自助回滚；批量入口不提供有效期选项，避免一键放大授权窗口。
- **不持久化汇总**：汇总是一次修复动作的快照，持久状态在 store 隔离行
  与 issue 里；重复存储只会引入两份真相。
- **一键到底优先于二次确认**：存量固化曾采用「预填不落盘、等确认」的
  fail-closed 语义；实测确认步骤只是把主人已默认的结论再点一次，产品
  拍板改为一个按钮跑完（歧义归入默认主组织）。回退手段：改绑保 ID，
  订阅页随时可改组织；确认端点保留给脚本化场景。
