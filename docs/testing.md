# cc-stand 测试与 CI 分层

默认门禁只依赖合成数据、临时目录和 fake DWS，不读取真实钉钉账号、DWS token、私聊正文或
Agent API key。真实模型和真实钉钉链路按风险分级单独执行。

## 本地命令

```bash
# 19 个批准包运行依赖、删除路径、品牌与 go.mod 边界
make test-boundary-ci

# 全部保留包的确定性单元测试
make test-unit-ci

# Web 控制台测试（vitest + web/scripts 下的跨语言守卫）
make test-web-ci

# build + vet + web test + unit + race + 真实进程/fake DWS 集成
make test-full

# DWS primary selector 发版阻断门禁
make test-dws-profile-release-gate

# 完整发版门禁
make test-release
```

`make test-fast` 是 boundary + unit 的日常快速入口。`make test-full` 还会执行显式产品包的
build/vet、race 和 `tests/ccstand/integration`；`pre-test`（= boundary + build + vet + **web test**）
是它的固定前置，所以 `test-full` 会跑到 `make test-web-ci`。该 target 要求 `web/node_modules`
已存在（缺失时**大声失败**并给出安装命令，不静默跳过）：一个静默不跑的守卫与一个不存在的
守卫是同一种假承诺。仓库不再通过 build tag 绕开旧入口；删除后的 Go 产品面应直接构建和测试。

Web 与 npm wrapper 分别验证（仓库只锁 pnpm，本地命令与 CI 保持同一解析）：

```bash
cd web && pnpm install --frozen-lockfile && pnpm build && pnpm test
cd npm && npm test
```

`pnpm test` 不是可选项：`web/scripts/*.test.mjs` 里放着跨语言守卫（例如
`inbox-status-parity.test.mjs` 断言 Go `openClass()` 的开放集合与 TS `isOpenItem` 白名单相等）。
只 build 不 test，这类漂移不会有任何门禁响。Makefile 的 `web` / `test-web-ci` 保留 npm 回退，
但注意 npm 解析下曾有四个与改动无关的 jsdom 测试在旧的 5s 默认超时上飘红（现在
`web/vitest.config.ts` 显式声明 `testTimeout: 20000`）。

## 包边界

`scripts/check-cc-stand-boundary.sh` 固化 `cmd/cc-stand` 的 19 个批准本地包（测试集合在其上
另加 `deploy` 与 `internal/acptest`，共 21 个 Go 包；两个数字以脚本输出为准）。新增包
必须先完成 owner 和产品必要性评审，再修改 allowlist。测试集合在此基础上额外包含 `deploy` 的
launchd shell contract test；`deploy` 没有生产 Go package，因此不进入 build 列表。

边界脚本同时检查：

- 已删除入口、legacy 配置、通用 daemon、未选 Agent 和 bot platform 不得重新出现；
- Go 源不得 import 已删除包；
- `go.mod` 不得保留已删除平台 SDK，并保持 tidy；
- 产品面不得重新写旧 workspace namespace、暴露旧工具命令或指向旧发布地址。

当前 module identity 和内部 import 的迁移属于延后的最终阶段，不能把它误报为已完成。详情见
`cc-connect-decoupling.md`。

## 进程集成层

`tests/ccstand/integration` 使用 `//go:build integration`，构建或复用真实 `cc-stand` 二进制，
通过 fake DWS 覆盖 `poll-once`、server HTTP API、daemon start/stop、config/data-dir 隔离。

fake DWS 必须实现 production multi-profile discovery 所需的 `profile list`。malformed primary
selector 必须在任何消息读写命令前失败关闭；这类改动至少运行：

```bash
make test-dws-profile-release-gate
make test-integration-ci
```

## 智能体核心交互变更

系统提示词、模型可见上下文、工具协议、消息路由、session compatibility 或模型决策副作用变化时，
按 `agent-interaction-verification.md` 执行 L1/L2/L3：

- L1 用确定性测试固定 argv、fingerprint、状态机和零副作用不变量；
- L2 使用生产 Agent adapter 与 fake DWS 回放同一批场景；
- L3 涉及真实钉钉写入，必须取得单独授权后只跑最小链路。

真实模型和真实链路默认不进入确定性 CI。MR 必须记录实际证据或 `NOT RUN` 原因，不能用 fake
DWS 结果冒充真实链路。所有 fixture、日志和回放记录必须合成、脱敏。

## GitHub Actions

`.github/workflows/ci.yml` 包含：

- `lint`：Web build **与 Web 测试**（`pnpm install --frozen-lockfile && pnpm build && pnpm test`）、
  package boundary、Go lint 和 workflow lint；
- `unit-test`：module verify、build、vet、unit、race、coverage，同样先跑 Web build + 测试；
- `ccstand-integration`：真实 cc-stand 进程 + fake DWS。

CI 使用 pnpm 10 和 `web/pnpm-lock.yaml`。Makefile 的 `web` 与 `test-web-ci` 目标保留 npm fallback，
方便本地构建。

⚠️ **这些 workflow 不是本仓的强制门禁**。这个结论**不依赖「有没有 GitHub 镜像」**：镜像是
服务端属性，任何一份 clone 都证不了也否不了它（`git remote -v` 只描述**本机 clone**，不同机器上
已观察到 `gitlab.alibaba-inc.com` 与 `code.alibaba-inc.com` 两种，都不是 GitHub）。可判的论据是：
本 MR 的三项 merge check（`ai_comment` / `test` / `approver_number`）**全部来自 Aone**，而 Aone
流水线的命令里没有任何 web 步骤 ⇒ **无论镜像是否存在**，`ci.yml` 都不是强制门禁。因此不能把
「ci.yml 里有这个 step」读成「已被门禁覆盖」；强制门禁的实情见下节。

上述平台状态是**可变的**，引用时要带 as-of 与复算命令，不要把快照写成永久事实：
截至 `37baecb04`，本分支 **16/16** 条 CI run 全在流水线 234894、最新一条在 head 上 SUCCESS。
复算：`a1 ci run list --branch <branch> --format json | jq '[.[].pipelineId]|unique'`、
`a1 ci pipeline get 234894`（看 `pre-test-command` / `test-command`）、`a1 repo mr status <mr>`。

## AoneCI

### 流水线包清单过期（2026-11-06）

MR 31005599 的 run `86940352` 在 `a8dfe59ad` 上失败，测试报告唯一 ERROR
来自 `./agent/deepseek`：该目录已经删除，流水线 234894 的 `test-command`
却仍显式传入这个包。报告中的其余用例为 4841 通过、57 跳过；这是测试配置漂移，
不能通过恢复已退役 adapter 或跳过错误来修复。

平台参数的最小修复是删除这一个失效路径，保留其他包、skip 条件和覆盖率阈值。
同一提交使用修复参数的 run `86953402` 已 SUCCESS，行覆盖率 74.61%、分支覆盖率
66.94%。这是截至该运行的快照；复核时读取 `a1 ci pipeline get 234894`、
`a1 ci run get <run-id>` 和 MR 的 `--ci` 检查，确认实际提交及生效参数。
独立分支运行成功不代表 MR 旧检查已刷新；重跑后也须回读 `test-command`，
防止复用原运行参数继续引用删除的目录。

后续 run `86959082` 暴露了独立的测试清理竞态：
`TestPollOnceUsesMentionDiscoveryForExistingMentionScopedSubscription` 的异步
trigger reaction 尚未退出，临时目录就开始删除，导致 `directory not empty`。
该用例须在关闭 Store 和移除 TempDir 前调用已有 `drainEngine`，等待 reaction
并停止聚合计时器；不能用重跑、忽略清理错误或扩大 skip 列表代替生命周期清理。

Aone 的标准 Golang 单测任务应调用仓库内稳定 target，避免在流水线里复制包列表：

```bash
make test-boundary-ci && make test-unit-ci
```

已有流水线若仍硬编码旧包列表，应在下一次流水线配置维护时切换到以上命令。涉及 Web、进程集成
或发版门禁时分别增加 `pnpm build`、`make test-integration-ci` 或 `make test-release`，不要把真实
DWS 凭据放进默认单测任务。

⚠️ **当前实情（已实测，不靠推断）**：MR 的 `test` 门禁来自 Aone 流水线 234894（`golang-ut`
模板），其 `test-command` 是显式 Go 包列表 ⇒ **跑不到 `web/`**。owner 授权后已给它的
`pre-test-command` 加上一个**自守卫**的 web 步骤（有 pnpm 用 pnpm、否则用 npm、两者都没则
大声跳过而不是失败），实测结果：**runner 镜像里既无 node 也无 pnpm**。证据：run `73301298`
（head `e360ef4ee`，SUCCESS）的日志里有
`WARN: no pnpm/npm on this runner - web guards NOT executed; run make test-web-ci locally`，
pretest 步骤 exit 0。复算：`a1 ci run log <run> --all | grep -n "web guards"`。

⇒ 该步骤是**安全的**（永远不会把门禁弄红），且 runner 一旦有 node 就会自动开始卡点；
但**今天它是一次大声的跳过，不是强制**。要真正上强制门禁，需另建一条 Node 流水线
（模板 `nodejs-ut`，id **10004637**，Test 类）并把它配成**必需** merge check——后者是仓库级
设置，不是流水线参数，需仓库管理员操作。在那之前，`web/scripts/*.test.mjs` 里的跨语言守卫
只由本地 `make pre-test` / `make test-full`（以及若存在 GitHub 镜像时的 web job）执行。

流水线参数变更前后的完整快照已备份（`~/.cc-stand/aone-pipeline-234894-backup-20260917.json`）；
回滚 = 把 `pre-test-command` 置回空字串（`a1 ci pipeline update 234894 --param 'pre-test-command='`）。

### 代码注释里「实测」类断言的写法（2026-09-19 立，来自 MR 30025996 的两轮返工）

两条规矩，都是被实测出来的失效形状逼出来的，不是文风偏好：

1. **计数式断言必须带三件套**：谓词原文（grep/AST 的判据本身）、样本域（哪棵树、哪些文件、
   是否含测试）、以及一条**已知会命中的正控**。缺一件就只能写成「读到的值是 X（未复核）」。
   失效实例：文档里写「10 分钟在仓库里只剩一处字面量」，谓词其实是「本窗口链上」——全仓另有
   7 处无关的 `10 * time.Minute`。**这半句自己起初也没带三件套**（评审 `246881799`），而 7 只有一个
   谓词能到，所以把它补齐当作本条规矩的样例：谓词 `grep -rn '10 \* time\.Minute' --include='*.go' .`，
   样本域 `eae2bb59b`，排除 `*_test.go`（14→8）后再排除 `dingconfig/config.go` 里
   `EchoGuardWindow = 10 * time.Minute` 那行定义本身（8→**7**）；再排除注释提及是 6，
   按命中文件数是 10。正控（8 条逐条）：`agent/runtime/providerproxy.go:70`/`:71`、
   `bridge/engine.go:180`/`:202`、`dingconfig/config.go:404`/`:432`、
   `platform/dingtalkdws/dws.go:189`、`bridge/action_plan_duplicate.go:59`。
   ⚠️ 那 7 处里有一条是**自我指涉**的：`bridge/action_plan_duplicate.go:59` 是行注释，内容就是
   "Unrelated `10 * time.Minute` values"，等于「另有 7 处」把说这句话的自己算了进去——下一位直接
   `grep -rn` 读到 14，会以为这一行错了一个数量级。
   又写「测试面只有 5 处 `OriginItemID` 赋值」，谓词只匹配赋值形（`\.OriginItemID *=`，样本域
   `bridge/**/*_test.go` 且树是 `3a693c185`；同一谓词在 `eae2bb59b` 上是 9 处，因为本 MR 补的第二向
   用例又加了 4 处），漏掉复合字面量初始化的 8 处（谓词 `OriginItemID:`，全仓测试面）。
2. **`measured:` 类断言要么带树标，要么写成不可能被读成当前事实的形状**（「measured before the
   fix」「at <sha>」「变异下」），并且**当前行为**类的实测要指名钉住它的测试。
   失效实例：一句「so only dingconfig's floor_accepted case reddens」在**同一笔提交**里就被 6 行之后的
   新断言证伪（补上 accept 方向后本文件也红），而它读起来像「哪半边有区分力」的说明书——
   照它读会得出「消费者侧这条 accept 断言不贡献覆盖」，下次精简测试就会拿它当删除凭据，
   而删完不会有任何红。
   同族还有一条：变异谓词必须写清**打断了哪一向**。`originLinked := false && (` 在 Go 里按优先级
   展开成 `(false && X) || Y`，只打断第一向，而文档当时写的是「两向一律打断」⇒ 红名单表声称能核对
   两向，实际只能核对一向，另一向在整个 bridge 包零用例依赖。
   还有一条是**本条规矩落地的那一笔自己犯的**（评审 `246881801`，中等）：新增用例的注释里写
   「Measured: deleting that disjunct left the whole scoped suite green」，而同一笔提交刚把钉住它的
   用例加进去——在含用例的树上同一枚变异红 1 条（正是本用例），「整个 scoped suite 绿」只在
   **补用例之前**的树上成立（我方在 `eae2bb59b` 上复现：摘第二向红 1、摘第一向红 4、两向都摘红 5）。
   危害与上面那条同形：它写在用例自己的注释里，读者默认它描述当前行为，于是把它当成
   「本用例对这枚变异没有区分力」的凭据，下次精简测试就会当冗余删掉，而删完这枚变异零红。
   修法就是本条规矩的两行形状（旧树 / 新树各带自己的读数），参见
   `bridge/echo_window_invariant_test.go` 与 `bridge/action_plan_duplicate_test.go` 的
   `TestDuplicateGateOriginLinkIsBidirectional` 注释。

复算这类数字时，把谓词、样本域、正控三项一起贴出来，比只贴结论有用——三方（作者 / 对端 / 评审）
能各自跑到同一个数，才算真的对上。

### 未决项状态与两条待修的形状（2026-09-18 更新）

- **未决项没有关闭，判定要按新状态读**：MR 30025996 的评审线程 `246368546`（「web 守卫未在强制
  门禁上」）此前的表述是「门禁未配」，现在准确的说法是**门禁已配、但 runner 无 node 使其恒为
  no-op**。区别不只是措辞：已配意味着 runner 一旦有 node 就自动开始卡点，也意味着今天每一次
  SUCCESS 都不含 web 守卫的证据。复算三条：`a1 ci pipeline get 234894`（看 `pre-test-command` 的
  三段形状：pnpm → npm → `else WARN; exit 0`）、`a1 ci run log <run> --all | grep -n "web guards"`、
  `a1 repo mr status <mr>`。
- **`pre-test-command` 里有两处形状，等 runner 有 node 时会咬人**（当前走不到，仅记录；改流水线
  配置属平台侧变更，需 owner 授权）：
  1. npm 分支是 `npm ci --no-audit --no-fund || npm install --no-audit --no-fund || { WARN; exit 0; }`。
     `npm ci` 失败后退回 `npm install`，等于在**非 lockfile 忠实**的树上跑守卫，与 pnpm 分支的
     `--frozen-lockfile`（失败即放弃、不降级）严格度不对称——而仓库只锁 `web/pnpm-lock.yaml`。
  2. `cd web && { … }`：`cd` 失败时该分支以 `cd` 的非零状态收尾，而开头的 `set +e` 不会吞掉它
     ⇒ pre-test 会以「没有任何 WARN 的非零退出」结束，排查时容易误判成守卫失败。把 `cd` 也纳入
     带 WARN 的显式失败分支即可。
- **不依赖 infra 申请的关门路子**：`test-command` 的静态包列表里有 `./bridge` 与 `./cmd/cc-stand`，
  所以把跨语言 parity 断言**用 Go 再实现一份**（从磁盘读 `web/src/lib/labels.ts` 的白名单、扫
  `bridge/types.go` 的 `openClass()` 判开集合、在 Go 里比相等），它就随 `./bridge` 自动进强制门禁，
  不再看 runner 有没有 node；`web/scripts/inbox-status-parity.test.mjs` 留作本地快反馈。两边同源的
  是**断言**而不是实现（与「文件未变」的口径统一到 blob-id 比对是同一个思路）。已落地：
  `bridge/types_open_status_parity_test.go`。
- **CI 日志的证据边界**（引用时别再说过头）：`test-command` 那一行末尾把 go test 的 stdout/stderr
  重定向进 `golang-unittest.log`，再由 `go-junit-report` 读取，所以 run 日志里**不可能**有逐用例
  PASS 行。能从日志得到的只有「调用面进了（包在命令里）+ run SUCCESS 反推通过」。另外包列表末尾
  有一段运行时生成的 `for pkg in … do if [ -d "$pkg" ] …`（7 个包），日志回显的是未求值的命令原文
  ⇒ 对这 7 个包，「命令文本里出现」连「当时被编译」都不是证据；`./bridge` 不在这 7 个里，它在
  静态列表中，不需要 `[ -d ]` 判断。`-skip` 的四个锚名里三个在本仓 0 命中（残留项），唯一真实存在
  的 `TestForceKillCmd_KillsGrandchild` 有两份定义，其中一份恰在运行时子集里 ⇒ 「这一条 skip 跳过
  1 个还是 2 个用例」在静态读配置时是不可判的。
