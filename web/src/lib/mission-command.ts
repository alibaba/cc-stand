import type { AgentEvent } from "@/types/api"
import { ccStandArguments } from "./cc-stand-command"

const labels = { start: "创建事项", update: "更新事项", archive: "归档事项", reopen: "重新打开事项", note: "记一条跟进", expect: "记下在等什么", show: "查看事项", list: "查询事项" }
type Operation = keyof typeof labels

export interface MissionCommand {
  operation: Operation
  label: string
  command: string
  title: string
  recordId?: string
  outcome: string
}

function objectJSON(raw?: string): Record<string, unknown> | undefined {
  try {
    const value = JSON.parse(raw || "")
    return value && typeof value === "object" && !Array.isArray(value) ? value : undefined
  } catch { return undefined }
}

/** Presentation only: recognize a single CLI invocation, otherwise keep the ordinary shell row. */
export function missionCommand(event: AgentEvent): MissionCommand | undefined {
  const name = event.tool_name || ""
  const input = event.raw_tool_input ?? objectJSON(event.tool_input)
  const structuredCommand = [input?.command, input?.cmd].find((v): v is string => typeof v === "string" && !!v.trim())
  if (!["bash", "shell", "execute", "run_command", "exec_command"].includes(name.toLowerCase()) && !structuredCommand && !ccStandArguments(name)) return
  const command = (structuredCommand || event.tool_input || name).trim()
  if (!command) return

  let script = command
  const shell = script.match(/^(?:\S*\/)?(?:ba|z)?sh\s+-[a-z]*c\s+([\s\S]+)$/)
  if (shell) {
    const quoted = shell[1]
    if (quoted[0] !== quoted.at(-1) || !["'", '"'].includes(quoted[0])) return
    script = quoted.slice(1, -1)
    if (quoted[0] === '"') script = script.replace(/\\([\\"$`])/g, "$1")
  }
  const lines = script.trim().split("\n")
  let head = lines[0].trim()
  const heredoc = head.match(/<<-?\s*(['"]?)([A-Za-z_]\w*)\1/)
  let request: Record<string, unknown> | undefined
  if (heredoc) {
    if (lines.at(-1)?.trim() !== heredoc[2]) return
    request = objectJSON(lines.slice(1, -1).join("\n"))
    head = head.replace(/^cat\s+<<-?\s*(['"]?)[A-Za-z_]\w*\1\s*\|\s*/, "").replace(/\s*<<-?\s*(['"]?)[A-Za-z_]\w*\1\s*$/, "")
  } else if (lines.length !== 1) return
  // Do not mistake examples printed by echo/rg, compound commands, or arbitrary variables for a call.
  if (/[;&|`]/.test(head) || head.includes("$(")) return
  const args = ccStandArguments(head)
  if (args?.[0] !== "mission" || !Object.hasOwn(labels, args[1])) return
  const operation = args[1] as Operation
  const requestedId = !["start", "list"].includes(operation) && /^[\w-]+$/.test(args[2] || "") ? args[2] : undefined
  const output = objectJSON(event.tool_result)
  const result = output?.record && typeof output.record === "object" ? output.record as Record<string, unknown> : output
  const record = result && typeof result.id === "string" && typeof result.goal === "string" && typeof result.origin_subscription_id === "string" && Array.isArray(result.participants) ? result : undefined
  // 开着长期跟进时，Agent 的归档只记成提议
  const proposed = output?.reason === "end_proposed"
  const failed = !!event.error || /^(failed|error|cancelled|canceled)$/i.test(event.tool_status || "")
  const returned = event.type === "tool_result"
  const saved = returned && !failed && (record && ["start", "update"].includes(operation) || output?.status === "recorded" || output?.status === "waiting")
  return {
    operation, command,
    label: proposed ? "提议结束事项" : operation === "expect" && args.includes("--drop") ? "不再等" : labels[operation],
    title: (typeof record?.goal === "string" && record.goal) || (typeof request?.goal === "string" && request.goal) || requestedId || `cc-stand mission ${operation}`,
    recordId: (typeof record?.id === "string" && record.id) || requestedId,
    outcome: failed ? "命令失败" : saved ? "记录已保存" : proposed ? "等你定" : returned ? "命令已返回" : "尚无返回结果",
  }
}

/** Combine only calls with an explicit matching identity. Store/Runtime events remain untouched. */
export function mergeMissionCommandEvents(events: AgentEvent[]): AgentEvent[] {
  const result: AgentEvent[] = []
  const pending = new Map<string, number | null>()
  const key = (ev: AgentEvent) => JSON.stringify([ev.role, ev.session_id, ev.execution_session_id, ev.exec_id, ev.tool_name, ev.tool_call_id])
  for (const event of events) {
    if (event.type === "result" || event.control) pending.clear()
    if (!event.control && event.tool_call_id) {
      const id = key(event)
      if (event.type === "tool_use") {
        pending.set(id, pending.has(id) ? null : result.length)
      } else if (event.type === "tool_result") {
        const index = pending.get(id)
        pending.delete(id)
        if (index != null && missionCommand(result[index])) {
          result[index] = { ...result[index], type: "tool_result", tool_result: event.tool_result, tool_status: event.tool_status, error: event.error, content: event.content }
          continue
        }
      }
    }
    result.push(event)
  }
  return result
}
