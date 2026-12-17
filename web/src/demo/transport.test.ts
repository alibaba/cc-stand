import { afterEach, expect, it, vi } from "vitest"
import { emitDemoSnapshot, fetchResponse, openEventStream } from "./transport"

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it("keeps uncovered requests and event subscriptions local", async () => {
  const fetch = vi.fn()
  const EventSource = vi.fn()
  vi.stubGlobal("fetch", fetch)
  vi.stubGlobal("EventSource", EventSource)
  const warn = vi.spyOn(console, "warn").mockImplementation(() => {})

  const stream = openEventStream("/api/events")
  const changed = vi.fn()
  stream.addEventListener("subscriptions_changed", changed)
  try {
    expect((await fetchResponse("/api/status")).ok).toBe(true)
    expect((await fetchResponse("/api/unknown", { method: "POST" })).status).toBe(404)
    expect(warn).toHaveBeenCalledWith("Demo 未覆盖：POST /api/unknown")
    emitDemoSnapshot()
    expect(changed).toHaveBeenCalledOnce()
    expect(fetch).not.toHaveBeenCalled()
    expect(EventSource).not.toHaveBeenCalled()
  } finally {
    stream.close()
  }
})

it("answers the Stand, CC and knowledge requests from local state", async () => {
  const get = async (path: string) => (await fetchResponse(path)).json()
  const put = (path: string, body: unknown, headers?: HeadersInit) => fetchResponse(path, { method: "PUT", body: JSON.stringify(body), headers })

  expect((await get("/api/stands")).stands).toMatchObject([{ id: "root", path: "", parent_id: "", cc_count: 0 }])
  expect(await get("/api/cc?source_kind=conversation&source_ref=sub-product")).toEqual({ cc: [] })
  expect(await get("/api/plugins")).toEqual({ plugins: [] })
  expect((await get("/api/tree?path=")).entries).toEqual(["AGENTS.md", "MEMORY.md", "USER.md"].map((name) => ({ kind: "file", name, path: name })))
  expect((await fetchResponse("/api/tree?path=memory")).status).toBe(404)

  const guide = await get("/api/tree/file?path=AGENTS.md")
  expect((await put("/api/tree/file?path=AGENTS.md", { content: "# 新指南" }, { "If-Match": '"stale"' })).status).toBe(409)
  expect((await put("/api/tree/file?path=AGENTS.md", { content: "# 新指南\n\n先核对再回复。" }, { "If-Match": guide.etag })).ok).toBe(true)
  expect((await get("/api/tree/recent?limit=1")).files).toMatchObject([{ path: "AGENTS.md" }])

  const stand = await (await fetchResponse("/api/tree/nodes", { method: "POST", body: JSON.stringify({ parent: "", name: "评审", kind: "stand" }) })).json()
  await put("/api/cc/cc_demo", { stand_id: stand.id, folder: "评审", state: "active", source: { kind: "conversation", ref: "sub-product" } })
  expect((await get("/api/cc?stand_id=" + stand.id)).cc).toMatchObject([{ id: "cc_demo" }])
  expect((await get("/api/stands")).stands).toMatchObject([
    { id: "root", description: "先核对再回复。" },
    { id: stand.id, name: "评审", path: "评审", parent_id: "root", cc_count: 1 },
  ])
  expect((await fetchResponse("/api/cc/cc_demo", { method: "DELETE" })).ok).toBe(true)
  expect(await get("/api/cc")).toEqual({ cc: [] })
})
