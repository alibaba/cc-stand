# 已读自聊优先扫描验证（2026-10-10）

用户反馈本地部署后，自聊的新消息不能及时收到。经官方 DWS CLI 只读检查，
自聊不在未读列表，但指定会话读取和单聊增量读取能返回两条新消息。
订阅启用、身份与组织匹配、触发范围为 `all`，没有触发关键词。
原轮询的全账号历史补偿积压约两天，单轮补偿曾耗时约 84 秒，普通会话扫描位于它之后，
补偿失败还会跳过本轮普通扫描；因此已读自聊依赖的兜底采集出现明显延迟。

## 改动与边界

- unread 摄取后、mentions/list-all 之前，为每个 profile 至多增加一个自聊扫描位。
  候选是启用的 user 订阅且 `owner_name` 非空，继续按已确认组织路由。
- 与普通扫描共用分页摄取、连续覆盖游标、Seen、collector key、至少一分钟间隔、
  限流、失败退避和跨组织隔离。成功扫描后本轮不再占用普通扫描位。
- 保留普通扫描的公平选择；不清空或重置历史游标，不改变模型 prompt、工具、
  回显判断、触发条件和审批/发送策略。下一轮仍受当前轮耗时影响，不承诺秒级响应。

设计见 [poll cursor 设计](../poll-cursor-design.md)，用户说明见
[故障排查](../user-guide/troubleshooting.md)。

## L1 工程验证

合成场景让 unread 返回空，将 profile 历史游标设置为两天前，并让 `list-all` 首次失败。
断言自聊先于历史补偿拉取，消息已落盘且 Seen，自聊 coverage 正常推进，失败的 profile
游标不变。再次轮询时普通订阅仍获得扫描位，自聊受共用的一分钟间隔约束，消息不重复。
补丁前，该场景在“已读自聊未进入本地消息和 Seen”的断言失败。

| 检查 | 结果 |
| --- | --- |
| 自聊优先、unread/profile 摄取、自订阅回归（race） | PASS，14.568 秒 |
| 共享 profile 摄取场景与自聊优先（race） | PASS，12.740 秒 |
| profile、会话扫描、跨组织与 PollOnce 相关回归 | PASS，129.396 秒 |
| `make test-boundary-ci` | PASS |
| `make test-unit-ci` 全部产品包 | PASS；bridge 573.732 秒，CLI 8.745 秒 |
| `go vet ./bridge`、`git diff --check` | PASS |
| `make build VERSION=v2.6.5+qwenwork.local COMMIT=32071f07-qwenwork-self-scan-local` | PASS |
| 安装候选二进制的进程/API 集成，隔离配置和替身 DWS | PASS，5.444 秒 |

## 补充 L2 真实模型回放

确定性摄取与真实模型共用 `self_read_catchup_failure` 场景。替身 DWS 提供合成的
已读自聊消息、空 unread 和失败的历史补偿；生产 bridge worker 将该消息送到真实
Codex exec / gpt-5.5。自动断言只有一个轮次、正确的待审批回复和 Action Plan，DWS 写入为零。
不是直接调用模型后人工判断回复。

```bash
CC_STAND_MODEL_REPLAY=1 \
CC_STAND_MODEL_REPLAY_OUT=/tmp/cc-stand-self-scan-model-replay-20261010 \
go test ./bridge -run '^TestProfileIngressModelReplay/self_read_catchup_failure$' -count=1 -v
```

PASS，子场景 55.23 秒，Go 包总计 57.841 秒。脱敏的提示词、回复、Action Plan、事件和
自动断言元数据保存于 [回放记录](self-chat-scan-2026-10-10.json)，SHA-256 为
`831a99d83114f3da2b2efdf5642af2927566949f61873582d6001d1a57aed406`。

## 本地部署与运行观察

- 用户要求修复正在运行的本地版本。备份旧二进制、配置、SQLite 一致性快照及文件哈希后，
  正常终止独立 server，原子安装新二进制并恢复 daemon。
- 安装位置仍为 `~/.cc-stand/bin/cc-stand`，运行方式为 standalone/embedded Web，
  版本 `v2.6.5+qwenwork.local`，commit 戳 `32071f07-qwenwork-self-scan-local`，
  build time `2026-10-10T09:27:17Z`。它包含未提交改动，不是正式发布。
  二进制 SHA-256：`67acd182b93b553fc586880123c8cc49ae01f5f727f146f32c2caff1a639eae6`。
- 运行服务 PID 70685；daemon_running=true，poll.failed=false，成功轮询时间继续推进。
  DWS installed/authenticated/version_ok/self_ok 均为 true，13 个订阅 ID 保留且唯一。
- 配置 SHA-256 与本次备份一致，SQLite quick_check 为 ok。备份基线的 165 个订阅、记忆、
  消息文件全部存在；162 个哈希不变，3 个 JSON 随自然采集/运行更新。
- 17:15:38 和 17:17:12 的两条消息均已在本地记录中，Seen=true，且 durable round 索引
  指向同一轮。该轮其实由**更新前的旧路径**在 17:25:11 创建，本地状态在 17:28:53 为 sent。
  这证明旧逻辑会延迟补到，不能把这两条消息的处理归因于 17:31 部署的新补丁。
  新版本继续推进自聊会话 coverage，没有为这两条已处理消息重复创建轮次。
  一致性快照中的自聊 coverage 为 `2026-10-10T09:23:57.953Z`，更新后只读检查已推进到
  `2026-10-10T09:38:47.786Z`。

本次没有主动发送真实测试消息，没有独立回读验证该自然轮次的下游送达，也没有在新版本上
完成新的真实入站到外发 L3 测试。已验证的新行为边界是合成故障场景下的 L1、真实模型 L2，
以及新服务的身份、轮询和游标推进。千问办公认证、额度、App 任务列表与媒体生成不属于此修复。
