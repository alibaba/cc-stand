import { cleanup, fireEvent, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it, vi } from "vitest"
import { AgentMarkdown, agentImageURL } from "./agent-markdown"

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

describe("Agent message copying", () => {
  it("copies the original Markdown or one code block, preserving significant whitespace", async () => {
    const user = userEvent.setup()
    const first = "  const example = '<a>&'  \n\n\treturn example\n"
    const second = "中文\n  line 2"
    const content = [
      "**说明** 和 `行内代码`",
      "```ts\n" + first + "\n```",
      "~~~\n" + second + "\n~~~",
      "![图片](./example.png)",
    ].join("\n\n")
    render(<AgentMarkdown content={content} itemId="round" />)

    const blocks = screen.getAllByRole("button", { name: "复制代码块" })
    expect(blocks).toHaveLength(2)
    await user.click(blocks[0])
    expect(await navigator.clipboard.readText()).toBe(first)
    await user.click(blocks[1])
    expect(await navigator.clipboard.readText()).toBe(second)
    await user.click(screen.getByRole("button", { name: "复制消息" }))
    expect(await navigator.clipboard.readText()).toBe(content)
  })

  it("copies the latest streamed code with the keyboard and skips empty blocks", async () => {
    const user = userEvent.setup()
    const { rerender } = render(<AgentMarkdown content={"```\npartial"} />)
    rerender(<AgentMarkdown content={"```\npartial result\n```\n\n```\n```"} />)
    screen.getByRole("button", { name: "复制代码块" }).focus()
    await user.keyboard("{Enter}")
    expect(await navigator.clipboard.readText()).toBe("partial result")
  })

  it("offers the exact block for manual copying when clipboard access is denied", async () => {
    const user = userEvent.setup()
    vi.spyOn(navigator.clipboard, "writeText").mockRejectedValueOnce(new Error("denied"))
    const prompt = vi.spyOn(window, "prompt").mockReturnValue(null)
    render(<AgentMarkdown content={"说明\n\n```\n  a\n  b\n```"} />)
    await user.click(screen.getByRole("button", { name: "复制代码块" }))
    expect(prompt).toHaveBeenCalledWith(expect.any(String), "  a\n  b")
  })
})

describe("Agent image Markdown", () => {
  it.each([
    ["![示意图](/tmp/plot.png)", "/tmp/plot.png"],
    ["[示意图](/tmp/plot.png)", "/tmp/plot.png"],
    ["![示意图](file:///tmp/plot.png)", "file:///tmp/plot.png"],
    ["![示意图](<./my plot.png>)", "./my%20plot.png"],
    ["![示意图][plot]\n\n[plot]: /tmp/plot.png", "/tmp/plot.png"],
    ["![示意图](/tmp/plot\\(1\\).png)", "/tmp/plot(1).png"],
    ["![示意图](/tmp/plot(1).png)", "/tmp/plot(1).png"],
  ])("renders an image tied to its source round: %s", (content, source) => {
    render(<AgentMarkdown content={content} itemId="round-1" />)
    expect(screen.getByRole("img", { name: "示意图" })).toHaveAttribute("src", agentImageURL(source, "round-1"))
  })

  it("renders a remote image without referrer and keeps ordinary links", () => {
    render(<AgentMarkdown content="![远端图片](https://example.com/plot.png)\n\n[说明](https://example.com/docs)" itemId="round" />)
    expect(screen.getByRole("img", { name: "远端图片" })).toHaveAttribute("src", "https://example.com/plot.png")
    expect(screen.getByRole("img", { name: "远端图片" })).toHaveAttribute("referrerpolicy", "no-referrer")
    expect(screen.getByRole("link", { name: "说明" })).toHaveAttribute("href", "https://example.com/docs")
  })

  it.each(["javascript:alert(1)", "data:image/png;base64,abc", "//example.com/plot.png", "/tmp/plot.png"])("does not read an unsafe or unbound image: %s", (source) => {
    render(<AgentMarkdown content={`![图片](${source})`} />)
    expect(screen.queryByRole("img")).not.toBeInTheDocument()
    expect(screen.getByText("图片暂时不可用：图片")).toBeInTheDocument()
  })

  it("keeps code examples literal and ignores raw HTML", () => {
    render(<AgentMarkdown content={'`![例子](/tmp/example.png)`\n\n```md\n![例子](/tmp/example.png)\n```\n\n<img src="/tmp/example.png" onerror="alert(1)">'} itemId="round" />)
    expect(screen.queryByRole("img")).not.toBeInTheDocument()
    expect(screen.getAllByText("![例子](/tmp/example.png)")).toHaveLength(2)
  })

  it("opens a viewer, preserves it during streaming updates and closes with Escape", () => {
    const { rerender } = render(<AgentMarkdown content="![图](/tmp/plot.png)" itemId="round" />)
    fireEvent.click(screen.getByRole("button", { name: "查看图片：图" }))
    expect(screen.getByRole("dialog", { name: "图片查看器" })).toBeInTheDocument()
    rerender(<AgentMarkdown content="![图](/tmp/plot.png)\n\n后续说明" itemId="round" />)
    expect(screen.getByRole("dialog", { name: "图片查看器" })).toBeInTheDocument()
    fireEvent.keyDown(document, { key: "Escape" })
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
  })

  it("shows an unavailable image and allows a fresh request", () => {
    render(<AgentMarkdown content="![图](/tmp/plot.png)" itemId="round" />)
    fireEvent.error(screen.getByRole("img"))
    expect(screen.getByRole("status")).toHaveTextContent("图片暂时不可用：图")
    expect(screen.queryByRole("img")).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole("button", { name: "重新加载图片" }))
    expect(screen.getByRole("img")).toHaveAttribute("src", agentImageURL("/tmp/plot.png", "round"))
  })

  it("enables dark:prose-invert for blockquotes, inline code, headings, and tables", () => {
    const { container } = render(
      <AgentMarkdown
        content={[
          "### 小节",
          "",
          "> 引用规则",
          "",
          "使用 `config edit` 写入配置。",
          "",
          "| 键 | 值 |",
          "| --- | --- |",
          "| theme | dark |",
        ].join("\n")}
      />,
    )
    const prose = container.querySelector(".prose")
    expect(prose).toHaveClass("dark:prose-invert")
    expect(container.querySelector("blockquote")).toHaveTextContent("引用规则")
    expect(container.querySelector("code")).toHaveTextContent("config edit")
    expect(container.querySelector("h3")).toHaveTextContent("小节")
    expect(container.querySelector("table")).toBeInTheDocument()
  })
})
