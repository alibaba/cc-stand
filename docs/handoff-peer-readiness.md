# 对端交接能力预检

## 背景

评审邀请交接的规则要调用 task-intake 的 `handoff capabilities` 和 `work-item admit --dry-run`。
这些命令是否存在，不能靠帮助文本猜测：帮助文本会改写，而 `available: false` 是对端给出的
明确缺口。cc-stand 侧只消费机器可读信封，并在 doctor 与规则模板导入两处使用同一判据。

本文件只覆盖 cc-stand。对端如何发布信封、dry-run 回执长什么样，以 task-intake 的契约为准。
对端契约名固定为 `handoff-capabilities/v1` 与 `mr_review_admit`。
`mr_review_stable_key` 是本机 `handoff-id --stable-key`，对端能力面不会声明它。

## 状态归属

- 能力面的权威在对端进程。cc-stand 不缓存它，每次 doctor 或导入预检现查。
- 对端能力记在 `handoff_requires`，本机能力记在 `handoff_requires_self`。都由规则模板导入，
  doctor 只读。没有对端声明时，doctor 仍会探活对端，但不会把「未声明」说成能力缺失。
- `capability_missing` 是规则文本里的终态回复口径，不是 inbox 状态。状态机不新增枚举。
- 二进制路径：`cc-stand doctor --task-intake` 或 `subs import --task-intake`，否则
  `CC_STAND_PEER_HANDOFF_BIN`，否则 PATH 上的 `task-intake`。不写入 `config.yaml`，
  避免为一条诊断覆盖正在运行的配置。

## 判据

探活命令的 argv 固定为 `handoff capabilities --json`，不经 shell。超时 5 秒，可被 context 取消。
超时值来自一次实测的 1.24s（见 [对端能力面交叉验证](verification/peer-handoff-readiness-2026-09-30.md)），
是单点样本而不是分布；原先的 2 秒余量不到 2 倍，慢机或对端冷启动会把 doctor 降成
unreachable、把导入预检降成 declaration-only。
stdout 上限 64KiB。stderr 丢弃，不进 doctor 输出，避免把账号或路径带出来。

信封只要求 `schema_version` 字符串等于 `handoff-capabilities/v1`。未知键忽略，包括
`identity.account`。`intents.<name>.available` 缺省视为 false。对端多广告的 intent 忽略。
已发布信封里 `reason` 与 `since` 可以是 `null`，`requires` 可以是空数组；这三样都不是
`available` 的判据，解码失败不得把对端说成不可达。

doctor 的 `peer_handoff` 段：

| 状态 | 条件 | 文本 |
| --- | --- | --- |
| `ready` | 对端可读，且每个已声明能力 `available` 为 true；或没有任何订阅声明 | `peer_handoff: ok` |
| `missing` | 对端可读，但声明的能力缺失或 `available` 不为 true；或本机声明本身非法 | `peer_handoff: fail`，下一行 `修复:` |
| `unreachable` | 找不到二进制、超时、非 0、非 JSON、schema 不符、输出过大 | `peer_handoff: unreachable`，下一行 `修复:` |

`blocking` 恒为 false。对端不可达不把 doctor 进程判红，也不把其他检查盖掉。

`self_handoff` 另判本机能力。`mr_review_stable_key` 看本构建的 `handoff-id` 是否注册了
`--stable-key`（与 `handoff-id --help` 列出的是同一组 flag）。缺了报 `self_handoff: fail`
和修复命令，同样 `blocking: false`。没有 `handoff_requires_self` 时这一段是 ready。

导入预检：对端 `requires` 仍是可读才预检，缺失则零写入，不可达只记录声明。
不可达的提示原文带上 `peerHandoffDoctor` 的 detail（`超过时限未返回` / `命令失败` /
`找不到可执行文件` / `能力面不是 JSON`），所以超时与对端真的坏了在导入输出里可区分；
不带原因时两者会印出同一句提示，操作人无法判断该等多久还是该修二进制。
`requires_self` 在本机缺 flag 时拒绝且零写入，不向对端查询。version 1 模板不探活。

## 不变量

1. 只看 `available`，不解析帮助文本，也不把路由、白名单、配额折进这个布尔值。那些属于 dry-run 回执。
2. 声明的 `peer` 只能是 `task-intake`。能力名是 `[a-z][a-z0-9_]{0,63}`，最多 32 个，不可重复。
3. 非法声明让 doctor 报 `missing`，不让 server 启动失败。`dingconfig.Validate` 不因它拒绝整份配置。
4. doctor 与导入共用 `peerHandoffDoctor`。导入不会另写一套「看起来差不多」的解析。
5. `mr_review_stable_key` 只能出现在 `requires_self`。写进 `requires.capabilities` 时模板校验失败，
   导入零写入，doctor 把它报成非法声明而不是向 task-intake 追问。对端永远不会发布这个名字，
   放进 peer 列表会变成永久假阻塞。

## 失败模式

| 情况 | 行为 |
| --- | --- |
| 对端未安装或命令不存在 | doctor `unreachable`，退出码仍由原 doctor 路径决定（配置加载失败才非 0） |
| 能力面超时 | 同上，不杀 doctor 其余检查 |
| `mr_review_stable_key` 写进对端能力列表 | 模板拒绝；doctor 报非法声明，不探活该名字 |
| 本机构建没有 `--stable-key` | `self_handoff: fail`，修复命令指向 `handoff-id --help` |
| 导入时对端不可达 | 写入 `handoff_requires`，不假装预检通过；提示带上不可达原因 |
| 导入时能力缺失 | 退出 1，不 PUT |
| 旧 server 丢掉未知 JSON 字段 | PUT 已发生，CLI 发现回执没有声明后退出 1 |
| 订阅没有声明 | doctor 仍探活；可达则为 ready |

## 取舍

- 不把探活结果写进配置。能力面会随对端升级变化，落盘一份会变成过期的「上次是好的」。
- 不在 doctor 失败时返回非 0。现有 doctor 对 dws 缺失也不以退出码判红；对端是另一产品，
  把它绑成 cc-stand 的启动门禁会让没装 task-intake 的机器无法用体检。
- schema 2 才允许 `requires`，而不是把键塞进 schema 1。旧二进制对未知键 fail-closed，
  这是模板格式既有的版本协商，不另造一条兼容旁路。
