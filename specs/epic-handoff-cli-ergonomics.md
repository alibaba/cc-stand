# Epic: 交接 CLI 可用性与自证

> 状态：S1 已实施（`bfcf0865b`）｜ S2 已实施（`bec536f69`）｜ S3 待裁决 ｜ S4 待裁决 ｜ G1 已裁决：接受人类账号（本轮实施） ｜ 分支：`feat/handoff-cli-ergonomics` ｜ 基线：`origin/main`（`b162d19e`）
>
> 证据：cc-stand 仓 `docs/verification/review-invite-handoff-dryrun-2026-10-10.md`
> （2026-10-10 真机演练，原文照录）。演练当时的 cc-stand 是 `v2.6.6` / `1c95ee63`。
> 本工作树 `cmd/cc-stand` 相对该提交无差异，下面的退出码与字节数在同一二进制上复核过。

## 背景

评审邀请交接的规则第 0 步要确认两件事：对端 `task-intake handoff capabilities --json`
里 `mr_review_admit` 可用，以及本机 `cc-stand handoff-id` 带得了 `--stable-key`。
对端已经是机器可读信封。本机这一侧仍在读帮助文本，而且有的帮助文本按退出码看是失败。

本机复核的三条事实：

1. **`handoff-id --help` 退出码是 1，用法在 stderr。**

   ```sh
   cc-stand handoff-id --help
   ```

   退出码 **1**，stdout **0** 字节，stderr **351** 字节，开头是 `Usage of handoff-id:`，
   其中有 `-stable-key`。`runHandoffIDCommand` 用 `flag.ContinueOnError`，`fs.Parse`
   把 `flag.ErrHelp` 和真正的解析错误一样 `return 1`。

   对照：

   ```sh
   cc-stand subs edit --help
   ```

   退出码 **0**，stdout **0** 字节，stderr **1841** 字节（flag 用法）。`subs edit` 走
   `flag.ExitOnError` / `mustParseCLIArgs`，帮助请求按标准库语义退出 0。

   演练规则第 0 步只检查帮助文本里有没有 `stable-key`（F4），所以这条退出码 1 没有把演练判失败。
   任何按退出码判断「命令是否可用」的消费方都会把一次成功的帮助请求当成失败。

2. **`subs message --help` 退出码是 1，而且没有用法。**

   ```sh
   cc-stand subs message --help
   ```

   退出码 **1**，stdout **0** 字节，stderr **恰好 28** 字节：`error: flag: help requested`。
   `runSubsMessage` 把 FlagSet 输出设成 `io.Discard`，解析错误交给 `fatalErr`，用法被丢掉。
   `-h` 同样是这 28 字节、退出码 1。

3. **自端能力检查在解析人类可读文本，不是在读机器事实。**

   规则第 0 步和 `requires_self` 的修复文案都要求 `handoff-id --help` 里出现 `stable-key`。
   doctor 内部已经有 `handoffIDDeclaresStableKey()`：对同一组 flag 做 `Lookup("stable-key")`，
   `selfHandoffAvailable` 用它判断 `mr_review_stable_key`。这个布尔值没有命令行出口。
   帮助文本改一行、或退出码被当成失败，规则和 doctor 就会各说各的。

## 非目标

- 不改 `handoff-id` 成功时的 JSON 回执，不改 `--stable-key` 的键空间和指纹冲突行为。
- 不改订阅规则、模板文案、`requires_self` 的存储字段。
- 不实施 S3、S4；G1 按 2026-10-11 裁决改为接受人类账号，在本 Epic 实施。
- 不改 `flag.ExitOnError` 已经退出 0 的 verb（`subs edit`、`reply`、`execute` 等）的正常执行路径。

## Stories

### S1 一次性 verb 的 `--help` 语义统一为 exit 0

状态：已实施（`bfcf0865b`）。

**现象。** 上面第 1 条。同一仓库里 `ContinueOnError` 且把 `flag.ErrHelp` 当失败的 one-shot verb，
`--help` 同样退出非 0。复核时退出码非 0 的还有：

| 命令 | 退出码 | 用法 |
| --- | --- | --- |
| `todo --help` | 1 | 只有 `unknown todo command "--help"` |
| `todo list --help`、`todo get --help` | 1 | stderr 只有 `flag: help requested`（21 字节） |
| `mission --help` | 1 | 错误前缀包着用法 |
| `mission list\|start\|show\|update\|archive --help` | 1 | stderr 只有 `error: flag: help requested`（28 字节） |
| `act --help`、`react --help`、`react-text --help`、`unreact --help`、`ignore --help` | 1 | stderr 只有 `flag: help requested` |
| `progress --help` | 1 | stderr 已有 `Usage of progress:`，随后仍按解析错误退出 |
| `rich --help` | 2 | `unknown rich command "--help"` |
| `rich list --help`、`rich read --help` | 1 | stderr 只有 `flag: help requested` |
| `rich search --help` | 2 | `unknown rich search flag "--help"`，另附一行用法 |
| `prompt show\|edit\|set\|preset\|reset\|preview --help` | 1 | stderr 只有 `error: flag: help requested` |
| `prompt subscription --help` | 1 | 未知子命令，错误里夹着整段 prompt 用法 |
| `prompt subscription show --help` | 1 | 在 flag 解析前被当成缺订阅 ID |
| `recall --help` | 1 | 返回 `usage: cc-stand recall list ...`，退出码仍是 1 |
| `health --help` | 1 | 手写解析把用法放进 `error:` |
| `agent --help` | 2 | stdout 有用法，退出码 2 |
| `search --help` | 2 | stderr 有用法，退出码 2 |
| `execution --help` | 2 | `unknown execution command "--help"` |

`search person --help` / `search group --help` 在手写扫描里被当成未知 flag，退出 2（本次未逐条贴输出，代码路径如此）。

已经退出 0、本 Story 不改行为的：顶层 `cc-stand --help`、`prompt --help`、`subs edit --help` 以及其它
`flag.ExitOnError` / `mustParseCLIArgs` verb、`subs export --help` / `subs import --help`
（`templateUsageExit` 已把 `flag.ErrHelp` 收成 0）、`recall list --help`。
`subs message` 归 S2。

**根因。** `flag.ContinueOnError` 在 `-h` / `-help` / `--help` 时返回 `flag.ErrHelp`，调用方一律当成失败。
一部分 FlagSet 还 `SetOutput(io.Discard)`，标准库写下的用法被丢掉。另一部分子命令分发在进 FlagSet 之前
把 `--help` 当成未知 verb。`flag.ExitOnError` 本身会在帮助请求上 `os.Exit(0)`，所以 `subs edit` 是对的。

**改法。** `runHandoffIDCommand` 里 `fs.Parse` 得到 `flag.ErrHelp` 时返回 0（用法仍写调用方的 stderr）。
对其余 one-shot verb 做同样的事：帮助请求退出 0；输出原本被丢掉时，把用法补到 stderr。
子命令入口把 `--help` 当成未知命令的，改为打印该命令已有的用法并正常返回。
缺必填参数、未知 flag、真正的执行失败仍保持非 0。不改成功路径的回执。

**验收。** 表驱动测试调用各 verb 的 `run*Command([]string{"--help"}, …)`（没有这种函数的入口则调用其现有 `run*`），
断言成功退出且输出含用法。`handoff-id --help` 的 stderr 仍含 `stable-key`。缺标题、未知 flag 仍失败。
`gofmt`、`go vet ./cmd/cc-stand`、定向 `go test` 通过。

**风险。** 以前把「帮助请求的退出码 1」当成「命令不存在」的脚本会改判。这是要修的假失败。
帮助文本可以继续留在 stderr，与 `subs edit` 一致。不碰发送、审批和 handoff 回执。

### S2 `subs message` 补帮助

状态：已实施（`bec536f69`）。

**现象。** 上面第 2 条。28 字节 stderr，没有 flag，也没有 `usage:`。

**根因。** `runSubsMessage` 的 FlagSet 输出被丢弃，`flag.ErrHelp` 被 `fatalErr` 打成 `error: flag: help requested`。

**改法。** `--help` / `-h` 打印用法和已注册 flag（`--to`、`--mission`、`--in-reply-to`、`--subscription`、`--request-id`、`--stdin`、`--config`），退出 0。
缺 `--to` 或缺 `--stdin` 的失败文案保持不动。

**验收。** `runSubsMessage([]string{"--help"}, …)` 返回 nil，输出含用法和 flag 名。缺参数仍返回错误。不发消息。

**风险。** 只影响帮助请求。消息正文、幂等键和代理轮次校验不变。

### S3（proposed，需 owner 同意）自端能力的机器可读面

状态：待裁决。本轮不实施。

**现象。** 上面第 3 条。规则第 0 步用文本搜索代替能力查询；doctor 的修复命令也指向 `handoff-id --help`。

**根因。** 本机事实已经在 `handoffIDDeclaresStableKey()`，但没有与对端 `handoff capabilities --json` 对等的只读出口。

**改法（提议，未写代码）。** 增加只读 `cc-stand handoff-id --capabilities --json`，形状：

```json
{"schema_version":"handoff-id-capabilities/v1","stable_key":true}
```

`stable_key` 与 `handoffIDDeclaresStableKey()` 同一判据。规则第 0 步和 `requires_self` 预检改读这个 JSON，
不再 grep 帮助文本。

分工：

| 面 | 命令 | 回答的问题 |
| --- | --- | --- |
| 对端 | `task-intake handoff capabilities --json`（`handoff-capabilities/v1`） | task-intake 的 intent 是否 `available`，例如 `mr_review_admit` |
| 自端 | `cc-stand handoff-id --capabilities --json`（`handoff-id-capabilities/v1`） | 本机构建有没有 `--stable-key` |

自端能力名 `mr_review_stable_key` 继续只出现在 `requires_self`，不写进对端 `requires.capabilities`。
没有 owner 同意前不改规则文本、不改 doctor 修复文案、不加这个 flag。

**验收（将来）。** 无代理上下文也能跑；只读、不分配 request id；未知 schema 或命令失败时规则 fail-closed，禁止退回「不带 `--stable-key` 再取一次标识」。

**风险。** 规则与 doctor 若只改一处，两套判据会并存。要改就一起改，并保留旧帮助文本里的 `stable-key` 字样，避免半升级的规则立刻 capability_missing。

### S4（proposed，需 owner 同意）交接规则的 `a1` 前置检查

状态：待裁决。本轮不实施（2026-10-14 的环境侧已临时修复）。

**现象（2026-10-14 真机）。** 规则第 0 步检查对端能力面与 `handoff-id --help`，第 5 步却要求
`a1 repo compare … --include diffs -f json`。本机 Proxy 解析到的 `a1` 是
`/Users/ukyo/.qoderwork/bin/a1` **v0.2.49（2026-08-18），没有 `repo compare` 子命令**；第 5 步失败后
才暴露：Proxy 退回 `a1 repo mr diff`，对同一 MR 报 `merge request has no push versions`，最终按
「缺 diff → 不交接」正确拒收（fail-closed 结论对，但发现时机与归因都偏晚）。日常使用的
`/Users/ukyo/.local/bin/a1` 是 v0.2.74，有 `compare`。临时处置：把 `.qoderwork` 那份升到 0.2.74。

**根因。** `a1` 是规则依赖的第三个外部 CLI，但不在任何能力预检里；版本/子命令差异只会在长规则的
中段炸出来，且两种失败形态（子命令不存在 vs diff 为空）在回执里不易区分。

**改法（提议，未写代码；两种需 owner 选一）。**

1. 规则第 0 步追加本机检查：`a1 repo compare --help` 可执行（或 `a1 version` ≥ 阈值），失败按
   `capability_missing` 停，修复命令点名 a1；可与 S3 合并成一个机器可读面
   （如 `cc-stand handoff-doctor --json` 汇总「自端 + a1 前置」），避免再次 grep 帮助文本。
2. 只做 doctor：`cc-stand doctor` 增加 a1 检查项（可执行、版本、`repo compare` 可用），规则侧维持现状——
   代价是仍然只有 doctor 能发现，规则本身不会 fail-closed。

**验收（将来）。** 构造「a1 无 `compare`」（旧二进制或 PATH 指向旧版）跑规则第 0 步：必须在交接前停下
并给出可执行修复命令；正常 a1 上不产生额外网络或写操作。

**风险。** 阈值定得过严会在 a1 正常升级时误报；规则与 doctor 若只改一处会再次出现两套判据（同 S3 风险）。

## 开放问题

### G1 身份口径

状态：已裁决（2026-10-11）：接受人类账号，已在本 Epic 实施。原口径只认本机 a1 auth whoami 的 account（AI 账号 xs00002605），日常 MR 的评审人却是人类账号 songyang.psy（秦粤），145 仓库 --mine review --state opened 命中 0，链路无流量。裁决后的口径：身份接受集 = {a1 auth whoami 的 account, 所有者人类账号 songyang.psy}；assignees[].username 去首尾空白后精确等于其中之一即通过，区分大小写，name/nickname/emp_id/显示名仍不参与匹配。实施：规则模板第 3 步双账号、第 4 步反例换成 MR 29866582（assignees 易敛/yilian.wj 与琉年/liuninggang.lng，state=opened，两个账号都不在集合内）、第 7 步 assignee_username 改为「命中的那个账号」、reply_rules 同步换例。验收：一张 assignee 为 songyang.psy 的 open MR 卡片走完 dry-run→handoff-id→admit，落在 ws-cr-code-022d45c144；导入生效是操作员动作（subs import 更新后的模板），不在代码验收内。风险：身份面放宽后，任何以 songyang.psy 为评审人的 MR 卡都会进入交接；a1 机器身份与人类账号是两条来源，互不顶替。
