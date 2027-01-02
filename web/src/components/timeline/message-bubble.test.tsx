import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, it } from "vitest"
import { InstructionBar, MyBubble, TheirBubble } from "./message-bubble"

afterEach(cleanup)

it("copies only the message body and omits image-only messages", async () => {
  const user = userEvent.setup()
  const marker = "[图片消息](mediaId=synthetic)"
  render(<QueryClientProvider client={new QueryClient()}>
    <TheirBubble message={{
      id: "m1", open_message_id: "m1", sender: "联系人",
      content: "第一行\n第二行" + marker, quoted_message: { content: "原消息" },
    }} annotation={<span>无需回复</span>} />
    <MyBubble content={"  收到\n"} sender="你" viaAgent />
    <InstructionBar sender="你" content="检查进度" />
    <MyBubble content={marker} attachments={[{ kind: "image", local_path: "test.png" }]} />
  </QueryClientProvider>)

  const buttons = screen.getAllByRole("button", { name: "复制消息" })
  expect(buttons).toHaveLength(3)
  for (const [index, body] of ["第一行\n第二行", "  收到\n", "检查进度"].entries()) {
    await user.click(buttons[index])
    expect(await navigator.clipboard.readText()).toBe(body)
  }
})
