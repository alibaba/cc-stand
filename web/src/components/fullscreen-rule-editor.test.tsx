import * as React from "react"
import { cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it } from "vitest"
import { FullscreenRuleEditor } from "./fullscreen-rule-editor"

function Editor({ initial }: { initial: string }) {
  const [value, setValue] = React.useState(initial)
  return <FullscreenRuleEditor label="全局执行规则" ariaLabel="全局执行规则" value={value} onChange={setValue} />
}

describe("FullscreenRuleEditor", () => {
  afterEach(cleanup)

  // 预览必须忠实呈现用户写进规则的内容。规则正文经常包含 <system-reminder> 这类
  // 尖括号标记，预览把它们静默丢掉会让用户以为自己写错了。
  it("previews the fullscreen rule editor without dropping angle-bracket text", async () => {
    const user = userEvent.setup()
    render(<Editor initial={"## 执行规则\n\n- 用 <system-reminder> 包裹提示\n"} />)

    await user.click(screen.getByTitle("全屏编辑"))

    const dialog = screen.getByRole("dialog")
    expect(within(dialog).getByText("全局执行规则")).toBeInTheDocument()
    expect(within(dialog).getByRole("textbox", { name: "全局执行规则" })).toHaveValue(
      "## 执行规则\n\n- 用 <system-reminder> 包裹提示\n",
    )

    await user.click(within(dialog).getByRole("button", { name: /预览/ }))
    const preview = screen.getByLabelText("全局执行规则 预览")
    expect(preview.querySelector("h2")).toHaveTextContent("执行规则")
    expect(preview).toHaveTextContent("<system-reminder>")

    await user.click(within(dialog).getByRole("button", { name: "退出全屏" }))
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())
  })
})
