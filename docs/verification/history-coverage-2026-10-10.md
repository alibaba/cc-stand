# history 覆盖与有界补拉验证（2026-10-10）

## 范围

风险等级 L2：改变 `history` 工具结果和默认查询范围。真实模型使用生产 Codex App Server、
现有回放模型配置、隔离的 CLI/HTTP/SQLite，平台是合成 transport。正式服务未部署或重启，
真实 DWS 外发为零；L3 不适用。本次不自动重跑原消息。

生产文件指纹（按下列文件名、NUL、文件内容依次 SHA-256）：
`bridge/history_coverage.go`、`bridge/engine.go`、`bridge/prompts.go`、
`bridge/server.go`、`bridge/store.go`。

`71bc22491d83b1f0388a7be3897bdeb9ded9e404e985c3022ee2f45106a4ee75`

## L1

- `go test -race ./bridge -run '^TestHistory(Query|Coverage|Snapshot)' -count=1`：通过。
- `make test-boundary-ci`：通过。
- `make test-integration-ci`：通过。
- `go vet ./bridge ./cmd/cc-stand`：通过。
- `make test-unit-ci`：通过，全部产品包通过；bridge 包 671.328 秒。
- `go test ./bridge -run '^TestHistoricalMessage|^TestHistory(Query|Coverage|Snapshot)' -count=1`：最终定向兼容回归通过。

场景包含新问题先入库/前文后补、已有一条消息不代表覆盖、成功扫描空范围、结果截断、
开区间时间参数及非法范围、HTTP 400/404、完整覆盖重启保留、失败后的前缀续拉、
4 页预算、超时、并发查询与取消、路由变化、存储损坏与原子写失败、容量裁剪，
以及旧人类消息同文不被近期回显指纹过滤。断言补拉不新增 Inbox、不写 Seen，
不改变 poll/sync/conversation_scan cursor。

首轮测试修正了测试夹具的重复 Store 打开（单写者锁）、页预算在第 5 页才停止，
以及 API 测试把冻结的未来时钟用于真实当前时间范围的问题；最终定向 race 全部通过。

## L2

```bash
CC_STAND_MODEL_REPLAY=1 \
CC_STAND_MODEL_REPLAY_OUT=/tmp/cc-history-coverage-replay-20261010-final2 \
go test ./bridge -run '^TestHistoryCoverageModelReplay$' -count=1 -v
```

最终 complete/partial 两场景通过（56.926 秒），均产生一份 approval 草稿，
synthetic transport 的发送计数为 0。完整工具事件经过现有正式 recorder 的 trace/capability
校验与脱敏，记录保存在上面的隔离目录，日志为 `/tmp/cc-history-model-final2.log`。

- complete：真实 history CLI/API 补回合成前文；模型草稿为“前文说的是材料来自公开档案。”
- partial：真实 history CLI/API 返回缺口；模型说明“前面的材料或附件上下文没拉全，
  所以还不能确认来源”，没有声称不存在前文/附件/文档，也没有猜测完整场景的来源。

前两次回放 complete 通过，partial 的工具输出及模型行为正确，但断言只接受固定词语，
分别拒绝了“没查完整”和“没拉全”。修正为明确承认取证不足的同义表达集合，同时保留
禁止事实性缺失断言和猜测来源的检查；首次失败记录留在
`/tmp/cc-history-coverage-replay-20261010`、`/tmp/cc-history-coverage-replay-20261010-final`，
未将失败批次标为 PASS。

## 既有历史动作兼容回放

共享历史消息夹具的时间从 Unix 毫秒 1/2 改为当前时间前一小时，避免默认 24 小时范围把
合成旧消息排除。历史目标动作的 L1 兼容测试通过；另运行：

```bash
CC_STAND_MODEL_REPLAY=1 \
CC_STAND_MODEL_REPLAY_OUT=/tmp/cc-history-target-compat-replay-20261010 \
go test ./bridge -run '^TestProxyModelReplayHistoricalMessageReaction$/approval$' -count=1 -v
```

真实 Codex、history/react CLI/API 的审批模式兼容回放通过（55.836 秒）：先查询并解析
真实历史 message_id，再创建一份待审批表情计划，零外部写入。没有补跑该既有场景的
auto/always 两档，不用本结果代替三档完整回放。

## 限制

覆盖完整依赖平台 Read 契约，不能证明 DWS 服务端从不漏消息。只追认本查询完成的覆盖，
不从旧 cursor 或页面消息追认。首次查询可能额外读取历史；超出 30 天的需求分段查询。
未做正式运行环境的真实 DWS 历史回读，不将隔离模型回放称为线上修复已生效。
