import { cleanup, fireEvent, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it, vi } from "vitest"
import { ReviewBasis } from "./review-basis"
import { ActionPlanPreview } from "./action-plan-preview"
import type { ActionPlan } from "@/types/api"

afterEach(cleanup)

describe("ReviewBasis", () => {
  it("omits old notes, expands Markdown by default and can collapse", () => {
    const { container, rerender } = render(<ReviewBasis />)
    expect(container).toBeEmptyDOMElement()
    rerender(<ReviewBasis basis="  " />)
    expect(container).toBeEmptyDOMElement()
    rerender(<ReviewBasis basis={"**依据**：已读取合成日志。\n\n- 来源：example.log:12\n- 未确认：客户配置"} />)
    expect(container.querySelector(".prose")).toHaveClass("dark:prose-invert")
    expect(screen.getByText("依据").tagName).toBe("STRONG")
    const details = container.querySelector("details")!
    expect(details).toHaveAttribute("open")
    fireEvent.click(container.querySelector("summary")!)
    expect(details).not.toHaveAttribute("open")
  })

  it("renders no images/HTML or active local, relative and script URLs", () => {
    const { container } = render(<ReviewBasis basis={[
      "![remote evidence](https://example.test/pixel.png)",
      "![local](file:///private/log.png)",
      '<img src="https://example.test/html.png" onerror="alert(1)">',
      "<script>alert('unsafe')</script>",
      "[file](file:///private/secret) [data](data:text/html,test) [script](javascript:alert%281%29)",
      "[relative](/api/inbox/private/image) [protocol relative](//example.test/image)",
      "[source](https://example.test/evidence) [HTTP](http://example.test/log)",
      "```log\n" + "long source line ".repeat(100) + "\n```",
    ].join("\n\n")} />)
    expect(container.querySelectorAll("img,script,iframe,video,audio")).toHaveLength(0)
    expect(screen.getByText("[图片：remote evidence]")).toBeInTheDocument()
    const links = screen.getAllByRole("link")
    expect(links.map(a => a.getAttribute("href"))).toEqual(["https://example.test/evidence", "http://example.test/log"])
    for (const link of links) expect(link).toHaveAttribute("rel", "noopener noreferrer")
    expect(container.querySelector("pre code")).toBeInTheDocument()
  })

  it("opens Markdown and bare web sources in a new tab with their original URL", () => {
    render(<ReviewBasis basis={"实现说明见 [文档章节](https://example.test/docs?q=sql#deployment)。\n\nhttps://example.test/reference\n\n<http://example.test/log>"} />)
    const links = screen.getAllByRole("link")
    expect(links.map(link => link.getAttribute("href"))).toEqual([
      "https://example.test/docs?q=sql#deployment", "https://example.test/reference", "http://example.test/log",
    ])
    for (const link of links) {
      expect(link).toHaveAttribute("target", "_blank")
      expect(link).toHaveAttribute("rel", "noopener noreferrer")
    }
  })

  it("preserves file and line pointers in natural prose without opening local files", () => {
    render(<ReviewBasis basis={"查到了，**SQL 正文在 Deployment 中**。\n\n```text\nspec.template.spec.artifact.sqlScript\n```\n\n- [SqlAdapter.java](/demo/src/SqlAdapter.java:42) 将正文写入该字段。"} />)
    expect(screen.getByText("SQL 正文在 Deployment 中").tagName).toBe("STRONG")
    expect(screen.getByText("spec.template.spec.artifact.sqlScript").tagName).toBe("CODE")
    expect(screen.getByText("/demo/src/SqlAdapter.java:42")).toBeInTheDocument()
    expect(screen.queryByRole("link")).not.toBeInTheDocument()
  })

  it("keeps each basis outside its reply, clipboard and editor", async () => {
    const user = userEvent.setup()
    const plan: ActionPlan = {
      item_id: "synthetic", plan_id: "plan", plan_hash: "hash", revision: 1,
      actions: [
        { action_id: "a", ref: "a", type: "reply", content: "CUSTOMER_A", review_basis: "INTERNAL_A" },
        { action_id: "b", ref: "b", type: "reply", content: "CUSTOMER_B", review_basis: "INTERNAL_B" },
      ],
    }
    const onApprove = vi.fn()
    const { container } = render(<ActionPlanPreview plan={plan} attempts={plan.actions.map(a => ({ action_id: a.action_id, plan_id: "plan", type: "reply", status: "pending", payload_hash: "h" }))} onEditReply={vi.fn()} onApprove={onApprove} onReject={vi.fn()} />)
    const cards = container.querySelectorAll("li")
    for (const [i, card] of [...cards].entries()) {
      expect(card).toHaveTextContent(plan.actions[i].review_basis!)
      expect(card).toHaveTextContent(plan.actions[i].content!)
      await user.click(screen.getAllByRole("button", { name: "复制消息" })[i])
      expect(await navigator.clipboard.readText()).toBe(plan.actions[i].content)
    }
    expect(onApprove).not.toHaveBeenCalled()
    fireEvent.click(screen.getAllByRole("button", { name: "编辑回复内容" })[0])
    expect(screen.getByRole("textbox", { name: "回复内容" })).toHaveValue("CUSTOMER_A")
    expect(screen.getByText("INTERNAL_A")).toBeInTheDocument()
    fireEvent.change(screen.getByRole("textbox"), { target: { value: "MANUAL" } })
    expect(screen.getByText("INTERNAL_A")).toBeInTheDocument()
    fireEvent.click(screen.getByRole("button", { name: "取消" }))
    fireEvent.click(screen.getByRole("button", { name: "批准并执行" }))
    expect(onApprove).toHaveBeenCalledOnce()
  })
})
