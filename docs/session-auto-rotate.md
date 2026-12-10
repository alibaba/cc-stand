# Proxy Session 自动轮转(Dream-triggered Session Rotation)

## 背景

cc-stand 的 proxy agent 通过 Claude Code CLI 的 `--resume <session-id>
--replay-user-messages` 维护跨轮次上下文。CLI 每次 resume 时会把该 session
对应的 `~/.claude/projects/<projectKey>/<session-id>.jsonl` **全量序列化为
HTTP request body 上传 Anthropic API**。

Anthropic API 有一个 **6MB (`6291456` 字节)** 的 request body 硬性上限。
一旦 jsonl 累积超限,该 session 就再也发不出请求,报:

```
API Error: 400 Exceeded limit on max bytes to request body : 6291456
```

主要膨胀源:

- **base64 图片**:cc-stand 用 Anthropic 官方 vision content block 送入图片
  (`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"..."}}`),
  一张 1080p 截图 ≈ 2-3MB base64 永久留在 jsonl。
- **累积的 tool_result**:Read 大文件、大命令输出等会作为 tool_result 存入历史。

## 为什么不能靠 Claude Code CLI 自身的 auto-compact

CLI 的 `/compact` 需要向 Anthropic 请求让模型生成摘要 —— 那次请求 body 同样
带全量历史,会**同样撞 6MB 上限**,属于死循环。CLI 自身的 auto-compact 阈值
基于 token 估算,而 base64 内容 token 估算不准,常常 token 未到阈值而字节数已
远超 6MB。

## 设计:借 cc-stand 已有 dream 机制做 session handoff

cc-stand 有成熟的 dream/consolidation 机制(见 `bridge/memory.go`):

- Nightly 时钟(默认 03:30)触发一次 `Dream()`,把当天对话消化成
  `style.md` / `profile.md` / `memory.md` / `memory/YYYY-MM-DD.md`。
- 这些文件通过每个订阅的 `AGENTS.md` Read Protocol,在**新 proxy session 一
  启动时**被显式恢复；Codex 自动加载 cwd 的 AGENTS，其他 agent 按自身项目记忆
  规则加载，再读取订阅索引。

本设计新增一条 dream 触发路径:**session 累积 body 逼近 6MB 时,主动触发一次
handoff dream**,把当前 session 的关键上下文浓缩到独立的、有界的
`memory/session-handoff.md`,然后**换新 agent session**。新 session 通过 Read
Protocol 在 user-level cold-start 上下文中读取它，继承必要上下文。

## 三层机制

### 层 1 — 预防式监控(每 proxy turn 结束后)

位置:`bridge/engine.go:runAgentTurnWithAutoRotate` 循环内成功分支。

- 从 store 拿当前 sessionID
- 用 `filepath.Glob(~/.claude/projects/*/<sessionID>.jsonl)` 定位 jsonl
- `os.Stat` 拿字节数
- 超过 `SessionRotate.ThresholdBytes`(默认 4MB,留 2MB buffer)→ 记入
  内存 `pendingRotations[subID] = "size_threshold"`

不立即 rotate 是为了不打断当前 turn(用户还在等回复);由下次 turn 起前消费。

### 层 2 — 主动 rotate(下一 proxy turn 开始前)

位置:`bridge/engine.go:runAgentTurnWithAutoRotate` turn 开始处。

- 消费 `pendingRotations[subID]`
- 调 `doProxySessionRotation`:
  1. 采集 handoff 输入(见下节)
  2. 调 `DreamHandoff(ctx, subID, input)`；只有 adapter 支持无工具 session 时才用
     memory agent，否则直接写确定性 handoff
  3. 事务式清除 store session-id，删除 runtime，同步关闭旧 `AgentSession`
  4. 让下次 `runAgentTurn` lazy 建新 runtime + 新 session

### 层 3 — 响应式 fallback(6MB 报错命中时)

位置:`bridge/engine.go:runAgentTurnWithAutoRotate` for-retry 循环内错误分支。

- `isBodySizeExceededError` 检测 error message 是否包含 `"max bytes to
  request body"` 或 `"Exceeded limit on max bytes"`
- 命中且是**首次尝试** → 立即执行层 2 完整流程 → 重跑本 turn 一次
- **同 turn 只重试一次**(`attempted` flag),防死循环;重跑仍失败则把
  错误抛给上层
- 用于兜住"预防监控没赶得上"的极端 case(比如一次消息突然带了几 MB 的
  base64 图,一 turn 就爆)

## Ghost session 守卫(issue #690686)

### 背景:幽灵 session id 死循环

bridge 在事件循环里把每个带 `session_id` 的 agent 事件即时持久化到 store。
Claude CLI 可能在 init/compaction 事件里上报一个**尚未落盘**的新 session id
(进程在写 jsonl 前被打断、崩溃或被轮转停掉),该 id 就成了"幽灵":

- 下一轮 `--resume <ghost-id>` 必然失败:`No conversation found with session ID`
- 旧逻辑只 `clearRuntimeSessionIfCurrent` 清 id 然后把本轮判失败,等下一次独立
  触发才有机会起 fresh session;触发稀疏时订阅长期静默失联
- 若 fresh 一轮再次在中途留下幽灵 id，循环重复，每次 uuid 不同

### 防线 1:resume 前校验

位置:`bridge/engine.go:runAgentTurnOnce` session 启动分支。

- 起 session 前,若 agent 实现 `core.SessionIDValidator`(claudecode 的
  `ValidateSessionID` 会 `os.Stat` `~/.claude/projects/<projectKey>/<id>.jsonl`),
  用它校验 store 里的 session id
- 校验不过:清 store、按 "stored session could not be resumed" 记 proxy handoff、
  本轮直接起 fresh session
- 未实现校验器的 agent(codex/qoder 等)行为不变
- 此前该校验器只接在未被 cc-stand 使用的 `core.Engine` 路径;现在接入了
  生产链路 `bridge.Engine`

### 防线 2:missing-resume 当场有界重跑

位置:`bridge/engine.go:runAgentTurnInternalWithRuntime`。

- `runAgentTurnOnce` 命中 `isMissingResumeSessionError`(StartSession 失败或
  EventError 两个检测点)时清 id 并返回 not-delivered。除 Claude/Codex 的
  “conversation/rollout not found” 外，也包括 ACP resume 成功但会话并未绑定
  的签名 `stored session could not be resumed`（见
  [未绑定的 ACP 恢复](acp-unrestored-session.md)）
- 包装层识别该错误签名后**立即重跑一次**(此时 store 已清空,重跑必然起
  fresh session),不再等下一次独立触发
- 只重试一次:重跑仍失败(含再次 missing-resume)直接把错误抛给上层,防死循环
- ctx 已取消时不重跑

## Handoff 输入采集

`session_rotate.go` 里两个主要 collector:

### `collectRecentTurnsFromProvider(ctx, provider, sessionID, n)`

通过 agent 的 `core.HistoryProvider` 抽最近 n 条 user/assistant 消息的纯文本。
Codex 和 Claude Code 都实现该接口，因此 bridge 不需要猜不同 agent 的私有存储格式。

- 单条内容按 rune 截断，避免大 tool result 再次撑爆 handoff prompt
- provider 即使没有遵守 limit，bridge 仍只保留最后 n 条
- cold-start wrapper 先归一化为 `本轮新增任务`，前置 snapshot/渠道历史不进入 handoff；
  reset/`READY` 轮次被过滤
- 序列化格式:`[HH:MM role] text\n\n`

`collectRecentTurnsFromJSONL` 仅保留为旧 Claude session 的兼容 fallback 和已有格式测试；
主流程优先使用 `HistoryProvider`。两个 provider 的 scanner 都允许 32MB 单行并检查
`scanner.Err()`，避免 Codex developer context 或 Claude base64 行超过 256KB 后静默丢掉
后续真实对话。

### `readTodayArchiveForHandoff(proxyDir, date, maxBytes)`

读当天 `archive/raw-YYYY-MM-DD.jsonl`。

- 超 `maxBytes`(默认 32KB)只取尾部,保留最新消息
- 用于补"今日早段还没进入当前 session 的消息"(比如 daemon 重启前的消息)

## Handoff 输出:`memory/session-handoff.md`

`DreamHandoff` 可通过 `runMemoryAgent` 起临时无工具 memory agent session。Claude adapter
使用 safe mode、空 built-in tool 集、MCP deny 和 strict MCP config；Codex adapter 使用隔离临时目录、
ephemeral/read-only、结构化输出并关闭 web、用户配置、rules 和工具 feature，bridge 观察到任何 tool-use
event 都拒绝模型结果。其他未实现 `ToollessSessionStarter` 的 adapter 自动进入 deterministic fallback。输出白名单只有
`memory/session-handoff.md`；即使模型同时返回 `AGENTS.md`、style/profile、memory 或
daily 文件，也全部忽略。没有返回唯一允许目标时触发 deterministic fallback。

handoff 文件每次原子覆盖，不复制上一个 handoff，按 rune 限制为 12K。内容只保留当前
任务、已达成决策、未闭环待办、最近关键要求和上下文锚点，并标记为低信任历史恢复数据。
memory agent 失败或无合法输出时，bridge 将最近 session turns 和当天渠道 archive 组合
成有界确定性 handoff。只有原子写盘也失败时才返回错误；session swap 仍继续。所有输入
和输出先修复非法 UTF-8。

## 配置

`~/.cc-stand/config.yaml`(在 `dingconfig/config.go:SessionRotateConfig`):

```yaml
runtime:
  session_rotate:
    enabled: true                # *bool 区分未设置(默认 true)和显式关闭
    threshold_bytes: 4194304     # 4MB,Anthropic 6MB 上限留 2MB buffer
    handoff_recent_turns: 30     # HistoryProvider 最近消息采样条数
```

`enabled` 用 `*bool` 是为了区分"YAML 里未指定"(自动默认 true)和"显式设为
false"(用户显式关闭)。

## 边界与降级

| 场景 | 处理 |
|---|---|
| session 首次未落盘(sessionID 拿不到) | statSessionJSONL 返回 (0, nil),不触发 rotate |
| jsonl 找不到 | 同上,静默返回 |
| `filepath.Glob` 匹配多个(理论不该发生) | slog.Warn + 取第一个 |
| memory agent 失败、无输出或输出越过文件白名单 | 原子写确定性 handoff 后继续 session swap |
| 确定性 handoff 也写盘失败 | slog.Warn；仍尝试 session swap |
| session metadata clear 写盘失败 | Store 回滚内存态，保留旧 runtime，当前消息不投递并返回显式错误 |
| 关闭旧 session 返回错误 | 已同步调用 `AgentSession.Close()` 并记录错误，不以 no-op `Agent.Stop()` 代替 |
| `runtimeFor` 失败 | 层 2 静默跳过,层 1 静默跳过 |
| execution session | **不监控、不 rotate**(execution 寿命短) |
| `SessionRotate.Enabled=false` | wrapper 直接透传到 runAgentTurn,行为等同 upstream |
| 单条消息本身 >6MB(极端) | 层 3 fallback 触发一次 rotation + 重跑;重跑仍失败(极极端)则抛错 |
| store 里残留幽灵 session id(jsonl 不存在) | resume 前 `SessionIDValidator` 校验不过 → 清 id 起 fresh;校验器缺失的 agent 由 missing-resume 有界重跑兜底 |
| resume 进程启动后报 No conversation found | 清 id 后当场重跑一次 fresh session;重跑仍失败才判本轮失败 |

## 状态存储

- `pendingRotations`:进程内 `map[string]string`,由 `sync.Mutex` 保护;
  daemon 重启即丢。丢失可接受:下次 turn 结束时会重新 stat jsonl,标记会
  自然回来。
- 轮转状态:handoff 摘要原子覆盖到 `~/.cc-stand/subscriptions/<subID>/memory/session-handoff.md`
- session-id 清理:调 `store.ClearSession(sKey)` 事务式持久化到
  `~/.cc-stand/state.json`；写盘失败回滚内存态，不宣告 rotation 成功
- lifecycle:handoff 期间只持有 subscription key 的 lifecycle lock，不长期占用全局配置
  reset barrier；同 key 不会启动新 turn，其他 subscription 和配置 reset 仍可推进

## 手动验证

### E2E 主路径(层 1 + 层 2)

1. 编辑 `~/.cc-stand/config.yaml` 把阈值调低到 `102400`(100KB)迫使 rotate
   快触发:
   ```yaml
   runtime:
     session_rotate:
       enabled: true
       threshold_bytes: 102400
       handoff_recent_turns: 10
   ```
2. `make restart` 重启 daemon
3. 给某订阅发几条消息让 jsonl 累积超 100KB
4. 观察:
   - 日志(`~/Library/Logs/cc-stand.log`)出现 `session_rotate: marking pending
     rotation` 和 `session_rotate: swap complete`
   - `~/.cc-stand/subscriptions/<subID>/memory/session-handoff.md` 被原子更新，且内容有界
   - `~/.cc-stand/state.json` 里该 subscription 的 proxy session-id 换成新 UUID
5. 再发一条消息,确认新 session 起来后能读到 handoff 摘要(agent 回复中体现出
   对之前上下文的连续性)

### 层 3 fallback

1. 阈值调回 6MB(或更大)关掉预防
2. 用一个已经很大的 session(接近 6MB)触发真实 API 400
3. 观察日志出现 `session_rotate: emergency rotation on API body-size error` +
   自动重跑成功

### 关闭

配置 `enabled: false` → 所有 rotation 逻辑短路,行为与本改动前一致(仍会遭遇
6MB 错误)。

## 单元测试

`bridge/session_rotate_test.go` 覆盖:

- `isBodySizeExceededError` 匹配/不匹配用例
- `sessionJSONLPath` 缺失场景
- `statSessionJSONL` 正常/文件缺失
- `collectRecentTurnsFromJSONL` 兼容规则(剔 base64、tool_result 截断、n 限流)
- `collectRecentTurnsFromProvider` 跨 agent 与二次限流
- cold-start wrapper 只提取真实当前任务并过滤 reset/`READY`
- handoff 唯一文件白名单、限长和 deterministic fallback
- malicious Dream 输出不能覆盖 `AGENTS.md` 或 `session-summary.md`
- 非法 UTF-8 下的确定性 handoff fallback
- `readTodayArchiveForHandoff` 尾截断、缺失日期

`bridge/engine_missing_resume_test.go` 覆盖(issue #690686,全部 stub agent,
不依赖真实 $HOME / dws):

- 幽灵 session id 被 `SessionIDValidator` 拒绝后直接起 fresh,不发起 resume
- StartSession 报 missing-resume 后本轮有界重跑 fresh 成功
- EventError 形态的 missing-resume(真实 claudecode 失败路径)同样重跑成功
- 重跑仍失败时严格只重试一次,且 store 已清空
- 校验通过的合法 session 保持 resume 语义不被误伤

`dingconfig/config_test.go` 覆盖:

- `SessionRotate` 默认值(未指定 → enabled=true, 4MB, 30 turns)
- `SessionRotate` 显式禁用(enabled=false 存活,不被 defaults 覆盖)

## 未做的事

- **图片压缩/downscale**:未在源头压缩图片。可作为后续优化,当前依靠
  session rotate 已足够(老图片随 old session 归档,新 session 从零开始)。
- **禁用 `--replay-user-messages`**:该 flag 用于 CLI 和 API 之间的 ack
  同步,禁用后果未明,暂保留。
- **`/compact` 兜底**:已论证在本场景无效(compact 自身触发 6MB),不实施。
- **Web UI 配置面板**:配置暂只支持 YAML,后续另开工单。
- **execution session 轮转**:execution session 寿命短(几十轮结束),不
  纳入本次机制。
