import { describe, expect, it } from "vitest"
import type { AgentEvent } from "@/types/api"
import { mergeMissionCommandEvents, missionCommand } from "./mission-command"

const record = { id: "mission-a", goal: "协调发布准备", origin_subscription_id: "a", participants: ["a"] }
const command = `cc-stand mission start --stdin <<'JSON'\n${JSON.stringify({ goal: record.goal })}\nJSON`
const call: AgentEvent = { at: "2026-09-08T10:00:00Z", role: "proxy", session_id: "session-a", type: "tool_use", tool_name: "Bash", tool_call_id: "call-a", tool_input: command, done: false }
const result: AgentEvent = { ...call, type: "tool_result", tool_input: undefined, tool_result: JSON.stringify(record), tool_status: "completed" }

describe("Mission command presentation", () => {
  it.each([
    command,
    command.replace("cc-stand", '"/demo path/cc-stand"'),
    `cat <<'JSON' | /demo/cc-stand mission start --stdin\n${JSON.stringify({ goal: record.goal })}\nJSON`,
    `/bin/zsh -lc ${JSON.stringify(command).replaceAll("\\n", "\n")}`,
    command.replace("cc-stand", '"$CC_STAND_BIN"'),
    command.replace("cc-stand", '"/demo tools/cc-stand" --context-file "/demo sub/context.json"'),
  ])("recognizes a single invocation and keeps the original command", (input) => {
    expect(missionCommand({ ...call, tool_input: input })).toMatchObject({ operation: "start", title: record.goal, command: input, outcome: "尚无返回结果" })
  })

  it.each([
    'echo "cc-stand mission start"',
    'rg "cc-stand mission start" README.md',
    "cc-stand mission start --stdin && cc-stand mission archive mission-a",
    "cc-stand mission start --stdin\ncc-stand mission archive mission-a",
    "cc-standish mission start",
  ])("keeps non-invocations and compound commands generic", (input) => {
    expect(missionCommand({ ...call, tool_input: input })).toBeUndefined()
  })

  it("uses the returned snapshot without inferring business completion", () => {
    expect(missionCommand({ ...result, tool_input: JSON.stringify({ command }) })).toMatchObject({ label: "创建事项", title: record.goal, recordId: record.id, outcome: "记录已保存" })
    expect(missionCommand({ ...result, raw_tool_input: { cmd: command }, error: "permission denied" })?.outcome).toBe("命令失败")
    expect(missionCommand({ ...result, tool_input: command, tool_result: '{"id":"mission-a",…' })).toMatchObject({ outcome: "命令已返回", recordId: undefined })
  })

  it("keeps record selection available for show, update and archive", () => {
    for (const operation of ["show", "update", "archive"]) {
      expect(missionCommand({ ...call, tool_input: `cc-stand mission ${operation} mission-a` })).toMatchObject({ operation, recordId: "mission-a", outcome: "尚无返回结果" })
    }
  })

  it("说得出跟进用的命令做了什么，只记成提议的不说已归档", () => {
    const run = (input: string, output: object) => missionCommand({ ...result, tool_input: `cc-stand mission ${input}`, tool_result: JSON.stringify(output) })
    expect(run("note mission-a --stdin", { mission_id: "mission-a", seq: 3, status: "recorded" })).toMatchObject({ label: "记一条跟进", recordId: "mission-a", outcome: "记录已保存" })
    expect(run("expect mission-a --who requester --stdin", { seq: 4, status: "waiting" })).toMatchObject({ label: "记下在等什么", outcome: "记录已保存" })
    expect(run("expect mission-a --drop 4", { seq: 4, status: "dropped" })).toMatchObject({ label: "不再等", outcome: "命令已返回" })
    expect(run("archive mission-a --reason done", { seq: 5, status: "accepted", reason: "end_proposed" })).toMatchObject({ label: "提议结束事项", outcome: "等你定" })
    expect(run("reopen mission-a", { ...record })).toMatchObject({ label: "重新打开事项", recordId: "mission-a" })
  })

  it("recognizes an ACP command title with a subscription context file", () => {
    const invocation = '/demo/cc-stand --context-file /demo/sub/context.json mission show mission-a'
    expect(missionCommand({ ...call, tool_name: invocation, tool_input: undefined })).toMatchObject({ label: "查看事项", recordId: "mission-a", command: invocation })
    expect(missionCommand({ ...result, tool_name: command, raw_tool_input: { command }, tool_input: undefined })).toMatchObject({ label: "创建事项", recordId: "mission-a", outcome: "记录已保存" })
  })
})

describe("Mission command and result pairing", () => {
  it("pairs by call identity even when replies arrive out of order, without modifying stored events", () => {
    const other = { ...call, tool_call_id: "call-b", tool_input: "cc-stand mission show mission-b" }
    const events = [call, other, result, { ...result, tool_call_id: "call-b", tool_result: JSON.stringify({ ...record, id: "mission-b", goal: "核对资源" }) }]
    const paired = mergeMissionCommandEvents(events)
    expect(paired).toHaveLength(2)
    expect(paired.map((event) => missionCommand(event)?.recordId)).toEqual(["mission-a", "mission-b"])
    expect(events[0]).toBe(call)
    expect(call.tool_result).toBeUndefined()
  })

  it.each([
    { tool_call_id: undefined },
    { tool_call_id: "other" },
    { session_id: "another-session" },
    { exec_id: "another-execution" },
    { tool_name: "Read" },
  ])("does not pair an ambiguous or unrelated result %j", (fields) => {
    expect(mergeMissionCommandEvents([call, { ...result, ...fields }])).toHaveLength(2)
  })

  it("does not cross a turn boundary or merge duplicate call IDs", () => {
    expect(mergeMissionCommandEvents([call, { ...call, type: "result", done: true }, result])).toHaveLength(3)
    expect(mergeMissionCommandEvents([call, call, result])).toHaveLength(3)
  })
})
