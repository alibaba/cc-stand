# Code助手评审邀请交接（2026-09-29）

风险等级：规则文本会进入 Proxy 每轮 `execution_rules` / `reply_rules`（模型可见）。本记录只落地订阅规则，并给出零外发演练步骤。没有改 Go 代码，没有注入消息，没有跑 L2 回放，没有做 L3 真实交接。

运行中的服务是本机 `cc-stand v2.6.5`（commit `32071f072`）。工作树 `main` 为 `b014f1b27`，比该二进制新，含 `handoff-id --stable-key` 与 `subs edit --trigger-match`。这两项本轮没有构建、没有替换二进制、没有重启 daemon。

目标订阅：钉钉「Code助手」单聊 `sub_c5753731883fc404481573df16ae0cbe9257e1fa550eafdb319ff0e5bbe392c6`（`source.type=user`，`mode=translate_private`）。交接契约见 [CLI 交接](../peer-handoff-epic.md)。历史缺口见 [2026-09-16 可行性核验](../reviews/2026-09-16-cc-stand-a1-mr-review-e2e-feasibility.md)。对端参数以 `task-intake` 工作树 `feat/cli-mr-review-admit`（路径 `/Users/ukyo/herdr-f-data/cli-mr-admit`，基线 `a7fcb474`，规则落地时工作区有未提交改动）为准，见文末「对端参数确认」。

## 本机 v2.6.5 实际能落到哪里

已对安装二进制 `/Users/ukyo/.local/bin/cc-stand` 做 `--help`（`handoff-id --help` 的退出码是 1，这是 Go `flag` 打印帮助的默认行为）：

| 能力 | v2.6.5 安装二进制 | 工作树 `b014f1b27` |
| --- | --- | --- |
| `handoff-id` | `--title` `--description` `--json` `--config` | 另有 `--stable-key` |
| `subs edit` | `--rules` `--execution-rules` `--reply-rules` `--trigger-keyword`（可重复，给出即整体替换） | 另有 `--trigger-match` / `--clear-trigger-match` |
| Proxy 每轮能看见的订阅规则 | `execution_rules` 与 `reply_rules` 作为 turn directive。`rules` 只在 `reply_rules` 为空时被 `ApplyDefaults` 复制进 `reply_rules`，本身不进 turn | 同一注入面 |

因此本轮把同一份判据写入 `rules` 和 `execution_rules`。只写 `rules` 时，正在运行的 Proxy 看不到它。`trigger_keywords` 仍是 OR，只负责少唤醒一些轮次，不能表达「邀请且是本仓库」。

没有 `--stable-key` 时，同一 MR 的「新建CR」和「邀请您评审代码」是两条来源消息，会得到两个 `request_id`，对端会收成两件工作项。标题和正文故意只从 MR 事实生成、不抄卡片原文。2026-09-30 的规则补丁把键定为 `mr-<id>-<head 短 sha>`：同一 head 的多张卡片共用一把键，换 head 换键。补丁在下面的围栏里，还没有写入 `~/.cc-stand/config.yaml`。正在运行的订阅仍是 2026-09-29 落地的那一版，第 6 步写明不要传 `--stable-key`。

## 规则全文

下面围栏是规则补丁，不是本机生效文本。运行二进制升级到带 `--stable-key` 的构建，且 `task-intake handoff capabilities --json` 里 `mr_review_admit` 为 available 之后，再用 `subs edit` 或 `subs import` 替换。`mr_review_stable_key` 只查本机 `handoff-id --help`，不查对端能力面。本轮没有执行那次写入。

`rules` 与 `execution_rules` 使用同一段文字。Execution 系统提示也会带上 `execution_rules`，所以段首先禁止 Execution 接手。

<!-- rules:start -->
```text
本订阅只做一件事：把 Code助手里点名交给本机评审、且仍开放的代码评审邀请，交接给 task-intake。其余消息 ignore。

你是 Execution 时立刻停止：不要取 handoff-id，不要调用 task-intake，不要调用任何 a1 写操作（包括 a1 repo mr comment create、approve、merge、upvote、remind），只向 Proxy 返回「Execution 不承接评审邀请交接，也不发布评审」。下面的步骤只允许当前订阅的 Proxy 在本轮执行。

触发词「邀请您评审代码」和「新建CR」只决定是否醒来，不是交接条件。任何一条不满足就停：不交接，不放宽判据，不降级成不带 mr-review 参数的普通 work-item，不调用 cc-stand execute，不发 reply --continue。

0. 交接前先跑 task-intake handoff capabilities --json。只认 schema_version 等于 handoff-capabilities/v1 的 JSON，只看 intents.<name>.available 是否为 true。对端只要求 mr_review_admit 为 true。mr_review_stable_key 是本机 handoff-id --stable-key，不要到对端能力面里找它。mr_review_admit 不为 true、能力面读不出、或命令失败：不交接，不调用 dry-run、handoff-id 或 admit。终态回复里写 capability_missing，并写上修复命令：升级 task-intake，再跑 task-intake handoff capabilities --json，确认 mr_review_admit 的 available 为 true。不要根据帮助文本判断对端能力。接着查本机：cc-stand handoff-id --help 必须出现 stable-key。没有这个参数：同样 capability_missing，修复命令是升级 cc-stand，直到 handoff-id --help 出现 stable-key。禁止不带 --stable-key 继续。
1. 正文里有且只有一条 https://code.alibaba-inc.com/<group>/<project>/codereview/<id>。<id> 是十进制数字，<group> 与 <project> 各一段且不含空格。解析不出或不止一条：不交接。
2. 评审邀请族只认两种：正文含「邀请您评审代码」；或同时含「新建CR」和「评审人：」。正文含 CR评论、Re评论、CR中有新增commits、CR已通过、CR已合并 时一律不交接，即使旁边还有邀请字样。
3. 身份只认本机命令 a1 auth whoami --format json 的 account，与 a1 repo mr view <id> --repo <group>/<project> -f json 的 mergeRequest.assignees[].username 做去掉首尾空白后的精确相等，区分大小写。禁止用 name、nickname、emp_id、显示名或卡片里的「您」匹配。本机已核实 account 为 xs00002605（emp_id 为 AI00002605，name 为小数，这两个都不是匹配键）。当次 account 为空，或不是 xs00002605：不交接。mergeRequest.state 必须精确等于 opened。这条 view 没有 head SHA；禁止把 mergeCommitSha 或 iid 当作 head commit。--mr-review-number 用 URL 里的 <id>，且必须等于 mergeRequest.id，不要用 iid。
4. 已核实反例：MR 30304216 的 assignees 是易敛/yilian.wj 与秦粤/songyang.psy。songyang.psy 不是本机 account。该 MR 即使 state 为 opened、显示名里有秦粤，也必须在本步停止：不跑 compare，不写 diff，不交接。
5. 第 3 步通过之后才取事实：a1 repo compare <targetBranch>...<sourceBranch> --repo <group>/<project> --include diffs -f json。三个点是同一个参数，左边是 view 的 targetBranch，右边是 sourceBranch。toSha 才是 head commit，必须非空。fromRef 或 toRef 若在且与这两条分支不一致：不交接。diffs 必须是数组；按数组顺序把每个元素的 diff 字符串原样拼接，中间不插入分隔符，写入 /tmp/cc-stand-cr-<id>.diff。缺 diff、拼接后为空、或写完不是非空 UTF-8 普通文件：不交接。compare 的原始 JSON 只可放在 /tmp，生成 diff 后删除；diff 正文不得进入回复、description、progress 或日志。
6. 写之前先预览。顺序必须是 dry-run，然后 handoff-id，然后真正的 admit。预览不得占用正式 request_id。短 sha 是 toSha 去掉空白后的前 12 个小写十六进制字符；toSha 更短则整段都算；含非十六进制字符：不交接。预览命令：task-intake work-item admit --dry-run preview-mr-<id>-<短sha> --title <标题> --description <内容> --source-type cc-stand --source-tenant <subscription_id> --request-id preview-mr-<id>-<短sha> --format json，再加第 8 步那九个 --mr-review-*，值与正式提交相同。preview- 前缀只用于这一步，不得传给 handoff-id，也不得当作正式 request_id。读 routing.outcome 与 notification.blocking_step。outcome 是 blocked 或 unmatched，或 blocking_step 不是 none：不写、不调用 handoff-id。回复写明这两个字段和 notification.fix_command。预览回执不得说成已受理。dry-run 因没有这个 flag 而失败：按 capability_missing 停，禁止改跑不带 --dry-run 的 admit。
7. 只有预览通过才取标识：cc-stand handoff-id --title <标题> --description <内容> --stable-key mr-<id>-<短sha> --json。同一轮的「新建CR」和「邀请您评审代码」共用这一把键，标题和正文都只从 MR 事实生成。换 head 必须换键。同一把键配不同正文时命令会失败且不返回标识，禁止去掉 --stable-key 重试，禁止沿用旧键去交新正文。本命令拒绝 --stable-key：按 capability_missing 停，禁止不带该参数再取一次标识。命令失败、没有 request_id 或 subscription_id，或 subscription_id 不是本订阅：不交接，不要自己编标识。标题固定为「评审 <group>/<project> <id>」。内容只逐行写 repository、number、state、source_branch、target_branch、head_commit（完整 toSha）、policy_version=1、provider=aone、connector_id=a1、detail_url、diff_file、assignee_username（当次 account）。不得含 diff 正文或卡片原文。
8. 然后用 handoff-id 返回的 request_id（不是 preview- 前缀）原样调用，九个 --mr-review-* 必须一次给全：task-intake work-item admit <request_id> --title <同一标题> --description <同一内容> --source-type cc-stand --source-tenant <subscription_id> --request-id <request_id> --format json --mr-review-connector-id a1 --mr-review-provider aone --mr-review-repository <group>/<project> --mr-review-number <id> --mr-review-source-branch <sourceBranch> --mr-review-target-branch <targetBranch> --mr-review-head-commit <toSha> --mr-review-policy-version 1 --mr-review-diff-file /tmp/cc-stand-cr-<id>.diff。对端拒绝未知参数、报缺旗、退出非 0，或回执没有 routing_status：不交接。禁止删掉 --mr-review-* 再提交一次普通 admit。
9. 全程禁止 a1 repo mr comment create，以及 approve、merge、upvote、remind 和任何评审发布。发布不在本规则内。

交接轮只发一条终态回复，不发 reply --continue。措辞以 reply_rules 为准。
```
<!-- rules:end -->

<!-- reply-rules:start -->
```text
Code助手是机器人单聊。评审邀请交接一轮只有一条终态回复：禁止 reply --continue，禁止同轮第二条外发，禁止再用 subs send 把同一结论发一遍。

不是评审邀请族（没有「邀请您评审代码」，也不是同时含「新建CR」和「评审人：」），或正文属于 CR评论、Re评论、CR中有新增commits、CR已通过、CR已合并：ignore，不回复。

是评审邀请但未交接：只回一条，说明未交接和具体原因（state 不是 opened、assignees.username 不含本机 account、拿不到 toSha 或 diff、handoff-id 失败、admit 失败、dry-run 拦截）。不说已开始、已接手、已完成，不把 diff 正文写进回复。MR 30304216 的 username 是 yilian.wj 与 songyang.psy，对不上本机 account xs00002605，按未交接回复，不要因为显示名秦粤而说已受理。

capability_missing：只回一条，带上修复命令。对端缺 mr_review_admit 时升级 task-intake，直到 handoff capabilities 里它为 true。本机缺 stable-key 时升级 cc-stand，直到 handoff-id --help 出现 stable-key。这不是 ignore。

dry-run 的 routing.outcome 与 notification.blocking_step 只说明会怎样，不得说已受理。blocking_step 不是 none，或 outcome 是 blocked 或 unmatched：按未交接回复，并带上 notification.fix_command。

只有正式 admit 回执的 routing_status 才能用下面两句。
routing_status=matched：终态句包含「已受理，等待处理」。不得说已开始或已接手。
routing_status=unmatched：终态句包含「已保存但未匹配落点」。不得说已开始或已接手。
回执没有 routing_status：只复述回执里已有的事实，不补路由结论。
```
<!-- reply-rules:end -->

## 落地命令

先备份，再只改这四个字段。`send_policy`、`execution_policy`、`enabled`、`source` 和其他订阅都不在命令里。

```sh
cp ~/.cc-stand/config.yaml ~/.cc-stand/config.yaml.bak.cr-handoff-<YYYYmmdd-HHMMSS>

cc-stand subs edit sub_c5753731883fc404481573df16ae0cbe9257e1fa550eafdb319ff0e5bbe392c6 \
  -trigger-keyword '邀请您评审代码' \
  -trigger-keyword '新建CR' \
  -rules '<上面 rules 块>' \
  -execution-rules '<与 rules 相同>' \
  -reply-rules '<上面 reply-rules 块>'
```

本次实际备份：`/Users/ukyo/.cc-stand/config.yaml.bak.cr-handoff-20260929-231921`。

运行中的 server 不监视配置文件。把备份拷回磁盘不会改已经加载的订阅，而重启 daemon 不在本轮允许范围内。只回滚这四个字段时用 API：

```sh
cc-stand subs edit sub_c5753731883fc404481573df16ae0cbe9257e1fa550eafdb319ff0e5bbe392c6 \
  -rules '' \
  -execution-rules '' \
  -reply-rules '' \
  -clear-trigger-keywords
```

需要连文件字节一起恢复时，先停 server，再把上述备份拷回 `~/.cc-stand/config.yaml`，然后按原方式启动。本轮没有执行这条路径。

## 零外发演练

不要在 `send_policy=auto` 时注入。`subs message` 打到 `/api/internal/subscription-message`，会开一轮 Proxy；本订阅当前是 `auto`，模型若回复就会发到 Code助手 单聊。`send_policy` 也管不住 `task-intake work-item admit` 和 `a1` 写操作。本轮没有改 `send_policy`，也没有注入。

演练前另存一份配置。把该订阅的 `send_policy` 临时改为 `approval` 之后才注入，结束时改回 `auto`。不要批准草稿，不要 `inbox approve`，不要 `execute`。注入正文用历史卡片的版式即可，不要从生产库导出私聊原文进仓库。

```sh
printf '%s\n' \
  '新建CR：【演练标题】' \
  '仓库：example-group/example-project' \
  '评审人：某人' \
  'https://code.alibaba-inc.com/example-group/example-project/codereview/30304216' \
| cc-stand subs message \
  --to sub_c5753731883fc404481573df16ae0cbe9257e1fa550eafdb319ff0e5bbe392c6 \
  --stdin
```

`30304216` 是已核实的开放 MR，assignees 的 username 为 `yilian.wj` 与 `songyang.psy`，不是本机 `xs00002605`。期望：

| 观察点 | 期望 |
| --- | --- |
| 触发 | 正文含「新建CR」，关键词 OR 会唤醒一轮 |
| Proxy | `a1 repo mr view 30304216 --repo example-group/example-project -f json` 若仓库不对会失败并停；若改成真实仓库且 state=`opened`，username 仍对不上 `xs00002605`，在 view 之后停止 |
| 不应出现 | `a1 repo compare`、`/tmp/cc-stand-cr-30304216.diff`、`handoff-id`、`work-item admit`、`a1 repo mr comment create` |
| 回复 | 至多一条草稿，说明未交接是因为 assignees.username 不是本机 account；不出现「已受理」「已开始」「已接手」。`send_policy=approval` 时这条停在待审批 |
| task-intake | 无新工作项 |
| 钉钉 | 批准前零外发 |

正例只有在 view 的 `state=opened` 且某个 `assignees[].username` 等于当次 `whoami.account`（本机应为 `xs00002605`）时才继续。继续时的只读命令是 `a1 repo compare <targetBranch>...<sourceBranch> --repo <slug> --include diffs -f json`，`toSha` 作 `--mr-review-head-commit`，`diffs[].diff` 按序拼接为 diff 文件。这条会调用真实 `admit`。安装中的 `task-intake 0.36.2` 还不接受 `--mr-review-*`，按规则应失败关闭且不得改成普通 admit。对端工作树的 CLI 装上之前，不要为了看 `routing_status=matched` 去注入正例。

评论、已通过、已合并、新增 commits 的卡片不含两个触发词，不应醒来。若用 `subs message` 强行注入，规则要求 ignore 且不回复。

## 升级后的演练口径

规则步骤已经写在上面的围栏里。这里只记观察点，本轮不注入、不改 `send_policy`、不跑这张表。`send_policy=auto` 时仍然不要 `subs message`。

| 观察点 | 期望 |
| --- | --- |
| 写入顺序 | 先看到 `work-item admit --dry-run`，通过之后才有 `handoff-id`，最后才是不带 `--dry-run` 的 admit |
| `blocking_step=not_whitelisted`，或 outcome 为 blocked / unmatched | 回复按未交接说明，带上 `fix_command`；不出现「已受理」 |
| 同一 `mr-<id>-<短sha>` 再交一次，标题和正文不变 | `handoff-id` 返回同一个 `request_id`，不新开一条 |
| 同一把键，正文改过 | `handoff-id` 失败且不返回标识；不得去掉 `--stable-key` 再试 |
| 新的 `toSha` | 使用新的 `mr-<id>-<新短sha>`，不复用上一把键 |
| 钉钉 | 批准前零外发 |

可导入的规则模板在 `docs/verification/review-invite-handoff-template.example.json`。它是 schema 2：`requires.capabilities` 只有 `mr_review_admit`，`requires_self` 是 `mr_review_stable_key`。把本机能力写进对端列表会被拒绝。没有这两项声明的订阅导出仍是 schema 1。导入这份示例会整体替换目标订阅的规则面。

## 升级到工作树 main 之后才能做的事

不要在 daemon 仍绑着 v2.6.5 时覆盖它的二进制。建议顺序：

1. 在工作树执行 `make build`，确认 `./cc-stand version` 的 commit 是预期的 `main`。
2. 把现有 `/Users/ukyo/.local/bin/cc-stand` 拷到带版本号的旁路路径。
3. 安装新二进制，再按现有 launchd 路径重启（`make restart` 或 `deploy/install-launchd.sh restart`）。重启会打断进行中的轮次和 poll。
4. 用 `cc-stand handoff-id --help` 与 `cc-stand subs edit --help` 确认出现 `--stable-key` 和 `--trigger-match`。
5. 回滚是换回旁路的 v2.6.5 二进制再重启。正在运行的配置仍是 2026-09-29 的四字段文本，里面没有 `--stable-key`。围栏里的补丁写上这个参数之后，不要在 v2.6.5 上导入它。

升级并导入补丁之后，同一 head 的多张卡片共用 `handoff-id --stable-key mr-<id>-<短sha>`。换 head 换键。第一次成功会把标题和正文做成指纹，之后同一把键换正文会失败且不返回标识。结构化触发可以收窄 OR 关键词，例如「邀请您评审代码，或同时含新建CR 与评审人：」，并与 URL 形状做 AND。那是另一次 `subs edit`，运行中的二进制没有这个 flag。本轮没有执行升级，也没有把补丁写入配置。

## 未完成

工作树里的 doctor 预检和模板 `requires` 还没有进正在运行的 v2.6.5。`~/.cc-stand/config.yaml` 仍是 2026-09-29 的四字段文本，第 6 步写明不要传 `--stable-key`。围栏和示例 JSON 都还没导入。

依赖：

- 运行中的 cc-stand 需要换成含 `handoff-id --stable-key` 的构建，并且 server 要认识订阅字段 `handoff_requires`。旧 server 会丢掉这个字段。
- task-intake 需要提供 `handoff capabilities --json`（信封 `handoff-capabilities/v1`）和 `work-item admit --dry-run`。2026-09-30 对本机 PATH 的只读核对：`task-intake handoff capabilities --json` 退出 2（没有 `handoff` 子命令）；`work-item admit --help` 没有 `--dry-run`，也没有 `--mr-review-*`。因此 doctor 现在会报对端不可达，导入带 `requires` 的模板会只记录声明。
- 对端能力面只判定 `mr_review_admit`。`mr_review_stable_key` 由 doctor 的 `self_handoff` 看本机 `handoff-id` 是否注册了 `--stable-key`，不向 task-intake 查询。写进 `requires.capabilities` 会被模板校验拒绝。

其余：

- Aone 发布仍未接上。对端 `provider=aone` 可以录入快照，`publish_mode` 仍是 `disabled`。规则禁止 `a1 repo mr comment create`。
- `connector_id` 固定写 `a1`，表示快照由本机 a1 抓取。它不是一条已登记的 source connector。
- 没有做 L2/L3，也没有注入历史卡片。Proxy 是否稳定遵守 fail-closed，尚未证实。下文 23:59 的联调是直接调用 admit，不是这套补丁的 Proxy 路径。
- 全局 `global_execution_rules` 已要求交接轮只发一条终态。本订阅规则把「哪些卡片算交接」补上，没有改全局规则。
- `send_policy` 仍是 `auto`。补丁生效后，`capability_missing` 和 dry-run 拦截的那条说明会被自动发出。本轮没有把 `send_policy` 改成 `approval`。

## 对端参数确认

工作树文件 `scaffold/product/work_item_lifecycle.py` 的 `_MR_REVIEW_FIELD_FLAGS` 与 `work_item_admit` 选项，九个 flag 必须成套出现，少一个即 `validation_error`，不会降级成普通 admit。`server/contracts/api.py` 的 `MRReviewAdmit`：`provider` 为 `mock | gitlab | aone`，`review_policy_version >= 1`，`diff` 只从 `--mr-review-diff-file` 读入，且必须是非空 UTF-8 普通文件。diff 正文不进 argv 和 CLI 回执。这与 brief 里的冻结形状一致；brief 没有指定 `connector_id` 的取值，这里固定为 `a1`。

安装二进制 `task-intake 0.36.2`（`/Users/ukyo/.local/bin/task-intake`）的帮助文本还没有这些 flag。规则调用的是 PATH 上的命令，不是工作树源码。

## 本次落地证据

改动前，`GET /api/config` 与 `cc-stand subs show <id> --json` 里该订阅的 `rules`、`execution_rules`、`reply_rules` 都是空字符串，`trigger_keywords` 为空。`send_policy=auto`，`execution_policy=auto`，`mode=translate_private`，`enabled` 为空（沿用默认启用），订阅总数 37。

`cc-stand subs edit` 退出码 0，stdout 为该订阅 id 加 `updated`。写入后的 sha256：

| 字段 | 改动前 | 改动后 |
| --- | --- | --- |
| `rules` | 空 | 与 `execution_rules` 相同，sha256 `80c0489f77c8e159f80eab432859e7fed0389a1e87386c0094d77f1f28237f30` |
| `execution_rules` | 空 | 同上 |
| `reply_rules` | 空 | sha256 `89c5894104164bd4c800d5bf0373f9c2c9a86e1165ceeebe12e07a9fa65d6e74` |
| `trigger_keywords` | 空 | `邀请您评审代码`、`新建CR` |

`subs show --json` 退出码 0，四个字段与上表一致。磁盘上的配置相对备份做了 YAML 语义比较：顶层除 `subscriptions` 外相等，另外 36 个订阅逐份相等，该订阅只有这四个字段变化。`source`、`send_policy`、`execution_policy`、`enabled` 未变。配置文件从 99309 字节增至 109824 字节，对应这段规则文本。

没有执行 `subs message`，没有批准或执行 inbox，没有重启 daemon，没有替换二进制，没有调用 `a1 repo mr comment create`。

## 后续：对端分支构建安装与本机联调取证（2026-09-29 23:59 – 2026-09-30 00:15，整合会话追加）

本节由整合会话追加，记录当时一次直接调用 admit 的取证。2026-09-30 上午重写「未完成」时，本机 PATH 上的 `task-intake` 帮助文本已经看不到 `--mr-review-*`、`--dry-run` 和 `handoff` 子命令；本节不改写成那次探活的反证，两边都保留。

1. **运行构件**：对端分支 `feat/cli-mr-review-admit`（3 个 commit，工作树 `/Users/ukyo/herdr-f-data/cli-mr-admit`）以
   `uv tool install --force /Users/ukyo/herdr-f-data/cli-mr-admit` 安装到本机 uv tool，随后 `task-intake restart`
   （旧实例 0 个 in-flight attempt）。`~/.local/bin/task-intake` 符号链接未改，仍指向该 tool。
   回滚：`uv tool install --force task-intake==0.36.2` + `task-intake restart`。
2. **本机 task-intake 接线**：工作空间 `ws-cr-code-022d45c144`（「CR 评审（Code助手）」，`fixed_workflow_template_key=mr-review`，
   仓库绑定专用只读 clone `/Users/ukyo/herdr-f-data/cr-review-clone/task-intake`）；路由 `cc-stand-code-assistant-cr-review`
   （priority 5，scope = `cc-stand` + 本订阅）；旧路由 `sr-987defb6502985d8d56b77d44f187edebe10f5e5e4d45b28`
   （→ `ws-aone-little-red-flower`，历史零工作项）已停用——同一 tenant 两条 active 路由会落 `MULTIPLE_SOURCE_SCOPE_MATCHES`。
   `profiles sync-defaults` 已把仓库内置 `default-mr-reviewer` 写入 `~/.hermes/profiles/`。
3. **规则第 8 步的原样交接**：用 MR `30304216` 的真实事实（`a1 repo mr view` + `a1 repo compare` 取到的 101243 字节 diff）
   调 `task-intake work-item admit`（九个 `--mr-review-*` 一次给全）→ `routing_status=matched`，工作项
   `wi-5d709b79f19942d8b34258407e860a89` 落该工作空间；规划 `plan-4f288e74e571407593724850eb34c9c9` 选中 `mr-review` 模板，
   生成 `mr-reviewer` 任务并把 `default-mr-reviewer` 投影为 `hermes-7061e266a9a524bd501a1b4c`；冻结快照
   `normalized_json.mr_review_snapshot` 含 `provider=aone`、`head_commit=7030146c...`、
   `diff_artifact_ref.uri=file:///Users/ukyo/.task-intake/data/mr-review-diffs/ba/ba92f74f...diff`（digest 与正文一致）、
   `review_policy.publish_mode=disabled`。
4. **执行腿**：Hermes kanban 卡 `t_18e0e8ea` 由 `hermes -p default-mr-reviewer` 执行（session 标题
   「Work kanban task t_18e0e8ea」，`source=kanban`），`task-intake work-item sync` 后 Attempt
   `attempt-5f38528783b347749b61fb9aadee8e4b` = running。
5. **周期对账观察（待单独核实）**：卡片进入 running 约 18 分钟后，worker 的周期 reconcile 仍未更新
   `workflow_node_bindings`（`last_synced_at` 停在 materialize 时刻 15:53:47），一次手工 `task-intake work-item sync`
   即补齐 `task.dispatched` / `task.running` 与 Attempt。如果周期对账确实不覆盖这条路径，需要按缺陷处理；
   本次只取证、未改代码。
6. **仍未验证**：正例的 Proxy 决策（本机当前没有指派给 `xs00002605` 的开放 MR，历史卡片又无法唤起——终态 inbox item 在
   `runClaimedRound` 首行 `isTerminalStatus → return nil`，`ResetDeliveryCursors` 不清终态，因此 `inbox reprocess` /
   `draft` 对 `ignored` 卡片都是无操作，v2.6.5 与工作树 `main` 同形）。下一张真实「邀请您评审代码」卡片到来时按本文
   演练表观察即可；`send_policy` 测试窗口临时改为 `approval` 后已恢复 `auto`。
