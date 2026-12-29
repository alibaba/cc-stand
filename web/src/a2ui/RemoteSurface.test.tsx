import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import { copyToClipboard } from "@/lib/clipboard"
import { TooltipProvider } from "@/components/ui/tooltip"
import { RemoteSurface } from "./RemoteSurface"

vi.mock("@/lib/clipboard", () => ({ copyToClipboard: vi.fn(async () => ({ ok: true })) }))
afterEach(() => { cleanup(); vi.unstubAllGlobals(); vi.restoreAllMocks(); localStorage.clear() })

const base = "https://forms.example.org/cc-stand/a2ui/"
const invite = new URL(base + "#" + "A".repeat(32))
const messages = (note = "") => [{ version: "1.0", createSurface: {
  surfaceId: "plan", catalogId: "cc-stand", sendDataModel: true, dataModel: { note },
  components: [
    { id: "root", component: "Column", children: ["note", "save"] },
    { id: "note", component: "TextField", label: "备注", value: { "@path": "/note" } },
    { id: "save", component: "Button", child: "caption", action: { event: { name: "confirm" } } },
    { id: "caption", component: "Text", text: "提交" },
  ],
} }]
const form = { instance_id: "s1", guest_id: "g1", summary: "聚餐排期", version: 1,
  submit_actions: ["confirm"], messages: messages() }
const submission = { version: 1, action: "confirm", submitted_at: "2026-02-01T00:00:00Z",
  summary: form.summary, messages: messages("个人备注") }
function view(url = invite) {
  return <QueryClientProvider client={new QueryClient()}><TooltipProvider>
    <RemoteSurface invite={url} />
  </TooltipProvider></QueryClientProvider>
}

it("相同来源签发两次邀请也各用各的身份和草稿，重复展示同一邀请共用输入和答卷", async () => {
  let accepted = false
  const fetch = vi.fn(async (_url: string, init: RequestInit) => {
    const headers = new Headers(init.headers)
    const first = headers.get("Authorization")?.endsWith("A")
    if (init.method === "POST") {
      accepted = true
      return Response.json({ accepted: true })
    }
    return Response.json({ ...form, guest_id: first ? "g1" : "g2",
      submission: accepted && first && headers.has("X-CC-Participant") ? submission : undefined })
  })
  vi.stubGlobal("fetch", fetch)
  const second = new URL(base + "#" + "B".repeat(32))
  render(<>{view()}{view()}{view(second)}</>)
  await waitFor(() => expect(screen.getAllByLabelText("备注")).toHaveLength(3))
  expect(screen.getAllByText("提交后，分享人会收到你的回答。")).toHaveLength(3)
  expect(screen.getAllByRole("button", { name: "提交" })[0]).toHaveClass("bg-primary")
  const fields = screen.getAllByLabelText("备注")
  fireEvent.change(fields[0], { target: { value: "个人备注" } })
  expect(fields[1]).toHaveValue("个人备注")
  expect(fields[2]).toHaveValue("")
  expect(JSON.stringify(localStorage)).not.toContain(invite.hash.slice(1))
  for (const [, init] of fetch.mock.calls.slice(0, 2)) expect(new Headers(init.headers).has("X-CC-Participant")).toBe(false)
  const ids = fetch.mock.calls.slice(2).map(([, init]) => new Headers(init.headers).get("X-CC-Participant"))
  expect(new Set(ids).size).toBe(2)
  expect(ids[0]).toMatch(/^[a-f0-9]{32}$/)
  fireEvent.click(screen.getAllByRole("button", { name: "提交" })[0])
  await waitFor(() => expect(screen.getAllByText("已提交")).toHaveLength(2))
  expect(screen.getAllByText("提交")).toHaveLength(1)
  const posts = fetch.mock.calls.filter(([, init]) => init.method === "POST")
  expect(posts).toHaveLength(1)
  const body = JSON.parse(String(posts[0][1].body))
  expect(body.data_model).toEqual({ note: "个人备注" })
  expect(body).not.toHaveProperty("instance_id")
  expect(screen.getByLabelText("备注")).toHaveValue("")
  expect(JSON.stringify(localStorage)).not.toContain("个人备注")
})

it("试算也回传给分享人，同名提交选项不自动突出其中一项", async () => {
  const extra = messages()
  const items = extra[0].createSurface.components
  items[0].children!.push("later", "preview")
  items.push(
    { id: "later", component: "Button", child: "skip", action: { event: { name: "confirm" } } },
    { id: "skip", component: "Text", text: "改天" },
    { id: "preview", component: "Button", child: "check", action: { event: { name: "preview" } } },
    { id: "check", component: "Text", text: "试算" },
  )
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({ ...form, messages: extra })))
  render(view(new URL(base + "#" + "P".repeat(32))))
  expect(await screen.findByText("试算和提交都会将填写内容发给分享人。")).toBeVisible()
  for (const name of ["提交", "改天", "试算"]) {
    expect(screen.getByRole("button", { name })).not.toHaveClass("bg-primary")
  }
})

it("禁止本地存储时只能查看公开题面", async () => {
  vi.stubGlobal("localStorage", undefined)
  const fetch = vi.fn(async () => Response.json(form))
  vi.stubGlobal("fetch", fetch)
  render(view(new URL(base + "#" + "C".repeat(32))))
  expect(await screen.findByLabelText("备注")).toBeDisabled()
  expect(screen.getByText(/当前只能查看表单/)).toBeVisible()
  expect(fetch).toHaveBeenCalledTimes(1)
})

it("转发只带原邀请和说明，从本机空白模板创建新表需另选对话和题目", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({ ...form, submission })))
  vi.spyOn(api, "get").mockImplementation(async path => {
    if (path === "/api/stands") return { stands: [{ id: "root", name: "root", path: "" }] }
    if (path === "/api/subscriptions") return [{ id: "book", name: "读书会" }]
    if (path === "/api/ui/share?instance_id=local&draft=1") return { enabled: false }
    throw new Error(path)
  })
  const post = vi.spyOn(api, "post").mockResolvedValue({ instance_id: "local" })
  render(view())
  fireEvent.click(await screen.findByRole("button", { name: "转发这张表" }))
  const dialog = within(screen.getByRole("dialog"))
  expect(dialog.queryByText("个人备注")).toBeNull()
  fireEvent.click(dialog.getByRole("button", { name: "复制邀请" }))
  const copied = vi.mocked(copyToClipboard).mock.calls[0][0]
  expect(copied).toContain(invite.href)
  expect(copied).not.toContain("个人备注")
  fireEvent.click(dialog.getByRole("button", { name: "关闭" }))
  fireEvent.click(screen.getByRole("button", { name: "我也发起一个" }))
  const editor = within(screen.getByRole("dialog"))
  await editor.findByRole("option", { name: "读书会" })
  fireEvent.change(editor.getByLabelText("接收答卷的对话"), { target: { value: "subscription_id:book" } })
  fireEvent.change(editor.getByLabelText("排期主题"), { target: { value: "新活动" } })
  fireEvent.change(editor.getByLabelText("时间选项"), { target: { value: "周三\n周四" } })
  fireEvent.click(editor.getByRole("button", { name: "创建并分享" }))
  expect(await screen.findByText(/分享服务未开启/)).toBeVisible()
  expect(post).toHaveBeenCalledTimes(1)
  expect(post).toHaveBeenCalledWith("/api/ui/emit", expect.objectContaining({ subscription_id: "book", summary: "新活动" }))
  expect(JSON.stringify(post.mock.calls)).not.toMatch(/聚餐排期|个人备注|forms.example.org/)
})
