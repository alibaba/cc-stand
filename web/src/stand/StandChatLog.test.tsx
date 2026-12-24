import { render, screen } from "@testing-library/react"
import { expect, it, vi } from "vitest"
import type { InboxItem } from "@/types/api"
import { StandChatLog } from "./StandChatLog"

vi.mock("./RoundBubble", () => ({ RoundBubble: () => <div>处理记录</div> }))

it("只在目标轮显示本人补充，排队输入单独标明状态", () => {
  const stand = { id: "review", name: "评审", path: "", parentId: "", description: "", ccCount: 0 }
  const source = {
    id: "source", created_at: new Date().toISOString(), status: "superseded", steered_to: "active",
    instructions: [{ content: "只看第二节", owner_authored: true }],
  } as InboxItem
  render(<StandChatLog stand={stand} items={[
    { ...source, id: "active", status: "processing", steered_to: undefined },
    source,
    { ...source, id: "queued", status: "queued", steered_to: undefined, instructions: [{ content: "再看附录" }] },
  ]} />)
  expect(screen.getByText("只看第二节")).toHaveTextContent("我：只看第二节")
  expect(screen.getByText("再看附录")).toBeVisible()
  expect(screen.getByText("排队中")).toBeVisible()
  expect(screen.getAllByText("处理记录")).toHaveLength(1)
})
