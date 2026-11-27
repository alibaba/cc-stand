# 群聊原生提及修复验证（2026-09-22）

风险等级 L3：修复外部消息的 mention 编码。模型的目标选择协议不变，身份仍由 bridge 校验，
普通发送和引用发送仍经过 Action Plan 与既有发送策略。9 月 22 日完成隔离的 L1/L2；
9 月 23 日取得授权后，补齐普通 @、引用并 @、仅引用三种群聊外部链路验证，见
[L3 验证记录](native-mentions-l3-2026-09-23.md)。未部署运行中的服务。

## 问题和基线

本机 DWS `chat message send --help` 明确要求同时传递 `--at-open-dingtalk-ids` 和正文中的
`<@openDingTalkId>`。`reply --help` 声明会自动补齐缺失占位符。旧 `FormatOutboundContent`
只在提醒对象等于 anchor 发送者时添加 `@姓名`，其他成员则不加前缀，普通 send 始终缺少原生编码。

先增加从适配器 Prepare 到 Deliver 的合成回归，并将审批回归中的错误 `@姓名` 断言改为原生编码，
再修改实现。五个适配器场景和审批发送均按预期失败，日志：
`/tmp/cc-stand-native-mentions-baseline.log`。没有使用用户聊天内容或实际员工身份作为测试数据。

## L1

- 普通群发、当前发送者、额外成员、多成员、引用 A 同时提醒 B，均检查实际 DWS 正文与 ID 参数。
- 已有占位符不重复添加；文本声明保留；单聊不生成群 mention；普通 `@姓名` 不自动推断身份。
- 历史消息目标分别经过 approval/auto/always：审批前零发送，历史裁剪后批准仍发送一次真实 mention。
- 回显同时识别原生编码与已保存成员的显示名形式，不把无 mention 的裸正文误判为回显。
- 实时回显与持久历史回读都能绑定已发送消息；先复现渲染后无法绑定的问题，再补充完整等值匹配。
  该回归的失败日志：`/tmp/cc-stand-native-mentions-binding-baseline.log`。

定向验证已通过：

```sh
scripts/test-cc-stand-isolated.sh go test ./bridge ./platform/dingtalkdws \
  -run '^Test(HistoricalNativeMentions|PrepareAndDeliverNativeMentions|ApproveAtSenderDraftPreservesAtOpenID|RecentOutboundEchoes|BindOutbound|ReconcileUnconfirmed|.*Recall|.*Quoted|.*Mention)' -count=1
```

bridge 16.131s，DWS 适配器 9.280s。同一命令增加 `-race` 后通过（bridge 25.583s、适配器
13.662s）。`go vet ./bridge ./platform/dingtalkdws`、Web 构建、7 篇用户文档渲染通过。
最终 `make test-boundary-ci test-unit-ci test-integration-ci` 全部通过：bridge 完整单测 481.556s，
进程/API 集成 4.383s，其他包通过或命中相同源码测试缓存。日志：
`/tmp/cc-stand-native-mentions-final-gates.log`。
L2 场景输入明确为 v2 后，共用的 L1 fixture 也重新通过（2.053s）。

首轮完整单测只有 `TestReplyDeliveryAndEchoDoNotDependOnRef` 失败：旧断言要求恰好一个
回显指纹，而原生提及需要同时接受 wire 与已绑定成员显示名两种形式。已更新为精确检查这两种
形式，并保留不同 ref 的正文与回显必须一致的原断言。日志保留在
`/tmp/cc-stand-native-mentions-gates.log`；其余包包括 DWS 全部单测通过（73.630s）。
更新的回显断言单独通过 race（2.945s），随后最终完整门禁通过，没有跳过该用例。

## L2

`TestProxyModelReplayHistoricalNativeMention` 与 L1 共享合成历史、指令和 fake DWS。
生产 Codex App Server / gpt-5.5 查询 history 后提交真实提醒对象，自动断言仅发一条普通回复、
目标为指定历史消息的发送者、原生占位符与 ID 参数一致。approval 不写入，auto/always 各写一次。

```sh
scripts/test-cc-stand-isolated.sh env CC_STAND_MODEL_REPLAY=1 \
  CC_STAND_MODEL_REPLAY_OUT=/tmp/cc-stand-native-mentions-replay-final \
  go test ./bridge -run '^TestProxyModelReplayHistoricalNativeMention$' -count=1 -v
```

首轮指令只要求使用 reply，auto 模型选择了功能等价的 act，虽然目标、正文和动作正确，仍因入口
断言失败；approval/always 通过。该批次不算整组通过，保留于 `/tmp/cc-stand-native-mentions-replay/`。
将共同输入明确为允许正常的 reply/act 两种入口并标记为 `native-mentions-v2` 后，三档重新各跑
一次，全部通过（整组 112.447s）；没有跨输入版本拼接结果。

| 策略 | 状态 | fake DWS 普通发送次数 | 原生占位符与提醒 ID |
| --- | --- | --- | --- |
| approval | draft | 0 | 已准备，待审批 |
| auto | sent | 1 | 匹配同一历史成员 |
| always | sent | 1 | 匹配同一历史成员 |

每份正式记录均通过工具调用配对和未脱敏数据泄漏检查，
`proxy_invocation_count=capability_scan_count=1`。这属于功能回放，没有做重复采样稳定性评估。
模拟平台结果不作为 L3 证据；9 月 23 日的真实聊天写入证据单独记录在上述 L3 文档中。

最终脱敏记录位于 `/tmp/cc-stand-native-mentions-replay-final/`：

| 文件 | SHA-256 |
| --- | --- |
| historical_message_native_mention_approval.json | 2d691ff106d538bc9bb74acd60e1f8be7161f563cd45261ad02dad38fca2fcdb |
| historical_message_native_mention_auto.json | 61f56e7f3151353b7ba86d88b4afa341289d933232b8fce5a420e5c62cd30177 |
| historical_message_native_mention_always.json | b33560eb9362a0fef51dde5b6d9ea3abe8f5c678b5dc524d311b18b4ec434144 |
