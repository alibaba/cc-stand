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

import type { CleanupJob, Config, Subscription, SubscriptionCleanupInput, SubscriptionCleanupPreview } from "@/types/api"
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
  useForkSubscription,
  useInbox,
  useInboxSidebar,
  useOverrideSelf,
  useStartSubscriptionCleanup,
  useSubscriptionCleanupPreview,
  useSyncSubscriptionMessages,
  useUpdateConfig,
  useUpdateSubscription,
} from "./queries"

it("refreshes the sidebar via Inbox invalidation without sharing full-list or subscription data", async () => {
  const client = new QueryClient()
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  )
  client.setQueryData(queryKeys.inbox, ["full"])
  const subscriptionKey = [...queryKeys.inbox, "sidebar"]
  client.setQueryData(subscriptionKey, ["subscription"])
  apiGet.mockReset().mockResolvedValueOnce([]).mockResolvedValueOnce([{ id: "updated" }])
  const { result, unmount } = renderHook(() => useInboxSidebar(), { wrapper })
  await waitFor(() => expect(result.current.data).toEqual([]))
  await act(() => client.invalidateQueries({ queryKey: queryKeys.inbox }))
  await waitFor(() => expect(result.current.data).toEqual([{ id: "updated" }]))
  expect(apiGet.mock.calls).toEqual([["/api/inbox?view=sidebar"], ["/api/inbox?view=sidebar"]])
  expect(client.getQueryData(queryKeys.inbox)).toEqual(["full"])
  expect(client.getQueryData(subscriptionKey)).toEqual(["subscription"])
  unmount()
  client.clear()
})

it("drops the full dashboard snapshot after its last observer leaves", async () => {
  const client = new QueryClient()
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  )
  apiGet.mockReset().mockResolvedValueOnce([{ id: "full" }])
  const { result, unmount } = renderHook(() => useInbox(), { wrapper })
  await waitFor(() => expect(result.current.data).toEqual([{ id: "full" }]))
  expect(apiGet).toHaveBeenCalledWith("/api/inbox")
  unmount()
  await waitFor(() => expect(client.getQueryState(queryKeys.inbox)).toBeUndefined())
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

describe("useForkSubscription", () => {
  beforeEach(() => {
    apiPost.mockReset()
    apiPost.mockResolvedValue({ id: "sub-target", name: "目标群" })
  })

  it("posts the selected person or group to the source subscription fork endpoint", async () => {
    const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } })
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    )
    const { result } = renderHook(() => useForkSubscription("sub-source"), { wrapper })

    await act(async () => {
      await result.current.mutateAsync({
        type: "group",
        target: "cid-target",
        name: "目标群",
      })
    })

    expect(apiPost).toHaveBeenCalledWith(
      "/api/subscriptions/sub-source/fork",
      {
        type: "group",
        target: "cid-target",
        name: "目标群",
      },
    )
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

describe("subscription cleanup request recovery", () => {
  const id = "synthetic /订阅"
  const path = `/api/subscriptions/${encodeURIComponent(id)}/cleanup`
  const input: SubscriptionCleanupInput = {
    categories: ["messages", "memory"], confirmed: true, allow_restart: true,
    preview_token: "synthetic-preview", request_id: "synthetic-request",
  }
  const preview: SubscriptionCleanupPreview = {
    subscription_id: id, preview_token: input.preview_token, categories: [],
    requires_restart: true, restart_available: true, warnings: [], blockers: [],
  }
  const job: CleanupJob = {
    id: "synthetic-job", subscription_id: id, categories: input.categories,
    status: "queued", requires_restart: true,
  }

  beforeEach(() => {
    apiGet.mockReset()
    apiPost.mockReset()
    apiPost.mockResolvedValue(job)
  })

  function setup() {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: 3 } } })
    const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>
    return { client, wrapper }
  }

  it("clears an explicitly expired request, refreshes preview and waits for manual resubmission", async () => {
    const error = new ApiError(409, "预检已过期或订阅配置已变化，请重新打开清理弹窗", { code: "cleanup_preview_expired" })
    const refreshed = { ...preview, preview_token: "refreshed-preview" }
    apiPost.mockRejectedValueOnce(error)
    apiGet.mockResolvedValueOnce(preview).mockResolvedValue(refreshed)
    const { client, wrapper } = setup()
    const { result, unmount } = renderHook(() => ({
      preview: useSubscriptionCleanupPreview(id, true),
      start: useStartSubscriptionCleanup(id),
    }), { wrapper })
    await waitFor(() => expect(result.current.preview.data).toEqual(preview))

    await act(async () => { await expect(result.current.start.mutateAsync(input)).rejects.toBe(error) })
    await waitFor(() => expect(result.current.preview.data).toEqual(refreshed))
    expect(client.getQueryData(queryKeys.subscriptionCleanupRequest(id))).toBeNull()
    expect(result.current.start.request).toBeUndefined()
    expect(apiGet).toHaveBeenCalledTimes(2)
    expect(apiPost).toHaveBeenCalledExactlyOnceWith(path, input)

    const nextInput = { ...input, preview_token: refreshed.preview_token, request_id: "next-request" }
    await act(async () => { await result.current.start.mutateAsync(nextInput) })
    expect(apiPost).toHaveBeenCalledTimes(2)
    expect(apiPost).toHaveBeenLastCalledWith(path, nextInput)
    unmount()
    client.clear()
  })

  it.each([
    new TypeError("Failed to fetch"),
    new ApiError(409, "预检已过期或订阅配置已变化，请重新打开清理弹窗"),
    new ApiError(409, "清理任务冲突", { code: "cleanup_conflict" }),
    Object.assign(new Error("请求未完成"), { details: { code: "cleanup_preview_expired" } }),
  ])("preserves the full request and ID for an unconfirmed error: $message", async (error) => {
    apiPost.mockRejectedValueOnce(error)
    const { client, wrapper } = setup()
    const previousJob = { ...job, id: "previous-job", status: "completed" as const }
    client.setQueryData(queryKeys.subscriptionCleanupPreview(id), { ...preview, latest_job: previousJob })
    const invalidate = vi.spyOn(client, "invalidateQueries")
    const { result, unmount } = renderHook(() => useStartSubscriptionCleanup(id), { wrapper })

    await act(async () => { await expect(result.current.mutateAsync(input)).rejects.toBe(error) })
    await waitFor(() => expect(result.current.request).toEqual(input))
    expect(client.getQueryData(queryKeys.subscriptionCleanupRequest(id))).toEqual({ input, previousJobId: previousJob.id })
    expect(invalidate).not.toHaveBeenCalled()
    expect(apiPost).toHaveBeenCalledExactlyOnceWith(path, input)

    client.setQueryData(queryKeys.subscriptionCleanupPreview(id), { ...preview, preview_token: "refreshed-preview" })
    await act(async () => { await result.current.mutateAsync(result.current.request!) })
    expect(apiPost).toHaveBeenCalledTimes(2)
    expect(apiPost.mock.calls[1]).toEqual(apiPost.mock.calls[0])
    expect(client.getQueryData(queryKeys.subscriptionCleanupRequest(id))).toBeNull()
    unmount()
    client.clear()
  })
})

describe("subscription cleanup cache reset", () => {
  it.each(["completed", "partial", "failed"] as const)("purges sensitive cached bodies on %s, preserving other subscriptions", async (status) => {
    apiPost.mockReset()
    const id = "synthetic /订阅"
    const job: CleanupJob = {
      id: "synthetic-job", subscription_id: id, categories: ["messages"], status, requires_restart: false,
    }
    apiPost.mockResolvedValue(job)
    const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } })
    const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>
    const removedKeys = [
      queryKeys.subscription(id), queryKeys.subscriptionMessages(id),
      queryKeys.memoryFiles(id), queryKeys.memoryFile(id, "synthetic.md"),
      queryKeys.dreams(id), queryKeys.dream(id, "2026-01-01"),
      queryKeys.inbox, queryKeys.inboxItem("synthetic-item"), [...queryKeys.inbox, id], queryKeys.blockedInbox,
      queryKeys.sessions, queryKeys.sessionShortcuts, queryKeys.executionSessions,
      ["missions", "list", id], ["missions", "detail", "synthetic-mission"],
      ["usage", "rounds"], ["usage-detail", "synthetic-item"], ["usage-options", "agent"], ["usage-config"],
    ]
    for (const key of removedKeys) client.setQueryData(key, { content: "待清理的合成正文" })
    client.setQueryData(queryKeys.subscriptionMessages("other"), { content: "另一订阅的正文" })
    const { result, unmount } = renderHook(() => useStartSubscriptionCleanup(id), { wrapper })
    const input = {
      categories: ["messages"] as const, confirmed: true as const, allow_restart: false,
      preview_token: "synthetic-token", request_id: "synthetic-request",
    }
    await act(async () => { await result.current.mutateAsync({ ...input, categories: [...input.categories] }) })
    for (const key of removedKeys) expect(client.getQueryData(key), JSON.stringify(key)).toBeUndefined()
    expect(client.getQueryData(queryKeys.subscriptionMessages("other"))).toEqual({ content: "另一订阅的正文" })
    expect(client.getQueryData(queryKeys.subscriptionCleanupVersion(id))).toBe(1)
    expect(client.getQueryData(queryKeys.subscriptionCleanupJob(id, job.id))).toEqual(job)
    expect(apiPost).toHaveBeenCalledExactlyOnceWith(`/api/subscriptions/${encodeURIComponent(id)}/cleanup`, input)
    // 幂等回执再次到达不能再清空已恢复的页面。
    await act(async () => { await result.current.mutateAsync({ ...input, categories: [...input.categories] }) })
    expect(client.getQueryData(queryKeys.subscriptionCleanupVersion(id))).toBe(1)
    unmount()
    client.clear()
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
