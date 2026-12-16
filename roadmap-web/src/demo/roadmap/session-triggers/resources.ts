import { useNavigate } from "@tanstack/react-router"
import { useAppStore } from "@/stores/app-store"

// 资源 URI：cc-stand 里每样东西都有一个地址，Agent 在回复里直接写 [文字](cc-stand://…)，点了就跳过去。
// 跳转只换页面，浮标挂在根布局上，位置、开着与否、当前 Stand 都不变。
//
//   cc-stand://activity                                   全局动态
//   cc-stand://conversations/<对话>                        对话
//   cc-stand://conversations/<对话>/rounds/<轮次>          对话里的一轮处理（回复草稿），打开时定位到它
//   cc-stand://conversations/<对话>/cc[/<CC>]              对话的 cc-stand 面板，可指定一条 CC
//   cc-stand://conversations/<对话>/activity              对话的动态面板
//   cc-stand://stands                                     Stand 列表
//   cc-stand://stands/<Stand>[/activity|/knowledge|/settings]
//   cc-stand://stands/<Stand>/knowledge/<文件路径>         Stand 的某个知识文件，如 SOUL.md、memory/对话记忆.md
//   cc-stand://stands/<Stand>/chat                        与这个 Stand 的对话页
//   cc-stand://knowledge[/<文档>]                          知识库
//   cc-stand://plugins                                    插件页
//   cc-stand://todos、cc-stand://calendar                 插件页面

export const resourceScheme = "cc-stand://"

type Target =
  | { to: "/" | "/stands" | "/knowledge" | "/plugins" | "/todos/list" | "/calendar/month" }
  | { to: "/subscriptions/$subscriptionId"; params: { subscriptionId: string }; search?: { side?: "cc" | "activity"; rule?: string }; focusInboxId?: string }
  | { to: "/stands/$standId" | "/stands/$standId/activity" | "/stands/$standId/settings"; params: { standId: string } }
  | { to: "/stands/$standId/knowledge"; params: { standId: string }; search?: { file?: string } }
  | { to: "/stand-chats/$standId"; params: { standId: string } }
  | { to: "/knowledge/$documentId"; params: { documentId: string } }

export function isResourceUri(href: string | undefined): href is string {
  return Boolean(href?.startsWith(resourceScheme))
}

/** 把 URI 解析成页面；认不出时返回 undefined */
export function resolveResource(uri: string): Target | undefined {
  if (!isResourceUri(uri)) return undefined
  const [kind, id, sub, ...rest] = uri.slice(resourceScheme.length).split(/[?#]/)[0].split("/").filter(Boolean).map(decodeURIComponent)
  switch (kind) {
    case "activity": return { to: "/" }
    case "plugins": return { to: "/plugins" }
    case "todos": return { to: "/todos/list" }
    case "calendar": return { to: "/calendar/month" }
    case "knowledge": return id ? { to: "/knowledge/$documentId", params: { documentId: id } } : { to: "/knowledge" }
    case "conversations": {
      if (!id) return undefined
      const params = { subscriptionId: id }
      if (sub === "rounds" && rest[0]) return { to: "/subscriptions/$subscriptionId", params, focusInboxId: rest[0] }
      if (sub === "cc") return { to: "/subscriptions/$subscriptionId", params, search: { side: "cc", ...(rest[0] ? { rule: rest[0] } : {}) } }
      if (sub === "activity") return { to: "/subscriptions/$subscriptionId", params, search: { side: "activity" } }
      return { to: "/subscriptions/$subscriptionId", params }
    }
    case "stands": {
      if (!id) return { to: "/stands" }
      const params = { standId: id }
      if (sub === "chat") return { to: "/stand-chats/$standId", params }
      if (sub === "activity") return { to: "/stands/$standId/activity", params }
      if (sub === "settings") return { to: "/stands/$standId/settings", params }
      if (sub === "knowledge") return { to: "/stands/$standId/knowledge", params, ...(rest.length ? { search: { file: rest.join("/") } } : {}) }
      return { to: "/stands/$standId", params }
    }
  }
  return undefined
}

/** 一轮处理的地址：Agent 提到某份回复草稿时用 */
export function roundUri(subscriptionId: string, inboxId: string) {
  return `${resourceScheme}conversations/${encodeURIComponent(subscriptionId)}/rounds/${encodeURIComponent(inboxId)}`
}

/** 从 URI 里取出它指的那一轮处理；不是一轮处理时返回 undefined */
export function roundOf(uri: string) {
  const target = resolveResource(uri)
  return target && "focusInboxId" in target && target.focusInboxId ? { subscriptionId: target.params.subscriptionId, inboxId: target.focusInboxId } : undefined
}

/** 打开一个资源 URI */
export function useOpenResource() {
  const navigate = useNavigate()
  const focusRound = useAppStore((state) => state.setFocusedInboxId)
  return (uri: string) => {
    const target = resolveResource(uri)
    if (!target) return false
    if ("focusInboxId" in target && target.focusInboxId) focusRound(target.focusInboxId)
    const { focusInboxId: _focus, ...route } = target as Target & { focusInboxId?: string }
    void navigate(route as Parameters<typeof navigate>[0])
    return true
  }
}
