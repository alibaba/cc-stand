import { cleanup, fireEvent, render, screen, within } from "@testing-library/react"
import { afterEach, expect, it } from "vitest"
import { SurfaceDock, SurfaceFrame } from "./SurfaceFrame"

afterEach(cleanup)

function conversation(...labels: string[]) {
  return <SurfaceDock role="log">
    {labels.map(label => <SurfaceFrame key={label} label={label} heading={<span>{label}</span>}>
      <input aria-label={label + "备注"} />
      <iframe title={label + "应用"} />
    </SurfaceFrame>)}
  </SurfaceDock>
}

const card = (label: string) => screen.getByLabelText(label, { selector: "section" })
const click = (label: string, name: string) => fireEvent.click(within(card(label)).getByRole("button", { name }))
const mode = (label: string, expected: string) => expect(card(label)).toHaveAttribute("data-surface-mode", expected)

it("同一对话只停靠一张卡，换卡和取消停靠不影响另一对话", () => {
  render(<>{conversation("牌桌", "排期")}{conversation("白板")}</>)
  click("白板", "停靠到对话顶部")
  click("牌桌", "停靠到对话顶部")
  mode("牌桌", "docked")
  mode("排期", "inline")
  mode("白板", "docked")

  click("排期", "停靠到对话顶部")
  mode("牌桌", "inline")
  mode("排期", "docked")
  mode("白板", "docked")
  click("排期", "取消停靠")
  mode("排期", "inline")
  mode("白板", "docked")
})

it("从原位或停靠进入全屏，Esc 和退出按钮都恢复进入前的位置，输入和 iframe 保持不变", () => {
  render(conversation("牌桌"))
  const input = screen.getByLabelText("牌桌备注")
  const frame = screen.getByTitle("牌桌应用") as HTMLIFrameElement
  const app = frame.contentWindow
  expect(app).not.toBeNull()
  fireEvent.change(input, { target: { value: "下一局" } })
  function check(position: string) {
    mode("牌桌", position)
    expect(screen.getByLabelText("牌桌备注")).toBe(input)
    expect(input).toHaveValue("下一局")
    expect(screen.getByTitle("牌桌应用")).toBe(frame)
    expect(frame.contentWindow).toBe(app)
  }

  click("牌桌", "全屏")
  check("fullscreen")
  fireEvent.keyDown(document, { key: "Escape" })
  check("inline")
  click("牌桌", "停靠到对话顶部")
  check("docked")
  click("牌桌", "全屏")
  check("fullscreen")
  fireEvent.keyDown(document, { key: "Escape" })
  check("docked")
  click("牌桌", "全屏")
  click("牌桌", "退出全屏")
  check("docked")
  click("牌桌", "取消停靠")
  check("inline")
})

it("撤下已停靠的卡片会释放位置，重新加入时回到原位", () => {
  const { rerender } = render(conversation("牌桌", "排期"))
  click("牌桌", "停靠到对话顶部")
  expect(screen.getByRole("separator", { name: "调整停靠高度" })).toBeVisible()
  rerender(conversation("排期"))
  expect(screen.queryByRole("separator")).toBeNull()
  expect(screen.queryByLabelText("牌桌", { selector: "section" })).toBeNull()
  mode("排期", "inline")
  rerender(conversation("牌桌", "排期"))
  mode("牌桌", "inline")
  click("排期", "停靠到对话顶部")
  mode("排期", "docked")
  rerender(conversation("排期"))
  expect(screen.getByRole("separator")).toBeVisible()
  rerender(conversation())
  expect(screen.queryByRole("separator")).toBeNull()
})

it("停靠高度支持键盘调整，达到上下限后停止，双击恢复默认值", () => {
  render(conversation("牌桌"))
  click("牌桌", "停靠到对话顶部")
  const handle = screen.getByRole("separator", { name: "调整停靠高度" })
  expect(handle).toHaveAttribute("aria-valuenow", "60")
  for (let i = 0; i < 8; i++) fireEvent.keyDown(handle, { key: "ArrowUp" })
  expect(handle).toHaveAttribute("aria-valuenow", "25")
  for (let i = 0; i < 11; i++) fireEvent.keyDown(handle, { key: "ArrowDown" })
  expect(handle).toHaveAttribute("aria-valuenow", "75")
  fireEvent.doubleClick(handle)
  expect(handle).toHaveAttribute("aria-valuenow", "60")
})

it("独立打开的卡片只能全屏，Esc 退回原位", () => {
  render(<SurfaceFrame label="牌桌" heading={<span>牌桌</span>}><p>入座</p></SurfaceFrame>)
  expect(screen.queryByRole("button", { name: "停靠到对话顶部" })).toBeNull()
  click("牌桌", "全屏")
  mode("牌桌", "fullscreen")
  fireEvent.keyDown(document, { key: "Escape" })
  mode("牌桌", "inline")
})
