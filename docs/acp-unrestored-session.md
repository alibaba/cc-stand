# 未绑定的 ACP 会话恢复

## 背景

Proxy 每个 Turn 对实现 `StartBoundSessionEnv` 的 agent（包括 Hermes）关闭当前 transport，
再用 store 里的 session id 调用 `session/resume` 或 `session/load`。ACP 的
`ResumeSessionResponse` / `LoadSessionResponse` 不返回 session id；客户端必须继续使用
请求里的那个 id。

Hermes 的 ACP 会话只活在当前 `hermes acp` 进程里。进程被关掉之后再 resume 同一个 id，
适配器会打出 `resume_session: session <id> not found, creating new`，在进程内新建另一个
id，但 resume 响应里没有这个新 id。随后 `session/set_model` 按旧 id 查不到会话，返回
ACP `-32603`；没有 set_model 时，`session/prompt` 打出 `prompt: session <id> not found`，
并返回 `stop_reason=refusal`，没有任何 session update。

bridge 把这个空的 `EventResult`（`done=true`，无文本）当成一轮正常结束，再映射成
`Agent 未产生最终文本，也未提交终态动作（reply/act/ignore/execute）`。失败发生在约 2 秒内，
Hermes agent 日志里没有该轮推理。删掉 `sessions` 与 `session_config_hashes` 里该订阅的
proxy key 之后，下一轮走 `session/new`，prompt 使用响应里的新 id，于是恢复。

这不是配置项。判据是：同一持久化 session id 上一轮能 `end_turn` 并带出文本，下一轮在
新进程上 resume 后只有一条 `stop_reason=refusal` 的空 result，或 setup 停在
`acp: set model` / `acp: set mode`。

## 不变量

- resume/load 的成功响应仍然不触发静默 `session/new`。空 id、null 响应、未宣告能力继续失败。
- resume 或 load 之后，`session/set_model`、`session/set_mode` 失败，错误保留阶段名
  （`acp: set model` 或 `acp: set mode`），并附带 `stored session could not be resumed`。
  全新 `session/new` 上的同类失败不附带这句，避免把错误的模型配置当成可丢弃会话。
- resume 或 load 之后，`session/prompt` 以 `stop_reason=refusal` 结束，且本轮没有任何
  agent 文本、思考或工具，则终态是错误而不是空的 `EventResult`。错误写明阶段 `acp: prompt`
  和 `stop_reason=refusal`。已经产出文本、思考或工具的 refusal 仍是完成的一轮。
- 全新会话上的空 refusal 保持空 result，不按未恢复会话处理。
- bridge 用既有 `isMissingResumeSessionError` 识别上述签名：清掉持久化 session id，
  同一轮只再启动一次新会话。第二次仍失败则把带阶段名的错误交给上层，不再循环。
  已消耗 ACP prompt 恢复额度的 Round 不借这条路径重放。

## 状态归属

持久化 session id 仍由 bridge store 持有。`agent/acpsession` 只判断当前连接里请求的 id
有没有被后续 setup 或 prompt 接住，不读 Hermes 日志，也不解析 provider 原文。
清 id 与一次重试的所有权在 `bridge/engine.go` 的 missing-resume 分支，和
Claude/Codex 的 “conversation not found” 共用额度与失败方向。

## 失败模式与取舍

- 带文本的 refusal 不重试，避免把模型已经给出的拒绝当成会话丢失再跑一遍。
- 空 refusal 无法从协议上区分「会话 id 未绑定」和「模型拒绝且一字未写」。只在
  resume/load 之后、并且本轮没有任何输出时才回退。全新会话的空 refusal 仍走原来的无终态输出。
- prompt 已经执行过工具或写出思考时不回退，避免重放已产生副作用的一轮。
- `session/prompt` 的 `-32603` / `500` 仍走 [ACP 有界重试](acp-bounded-retry-design.md)，
  不因本签名改成新会话。
- 每次进程重启后的第一次 resume 仍会失败一次再新建。这是协议响应不携带新 id 时的代价；
  不在 resume 成功时猜测 provider 换了 id。

## 验证

风险等级 L1：改的是会话恢复的失败分类和既有一次重试，不改模型可见提示词、工具协议或发送策略。

确定性复现：

```bash
go test ./agent/acpsession/ -run 'TestResumedEmptyRefusalIsUnrestorable|TestRefusalWithTextStaysACompletedTurn|TestFreshEmptyRefusalIsNotAResumeFailure|TestResumeSetupFailureNamesStageAndSession' -count=1
go test ./bridge/ -run 'TestUnrestoredResumePromptRetriesFreshInRound|TestUnrestoredResumeSetupRetriesFreshInRound' -count=1
```

假 ACP 用固定 session id `fixed-session`：resume 成功后，prompt 返回 `stop_reason=refusal`
且没有 update。未修复时这是一条空的完成 result；修复后终态错误含 `acp: prompt` 与
`stop_reason=refusal`。bridge stub 用同一签名断言同一轮会再 `StartSession("")` 一次。

L2/L3 未跑：没有对运行中的 Hermes 或钉钉投递做真实回放。
