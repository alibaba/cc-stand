# 订阅规则模板（subs export / subs import）设计

更新：2026-09-25。对应 Aone 87262392 / 87262390 的 C3。

## 背景

一台机器上跑通的订阅，其价值大部分在**规则文本**里：Proxy 规则、执行守卫、回复规则、触发词和
Prompt Profile。以 CR 评审交接为例，本机 Code助手 订阅的规则面约 3000 字符，其中含仓库名、
评审人判据、跟踪入口、对端 CLI 名等**参数**。

此前把这套配置复制给第二个研发只有两条路：

- `subs fork`：只在同账号内复制，且连路由身份、发送策略一起复制，跨人跨机不可用；
- `subs edit -rules/-execution-rules/-reply-rules`：整段人肉粘贴，参数散在长文里，改漏一处
  **静默失效**。已实测的一类失效是 `-trigger-keyword` 的「提供即整体替换」语义：漏给一个触发词
  就少一半触发面，另一种卡片形态从此不再进轮次，而配置看起来完全正常。

## 目标与非目标

目标：

1. 一条命令导出某订阅的规则面为**可参数化模板**；
2. 一条命令把模板应用到另一个订阅，参数在导入时显式给出；
3. 未替换的占位符**拒绝导入**，而不是把 `{{repo}}` 当正文写进 Prompt。

非目标（有意不做）：

- 不搬路由身份：`source`（type/target/target_open_id/conversation_id/profile）不进模板。
  创建订阅仍走 `subs add`，因此新建订阅的组织门禁（`docs/require-org-on-subscribe-design.md`）
  和候选解析不会被模板绕过。
- 不搬发送权限：`send_policy`、`allow_extended_send`、`execution_policy`、`enabled` 一律不进模板。
  导入一份别人导出的模板就顺手拿到 `always` 自动发送，是不可接受的默认。
- 不改名：模板带 `suggested_name`，仅作说明，导入不重命名目标订阅。
- 不做 Web UI；本轮只有 CLI 与文件格式。

## 文件格式

`kind = cc-stand.subscription-rules/v1` 的单个 JSON 对象，缩进两空格，便于人读人改。
`schema_version = 1` 是没有对端能力声明的信封。`schema_version = 2` 是同一信封加上必填的
`requires`。带 `requires` 的 version 1、或不带 `requires` 的 version 2，都拒绝。旧导入器不认识
`requires` 键或 version 2，会因 `DisallowUnknownFields` 或版本不符整份拒绝、零写入。

```json
{
  "schema_version": 1,
  "kind": "cc-stand.subscription-rules/v1",
  "exported_from": {"subscription_id": "sub_…", "name": "Code助手", "cc_stand_version": "v2.6.5", "exported_at": "2026-09-25T04:00:00Z"},
  "suggested_name": "Code助手",
  "params": [{"name": "repo", "description": "", "example": "apsaradb-fe/task-intake"}],
  "fields": {
    "rules": "只交接仓库 {{repo}} 的 CR",
    "execution_rules": "",
    "reply_rules": "",
    "trigger_keywords": ["新建CR"],
    "trigger_match": {"all": [{"contains": "新建CR"}, {"contains": "仓库：{{repo}}"}]},
    "prompt_profile": {"role": "handoff", "risk": "balanced", "source": "…"}
  }
}
```

没有声明时导出仍写 version 1，不会给无关订阅塞一个空 `requires`。订阅上已有
`handoff_requires` 或 `handoff_requires_self` 时，导出写成 version 2。`requires` 只声明
对端能力；`requires_self` 只声明本机构建能力。两者都不是发送权限：

```json
{
  "schema_version": 2,
  "kind": "cc-stand.subscription-rules/v1",
  "requires": {"peer": "task-intake", "capabilities": ["mr_review_admit"]},
  "requires_self": ["mr_review_stable_key"],
  "params": [],
  "fields": {"rules": "", "execution_rules": "", "reply_rules": "", "trigger_keywords": [], "prompt_profile": {}}
}
```

`peer` 只能是 `task-intake`。`capabilities` 非空、最多 32 个、不可重复，每个名字匹配
`[a-z][a-z0-9_]{0,63}`。`mr_review_stable_key` 写进这份列表会被拒绝。它只属于
`requires_self`，doctor 用本机 `handoff-id --help` 判定，不向 task-intake 查询。
`requires_self` 里出现非本机能力名同样拒绝。导入时若本机对端能读到
`task-intake handoff capabilities --json`，就按机器可读的 `intents.<name>.available`
预检对端能力；任一声明不为 true 则拒绝且零写入，`--dry-run` 同样拒绝。对端不可达时不把导入判死，
只把声明记到订阅的 `handoff_requires`，由 `cc-stand doctor` 在运行期报告。本机能力缺失则导入拒绝、
零写入。version 1 导入会清空目标上已有的两类声明，因为导入是规则面整体替换。

`exported_from` 是溯源信息，不参与应用。`fields` 的六个键**总是**由导出写出；导入时缺键解码为零值，
即「清空该字段」，CLI 摘要会逐字段打印变化量，所以误删键是可见的而不是静默的。因此：用
`subs export` 生成后只改文本值，不要删键。

`trigger_match` 属于规则面而不是发送权限，所以随模板一起走：只导出 Prompt 规则会把结构化过滤
留在上一台机器上，第二个研发的订阅又变回「每张卡片都唤醒一次 LLM」。条件树按
`docs/trigger-matcher-design.md` 的 schema 校验；模板里没有条件树时导入会清空目标订阅已有的树
（摘要里显示 `trigger_match：N -> 0 个条件`）。

## 占位符与参数判据

- 语法 `{{name}}`，`name` 匹配 `[a-z][a-z0-9_]{0,63}`；一个模板最多 64 个参数。
- 参与发现与替换的面：`rules`、`execution_rules`、`reply_rules`、`prompt_profile.source`、
  `prompt_profile.role_instructions`、`prompt_profile.risk_instructions`、每个 `trigger_keywords[i]`，
  以及 `trigger_match` 树里每个 `contains` / `matches` / `in[i]` / `not_in[i]`（路径形如
  `trigger_match.all[1].contains`）——仓库名、评审人 ID 这类参数通常正住在条件树里。
  `suggested_name`、`requires` 与 `trigger_match` 的 `field` 不参与，且 `field` **不允许**含占位符：`field` 是枚举，
  让它由导入方的参数值决定等于把路由决策伪装成文本替换。
- 导出时按首次出现顺序自动声明参数；`--example name=value` 只写示例值，示例值必须是已声明参数，
  否则拒绝导出。
- **示例值永不自动代入**。`Resolve` 对未提供、提供为空、未声明的参数一律拒绝，并列出模板声明的
  参数名。理由：静默继承导出者的仓库名，正是本格式要消灭的那类「看起来正常但指向错对象」的失效。
- 只判 `{{ … }}` 跨度：未闭合的 `{{repo`、非法名 `{{Repo}}`/`{{repo-name}}`/`{{}}`/`{{1repo}}`
  在导出与导入两端都拒绝，避免打错的占位符变成 Prompt 里的字面量。游离的 `}}` 按字面量放行——
  规则文本里引用 JSON 是常态，为它拒绝整份模板得不偿失。

## 不变量

1. 模板不含发送权限与路由身份；`ApplyTo` 只写规则面六个字段（含 `trigger_match`）以及能力声明
   `handoff_requires`、`handoff_requires_self`。声明不是发送权限。
2. 导入是**整体替换**规则面，不是合并；替换前打印逐字段前后对比与「未改动」清单。
3. 未解析占位符、未知参数、空参数、重复参数、未知 JSON 键、多余 JSON 内容、`kind`/`schema_version`
   不符、声明与正文不一致（声明未用 / 用了未声明 / 重复声明）、`trigger_match` 树本身非法
   （空组、空条件、双操作符、非法正则、未知 `field`、`field` 带占位符）→ 一律拒绝，且**零写入**。
   条件树在导入前就用与配置保存相同的 `ValidateTriggerMatch` 判一遍，不等服务端在打印摘要之后才拒。
4. `Resolve` 不修改源模板：一份模板可以连续导入多个订阅。
5. 写入仍走服务端 `PUT /api/subscriptions/<id>`，daemon 是唯一写者；模板文件不被服务端持有，
   不进 `~/.cc-stand`。

## 状态归属

- 文件格式、占位符判据、替换与校验：`dingconfig`（纯函数，无 I/O）。
- 文件读写、flag 解析、摘要输出、HTTP 调用：`cmd/cc-stand`。
- 订阅字段的持久化与校验：仍是 `bridge` + `dingconfig.Validate`。模板文件不进 `~/.cc-stand`。
  `handoff_requires` 与 `handoff_requires_self` 随订阅对象走现有 `PUT /api/subscriptions/<id>`，不是另一套存储。
  不认识该字段的 server 会丢掉声明；导入看到回执里没有声明时退出 1，并说明规则面已经提交。

## 失败模式

| 情况 | 行为 |
| --- | --- |
| 占位符未全部给值 | 退出 1，列出缺少的参数，零写入 |
| 给了模板没有的参数 | 退出 1，列出未知参数与模板声明的参数名，零写入 |
| 参数值为空或全空白 | 退出 1，点名该参数，零写入 |
| 同一参数给两次 | 退出 1（不做 last-wins），零写入 |
| 模板来自更新版 cc-stand 或键名打错 | 退出 1（`DisallowUnknownFields`），零写入 |
| 一个文件里多个 JSON 对象 | 退出 1，零写入 |
| 目标订阅不存在 | 退出 1，零写入 |
| 替换后仍残留占位符 | 退出 1（双保险，正常不可达），零写入 |
| `trigger_match` 树非法或 `field` 带占位符 | 退出 1，零写入 |
| 服务端 `Validate` 拒绝（例如触发词超限） | 退出 1 并回显服务端原因，配置保持原样 |
| `requires` 声明的能力 `available` 不为 true | 退出 1，零写入（含 `--dry-run`） |
| 本机能力写进 `requires.capabilities`，或 `requires_self` 不是本机能力 | 退出 1，零写入 |
| 本机构建缺少 `requires_self` 对应的 flag | 退出 1，零写入 |
| 对端能力面不可达 | 退出 0，写入声明，stdout 说明 doctor 会再报告 |
| 服务端回执没有 `handoff_requires` | 退出 1；规则面可能已经落盘，需要用升级后的 server 再导入 |

`--dry-run` 走完全相同的校验与替换，只跳过 PUT，用于导入前确认参数与影响面。

## 取舍

- **整体替换 vs 字段级合并**：选整体替换。合并语义要回答「模板里的空字符串是清空还是不管」，
  两种答案都会产生静默失效；整体替换加逐字段摘要让影响面在写入前就可见。
- **参数无默认值**：牺牲一点便利换取「导入必然是一次显式填空」。示例值承担文档职责。
- **不搬发送策略**：跨人复制的最大风险是权限而不是文本；需要同样策略时由目标订阅显式设置。
- **JSON 而非 YAML**：模板要被脚本和人同时读改，JSON 的键序与转义更稳定，且解码可以严格拒绝未知键。

## 验证边界

- L1（本轮）：`dingconfig/subscription_template_test.go` 与
  `cmd/cc-stand/subscriptions_template_test.go` 覆盖导出内容面、占位符发现、非法占位符、
  参数缺失/未知/空/重复、示例值不代入、`ApplyTo` 不动发送权限与路由身份、空模板清空规则面、
  编解码往返与 fail-closed 解码、`--dry-run` 与全部拒绝路径的零写入、usage 退出码，以及
  `trigger_match` 随模板走：树内占位符参与声明与替换、`Resolve` 用深拷贝、`ApplyTo` 写入独立副本、
  无树的模板清空目标已有条件、非法树在导入前拒绝。
  六条关键不变量做过变异验证：`ApplyTo` 复制 `send_policy`、`Resolve` 回落示例值、
  解码放开未知键、`ApplyTo` 不带 `trigger_match`、`Validate` 不校验条件树、`Resolve` 共享树的
  指针（不深拷贝），分别被对应测试捕获。
- 不涉及模型可见上下文的**内容**变更（模板只搬运操作员文本），但导入结果会成为下一轮 Prompt 的一部分，
  因此按 `docs/agent-interaction-verification.md` 记为 L1；真实导入到生产订阅后应由操作员用
  `cc-stand prompt preview --subscription <id>` 复核编译结果。
- L3 未做：没有在真实订阅上执行导入，也没有触发真实外发。
