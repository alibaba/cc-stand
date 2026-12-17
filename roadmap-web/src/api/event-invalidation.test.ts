import { QueryClient, QueryObserver } from "@tanstack/react-query"
import { afterEach, describe, expect, it, vi } from "vitest"
import { createEventInvalidator } from "./event-invalidation"

describe("stream snapshot scheduling", () => {
  afterEach(() => vi.useRealTimers())

  it("bounds fast reads during continuous output and flushes a terminal event immediately", async () => {
    vi.useFakeTimers()
    const client = new QueryClient()
    const key = ["inbox", "synthetic"]
    let revision = 0
    const read = vi.fn(async () => ({ revision }))
    client.setQueryData(key, { revision: 0 })
    const unsubscribe = new QueryObserver(client, { queryKey: key, queryFn: read, staleTime: Infinity }).subscribe(() => {})
    const invalidator = createEventInvalidator(client)
    try {
      for (let i = 0; i < 250; i++) {
        revision++
        invalidator.invalidate({ queryKey: ["inbox"] }, true)
        await vi.advanceTimersByTimeAsync(10)
      }
      expect(read).toHaveBeenCalledTimes(3)
      expect(client.getQueryData(key)).toEqual({ revision: 200 })
      revision = 251
      invalidator.invalidate({ queryKey: ["inbox"] })
      await vi.advanceTimersByTimeAsync(0)
      expect(read).toHaveBeenCalledTimes(4)
      expect(client.getQueryData(key)).toEqual({ revision: 251 })
      await vi.advanceTimersByTimeAsync(1_000)
      expect(read).toHaveBeenCalledTimes(4)
    } finally {
      invalidator.stop()
      unsubscribe()
      client.clear()
    }
  })

  it("keeps the last streaming update without further events and cancels scheduled work on stop", async () => {
    vi.useFakeTimers()
    const client = new QueryClient()
    const key = ["inbox"]
    let revision = 1
    const read = vi.fn(async () => revision)
    client.setQueryData(key, 0)
    const unsubscribe = new QueryObserver(client, { queryKey: key, queryFn: read, staleTime: Infinity }).subscribe(() => {})
    const invalidator = createEventInvalidator(client)
    try {
      invalidator.invalidate({ queryKey: key }, true)
      await vi.advanceTimersByTimeAsync(10)
      revision = 2
      invalidator.invalidate({ queryKey: key }, true)
      await vi.advanceTimersByTimeAsync(989)
      expect(read).toHaveBeenCalledTimes(1)
      await vi.advanceTimersByTimeAsync(1)
      expect(client.getQueryData(key)).toBe(2)
      revision = 3
      invalidator.invalidate({ queryKey: key }, true)
      invalidator.stop()
      await vi.advanceTimersByTimeAsync(2_000)
      expect(read).toHaveBeenCalledTimes(2)
    } finally {
      invalidator.stop()
      unsubscribe()
      client.clear()
    }
  })
})
