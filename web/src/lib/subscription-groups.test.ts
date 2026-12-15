import { describe, expect, it } from "vitest"
import type { Subscription, SubscriptionCategoriesResponse } from "@/types/api"
import { buildDingtalkSubscriptionGroups } from "@/lib/subscription-groups"

function sub(id: string, overrides: Partial<Subscription> = {}): Subscription {
  return {
    id,
    name: id,
    platform: "dingtalkdws",
    source: { type: "group", target: `cid-${id}` },
    mode: "transparent",
    send_policy: "approval",
    rules: "",
    execution_rules: "",
    reply_rules: "",
    ...overrides,
  }
}

const categories: SubscriptionCategoriesResponse = {
  groups: [
    { id: "corp-primary:__pinned__", title: "置顶", kind: "pinned", profile: "", subscription_ids: ["sub-pin"] },
    { id: "corp-primary:11", title: "运维", kind: "custom", organization: "阿里巴巴", profile: "", subscription_ids: ["sub-a"] },
    { id: "corp-primary:22", title: "运维", kind: "custom", organization: "阿里巴巴", profile: "", subscription_ids: ["sub-a", "sub-paused"] },
    { id: "corp-primary:33", title: "团队", kind: "custom", organization: "阿里巴巴", profile: "", subscription_ids: ["sub-b"] },
    { id: "corp-primary:44", title: "空分组", kind: "custom", organization: "阿里巴巴", profile: "", subscription_ids: [] },
    { id: "corp-primary:__direct__", title: "单聊", kind: "direct", profile: "", subscription_ids: ["sub-direct"] },
    { id: "corp-primary:__group__", title: "群聊", kind: "group", profile: "", subscription_ids: ["sub-group"] },
  ],
  ungrouped_subscription_ids: ["sub-other"],
  synced_at: "2026-12-15T00:00:00Z",
}

const lastActive = (s: Subscription): number => {
  switch (s.id) {
    case "sub-a":
      return 100
    case "sub-b":
      return 300
    default:
      return 0
  }
}

describe("buildDingtalkSubscriptionGroups", () => {
  it("keeps built-ins and empty custom groups in backend order, separating ungrouped and paused", () => {
    const subs = [
      sub("sub-pin"),
      sub("sub-a"),
      sub("sub-b"),
      sub("sub-direct"),
      sub("sub-group"),
      sub("sub-other"),
      sub("sub-paused", { enabled: false }),
    ]
    const groups = buildDingtalkSubscriptionGroups(subs, categories, lastActive)

    expect(groups.map((group) => [group.key, group.label, group.kind, group.items.map((item) => item.id)])).toEqual([
      ["dingtalk:corp-primary:__pinned__", "置顶", "pinned", ["sub-pin"]],
      ["dingtalk:corp-primary:11", "运维", "custom", ["sub-a"]],
      ["dingtalk:corp-primary:22", "运维", "custom", ["sub-a"]],
      ["dingtalk:corp-primary:33", "团队", "custom", ["sub-b"]],
      ["dingtalk:corp-primary:44", "空分组", "custom", []],
      ["dingtalk:corp-primary:__direct__", "单聊", "direct", ["sub-direct"]],
      ["dingtalk:corp-primary:__group__", "群聊", "group", ["sub-group"]],
      ["__dingtalk_ungrouped__", "未分组", "ungrouped", ["sub-other"]],
      ["__dingtalk_paused__", "已暂停", "paused", ["sub-paused"]],
    ])
  })

  it("returns only ungrouped when category data is unavailable", () => {
    const groups = buildDingtalkSubscriptionGroups([sub("sub-a")], undefined, lastActive)
    expect(groups).toEqual([
      { key: "__dingtalk_ungrouped__", label: "未分组", kind: "ungrouped", items: [sub("sub-a")] },
    ])
  })
})
