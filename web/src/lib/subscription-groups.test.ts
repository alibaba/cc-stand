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
    { id: "corp-primary:11", title: "运维", organization: "阿里巴巴", profile: "", subscription_ids: ["sub-a"] },
    { id: "corp-primary:22", title: "运维", organization: "阿里巴巴", profile: "", subscription_ids: ["sub-a", "sub-paused"] },
    { id: "corp-primary:33", title: "团队", organization: "阿里巴巴", profile: "", subscription_ids: ["sub-b"] },
    { id: "corp-primary:44", title: "空分组", organization: "阿里巴巴", profile: "", subscription_ids: [] },
  ],
  ungrouped_subscription_ids: ["sub-c"],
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
  it("groups by categoryId, keeps duplicate titles distinct, and separates ungrouped and paused", () => {
    const subs = [sub("sub-a"), sub("sub-b"), sub("sub-c"), sub("sub-paused", { enabled: false })]
    const groups = buildDingtalkSubscriptionGroups(subs, categories, lastActive)

    expect(groups.map((group) => [group.key, group.label, group.items.map((item) => item.id)])).toEqual([
      ["dingtalk:corp-primary:11", "运维", ["sub-a"]],
      ["dingtalk:corp-primary:22", "运维", ["sub-a"]],
      ["dingtalk:corp-primary:33", "团队", ["sub-b"]],
      ["__dingtalk_ungrouped__", "未分组", ["sub-c"]],
      ["__dingtalk_paused__", "已暂停", ["sub-paused"]],
    ])
    expect(groups.map((group) => group.kind)).toEqual(["category", "category", "category", "ungrouped", "paused"])
  })

  it("returns only ungrouped when category data is unavailable", () => {
    const groups = buildDingtalkSubscriptionGroups([sub("sub-a")], undefined, lastActive)
    expect(groups).toEqual([
      { key: "__dingtalk_ungrouped__", label: "未分组", kind: "ungrouped", items: [sub("sub-a")] },
    ])
  })
})
