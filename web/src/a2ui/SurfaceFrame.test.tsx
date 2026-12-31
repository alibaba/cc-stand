import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, expect, it, vi } from "vitest"
import { SurfaceDock, SurfaceFrame } from "./SurfaceFrame"

afterEach(() => {
  cleanup()
  vi.useRealTimers()
})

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

const group = { name: "已最小化的界面" }
const tray = () => screen.getByRole("group", group)
const trayButton = (name: string) => within(tray()).getByRole("button", { name })

it("多张卡片可以同时最小化到对话底部，逐一恢复原位", () => {
  render(conversation("牌桌", "排期"))
  expect(tray()).toBeEmptyDOMElement()
  click("牌桌", "最小化")
  mode("牌桌", "minimized")
  expect(card("牌桌")).not.toBeVisible()
  expect(card("排期")).toBeVisible()
  expect(screen.getByRole("log").nextElementSibling).toContainElement(tray())
  click("排期", "最小化")
  for (const name of ["牌桌", "排期"]) {
    expect(trayButton("恢复 " + name)).toBeVisible()
    expect(trayButton("全屏 " + name)).toBeVisible()
  }
  fireEvent.click(trayButton("恢复 牌桌"))
  mode("牌桌", "inline")
  expect(card("牌桌")).toBeVisible()
  expect(within(tray()).queryByRole("button", { name: "恢复 牌桌" })).toBeNull()
  mode("排期", "minimized")
  fireEvent.click(trayButton("恢复 排期"))
  mode("排期", "inline")
  expect(tray()).toBeEmptyDOMElement()
})

it("最小化和全屏切换保留表单与 iframe，Esc 和退出按钮都回到进入前的模式", () => {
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
  click("牌桌", "最小化")
  check("minimized")
  fireEvent.click(trayButton("全屏 牌桌"))
  check("fullscreen")
  expect(card("牌桌")).toBeVisible()
  fireEvent.keyDown(document, { key: "Escape" })
  check("minimized")
  expect(card("牌桌")).not.toBeVisible()
  fireEvent.click(trayButton("全屏 牌桌"))
  click("牌桌", "退出全屏")
  check("minimized")
  fireEvent.click(trayButton("恢复 牌桌"))
  check("inline")
})

it("全屏工具栏自动收起后可以重新展开，分享和最小化仍可用", () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] })
  const share = vi.fn()
  render(<SurfaceDock role="log">
    <SurfaceFrame label="牌桌" heading={<span>牌桌</span>} actions={<button onClick={share}>分享</button>}>
      <p>入座</p>
    </SurfaceFrame>
  </SurfaceDock>)
  click("牌桌", "全屏")
  const handle = () => screen.getByLabelText("显示全屏工具栏")
  expect(handle()).toHaveAttribute("aria-expanded", "true")
  act(() => { vi.advanceTimersByTime(3000) })
  expect(handle()).toHaveAttribute("aria-expanded", "false")
  expect(screen.queryByRole("button", { name: "分享" })).toBeNull()
  click("牌桌", "显示全屏工具栏")
  expect(handle()).toHaveAttribute("aria-expanded", "true")
  expect(screen.getByRole("button", { name: "退出全屏" })).toBeVisible()
  click("牌桌", "分享")
  expect(share).toHaveBeenCalledOnce()
  click("牌桌", "最小化")
  mode("牌桌", "minimized")
  expect(trayButton("恢复 牌桌")).toBeVisible()
})

it("不同对话的最小化列表相互独立", () => {
  render(<>{conversation("牌桌")}{conversation("白板")}</>)
  click("牌桌", "最小化")
  click("白板", "最小化")
  const [first, second] = screen.getAllByRole("group", group)
  expect(within(second).queryByRole("button", { name: "恢复 牌桌" })).toBeNull()
  fireEvent.click(within(first).getByRole("button", { name: "恢复 牌桌" }))
  expect(first).toBeEmptyDOMElement()
  mode("白板", "minimized")
  expect(within(second).getByRole("button", { name: "恢复 白板" })).toBeVisible()
})

it("移除卡片后同步清理最小化入口，移除最后一张时收起底栏", () => {
  const { rerender } = render(conversation("牌桌", "排期"))
  click("牌桌", "最小化")
  click("排期", "最小化")
  rerender(conversation("排期"))
  expect(within(tray()).queryByRole("button", { name: "恢复 牌桌" })).toBeNull()
  expect(trayButton("恢复 排期")).toBeVisible()
  rerender(conversation())
  expect(tray()).toBeEmptyDOMElement()
  rerender(conversation("牌桌"))
  mode("牌桌", "inline")
})

it("独立打开的卡片只能全屏，Esc 退回原位", () => {
  render(<SurfaceFrame label="牌桌" heading={<span>牌桌</span>}><p>入座</p></SurfaceFrame>)
  expect(screen.queryByRole("button", { name: "最小化" })).toBeNull()
  click("牌桌", "全屏")
  mode("牌桌", "fullscreen")
  fireEvent.keyDown(document, { key: "Escape" })
  mode("牌桌", "inline")
})

it("长对话恢复时只在消息列表内定位原卡", async () => {
  render(conversation("排期"))
  const log = screen.getByRole("log")
  log.scrollTop = 1000
  log.getBoundingClientRect = () => new DOMRect(0, 128, 760, 500)
  card("排期").getBoundingClientRect = () => new DOMRect(0, 640, 760, 300)
  click("排期", "最小化")
  fireEvent.click(trayButton("恢复 排期"))
  await waitFor(() => expect(log.scrollTop).toBe(1504))
  expect(document.documentElement.scrollTop).toBe(0)
})
