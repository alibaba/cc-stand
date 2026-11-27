# 历史消息动作目标验证（2026-09-22）

风险等级：L3。消息寻址、模型历史输出与动作投递目标范围改变；实际外部平台仍通过原 Action Plan、
审批策略、revision/capability 和 unknown 恢复处理。

## 场景与基线

共用输入在 `bridge/action_message_targets_test.go`：当前轮只包含控制台指令，历史里有测试成员甲的
致谢与成员乙的提醒请求，两条消息都没有进入当前轮。真实模型回放复用同一指令、历史和 fake DWS。
基线提交为 `a39f2d84b`。

先添加测试，再改实现。基线结果：react、react-text、unreact、引用/@、message_sender 待办、
reply 命令与历史 message ID 展示均失败；原因分别为目标只在当前 item 内解析，以及 history 不输出 ID。
订阅隔离负例在基线即通过。

L2 随后暴露另一个入口缺陷：HTTP 已确认当前调用的 capability 有效，但旧 react/react-text
入口只向计划提交层传了 `DeferStaleInterrupt`，漏传 capability，导致误报 `stale_turn`。
先增加隐式 HTTP 回归，react/unreact/react-text 三个用例都复现失败，再补上授权信息传递。

## L1

定向确定性与 race 验证覆盖：

- 控制台对历史消息执行三种表情操作、引用与 @、指派待办；目标使用实际平台引用和发送者。
- 历史目标不进入当前 `Messages` 或触发去重索引。
- 未知 ID、只在其他订阅存在的 ID 整组拒绝，前面的有效动作也不投递。
- 审批前零写入；历史被修改、裁剪及服务重启后，仍使用最初保存的目标。
- 待审批回复编辑保留目标；reaction 后追加引用回复可解析新增目标，三档发送策略不重复贴表情。
- 旧轮次的自动表情清理不撤销后来的人工选择；清理使用原消息的平台/账号锁。
- 历史提供稳定 message ID，不把平台原始消息 ID 或发送者账号输出成可用 ID。
- 真正未知的历史消息仍归类为 `invalid_message_id`，不会误报成缺少活动轮次。
- 隐式 HTTP react/unreact/react-text 接受当前调用的授权；过期授权在计划提交前拒绝。

已通过的定向命令：

```sh
scripts/test-cc-stand-isolated.sh go test -race ./bridge ./cmd/cc-stand \
  -run '^Test(HistoricalMessage|HistoryExposesStableMessageTargets|.*ActionPlan|InternalReact|TurnActionMessageReferences|ReplyOutbound|Todo|.*TriggerReaction|.*ReactionOnly|.*ReactionThen)' -count=1
scripts/test-cc-stand-isolated.sh go test -race ./bridge ./cmd/cc-stand \
  -run '^Test(HistoricalMessage|HistoryExposesStableMessageTargets|.*ActionPlan|InternalReact|ImplicitReaction|.*TriggerReaction|ImplicitProxyTerminalCommandsSanitize)' -count=1
```

最终代码的边界、完整单测和进程/API 集成门禁均通过：

```sh
make test-boundary-ci test-unit-ci test-integration-ci
scripts/test-cc-stand-isolated.sh go vet ./bridge ./cmd/cc-stand
cd web && pnpm run build
```

完整单测中 bridge 469.344s，CLI 5.042s；集成测试 4.556s。最后一轮定向 race 通过
（bridge 56.567s，CLI 1.929s）。Web 构建、7 篇用户文档渲染、格式和差异检查也通过；Web
仍提示既有的 bundle 超过 500 kB，没有引入新前端代码。日志分别保存于
`/tmp/cc-stand-message-targets-complete-gates.log`、
`/tmp/cc-stand-message-targets-auth-fixed-race.log`、
`/tmp/cc-stand-message-targets-final-vet.log`、`/tmp/cc-stand-message-targets-web.log`。

完整单测首轮仅失败于 `TestBuildSystemMessageOnlyExposesExplicitMentionsWhenExtendedSendEnabled`
仍断言旧的“当前 Round 之外”限制；已将断言改为历史发言者规则并禁止旧限制。失败日志保留在
`/tmp/cc-stand-message-targets-gates.log`，未跳过失败用例。

## L2

`TestProxyModelReplayHistoricalMessageReaction` 使用生产 Codex App Server / gpt-5.5、真实
system/user prompt、history/react CLI 和内部 API。DWS 始终使用合成替身，分别断言 approval
生成一份草稿且零外部写入，auto/always 只向历史目标贴一次比心、不发送文字。

```sh
scripts/test-cc-stand-isolated.sh env CC_STAND_MODEL_REPLAY=1 \
  CC_STAND_MODEL_REPLAY_OUT=/tmp/cc-stand-message-targets-replay-fixed \
  go test ./bridge -run '^TestProxyModelReplayHistoricalMessageReaction$' -count=1 -v
```

初轮测试配置沿用旧回放的 `backend=exec`，但当前 Codex 已固定使用 App Server；已按实际传输
修正元数据。另一处测试接线错误是把 httptest 完整 URL 填入监听地址，导致 history 拼出错误 URL；
已改为 host:port。错误地址下模型曾读取授权上下文，触发原有回放泄漏门禁，该批次不算通过，
未放松任何门禁。保留失败日志与通过泄漏检查的失败记录。

修正服务地址后，三档策略的模型都已通过 history 读到两条消息及稳定 ID，但 react 遇到
`implicit_turn_context_expired`。诊断确认 HTTP 授权有效，问题出在上述入口漏传 capability；
这批失败记录保留在 `/tmp/cc-stand-message-targets-replay-final/`。

修复授权信息传递后，三档策略各回放一次，全部通过（整组 79.728s）。每份正式 record 都通过
原有工具调用配对与未脱敏数据泄漏检查，`proxy_invocation_count=capability_scan_count=1`。
三个场景均真实调用 history/react，选择 `history-thanks` / `比心`，历史消息未加入当前轮次。

| 策略 | 结果状态 | fake DWS 贴表情次数 | fake DWS 文字发送次数 |
| --- | --- | --- | --- |
| approval | draft | 0 | 0 |
| auto | sent | 1 | 0 |
| always | sent | 1 | 0 |

这些是修复后的功能回放，未进行重复采样稳定性评估。脱敏记录位于
`/tmp/cc-stand-message-targets-replay-fixed/`：

| 文件 | SHA-256 |
| --- | --- |
| historical_message_reaction_approval.json | c8a2a79565c0af038a08398a92974efbb5572f7b6afeac1159b6fdc76576f3e4 |
| historical_message_reaction_auto.json | 18c89838fc6378387d526160a5be81c18bc4520ee32174a42ba25d22acf07372 |
| historical_message_reaction_always.json | 738b130b77cfdbf8cd66a7fb0cb61bc962ae46fd8419b439c8a833c2a8d47e02 |

## L3 与范围

9 月 22 日的实现验证未执行真实钉钉聊天写入。9 月 23 日取得授权后，补充验证了控制台新一轮
引用订阅历史消息的两种真实发送：引用并 @、仅引用。两个动作的当前轮消息均为空，历史目标由
bridge 绑定后成功投递，DWS 回读的引用消息 ID 与目标一致。另验证普通 @，详见
[群聊提及和引用 L3](native-mentions-l3-2026-09-23.md)。

该 L3 不包含真实 react/react-text/unreact 或待办操作；这些能力仍只有本页的 L1/L2 证据，
不能据此声称真实贴表情成功。测试使用隔离服务，没有部署正式运行中的服务。
