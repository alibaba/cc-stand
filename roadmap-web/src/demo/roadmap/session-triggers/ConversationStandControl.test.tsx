import { cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import type { Subscription } from "@/types/api"
import { useState, type ReactNode } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from "@tanstack/react-router"
import type { ConversationSideTab } from "./ConversationSidePanel"
import { ConversationStandButton, ConversationStandPanel } from "./ConversationStandControl"
import { reviewConversationId } from "./stands"
import { ensureConversationStand, handleRoadmapRequest, patchStand, roadmapDb, seedDb } from "./backend"

// 页面经 /api/roadmap/* 读写：测试里打开演示模式，请求直接由 mock 后端回答
vi.mock("../../transport", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../transport")>()
  return { ...actual, isDemoMode: true, demoAwareFetch: actual.demoFetch }
})

const subscription = { id: "group-one", name: "产品共创群", send_policy: "auto", source: { type: "group", target: "cid-demo" } } as Subscription
beforeEach(() => {
  window.history.replaceState(null, "", "/help/demo?player=session-triggers")
  roadmapDb.setState({
    ...seedDb(),
    stands: [{ id: "review", name: "评审 Stand", description: "准备评审材料" }, { id: "research", name: "资料 Stand", description: "整理资料" }],
    conversationTriggers: {},
  })
})
beforeEach(() => vi.stubGlobal("ResizeObserver", class {
  observe() {}
  unobserve() {}
  disconnect() {}
}))
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

function Harness() {
  const [tab, setTab] = useState<ConversationSideTab | null>(null)
  const [client] = useState(() => new QueryClient({ defaultOptions: { queries: { retry: false } } }))
  return <QueryClientProvider client={client}>
    <ConversationStandButton subscription={subscription} tab={tab} onOpen={setTab} />
    {tab === "delegation" && <ConversationStandPanel subscription={subscription} onClose={() => setTab(null)} />}
  </QueryClientProvider>
}

// 面板里有指向 Stand 页的链接，测试时放进一个内存路由
async function renderInRouter(ui: () => ReactNode) {
  const router = createRouter({ routeTree: createRootRoute({ component: ui }), history: createMemoryHistory() })
  render(<RouterProvider router={router} />)
  await router.load()
}

it("lists delegations first and edits trigger, instruction and execution on one page", async () => {
  const user = userEvent.setup()
  await renderInRouter(() => <Harness />)
  expect(await screen.findByRole("button", { name: "CC，0 条 CC 生效" })).toBeInTheDocument()
  await user.click(screen.getByRole("button", { name: /^CC，/ }))
  const panel = within(screen.getByRole("complementary", { name: "CC" }))
  expect(panel.queryByRole("radio")).not.toBeInTheDocument()
  await user.click(panel.getByRole("button", { name: "CC 给 Stand" }))
  expect(panel.getByRole("heading", { name: "CC 给 Stand" })).toHaveFocus()
  for (const step of ["交给谁", "触发器", "要求", "边界"]) expect(panel.getByRole("group", { name: new RegExp(step) })).toBeInTheDocument()
  expect(panel.getByRole("button", { name: "保存" })).toBeDisabled()
  // 一条 CC 只交给一个 Stand：交给谁是单选
  await user.click(await panel.findByRole("radio", { name: "评审 Stand" }))
  expect(panel.queryByRole("checkbox", { name: "资料 Stand" })).not.toBeInTheDocument()
  await user.type(panel.getByRole("textbox", { name: "要求" }), "资料先行，评审草拟回复")
  await user.click(panel.getByRole("radio", { name: /^请求批准/ }))
  await user.click(panel.getByRole("button", { name: "保存" }))
  const mention = () => panel.getByRole("button", { name: /^有人 @ 我时/ })
  await panel.findByRole("button", { name: /^有人 @ 我时/ })
  await waitFor(() => expect(mention()).toHaveFocus())
  expect(mention()).toHaveTextContent("资料先行，评审草拟回复")
  expect(mention()).toHaveAccessibleName("有人 @ 我时，交给评审 Stand，已启用")
  expect(mention()).toHaveTextContent("已启用")

  await user.click(panel.getByRole("button", { name: "CC 给 Stand" }))
  await user.click(await panel.findByRole("radio", { name: "资料 Stand" }))
  await user.click(panel.getByRole("radio", { name: "包含关键词时" }))
  expect(panel.getByRole("button", { name: "保存" })).toBeDisabled()
  await user.type(panel.getByRole("textbox", { name: "关键词" }), "找资料")
  await user.click(within(panel.getByRole("group", { name: "允许的动作" })).getByRole("checkbox", { name: "回复" }))
  await user.click(panel.getByRole("switch", { name: "启用" }))
  await user.click(panel.getByRole("button", { name: "保存" }))
  expect(await panel.findByRole("button", { name: /^包含关键词：找资料/ })).toHaveTextContent("已暂停")
  expect(within(panel.getByRole("list", { name: "CC" })).getAllByRole("listitem")).toHaveLength(2)

  await user.click(mention())
  expect(panel.getByRole("heading", { name: "编辑 CC" })).toHaveFocus()
  expect(panel.getByRole("textbox", { name: "要求" })).toHaveValue("资料先行，评审草拟回复")
  expect(panel.getByRole("radio", { name: /^请求批准/ })).toBeChecked()
  await user.click(panel.getByRole("radio", { name: "资料 Stand" }))
  await user.click(panel.getByRole("button", { name: "返回CC 列表" }))
  expect(mention()).toHaveFocus()
  expect(roadmapDb.getState().conversationTriggers[subscription.id].map(rule => [rule.standIds, rule.enabled, rule.instruction, rule.allowedActions, rule.sendPolicy]))
    .toEqual([[["review"], true, "资料先行，评审草拟回复", undefined, "approval"], [["research"], false, undefined, ["mention", "proactive", "react", "todo"], undefined]])

  await user.click(mention())
  await user.click(panel.getByRole("button", { name: "删除" }))
  expect(panel.getByRole("button", { name: "CC 给 Stand" })).toHaveFocus()
  await waitFor(() => expect(within(panel.getByRole("list", { name: "CC" })).getAllByRole("listitem")).toHaveLength(1))
  expect(screen.getByRole("button", { name: "CC，0 条 CC 生效" })).toHaveAttribute("aria-expanded", "true")
  await user.click(panel.getByRole("button", { name: "收起 CC" }))
  expect(screen.queryByRole("complementary", { name: "CC" })).not.toBeInTheDocument()
})

it("saves, pauses and removes a CC through the mock backend", () => {
  const rule = { id: "first", standIds: ["review"], condition: "all" as const, enabled: true, keywords: [] }
  const put = (body: object) => handleRoadmapRequest("PUT", `/api/roadmap/conversations/${reviewConversationId}/cc/first`, new URLSearchParams(), body as Record<string, unknown>)
  put(rule)
  expect(roadmapDb.getState().conversationTriggers[reviewConversationId]).toEqual([rule])
  put({ ...rule, enabled: false })
  expect(roadmapDb.getState().conversationTriggers[reviewConversationId]?.[0]?.enabled).toBe(false)
  handleRoadmapRequest("DELETE", `/api/roadmap/conversations/${reviewConversationId}/cc/first`, new URLSearchParams(), {})
  expect(roadmapDb.getState().conversationTriggers[reviewConversationId]).toEqual([])
})

it("names a conversation's placeholder Stand into a regular Stand, keeping its memory", () => {
  roadmapDb.setState({ conversationMemory: { "sub-product": ["周杨通常先看结论。"] } })
  const placeholder = ensureConversationStand("sub-product")
  expect(ensureConversationStand("sub-product").id).toBe(placeholder.id)
  expect(placeholder).toMatchObject({ placeholder: true, conversationId: "sub-product" })
  expect(placeholder.name).toMatch(/Stand$/)
  expect(placeholder.knowledge?.["memory/对话记忆.md"]).toBe("- 周杨通常先看结论。\n")
  patchStand(placeholder.id, { name: "群聊对接 Stand", character: "memory" })
  expect(roadmapDb.getState().stands.find(item => item.id === placeholder.id))
    .toMatchObject({ name: "群聊对接 Stand", character: "memory", placeholder: false, conversationId: "sub-product" })
})
