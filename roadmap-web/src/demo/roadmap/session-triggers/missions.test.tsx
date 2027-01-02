import { useState } from "react"
import { cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from "@tanstack/react-router"
import { missionAttention } from "@/lib/mission"
import type { MissionRecord } from "@/types/api"
import { MissionDetail } from "@/components/missions/mission-panel"
import { getDemoState } from "../../store"
import { roadmapScripts } from "../index"
import { ConversationStandPanel } from "./ConversationStandControl"
import { handleRoadmapRequest, roadmapDb, seedDb } from "./backend"
import { missionAction, missionDetail, trackingMissionId } from "./missions"
import { groupId } from "./scenario"

// 页面读写都由 mock 后端回答：演示模式，和播放器里一样
vi.mock("../../transport", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../transport")>()
  return { ...actual, isDemoMode: true, demoAwareFetch: actual.demoFetch }
})

const script = roadmapScripts.find(({ id }) => id === "long-running")!
const tracking = () => getDemoState().missions.find(({ id }) => id === trackingMissionId)!
const view = () => missionDetail(tracking())
const act = (op: string, body: Record<string, unknown> = {}) => missionAction(tracking(), op, body)
const pending = () => (handleRoadmapRequest("GET", "/api/roadmap/activity", new URLSearchParams({ subscription_id: groupId }), {})!.data as { entries: { id: string; status: string; detail?: string }[] })
  .entries.find(({ id }) => id === `mission-${trackingMissionId}`)!

beforeEach(() => {
  window.history.replaceState(null, "", "/help/demo?player=long-running")
  roadmapDb.setState(seedDb())
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} })
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
})
afterEach(() => { cleanup(); vi.unstubAllGlobals(); vi.restoreAllMocks() })

it("剧本每一步说的，和现算出来的状态对得上", () => {
  const expected: [follow: boolean, status: string, attention: string[]][] = [
    [false, "following", []],
    [true, "following", []],
    [true, "waiting", []],
    [true, "waiting", ["no_progress"]],
    [true, "following", ["end_proposed"]],
    [true, "following", ["unconfirmed"]],
    [true, "following", []],
  ]
  expect(script.steps).toHaveLength(expected.length)
  expected.forEach(([follow, status, attention], step) => {
    script.apply(step)
    const { record, ledger } = view()
    expect([!!record.follow, record.work?.status, missionAttention(record)], `第 ${step + 1} 步`).toEqual([follow, status, attention])
    expect(ledger.map(({ seq }) => seq)).toEqual(ledger.map((_, index) => index + 1))
    expect([...ledger].sort((a, b) => a.created_at.localeCompare(b.created_at))).toEqual(ledger)
    expect(pending().status).toBe(attention.length ? "pending" : "active")
  })
})

it("本人的操作照正式后端的规则生效", () => {
  script.apply(4)
  const proposal = view().record.work!.stopped![0].entry!.seq
  expect(act("decline-end", { seq: proposal + 1 }).status).toBe(409)
  act("decline-end", { seq: proposal })
  expect(missionAttention(view().record)).toEqual([])
  act("expect", { text: "回签", wait_for: { who: "external" } })
  expect(view().record.work?.waiting).toMatchObject([{ who: "external", text: "回签" }])
  act("archive")
  expect(view().record).toMatchObject({ follow: undefined, work: { status: "ended" } })
  expect(act("note", { text: "晚了" })).toMatchObject({ status: 409, data: { error: "mission_archived" } })
  act("reopen")
  expect(view().record.follow).toBeUndefined() // 重新打开不恢复长期跟进
  script.apply(5)
  expect(act("confirm-stand", { stand_id: "review" }).status).toBe(409) // 看到的不是现在这个
  act("confirm-stand", { stand_id: "research" })
  expect(missionAttention(view().record)).toEqual([])
})

function Panel() {
  const [client] = useState(() => new QueryClient({ defaultOptions: { queries: { retry: false } } }))
  return <QueryClientProvider client={client}>
    <ConversationStandPanel subscription={getDemoState().subscriptions.find(({ id }) => id === groupId)!} />
    <MissionDetail id={trackingMissionId} subscriptionId={groupId} />
  </QueryClientProvider>
}
async function mount() {
  const router = createRouter({ routeTree: createRootRoute({ component: Panel }), history: createMemoryHistory() })
  render(<RouterProvider router={router} />)
  await router.load()
  return userEvent.setup()
}
const change = async (user: ReturnType<typeof userEvent.setup>) => {
  await user.click(await screen.findByRole("button", { name: /交给评审 Stand/ }))
  await user.click(await screen.findByRole("radio", { name: "资料 Stand" }))
  await user.click(screen.getByRole("button", { name: "保存" }))
  return within(await screen.findByRole("dialog", { name: "换给 资料 Stand" }))
}

it("在 CC 里换 Stand：默认先停，回到事项里确认", async () => {
  script.apply(2)
  const user = await mount()
  const dialog = await change(user)
  expect(dialog.getByRole("checkbox")).not.toBeChecked()
  await user.click(dialog.getByRole("button", { name: "换给它" }))
  await user.click(await screen.findByRole("button", { name: "由 资料 Stand 接着跟" }))
  await waitFor(() => expect(screen.queryByRole("region", { name: "等你定" })).not.toBeInTheDocument())
  expect(view().record.assignment).toMatchObject({ state: "active", confirmed_stand_id: "research" } satisfies MissionRecord["assignment"])
})

it("换的时候勾上，换好就接着跟", async () => {
  script.apply(2)
  const user = await mount()
  const dialog = await change(user)
  await user.click(dialog.getByRole("checkbox"))
  await user.click(dialog.getByRole("button", { name: "换给它" }))
  await waitFor(() => expect(view().record.assignment).toMatchObject({ state: "active", stand_id: "research" }))
})
