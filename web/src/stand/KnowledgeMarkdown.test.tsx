import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, describe, expect, it, vi } from "vitest"
import { KnowledgeMarkdown, sanitizeExportedMarkdown } from "./KnowledgeMarkdown"

afterEach(cleanup)

describe("sanitizeExportedMarkdown", () => {
  it("strips harmless exported span/font/anchor wrappers while preserving fenced and inline code", () => {
    const input = [
      '## <span style="color:#333">一、接口说明</span><a name="sec1"></a>',
      "",
      '正文里保留 `<span class="raw">code</span>` 不动。',
      "",
      "```html",
      '<span class="keep">fenced</span>',
      "```",
    ].join("\n")

    const out = sanitizeExportedMarkdown(input)
    expect(out).toContain("## 一、接口说明")
    expect(out).not.toContain('style="color:#333"')
    expect(out).toContain('`<span class="raw">code</span>`')
    expect(out).toContain('<span class="keep">fenced</span>')
  })

  it("converts table-cell br, p, ul/li (with numbering and indent) into real line break sentinels", () => {
    const input = [
      "| 字段 | 说明 |",
      "| --- | --- |",
      "| a | <ul><li>第一条</li><li>第二条</li></ul> |",
      "| b | 行一<br/>行二 |",
      '| c | <ul><li>1. 规则一；</li><br><li>2. 规则二：</li><br><li style="margin-left:1em">子项A</li></ul> |',
      "| d | <p>首段</p><p>次段</p> |",
    ].join("\n")

    const out = sanitizeExportedMarkdown(input)
    expect(out).toContain("| a | • 第一条\uE000• 第二条 |")
    expect(out).toContain("| b | 行一\uE000行二 |")
    expect(out).toContain("| c | 1. 规则一；\uE0002. 规则二：\uE000\u00A0\u00A0◦ 子项A |")
    expect(out).not.toContain("• 1.")
    expect(out).toContain("| d | 首段\uE000次段 |")
  })

  it("converts pre/code inside table cells into code spans with line break sentinels and decodes numeric entities", () => {
    const input = [
      "| 检查项 | 命令 |",
      "| --- | --- |",
      "| 磁盘空间 | <pre><code>$ df -h<br><br>&#91;user@host&#93;$ ls -l &#124; wc -l</code></pre> |",
    ].join("\n")

    const out = sanitizeExportedMarkdown(input)
    expect(out).not.toContain("<pre>")
    expect(out).not.toContain("<code>")
    expect(out).not.toContain("&#91;")
    expect(out).not.toContain("&#124;")
    expect(out).toContain("`$ df -h`\uE000`[user@host]$ ls -l \\| wc -l`")

    const { container } = render(<KnowledgeMarkdown content={input} />)
    const cells = container.querySelectorAll("tbody td")
    expect(cells).toHaveLength(2)
    const codes = Array.from(cells[1].querySelectorAll("code"), (el) => el.textContent)
    expect(codes).toEqual(["$ df -h", "[user@host]$ ls -l | wc -l"])
  })

  it("converts standalone exported ul/ol/li and pre/code outside tables into Markdown", () => {
    const input = [
      '<ul><li>主条目一</li><li style="margin-left:1em">子条目A</li><li>主条目二</li></ul>',
      "",
      '<pre><code class="language-bash">echo "hello"<br>pwd</code></pre>',
    ].join("\n")

    const out = sanitizeExportedMarkdown(input)
    expect(out).not.toContain("<li>")
    expect(out).not.toContain("<pre>")
    expect(out).toContain("- 主条目一")
    expect(out).toContain("  - 子条目A")
    expect(out).toContain("- 主条目二")
    expect(out).toContain('```bash\necho "hello"\npwd\n```')
  })

  it("fixes CommonMark CJK punctuation flanking bold and adjacent **** spans while keeping code untouched", () => {
    const input = [
      "**1、规则说明：先校验后执行。**后续动作。",
      "前置**（重要提示）**继续。",
      "**第一段****第二段**",
      "保留代码 `**1、规则：内容。**后续` 不变。",
    ].join("\n")

    const out = sanitizeExportedMarkdown(input)
    expect(out).toContain("**1、规则说明：先校验后执行。** 后续动作。")
    expect(out).toContain("前置 **（重要提示）** 继续。")
    expect(out).toContain("**第一段** **第二段**")
    expect(out).toContain("`**1、规则：内容。**后续`")
  })

  it("normalizes callout ::: containers into blockquotes", () => {
    const input = [
      ":::tip 使用建议",
      "第一行提示",
      "第二行提示",
      ":::",
    ].join("\n")

    const out = sanitizeExportedMarkdown(input)
    expect(out).not.toContain(":::")
    expect(out).toContain("> **使用建议**")
    expect(out).toContain("> 第一行提示")
    expect(out).toContain("> 第二行提示")
  })

  it("decodes entities in a single pass, collapses inline code newlines, uses dynamic fences, and protects exported <code> from CJK bold fixes", () => {
    const input = [
      "实体：<code>&#38;lt;div&amp;gt;</code>",
      "| 字段 | 代码 |",
      "| --- | --- |",
      "| a | <code>line1&#10;&#10;line2</code> |",
      '<pre><code class="language-bash`evil">echo ```<br>~~~~</code></pre>',
      "导出代码：<code>前置**（重要提示）**继续</code>，正文前置<strong>（重要提示）</strong>继续。",
    ].join("\n")

    const out = sanitizeExportedMarkdown(input)
    // No double-decoding of &#38;lt; -> <
    expect(out).toContain("`&lt;div&gt;`")
    // Inline code newlines collapsed so table row stays intact
    expect(out).toContain("| a | `line1 line2` |")
    // Dynamic 4-backtick fence handles both ``` and ~~~~, and lang strips backticks
    expect(out).toContain("````bashevil\necho ```\n~~~~\n````")
    // Exported <code> content is NOT modified by fixCjkBoldFlanking, while <strong> outside code IS fixed
    expect(out).toContain("`前置**（重要提示）**继续`")
    expect(out).toContain("正文前置 **（重要提示）** 继续。")

    const { container } = render(<KnowledgeMarkdown content={input} />)
    const codeEls = Array.from(container.querySelectorAll("code"), (el) => el.textContent)
    expect(codeEls).toContain("&lt;div&gt;")
    expect(codeEls).toContain("line1 line2")
    expect(codeEls).toContain("echo ```\n~~~~")
    expect(codeEls).toContain("前置**（重要提示）**继续")
  })
})

describe("KnowledgeMarkdown", () => {
  it("renders accessible wide GFM tables with real multi-line <br> cells and smart column floors", () => {
    const md = [
      "| 状态 | 字段说明与规则定义（较长表头测试超过十二个字） |",
      "| --- | --- |",
      "| **正常** | <ul><li>1. 先检查 `status` 状态</li><br><li>2. 再触发异步回调流程并记录完整审计日志以便排障</li></ul> |",
      "| 磁盘 | <pre><code>$ df -h<br>$ ls -la</code></pre> |",
    ].join("\n")

    const { container } = render(<KnowledgeMarkdown content={md} />)
    const region = screen.getByRole("region", { name: "数据表格" })
    expect(region).toHaveAttribute("tabindex", "0")
    expect(region.className).toContain("md-wide-block")

    const table = screen.getByRole("table")
    expect(table.className).toContain("border-separate")
    expect(table.className).toContain("border-spacing-0")

    const headers = container.querySelectorAll("th")
    expect(headers[0].className).toContain("min-w-[5rem]")
    expect(headers[0].className).toContain("whitespace-nowrap")
    expect(headers[1].className).toContain("min-w-[7rem]")
    expect(headers[1].className).toContain("max-w-[16rem]")

    const cells = container.querySelectorAll("td")
    expect(cells[0].className).toContain("min-w-[4.5rem]")
    expect(cells[0].className).toContain("whitespace-nowrap")
    expect(cells[1].className).toContain("min-w-[13rem]")
    expect(cells[1].className).toContain("max-w-[28rem]")
    expect(cells[1].querySelectorAll("br").length).toBeGreaterThanOrEqual(1)
    expect(cells[1].textContent).not.toContain("• 1.")
    expect(cells[3].querySelectorAll("code").length).toBe(2)
    expect(cells[3].querySelectorAll("br").length).toBe(1)
  })

  it("renders exported standalone lists, safe inline HTML, CJK bold, and callouts without raw tags", () => {
    const md = [
      '<strong>加粗</strong>与<em>斜体</em>与<del>删除</del>与<a href="https://example.com/docs">示例文档</a>',
      "",
      "**1、规则：先校验后执行。**后续说明",
      "",
      '<ul><li>第一项</li><li style="margin-left:1em">二级子项</li></ul>',
      "",
      ":::info",
      "提示框正文",
      ":::",
    ].join("\n")

    const { container } = render(<KnowledgeMarkdown content={md} />)
    expect(screen.getByText("加粗").tagName).toBe("STRONG")
    expect(screen.getByText("斜体").tagName).toBe("EM")
    expect(screen.getByText("删除").tagName).toBe("DEL")
    const link = screen.getByRole("link", { name: "示例文档" })
    expect(link).toHaveAttribute("href", "https://example.com/docs")

    expect(screen.getByText("1、规则：先校验后执行。").tagName).toBe("STRONG")
    expect(container.querySelectorAll("ul").length).toBeGreaterThanOrEqual(1)
    expect(screen.getByText("第一项").closest("li")).not.toBeNull()
    expect(screen.getByText("二级子项").closest("li")).not.toBeNull()
    expect(container.textContent).not.toContain("<li>")

    const quote = container.querySelector("blockquote")
    expect(quote).not.toBeNull()
    expect(quote?.textContent).toContain("提示框正文")
  })

  it("does not execute raw script, iframe, or javascript: links in imported markdown", () => {
    const md = [
      '正文<script>alert(1)</script><iframe src="https://evil.example"></iframe>结束',
      '<a href="javascript:alert(1)">恶意链接</a>',
    ].join("\n")

    const { container } = render(<KnowledgeMarkdown content={md} />)
    expect(container.querySelector("script")).toBeNull()
    expect(container.querySelector("iframe")).toBeNull()
    expect(container.querySelector('a[href^="javascript:"]')).toBeNull()
  })

  it("highlights JS synchronously and SQL asynchronously via Lezer without dangerouslySetInnerHTML", async () => {
    const md = [
      "```ts",
      'const count: number = 42',
      "```",
      "",
      "```sql",
      "SELECT id, name FROM orders WHERE status = 'paid';",
      "```",
    ].join("\n")

    const onDoubleClick = vi.fn()
    const { container } = render(<KnowledgeMarkdown content={md} onDoubleClick={onDoubleClick} />)

    const codeBlocks = container.querySelectorAll(".md-wide-block")
    expect(codeBlocks.length).toBe(2)

    // Sync TypeScript highlight immediately present
    const tsKeyword = Array.from(codeBlocks[0].querySelectorAll("span.tok-keyword")).find(
      (el) => el.textContent === "const",
    )
    expect(tsKeyword).toBeDefined()
    expect(codeBlocks[0].querySelector("span.tok-number")?.textContent).toBe("42")

    // Async SQL highlight resolves from lazy codeHighlightModes
    await waitFor(
      () => {
        const sqlKeywords = Array.from(codeBlocks[1].querySelectorAll("span.tok-keyword")).map((el) =>
          el.textContent?.toUpperCase(),
        )
        expect(sqlKeywords).toContain("SELECT")
        expect(sqlKeywords).toContain("FROM")
      },
      { timeout: 5000 },
    )

    // Double-clicking a code block must not bubble to parent onDoubleClick
    fireEvent.doubleClick(codeBlocks[0])
    expect(onDoubleClick).not.toHaveBeenCalled()
  })

  it("renders #edit links as clickable buttons when onEditLink is provided", () => {
    const onEditLink = vi.fn()
    render(<KnowledgeMarkdown content={"## 空白小节\n\n[还没写](#edit)"} onEditLink={onEditLink} />)

    const btn = screen.getByRole("button", { name: "还没写" })
    fireEvent.click(btn)
    expect(onEditLink).toHaveBeenCalledTimes(1)
  })

  it("dispatches mermaid fenced code blocks to MermaidBlock", async () => {
    const md = ["```mermaid", "flowchart LR", "  A[输入] --> B[输出]", "```"].join("\n")
    const { container } = render(<KnowledgeMarkdown content={md} />)
    expect(screen.getByText("mermaid · Flowchart")).toBeInTheDocument()
    await waitFor(
      () => {
        expect(container.querySelector("[data-mermaid-svg] svg")).not.toBeNull()
      },
      { timeout: 5000 },
    )
  })

  it("opens ImageLightbox when clicking an image and closes on button or Escape", () => {
    render(<KnowledgeMarkdown content="![架构示意图](https://example.com/arch.png)" />)
    fireEvent.click(screen.getByRole("button", { name: "查看图片：架构示意图" }))
    expect(screen.getByRole("dialog", { name: "图片查看器" })).toBeInTheDocument()

    fireEvent.click(screen.getByRole("button", { name: "关闭图片" }))
    expect(screen.queryByRole("dialog", { name: "图片查看器" })).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole("button", { name: "查看图片：架构示意图" }))
    expect(screen.getByRole("dialog", { name: "图片查看器" })).toBeInTheDocument()
    fireEvent.keyDown(window, { key: "Escape" })
    expect(screen.queryByRole("dialog", { name: "图片查看器" })).not.toBeInTheDocument()
  })
})
