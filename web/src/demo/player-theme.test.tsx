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
  const container = document.body.appendChild(document.createElement("div"))
  container.id = "root"
  root = ReactDOM.createRoot(container)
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
  localStorage.removeItem("cc-stand-nav")
  localStorage.removeItem("cc-stand-demo-nav")
  localStorage.removeItem("cc-stand-process")
  localStorage.removeItem("cc-stand-demo-process")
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

it("官网演示在宽屏展开左导航，缩窄后改用顶栏，不改真实工作台偏好", async () => {
  const nav = JSON.stringify({ state: { rail: false, wide: false }, version: 0 })
  const process = JSON.stringify({ state: { expanded: true }, version: 0 })
  localStorage.setItem("cc-stand-nav", nav)
  localStorage.setItem("cc-stand-process", process)
  const screen = Object.assign(new EventTarget(), { matches: true })
  vi.stubGlobal("matchMedia", () => screen)
  await openDemo("?player=registration&nav=wide")
  const { useNavLayout } = await import("@/stand/stands")
  expect(useNavLayout.getState()).toMatchObject({ rail: true, wide: true })
  screen.matches = false
  screen.dispatchEvent(new Event("change"))
  expect(useNavLayout.getState()).toMatchObject({ rail: false, wide: false })
  expect(localStorage.getItem("cc-stand-nav")).toBe(nav)
  expect(localStorage.getItem("cc-stand-process")).toBe(process)
})

it.each([true, false])("仅官网嵌入播放列表隐藏登录页评审，嵌入=%s", async (embedded) => {
  vi.stubGlobal("matchMedia", () => Object.assign(new EventTarget(), { matches: true }))
  if (embedded) vi.stubGlobal("parent", document.body.appendChild(document.createElement("iframe")).contentWindow!)
  const messages = vi.spyOn(window.parent, "postMessage")
  await openDemo("?player=steer-reply&nav=wide&tab=scene&playlist=external")
  if (embedded) {
    expect(screen.queryByRole("button", { name: "播放列表" })).toBeNull()
    expect(screen.queryByRole("navigation", { name: "播放列表" })).toBeNull()
    const playlist = messages.mock.calls.find(([data]) => data.type === "demo-playlist")?.[0]
    expect(playlist.current).toBe("steer-reply")
    expect(playlist.scenes).toHaveLength(6)
    expect(playlist.scenes[0]).toEqual({ id: "steer-reply", label: "第三类气泡", labelEn: "Third Bubble" })
    expect(playlist.scenes).not.toContainEqual(expect.objectContaining({ id: "routine-reply" }))
  } else {
    fireEvent.click(screen.getByRole("button", { name: "播放列表" }))
    expect(document.querySelector('a[href^="?player=registration&step=0"]')).not.toBeNull()
    expect(document.querySelector('a[href^="?player=routine-reply&step=0"]')).not.toBeNull()
  }
})

it.each(["registration", "code-review&autoplay"])("官网宽屏演示默认收起播放栏，可手动展开和收起 %s", async (scene) => {
  vi.stubGlobal("innerWidth", 1035)
  vi.stubGlobal("parent", document.body.appendChild(document.createElement("iframe")).contentWindow!)
  await openDemo(`?player=${scene}&playlist=external`)
  fireEvent.click(screen.getByRole("button", { name: "展开导演台" }))
  expect(screen.getByRole("button", { name: "下一步" })).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "收起播放栏" }))
  expect(screen.getByRole("button", { name: "展开导演台" })).toBeVisible()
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

it("首页滚动按帧切换，放大后可播放、暂停和重播，退回后恢复原来的剧本和进度", async () => {
  const parent = document.body.appendChild(document.createElement("iframe")).contentWindow!
  vi.stubGlobal("parent", parent)
  const messages = vi.spyOn(parent, "postMessage")
  await openDemo("?player=personal-todo&step=2&playlist=external")
  const { demoPlayer } = await import("./controller")
  const { stepDuration } = await import("./player")
  const previous = demoPlayer.getSnapshot()
  function move(index: number | null, origin = location.origin) {
    fireEvent(window, new MessageEvent("message", {
      source: parent, origin, data: { type: "demo-concept", index },
    }))
  }
  move(3, "https://other.example")
  expect(demoPlayer.getSnapshot()).toBe(previous)
  const { concepts } = await import("./concepts")
  for (const index of [0, 4, 2, 1, 3, 5]) {
    move(index)
    const { script, intro } = concepts[index]
    expect(demoPlayer.getSnapshot()).toMatchObject({ script, stepIndex: intro, intro: true, playing: false })
  }
  const duration = stepDuration(demoPlayer.getSnapshot().script)
  vi.useFakeTimers()
  try {
    messages.mockClear()
    fireEvent.click(screen.getByRole("button", { name: "播放" }))
    expect(demoPlayer.getSnapshot()).toMatchObject({ stepIndex: 0, intro: false, playing: true })
    act(() => { vi.advanceTimersByTime(duration) })
    fireEvent.click(screen.getByRole("button", { name: "暂停" }))
    act(() => { vi.advanceTimersByTime(duration) })
    expect(demoPlayer.getSnapshot()).toMatchObject({ stepIndex: 1, playing: false })
    fireEvent.click(screen.getByRole("button", { name: "播放" }))
    act(() => { vi.advanceTimersByTime(duration * 4) })
    fireEvent.click(screen.getByRole("button", { name: "重新播放" }))
    expect(demoPlayer.getSnapshot()).toMatchObject({ stepIndex: 0, playing: true })
    expect(messages).not.toHaveBeenCalled()
    move(null)
    act(() => { vi.advanceTimersByTime(duration) })
  } finally {
    vi.useRealTimers()
  }
  expect(demoPlayer.getSnapshot()).toEqual(previous)
  expect(screen.getByRole("button", { name: "展开导演台" })).toBeVisible()
})
