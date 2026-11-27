# ACP prompt 内部错误有界恢复验证（2026-09-18）

基线：`origin/main@d5116b870`（v2.6.3）。风险等级 **L2**：扩展内部错误恢复范围和次数，
继续使用已有的模型可见恢复指令和同一会话。没有修改生产配置或部署服务。

## 行为与边界

- `session/prompt` 的 typed ACP `500` 和分类为 `internal` 的 `-32603` 共用恢复流程。
- 每次随机等待 1～3 秒，同一 Round 最多额外恢复两次；错误码改变或重启不重置额度。
- 延续原会话和已有工具结果，不重新投递原始任务，不创建新会话兜底。
- `-32603` 的断连、取消、超时，以及其他方法和普通工具/文本错误，不新增恢复。
- 等待可取消，等待后重新检查轮次、人工裁决和 unknown；不改变审批和发送幂等边界。
- 进度显示实际错误码、等待秒数和尝试序号；不把通用内部错误归因为 HTTP 429。

## L1

基线先加入 `TestPromptInternalErrorRecoveryClassification`：普通和包装的 prompt `-32603`
均不能进入恢复，两项断言失败。实现后定向测试通过。

覆盖范围：

- fake ACP 协议：initialize 失败一次，随后 prompt 先返回 500、再返回 -32603，第三次成功；
  精确断言 initialize 两次、session/new 一次、session/prompt 三次、消息游标只推进一次。
- 已完成工具结果后的原会话续接；恢复指令不携带原始任务重放；真实等待不短于进度承诺值。
- 连续和交替内部错误在第三次失败后停止；保留最后一次错误码与实际尝试次数。
- 持久额度在重新进入和 SQLite 重开后仍为两次；不进入其他工具/缺失 session 的重放路径。
- 等待期间取消、被后继轮次替代、外部结果 unknown、已有草稿，均不会发出第二次 prompt。
- 既有审批、发送、关闭失败和错误脱敏回归；并发检查。

| 检查 | 结果 |
| --- | --- |
| `make test-boundary-ci` | PASS |
| `make test-unit-ci` | PASS，19 个包通过测试，2 个包无测试文件 |
| `make test-integration-ci` | PASS |
| ACP 定向测试，通过隔离 DWS wrapper | PASS |
| 同一范围 `go test -race`，通过隔离 DWS wrapper | PASS |
| `go vet ./agent/acpsession ./bridge` | PASS |
| `node --test web/scripts/docs.test.mjs web/scripts/docs-search.test.mjs` | PASS，7/7 |
| `git diff --check` | PASS |

定向回归和并发检查命令：

```sh
scripts/test-cc-stand-isolated.sh go test ./agent/acpsession ./bridge \
  -run 'Test(ACP|PromptInternalError|ProviderRPCErrors)' -count=1
scripts/test-cc-stand-isolated.sh go test -race ./agent/acpsession ./bridge \
  -run 'Test(ACP|PromptInternalError|ProviderRPCErrors)' -count=1
```

文档测试首次因新工作树没有 Web 依赖失败；复用依赖版本一致的本地安装后通过。
没有修改 Web 源码或生产依赖安装。

## L2：已尝试，未通过

增加 `TestACPPromptInternalErrorModelReplay`：使用生产 Hermes ACP adapter、隔离 HOME、
macOS 文件访问沙箱及替身 DWS；真实两步工具任务的前两次 prompt 返回被 shim 替换成
`-32603`，最后必须完成剩余工作，并断言两个临时文件分别仅被追加一次。

实际命令：

```sh
CC_STAND_MODEL_REPLAY=1 \
CC_STAND_MODEL_REPLAY_OUT="$PWD/tmp/acp-internal-retry-20260918/model" \
go test ./bridge -run '^TestACPPromptInternalErrorModelReplay$' -count=1 -v
```

本机模型服务返回 HTTP 502，下游连接被拒绝，任务未完成，回放自动断言 FAIL。
记录中两次恢复进度为 2/3、3/3，均等待 2 秒，恢复计数为 2；但没有完成真实模型工具任务，
这些数据仅证明恢复路径被调用，不能充当“不重复工具操作”的 L2 通过证据。

失败记录保留在忽略目录 `tmp/acp-internal-retry-20260918/model/`，原生模型入口和运行服务未修改。
网络出口未做全面限制，实际边界为隔离 HOME、用户目录访问沙箱和替身 DWS；不扩大隔离声明。
需要可用模型入口后重新完成这项回放。没有复现真实 aone 限流，也没有其他 ACP Agent 的真实回放。

## L3

不适用：本次没有新增外部业务动作，未进行真实钉钉发送或生产部署，真实 DWS 写入为 0。

## 与 guardian 启动恢复合并验证

两项变更合入同一 CR 后，保留 guardian 的启动诊断与三次进程启动上限，也保留 prompt
每轮两次持久恢复额度。新增组合回归以同一 Round 先产生 guardian 2/3、3/3 启动进度，
再返回两次 prompt 内部错误，最后成功；断言只创建原 session、prompt 总共三次、额度为二、
输入游标仅推进一次，并分别检查两类进度。该组合用例使用替身启动进度；真实 guardian
握手、进程清理和 ACP 请求计数由 runtime/acpsession 的相邻测试覆盖。

| 合并后检查 | 结果 |
| --- | --- |
| `make test-boundary-ci` | PASS |
| `make test-unit-ci` | PASS，19 个包通过测试（含缓存结果），2 个包无测试；bridge 589.576 秒 |
| `make test-integration-ci` | PASS，7.797 秒 |
| runtime/acpsession/bridge 定向 `go test -race` | PASS |
| 新增组合回归及相邻启动进度用例 `go test -race` | PASS |
| `go vet ./agent/runtime ./agent/acpsession ./bridge` | PASS |
| 文档测试 | PASS，7/7 |
| `git diff --check` | PASS |

定向 race 使用隔离 DWS wrapper：

```sh
scripts/test-cc-stand-isolated.sh go test -race ./agent/runtime ./agent/acpsession ./bridge \
  -run 'Test(ACP|PromptInternalError|ProviderRPCErrors|Guardian|Owned)' -count=1
scripts/test-cc-stand-isolated.sh go test -race ./bridge \
  -run '^TestACP(GuardianStartupProgressUsesActualAttempts|StartupProgressVisibleBeforeSendReturnsAndDoesNotBecomeOutput|StartupInterruptedDoesNotOverwriteDurableMarkerOrCursor)$' -count=1
```

合并后的隔离 Hermes L2 回放再次 FAIL：模型入口仍返回 HTTP 502，下游连接被拒绝，
没有工具事件，未完成合成任务。两次恢复分别等待 3 秒和 1 秒，进度为 2/3、3/3，
持久计数为二；这只能证明有界恢复被执行，不能证明真实模型正确续接或写入不重复。
完整脱敏记录位于忽略目录 `tmp/combined-acp-retry-verification/model/`，真实 DWS 写入为零。

边界检查首次误扫到旧诊断证据 `.go` 文件，改以 `.go.txt` 保存证据后通过；没有增加产品包。
