import type { InboxItem } from "@/types/api"
import { demoEvent, markDemoSent } from "./data"
import type { DemoState } from "./types"

export const todoTitle = "提交 80 字展签简介"

export function installTodoPlugin(state: DemoState, standIds: string[]) {
  state.todoDemo = {
    plugin: {
      id: "todos", name: "待办", version: "1.0.0", author: "cc-stand 官方",
      summary: "让 Stand 替你建待办、跟进到期的事。",
      installed: true, enabled: true, status: "active", official: true, builtin: true,
      page: "/plugins/todos", stand_ids: standIds,
      permissions: [
        { id: "todo.read", label: "读取你的待办列表与详情", risk: "read" },
        { id: "todo.write", label: "创建待办并标记完成状态", risk: "external_write" },
      ],
      granted_permissions: ["todo.read", "todo.write"],
      triggers: [{
        id: "due_soon", name: "待办快到期时", requires_permission: "todo.read",
        when_schema: { lead_minutes: { type: "integer", default: 60, min: 5, max: 1440 } },
      }],
      actions: [{ id: "todo_create", name: "创建待办" }, { id: "todo_done", name: "完成待办" }],
    },
    tasks: [],
  }
}

export function installTodos(state: DemoState) {
  installTodoPlugin(state, ["xiaolan"])
  state.cc.push({
    id: "cc-todo-due", stand_id: "xiaolan", folder: "plugin-todos", state: "active",
    source: { kind: "plugin", ref: "todos:due_soon" }, when: { plugin_params: { lead_minutes: 10 } },
    prompt: "只告诉我还差哪件事、几点截止。",
  })
}

// 从行动方案生成本地回执，手动批准和跳到下一步共用同一条待办。
export function approveExhibitTodo(state: DemoState, item: InboxItem) {
  const action = item.action_plan!.actions[0]
  const attempt = item.action_attempts![0]
  if (attempt.resource_id) return
  markDemoSent(item)
  const at = new Date(Date.parse(item.updated_at) + 60_000).toISOString()
  item.sent_at = item.updated_at = attempt.sent_at = at
  attempt.resource_id = "todo-exhibit"
  delete attempt.remote_message_id
  state.todoDemo!.tasks.push({ id: attempt.resource_id, title: action.title!, due_at: action.due_at, done: false })
  item.execution_result = `已创建待办「${action.title}」。`
  item.decision = { action: "execute", reasoning: item.execution_result }
  item.events = [demoEvent("result", item.execution_result, { at })]
}
