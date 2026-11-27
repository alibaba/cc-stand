# P2 DWS Primary Selector 集成测试计划

## 目标

验证 DWS `primaryProfile` 只接受以下两种稳定形式：

- legacy `corpId`
- 恰好一个分隔符的 `corpId:userId`

空字段、多分隔符或无法映射到 active corpId 的 selector 必须失败关闭。在 primary
未稳定前，cc-stand 不得执行任何消息读取、发送、回复或表情命令。

本计划使用合成 fake DWS、临时 config/data-dir 和动态本地端口，不需要真实 DWS token、
聊天内容或 agent 凭证。

## 背景与门禁缺口

`bd92597b` 修复了 `corp-primary:user-primary:extra` 被错误截断为 `corp-primary` 的问题。
问题能进入线上有两层原因：

1. parser/adapter 单元矩阵当时没有多分隔符 case；
2. 仓库文档声明的 `test-integration-ci` 和 `ccstand-integration` 未实际接入
   Makefile/workflow，且既有 fake DWS 未实现 `profile list`，集成套件已经失效。

P2 的目标不是再次人工确认一个 case，而是证明旧二进制会被自动门禁拦住，并把该门禁固定在
PR 和发版流程中。

## 测试矩阵

| 层级 | 场景 | 预期 |
|---|---|---|
| L0 parser | `corp-primary` | 保持 legacy corpId |
| L0 parser | `corp-primary:user-primary` | 规范化为 `corp-primary` |
| L0 parser | `:user-primary` / `corp-primary:` | 保持非法值，交由 discovery 拒绝 |
| L0 parser | `corp-primary:user-primary:extra` | 不得截断为 active corpId |
| L1 adapter | 合法 compound + 多 active profiles | primary/current 顺序稳定 |
| L1 adapter | 空字段、多分隔符、空 primary + 多 profiles | 返回 stable-primary error |
| L2 process | 真实 `cc-stand poll-once` + malformed fake DWS | 非零退出，错误包含 `no stable active primary` |
| L2 side effect | 检查 fake DWS call log | 只有 discovery/identity；无消息读写/发送/回复/表情 |
| L2 baseline | 真实 server/API + 合法 fake DWS | health/status/poll/daemon 生命周期通过；fresh data 只生成 SQLite 权威状态 |
| L3 gate | Makefile + CI workflow | PR、full、release 均可执行且失败会阻断 |

## P2 执行步骤

1. 核验基线和零生产实现改动：

   ```bash
   git rev-parse HEAD
   git diff -- platform/dingtalkdws/dws.go
   git status --short
   ```

2. 跑 selector 单元门禁：

   ```bash
   go test -race ./platform/dingtalkdws \
     -run '^Test(PrimaryProfileCorpID|ConfiguredProfilesPrimaryProfileCompatibility)$' \
     -count=20
   ```

3. 跑真实进程集成和完整 fake-DWS 生命周期：

   ```bash
   make test-dws-profile-release-gate
   make test-integration-ci
   ```

4. 建立负向 oracle。用 `bd92597b^` 构建旧二进制，再让当前集成用例复用它：

   ```bash
   CC_STAND_TEST_BIN=/path/to/pre-fix/cc-stand \
     go test -tags=integration ./tests/ccstand/integration \
     -run '^TestPollOnceRejectsMalformedPrimarySelectorBeforeMessageIO$' -count=1
   ```

   预期测试失败：旧二进制会接受 malformed selector，并进入消息 I/O；如果旧二进制也通过，
   说明 oracle 无法覆盖线上问题，禁止发版。

5. 跑发布级确定性验证：

   ```bash
   make test-release
   go test -race ./platform/dingtalkdws ./tests/ccstand/integration \
     -tags=integration -count=1
   git diff --check
   ```

## PASS/FAIL 标准

PASS 必须同时满足：

- 当前二进制 selector 单元矩阵、定向 race 和完整集成全部通过；
- pre-fix 二进制被新增进程级用例稳定检出；
- malformed 场景的 fake DWS log 不含任何消息读写或外部写命令；
- GitHub `ccstand-integration` job 和 Makefile targets 可执行；
- `test-full` 包含完整集成层，`test-release` 额外包含 selector 定向阻断门禁；
- 没有真实凭据、真实聊天数据或生产服务依赖。

任一项不满足即 FAIL，不允许创建发布标签。

## P1 首次执行基线

P1 在 `bd92597b9622c4e1f333457f717003d6ac702977` 上建立并验证了本门禁：

- selector 定向 race 连续 20 轮通过（24.847s）；
- 完整真实进程集成在 race 下通过（5.868s）；
- cc-stand 核心包串行测试通过（204.76s）；
- 当时的本地 release 门禁通过（15.00s）；该旧 target 已由当前 `make test-release` 取代；
- 用 parent `6ddf9819318700e97b6b52c25d40b7ce5accf214` 构建的 pre-fix
  二进制被新增测试检出，调用日志已出现
  `list-unread-conversations`、`list-all` 和 `list-direct`，证明该 oracle 能覆盖线上缺口；
- actionlint v1.7.8 校验通过。

P2 仍需独立复跑并按下述模板保存结果，不得直接复用 P1 结论。

## 证据模板

P2 回报至少包含：

- HEAD/tree、测试命令、退出码和耗时；
- selector 单元矩阵结果；
- 当前二进制绿、pre-fix 二进制红的 oracle 结果；
- fake DWS 调用摘要和“无消息 I/O”断言；
- Makefile/CI 门禁检查结果；
- 未执行项、原因、残余风险。
