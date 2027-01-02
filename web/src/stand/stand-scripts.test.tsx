import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { ApiError, api } from "@/api/client"
import type { CCRule, StandInfo } from "@/api/stands"
import type { InboxItem, Subscription } from "@/types/api"
import { ConversationStandPanel } from "./ConversationStandControl"
import { StandsPage } from "./StandsPage"
import { noCcText, useStandView } from "./stands"
import { useStandActivityRange } from "./stand-activity"

// 照路线图的两个剧本在正式页面上走一遍，每一步都要有对应的界面和结果。
// 剧本文字在 roadmap-web/src/demo/roadmap/session-triggers/scenarios.ts，那边的步骤改了，这里跟着改

const group: Subscription = {
  id: "sub-product", name: "产品共创群", platform: "dingtalkdws", source: { type: "group", target: "cid-1" },
  mode: "transparent", send_policy: "approval", rules: "", execution_rules: "", reply_rules: "", enabled: true,
}
const mention: CCRule = { id: "mentions", stand_id: "review", folder: "产品共创群", state: "active", source: { kind: "conversation", ref: "sub-product" }, when: { trigger_scope: "others", trigger_keywords: ["{me}"] } }
const beforeMeeting: CCRule = { id: "prep", stand_id: "review", folder: "plugin-calendar", state: "active", source: { kind: "plugin", ref: "calendar:before_event" }, prompt: "核对评审安排和材料" }

/** 带状态的假后端。职责和后端一样取自工作指南（AGENTS.md）的第一行正文 */
function backend() {
  const files: Record<string, string> = {
    "评审 Stand/AGENTS.md": "# 评审 Stand\n\n准备评审材料，跟进评审事项。\n\n## 执行规则\n\n## 回复规则\n",
    "评审 Stand/MEMORY.md": "周杨通常先看结论，再看依据。\n",
    "USER.md": "林岚，产品经理。\n",
  }
  const stands: Omit<StandInfo, "cc_count" | "description">[] = [
    { id: "root", name: "root", path: "", parent_id: "" },
    { id: "review", name: "评审 Stand", path: "评审 Stand", parent_id: "root", character: "office" },
  ]
  let cc = [mention, beforeMeeting]
  const now = new Date().toISOString()
  const inbox = [{
    id: "round-1", revision: 1, subscription_id: "sub-product", subscription: "产品共创群", status: "sent", stand_id: "review", cc_id: "mentions",
    created_at: now, updated_at: now, sent_at: now, reply_draft: "今天 16:00 可以进入评审。",
    message: { id: "m-1", open_message_id: "om-1", sender: "周杨", content: "新版登录页可以评审了吗？" },
    source: group.source, mode: "transparent", send_policy: "approval",
  } as InboxItem]
  vi.spyOn(api, "get").mockImplementation(async (raw) => {
    const url = new URL(raw, "http://test")
    const path = url.searchParams.get("path") ?? ""
    switch (url.pathname) {
      case "/api/stands": return { stands: stands.map(stand => ({
        ...stand, cc_count: cc.filter(rule => rule.stand_id === stand.id).length,
        description: files[`${stand.path}/AGENTS.md`]?.split("\n").find(line => line && !line.startsWith("#")),
      })) }
      case "/api/cc": return { cc }
      case "/api/subscriptions": return [group]
      case "/api/inbox": return inbox
      case "/api/inbox/round-1": return inbox[0]
      case "/api/missions": return { records: [] }
      case "/api/continuations": return { entries: [] }
      case "/api/plugins": return { plugins: [{ id: "calendar", name: "日历", installed: true, enabled: true, triggers: [{ id: "before_event", name: "会议开始前" }] }] }
      case "/api/prompt-profiles": return { roles: [], risks: [], defaults: { role: "general", risk: "balanced" }, hard_boundaries: [] }
      case "/api/reaction-emojis": return { random_value: "random", emojis: [] }
      case "/api/tree/file": if (files[path] !== undefined) return { path, content: files[path], etag: '"v1"' }
    }
    throw new ApiError(404, `没有 ${raw}`)
  })
  vi.spyOn(api, "getWithMeta").mockResolvedValue({ etag: '"config-1"', body: { default_proxy_agent: "claude-main", default_execution_agent: "codex-work", agents: { "claude-main": { type: "claudecode" }, "codex-work": { type: "codex" } } } })
  // 写错接口的当场报错，不悄悄当成功
  vi.spyOn(api, "post").mockImplementation(async (path, body) => {
    if (path !== "/api/tree/nodes") throw new ApiError(404, `没有 ${path}`)
    const { name, agents } = body as { name: string; agents: string }
    files[`${name}/AGENTS.md`] = agents
    stands.push({ id: "weekly", name, path: name, parent_id: "root" })
    return { kind: "stand", name, path: name, id: "weekly", parent_id: "root" }
  })
  const patch = vi.spyOn(api, "patch").mockResolvedValue({})
  vi.spyOn(api, "put").mockImplementation(async (path, body) => {
    if (!path.startsWith("/api/cc/")) throw new ApiError(404, `没有 ${path}`)
    cc = [...cc, body as CCRule]
    return body
  })
  return { files, patch }
}

function mount(url: string) {
  const rootRoute = createRootRoute()
  const page = (path: string) => createRoute({ getParentRoute: () => rootRoute, path, component: StandsPage })
  const router = createRouter({
    routeTree: rootRoute.addChildren([
      ...["/stands", "/stands/$standId", "/stands/$standId/activity", "/stands/$standId/knowledge", "/stands/$standId/settings"].map(page),
      createRoute({ getParentRoute: () => rootRoute, path: "/subscriptions/$subscriptionId", component: () => <ConversationStandPanel subscription={group} /> }),
    ]),
    history: createMemoryHistory({ initialEntries: [url] }),
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  return { user: userEvent.setup(), go: (to: string) => act(() => router.navigate({ to })) }
}

const standList = async () => within(await screen.findByRole("navigation", { name: "Stand 列表" }))
const standPages = () => within(screen.getByRole("navigation", { name: "Stand 页面" }))

beforeEach(() => {
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
  useStandActivityRange.setState({ selection: { start: 0, end: 0 } })
  useStandView.setState({ lastStandId: null })
})
afterEach(() => { cleanup(); vi.restoreAllMocks() })

it("walks 认识和调教一个 Stand", async () => {
  backend()
  const { user } = mount("/stands")

  // Stand 一览：全局 Stand 单独一项，下面是专职 Stand 和今天的运行；热力图按天汇总
  const list = within(await screen.findByRole("region", { name: "Stand 活动列表" }))
  expect((await list.findAllByRole("link")).map(link => link.textContent)).toEqual([expect.stringMatching(/^全局 Stand/), expect.stringMatching(/^评审 Stand/)])
  await waitFor(() => expect(list.getByRole("link", { name: /评审 Stand/ })).toHaveTextContent("运行 1"))
  expect(screen.getByRole("button", { name: /（今天），运行 1 次/ })).toBeInTheDocument()

  // 评审 Stand 的概览：今天的数字，日历的会前准备和群里 @ 我的消息
  await user.click(list.getByRole("link", { name: /评审 Stand/ }))
  const following = within(await screen.findByRole("region", { name: /CC 给它的事/ }))
  await waitFor(() => expect(following.getAllByRole("link").map(link => link.textContent)).toEqual([
    expect.stringContaining("有人 @ 我时"), expect.stringMatching(/会议开始前.*日历插件/),
  ]))
  for (const label of ["运行", "待你处理", "产出"]) expect(screen.getByText(label, { selector: "dt" })).toBeInTheDocument()

  // 动态：选日期，点开一件看它怎么处理的
  await user.click(standPages().getByRole("link", { name: "动态" }))
  const runs = within(await screen.findByRole("list", { name: "运行记录" }))
  await user.click(runs.getByText("产品共创群"))
  expect(await runs.findByText("今天 16:00 可以进入评审。")).toBeInTheDocument()

  // 知识与技能：固定三份，打开就是工作指南，第一行是职责
  await user.click(standPages().getByRole("link", { name: "知识与技能" }))
  const files = within(await screen.findByRole("navigation", { name: "Stand 知识目录" }))
  expect(files.getAllByRole("button").map(button => button.textContent).slice(0, 3)).toEqual(["工作指南AGENTS.md", "长期记忆MEMORY.md", "关于你USER.md"])
  expect(files.queryByText(/SOUL|身份/)).not.toBeInTheDocument()
  const guide = within(await screen.findByRole("region", { name: "工作指南" }))
  expect((await guide.findByRole("heading", { name: "评审 Stand" })).nextElementSibling).toHaveTextContent("准备评审材料，跟进评审事项。")
  await user.click(files.getByRole("button", { name: /长期记忆/ }))
  expect(await screen.findByText("周杨通常先看结论，再看依据。")).toBeInTheDocument()
  await user.click(files.getByRole("button", { name: /关于你/ }))
  expect(await screen.findByText("林岚，产品经理。")).toBeInTheDocument()
  expect(screen.getByText("所有 Stand 共用")).toBeInTheDocument()

  // 配置：形象，处理和执行各用哪个 Agent；还没有按 Stand 的署名
  await user.click(standPages().getByRole("link", { name: "配置" }))
  const settings = within(await screen.findByRole("form", { name: "Stand 设置" }))
  expect(settings.getByRole("radio", { name: "办公" })).toBeChecked()
  for (const name of ["Proxy Agent", "Execution Agent"]) expect(settings.getByLabelText(name)).toBeInTheDocument()
  expect(settings.queryByText(/署名/)).not.toBeInTheDocument()
})

it("walks 新建一个 Stand", async () => {
  const { files, patch } = backend()
  const { user, go } = mount("/stands")

  // Stand 列表 → 新建：名称、职责、形象，模板可不选
  await user.click((await standList()).getByRole("button", { name: "新建 Stand" }))
  const dialog = within(await screen.findByRole("dialog", { name: "新建 Stand" }))
  expect(await dialog.findByRole("radio", { name: "空白" })).toBeChecked()
  await user.type(dialog.getByRole("textbox", { name: "名称" }), "周报 Stand")
  await user.type(dialog.getByRole("textbox", { name: "职责" }), "汇总群里的周报，整理成一页。")
  await user.click(dialog.getByRole("radio", { name: "记忆" }))
  await user.click(dialog.getByRole("button", { name: "创建" }))

  // 创建好了：职责写在工作指南第一行、显示在名字下面；还没有 CC
  const page = within(await screen.findByRole("article", { name: "周报 Stand" }))
  expect(patch).toHaveBeenCalledWith("/api/stands/weekly", { character: "memory" })
  expect(files["周报 Stand/AGENTS.md"]).toMatch(/^# 周报 Stand\n\n汇总群里的周报，整理成一页。\n/)
  expect(page.getByText("汇总群里的周报，整理成一页。")).toBeInTheDocument()
  expect(await page.findByText(noCcText)).toBeInTheDocument()

  // CC 给它：在产品共创群的 CC 面板里加一条，再回来就在列表里
  await go("/subscriptions/sub-product")
  await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
  await user.click(await screen.findByRole("radio", { name: "周报 Stand" }))
  await user.click(screen.getByRole("radio", { name: "包含关键词时" }))
  await user.type(screen.getByRole("textbox", { name: "关键词" }), "周报")
  await user.click(screen.getByRole("button", { name: "保存" }))
  await screen.findByRole("button", { name: /^包含关键词：周报/ })
  await go("/stands/weekly")
  const following = within(await screen.findByRole("region", { name: /CC 给它的事/ }))
  expect(await following.findByRole("link")).toHaveTextContent(/包含关键词：周报.*产品共创群/)
  expect(screen.queryByText(noCcText)).not.toBeInTheDocument()
})
