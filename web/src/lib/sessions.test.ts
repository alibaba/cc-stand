import { describe, expect, it } from "vitest"
import type { ExecutionSessionInfo, InboxItem } from "@/types/api"
import { buildConversationSessions, buildExecutionSessions, groupEventsIntoBlocks } from "./sessions"

describe("runtime sessions", () => {
  it("shows only explicit ACP harness controls without model output or failure counts", () => {
    const item = {
      id: "acp-round", revision: 1, subscription_id: "sub", subscription: "测试订阅", status: "processing",
      created_at: "2026-09-09T10:00:00Z", updated_at: "2026-09-09T10:00:01Z", message: { id: "m", content: "task" },
      source: { type: "user", target: "synthetic" }, mode: "translate_with_source", send_policy: "approval",
      events: [
        { at: "2026-09-09T10:00:01Z", role: "proxy", type: "control", control: "acp_initialize_retry", content: "Qoder 初始化遇到内部错误，正在重试（2/2）", done: false },
        { at: "2026-09-09T10:00:02Z", role: "proxy", type: "control", control: "unknown_control", content: "hidden", done: false },
        { at: "2026-09-09T10:00:03Z", role: "proxy", type: "control", control: "acp_retry_finished", content: "Qoder 初始化重试成功（2/2）", done: true },
      ],
    } as InboxItem
    const [session] = buildConversationSessions([item])
    expect(session.hasError).toBe(false)
    const blocks = groupEventsIntoBlocks(session.events).filter((b) => b.kind !== "narrative")
    expect(blocks).toHaveLength(2)
    expect(blocks.every((b) => b.kind === "harness" && b.done)).toBe(true)
    expect(JSON.stringify(blocks)).not.toContain("hidden")
    const pending = groupEventsIntoBlocks(buildConversationSessions([{ ...item, events: item.events!.slice(0, 1) }])[0].events)
    expect(pending.find((b) => b.kind === "harness")).toMatchObject({ done: false })
    const failed = groupEventsIntoBlocks(buildConversationSessions([{ ...item, status: "failed", error: "初始化失败（已尝试 2/2 次）：请求被拒绝", events: item.events!.slice(0, 1) }])[0].events)
    expect(failed.find((b) => b.kind === "harness")).toMatchObject({ done: true })
  })
  it("excludes superseded controls from failure display and counts", () => {
    const item: InboxItem = {
      id: "round-control",
      revision: 2,
      subscription_id: "sub-1",
      subscription: "测试订阅",
      status: "draft",
      created_at: "2026-08-05T10:00:00+08:00",
      updated_at: "2026-08-05T10:00:01+08:00",
      message: { id: "m-1", open_message_id: "open-m-1", content: "最新要求" },
      source: { type: "user" as const, target: "u-1" },
      mode: "translate_with_source",
      send_policy: "approval",
      events: [{
        at: "2026-08-05T10:00:00.500+08:00",
        role: "proxy",
        type: "tool_result",
        tool_name: "Bash",
        tool_status: "superseded",
        control: "turn_superseded",
        done: false,
      }],
    }

    const sessions = buildConversationSessions([item])

    expect(sessions).toHaveLength(1)
    expect(sessions[0].hasError).toBe(false)
    expect(sessions[0].events.filter((event) => event.kind === "agent")).toHaveLength(0)
  })
})

describe("execution runtime attribution", () => {
  it("preserves discovered External session metadata and continuation gates", () => {
    const sessions: ExecutionSessionInfo[] = [{
      key: "external:qoder:/repo:qoder-1",
      id: "qoder-1",
      kind: "external",
      work_dir: "/repo",
      agent_work_dir: "/repo",
      session_id: "",
      agent_session_id: "qoder-1",
      name: "登录竞态",
      agent_type: "qoder",
      status: "unknown",
      status_source: "provider",
      can_continue: true,
      provider_source: "acp",
      current_task: "检查恢复路径",
      subscriptions: ["sub-a", "sub-b"],
    }]

    const runtime = buildExecutionSessions([], sessions)

    expect(runtime).toHaveLength(1)
    expect(runtime[0]).toMatchObject({
      kind: "external",
      status: "unknown",
      statusSource: "provider",
      canContinue: true,
      providerSource: "acp",
      currentTask: "检查恢复路径",
      subscriptions: ["sub-a", "sub-b"],
    })
  })

  it("uses bridge execution_session_id instead of subscription-first matching", () => {
    const base = {
      revision: 1,
      subscription_id: "sub-1",
      subscription: "测试订阅",
      status: "processing" as const,
      created_at: "2026-08-05T10:00:00+08:00",
      updated_at: "2026-08-05T10:00:01+08:00",
      message: { id: "m-1", open_message_id: "open-m-1", content: "执行" },
      source: { type: "user" as const, target: "u-1" },
      mode: "translate_with_source" as const,
      send_policy: "approval" as const,
    }
    const item: InboxItem = {
      ...base,
      id: "round-exec",
      events: [
        {
          at: "2026-08-05T10:00:00.500+08:00",
          role: "execution",
          type: "text",
          content: "A event",
          execution_session_id: "session-a",
          exec_id: "exec-a",
          done: false,
        },
        {
          at: "2026-08-05T10:00:00.600+08:00",
          role: "execution",
          type: "text",
          content: "B event",
          execution_session_id: "session-b",
          exec_id: "exec-b",
          done: false,
        },
      ],
    }
    const sessions: ExecutionSessionInfo[] = [
      {
        key: "execution:a",
        work_dir: "/repo/a",
        session_id: "session-a",
        status: "running",
        subscriptions: ["sub-1"],
      },
      {
        key: "execution:b",
        work_dir: "/repo/b",
        session_id: "session-b",
        status: "running",
        subscriptions: ["sub-1"],
      },
    ]

    const runtime = buildExecutionSessions([item], sessions)
    expect(runtime.find((session) => session.sessionId === "session-a")?.events.map((event) => event.content)).toEqual(["A event"])
    expect(runtime.find((session) => session.sessionId === "session-b")?.events.map((event) => event.content)).toEqual(["B event"])
  })
})
