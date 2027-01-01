import { consoleMessageBody } from "./queries"
import { useConversationCC } from "./stands"
import type { ReactNode } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, renderHook, waitFor } from "@testing-library/react"
import { beforeEach, describe, expect, it, vi } from "vitest"

const { apiPost, apiGet, apiPut, apiGetWithMeta, apiPutWithMeta, ApiError } = vi.hoisted(() => {
  class ApiError extends Error {
    status: number
    details: Record<string, unknown> | null
    etag: string | null

    constructor(
      status: number,
      message: string,
      details: Record<string, unknown> | null = null,
      etag: string | null = null,
    ) {
      super(message)
      this.name = "ApiError"
      this.status = status
      this.details = details
      this.etag = etag
    }
  }
  return {
    apiPost: vi.fn(),
    apiGet: vi.fn(),
    apiPut: vi.fn(),
    apiGetWithMeta: vi.fn(),
    apiPutWithMeta: vi.fn(),
    ApiError,
  }
})

vi.mock("@/api/client", () => ({
  ApiError,
  api: {
    post: apiPost,
    get: apiGet,
    put: apiPut,
    getWithMeta: apiGetWithMeta,
    putWithMeta: apiPutWithMeta,
  },
}))

import type { Config, Subscription } from "@/types/api"
import {
  getConfigConflict,
  getConfigEtag,
  recordConfigRead,
  resetConfigVersion,
  resolveConfigConflict,
} from "./config-occ"
import {
  queryKeys,
  useConfig,
  useOverrideSelf,
  useSubscriptionInbox,
  useSubscriptionMessages,
  useSyncSubscriptionMessages,
  useUpdateConfig,
  useUpdateSubscription,
} from "./queries"

it("shares the timeline read, aborts on last unmount and releases its cache after 15 seconds", async () => {
  vi.useFakeTimers()
  const client = new QueryClient()
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  )
  try {
    apiGet.mockReset().mockResolvedValueOnce([{ id: "one" }]).mockImplementationOnce(() => new Promise(() => {}))
    const first = renderHook(() => useSubscriptionInbox("a/b"), { wrapper })
    const second = renderHook(() => useSubscriptionInbox("a/b"), { wrapper })
    await act(() => vi.advanceTimersByTimeAsync(1))
    const key = [...queryKeys.inbox, "a/b"]
    const snapshot = { pages: [{ items: [{ id: "one" }] }], pageParams: [""] }
    expect(client.getQueryData(key)).toEqual(snapshot)
    expect(client.getQueryCache().find({ queryKey: key })?.meta?.timelineSubscription).toBe("a/b")
    expect(apiGet).toHaveBeenCalledTimes(1)
    expect(apiGet.mock.calls[0][0]).toBe("/api/inbox?subscription_id=a%2Fb&view=timeline&limit=80")
    void first.result.current.refetch()
    const signal = apiGet.mock.calls[1][1].signal as AbortSignal
    first.unmount()
    expect(signal.aborted).toBe(false)
    second.unmount()
    expect(signal.aborted).toBe(true)
    await vi.advanceTimersByTimeAsync(14_999)
    expect(client.getQueryData(key)).toEqual(snapshot)
    await vi.advanceTimersByTimeAsync(1)
    expect(client.getQueryState(key)).toBeUndefined()
  } finally {
    client.clear()
    vi.useRealTimers()
  }
})

it("cancels both reads on a fast switch and expires both snapshots together", async () => {
  vi.useFakeTimers()
  const client = new QueryClient()
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  )
  try {
    const oldReads: { signal: AbortSignal; finish: () => void }[] = []
    apiGet.mockReset().mockImplementation((path: string, { signal }: { signal: AbortSignal }) => {
      const messages = path.includes("/messages")
      if (path.includes("/old/") || path.includes("subscription_id=old")) {
        return new Promise(resolve => oldReads.push({ signal, finish: () => resolve(messages ? { messages: [] } : []) }))
      }
      return Promise.resolve(messages ? { messages: [{ id: "new-message" }] } : [{ id: "new-round" }])
    })
    const view = renderHook((id: string) => ({ messages: useSubscriptionMessages(id), inbox: useSubscriptionInbox(id) }), {
      wrapper, initialProps: "old",
    })
    view.rerender("new")
    expect(oldReads).toHaveLength(2)
    expect(oldReads.every(read => read.signal.aborted)).toBe(true)
    await act(async () => {
      oldReads.forEach(read => read.finish())
      await vi.advanceTimersByTimeAsync(1)
    })
    expect(client.getQueryData(queryKeys.subscriptionMessages("old"))).toBeUndefined()
    expect(client.getQueryData([...queryKeys.inbox, "old"])).toBeUndefined()
    expect(view.result.current.messages.data?.messages[0].id).toBe("new-message")
    expect(view.result.current.inbox.data?.[0].id).toBe("new-round")
    view.unmount()
    await vi.advanceTimersByTimeAsync(15_000)
    expect(client.getQueryState(queryKeys.subscriptionMessages("new"))).toBeUndefined()
    expect(client.getQueryState([...queryKeys.inbox, "new"])).toBeUndefined()
  } finally {
    apiGet.mockReset()
    client.clear()
    vi.useRealTimers()
  }
})

describe("useOverrideSelf", () => {
  beforeEach(() => {
    apiPost.mockReset()
    apiPost.mockResolvedValue({ nick: "", name: "公共账号", userId: "", openId: "OPENID_PUBLIC" })
  })

  it("posts the optional account name with the identity override", async () => {
    const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } })
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    )
    const { result } = renderHook(() => useOverrideSelf(), { wrapper })

    await act(async () => {
      await result.current.mutateAsync({ openId: "OPENID_PUBLIC", name: "公共账号" })
    })

    expect(apiPost).toHaveBeenCalledWith("/api/self/override", {
      user_id: undefined,
      open_id: "OPENID_PUBLIC",
      name: "公共账号",
    })
  })
})

describe("useUpdateSubscription", () => {
  beforeEach(() => {
    apiGet.mockReset()
    apiPut.mockReset()
  })

  it("preserves a hidden subscription prompt profile when saving per-turn rules", async () => {
    const current: Subscription = {
      id: "sub-legacy-prompt",
      name: "运营群",
      platform: "dingtalkdws",
      source: { type: "group", target: "cid-example" },
      mode: "transparent",
      send_policy: "approval",
      execution_policy: "required",
      rules: "旧回复规则",
      execution_rules: "旧执行规则",
      reply_rules: "旧回复规则",
      prompt_profile: {
        role: "operations",
        risk: "conservative",
        source: "## 兼容订阅 Prompt\n\n保留已有行为。",
      },
    }
    const patch = {
      execution_rules: "新执行规则",
      reply_rules: "新回复规则",
      rules: "新回复规则",
    }
    apiGet.mockResolvedValue(current)
    apiPut.mockResolvedValue({ ...current, ...patch })

    const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } })
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    )
    const { result } = renderHook(() => useUpdateSubscription(), { wrapper })

    await act(async () => {
      await result.current.mutateAsync({ id: current.id, patch })
    })

    const path = "/api/subscriptions/sub-legacy-prompt"
    expect(apiGet).toHaveBeenCalledWith(path)
    expect(apiPut).toHaveBeenCalledWith(path, {
      ...current,
      ...patch,
      prompt_profile: current.prompt_profile,
    })
  })
})

function makeConfig(tag: string): Config {
  return {
    runtime: { tag },
    agents: {},
    platforms: {},
    subscriptions: [],
    notifications: {
      enabled: false,
      reply_sent: false,
      draft_ready: false,
      execution_done: false,
      failed: false,
      agent_notify: false,
    },
  }
}

// TS 的闭包收窄会把 act 回调里赋值的 error 视为 never，
// 统一用 helper 捕获 mutation 错误。
async function captureMutationError(fn: () => Promise<unknown>): Promise<Error | null> {
  try {
    await act(async () => {
      await fn()
    })
    return null
  } catch (err) {
    return err as Error
  }
}

describe("config optimistic concurrency", () => {
  beforeEach(() => {
    apiGetWithMeta.mockReset()
    apiPutWithMeta.mockReset()
    resetConfigVersion()
    resolveConfigConflict()
  })

  function setup() {
    const client = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    })
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    )
    return { client, wrapper }
  }

  it("records the ETag returned by GET /api/config", async () => {
    apiGetWithMeta.mockResolvedValue({ body: makeConfig("base"), etag: '"v1"' })
    const { wrapper } = setup()
    const { result } = renderHook(() => useConfig(), { wrapper })

    await act(async () => {
      await result.current.refetch()
    })

    expect(apiGetWithMeta).toHaveBeenCalledWith("/api/config")
    expect(getConfigEtag()).toBe('"v1"')
  })

  it("sends If-Match with the stored ETag and writes the saved config back on success", async () => {
    recordConfigRead(makeConfig("base"), '"v1"')
    const saved = makeConfig("saved")
    apiPutWithMeta.mockResolvedValue({ body: saved, etag: '"v2"' })
    const { client, wrapper } = setup()
    const { result } = renderHook(() => useUpdateConfig(), { wrapper })
    const draft = makeConfig("draft")

    await act(async () => {
      await result.current.mutateAsync(draft)
    })

    expect(apiPutWithMeta).toHaveBeenCalledWith("/api/config", draft, { "If-Match": '"v1"' })
    expect(client.getQueryData(queryKeys.config)).toEqual(saved)
    expect(getConfigEtag()).toBe('"v2"')
  })

  it("omits If-Match when no ETag has been seen yet", async () => {
    apiPutWithMeta.mockResolvedValue({ body: makeConfig("saved"), etag: null })
    const { wrapper } = setup()
    const { result } = renderHook(() => useUpdateConfig(), { wrapper })

    await act(async () => {
      await result.current.mutateAsync(makeConfig("draft"))
    })

    expect(apiPutWithMeta).toHaveBeenCalledWith("/api/config", expect.anything(), undefined)
  })

  it("keeps the local draft and cached config untouched on 409", async () => {
    const base = makeConfig("base")
    recordConfigRead(base, '"v1"')
    const latest = makeConfig("server")
    apiPutWithMeta.mockRejectedValue(new ApiError(409, "config changed", { config: latest }, '"v9"'))
    const { client, wrapper } = setup()
    client.setQueryData(queryKeys.config, base)
    const { result } = renderHook(() => useUpdateConfig(), { wrapper })
    const draft = makeConfig("draft")

    const error = await captureMutationError(() => result.current.mutateAsync(draft))

    // 明确报错，不静默失败
    expect(error?.message).toContain("配置已被其他页面或窗口修改")
    // 缓存不被覆盖：本地视图与 dirty draft 保留
    expect(client.getQueryData(queryKeys.config)).toEqual(base)
    const conflict = getConfigConflict()
    expect(conflict?.pending).toEqual(draft)
    expect(conflict?.latest).toEqual(latest)
    expect(conflict?.latestEtag).toBe('"v9"')
  })

  it("prefers the 409 body etag over a proxy-weakened response header", async () => {
    const base = makeConfig("base")
    recordConfigRead(base, '"v1"')
    const latest = makeConfig("server")
    apiPutWithMeta.mockRejectedValue(
      new ApiError(409, "config changed", { config: latest, etag: '"v9"' }, 'W/"v9"'),
    )
    const { client, wrapper } = setup()
    client.setQueryData(queryKeys.config, base)
    const { result } = renderHook(() => useUpdateConfig(), { wrapper })

    await captureMutationError(() => result.current.mutateAsync(makeConfig("draft")))

    // 响应头被压缩代理弱化时，冲突基线必须取服务端正文里的强 ETag。
    expect(getConfigConflict()?.latestEtag).toBe('"v9"')
  })

  it("refuses to submit another full overwrite while a conflict is unresolved", async () => {
    recordConfigRead(makeConfig("base"), '"v1"')
    apiPutWithMeta.mockRejectedValue(
      new ApiError(409, "config changed", { config: makeConfig("server") }, '"v9"'),
    )
    const { wrapper } = setup()
    const { result } = renderHook(() => useUpdateConfig(), { wrapper })

    await act(async () => {
      await result.current.mutateAsync(makeConfig("draft")).catch(() => {})
    })
    expect(getConfigConflict()).not.toBeNull()

    apiPutWithMeta.mockClear()
    const error = await captureMutationError(() => result.current.mutateAsync(makeConfig("draft-2")))

    expect(apiPutWithMeta).not.toHaveBeenCalled()
    expect(error?.message).toContain("未处理的配置冲突")
  })

  it("resets the version baseline on 428 so the next GET re-establishes the ETag", async () => {
    recordConfigRead(makeConfig("base"), '"v1"')
    apiPutWithMeta.mockRejectedValue(new ApiError(428, "missing If-Match"))
    const { wrapper } = setup()
    const { result } = renderHook(() => useUpdateConfig(), { wrapper })

    const error = await captureMutationError(() => result.current.mutateAsync(makeConfig("draft")))

    expect(error?.message).toContain("缺少配置版本信息")
    expect(getConfigEtag()).toBeNull()
  })
})

describe("useSyncSubscriptionMessages", () => {
  beforeEach(() => {
    apiPost.mockReset()
  })

  function setup() {
    const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } })
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    )
    return { client, wrapper }
  }

  it.each([0, 3])("encodes the ID, posts without a body and only invalidates its messages for %i new messages", async (newMessages) => {
    const id = "sub /研发?#"
    const response = { subscription_id: id, new_messages: newMessages }
    apiPost.mockResolvedValue(response)
    const { client, wrapper } = setup()
    const messagesKey = queryKeys.subscriptionMessages(id)
    const untouchedKeys = [
      queryKeys.subscriptionMessages("sub-other"),
      [...messagesKey, "older"],
      queryKeys.subscriptions,
      queryKeys.subscription(id),
      queryKeys.inbox,
      queryKeys.config,
      queryKeys.memoryFiles(id),
      queryKeys.dreams(id),
    ]
    for (const key of [messagesKey, ...untouchedKeys]) client.setQueryData(key, [])
    const invalidate = vi.spyOn(client, "invalidateQueries")
    const { result } = renderHook(() => useSyncSubscriptionMessages(id), { wrapper })

    await act(async () => {
      expect(await result.current.mutateAsync()).toEqual(response)
    })

    expect(apiPost).toHaveBeenCalledTimes(1)
    expect(apiPost).toHaveBeenCalledWith("/api/subscriptions/sub%20%2F%E7%A0%94%E5%8F%91%3F%23/messages/sync")
    expect(invalidate).toHaveBeenCalledTimes(1)
    expect(invalidate).toHaveBeenCalledWith({ queryKey: messagesKey, exact: true })
    expect(client.getQueryState(messagesKey)?.isInvalidated).toBe(true)
    for (const key of untouchedKeys) expect(client.getQueryState(key)?.isInvalidated).toBe(false)
  })

  it("uses the response subscription ID after the hook switches subscriptions", async () => {
    let resolve!: (value: { subscription_id: string; new_messages: number }) => void
    apiPost.mockReturnValue(new Promise((done) => { resolve = done }))
    const { client, wrapper } = setup()
    const invalidate = vi.spyOn(client, "invalidateQueries")
    const { result, rerender } = renderHook(({ id }) => useSyncSubscriptionMessages(id), {
      initialProps: { id: "sub-original" }, wrapper,
    })
    let pending!: Promise<unknown>
    await act(async () => {
      pending = result.current.mutateAsync()
    })
    rerender({ id: "sub-next" })

    await act(async () => {
      resolve({ subscription_id: "sub-original", new_messages: 2 })
      await pending
    })

    expect(apiPost).toHaveBeenCalledWith("/api/subscriptions/sub-original/messages/sync")
    expect(invalidate).toHaveBeenCalledTimes(1)
    expect(invalidate).toHaveBeenCalledWith({
      queryKey: queryKeys.subscriptionMessages("sub-original"), exact: true,
    })
  })

  it("propagates errors without invalidating queries and allows a retry", async () => {
    const error = new Error("拉取超时")
    apiPost.mockRejectedValueOnce(error)
    const { client, wrapper } = setup()
    const invalidate = vi.spyOn(client, "invalidateQueries")
    const { result } = renderHook(() => useSyncSubscriptionMessages("sub-1"), { wrapper })

    expect(await captureMutationError(() => result.current.mutateAsync())).toBe(error)
    expect(invalidate).not.toHaveBeenCalled()

    apiPost.mockResolvedValueOnce({ subscription_id: "sub-1", new_messages: 1 })
    await act(async () => {
      await result.current.mutateAsync()
    })

    expect(apiPost).toHaveBeenCalledTimes(2)
    expect(invalidate).toHaveBeenCalledTimes(1)
  })
})

it("点名 Stand 时只查询本对话的消息 CC", async () => {
  const client = new QueryClient()
  const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>
  const message = { id: "message", stand_id: "review", source: { kind: "conversation", ref: "sub" } }
  apiGet.mockReset().mockResolvedValue({ cc: [message] })
  const { result } = renderHook(() => useConversationCC("sub"), { wrapper })
  await waitFor(() => expect(result.current.stacked).toEqual([message]))
  expect(apiGet).toHaveBeenCalledExactlyOnceWith("/api/cc?source_kind=conversation&source_ref=sub")
})

it("普通交办保持原请求格式，点名信息随文本和图片发送", () => {
  const target = { cc_id: "side", stand_id: "review", binding_version: "v" }
  expect(consoleMessageBody("普通")).toEqual({ content: "普通" })
  expect(consoleMessageBody({ content: "看看", target })).toEqual({ content: "看看", target })
  const form = consoleMessageBody({ content: "", images: [new File(["test"], "a.png")], target }) as FormData
  expect(form.get("target")).toBe(JSON.stringify(target))
  expect(form.getAll("images")).toHaveLength(1)
})
