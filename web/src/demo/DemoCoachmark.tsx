import * as React from "react"
import { X } from "lucide-react"
import { demoPlayer, settingsPanel, settingsTargets, showConversationSettings } from "./controller"

const styles = `
@media (max-width: 1099px) {
  body:has(.demo-coachmark) main > div:has(aside[aria-label="对话侧栏"]) > aside:first-child { display:none }
}
main .shrink-0:has(button[aria-label="直发对方"]) { margin-bottom: var(--demo-controls-space, 0px); }
.demo-focus-outline {
  position: fixed; z-index: 8500; pointer-events: none; border: 2px solid #60a5fa;
  border-radius: 10px; box-shadow: 0 0 0 4px #bfdbfe45, 0 0 0 150vmax rgb(15 23 42 / 32%);
}
.demo-coachmark {
  position: fixed; z-index: 8501; width: max-content; max-width: min(304px, calc(100vw - 24px)); padding: 12px 15px; pointer-events: auto;
  background: #fff; color: #0f172a; border-radius: 14px; box-shadow: 0 8px 36px #0f172a26,0 1px 4px #0f172a14;
}
.demo-coachmark::before {
  content: ""; position: absolute; width: 14px; height: 14px; background: inherit;
  transform: translate(-50%,-50%) rotate(45deg); left: var(--arrow-x); top: var(--arrow-y);
}
@media (prefers-reduced-motion: no-preference) {
  .demo-focus-outline, .demo-coachmark { transition: left .18s ease, top .18s ease, width .18s ease, height .18s ease }
}
@media (max-height: 540px), (max-width: 760px) {
  .demo-coachmark { padding: 10px 13px; }
}
`

function positionTip(box: DOMRect, card: HTMLElement) {
  const gap = 18
  const edge = 12
  const width = card.offsetWidth
  const height = card.offsetHeight
  const controls = document.querySelector(".demo-director")?.getBoundingClientRect()
  const bottom = (controls?.top ?? innerHeight) - edge
  const centerX = box.left + box.width / 2
  const centerY = box.top + box.height / 2
  const clamp = (n: number, max: number, min = edge) => Math.max(min, Math.min(max, n))
  const rightRoom = innerWidth - box.right
  const sideSpace = Math.max(rightRoom, box.left)
  const fitsSide = sideSpace >= width + gap + edge && box.top < bottom - 20
  let left, top, arrowX, arrowY
  if (fitsSide) {
    const right = rightRoom > box.left
    left = right ? box.right + gap : box.left - gap - width
    top = clamp(centerY - height / 2, bottom - height)
    arrowX = right ? 0 : width
    arrowY = clamp(centerY - top, height - 20, 20)
  } else {
    const below = bottom - box.bottom > box.top - edge
    const input = card.hasAttribute("data-compose") && findComposer()
    left = clamp(centerX - width / 2, innerWidth - edge - width)
    top = clamp(below ? box.bottom + gap : (input ? input.getBoundingClientRect().top : box.top) - gap - height, bottom - height)
    arrowX = clamp(centerX - left, width - 20, 20)
    arrowY = below ? 0 : height
  }
  card.style.left = left + "px"
  card.style.top = top + "px"
  card.style.setProperty("--arrow-x", arrowX + "px")
  card.style.setProperty("--arrow-y", arrowY + "px")
}

// 只有一条回复的轮次是精简气泡：正文点一下就能改，旁边是「发送」。
const bubble = 'article[aria-label="Agent 处理气泡"]'
const targets: Record<string, string> = {
  subscription: 'aside [data-subscription-id="sub-zhou"]',
  sendPolicy: `${settingsPanel} [aria-label="发送策略"]`,
  incoming: "[data-message-id]",
  agentButton: 'main button[aria-label="交给 Stand"]',
  directButton: 'main button[aria-label="直发对方"]',
  reply: `${bubble} button[title="点击修改"]`,
  send: `${bubble} button`,
  receipt: bubble,
  todoCreate: '[aria-label="整组行动方案"] ol > li:first-child',
  todoDone: '[aria-label="整组行动方案"] ol > li:first-child',
  agent: `${bubble}, article[aria-label="Agent 对你说"]`,
  instruction: '[aria-label="给 Agent 的消息"]',
  edit: `${bubble} textarea[aria-label="草稿"]`,
  mine: '[aria-label="对话时间线"] li > .items-end > .bg-primary-soft',
  plan: `${bubble}, [aria-label="整组行动方案"]`,
  scope: `${settingsPanel} [aria-label="触发范围"]`,
  keywords: `${settingsPanel} input[placeholder*="{me}"]`,
  rules: `${settingsPanel} #sub-execution-rules-edit`,
  role: `${settingsPanel} [aria-label="Agent 角色"]`,
}

function findTarget(focus: string) {
  const found = Array.from(document.querySelectorAll(targets[focus]))
  // 「发送」没有单独的标签，按按钮文字找。
  return (focus === "send" ? found.filter(button => button.textContent === "发送") : found).at(-1)
}

// 输入框没有固定的 id，按它的标签「交给 Stand 或直发」找。
function findComposer() {
  return Array.from(document.querySelectorAll<HTMLTextAreaElement>("main textarea"))
    .find(input => input.labels[0]?.textContent?.includes("直发")) ?? null
}

function currentTarget(route: string, focus?: string): Element | null {
  if (focus) {
    const target = findTarget(focus)
    if (target?.getClientRects().length) return target
    if (settingsTargets.has(focus)) return document.querySelector('main button[aria-label="会话菜单"]')
    return Array.from(document.querySelectorAll(targets.agent)).at(-1) ?? null
  }
  if (route === "/") return document.querySelector('aside [data-subscription-id="sub-zhou"]')
  if (route.startsWith("/runtime")) return document.querySelector('main [role="log"]')
  return document.querySelector(bubble)
}

function fillText(input: HTMLTextAreaElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!
  setter.call(input, value)
  input.dispatchEvent(new Event("input", { bubbles: true }))
}

// scrollIntoView 会连同外层文档一起滚动。引导只滚动控件所在的面板。
function revealTarget(target: Element, alignEnd: boolean) {
  const panel = target.closest(".overflow-y-auto")
  if (!panel) return
  const box = target.getBoundingClientRect()
  const viewport = panel.getBoundingClientRect()
  const offset = alignEnd
    ? box.bottom - viewport.bottom
    : box.top - viewport.top + (box.height - viewport.height) / 2
  panel.scrollTop += offset
}

export function DemoCoachmark() {
  const { script, stepIndex, exploring } = React.useSyncExternalStore(demoPlayer.subscribe, demoPlayer.getSnapshot)
  const card = React.useRef<HTMLElement>(null)
  const [rect, setRect] = React.useState<DOMRect | null>(null)
  const step = script.steps[stepIndex]
  React.useLayoutEffect(() => {
    const node = card.current
    if (!node || !rect) return
    const controls = document.querySelector(".demo-director")
    const update = () => positionTip(rect, node)
    update()
    const observer = new ResizeObserver(update)
    observer.observe(node)
    if (controls) observer.observe(controls)
    return () => observer.disconnect()
  }, [rect, step, exploring])

  React.useEffect(() => {
    if (exploring) return
    let target: Element | null = null
    let frame = 0
    const measure = () => {
      cancelAnimationFrame(frame)
      frame = requestAnimationFrame(() => {
        if (!target) return setRect(null)
        const box = target.getBoundingClientRect()
        const viewport = target.closest(".overflow-y-auto")?.getBoundingClientRect()
        const top = Math.max(box.top, viewport?.top ?? 0)
        const bottom = Math.min(box.bottom, viewport?.bottom ?? innerHeight)
        setRect(bottom > top ? new DOMRect(box.left, top, box.width, bottom - top) : null)
      })
    }
    // 输入步骤给底部控制栏留位，展开和收起时同步更新按钮高亮。
    const controls = step.compose && document.querySelector(".demo-director")
    const reserveSpace = () => {
      if (!controls) return
      const space = innerHeight - controls.getBoundingClientRect().top
      document.body.style.setProperty("--demo-controls-space", `${space}px`)
      measure()
    }
    const controlResize = controls ? new ResizeObserver(reserveSpace) : null
    if (controls) controlResize?.observe(controls)
    const resize = new ResizeObserver(measure)
    let settingsReady = false
    let openedAdvanced: HTMLButtonElement | undefined
    let editorOpened = false
    let editor: HTMLTextAreaElement | undefined
    let composer: HTMLTextAreaElement | null = null
    const update = () => {
      // 每一步只摆好一次「设置」页，之后不再反复打开：窄屏下它是浮层，点播放栏会把它收起。
      if (!settingsReady) settingsReady = showConversationSettings(settingsTargets.has(step.focus ?? ""))
      if (step.focus === "subscription") {
        document.querySelector<HTMLButtonElement>('button[aria-controls="workbench-subscriptions"][aria-expanded="false"]')?.click()
      }
      if (step.focus === "role" && !openedAdvanced?.isConnected) {
        const advanced = Array.from(document.querySelectorAll<HTMLButtonElement>(`${settingsPanel} button[aria-expanded="false"]`))
          .find(button => button.textContent?.trim() === "高级配置" && button.offsetWidth)
        if (advanced) {
          openedAdvanced = advanced
          advanced.click()
        }
      }
      if (step.focus === "edit" && !editorOpened) {
        const reply = findTarget("reply") as HTMLButtonElement | undefined
        if (reply && reply.textContent === step.draft) {
          editorOpened = true
          reply.click()
        }
      }
      // 气泡记着打开前的草稿，这一步补充的内容由引导填进编辑框。
      if (editorOpened && !editor?.isConnected) {
        editor = findTarget("edit") as HTMLTextAreaElement | undefined
        if (editor) fillText(editor, step.draft!)
      }
      if (step.compose && !composer?.isConnected) {
        composer = findComposer()
        if (composer) fillText(composer, step.compose)
      }
      const next = currentTarget(step.route, step.focus)
      if (target !== next) {
        resize.disconnect()
        target = next
        if (target) {
          revealTarget(target, step.focus === "plan")
          resize.observe(target)
        }
      }
      measure()
    }
    // 窄屏下对话侧栏是挂在 body 上的浮层，不在 main 里。
    const observer = new MutationObserver(update)
    observer.observe(document.body, { childList: true, subtree: true })
    const timer = setTimeout(update, 300)
    window.addEventListener("resize", update)
    window.addEventListener("scroll", measure, true)
    return () => {
      observer.disconnect()
      resize.disconnect()
      controlResize?.disconnect()
      document.body.style.removeProperty("--demo-controls-space")
      if (composer?.isConnected && composer.value === step.compose) fillText(composer, "")
      if (editorOpened && !demoPlayer.getSnapshot().exploring) {
        const form = document.querySelector(targets.edit)?.closest("form")
        Array.from(form?.querySelectorAll("button") ?? []).find(button => button.textContent === "取消")?.click()
      }
      clearTimeout(timer)
      cancelAnimationFrame(frame)
      window.removeEventListener("resize", update)
      window.removeEventListener("scroll", measure, true)
    }
  }, [step, stepIndex, exploring])

  React.useEffect(() => {
    if (exploring) return
    const onPointerDown = (event: PointerEvent) => {
      if (document.querySelector(".demo-script-dialog")) return
      const path = event.composedPath()
      const inDemoControl = path.some((node) => node instanceof Element && node.closest(".demo-director, .demo-coachmark, [role='dialog']"))
      if (inDemoControl) return
      const target = currentTarget(step.route, step.focus)
      if (target && path.includes(target)) return
      demoPlayer.explore()
    }
    const onClick = (event: MouseEvent) => {
      if (!step.compose && step.focus !== "reply" && step.focus !== "send") return
      const button = step.focus && findTarget(step.focus)
      if (!button || !event.composedPath().includes(button)) return
      event.preventDefault()
      event.stopPropagation()
      demoPlayer.next()
    }
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape" && !document.querySelector('[role="dialog"]')) demoPlayer.explore()
    }
    document.addEventListener("click", onClick, true)
    document.addEventListener("keydown", onKey)
    document.addEventListener("pointerdown", onPointerDown, true)
    return () => {
      document.removeEventListener("click", onClick, true)
      document.removeEventListener("keydown", onKey)
      document.removeEventListener("pointerdown", onPointerDown, true)
    }
  }, [exploring, step, stepIndex])

  if (exploring || !rect) return null
  return (
    <>
      <style>{styles}</style>
      <div className="demo-focus-outline" style={{ left: rect.left - 4, top: rect.top - 4, width: rect.width + 8, height: rect.height + 8 }} />
      <aside ref={card} data-compose={step.compose ? "" : undefined} className="demo-coachmark" aria-label="场景引导">
        <div className="flex items-start gap-3">
          <div aria-live="polite" className="text-sm leading-6 text-slate-800">
            {step.caption}
          </div>
          <button type="button" aria-label="退出引导" title="退出引导" onClick={() => demoPlayer.explore()}
            className="-mr-1 grid size-6 shrink-0 place-items-center rounded-md text-slate-500 hover:bg-slate-100"><X size={16} /></button>
        </div>
      </aside>
    </>
  )
}
