# CR 29853268 待采纳意见核对

核对对象：[CR 29853268](https://code.alibaba-inc.com/alidingtalk-dws/cc-stand/codereview/29853268)，
基线 `046e26fc`，2026-09-09。普通评论接口返回 0 条；AI 评审助手有 68 条待采纳意见，
已采纳、已忽略、误报均为 0。下表编号按本次页面顺序记录，不是平台评论 ID。
意见已经全部读取；没有点击平台的采纳、忽略、误报或再次评审按钮。

## 总结与判断

采纳 7 条：4、13、21、30、34、56、66，其中 4 与 21 是同一文案问题。
功能修复为 Qoder v3 来源识别、Mission API 内部错误隔离、异常旧记录的恢复兜底。
其余为 CLI 提示和历史字段说明，不改变已确认的前端。

其余 61 条不修改。多数状态同步意见仍假定 Mission 是协调状态机，与本次设计相反。
消息状态以 Inbox 为权威，关联往来查询实时读取 Inbox 状态；Mission 摘要由发起订阅维护，
忽略或中断消息不能自动改写摘要。事务提交前发布内存、共享归档时间指针、移除订阅切换依赖等
建议还会引入回滚、别名或页面状态问题，不能直接应用生成的补丁。

## 逐条判断

| # | 位置 | 意见摘要 | 判断与依据 |
|---|---|---|---|
| 1 | `web/src/app.tsx` | 内联路由组件每次渲染重新创建 | 不采纳。`createRoute` 在模块顶层执行，不在组件渲染内。 |
| 2 | `web/src/types/api.ts` | 类型定义应移到使用位置之前 | 不采纳。TypeScript 允许前向引用；当前按业务域组织类型，没有依赖错误。 |
| 3 | `web/src/api/missions.ts` | 非空断言可能传入 undefined | 不采纳。`enabled: !!id` 与同一闭包的 ID 一致，调用方未使用无 ID 的手动 refetch；改为请求空路径会掩盖错误。 |
| 4 | `cmd/cc-stand/mission_cmd.go` | subs message 身份错误提示不清楚 | 采纳。直接说明 Agent 模式不能传 `--subscription`，它仅用于本人控制。 |
| 5 | `cmd/cc-stand/mission_cmd.go` | 重命名共用错误清理函数 | 不采纳。没有功能问题，不为命名新增错误处理层；保留 CLI 稳定失败码。 |
| 6 | `bridge/server.go` | 恢复失败应阻止整个服务启动 | 不采纳。数据迁移失败已阻止加载；单条消息的执行失败由 Inbox 记录，控制台仍需可用。 |
| 7 | `bridge/server.go` | 删除一处空行 | 不采纳。纯空行偏好，不扩大改动。 |
| 8 | `bridge/server.go` | 旧事项重跑的 409 应有说明 | 不采纳。现有提示已是“旧版事项已停止，请新建内部消息”，409 对应不可重跑的资源状态。 |
| 9 | `bridge/server.go` | 删除另一处空行 | 不采纳。同 7。 |
| 10 | `bridge/server.go` | 删除 coordinator stop 可能泄漏资源 | 不采纳。旧 coordinator 的启动、实现与生命周期一起退出，没有遗留启动点。 |
| 11 | `bridge/store_sqlite.go` | full-state 写入增加 Context 参数 | 不采纳。该路径受 Store 事务控制，建议也承认当前无问题；不扩展整个存储调用链。 |
| 12 | `bridge/types.go` | retired 的 omitempty 影响兼容 | 不采纳。缺省 bool 为 false；迁移显式写 true。旧二进制不支持新 schema，不能靠 JSON 字段实现降级。 |
| 13 | `bridge/types.go` | projection 字段说明仍像活动逻辑 | 采纳。将旧 assignment、projection、hold 注释改为历史兼容用途。 |
| 14 | `web/src/app.tsx` | 另一处内联路由组件性能问题 | 不采纳。同 1。 |
| 15 | `bridge/turn_input.go` | 所有内部消息 ID 都应清理 | 不采纳。ID 是路由及回复的精确引用，JSON 编码负责转义。`sanitizePromptString` 仅替换控制字符，并非权限或注入过滤器，不应改写引用键。 |
| 16 | `mission-panel.tsx` | 名称查询函数必须 memo | 不采纳。小规模本地查询，没有 memo 子组件或测量证据；局部函数并非 React 违规。 |
| 17 | `bridge/prompts.go` | 没有 coordinator 时应禁用跨订阅能力 | 不采纳。显式消息通过现有 worker 执行；权限仍读取订阅配置，不再依赖已删除的协调器。 |
| 18 | `bridge/prompts.go` | 删除 todo.md 注入需要自动迁移 | 不采纳。用户明确要求旧文件保留、不自动解析迁移，新机制不依赖 todo.md。 |
| 19 | `bridge/store.go` | 浅拷贝需要额外注释 | 不采纳。结构体只有值字段，现有拷贝正确，没有新增可变容器。 |
| 20 | `bridge/store.go` | 迁移后应再全表验证未遗漏旧项 | 不采纳。启动先在独占数据目录锁下以 SQL 扫全 Inbox，匹配子项和 origin；事务失败不发布状态。保留既有回滚和重复迁移用例，56 另补恢复兜底。 |
| 21 | `cmd/cc-stand/mission_cmd.go` | mission 身份错误提示不清楚 | 采纳。与 4 合并，统一说明参数归属。 |
| 22 | `cmd/cc-stand/mission_cmd.go` | 隐式订阅环境变量可能为空 | 不采纳。`hasImplicitProxyContext` 的定义就是检查该变量非空，随后解析当前 Turn。 |
| 23 | `web/src/lib/mission-command.ts` | 正则结果类型断言不安全 | 不采纳。正则明确枚举五个命令，已有解析边界测试；重复枚举不增加运行时保证。 |
| 24 | `web/src/lib/mission-command.ts` | JSON.stringify 构造匹配键性能差 | 不采纳。事件有界，JSON 保留字段边界；无性能证据的拼接替代还容易产生键碰撞。 |
| 25 | `bridge/mission_engine.go` | runtime 指针需引用计数 | 不采纳。Go 引用保持对象存活，不存在删除 map 导致悬空指针；Turn 权限在 turnMu 下复验并持有到提交，配置受 pollMu 保护。 |
| 26 | `bridge/mission_engine.go` | 列表入口应拒绝空订阅 ID | 不采纳。Agent 先通过 Turn 身份验证；owner 的全量查询允许不指定订阅，不能一概拒绝。 |
| 27 | `bridge/mission_engine.go` | 更新应该验证 Mission 而非 Turn | 不采纳。两者都验证：Turn revision 防迟到请求，Store 事务内再读取目标记录并检查发起订阅。 |
| 28 | `bridge/mission_engine.go` | 恢复会无限并发启动消息 | 不采纳。`beginRound` 保证同订阅单轮串行，重复排队去重；执行已有 30 分钟上下文。没有新增独立协调并发。 |
| 29 | `cmd/cc-stand/action.go` | capability 与订阅头可能不成对 | 不采纳。代码在同一条件内写入两头；后端校验请求正文与订阅头一致。无 capability 的 owner 路径单独鉴权。 |
| 30 | `bridge/turn_input.go`、`agent/qoder/transcript.go` | v3 升级遗漏消费者 | 采纳。Qoder 只识别 JSON v2，导致 v3 Proxy 来源丢失及正文进入元数据；补认 v3，继续接受历史 v1/v2，拒绝未知版本。无需前端协议适配。 |
| 31 | `bridge/turn_input.go` | participants/source IDs 逐项清理 | 不采纳。同 15。保留订阅、消息引用原值，正文清理与 JSON 转义各司其职。 |
| 32 | `bridge/worker.go` | 删除 recordMissionProjection 丢上下文 | 不采纳。每轮通过 `missionTurnContextForSubscription` 读取共享记录，权限按参与者与 endpoint 验证；旧 assignment 投影已无业务用途。 |
| 33 | `bridge/mission_api.go` | HTTP 层重复验证分页范围 | 不采纳。`missionPageBounds` 已集中处理负数、缺省和上限 100，不复制规则。 |
| 34 | `bridge/mission_api.go` | 返回原始错误泄漏内部细节 | 采纳。业务错误按精确允许列表返回；数据库等未识别错误使用通用 500，避免路径及表名出现在响应。 |
| 35 | `bridge/mission_records.go` | v4→v5 迁移应使用最新版本常量 | 不采纳。迁移步骤必须固定为 4→5，随最新版本常量变化会错误跳过未来迁移。 |
| 36 | `bridge/mission_records.go` | 幂等设计需补更多结果和测试 | 不采纳。当前返回原条目及 created=false；既有 12 路并发、冲突、回滚、重启用例覆盖，不增加重复结果字段。 |
| 37 | `bridge/mission_records.go` | 事务提交前先更新内存 | 不采纳。提交后在同一 Store 锁内发布才保证失败不污染内存；发布操作无可恢复错误。反向修改会破坏事务回滚。 |
| 38 | `bridge/mission_records.go` | ArchivedAt 指针直接赋值即可 | 不采纳。字段是 `*time.Time`；直接赋值会共享可变指针，现有值复制正确。 |
| 39 | `bridge/mission_migration.go` | SQL 迁移复杂，需完整性和并发处理 | 不采纳。已有独占启动锁、全表匹配、单事务和失败回滚测试；20、40、55、68 均为相关重复顾虑。 |
| 40 | `bridge/mission_migration.go` | 解析失败可跳过并继续迁移 | 不采纳。跳过损坏记录会把未知执行/发送事实带入已启动服务；整笔失败且不发布状态是有意的安全边界。 |
| 41 | `web/src/routes/inbox.tsx` | effect 不应依赖 subscriptionId | 不采纳。切换订阅需要关闭没有 URL selection 的旧事项面板；删除依赖会保留前一订阅的查看状态。 |
| 42 | `web/src/routes/inbox.tsx` | openMission 应 useCallback | 不采纳。没有依赖函数引用稳定性的 memo 子组件，不为未来假设加入缓存。 |
| 43 | `web/src/routes/inbox.tsx` | hidden 属性和类冗余 | 不采纳。无功能缺陷；当前保持 Inspector 挂载以保留草稿，已确认前端不做纯风格调整。 |
| 44 | `bridge/action_plan_engine.go` | 对账时不应再次退役旧项 | 不采纳。对账会把 unknown 转回 pending/processing，随后必须收起未发送动作，防止旧流程被重新启动。 |
| 45 | `bridge/worker.go` | 旧 coordinator 仍运行可能不一致 | 不采纳。旧实现已经删除；能力只按当前配置判定，同 17。 |
| 46 | `bridge/engine.go` | 删除 missionOnly 会阻止控制轮次 | 不采纳。旧必需 Mission 控制轮次已退役；正常订阅消息不设 ControlOnly，本人通过 owner API 控制。 |
| 47 | `bridge/engine.go` | 恢复 controlOnlyMissionTurnAllowed | 不采纳。同 46。 |
| 48 | `bridge/engine.go` | ignoreItemAtRevision 应同步 aggregate | 不采纳。记录没有执行状态，关联消息状态查询直接读 Inbox。 |
| 49 | `bridge/engine.go` | ConvertToDraft 应同步 aggregate | 不采纳。同 48。 |
| 50 | `bridge/engine.go` | DismissAllContext 应同步 aggregate | 不采纳。同 48，批量忽略不改业务摘要。 |
| 51 | `bridge/engine.go` | supersede 应同步 aggregate | 不采纳。同 48。 |
| 52 | `bridge/engine.go` | fail 应同步 aggregate | 不采纳。同 48。 |
| 53 | `bridge/engine.go` | markPendingReply 应同步 aggregate | 不采纳。同 48。 |
| 54 | `bridge/engine.go` | delivery cursor reset 应恢复旧 Mission | 不采纳。旧记录不可续跑是明确升级契约，不能通过游标重置恢复。 |
| 55 | `bridge/mission_migration.go` | panic 时 rows 不释放 | 不采纳。正常/错误路径均关闭 rows；panic 时外层 defer tx.Rollback 释放事务资源。显式关闭游标后才执行后续写入，不延长读游标寿命。 |
| 56 | `bridge/engine.go` | 混合旧字段的内部消息可能重新入队 | 部分采纳。正常启动迁移已覆盖旧项；另在恢复入口优先收尾带 retired/link 标记的非终态，补混合字段、重复恢复和落盘用例，不恢复旧状态机。 |
| 57 | `bridge/engine.go` | runClaimedRound 丢 aggregate 同步 | 不采纳。同 48。 |
| 58 | `bridge/engine.go` | subscriptionMessagePolicy 可能未实现 | 不采纳。实现位于 `mission_engine.go`，检查退役、开关、启用状态和双方 endpoint。 |
| 59 | `bridge/engine.go` | runClaimedRound defer 丢 aggregate 同步 | 不采纳。同 48。 |
| 60 | `bridge/engine.go` | 删除 projection 丢上下文 | 不采纳。同 32，新记录和关联消息均持久化，按需重建投影。 |
| 61 | `bridge/engine.go` | 空 prompt 回落未同步 aggregate | 不采纳。同 48，仍写回 Inbox 真实状态。 |
| 62 | `bridge/engine.go` | IgnoreContext 应同步新记录状态 | 不采纳。同 48。现有回归明确断言忽略后业务摘要不变。 |
| 63 | `bridge/engine.go` | InterruptItem 应同步新记录状态 | 不采纳。同 48。 |
| 64 | `bridge/engine.go` | 旧 MissionLink 不应阻止 execute | 不采纳。禁止旧执行是升级要求；需要继续时创建新消息。 |
| 65 | `bridge/engine.go` | 外部 execute 也应放行旧 MissionLink | 不采纳。同 64。 |
| 66 | `bridge/action_plan.go` | 解释旧投影限制删除后的边界 | 采纳。注释说明旧轮次整体拒绝，新内部消息沿用普通 Action Plan 权限和发送策略。 |
| 67 | `bridge/engine.go` | 删除 mission 锁后缺少并发保护 | 不采纳。旧协调写者已不存在；迁移在启动独占锁内、新记录在 Store 锁/事务内。不能删除建议补丁中夹带的其他运行时锁。 |
| 68 | `bridge/engine.go` | 旧数据恢复可能遗漏 | 不采纳其恢复旧执行的方向。加载前已执行全量退役、原子提交、Proxy 轮换；56 另加异常记录兜底。 |

## 验证范围

本轮增量按 L1：Qoder 的确定性来源识别、API 错误隔离、旧条目恢复以及说明修正。
不修改模型提示词正文、任务推进协议、路由目标或审批/发送策略；不运行真实钉钉写入。
原 CR 的 12 轮 Codex L2 证据见 [原验证记录](mission-records-2026-09-08.md)，不冒充本轮新增回放。
新增测试先在未修复的实现上执行，再验证修复结果。

### 改前复现

在 `046e26fc` 的实现上加入回归用例，以下两个命令均按预期失败：

```sh
go test ./agent/qoder -run '^TestEnrichQoderSessionInfoMarks' -count=1
go test ./bridge -run '^Test(MissionAPI|LegacyMissionRecoveryRejects)' -count=1
```

- v3 transcript 被标记为 `acp+transcript`，provider 的 v3 标题也进入普通元数据，未标记 Proxy。
- Mission 创建和内部消息投递的模拟存储错误被原样写入 HTTP 响应；`permission denied` 还被
  错分为 403。测试错误只含合成路径和表名，没有真实私有数据。
- 六种混合历史条目（retired、link、两者同时存在，分别处于 queued/processing）都回到 queued，
  没有持久化停止标记。此处为合成异常数据，不据此声称实际升级遗漏过记录。

### 改后验证

上述用例修复后通过（Qoder 0.477s、bridge 0.605s）。另外补充旧 Action Plan 的恢复断言：
sending 保留为 unknown，远端凭证保留，pending 收起为 skipped，不能执行重放，重复恢复不改变事实。

```sh
go test -race ./bridge -run '^Test(MissionRecord|MissionAPI|SubscriptionMessage|LegacyMission|MissionPrompt|MigrationImportsLegacyStateJSON|ExecutionSessionCatalogExcludesProxyAndManagedProviderSessions)' -count=1
make test-boundary-ci
cd web && npm run build
```

上述三项均通过；race 31.059s。前端仍为 `index-CNrd8fkT.css` 和 `index-d4lobups.js`，
本轮没有修改 Web 源码，保留已确认的交互版本。

### 项目定向检查与未通过项

```sh
go test ./cmd/cc-stand ./bridge ./dingconfig ./platform/dingtalkdws ./agent/claudecode ./core ./agent/qoder
go test ./agent/qoder -count=1
go test ./bridge -run '^TestL3ReadOnlyDWSShimEnforcesAllowlist$' -count=1
```

首个项目定向命令未全绿：cmd/cc-stand、dingconfig、dingtalkdws、claudecode、core 五包通过；
bridge 500.098s，仅 `TestL3ReadOnlyDWSShimEnforcesAllowlist` 失败；Qoder 有三个 ACP 初始化超时。
Qoder 不与其他检查并发，单独重跑整个包后通过（2.960s）。初始化实现和相关测试本轮未修改，
首次超时仍记录在此，不把隔离通过等同于并发稳定性已解决。

DWS shim 单独重跑仍失败（12.410s）：allowlisted read 的子进程退出码为 -1、没有输出。
在独立 worktree 的原 CR 基线 `046e26fc` 执行同一条定向命令，复现相同失败（11.998s）。
测试及 shim 源码相对该基线无变更；该结果属于本机已有验证限制，尚未确定进程被终止的原因，
没有改名、绕过或删除隔离检查。这个测试使用假 DWS，是确定性安全屏障测试，**不是实际钉钉 L3**。

因此本轮只能报告“新增回归、Mission race、Qoder 隔离全包、Web 构建和边界检查通过”，
不能报告本机项目定向测试全部通过。真实模型未新增回放，真实钉钉 L3 未执行。
