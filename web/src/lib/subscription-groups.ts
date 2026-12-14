import type { Subscription, SubscriptionCategoriesResponse } from "@/types/api"

export interface DingtalkSubscriptionGroup {
  key: string
  label: string
  kind: "category" | "ungrouped" | "paused"
  items: Subscription[]
}

/**
 * 按钉钉会话分组（自定义分组）把当前可见订阅聚合为侧边栏分组。
 * - 分组身份用后端返回的 group.id（账号 + categoryId），标题可重名。
 * - 已暂停订阅仍独立放在「已暂停」，不参与钉钉分组。
 * - 未命中任何分组的订阅落入「未分组」。
 */
export function buildDingtalkSubscriptionGroups(
  subscriptions: Subscription[],
  categories: SubscriptionCategoriesResponse | undefined,
  lastActiveMs: (sub: Subscription) => number,
): DingtalkSubscriptionGroup[] {
  const groupIdsBySub = new Map<string, string[]>()
  for (const group of categories?.groups ?? []) {
    for (const subId of group.subscription_ids) {
      const list = groupIdsBySub.get(subId) ?? []
      if (!list.includes(group.id)) list.push(group.id)
      groupIdsBySub.set(subId, list)
    }
  }
  const itemsByGroup = new Map<string, Subscription[]>()
  const ungrouped: Subscription[] = []
  const paused: Subscription[] = []
  for (const sub of subscriptions) {
    if (sub.enabled === false) {
      paused.push(sub)
      continue
    }
    const groupIds = groupIdsBySub.get(sub.id) ?? []
    if (groupIds.length === 0) {
      ungrouped.push(sub)
      continue
    }
    for (const groupId of groupIds) {
      const items = itemsByGroup.get(groupId) ?? []
      items.push(sub)
      itemsByGroup.set(groupId, items)
    }
  }
  const sorted = (items: Subscription[]) =>
    [...items].sort((a, b) => lastActiveMs(b) - lastActiveMs(a))
  const result: DingtalkSubscriptionGroup[] = []
  for (const group of categories?.groups ?? []) {
    const items = itemsByGroup.get(group.id)
    if (!items || items.length === 0) continue
    result.push({
      key: `dingtalk:${group.id}`,
      label: group.title.trim() || "未命名分组",
      kind: "category",
      items: sorted(items),
    })
  }
  if (ungrouped.length > 0) {
    result.push({
      key: "__dingtalk_ungrouped__",
      label: "未分组",
      kind: "ungrouped",
      items: sorted(ungrouped),
    })
  }
  if (paused.length > 0) {
    result.push({
      key: "__dingtalk_paused__",
      label: "已暂停",
      kind: "paused",
      items: sorted(paused),
    })
  }
  return result
}
