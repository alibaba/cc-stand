# 配置保存事务与乐观并发（OCC）设计

状态：2026-08-08 实现并验证（Issue #688126）。对应代码：
`bridge/config_commit.go`、`bridge/engine.go`（`UpdateConfig`、
`publishPlatformAdapters`）、`bridge/server.go`（`handleConfig`、
`commitFullConfig`、`withNarrowConfigCommit`、外部校验）、
`platform/dingtalkdws/dws.go`（`VerifyProfileTag`）。

## 背景

`PUT /api/config` 过去是"锁内直接 `dingconfig.Save` + 覆写内存"的无并发控制
写入，存在六个已确认阻断：

1. **无 revision 的整份 PUT 可静默覆盖**引擎侧异步写入（自动订阅学习、
   session 绑定、dream 开关、schedule 状态），控制台旧快照整份 PUT 丢更新
   且无冲突信号；
2. **失效 DWS 配置仍被提交**：profile 规范化 fail-soft，不存在的组织、
   不可执行的 `dws_bin` 都会先落盘，运行时才暴露；
3. 基于时间戳/进程计数的 revision 令牌**重启后碰撞或漂移**，且 JSON/JS
   数字精度（≤2^53）是额外约束；
4. **写盘失败后内存/磁盘分叉**：先改内存后落盘、或落盘失败仍发布；
5. **配置成功后 adapter 未即时切换**：`dws_bin`/platform options 改了，
   轮询仍用旧 adapter 与旧缓存；
6. 配置保存触发**全局 `ResetRuntimes`**，中断活跃 Proxy/Execution turn。

存储层保持 YAML 单一权威：`dingconfig.Save` 原子写实测毫秒级，不是瓶颈；
引入 SQLite 会造成双权威与迁移负担，明确否决。

## 语义匹配 API Key

仅 API 配置的 `api_key` 随本机 YAML 原子保存（文件权限 0600），参与 ETag 计算。
`RouterAPIKey` 在 JSON 中隐藏实际值，覆盖配置读取、保存、冲突快照和 SSE。
提交时由 `prepareRouterProfiles` 在校验前处理留空的 Key。已有同名配置只在 Base URL
未变时可保留原值。重命名时要求原配置同时移除，且地址和模型能唯一确定旧配置。
首次配置或更换地址需明确提供 Key。切回 Agent 需去除 API 字段。保存时不请求模型服务。

## 锁模型

| 锁 | 保护对象 | 说明 |
| --- | --- | --- |
| `pollMu`（`sync.RWMutex`） | `Engine.cfg` + 配置提交 | 短时配置 authority：读者拿 clone 快照，写者只在"校验+落盘+换页"短临界区持锁 |
| `platformsMu`（`sync.RWMutex`） | `Engine.platforms` adapter map | 提交换页与轮询读取互不竞争；持有时不得发起 DWS 调用 |

锁序约定：`pollMu → platformsMu`（提交临界区内发布 adapter）；
`pollMu → worker mailbox`（既有 action claim 语义不变）。禁止反向。

`pollMu` 保留为现有配置 authority 锁，不做全仓改名。Mission、Action Plan、
worker 等路径依赖 `pollMu → mailbox/turnMu` 锁序；轮询周期与配置写的进一步
解耦（慢 DWS 工作不持 `pollMu`）由独立的 `pollCycleMu` 串行化改造承接，
不在本变更内机械重命名。提交层自身保证：临界区内只有纯校验、YAML 原子写
和指针换页，不发起任何 DWS/网络调用。

## ETag 与 OCC 契约

- ETag 是**纯内容 hash**：对落盘形态（`ApplyDefaults` 后的 YAML 字节）取
  sha256，带引号的强校验器。相同配置内容跨进程、跨重启恒等，不依赖启动
  时间戳或进程内计数，也没有 JS number 精度问题。序列化失败返回错误，
  不做兜底猜测。
- `GET /api/config` 返回配置 JSON 并带 `ETag` 响应头；正文与 ETag 在同一
  读锁临界区内取出，保证同源。
- `PUT /api/config` 必须携带 `If-Match`：
  - 缺失/空白 → `428 Precondition Required`；
  - `*`、逗号列表、多重 `W/`、畸形校验器或与当前强 ETag 不相等的值 →
    按 `409 Conflict` fail closed。**不存在无条件写通道**；
  - 精确匹配 → 进入提交流程；
  - **限定兼容**：压缩中间层（例如 Devix ingress 的 nginx）在 gzip 响应上会
    把强 ETag 弱化为 `W/"<同一 hash>"`。提交层只接受「去 `W/` 后与当前配置
    内容 ETag 完全相同、且形状为 64 位小写 sha256」的这一种弱化值；这是
    配置内容版本 token 的应用层兼容，不采用 HTTP 通用的 If-Match 弱比较
    语义，也不接受任意弱校验器、不同或过期的 hash。
- `409` 响应同时在 **HTTP `ETag` 头**与 body（`{"error","etag","config"}`）
  携带当前强 ETag 和当前完整配置，客户端可从任一侧刷新令牌后重放。
- 引擎内部窄更新（订阅增删改、全局规则、schedule/dream 开关、自学习字段）
  走 `UpdateConfig` 锁内 clone-mutate（RMW），与整份 CAS 共用同一把锁，
  天然不互相覆盖；过期整份 PUT 无法静默吞掉并发窄更新。

## 整份提交的 body 契约（fail-closed 拒绝缺键）

`PUT /api/config` 是**整份**提交，不是部分更新。历史实现的 PUT 分支直接
`json.Decode` 到零值 `dingconfig.Config` 再 `ApplyDefaults`，于是「body 里
没有这个键」与「键的值为空」在 decode 之后不可区分：

- 缺 `subscriptions` / `agents` / `platforms` 等键 → 零值 → `ApplyDefaults`
  的兜底把零值补成默认值（空订阅表、空 agents、`runtime.data_dir` 兜回
  `~/.cc-stand` 等），**整份配置被静默复位**；
- 响应仍是 `200` + 一份看起来正常的配置，客户端没有任何失败信号；
- 只有整份配置的备份能恢复，代价是停机 + 手工还原 `config.yaml`。

这不是并发问题（`If-Match` 正确时照样发生），因此 ETag/CAS 无法覆盖它。
修复取**键缺席判定**：`bridge/config_commit.go` 的 `requireFullConfigBody`
在任何默认值补齐、校验或落盘之前，用 `dingconfig.ConfigTopLevelJSONKeys()`
（遍历 `Config` 结构体 tag 派生，新增顶层字段自动进入要求集合，HTTP 层不
维护第二份清单）比对 body 的顶层键集合，缺任一键即 `400` 并点名缺失键，
配置零变化。

判定的是「键缺席」而不是「值为空」：`"subscriptions": []`、
`"global_reply_rules": ""` 是合法的清空意图，一律放行。非 JSON 对象的 body
不在这一层判定，仍交给后续 decode 保持既有错误语义。

## 提交事务（统一入口）

整份 PUT 的校验/提交顺序（全部在配置 authority 锁之外，除第 7 步）：

1. `If-Match` 存在性检查（缺失 428）；
2. **body 形状校验** `requireFullConfigBody`：缺任一顶层键 → `400`，
   在任何 decode、`ApplyDefaults`、校验、落盘之前返回（见上节）；
3. decode、`ApplyDefaults` 和语义匹配配置密钥保留校验。
4. 纯结构校验 `Validate`；
5. **确定性 routing 校验**：已有订阅 ID 的路由身份（platform/profile/
   source type/target/conversation_id）不可变，换绑直接 409、零外部调用；
6. **外部 DWS 校验（锁外、有界）**：
   - profile selector 相对 baseline 未变化的订阅跳过——无关保存零 DWS 调用；
     新增/变化的 selector 走 `VerifyProfileTag`：组织不存在、DWS 不可用、
     歧义名称一律失败关闭（区别于启动期 fail-soft 的 `CanonicalProfileTag`）；
   - platform options 相对 baseline 真变化时，用候选 options 构建一次性
     adapter 做一次有界 `get-self` 自检（10s 上限），不可执行的 `dws_bin`
     在保存时即被拒绝；
7. `CommitConfigCAS` 短临界区（`pollMu` 写锁）：精确 ETag CAS →
   `persist`（YAML 原子写，先于任何内存变更）→ 内容换页
   `*e.cfg = *candidate` → `publishPlatformAdapters`。

关键不变量：

- **落盘内容不含重复 subscription id**：`dingconfig.Save` 在进 `ApplyDefaults` 之前
  就跑 `duplicateSubscriptionID`，命中即报错且不改一个字节（调用方的内存态也不被
  默认值补齐顺手改动）。这是 `Validate` 里同一条件的**写侧入口**：`Load` 会因
  `duplicate subscription id` 拒绝整份配置（重启拒启、依赖装载配置的每一轮动作
  全部失败），所以写侧绝不能把这种内容落盘。只查重复不查空 ID（空 ID 仍由
  `Validate` 拦，写侧一并拦会弄坏存量调用方）。
  成因与认亲/占位闸的设计见 `docs/bug-self-subscription-duplicate-id.md`。
- **追加订阅先查存储 ID 占位**：订阅 ID 派生自写入时的 source，之后会被
  有意保留 ID 的窄增量改写（钉组织、纠旧版 target），所以上一层不能只按
  派生 source 判重。`dingconfig.Save` 的写侧闸是这道共同规则的兜底，
  不是唯一防线。

- **整份提交携带全部顶层键**：缺键的 body 在第 2 步即被拒绝，绝不允许
  「缺席的键」被 decode + `ApplyDefaults` 解释成「清空该字段」。显式空值
  不受影响，仍是合法的整份提交。
- **先盘后内存**：persist 成功前内存、adapter、ETag 全不变化；persist 失败
  直接报错，磁盘保持旧版本，客户端可原样重试。candidate 的 ETag 在 persist
  之前算好，持久化成功后不存在"ETag 计算失败导致磁盘新/内存旧"的窗口。
- **提交保存 clone**：不持有请求 body 指针，调用方后续修改不影响已提交态。
- **指针身份稳定**：发布用内容换页而非替换 `e.cfg` 指针；`Server.config`
  与 `Engine.cfg` 始终是同一对象，双方任何时刻读同一份已提交配置。提交层
  不做 `s.config = committed` 之类的指针重绑。
- **adapter 即时切换**：options 变化的 platform 在提交临界区内重建 adapter；
  未变化的保持原 adapter 与 profile 缓存。旧 adapter 不关闭（在途周期用完即
  弃），`platformsMu` 保证替换与读取不竞争。被删除 platform 的 adapter 从
  map 移除；默认 `dingtalkdws` 兜底保留。
- **不调用全局 `ResetRuntimes`**：配置保存不中断活跃 turn。session-bound
  配置变化仍由既有的 runtime 配置指纹在下一安全边界替换；`send_policy` 仍
  在配置落盘后立即成为裁决依据（action claim 在 `pollMu` 读锁内重读订阅的
  语义保持不变）。

## 失败模式

| 故障 | 行为 |
| --- | --- |
| persist 失败（磁盘满/权限） | 返回错误；内存、ETag、adapter、磁盘全保持旧值；可原样重试 |
| 候选配置含重复 subscription id | `Save` 在序列化前拒绝，磁盘零改动；调用方按既有 persist 失败路径处理 |
| ETag 过期 | `409` + 响应头/body 双通道当前 ETag 与配置；客户端刷新后重放 |
| If-Match 缺失 / `*` / 弱校验器 | `428`（缺失）或 `409`（其余）；无无条件写 |
| body 缺少任一顶层键 | `400` fail closed 并点名缺失键；在 decode/默认值/落盘之前返回，配置零变化 |
| 显式空值（`"subscriptions": []` 等） | 合法整份提交，按清空意图提交 |
| profile 组织不存在 / DWS 不可用（保存路径） | `400` fail closed；零副作用 |
| `dws_bin` 不可执行（options 变化） | `400` fail closed；当前 adapter 保持旧值 |
| 无关字段保存 | 零 DWS 调用、零外部探测（baseline 对比跳过） |
| 启动期 DWS 不可用 | 启动规范化保持 fail-soft（`CanonicalProfileTag`），不阻塞启动 |
| persist 成功后进程崩溃 | 磁盘是权威，重启从磁盘加载已提交版本，一致 |

## 取舍

- **整份 PUT 是整体 last-writer-wins（带 CAS）**，不做字段级合并；引擎内部
  窄更新走 RMW，不参与整份竞争。
- **每次读配置都 clone**：配置 KB 级，拷贝成本远小于正确性收益。
- **routing 校验按原始值终局**：已有订阅 ID 的 profile 字段也是不可变身份
  的一部分，不做"别名→corpId 挽救式复查"；组织名别名规范化只作用于新增
  订阅与启动加载。这保证了确定性换绑拒绝零外部调用。
- **旧 adapter 不显式关闭**：在途轮询周期可能仍在使用；新周期经
  `platformAdapterFor` 自然读到新 adapter。
- **启动规范化 fail-soft、保存校验 fail-closed**：启动不能被 DWS 可用性
  绑架；用户主动保存则必须对写入内容负责。
- **缺键拒绝按顶层粒度，不做字段级合并**：整份 PUT 的语义是「这就是全量」，
  顶层以下仍由 `ApplyDefaults` 兜底（订阅内缺字段按既有默认值规范化），
  只有顶层缺键判定为非法。这保住了存量客户端整份读-改-写的兼容性，同时
  消灭「以为在改一个字段、实际清空整份配置」的破坏性路径。代价是：比服务端
  旧的结构体更老的客户端（不认识的顶层键不会回传）保存时会得到 `400`，
  属于 fail-closed 的安全方向，需刷新客户端或改用窄更新接口。

## 验证

`bridge/config_transaction_test.go`（全部确定性、无真实 DWS，stub 脚本注入）：

- ETag 跨重启稳定（同一 YAML 重新加载后 ETag 恒等）；
- 缺失 If-Match 428、`If-Match:*` 拒绝、零磁盘副作用；
- A/B 客户端：A 成功后 B 过期 PUT 409，响应头与 body 均为当前 ETag/配置；
- 成功 PUT 推进 ETag 且与后续 GET 一致；
- 无关保存零 DWS 调用（call log 断言）+ 新增别名订阅规范化对照组；
- 未知组织 profile 保存 4xx，内存/磁盘保持旧值；
- 不可执行 `dws_bin` 保存 4xx，adapter 保持旧值；有效新 `dws_bin` 保存后
  无需重启即命中新 stub；
- platform 新增/删除与默认 `dingtalkdws` 兜底；
- 配置保存不 reset 活跃 runtime；
- persist 失败保持旧 ETag/内存/磁盘，恢复后可用原 ETag 重试成功；
- Server/Engine 共享配置指针身份跨连续两次提交不变；
- 过期整份 PUT 与并发窄更新竞争：409 且窄更新保留。

整份提交 body 契约（`bridge/config_transaction_test.go`，全部确定性：
in-process httptest + `t.TempDir()` 数据目录 + stub DWS 注入，无真实 DWS/网络）：

- `TestConfigPutPartialBodyRejectedWithoutSideEffects`：partial body + 正确
  ETag → `400`，响应点名缺失键，GET 前后逐叶子路径零差异，磁盘 `config.yaml`
  字节不变；
- `TestConfigPutBodyMissingAnyTopLevelKeyRejected`：对 GET 视图的每个顶层键
  逐个参数化——缺哪一个都必须 `400` 且零变化（防止未来新增顶层字段漏判）；
- `TestConfigPutVerbatimGetViewIsNoop`：把 GET 视图原样 PUT 回去 → `200`
  且零差异（整份读-改-写仍可用）；
- `TestConfigPutFullBodyChangesOnlyTargetField`：只改 `global_reply_rules`
  的整份 body → `200` 且差异叶子路径恰为 `["global_reply_rules"]`；
- `TestConfigPutExplicitEmptyValuesStillAccepted`：`"subscriptions": []` 与
  `"global_reply_rules": ""` → `200`，清空生效且只改目标字段；
- `TestConfigPutPartialBodyWithoutIfMatchStillReturns428`：缺键检查不改变
  既有的 `If-Match` 门禁优先级与零磁盘副作用。

既有 routing 不可变回归（`TestUpdateSubscriptionRejectsProfileRebindForExistingID`）
增加"保存窗口零 DWS 调用"断言。`go test ./bridge/`、`-race` 定向、
`go vet`、`platform/dingtalkdws`、`dingconfig` 全部通过。

## 遗留风险

- Web 控制台尚未携带 `If-Match`（本变更不改 Web）：在 P30 前端适配落地前，
  浏览器整份保存会收到 428。窄更新路径（订阅/全局规则等）不受影响。
- `PollOnce` 仍以写锁覆盖整轮 DWS 工作（既有行为）；配置写延迟与轮询周期
  的彻底解耦由 `pollCycleMu` 改造承接。
- 仓库基线的 boundary 检查因 `docs/agent-interaction-verification.md` 残留
  旧品牌字样而失败，属既有问题，与本变更无关。
