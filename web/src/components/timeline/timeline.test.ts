import { describe, expect, it } from "vitest"
import type { DingMessage } from "@/types/api"
import { decideTimelineScroll, echoContentKey, isMine } from "./timeline"

describe("timeline message ownership", () => {
  it("uses the bridge is_self decision", () => {
    const selfMessage = {
      id: "self",
      open_message_id: "self",
      sender_open_id: "open-self",
      is_self: true,
      content: "mine",
    } as DingMessage
    expect(isMine(selfMessage)).toBe(true)
  })

  it("does not infer ownership from sender identifiers when bridge did not mark self", () => {
    const unmarked = {
      id: "unknown",
      open_message_id: "unknown",
      sender_open_id: "somebody-else",
      content: "unknown",
    } as DingMessage
    expect(isMine(unmarked)).toBe(false)
  })
})

describe("timeline scroll policy", () => {
  const entries = (ats: number[]) => ats.map((at) => ({ at }))

  it("pins to bottom on initial load", () => {
    const d = decideTimelineScroll({
      prevNewest: 0,
      entries: entries([100, 200]),
      isInitial: true,
      isAtBottom: false,
    })
    expect(d.scrollToBottom).toBe(true)
    expect(d.newArrivals).toBe(0)
    expect(d.newest).toBe(200)
  })

  it("does not interrupt a scrolled-up user when new entries arrive, counts them instead", () => {
    const d = decideTimelineScroll({
      prevNewest: 200,
      entries: entries([100, 200, 300, 301]),
      isInitial: false,
      isAtBottom: false,
    })
    expect(d.scrollToBottom).toBe(false)
    expect(d.newArrivals).toBe(2)
    expect(d.newest).toBe(301)
  })

  it("follows to bottom when the user is already at the bottom", () => {
    const d = decideTimelineScroll({
      prevNewest: 200,
      entries: entries([100, 200, 300]),
      isInitial: false,
      isAtBottom: true,
    })
    expect(d.scrollToBottom).toBe(true)
    expect(d.newArrivals).toBe(0)
  })

  it("keeps position on refreshes without newer entries (status-only updates)", () => {
    const d = decideTimelineScroll({
      prevNewest: 200,
      entries: entries([100, 200]),
      isInitial: false,
      isAtBottom: false,
    })
    expect(d.scrollToBottom).toBe(false)
    expect(d.newArrivals).toBe(0)
    expect(d.newest).toBe(200)
  })

  it("follows streaming content at the bottom even when the event timestamp is unchanged", () => {
    const d = decideTimelineScroll({
      prevNewest: 200,
      entries: entries([100, 200]),
      isInitial: false,
      isAtBottom: true,
    })
    expect(d.scrollToBottom).toBe(true)
    expect(d.newArrivals).toBe(0)
  })

  it("treats empty entries as newest=0 without scrolling", () => {
    const d = decideTimelineScroll({
      prevNewest: 200,
      entries: [],
      isInitial: false,
      isAtBottom: true,
    })
    expect(d.scrollToBottom).toBe(false)
    expect(d.newArrivals).toBe(0)
    expect(d.newest).toBe(0)
  })
})

describe("outbound echo content key", () => {
  it("treats DWS whitespace-normalized echo as the same message as the sent draft", () => {
    // 直发草稿用段间空行 \n\n；钉钉回显把它归一化成 markdown 硬换行 "  \n"。
    // 两者仅空白不同，去重指纹必须相等，否则时间线会把同一条消息渲染两遍。
    const draft = "申请权限。\n\n背景：补了筛选。\n\n麻烦了🙏"
    const echo = "申请权限。  \n背景：补了筛选。  \n麻烦了🙏"
    expect(echoContentKey(draft)).toBe(echoContentKey(echo))
  })

  it("still distinguishes messages that differ beyond whitespace", () => {
    expect(echoContentKey("申请权限。\n\n背景：补了筛选。")).not.toBe(
      echoContentKey("申请权限。\n\n背景：另一件事。"),
    )
  })

  it("normalizes leading/trailing and repeated inner whitespace", () => {
    expect(echoContentKey("  a \t\n b  ")).toBe("a b")
    expect(echoContentKey("")).toBe("")
    expect(echoContentKey(undefined)).toBe("")
    expect(echoContentKey(null)).toBe("")
  })
})
