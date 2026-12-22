# 历史消息分页协议

## 背景

Web 控制台的订阅时间线通过：

```text
GET /api/subscriptions/{subscription_id}/messages?limit=80
GET /api/subscriptions/{subscription_id}/messages?limit=80&before=<cursor>
```

读取本地消息仓库和按需补拉 DWS 历史。该接口服务的是控制台时间线，不负责
推进 `poll_cursor`，也不代表 agent 触发进度。

曾出现过一个问题：本地缓存只有一页以内，或 DWS 补拉失败时，前端仅用
`messages.length < limit` 推断“已加载全部历史消息”。这会把“本地不足一页”、
“DWS 暂不可用”和“真实到底”混为一谈。

## API 合约

响应必须包含：

```json
{
  "messages": [],
  "pending": [],
  "has_more": true,
  "next_before": "2026-06-07T01:03:24+08:00",
  "next_cursor": "page:example",
  "archive": { "count": 303, "payload_bytes": 592140, "warning": false },
  "sync_error": {
    "kind": "not_authenticated",
    "message": "...",
    "hint": "DWS 登录态不可用，请重新登录。",
    "action": "dws auth login"
  }
}
```

字段语义：

- `messages`：按时间升序返回的一页消息。
- `pending`：该订阅未完成的 inbox item。
- `has_more`：后端对“是否还可能有更早历史”的判断。前端不得用本页条数替代。
- 有 `next_cursor` 时，将其原样作为下一次请求的 `before`。它包含服务端查找分页状态的随机句柄。
- 本地分页结束后，`next_before` 提供向平台探索更早历史的兼容时间边界。
- `archive` 给出该对话消息条数、规范消息 UTF-8 字节数和 256 MiB 提醒。它不含 WAL、索引和外部附件。
- `sync_error`：DWS 懒加载或补拉失败时返回。已有本地消息仍可展示。

`before` 接受 `page:` 句柄及下列两种时间格式。

```text
RFC3339:              2026-06-07T01:03:24+08:00
DWS/local datetime:   2026-06-07 01:03:24
```

无效或过期的分页句柄返回 HTTP 409。其它无法解析的格式返回 HTTP 400，不能静默当作空 cursor。静默降级会导致接口重新返回
最新页，前端去重后看起来像“向上拉没效果”。

## 后端判定规则

`local_only=true` 跳过同步、媒体下载和平台历史补拉。此时 `has_more` 仅表示本地还有下一页。
本地句柄冻结流 ID、首次入库最高序号、读取版本和路由。用发送毫秒及序号共同定位下一页。
同一毫秒的消息不会被截断，翻页期间新写入的消息在刷新后出现。清理、修订、改绑、重启、
句柄过期或被淘汰后重新请求第一页。

允许平台读取时，使用时间边界的请求沿用下列规则。

1. 无 `before` 时返回最新 `limit` 条；只要有消息，`has_more=true`，因为用户还可继续向上探索。
2. 有时间格式的 `before` 时先按索引读取本地页和一个额外的候选位置。
3. 如果本地返回满 `limit`，直接返回 `has_more=true`，不触发 DWS backfill，避免 UI 被远端慢请求拖住。
4. 如果本地不足 `limit`，尝试从 `[before-30d, before)` 补拉 DWS 历史。清理截止时间及之前的范围不再补拉。
5. DWS 补拉失败时返回已有本地消息、`sync_error` 和 `has_more=true`。这是“可重试”，不是“到底”。
6. DWS 成功且没有更早消息时，才返回 `has_more=false`。

这些规则只描述控制台时间线分页。`sync_cursor` 仍由 `syncMessages` 推进，详见
[`poll-cursor-design.md`](./poll-cursor-design.md)。

## 前端规则

前端时间线必须遵守：

- 只用响应里的 `has_more` 决定是否显示“已加载全部历史消息”。
- 第一页到达后才开始观察顶部是否可见。首屏内容和分页位置从同一份查询结果读取，避免在游标就绪前按时间翻页。
- 下一页依次使用 `next_cursor`、`next_before`、当前最老消息时间。已加载历史页时沿用历史页的分页位置，首页刷新不能覆盖该位置。
- 分页句柄返回 409 时清空过期页并重新获取首页，不用旧页时间拼接不同快照。
- `fetchOlderMessages` 失败时保留 `hasMore=true`，显示“更早消息加载失败”，允许用户继续重试。
- 响应带 `sync_error` 时显示 warning 和恢复动作，例如 `dws auth login`。
- 不得再用 `messages.length < limit` 推断历史到底。

## 回归场景

必须覆盖：

- `before=2026-06-07 01:03:24` 能返回更早本地消息。
- `before=bad` 返回 400。
- 本地满页时不调用 DWS，且 `has_more=true`。
- DWS 补拉失败时保留本地消息，返回 `sync_error` 和 `has_more=true`。
- DWS 确认无更早消息时，才返回 `has_more=false`。

