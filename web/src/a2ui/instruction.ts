import type { InboxItem } from "@/types/api"

// 轮次带的身份决定署名。普通对话里粘贴的 A2UI 消息仍是一段原文。
export function uiInstruction(item: InboxItem, content: string) {
  if (!item.ui_instance_id) return
  const prefix = `A2UI · ${item.ui_actor || "owner"} · `
  if (!content.startsWith(prefix)) return
  const sender = item.ui_actor ? "界面" : "你"
  try {
    const { message } = JSON.parse(content.slice(prefix.length))
    if (message.action) {
      const action = message.action
      const fields = Object.entries(action.context ?? {}).map(([key, value]) =>
        key + " " + (typeof value === "object" ? JSON.stringify(value) : String(value)))
      return { sender, content: [action.name, ...fields].join(" · ") }
    }
    if (message.callAgentFunction) {
      return { sender, content: "请求 " + message.callAgentFunction.callFunction["@call"] }
    }
    if (message.rendererFunctionResponse) {
      return { sender, content: message.rendererFunctionResponse.error ? "界面函数执行失败" : "界面已返回结果" }
    }
  } catch {
    // 只保留来源，避免把协议和表单原文当成对话内容。
  }
  return { sender, content: "界面操作" }
}
