# 侧边栏按钉钉会话分组展示（DingTalk conversation categories）

状态：已实现（`platform/dingtalkdws/categories.go`、`bridge/subscription_categories.go`、
`web/src/components/sidebar/sidebar.tsx`、`web/src/lib/subscription-groups.ts`）。
关联：`docs/platform-plugin-design.md`（平台适配器只读能力）、`docs/architecture-heavy-daemon.md`
（server 只读控制面）。

## 背景

侧边栏订阅默认按消息类型固定分「单聊 / 群聊 / 其它消息 / 已暂停」四组。钉钉客户端里用户已经
维护了一套个人「会话分组」（自定义分组），希望 cc-stand 的订阅列表也能按同一套分组归档展示。

DWS 提供只读能力：
- `dws chat category list --format json`：当前账号的自定义分组清单（`categoryId`、`title`），
  返回顺序即钉钉自定义分组的配置顺序。
- `dws chat category list-conversations --category-id <id> --format json`：分组内会话清单
  （`openConversationId`）。
- `dws chat list-top-conversations --format json`：当前账号置顶会话清单，用于内置「置顶」分组。

钉钉客户端还有内置分组「单聊 / 群聊」；DWS `category list` 只返回用户自定义分组，且不暴露
内置分组在自定义分组之间的插入位置（置顶分组亦是客户端本地状态）。因此内置分组采用固定
顺序：**置顶 → 自定义分组（按 DWS 返回顺序）→ 单聊 → 群聊**；未归入任何自定义分组的 DWS
订阅按 `source.type` 落入「单聊」或「群聊」。自定义分组即使 0 订阅也保留标题展示，
与钉钉分组配置保持一致。

本期只做展示层映射，不改变订阅配置、路由身份、摄取逻辑或发送策略。

## 数据流

```text
GET /api/dws/subscription-categories[?refresh=1]
  └─ Server.subscriptionCategories
       ├─ 内存缓存命中（TTL 5min，refresh=1 绕过）→ 按当前配置快照重算分组
       └─ 缓存过期/刷新
            └─ Adapter.ListProfileConversationCategories
                 ├─ ActiveProfiles（按当前 active 账号集合）
                 └─ 每个账号：category list
                      └─ 每个分组并发（上限 4）list-conversations
            └─ 写入缓存成员关系 → 按当前配置快照重算分组

Sidebar 切换「钉钉分组」
  └─ useSubscriptionCategories（只在开启时请求）
       └─ buildDingtalkSubscriptionGroups（按 group.id 聚合，未命中落「未分组」）
```

服务端缓存的是 DWS 返回的「账号 → 分组 → 会话成员关系」，响应里的 `subscription_ids`
每次请求按当前配置快照重算；订阅增删不需要刷新 DWS 就能立即反映到分组映射。

## 接口

`GET /api/dws/subscription-categories`（`?refresh=1` 强制刷新）：

```json
{
  "groups": [
    {
      "id": "<profile-selector>:<categoryId>",
      "title": "运维",
      "kind": "custom",
      "organization": "阿里巴巴",
      "profile": "",
      "subscription_ids": ["sub_..."]
    },
    {
      "id": "<profile-selector>:__pinned__",
      "title": "置顶",
      "kind": "pinned",
      "organization": "阿里巴巴",
      "profile": "",
      "subscription_ids": ["sub_..."]
    }
  ],
  "ungrouped_subscription_ids": ["sub_..."],
  "synced_at": "2026-12-15T00:00:00Z",
  "stale": false,
  "warning": ""
}
```

## 不变量

- **只读**：只调用 `chat category list` / `list-conversations` / `list-top-conversations`，
  不调用任何分组写命令；不改变订阅配置、轮询、发送或审批。
- **分组身份是 `categoryId`**：钉钉允许同一账号下重复分组名（实测存在两个「运维」）；
  API `id` 用 `profile + categoryId`（内置分组用 `profile + system key`），标题只用于展示。
- **内置分组固定顺序**：`置顶 → 自定义分组（DWS 顺序）→ 单聊 → 群聊`；置顶优先于自定义
  分组，未归类 DWS 订阅落入「单聊 / 群聊」，自定义空分组保留展示。
- **账号隔离**：分组按 active profile 分别读取，`profile`/`selector` 解析与订阅
  `source.profile` 对齐（精确 selector、source tag、corpId 兼容）；跨组织不混用分组。
- **未命中即未分组**：非 DWS 平台或无法归属的订阅进入 `ungrouped_subscription_ids`；
  前端展示为「未分组」。
- **暂停态不丢失**：前端按钉钉分组展示时，`enabled=false` 的订阅仍单独归入「已暂停」，
  不参与分组聚合。
- **缓存边界**：仅服务端内存缓存（5 分钟），不落盘；成员关系缓存与当前订阅配置解耦重算。
- **失败降级**：无缓存时读取失败返回 502；有旧缓存时返回旧分组并标记
  `stale=true` + `warning`；前端无可用数据时回退默认「类型」分组并显示错误与重试入口。
- **UI 偏好**：分组模式（`default` / `dingtalk`）保存在浏览器 localStorage；后端不感知。

## 失败模式

- DWS 未安装/未登录/命令失败：按上节降级；不影响默认分组展示与订阅功能。
- 某个分组 `list-conversations` 失败：整轮刷新失败（不返回部分脏映射），沿用旧缓存或 502；
  避免把已授权归组会话误判成「未分组」。
- 钉钉里新增/移出分组：最多等缓存 TTL 或用户点击刷新按钮（`?refresh=1`）。
- 同一会话属于多个分组：`conversation_category_ids` 保留全部命中，前端会在各分组下展示。

## 取舍

- **拉分组内会话而非逐订阅反查**：`category list-conversations` 调用数等于分组数（按账号
  查一次每组），比按订阅逐个 `list-by-conv` 少得多；21 个分组时并发 4 路约数秒。
- **不把分组写回 cc-stand 配置**：钉钉分组只是展示视角；避免配置变成第二份分组真相。
- **内置分组固定位置**：DWS 不返回内置分组（置顶/单聊/群聊）在自定义分组之间的插入位置，
  因此采用固定顺序；如钉钉客户端把内置分组拖到自定义分组中间，cc-stand 不跟随该位置。
- **不自动轮询刷新**：只在用户切到「钉钉分组」或点刷新时读取 DWS，避免后台周期性外部调用。
