# 跨订阅 Prompt、被动回传与自主选择验证

## 变更目的与范围

接收方执行最终 reply/act 后仍能向当前内部请求回报真实结果；跨订阅开关只限制主动发起，
所有已启用订阅可接收并关联回传，开启全局管理即具备主动资格。普通和全局助手使用同一
消息入口、Mission 选择规则及收尾约定。风险等级 L3。

源码基线为 `0281e405f`，包含本工作区尚未提交的入口收敛变更。此次未部署正式服务。
设计见 [跨订阅记录与消息](../cross-subscription-mission-design.md)，实际文本见
[Prompt 审阅稿](coordination-prompt-review-2026-09-11.md)。

## 场景与断言

- L1 修改前复现三种发送策略 × 单/双动作提交后的 `stale_turn`，以及普通发起方向关闭
  主动开关的目标发送被拒绝。修改后均通过，关联反馈重复提交返回同一消息；外部状态、
  plan 和 attempt 数量不变，反馈不能发起新的工作或 Mission。
- L1 覆盖旧 capability、调用退出、新调用、revision 更新、人工中断/忽略、supersede、
  计划替换、停用和路由变化；这些情况不能留下反馈或第三方工作。普通被动回传不依赖
  任一方的主动开关；Mission 成员资格不扩张第三方交办能力。
- Prompt 从生产 builder 生成普通关闭、普通开启、全局三种角色 × 三种发送策略，断言
  当前主动能力的 true/false 明确呈现，并保留完整预览。命令错误名作为错误处理说明，
  不再被测试误当成要求 Agent 填写的内部协议字段；内部参数禁用断言保留。
- L2 普通/全局发起方 × auto/always/approval，共 6 个真实模型接收方回放通过：不注入
  continuation、ignore 或回传步骤的验收专用规则。自动发送各产生一次 fake DWS 调用，
  审批各产生一个 pending attempt、零发送；每轮都有且只有一个关联回传，没有工具失败。
- L2 普通/全局 × 一次性问答/持续跟进，共 4 条完整链路、12 个真实模型 Turn 通过。
  输入不出现 Mission 或临时模式指令；模型自行选择是否创建记录，联络、回传、结束；
  持续场景更新进展并归档，一次性场景零 Mission。所有外部写入为零。

## 实际回放和首次失败

L2 使用生产 Codex exec adapter、gpt-5.5/low、真实 CLI/HTTP/worker/SQLite，DWS 替身。
Seatbelt 仅允许模型执行已列出的程序，不允许执行真实 DWS；不把它描述成完整同 UID 或网络
隔离。接收方的已验证事实放在合成私有 memory 中，无真实聊天和人员数据进入夹具。

第一轮自主选择回放中，全局持续场景从 `subs list --json` 读到夹具写入 Rules 的测试结果，
因此直接建立/归档记录，没有联络接收方。保留这次失败；将事实移入接收方专属 memory 后，
四条链路在一轮重新运行中全部通过。没有用通过记录覆盖第一次失败或合并计算成绩。

完整单测首次命中旧 Prompt 字符串断言，并在整个 bridge 包执行到第十分钟时触发默认总时限；
不是某个测试单独挂起十分钟。修正错误名/参数的断言后，以同一测试集合、20 分钟总时限重跑。
进程集成首次 HTTP 生命周期用例的 poll-once 返回 0；未修改实现或测试，单独原样重跑通过。

## 命令与本地证据

```bash
make test-boundary-ci
GOFLAGS=-timeout=20m make test-unit-ci
make test-integration-ci
make test-vet-ci
go test -race ./bridge -run 'Test(SubscriptionMessage(Final|Passive)|GlobalSubscriptionMessage|MissionRecordStale)' -count=1
cd web && npx vitest run src/components/inspector/subscription-inspector.test.tsx
cd web && npm run build
make build
```

模型入口为 `TestSubscriptionCompletionModelReplay` 和 `TestGlobalSubscriptionMessagesModelReplay`，
使用 `CC_STAND_MODEL_REPLAY=1`、`CC_STAND_MODEL_REPLAY_BIN`、`CC_STAND_MODEL_REPLAY_OUT`。
本地证据目录 `/tmp/cc-stand-prompt-fix-20260911/` 中保留 baseline、L1/race、首次和最终 L2、
完整 Prompt、门禁日志及构建输出。L2 接收方证据在 `l2/completion-*.json`；最终选择链路在
`l2-selection-final/`，两组分别为 6 个和 12 个通过的 Turn，不计入首次失败场景。

## L3 与最终复查

真实链路使用独立实例、仅本人收件目标和精确正文，并在 DWS 代理处限制最多一次发送。
首次在 Agent 沙箱执行临时目录程序时被拒绝，未创建内部请求、未发送，已恢复生产本人触发
配置。补齐 canonical 路径后，临时二进制在沙箱外也以 signal 9 退出，不能归因于 Prompt。
标准 make build 产物通过沙箱内 CLI 与隔离 HTTP 预检后才进行一次有界重跑；不修改系统安全
设置，不放宽 DWS 目标、正文和发送次数检查。

真实业务链路已通过：默认接收方先提交普通最终 reply，取得 sent 后通过同一调用关联回传
sent；发起方接收并 ignore 收尾。DWS 独立回读只有一条唯一标识消息，完整正文匹配；本地
只有一个 sent attempt、两个内部消息，未创建 Mission。生产本人 trigger_scope 与发送策略
均回读确认恢复。接收与回传轮次无失败工具调用。

验收脚本曾只检查 Inbox 状态，在外部计划 sent、Agent 仍运行时提前判失败；随后直接检查
活动调用结束后的持久记录和钉钉回读，未重放或再次发送。发起方在等待阶段调用 sleep/head
被测试沙箱拒绝，之后正常收到内部回传；该夹具限制保留在证据中，不隐去失败调用。
真实链路和恢复证明位于 `/tmp/cc-stand-prompt-fix-l3-20260911/evidence/result.json`。

最终门禁：边界、定向 Go 回归、race、vet、7 项配置组件测试、Web 构建和 make build 通过。
完整单测在 20 分钟时限下跑完，唯一失败为已有 profile alias 用例的子进程
`WaitDelay expired before I/O complete`；未改该测试或相关实现，原样单独重跑通过。
进程集成同样保留首次 poll-once 返回 0 和原样重跑通过。两次整批运行不能记为全绿；
没有降低断言或修改业务代码以掩盖失败。

复查保留的产品限制：最终提交后的能力仅用于当前调用向当前请求回传，不延长业务 Turn，
不在重启后恢复。approval 先反馈待审批，后续批准及实际投递目前不会自动发起反馈轮次；
需要后续真实触发再核对。Mission 本身不调度、催办或自动汇总。
