import { cleanup, fireEvent, render } from "@testing-library/react"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { demoPlayer } from "./controller"
import { DemoCoachmark } from "./DemoCoachmark"

beforeEach(() => {
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} })
  demoPlayer.play()
  render(<DemoCoachmark en={false} />)
})

afterEach(() => {
  cleanup()
  demoPlayer.pause()
  vi.unstubAllGlobals()
})

function pointer(type: string, pointerType: string, target = document.body) {
  fireEvent(target, Object.assign(new Event(type, { bubbles: true }), { pointerType }))
}

it("滑动取消触摸时保留播放和引导，轻触画面才退出引导", () => {
  pointer("pointerdown", "touch")
  pointer("pointercancel", "touch")
  expect(demoPlayer.getSnapshot()).toMatchObject({ playing: true, exploring: false })
  pointer("pointerdown", "touch")
  pointer("pointerup", "touch")
  expect(demoPlayer.getSnapshot()).toMatchObject({ playing: false, exploring: true })
})

it("轻触播放栏不会触发画面探索", () => {
  const { getByRole } = render(<button className="demo-director">播放</button>)
  const button = getByRole("button")
  pointer("pointerdown", "touch", button)
  pointer("pointerup", "touch", button)
  expect(demoPlayer.getSnapshot()).toMatchObject({ playing: true, exploring: false })
})

it.each(["mouse", "pen"])("%s 按下时直接退出引导", type => {
  pointer("pointerdown", type)
  expect(demoPlayer.getSnapshot()).toMatchObject({ playing: false, exploring: true })
})
