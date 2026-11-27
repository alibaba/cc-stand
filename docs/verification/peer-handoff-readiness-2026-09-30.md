# 对端能力面交叉验证（2026-09-30）

对端工作树 `/Users/ukyo/herdr-f-data/handoff-smoothness-sdd`，分支 `docs/handoff-smoothness-sdd`，commit `a9dfd4d2`。CLI 是该树的 `.venv/bin/task-intake`。cc-stand 用工作树里的 `go run ./cmd/cc-stand doctor`，配置是 `/tmp/cc-stand-peer-doctor/config.yaml`。没有改 `~/.cc-stand/config.yaml`，没有重启 daemon，没有替换 `~/.local/bin/cc-stand`。

临时配置只放一条声明了 `handoff_requires` 的订阅，`data_dir` 在 `/tmp`，`server_addr` 是 `127.0.0.1:9`。doctor 只对订阅声明过的能力做 missing/ready 判定；没有声明时，对端 `available=false` 不会被说成缺失。

## 真实信封

`task-intake handoff capabilities --json` 退出码 0，耗时约 1.24s。`schema_version` 为 `handoff-capabilities/v1`，`version` 为 `0.36.2`。`intents` 有三项：

| intent | available | requires | since | reason |
| --- | --- | --- | --- | --- |
| `work_item_admit` | true | `[]` | null | null |
| `work_item_admit_preview` | true | `[]` | null | null |
| `mr_review_admit` | false | 10 个 flag | 非空字符串 | 本版本 work-item admit 没有 MR 评审事实参数 |

`identity.account` 有值。doctor 的 `peer_handoff` 段不复制该字段。

`mr_review_admit.requires` 里的 flag 名是 `--mr-review-merge-request-number`、`--mr-review-repository-or-project`、`--mr-review-review-policy-version`、`--mr-review-previous-head-commit` 等。doctor 不读这份列表，只读 `available`。它和先前规则文本里的九个 `--mr-review-*` 不是同一组名字。本轮没有改规则契约。

解析修正：`reason` / `since` 按可空字符串解码，`requires` 按字符串数组解码。空数组和 `null` 不再把整份信封判成「能力面不是 JSON」。多出来的 intent 键继续忽略，不参与判定。

## 负例

订阅声明 `mr_review_admit`。对端该能力 `available=false`。

```sh
go run ./cmd/cc-stand doctor \
  --config /tmp/cc-stand-peer-doctor/config.yaml \
  --task-intake /Users/ukyo/herdr-f-data/handoff-smoothness-sdd/.venv/bin/task-intake
```

退出码 0。文本：

```text
peer_handoff: fail — 能力缺失 mr_review_admit（mr_review_admit：本版本 work-item admit 没有 MR 评审事实参数）
  修复: 升级 task-intake，直到 task-intake handoff capabilities --json 里这些 intent 的 available 为 true：mr_review_admit
subscriptions: 1
```

同一命令加 `--json` 也是退出码 0。`peer_handoff` 为 `status=missing`、`ok=false`、`blocking=false`、`missing=["mr_review_admit"]`、`peer_version=0.36.2`。server 连不上 `127.0.0.1:9` 时 doctor 仍打印其余检查，不以 peer 缺失退出非 0。

## 正例

stub `/tmp/cc-stand-peer-doctor/task-intake-ok` 打印同一形状的信封，三个 intent 的 `available` 都为 true，`requires` 为 `[]`，`since` 与 `reason` 为 null，并带一个额外 intent。

```sh
go run ./cmd/cc-stand doctor \
  --config /tmp/cc-stand-peer-doctor/config.yaml \
  --task-intake /tmp/cc-stand-peer-doctor/task-intake-ok
```

退出码 0。文本：

```text
peer_handoff: ok — 已声明能力均可用：mr_review_admit
```

`--json` 退出码 0。`status=ready`、`ok=true`、`blocking=false`、`peer_version=stub`。

## 测试

`go test -count=1 ./cmd/cc-stand/ -run 'TestPeerHandoff|TestSubsImportRequires'` 退出码 0。其中 `TestPeerHandoffProbeAcceptsPublishedNullsAndExtraIntents` 覆盖空 `requires`、`since=null`、`reason=null` 和额外 intent。
