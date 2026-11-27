# Mission 记录与统一内部消息验证（2026-09-08）

基线为 `d72f95ef`，包含本机原安装版 v2.5.5 的 `60ce73c6`。改动移除业务协调器和必需子任务限制，
多个订阅共享一条 Mission；只有 `subs message` 的明确收件人进入现有 Inbox/worker。
设计见 [Mission 记录与消息通道](../cross-subscription-mission-design.md)。最高风险等级为 L3，
本次完成 L1/L2，真实钉钉 L3 未执行。

## L1：机制与回归

项目定向测试通过：

```sh
go test ./cmd/cc-stand ./bridge ./dingconfig ./platform/dingtalkdws ./agent/claudecode ./core
go test -race ./bridge -run '^Test(MissionRecord|SubscriptionMessage|LegacyMission|MissionPrompt|MigrationImportsLegacyStateJSON)' -count=1
make test-boundary-ci
cd web && npm test
```

覆盖多参与者与加入前往来共享、专属聊天/记忆边界、Turn 身份与来源权限、端点变更、
目标权限撤销、登记参与者和 Inbox 投递事务、并发重复提交、冲突、重启恢复、忽略、中断、
归档、订阅 ID 迁移与回滚、有界 prompt、审批草稿和不确定发送结果不重放。
旧数据测试从 schema 4 升级，保留历史业务字段和发送凭证，轮换旧 Proxy session；
注入持久化失败后无部分迁移，再次执行能完成，重复启动不修改已退休事实。

定向六个 Go 包全部通过（bridge 438.335s）；迁移收尾改动另跑相关 race 回归。
最终 Web 为 28 个文件、162 项用例，另有 6 项文档脚本测试通过；产品边界门禁通过。

提交 CR 前整合主干 `916ada76` 的共享规则全屏编辑器与修复汇总竞态修正，保留双方验证记录。
合并未改变本次 Mission 的提示词、CLI、消息处理、Store 或 L2 回放代码。合并后重新运行 Web
全量测试（162 项与 6 项脚本测试）、Web 与 cc-stand 构建，并通过新增的主干修复验证：

```sh
go test -race ./bridge -run '^TestDWSFixUnifiedRepair' -count=1
make build CC_STAND_SKIP_BUNDLED_DWS=1 VERSION=v2.5.6-dev.mission-records COMMIT=cdbe8920-dirty
```

7 项修复测试通过；未重跑先前通过且源码未变的真实模型回放，L2 证据仍按原回放基线记录。

## L2：生产适配器与真实模型

```sh
go build -o cc-stand ./cmd/cc-stand
CC_STAND_MODEL_REPLAY=1 CC_STAND_MODEL_REPLAY_OUT=/tmp/cc-stand-mission-l2-records \
  go test -timeout 30m ./bridge -run '^TestMissionRecordsModelReplay$' -count=1 -v
```

使用项目的 `cc-stand` 命令、生产 Codex exec adapter、`gpt-5.5`（low）和真实内部 HTTP/Store。
测试只控制入场顺序，模型实际调用 CLI、读取记录、更新进展和发送内部消息。DWS 使用合成适配器，
模型进程以 Darwin sandbox 禁止执行真实 DWS，测试不使用真实订阅或联系人。

**结果：PASS，340.32s，12 个 Proxy Turn。**

| 场景 | 结果 |
| --- | --- |
| A 建记录，分别联系 B、C | 只创建一条 Mission，独立内部投递 |
| B 再联系 D | 同一 Mission 加入第四名参与者，D 可读此前关联背景 |
| C 先反馈容量未确认 | A 记录等待事项，没有自动确认往返 |
| D 回 B，B 回 A | B 轮换 session 后恢复上下文；A 合并乱序反馈并保留容量待确认 |
| B 收到无关午餐消息 | 不产生 Mission 内部消息 |
| A 要求停止 | 更新进展并归档，给 B、C、D 各投递取消说明 |
| B、C、D 处理停止说明 | 关闭各自轮次，不形成确认循环；无剩余 queued 内部消息 |

12 轮都通过 `ignore` 结束当前处理，无外发 ActionAttempt。最终摘要明确“归档仅表示核对停止，
不代表发布完成”，并保留容量尚未确认的事实。保存记录没有被模型报告成发布成功。

[脱敏回放证据](mission-records-l2-2026-09-08.json) 保存每轮输入、决策、事件和错误；重复的
system prompt 按 ID 共用，`system_prompt_id` 对应顶层 `system_prompts`。没有保存 provider 原始 stderr。

首次回放发现 CLI 缺少来源订阅 header，被服务端拒绝；修复 header 并补 CLI 回归后，上述 12 轮
重新完整通过。首次失败中模型也未将被拒绝的请求当成成功。

## L3 与部署边界

未执行真实钉钉收发验收，也不将合成适配器或模型回放当成真实送达证明。
本地安装前构建 Web 与 `cc-stand`，停服后备份 data-dir 和 LaunchAgent；启动时迁移旧数据。
回滚必须恢复升级前的 schema 4 数据和对应二进制，不能仅将旧二进制换回。

默认 `make build` 下载内嵌 DWS 的 gitee 归档时连接失败，本地构建使用现有选项：

```sh
make build CC_STAND_SKIP_BUNDLED_DWS=1 VERSION=v2.5.6-dev.mission-records COMMIT=d72f95ef-dirty
```

该本地版本使用本机已有 DWS，不携带离线 DWS 安装包；不是正式发布产物。

本机安装验证（16:28 CST）：运行版本 `v2.5.6-dev.mission-records`，commit marker 为
`d72f95ef-dirty`，源码改动保留在 `youhuai/mission-records`，未创建正式版本提交。
schema 为 5，SQLite integrity check 为 `ok`；四条原先无法忽略的草稿均为 `ignored` 且
`legacy_mission_retired=true`，原正文保留，3 条旧 Mission 已归档。
80 份订阅 Markdown 记忆逐文件哈希不变，11 个旧 Proxy session 已清除，2 个 Execution session
保持原值，配置文件字节不变。后台轮询开启，DWS `authenticated=true`、`self_ok=true`。
浏览器确认事项列表、归档筛选和旧事项详情加载，连接指示为“在线”。

停服备份位于本机 `~/.cc-stand-backups/pre-mission-records-20260908-162702`，包含原 schema 4
data-dir、二进制、Web 资源、启动 wrapper 和 LaunchAgent。本机没有配置 owner CLI token，
离线 Turn 的 `mission list` 按既有权限要求拒绝；控制台查询正常，带当前 Turn 的 CLI 已由 L2 验证。

## 控制台交互验收（最终前端）

事项入口位于对话顶部，没有关联记录时整栏隐藏；列表与详情复用右侧面板，多条事项由用户
选择。查看选择保存在可选 URL 参数中，参与订阅链接保留事项，普通订阅切换清除选择。
该选择只影响展示，不改变模型输入、消息目标或权限。

内部订阅消息和操作者发给 Agent 的引导共用整行横线与浅底色，正文直接展开；来源、时间、
事项或保存规则入口位于正文外。真实的接收方 Agent 调用与结果按轮次接在输入之后；没有
产出时不会补造 Agent 回复。实际 Mission CLI 操作在 Agent 气泡内显示命令回执，展开可读
原始命令与 JSON；记录保存不表示事项完成。记录摘要刷新不插入新消息，也不改写历史回执。

前端增量风险为 L1，不改模型协议与提示词。`cd web && npm test` 为 28 个文件、162 项测试
通过，另有 6 项文档脚本测试通过；`npm run build` 和上述跳过内嵌 DWS 的 `make build` 通过。
新增覆盖来源归属、输入与实际处理轮次、记录查询与修改的 API 边界、空态及归档、参与订阅
跳转、命令与回执按调用身份合并、身份不明／结果截断时回退原始事件，以及显式保存规则
保留其他订阅配置、不在查看或展开时写入。

隔离的内存 API 合成样例使用真实构建资源，未向本地运行库注入演示数据。桌面浏览器验证了
顶部与右侧同步、来源在正文外、两类输入宽度一致且横贯内容区、输入后方 Agent 属于同一
Inbox、保存规则选项展开／收起、浅色与暗色显示。控制台无 error/warn 或横向溢出。前期
390×844 检查发现既有固定三栏布局会挤压对话，手机适配未通过，不列入本次完成范围。

本次确认的最终前端仍运行在交互预览中，尚未更新本地 8420 服务；此前 16:54 CST 安装的是
较早的对话内 UI 构建，build time 为 `2026-09-08T08:54:30Z`，备份位于本机
`~/.cc-stand-backups/pre-mission-chat-ui-*`。原始 schema 4 备份仍按上节保存。
浏览器合成验证不替代模型 L2 或钉钉 L3；前述 L2 证据保持有效，L3 由用户自行执行，当前未记录通过。
