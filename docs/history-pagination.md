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
- `next_before`：下一次向上翻页应传入的游标，通常是本页最老消息时间。
- `sync_error`：DWS 懒加载或补拉失败时返回。已有本地消息仍可展示。

`before` 支持两种格式：

```text
RFC3339:              2026-06-07T01:03:24+08:00
DWS/local datetime:   2026-06-07 01:03:24
```

其它格式必须返回 HTTP 400，不能静默当作空 cursor。静默降级会导致接口重新返回
最新页，前端去重后看起来像“向上拉没效果”。

## 后端判定规则

1. 无 `before` 时返回最新 `limit` 条；只要有消息，`has_more=true`，因为用户还可继续向上探索。
2. 有 `before` 时先读本地 `Store.LoadMessages(subID, before, 0, limit)`。
3. 如果本地返回满 `limit`，直接返回 `has_more=true`，不触发 DWS backfill，避免 UI 被远端慢请求拖住。
4. 如果本地不足 `limit`，尝试从 `[before-30d, before)` 补拉 DWS 历史。
5. DWS 补拉失败时返回已有本地消息、`sync_error` 和 `has_more=true`。这是“可重试”，不是“到底”。
6. DWS 成功且没有更早消息时，才返回 `has_more=false`。

这些规则只描述控制台时间线分页。`sync_cursor` 仍由 `syncMessages` 推进，详见
[`poll-cursor-design.md`](./poll-cursor-design.md)。

## 前端规则

前端时间线必须遵守：

- 只用响应里的 `has_more` 决定是否显示“已加载全部历史消息”。
- 下一页优先使用 `next_before`；缺失时才从当前最老消息时间生成 ISO cursor。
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

