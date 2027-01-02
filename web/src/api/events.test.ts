import { QueryClient, QueryObserver } from "@tanstack/react-query"
import { waitFor } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { startEventStream, stopEventStream } from "./events"
import { standKeys } from "./stands"

class FakeEventSource {
  static latest: FakeEventSource | undefined

  onopen: (() => void) | null = null
  onerror: (() => void) | null = null

  constructor(readonly url: string) {
    FakeEventSource.latest = this
  }

  private listeners = new Map<string, ((event: MessageEvent) => void)[]>()

  addEventListener(name: string, listener: (event: MessageEvent) => void) {
    this.listeners.set(name, [...this.listeners.get(name) ?? [], listener])
  }

  emit(name: string, payload: unknown = {}) {
    const event = new MessageEvent(name, { data: JSON.stringify(payload) })
    for (const listener of this.listeners.get(name) ?? []) listener(event)
  }
  close() {}
}

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (error: Error) => void
  const promise = new Promise<T>((done, fail) => { resolve = done; reject = fail })
  return { promise, resolve, reject }
}

describe("startEventStream", () => {
  beforeEach(() => {
    FakeEventSource.latest = undefined
    vi.stubGlobal("EventSource", FakeEventSource)
  })

  afterEach(() => {
    stopEventStream()
    vi.unstubAllGlobals()
  })

  it("定时轮次开始时刷新 CC 列表中的下次时间，普通消息只更新当前对话", () => {
    const client = new QueryClient()
    const key = standKeys.ccList({})
    client.setQueryData(key, { cc: [] })
    startEventStream(client)
    FakeEventSource.latest!.emit("inbox_created", { subscription_id: "sub" })
    expect(client.getQueryState(key)?.isInvalidated).toBe(false)
    FakeEventSource.latest!.emit("inbox_created", { subscription_id: "sub", timer_due_at: "2030-06-21T18:00:00Z" })
    expect(client.getQueryState(key)?.isInvalidated).toBe(true)
  })

  it.each(["message_received", "inbox_updated"])("%s skips only unrelated timelines", async (name) => {
    const client = new QueryClient()
    const watch = (key: string[], timelineSubscription?: string) => {
      const read = vi.fn(async () => 1)
      const observer = new QueryObserver(client, {
        queryKey: key, queryFn: read, initialData: 0, staleTime: Infinity,
        meta: timelineSubscription ? { timelineSubscription } : undefined,
      })
      const stop = observer.subscribe(() => {})
      return { read, stop }
    }
    const matching = watch(["inbox", "a"], "a")
    const other = watch(["inbox", "b"], "b")
    const activity = watch(["inbox"])
    const detail = watch(["inbox", "detail", "round"])
    const chat = watch(["inbox", "stand-chat", "stand"])
    const all = [matching, other, activity, detail, chat]
    try {
      startEventStream(client)
      FakeEventSource.latest!.emit(name, { subscription_id: "a", id: "round" })
      await waitFor(() => expect(client.isFetching()).toBe(0))
      for (const query of [matching, activity, detail, chat]) expect(query.read).toHaveBeenCalledTimes(1)
      expect(other.read).not.toHaveBeenCalled()
      FakeEventSource.latest!.emit(name, {})
      await waitFor(() => expect(other.read).toHaveBeenCalledTimes(1))
    } finally {
      for (const query of all) query.stop()
      client.clear()
    }
  })

  it("invalidates queries after reconnect, not on the initial connection", () => {
    const queryClient = new QueryClient()
    queryClient.setQueryData(["snapshot"], { revision: 1 })
    const invalidate = vi.spyOn(queryClient, "invalidateQueries").mockResolvedValue()

    startEventStream(queryClient)
    const eventSource = FakeEventSource.latest
    expect(eventSource?.url).toBe("/api/events")

    eventSource?.onopen?.()
    expect(invalidate).not.toHaveBeenCalled()

    eventSource?.onopen?.()
    expect(invalidate).toHaveBeenCalledTimes(1)
  })

  it("keeps the initial snapshot and refreshes active data after reconnect", async () => {
    const queryClient = new QueryClient()
    const queryKey = ["snapshot"] as const
    const queryFn = vi.fn()
      .mockResolvedValueOnce({ revision: 1 })
      .mockResolvedValueOnce({ revision: 2 })
    const observer = new QueryObserver(queryClient, {
      queryKey,
      queryFn,
      staleTime: Infinity,
    })
    const unsubscribe = observer.subscribe(() => {})

    await waitFor(() => expect(queryFn).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(queryClient.getQueryData(queryKey)).toEqual({ revision: 1 }))

    startEventStream(queryClient)
    FakeEventSource.latest?.onopen?.()
    expect(queryFn).toHaveBeenCalledTimes(1)
    expect(queryClient.getQueryData(queryKey)).toEqual({ revision: 1 })

    FakeEventSource.latest?.onopen?.()
    await waitFor(() => expect(queryFn).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(queryClient.getQueryData(queryKey)).toEqual({ revision: 2 }))

    unsubscribe()
  })

  it("renders progress during an SSE burst and fetches the final snapshot without restarting in-flight reads", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const key = ["inbox", "subscription-a"] as const
    const requests: ReturnType<typeof deferred<{ revision: number }>>[] = []
    client.setQueryData(key, { revision: 0 })
    const queryFn = vi.fn(() => {
      const request = deferred<{ revision: number }>()
      requests.push(request)
      return request.promise
    })
    const observer = new QueryObserver(client, { queryKey: key, queryFn, staleTime: Infinity })
    const unsubscribe = observer.subscribe(() => {})
    try {
      startEventStream(client)
      FakeEventSource.latest!.emit("agent_event", { type: "thinking" })
      await waitFor(() => expect(requests.length).toBe(1))
      for (let i = 0; i < 20; i++) {
        FakeEventSource.latest!.emit("agent_event", { type: "text" })
      }
      requests[0].resolve({ revision: 1 })
      await waitFor(() => expect(client.getQueryData(key)).toEqual({ revision: 1 }))
      await waitFor(() => expect(requests.length).toBe(2), { timeout: 2_000 })

      // The terminal event can arrive while the follow-up is still reading an
      // earlier snapshot. It must survive even when there are no more events.
      FakeEventSource.latest!.emit("inbox_updated", { id: "round-a", subscription_id: "subscription-a" })
      requests[1].resolve({ revision: 2 })
      await waitFor(() => expect(client.getQueryData(key)).toEqual({ revision: 2 }))
      await waitFor(() => expect(requests.length).toBe(3))
      requests[2].resolve({ revision: 3 })
      await waitFor(() => expect(client.getQueryData(key)).toEqual({ revision: 3 }))
      expect(queryFn).toHaveBeenCalledTimes(3)
    } finally {
      unsubscribe()
      client.clear()
    }
  })

  it("refreshes an event received during the initial request even if no later event arrives", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const key = ["inbox", "subscription-a"] as const
    const initial = deferred<{ revision: number }>()
    const queryFn = vi.fn().mockReturnValueOnce(initial.promise).mockResolvedValue({ revision: 2 })
    const observer = new QueryObserver(client, { queryKey: key, queryFn, staleTime: Infinity })
    const unsubscribe = observer.subscribe(() => {})
    try {
      startEventStream(client)
      FakeEventSource.latest!.emit("agent_event", { type: "result", done: true })
      initial.resolve({ revision: 1 })
      await waitFor(() => expect(client.getQueryData(key)).toEqual({ revision: 2 }))
      expect(queryFn).toHaveBeenCalledTimes(2)
    } finally {
      unsubscribe()
      client.clear()
    }
  })

  it.each([
    { type: "text", done: true },
    { type: "thinking", control: "acp_reconnecting" },
    { type: "text", metadata: { checkpoint: true } },
    { type: "text", request_id: "permission" },
  ])("immediately refreshes control-bearing text: %j", async (event) => {
    vi.useFakeTimers()
    const client = new QueryClient()
    const key = ["inbox", "synthetic"]
    let revision = 0
    const read = vi.fn(async () => ({ revision: ++revision }))
    client.setQueryData(key, { revision: 0 })
    const unsubscribe = new QueryObserver(client, { queryKey: key, queryFn: read, staleTime: Infinity }).subscribe(() => {})
    try {
      startEventStream(client)
      FakeEventSource.latest!.emit("agent_event", { type: "text" })
      await vi.advanceTimersByTimeAsync(0)
      expect(read).toHaveBeenCalledTimes(1)
      FakeEventSource.latest!.emit("agent_event", { type: "text" })
      await vi.advanceTimersByTimeAsync(10)
      expect(read).toHaveBeenCalledTimes(1)
      FakeEventSource.latest!.emit("agent_event", event)
      await vi.advanceTimersByTimeAsync(0)
      expect(read).toHaveBeenCalledTimes(2)
      expect(client.getQueryData(key)).toEqual({ revision: 2 })
      await vi.advanceTimersByTimeAsync(1_000)
      expect(read).toHaveBeenCalledTimes(2)
    } finally {
      stopEventStream()
      unsubscribe()
      client.clear()
      vi.useRealTimers()
    }
  })

  it("does not hold up the visible conversation behind a slow global Inbox refresh", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const globalKey = ["inbox"] as const
    const visibleKey = ["inbox", "subscription-a"] as const
    const globalRead = deferred<{ revision: number }>()
    const visibleRead = deferred<{ revision: number }>()
    client.setQueryData(globalKey, { revision: 0 })
    client.setQueryData(visibleKey, { revision: 0 })
    const globalFn = vi.fn(() => globalRead.promise)
    const visibleFn = vi.fn().mockReturnValueOnce(visibleRead.promise).mockResolvedValue({ revision: 2 })
    const stopGlobal = new QueryObserver(client, { queryKey: globalKey, queryFn: globalFn, staleTime: Infinity }).subscribe(() => {})
    const stopVisible = new QueryObserver(client, { queryKey: visibleKey, queryFn: visibleFn, staleTime: Infinity }).subscribe(() => {})
    try {
      startEventStream(client)
      FakeEventSource.latest!.emit("agent_event", { type: "tool_use" })
      FakeEventSource.latest!.emit("agent_event", { type: "tool_result" })
      visibleRead.resolve({ revision: 1 })
      await waitFor(() => expect(client.getQueryData(visibleKey)).toEqual({ revision: 2 }))
      expect(globalFn).toHaveBeenCalledTimes(1)
      expect(client.getQueryData(globalKey)).toEqual({ revision: 0 })
      expect(visibleFn).toHaveBeenCalledTimes(2)
    } finally {
      stopGlobal()
      stopVisible()
      client.clear()
    }
  })

  it("keeps a pending update after a read fails and accepts subsequent events", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const key = ["inbox", "subscription-a"] as const
    const failed = deferred<{ revision: number }>()
    const queryFn = vi.fn().mockReturnValueOnce(failed.promise)
      .mockResolvedValueOnce({ revision: 2 }).mockResolvedValueOnce({ revision: 3 })
    client.setQueryData(key, { revision: 0 })
    const unsubscribe = new QueryObserver(client, { queryKey: key, queryFn, staleTime: Infinity }).subscribe(() => {})
    try {
      startEventStream(client)
      FakeEventSource.latest!.emit("agent_event", { type: "tool_use" })
      FakeEventSource.latest!.emit("agent_event", { type: "tool_result" })
      failed.reject(new Error("Synthetic read failure"))
      await waitFor(() => expect(client.getQueryData(key)).toEqual({ revision: 2 }))
      FakeEventSource.latest!.emit("agent_event", { type: "result", done: true })
      await waitFor(() => expect(client.getQueryData(key)).toEqual({ revision: 3 }))
      expect(queryFn).toHaveBeenCalledTimes(3)
    } finally {
      unsubscribe()
      client.clear()
    }
  })

  it("drops queued refreshes on cleanup and gives a new connection its own lifecycle", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const key = ["inbox", "subscription-a"] as const
    const first = deferred<{ revision: number }>()
    const queryFn = vi.fn().mockReturnValueOnce(first.promise).mockResolvedValue({ revision: 2 })
    client.setQueryData(key, { revision: 0 })
    const unsubscribe = new QueryObserver(client, { queryKey: key, queryFn, staleTime: Infinity }).subscribe(() => {})
    try {
      startEventStream(client)
      const oldSource = FakeEventSource.latest!
      oldSource.emit("agent_event", { type: "text" })
      oldSource.emit("agent_event", { type: "text" })
      stopEventStream()
      first.resolve({ revision: 1 })
      await waitFor(() => expect(client.getQueryData(key)).toEqual({ revision: 1 }))
      oldSource.emit("agent_event", { type: "text" })
      expect(queryFn).toHaveBeenCalledTimes(1)
      startEventStream(client)
      FakeEventSource.latest!.emit("agent_event", { type: "result", done: true })
      await waitFor(() => expect(client.getQueryData(key)).toEqual({ revision: 2 }))
      expect(queryFn).toHaveBeenCalledTimes(2)
    } finally {
      unsubscribe()
      client.clear()
    }
  })

  it("marks matching inactive queries stale without fetching unrelated cached data", async () => {
    const client = new QueryClient()
    client.setQueryData(["inbox", "closed-subscription"], { revision: 1 })
    client.setQueryData(["config"], { revision: 1 })
    startEventStream(client)
    FakeEventSource.latest!.emit("agent_event", { type: "text" })
    expect(client.getQueryState(["inbox", "closed-subscription"])?.isInvalidated).toBe(true)
    expect(client.getQueryState(["config"])?.isInvalidated).toBe(false)
    expect(client.isFetching()).toBe(0)
    client.clear()
  })
})
