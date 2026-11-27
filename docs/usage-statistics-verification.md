# 用量统计验收记录（2026-10-29 至 2026-10-30）

**最新状态：2026-10-30 完整 unit 和完整 race 补验均通过。** 每轮 2,803 项顶层测试通过，
55 项仓库原有条件跳过，零失败、零竞争报告；此前失败记录保留为历史证据。结合此前未变化
源码的 boundary/build/vet/Web/integration/发布专项成功记录，各本地门禁子项已有通过证据。
未另行执行一遍聚合的 `make test-release`，远端 CI 尚未运行。补验详情见本文末节。

最终代码与测试已归档为 `60cf209f8bcfe4cf08a4a9cf4d0b0e79d7815cf0`。后续仅更新本记录和
CR 草稿；文中“未提交”描述的是对应历史验证时点，不是当前源码状态。

本报告对应 `codex/usage-statistics` 的按需查询、有界异步计量和日志改动。
风险为 L1；不改变 prompt、工具协议、权限、消息路由或发送策略。额外执行真实模型计量
对照，但不把它描述为真实钉钉发送验证或所有 Agent 路径的 L2/L3 验收。

## 真实 Codex 对照

环境：macOS arm64、Codex CLI `0.155.0-alpha.16.4`、App Server stdio、模型 `gpt-6-astra`。
独立 config/data-dir/工作目录及 Codex 状态目录；使用既有登录认证，没有复制/输出凭据。
DWS 为阻断替身，未启动 daemon，无真实订阅，不改动原有试用服务。认证账号的模型额度共享。

通过实际 cc-stand A2A endpoint 调用生产 Codex adapter；三个合成短任务分别要求输出
`USAGE-REAL-1/2/3`，禁止使用工具、文件和网络。没有手工 INSERT 用量数据。
透明 stdio 观察器仅保留计量通知的允许字段，原始流不修改，provider 身份在提交证据中哈希化。
对原生计数独立计算固定基线差值，再与只读 SQLite、API 和实际页面逐层核对。

| 实例 / 轮次 | 输入 | 输出 | 缓存读 | 推理 | 结果 |
| --- | ---: | ---: | ---: | ---: | --- |
| real-development / 第一轮 | 14,988 | 10 | 0 | 0 | 完成 |
| real-development / 同会话第二轮 | 16,473 | 10 | 14,848 | 0 | 完成 |
| real-personal / 独立会话 | 14,559 | 10 | 0 | 0 | 完成 |

第二轮 provider 累计输入为 31,461，本轮为 16,473，证实没有把首轮旧累计重复计入。
汇总为 **2 个会话、3 个模型轮次、46,050 token**：输入 46,020、输出 30、缓存读 14,848、
非缓存输入 31,172。采集失败/丢弃为 0，队列排空。切换两个实例、今天/7天/30天、
summary/recent/detail 查询、页面实例筛选及折叠详情均核对通过。服务重启后记录及合计不变。

缓存写入：第三轮原生 `cacheWriteInputTokens=0` 与账本/API 一致。前两轮观察器的字段白名单
漏收该字段，故其缓存写入 0 只有账本/API 观察，不能宣称已独立核对原生值。未为弥补采证
缺口反复发起模型任务。真实失败/取消和 Proxy/Execution/memory 未在本次探针中覆盖，
相关状态和入口使用确定性回归验证。没有对照供应商账单，没有真实消息收发。

脱敏字段及逐轮断言结果见 [JSON 证据](verification/usage-statistics-2026-10-29.json)。
页面截图保留在本地验收附件，不把本机路径、真实 provider session/turn 身份或认证材料提交仓库。

## 性能与资源

同机、SQLite WAL/FULL、90 天均匀合成数据，100 个会话、20 个订阅、2 个配置实例。
每档查询五次取中位数，单请求并发；包含 JSON 计数聚合。旧值是旧页面一次完整 API
（汇总+最近详情+历史目录），新值是汇总 Tab 的 summary 查询。比较的是页面刷新所需工作，
不是声称返回相同响应的纯 SQL 加速；历史目录的代价移到实际打开筛选器时。

| 保留行数 | 旧今天 | 新今天 | 旧30天 | 新30天 | DB 文件 |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 9,000 | 54.0 ms | 1.6 ms | 105.0 ms | 46.1 ms | 10.8 MB |
| 90,000 | 613.0 ms | 16.4 ms | 1,179.3 ms | 490.2 ms | 107.0 MB |
| 270,000 | 1,884.6 ms | 50.2 ms | 3,722.3 ms | 1,476.7 ms | 320.7 MB |

每批清理 100 行实测约 2.2–2.6 ms；批间释放锁并让出 25 ms。文件尺寸在 checkpoint 后测量，
不含持续写入时 WAL 峰值；schema 和记录体未因本轮优化改变，没有压缩存储的声明。
保留期不等于磁盘硬上限，running 不清理，长时间清理失败或大量请求仍可增长。

业务竞争回归 `TestUsageBusinessWritesUnderCollectorLoad` 使用 200 次真实 Store.SetSession
写入作为基线，再与 20,000 个同轮计量更新并发。race 构建的三次观测 p95 分别为
1.062 ms → 1.044 ms、0.835 ms → 1.079 ms、0.783 ms → 0.957 ms；该样本下增量不超过
0.25 ms，未触及测试预算。测试还在持有业务锁时证明计量入队
能完成、后台写入立即退让，并验证 201 个快照合并为一个最终计量。
这不是慢盘、多页面或多会话持续压力 SLA；已开始的 SQLite/磁盘同步不可抢占，不能承诺零竞争。

没有新建表/索引/数据库或长期汇总。额外常驻资源为一个 writer goroutine、100 ms ticker、
至多 1024 个有界键与固定计数字段；身份文本长度受限。没有测量整进程 RSS 增量或 WAL 峰值，
也未做多页面持续压测。30 天聚合仍随窗口内行数增长，历史筛选首次打开仍可能扫描完整账本。

## 回归与构建

- `make test-boundary-ci`：通过。
- `make test-unit-ci`：通过；隔离工作区 TMPDIR，bridge 572.9 秒。最终补充的收尾元数据边界和取消分类另经全部用量 race 回归复验。
- `make test-integration-ci`：通过。
- `go test -race ./bridge ./dingconfig ./cmd/cc-stand -run '^(TestUsage|TestLogsIncludesDesktopUsageStderr)' -count=1 -v`：通过。
- `go vet ./...`：通过。
- `make build`：通过（含 TypeScript 和 Vite 构建）。
- `cd web && npm test`：45 个文件、326 个测试及 12 个跨文件脚本守卫通过；采用仓库允许的 npm fallback。

新增/加强回归覆盖业务锁繁忙、合并/重复、高水位/缺字段、失败重试恢复、容量溢出、无效/
超龄丢弃、有界关闭、脱敏日志、cleanup 隔离、视图参数校验、按需历史/详情、筛选切换不闪旧值、
缓存复用及桌面 stderr 读取。清理断言逐表比较其余业务表，并核对会话、消息、配置和记忆文件不变。

首轮完整门禁暴露验证环境问题：并行构建更换了 Web 嵌入资源文件名，Go 编译引用旧文件；
另一个原有 DWS allowlist 测试的临时原生辅助程序被系统终止。修正执行顺序并将 TMPDIR
放入隔离工作区后复跑，未跳过测试或削弱断言。该 allowlist 测试使用假 DWS，不是外部真实调用。

## Review 问题 1 / 2：计量传输隔离回归

本节对应独立用量事件与同步用量 HTTP 回调的修复，风险仍为 L1。原有真实模型证据属于上文
版本；本轮没有重复调用真实模型或发送钉钉消息，不能把旧探针结果当成本轮新增路径的实测。

新增确定性回归与负向对照：

- 128 槽业务 channel 预占 126 槽后输入 10,000 条用量通知，队列仍为 126；最终文本与完成
  事件均收到且顺序不变。快照保持固定字段，不存通知列表。
- 1,000 条旧式用量事件后跟两个业务事件，CLI 只发两个业务事件回调；最终快照通过已有
  result 回调传递。成功、EOF、取消及一次 HTTP 重试均验证快照和值不变。
- 临时 Go overlay 恢复旧发送路径（不修改工作树）：队列变为 127 槽、HTTP 事件回调数变为
  1,002、EOF 的终态用量缺失，新增测试分别按预期失败；修复路径下通过。
- Proxy、内部 Execution、Memory、A2A 的 EOF／取消／Send 失败共 12 个无事件场景，均补收
  最后快照并标 interrupted/partial。adapter 的新 Send 清旧值、Close 后读取、上一轮隔离
  及并发读写通过 race 验证。
- 固定基线、高水位、重复、迟到、字段晚出现、缺失与零、无效负数/子集及跨日延迟归属；
  不可变快照没有被后续更新反向修改。
- 持有 Store 和 execution registry 锁时，纯用量兼容回调仍能返回；实例从活动租约读取。
  终态可选字段无效不影响业务完成，重复完成不重复累计。

验证命令与结果：

- `go test -race ./agent/codex ./agent/runtime ./bridge ./cmd/cc-stand -run 'TestUsage|TestAppServerSession' -count=1`：通过。
- Codex adapter、runtime 的完整包 race：通过；CLI 完整包 race 修正测试夹具后复跑通过。
- 生命周期追加回归（新 Send / Close，以及四类入口的 12 个退出场景）：race 通过。
- `make test-boundary-ci`、`make test-integration-ci`、`go vet ./...`：通过。
- `make test-unit-ci`：全部通过（bridge 526.1 秒）；最后补充的生命周期矩阵单独以 race 复验通过。
- `go build ./cmd/cc-stand`：通过，输出到隔离临时路径，未覆盖现有服务二进制。

完整 CLI race 首次暴露 `TestExecuteForegroundEndToEndWithBridgeServer` 在服务启动后直接修改
共享 cfg，与用量清理读取配置并发。测试改用 `engine.Config()` 的独立客户端副本再写测试
监听地址；未禁用清理、未删除断言，也未改变生产配置机制。

本轮保留此前问题 3 的用量专用退出排空，并将对应有界退出、业务表不变和失败退出码测试
纳入用量回归。没有改动数据库 schema、清理范围、模型输入、审批或消息发送策略。


## 二次 Review：文本批量保存与缺字段标记

本轮只修改 turnEventWriter 的可选用量快照合并，以及 Codex 字段延后建立基线时的 partial
标记，风险为 L1。不改变模型输入、业务状态流转、审批、数据库 schema 或清理范围。

- 相同业务事件序列分别附带/不附带用量，断言持久化记录的正文、顺序及边界完全相同；覆盖
  工具、权限、错误、终态、元数据、旧 token 字段、control、角色/会话/执行归属切换，以及
  32KiB / 128 片段边界。20 个连续思考片段仍只保存一次，保留最新累计值，不把快照相加。
- 覆盖带用量文本的定时刷新、退出尾部刷新、保存失败零发布且不重试；后续无用量片段不
  清空已有快照，合并不修改先前快照。既有四类入口 EOF/取消/Send 失败回归一同通过。
- 缓存写入 total 已有而 last 缺失、total 缺失、两者均缺失后再出现：保留已确认值并标
  partial，重复通知与正常完成不能清掉标记；明确零、首次观测与 turn-start 占位不会误标，
  未提供的推理字段仍为 nil，不补零。
- 负向对照通过临时 Go overlay 仅撤回两处生产修复：新测试按预期失败，业务序列保存次数
  从正常 30 次增加为 188 次，total 已有/last 缺失的场景仍错误返回 partial=false。
  此处是确定性保存次数对比，不是磁盘延迟或真实吞吐测量。

验证：相关 Codex/runtime/bridge/CLI 的 `TestUsage|TestTurnEventWriter|TestAppServerSession`
专项 race、`make test-boundary-ci`、`make test-integration-ci`、`go vet ./...` 和
`go build ./cmd/cc-stand` 均通过。完整 `make test-unit-ci` 全部通过（bridge 502.2 秒，
CLI 9.4 秒）；负向对照失败符合预期，不属于修复版本的门禁失败。
未修改 Web，本轮未重复前端构建；未调用真实模型或真实 DWS，未替换或重启运行中的服务。

## CONTRIBUTING 完整检查（2026-10-30）

验证对象为 HEAD `cee0de4b9` 加当前未提交修复；不是仅验证该提交。将工作区复制到独立
临时源码目录，用 SHA-256 核对 1,231 个文件一致；检查结束后再次确认副本与原工作区源码
未变化。本节及 CR 验证说明在检查后更新，不涉及实现。未覆盖现有 Web 资源或服务二进制。

环境为 macOS arm64、Go 1.25.14、Node 24.6.0、pnpm 11.25.0。隔离依赖目录、临时配置、
数据目录及测试进程，仅使用 fake DWS；没有访问真实模型或收发真实消息。

执行 `pnpm install --frozen-lockfile`、`pnpm build` 后准备嵌入资源，再执行
`GOFLAGS=-v make -k test-fast test-release`。`test-release` 依赖 `test-full`，因此实际运行了
完整 boundary/build/vet/Web/unit/race/integration 以及 DWS profile 发布专项；共用前置项
只运行一次。`-k` 仅用于在失败后继续其他独立检查，最终退出码为 **2**，不能视为通过。

| 检查 | 本轮结果 |
| --- | --- |
| pnpm 冻结安装与构建 | 通过；首次 build 因独立 store 设置未继承触发依赖重检，保持同一 store 后成功，未修改锁文件。Vite 保留大 chunk 警告。 |
| Web 测试 | 45 个文件、326 项测试及 12 项 Node 脚本守卫全部通过。 |
| boundary / Go build / vet | Makefile 定义的全部产品包检查通过。 |
| 完整普通单测 | 未通过：OpenClaw 测试进程被终止；bridge 的只读 DWS shim 用例子进程异常退出。其余包通过。 |
| 完整 race | 未通过：bridge 报告共享配置数据竞争；Codex 一个进程退出测试等待事件 channel 超时。 |
| 进程/API 集成 | 四项测试全部通过，包括 fake DWS、错误 primary 拒绝、HTTP 生命周期及 memory 恢复。 |
| DWS profile 发布专项 | 首次 parser 检查通过、进程检查缺少 fake DWS 日志；整项单独复验通过。 |
| 格式与提交信息 | 39 个变更 Go 文件的 gofmt、相对 main 的 diff 空白检查通过；已有三次提交都有 Signed-off-by，未提交修复仍须在提交时签署。 |

### 需要修复的共享配置竞争

完整 race 共输出 35 段竞争报告，均为测试直接改写 Server/Engine 共享配置，与新增
`runUsageMaintenance → cleanTokenUsage → runtimeConfigSnapshot → Config.Clone` 读取并发。
报告数量不等于独立缺陷数量，集中于以下入口：

- `newProgramNotifyHarness` 在 `mustNewServer` 后修改订阅并调用配置定制函数，多项程序通知
  测试复用它；撤权场景另有运行中的直接配置修改。
- `TestStandardProxyCannotMutateConfigOrSubscriptionsThroughControlPlane` 在 Server 启动后
  直接设置调度开关。
- `TestConfigPutSavesAgents` 使用 `next := *cfg` 浅拷贝，修改 `next.Agents` 时也改写了
  Server 正在读取的同一个 map。

读取方已持有 `pollMu`，这些测试写入没有遵守同一同步约束。现有证据定位到测试夹具，
没有证实生产配置 API 发生同类竞争，但不能因此忽略完整门禁失败。修复方向是将初始配置
定制放在启动前；必须模拟运行时变更的用例使用已有配置更新/同步边界；请求体使用独立
深拷贝。须保留原断言和测试时序意图，不禁用维护任务、不屏蔽 race，也不扩大功能范围。
本轮只检查并记录，未修改实现或测试。

### 其他失败与复验边界

- OpenClaw 普通测试首次 `signal: killed`；单包普通复验通过，随后完整 race 中该包也通过。
- `TestL3ReadOnlyDWSShimEnforcesAllowlist` 普通测试及两次定向复验均出现子进程退出 -1；
  单独诊断 shim 进程为 SIGKILL。随后完整 race 中该用例通过。外部终止原因未确认，不能
  断言是某个安全软件或 feature 逻辑导致，也不能用 race 通过覆盖普通门禁失败。
- `TestClose_ForceKillsProcessGroupAfterGracefulTimeout` 完整 Codex race 中超时，单独
  `-race -count=3` 三次均通过；该测试与 legacy session 实现相对 main 未修改。
- `TestPollOnceRejectsMalformedPrimarySelectorBeforeMessageIO` 在常规集成中通过，发布
  专项首次因 `dws.log` 不存在失败，随后重跑 `make test-dws-profile-release-gate` 通过。
  首次失败分支未输出子进程 stderr/退出原因，不能据此确认与 shim 的 SIGKILL 是同一原因。

上述复验只说明相关失败并非每次出现，不代表整套门禁已恢复。先修复配置竞争，再对最终
源码重新运行完整门禁；持续出现的进程退出/超时须进一步定位。没有删除断言、放宽超时、
跳过用例或修改系统安全设置。当前未推送，没有对应最终 source SHA 的远端 CI 证据。

## 配置竞争修复与基准对比（2026-10-30）

本轮实现范围仅为三个测试文件，没有修改生产配置、清理、Agent 退出或消息发送机制：

- 程序通知测试继续在 Server 启动后定制配置，但通过已有 `withConfigMutation` 加锁；
  运行中的撤权同样使用该锁，保留先发送、再撤权、再重放/拒绝的原顺序。
- 控制面权限测试仍在创建 schedule 后关闭调度开关，写入通过同一配置锁。
- 配置 PUT 测试从 `engine.Config()` 获取独立快照；新增断言确认准备请求不会提前修改
  Server 的配置，随后仍检查 HTTP 更新及配置文件持久化。

首次修复尝试将通知夹具定制提前到 Server 初始化前，回归发现启动期归一化及订阅 ID 迁移
改变了测试前提；该做法已撤回。最终修复保持原顺序，不放宽原有业务断言。

在与工作区源码一致的隔离副本执行：

```bash
scripts/test-cc-stand-isolated.sh go test -race -v ./bridge \
  -run '^(TestProgramNotify|TestStandardProxyCannotMutateConfigOrSubscriptionsThroughControlPlane$|TestConfigPutSavesAgents$|TestUsage)' \
  -count=3
```

最终退出码 0，耗时 91.097 秒：50 个顶层测试（含各自子用例）重复三轮，共 150 次通过，
没有 race 报告。覆盖此前报告涉及的三个入口、程序通知重放/撤权/目标隔离，以及用量回归。
未禁用后台清理，也没有新增锁或调整生产超时。

发布专项使用相同 Go 工具链及隔离 TMPDIR，对 main `fedb1ee8474293e9b79b7ff9117b4e5b9d123899`
和当前 feature 各执行一次以下命令，结果分别为 **5/5 通过**：

```bash
go test -v -count=5 -tags=integration ./tests/ccstand/integration \
  -run '^TestPollOnceRejectsMalformedPrimarySelectorBeforeMessageIO$'
```

两边均验证错误 primary 标识会在消息 I/O 前被拒绝，没有复现日志缺失。该对比是功能断言
对比，不是性能基准，也没有证明此前偶发失败的根因；本轮不修改此测试或相关实现。

Codex 退出超时归类为非稳定复现：feature 先前定向 race 三次通过，main 隔离定向 race
三次也通过。退出实现相对 main 无改动，暂不修改；重跑通过不等于证明不存在退出边界问题。
OpenClaw 与 DWS shim 代码/测试相对 main 无改动；用户判断与本机云壳拦截有关并授权跳过继续
排查，因此保留原失败记录，不将其改记为成功，也不在仓库中禁用用例。

本轮未重新执行完整普通单测、全部包 race 或完整 `test-release`，不宣称完整贡献门禁全绿。
未调用真实 Agent 或 DWS，未替换现有服务；该轮测试结束时未 commit/push。

## 提交收尾（2026-10-30）

代码、测试和设计/用户文档的 review 修复已完整归档到带 DCO signoff 的提交
`60cf209f8bcfe4cf08a4a9cf4d0b0e79d7815cf0`，包含此前全部七个未跟踪的新文件。
提交前按最终专项测试快照核对 1,231 个文件，差异仅为本记录和 CR 草稿；这两份说明另以
文档提交归档。因此源码归档没有使已有测试证据失效，也不构成一次新的测试运行。

已有三个 feature 提交及本次代码提交均有 DCO 签署。尚未推送或创建远端 CR，没有最终
分支 head 对应的强制 CI 结果。完整 unit/race 门禁的已知失败和后续定向复验仍分别记录，
本地拦截获准停止排查不等于相关用例已通过；最终分支不得表述为完整门禁全绿。

## 最终完整 unit / race 补验（2026-10-30）

验证 checkout 为 `55384880278703d99373a4a9056e0521c8d814aa`，对应代码与测试提交
`60cf209f8bcfe4cf08a4a9cf4d0b0e79d7815cf0`。使用新的隔离源码副本、临时 config/data-dir
和假 DWS；复用已通过冻结锁文件构建的 Web 资源，仅刷新嵌入资源版本元数据，没有重跑 Web。
开始和结束均核对 1,231 个文件与工作区完全一致。后续记录更新只涉及本文件和 CR 草稿。

顺序执行如下命令；`-count=1` 强制实际执行，两个目标均无缓存测试结果：

```bash
GOFLAGS='-v -count=1' make test-unit-ci
GOFLAGS='-v -count=1' make test-race-ci
```

| 检查 | 退出码 | 耗时 | 顶层通过 / 条件跳过 / 失败 | race 报告 |
| --- | ---: | ---: | --- | ---: |
| 完整 unit | 0 | 647.166 秒 | 2,803 / 55 / 0 | 0 |
| 完整 race | 0 | 898.096 秒 | 2,803 / 55 / 0 | 0 |

每轮 21 个有测试的包全部通过，另有 2 个包没有测试文件；总耗时 1,545.262 秒。
没有新增 skip、使用排除参数、放宽断言或修改系统安全策略。原有条件跳过不计为通过，
也不据此宣称执行了真实模型或真实 DWS 验收。

OpenClaw、只读 DWS shim、Codex 进程退出测试本轮完整执行通过。此前发生配置竞争的
程序通知、控制面权限、配置 PUT 以及其余 bridge 测试均通过完整 race。当前无需因本轮
结果再修改实现；历史 SIGKILL 和偶发超时没有复现，成功不等于已定位历史失败根因。

本轮仅补跑完整 unit/race；此前 boundary、Go build/vet、Web 冻结安装/构建/测试、四项
进程/API 集成和 DWS profile 发布专项证据继续复用。所有本地检查子项已有成功证据，但
没有新的“单次 `make test-full` / `make test-release` 退出 0”日志，不将旧聚合命令退出 2
改写为成功。最终分支强制 CI 仍须在推送后验证；本轮没有影响现有服务或调用真实平台。
