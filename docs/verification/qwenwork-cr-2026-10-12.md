# 千问办公 CR 提交验证（2026-10-12）

本次将 provider、共享认证续签、原生终端恢复和已读自聊优先采集提交至
[CR 30402656](https://code.alibaba-inc.com/alidingtalk-dws/cc-stand/codereview/30402656)。
基础提交为主干 `9fbfb6ea19337f39268515b6cb9ab6538b2b2f82`，功能提交为
`06526f6837bed554902f00d799a25d141eb88665`，带 DCO signoff。
同步主干后保留 Cursor adapter；重复自订阅问题使用主干已经合入的完整修复，
移除本分支重复的创建闸和过时测试预期。千问办公原生任务仍要求 guardian，
不选择主干为其他 provider 提供的直接启动兜底。

本次没有部署新构建、修改现有业务配置或主动发送真实钉钉消息。

## L1 工程检查

| 检查 | 结果 |
| --- | --- |
| `make test-boundary-ci` | PASS，含 Cursor 和千问办公的产品依赖边界 |
| provider、CLI、配置、bridge 定向 race | PASS，15.521 / 2.272 / 1.482 / 21.304 秒 |
| `go vet ./agent/qwenwork ./cmd/cc-stand ./bridge ./dingconfig` | PASS |
| `make test-web-ci` | PASS，37 文件、267 测试，另有 12 个脚本守卫 |
| `make build VERSION=v2.6.6+qwenwork.cr` | PASS，内嵌 Web/用户指南/DWS |
| 同一构建的 `make test-integration-ci` | PASS，7.380 秒，隔离配置与替身 DWS |
| `make test-unit-ci` | PASS，全量 23 个产品/辅助包；bridge 596.415 秒，CLI 12.381 秒 |

原生回放、PTY 恢复与进程集成使用同一构建，二进制 SHA-256 为
`18150d6f4512327bb8c5e668161a8b395bd5a37bdb4f4646a5bed97655a823fe`。
CLI 帮助遵循最新主干约定：根命令和五个子命令 `--help` 退出 0；回归使用无效配置，
确认帮助不读取身份、不续签或启动原生 CLI。

## L2 真实模型与原生 CLI

风险等级和 ACP-first 例外沿用[provider 设计](../qwenwork-provider-design.md)。
本次使用正常集团登录的共享凭据，隔离 CLI config/cwd，DWS 替身拒绝真实写入。
没有强制轮换 token；真实刷新证据仍以[2026-10-09 记录](qwenwork-provider-2026-10-09.md)为准。

| 场景 | 结果 |
| --- | --- |
| 原生无工具记忆、close/resume、双 cwd 隔离 | PASS，31.02 秒 |
| 生产 Proxy 上下文及 ignore 内部协议 | PASS，10.40 秒 |
| 原生权限拒绝、中断与进程回收 | PASS，24.57 秒 |
| 生产 Execution progress | PASS，11.66 秒 |
| 原生 TUI 恢复显示原会话历史 | PASS，17.15 秒；共享凭据哈希未变，0 个 TUI prompt，回收确认 |
| 已读自聊＋历史补偿失败，经生产 Codex exec 生成草稿 | 原样重跑 PASS，27.96 秒；一个轮次，待审批草稿，零 DWS 写入 |

原生四项整体 77.65 秒；其完整提示词、事件、内部工具和终态见
[回放](qwenwork-cr-native-2026-10-12.json)。终端恢复结果见
[记录](qwenwork-cr-terminal-2026-10-12.json)。

自聊回放首轮的内部 reply CLI 退出 137，模型随后只返回文本，未产生 Action Plan；
断言因此正确失败（60.05 秒）。同源码、同构建、同一合成场景原样重跑后成功提交草稿，
未放宽期望或修改测试。宿主终止原因没有定位，不能将单次重跑推广为该宿主启动问题已解决。
保留[首轮失败](qwenwork-cr-self-first-2026-10-12.json)与
[重跑成功](qwenwork-cr-self-retry-2026-10-12.json)，两次均无 DWS 写入。

## 远端门禁与范围

CR 创建后触发 AoneCI 流水线 234894，首次 Run 为
[78686684](https://code.alibaba-inc.com/alidingtalk-dws/cc-stand/ci/jobs?pipelineId=234894&pipelineRunId=78686684&createType=yaml)，
针对功能提交 `06526f68`。提交时它仍为 RUNNING，CR 还需评审通过；创建成功不代表可合并。

本次读取实际流水线参数确认，`test-command` 使用固定包列表及一组条件追加包，尚未包含
`agent/qwenwork` 和 `agent/cursor`。本分支 Makefile 的产品单测列表包含二者；新增 provider
的工程与模型验证由上述本地检查证明，不能以该远端门禁代替新包的完整单测。
未修改全仓流水线参数、触发条件或门禁。

四份新回放检查原始 access/refresh、user/org/team 身份值和本机私有路径均未泄漏；测试数据是合成输入。
逐任务扣费、App 任务列表、媒体技能、真实 A2A 和新外部消息投递仍不在本次验收范围，
不以本地 sent 状态或零 credits 元数据证明额度扣费、下游送达。L3 没有新增验收。
