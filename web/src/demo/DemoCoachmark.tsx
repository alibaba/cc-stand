import * as React from "react"
import { concepts } from "./concepts"
import { standTargets, syncStandScene } from "./conceptStand"
import { todoTitle } from "./eventTodos"
import { X } from "lucide-react"
import { ccPanel, ccTargets, demoPlayer, editorTargets, showConversationCc } from "./controller"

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

// 只有一条回复的轮次是回复气泡，其余轮次是 Stand 处理气泡。
const bubble = 'article[aria-label="Agent 处理气泡"]'
const round = 'article[aria-label="Stand 处理气泡"]'
const targets: Record<string, string> = {
  ...standTargets,
  semanticTrigger: `${ccPanel} textarea[aria-label="触发描述"]`,
  routing: '[role="tabpanel"][aria-label="动态"] section[aria-label="最近"]',
  briefNotice: '[data-message-id="msg-brief-correction"]',
  briefTimer: `${ccPanel} input[type="datetime-local"]`,
  briefNext: `${ccPanel} [aria-live="polite"]`,
  briefReport: '[data-inbox-id="brief-report"] :is(article[aria-label="Stand 处理气泡"], article[aria-label="Agent 对你说"])',
  briefActivity: '[role="tabpanel"][aria-label="动态"] [aria-label="最近"] li',
  todoTrigger: '[aria-labelledby="plugins-installed"] fieldset',
  todoPlan: '[aria-label="整组行动方案"]',
  todoOpen: `li:has(> button[aria-label="标记「${todoTitle}」为已完成"])`,
  todoCompleted: `li:has(> button[aria-label="标记「${todoTitle}」为未完成"])`,
  todoEvent: 'article[aria-label="动态详情"] section[aria-label="原始消息"]',
  subscription: 'aside [data-subscription-id="sub-zhou"]',
  incoming: "[data-message-id]",
  agentButton: 'main button[aria-label="交给 Stand"]',
  directButton: 'main button[aria-label="直发对方"]',
  reply: `${bubble} button[title="点击修改"]`,
  send: `${bubble} button`,
  receipt: `${bubble}, ${round}`,
  todoCreate: '[aria-label="整组行动方案"] ol > li:first-child',
  todoDone: '[aria-label="整组行动方案"] ol > li:first-child',
  agent: `${bubble}, ${round}, article[aria-label="Agent 对你说"]`,
  instruction: '[aria-label="交给 Stand 的消息"]',
  edit: `${bubble} textarea[aria-label="草稿"]`,
  mine: '[aria-label="对话时间线"] li > .items-end > .bg-primary-soft',
  plan: `${bubble}, ${round}, [aria-label="整组行动方案"]`,
  // 接管 CC 的编辑器：触发器（规则条件、发送人）、要求、边界里的外发。
  condition: `${ccPanel} [role="radiogroup"][aria-label="规则条件"]`,
  sender: `${ccPanel} [role="radiogroup"][aria-label="发送人"]`,
  requirement: `${ccPanel} textarea[aria-label="要求"]`,
  outbound: `${ccPanel} [role="radiogroup"][aria-label="外发"]`,
  // CC 页顶部：这个对话交给了谁。
  handler: `${ccPanel} div:has(> button[aria-label^="配置"])`,
}

// 收起的处理过程里也有气泡：只认看得见的
const visible = (element: Element) => element.getClientRects().length > 0

function findTarget(focus: string) {
  const found = Array.from(document.querySelectorAll(targets[focus])).filter(visible)
  if (focus === "todoEvent") return found.find(node => node.textContent?.includes(todoTitle))
  return (focus === "send" ? found.filter(button => button.textContent === "批准发送") : found).at(-1)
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
    // CC 页被读者收起时，指回对话标题旁打开它的「CC」。
    if (ccTargets.has(focus)) return document.querySelector('main [role="group"][aria-label="CC"]')
    return Array.from(document.querySelectorAll(targets.agent)).filter(visible).at(-1) ?? null
  }
  if (route === "/") return document.querySelector('aside [data-subscription-id="sub-zhou"]')
  return Array.from(document.querySelectorAll(`${bubble}, ${round}`)).find(visible) ?? null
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

export function DemoCoachmark({ en }: { en: boolean }) {
  const { script, stepIndex, exploring, intro } = React.useSyncExternalStore(demoPlayer.subscribe, demoPlayer.getSnapshot)
  const scene = concepts.find(entry => entry.script === script)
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
    setRect(null)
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
    let ready = false
    let ccReady = !ccTargets.has(step.focus ?? "")
    let editorOpened = false
    let editor: HTMLTextAreaElement | undefined
    let composer: HTMLTextAreaElement | null = null
    const todo = step.focus === "todoCreate" || step.focus === "todoDone"
    const update = () => {
      if (scene && !ready) {
        if (!syncStandScene(step.focus)) return
        if (step.focus === "routing") {
          const tab = Array.from(document.querySelectorAll<HTMLButtonElement>('[aria-label="按类型筛选"] button'))
            .find(button => button.textContent === "语义匹配")
          if (!tab) return
          if (tab.getAttribute("aria-pressed") !== "true") tab.click()
        }
        if (step.focus === "todoEvent") {
          const row = Array.from(document.querySelectorAll<HTMLButtonElement>('ol[aria-label="动态列表"] button[data-current]'))
            .find(button => button.textContent?.includes("插件触发"))
          if (!row) return
          if (row.dataset.current !== "true") row.click()
        }
        if (step.focus === "todoCompleted") {
          const tab = Array.from(document.querySelectorAll<HTMLButtonElement>('[aria-label="待办筛选"] [role=tab]'))
            .find(button => button.textContent?.includes("已完成"))
          if (!tab) return
          if (tab.getAttribute("aria-selected") !== "true") tab.click()
        }
        ready = true
      }
      // 每步只展开一次，读者可以自行关闭。
      if (!ccReady) {
        if (script.id === "semantic-cc") {
          ccReady = !!document.querySelector(`${ccPanel} form`)
          if (!ccReady) document.querySelector<HTMLButtonElement>('button[data-rule-focus="cc-photo-rights"]')?.click()
        } else ccReady = showConversationCc(editorTargets.has(step.focus!))
      }
      if (step.focus === "subscription") {
        document.querySelector<HTMLButtonElement>('button[aria-controls="workbench-subscriptions"][aria-expanded="false"]')?.click()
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
      // 待办回执收在「处理过程」里，先展开才能定位到对应动作。
      if (todo) {
        const process = Array.from(document.querySelectorAll(targets[step.focus!])).at(-1)?.closest("details")
        if (process && !process.open) process.open = true
      }
      const next = scene && step.focus ? findTarget(step.focus) ?? null : currentTarget(step.route, step.focus)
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
    if (scene) update()
    const timer = setTimeout(() => {
      update()
      // 新消息会把时间线滚到底部，再对准第一条待办动作。
      if ((todo || scene) && target) revealTarget(target, step.focus === "plan")
    }, 300)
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
  }, [step, stepIndex, exploring, scene, intro])

  React.useEffect(() => {
    if (exploring) return
    const onPointer = (event: PointerEvent) => {
      // 触屏滚动会以 pointercancel 结束，等手指抬起再处理轻触。
      const trigger = event.pointerType === "touch" ? "pointerup" : "pointerdown"
      if (event.type !== trigger) return
      if (document.querySelector(".demo-script-dialog")) return
      const path = event.composedPath()
      if (path.some(node => node instanceof Element && node.closest(".demo-director, .demo-coachmark"))) return
      demoPlayer.pause()
      if (path.some(node => node instanceof Element && node.closest("[role='dialog']"))) return
      if (script.id === "registration" && step.compose && event.target === findComposer()) return
      if (script.id === "registration" && step.focus === "plan") {
        demoPlayer.explore()
        return
      }
      const target = currentTarget(step.route, step.focus)
      if (target && path.includes(target)) return
      demoPlayer.explore()
    }
    const onClick = (event: MouseEvent) => {
      if (!step.compose && step.focus !== "reply" && step.focus !== "send") return
      const button = step.focus && findTarget(step.focus)
      if (!button || !event.composedPath().includes(button)) return
      if (script.id === "registration" && step.compose && findComposer()?.value !== step.compose) {
        demoPlayer.explore()
        return
      }
      event.preventDefault()
      event.stopPropagation()
      demoPlayer.next()
    }
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape" && !document.querySelector('[role="dialog"]')) demoPlayer.explore()
      if (script.id === "registration" && step.compose && event.key === "Enter" && event.defaultPrevented && event.target === findComposer()) demoPlayer.explore()
    }
    document.addEventListener("click", onClick, true)
    document.addEventListener("keydown", onKey)
    document.addEventListener("pointerdown", onPointer, true)
    document.addEventListener("pointerup", onPointer, true)
    return () => {
      document.removeEventListener("click", onClick, true)
      document.removeEventListener("keydown", onKey)
      document.removeEventListener("pointerdown", onPointer, true)
      document.removeEventListener("pointerup", onPointer, true)
    }
  }, [exploring, step, stepIndex])

  if (exploring || !rect) return null
  return (
    <>
      <style>{styles}</style>
      <div data-concept={scene?.script.id} className="demo-focus-outline" style={{ left: rect.left - 4, top: rect.top - 4, width: rect.width + 8, height: rect.height + 8 }} />
      <aside data-concept={scene?.script.id} ref={card} data-compose={step.compose ? "" : undefined} className="demo-coachmark" aria-label={en ? "Scene hint" : "场景引导"}>
        <div className="flex items-start gap-3">
          <div aria-live="polite" className="text-sm leading-6 text-slate-800">
            {intro && scene ? (en ? scene.hintEn : scene.hint) : en && scene ? scene.stepsEn[stepIndex].caption : step.caption}
          </div>
          <button type="button" aria-label={en ? "Dismiss hint" : "退出引导"} title={en ? "Dismiss hint" : "退出引导"} onClick={() => demoPlayer.explore()}
            className="-mr-1 grid size-6 shrink-0 place-items-center rounded-md text-slate-500 hover:bg-slate-100"><X size={16} /></button>
        </div>
      </aside>
    </>
  )
}
