import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, describe, expect, it, vi } from "vitest"
import { MermaidBlock, sanitizeMermaidSvg } from "./MermaidBlock"

afterEach(() => {
  cleanup()
  document.documentElement.classList.remove("dark")
  vi.restoreAllMocks()
})

describe("sanitizeMermaidSvg", () => {
  it("strips dangerous tags, event handlers, and script URLs while preserving foreignObject", () => {
    const rawSvg = [
      '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1200 400" onload="alert(1)">',
      "  <script>alert('xss')</script>",
      '  <iframe src="https://example.com"></iframe>',
      '  <a href="javascript:alert(1)" onclick="steal()">',
      '    <foreignObject width="120" height="40"><div xmlns="http://www.w3.org/1999/xhtml" onmouseover="bad()">中文节点</div></foreignObject>',
      "  </a>",
      "</svg>",
    ].join("")

    const sanitized = sanitizeMermaidSvg(rawSvg)
    expect(sanitized).not.toBeNull()
    expect(sanitized?.width).toBe(1200)
    expect(sanitized?.height).toBe(400)

    const root = sanitized!.element
    expect(root.getAttribute("onload")).toBeNull()
    expect(root.querySelector("script")).toBeNull()
    expect(root.querySelector("iframe")).toBeNull()
    const link = root.querySelector("a")
    expect(link?.getAttribute("href")).toBeNull()
    expect(link?.getAttribute("onclick")).toBeNull()
    const fo = root.querySelector("foreignObject")
    expect(fo).not.toBeNull()
    expect(fo?.textContent).toContain("中文节点")
    expect(fo?.querySelector("div")?.getAttribute("onmouseover")).toBeNull()
  })

  it("strips SMIL tags, dangerous XHTML tags, arbitrary XLink prefixes, data: URLs, external <use>, and dangerous CSS", () => {
    const rawSvg = [
      '<svg xmlns="http://www.w3.org/2000/svg" xmlns:x="http://www.w3.org/1999/xlink" viewBox="0 0 600 200">',
      "  <style>@import url('https://evil.example/a.css'); .a { background: url(https://evil.example/bg.png); width: expression(alert(1)); fill: url(#grad); color: javascript:alert(1); }</style>",
      '  <animate attributeName="href" to="javascript:alert(1)" />',
      '  <set attributeName="onbegin" to="alert(1)" />',
      '  <animateTransform attributeName="transform" type="rotate" from="0" to="360" />',
      '  <animateMotion path="M0,0 L10,10" />',
      '  <discard begin="0s" />',
      '  <a id="xlink" x:href="javascript:alert(1)" x:onclick="evil()">bad link</a>',
      '  <a id="datasvg" href="data:image/svg+xml;utf8,%3Csvg%20onload=alert(1)/%3E">data svg</a>',
      '  <use id="ext-use" href="https://evil.example/sprite.svg#icon" />',
      '  <use id="ext-xuse" x:href="https://evil.example/sprite.svg#icon" />',
      '  <use id="local-use" href="#local-marker" />',
      '  <foreignObject width="120" height="40"><div xmlns="http://www.w3.org/1999/xhtml"><base href="https://evil.example/" /><meta http-equiv="refresh" content="0" /><link rel="stylesheet" href="https://evil.example/x.css" /><applet /><frame /><frameset /><handler /><span>安全文本</span></div></foreignObject>',
      "</svg>",
    ].join("")

    const sanitized = sanitizeMermaidSvg(rawSvg)
    expect(sanitized).not.toBeNull()
    const root = sanitized!.element

    for (const tag of ["animate", "set", "animateTransform", "animateMotion", "discard", "base", "meta", "link", "applet", "frame", "frameset", "handler"]) {
      expect(root.querySelector(tag)).toBeNull()
    }

    const xlink = root.querySelector("#xlink")!
    expect(xlink.getAttribute("x:href")).toBeNull()
    expect(xlink.getAttributeNS("http://www.w3.org/1999/xlink", "href")).toBeNull()
    expect(xlink.getAttribute("x:onclick")).toBeNull()

    const datasvg = root.querySelector("#datasvg")!
    expect(datasvg.getAttribute("href")).toBeNull()

    expect(root.querySelector("#ext-use")?.getAttribute("href")).toBeNull()
    expect(root.querySelector("#ext-xuse")?.getAttribute("x:href")).toBeNull()
    expect(root.querySelector("#ext-xuse")?.getAttributeNS("http://www.w3.org/1999/xlink", "href")).toBeNull()
    expect(root.querySelector("#local-use")?.getAttribute("href")).toBe("#local-marker")

    const style = root.querySelector("style")!
    expect(style.textContent).not.toContain("@import")
    expect(style.textContent).not.toContain("evil.example")
    expect(style.textContent).not.toContain("expression(")
    expect(style.textContent).not.toContain("javascript:")
    expect(style.textContent).toContain("url(#grad)")

    expect(root.querySelector("foreignObject")?.textContent).toContain("安全文本")
  })

  it("rejects non-svg or malformed XML", () => {
    expect(sanitizeMermaidSvg("<div>not svg</div>")).toBeNull()
    expect(sanitizeMermaidSvg("<svg><unclosed></svg>")).toBeNull()
  })
})

describe("MermaidBlock", () => {
  it("renders a flowchart with CJK labels, supports source toggle, lightbox zoom, and blocks double-click", async () => {
    const onDoubleClick = vi.fn()
    const code = "flowchart LR\n  A[接收请求] --> B[校验参数]\n  B --> C[返回结果]"

    const { container } = render(
      <div onDoubleClick={onDoubleClick}>
        <MermaidBlock code={code} />
      </div>,
    )

    expect(screen.getByText("mermaid · Flowchart")).toBeInTheDocument()

    await waitFor(
      () => {
        expect(container.querySelector("[data-mermaid-svg] svg")).not.toBeNull()
      },
      { timeout: 5000 },
    )

    const outerCard = container.querySelector(".md-wide-block")
    expect(outerCard).not.toBeNull()

    // Double-click inside MermaidBlock must not trigger parent handler
    fireEvent.doubleClick(outerCard!)
    expect(onDoubleClick).not.toHaveBeenCalled()

    // Toggle to source view and back to diagram view
    fireEvent.click(screen.getByRole("button", { name: "源码" }))
    expect(screen.getByText(/接收请求/)).toBeInTheDocument()
    expect(container.querySelector("[data-mermaid-svg] svg")).toBeNull()

    fireEvent.click(screen.getByRole("button", { name: "图表" }))
    await waitFor(
      () => {
        expect(container.querySelector("[data-mermaid-svg] svg")).not.toBeNull()
      },
      { timeout: 5000 },
    )

    // Open portal lightbox and test viewport-fitted sizing, pointer-events-auto, wheel preventDefault, keyboard zoom, and capture Escape
    const parentEscListener = vi.fn()
    document.addEventListener("keydown", parentEscListener)
    try {
      fireEvent.click(screen.getByRole("button", { name: "放大查看图表" }))
      const dialog = screen.getByRole("dialog", { name: "Flowchart 放大查看" })
      expect(dialog).toBeInTheDocument()
      expect(dialog.className).toContain("pointer-events-auto")
      const lightboxSvg = dialog.querySelector("svg")
      expect(lightboxSvg).not.toBeNull()
      expect(Number.parseInt(lightboxSvg!.style.width, 10)).toBeGreaterThanOrEqual(400)
      expect(dialog.textContent).toContain("100%")

      // Native non-passive wheel listener calls preventDefault and zooms
      const canvas = lightboxSvg!.closest("[style*='cursor']") as HTMLDivElement
      const wheelEvent = new WheelEvent("wheel", { deltaY: -100, bubbles: true, cancelable: true })
      canvas.dispatchEvent(wheelEvent)
      expect(wheelEvent.defaultPrevented).toBe(true)
      await waitFor(() => expect(dialog.textContent).toContain("110%"))

      // Right-click pointerDown does not start dragging
      fireEvent(canvas, new MouseEvent("pointerdown", { bubbles: true, button: 2, clientX: 10, clientY: 10 }))
      expect(canvas.style.cursor).toBe("grab")

      // Left-click drag starts and lostPointerCapture ends drag
      fireEvent(canvas, new MouseEvent("pointerdown", { bubbles: true, button: 0, clientX: 10, clientY: 10 }))
      expect(canvas.style.cursor).toBe("grabbing")
      fireEvent(canvas, new Event("lostpointercapture", { bubbles: true }))
      expect(canvas.style.cursor).toBe("grab")

      fireEvent.keyDown(document, { key: "0" })
      expect(dialog.textContent).toContain("100%")

      fireEvent.keyDown(document, { key: "+" })
      expect(dialog.textContent).toContain("120%")

      fireEvent.keyDown(document, { key: "0" })
      expect(dialog.textContent).toContain("100%")

      // Capture-phase Escape closes only lightbox and does not reach parent modal listener
      parentEscListener.mockClear()
      fireEvent.keyDown(document, { key: "Escape" })
      expect(screen.queryByRole("dialog", { name: "Flowchart 放大查看" })).toBeNull()
      expect(parentEscListener).not.toHaveBeenCalled()
    } finally {
      document.removeEventListener("keydown", parentEscListener)
    }
  })

  it("closes lightbox when code changes or rendering fails", async () => {
    const { container, rerender } = render(<MermaidBlock code={"flowchart LR\n  A --> B"} />)

    await waitFor(
      () => {
        expect(container.querySelector("[data-mermaid-svg] svg")).not.toBeNull()
      },
      { timeout: 5000 },
    )

    fireEvent.click(screen.getByRole("button", { name: "放大查看图表" }))
    expect(screen.getByRole("dialog", { name: "Flowchart 放大查看" })).toBeInTheDocument()

    rerender(<MermaidBlock code={"flowchart LR\n  A --> --> -->"} />)
    await waitFor(
      () => {
        expect(screen.queryByRole("dialog", { name: "Flowchart 放大查看" })).toBeNull()
        expect(screen.getByText("Mermaid 图表渲染失败，已展示源码")).toBeInTheDocument()
      },
      { timeout: 5000 },
    )
  })

  it("shows fit/actual-size toggle when intrinsic SVG width exceeds 960px", async () => {
    // Wide flowchart with many chained nodes so intrinsic viewBox.width > 960
    const wideCode = [
      "flowchart LR",
      "  N1[阶段一初始化任务参数配置] --> N2[阶段二校验输入字段完整性]",
      "  N2 --> N3[阶段三执行核心计算流水线]",
      "  N3 --> N4[阶段四生成汇总快照与审计]",
      "  N4 --> N5[阶段五异步分发下游通知事件]",
      "  N5 --> N6[阶段六归档最终状态并释放资源]",
    ].join("\n")

    const { container } = render(<MermaidBlock code={wideCode} />)

    await waitFor(
      () => {
        expect(container.querySelector("[data-mermaid-svg] svg")).not.toBeNull()
      },
      { timeout: 5000 },
    )

    const toggleBtn = screen.getByRole("button", { name: "原始尺寸" })
    expect(toggleBtn).toBeInTheDocument()
    fireEvent.click(toggleBtn)
    expect(screen.getByRole("button", { name: "适应宽度" })).toBeInTheDocument()
  })

  it("re-renders when <html class='dark'> toggles via MutationObserver", async () => {
    const code = "sequenceDiagram\n  Alice->>Bob: 你好"
    const { container } = render(<MermaidBlock code={code} />)

    await waitFor(
      () => {
        expect(container.querySelector("[data-mermaid-svg] svg")).not.toBeNull()
      },
      { timeout: 5000 },
    )
    const lightId = container.querySelector("[data-mermaid-svg] svg")?.getAttribute("id")

    document.documentElement.classList.add("dark")

    await waitFor(
      () => {
        const darkId = container.querySelector("[data-mermaid-svg] svg")?.getAttribute("id")
        expect(darkId).toBeTruthy()
        expect(darkId).not.toBe(lightId)
      },
      { timeout: 5000 },
    )
  })

  it("gracefully falls back to source card on UNSUPPORTED_DIAGRAM", async () => {
    const unsupportedCode = "sankey-beta\nSource,Target,10"
    render(<MermaidBlock code={unsupportedCode} />)

    await waitFor(
      () => {
        expect(screen.getByText("暂不支持该 Mermaid 图表类型，已展示源码")).toBeInTheDocument()
      },
      { timeout: 5000 },
    )
    expect(screen.getByText(/sankey-beta/)).toBeInTheDocument()
  })

  it("gracefully falls back to source card on syntax error", async () => {
    const badCode = "flowchart LR\n  A --> --> -->"
    const { container } = render(<MermaidBlock code={badCode} />)

    await waitFor(
      () => {
        expect(screen.getByText("Mermaid 图表渲染失败，已展示源码")).toBeInTheDocument()
      },
      { timeout: 5000 },
    )
    expect(container.querySelector("pre code")?.textContent).toBe(badCode)
  })
})
