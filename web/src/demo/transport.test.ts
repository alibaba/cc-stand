import { afterEach, expect, it, vi } from "vitest"
import { emitDemoSnapshot, fetchResponse, openEventStream } from "./transport"

afterEach(() => vi.unstubAllGlobals())

it("keeps uncovered requests and event subscriptions local", async () => {
  const fetch = vi.fn()
  const EventSource = vi.fn()
  vi.stubGlobal("fetch", fetch)
  vi.stubGlobal("EventSource", EventSource)

  const stream = openEventStream("/api/events")
  const changed = vi.fn()
  stream.addEventListener("subscriptions_changed", changed)
  try {
    expect((await fetchResponse("/api/status")).ok).toBe(true)
    expect((await fetchResponse("/api/unknown", { method: "POST" })).status).toBe(404)
    emitDemoSnapshot()
    expect(changed).toHaveBeenCalledOnce()
    expect(fetch).not.toHaveBeenCalled()
    expect(EventSource).not.toHaveBeenCalled()
  } finally {
    stream.close()
  }
})
