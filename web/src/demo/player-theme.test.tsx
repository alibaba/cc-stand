import { act, fireEvent, screen } from "@testing-library/react"
import ReactDOM from "react-dom/client"
import { afterEach, expect, it, vi } from "vitest"

vi.mock("./DemoCoachmark", () => ({ DemoCoachmark: () => null }))
vi.mock("./DemoDocument", () => ({ DemoDocument: () => null }))

let root: ReactDOM.Root

async function openDemo(query: string, preference = "light") {
  vi.resetModules()
  localStorage.setItem("cc-stand-theme", preference)
  history.replaceState(null, "", "/help.html" + query)
  vi.doMock("@/app", async () => {
    const { ThemeToggle } = await import("@/components/layout/theme-toggle")
    const { TooltipProvider } = await import("@/components/ui/tooltip")
    return {
      App: () => <TooltipProvider><ThemeToggle /></TooltipProvider>,
      createAppRouter: () => ({ subscribe: vi.fn() }),
    }
  })
  root = ReactDOM.createRoot(document.body.appendChild(document.createElement("div")))
  vi.spyOn(ReactDOM, "createRoot").mockReturnValueOnce(root)
  await act(async () => { await import("./main") })
}

afterEach(() => {
  act(() => root.unmount())
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  vi.doUnmock("@/app")
  document.body.replaceChildren()
  document.documentElement.classList.remove("dark")
  localStorage.removeItem("cc-stand-theme")
  history.replaceState(null, "", "/")
})

function sendTheme(source: Window, theme: string, origin = location.origin) {
  fireEvent(window, new MessageEvent("message", {
    source, origin, data: { type: "cc-stand-demo-theme", theme },
  }))
}

function nextSceneTheme() {
  fireEvent.click(screen.getByRole("button", { name: "播放列表" }))
  const step = document.querySelector<HTMLAnchorElement>('a[href^="?player=code-review&step=0"]')!
  return new URL(step.href).searchParams.get("theme")
}

it.each([
  ["?player=routine-reply&theme=dark", "light", "dark"],
  ["?player=routine-reply&theme=light", "dark", "light"],
  ["?player=routine-reply", "dark", "dark"],
  ["?doc=getting-started&theme=dark", "light", "light"],
])("演示初始主题只作用于当前播放器 %s", async (query, preference, theme) => {
  await openDemo(query, preference)
  expect(document.documentElement.classList.contains("dark")).toBe(theme === "dark")
  expect(localStorage.getItem("cc-stand-theme")).toBe(preference)
})

it("独立演示忽略自身消息，切换原生主题后沿用到其他剧本", async () => {
  await openDemo("?player=routine-reply&theme=dark", "system")
  sendTheme(window, "light")
  expect(document.documentElement).toHaveClass("dark")
  fireEvent.click(screen.getByRole("radio", { name: "浅色主题" }))
  expect(document.documentElement).not.toHaveClass("dark")
  expect(nextSceneTheme()).toBe("light")
  expect(localStorage.getItem("cc-stand-theme")).toBe("system")
})

it("只响应同源父页的明暗主题，不重置正在播放的步骤", async () => {
  const parent = document.body.appendChild(document.createElement("iframe")).contentWindow!
  vi.stubGlobal("parent", parent)
  await openDemo("?player=routine-reply&step=2&autoplay&theme=light")
  const { demoPlayer } = await import("./controller")
  const snapshot = demoPlayer.getSnapshot()
  expect(snapshot).toMatchObject({ stepIndex: 2, playing: true })
  sendTheme(window, "dark")
  sendTheme(parent, "dark", "https://other.example")
  sendTheme(parent, "system")
  expect(screen.getByRole("radio", { name: "浅色主题" })).toHaveAttribute("aria-checked", "true")
  sendTheme(parent, "dark")
  expect(document.documentElement).toHaveClass("dark")
  expect(screen.getByRole("radio", { name: "暗色主题" })).toHaveAttribute("aria-checked", "true")
  expect(demoPlayer.getSnapshot()).toBe(snapshot)
  expect(nextSceneTheme()).toBe("dark")
  expect(localStorage.getItem("cc-stand-theme")).toBe("light")
})
