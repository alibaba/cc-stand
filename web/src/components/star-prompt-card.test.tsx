import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { toast } from "sonner"
import { api, ApiError } from "@/api/client"
import { queryKeys } from "@/api/queries"
import { useAppStore } from "@/stores/app-store"
import type { StarPromptStatus } from "@/types/api"
import { StarPromptCard } from "./star-prompt-card"

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))

const prompt: StarPromptStatus = {
  eligible: true, mode: "gh", completed: false, never_ask: false,
  repo_slug: "alibaba/cc-stand", repo_url: "https://github.com/alibaba/cc-stand",
}

function mount(status: Partial<StarPromptStatus> = {}, subscribed = true) {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } })
  client.setQueryData(queryKeys.subscriptions, subscribed ? [{ id: "sub" }] : [])
  vi.spyOn(api, "get").mockResolvedValue({ ...prompt, ...status })
  render(<QueryClientProvider client={client}><input aria-label="消息" /><StarPromptCard /></QueryClientProvider>)
  return client
}

describe("GitHub Star 提示", () => {
  beforeEach(() => {
    useAppStore.setState({ sseConnected: true })
    vi.spyOn(window, "open").mockReturnValue(null)
    vi.spyOn(api, "post").mockResolvedValue({ ok: true })
  })

  afterEach(() => {
    cleanup()
    useAppStore.setState({ sseConnected: null })
    vi.restoreAllMocks()
    vi.clearAllMocks()
  })

  it("首次连接前和没有订阅时不查询，断线时隐藏已有提示", async () => {
    useAppStore.setState({ sseConnected: null })
    const client = mount({}, false)
    act(() => useAppStore.setState({ sseConnected: true }))
    expect(api.get).not.toHaveBeenCalled()
    act(() => useAppStore.setState({ sseConnected: null }))
    act(() => { client.setQueryData(queryKeys.subscriptions, [{ id: "sub" }]) })
    const input = screen.getByLabelText("消息")
    input.focus()
    expect(api.get).not.toHaveBeenCalled()
    act(() => useAppStore.setState({ sseConnected: true }))
    expect(await screen.findByText("喜欢 cc-stand 吗？")).toBeVisible()
    expect(input).toHaveFocus()
    expect(api.get).toHaveBeenCalledWith("/api/star-prompt")
    expect(api.post).not.toHaveBeenCalled()
    act(() => useAppStore.setState({ sseConnected: false }))
    expect(screen.queryByRole("complementary")).toBeNull()
  })

  it("未达到提示条件时不监听 Escape", async () => {
    const client = mount({ eligible: false })
    await waitFor(() => expect(client.getQueryState(queryKeys.starPrompt)?.status).toBe("success"))
    expect(screen.queryByRole("complementary")).toBeNull()
    fireEvent.keyDown(window, { key: "Escape" })
    expect(api.post).not.toHaveBeenCalled()
  })

  it("只有点击才 Star，等待期间避免重复操作，成功后感谢并隐藏", async () => {
    let finish!: (value: unknown) => void
    vi.mocked(api.post).mockReturnValueOnce(new Promise((resolve) => { finish = resolve }))
    mount()
    const star = await screen.findByRole("button", { name: "一键 Star" })
    expect(api.post).not.toHaveBeenCalled()
    await userEvent.click(star)
    expect(await screen.findByText("正在 Star…")).toBeDisabled()
    fireEvent.keyDown(window, { key: "Escape" })
    expect(api.post).toHaveBeenCalledExactlyOnceWith("/api/star-prompt/star")
    finish({ ok: true, starred: true, mode: "gh", repo_url: prompt.repo_url })
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("感谢支持！已为 alibaba/cc-stand 点亮 Star"))
    expect(screen.queryByRole("complementary")).toBeNull()
    expect(window.open).not.toHaveBeenCalled()
  })

  it.each(["fallback", "error"])("gh 失败时只切换按钮，等本人再点击才打开网页：%s", async (kind) => {
    if (kind === "error") vi.mocked(api.post).mockRejectedValueOnce(new Error("offline"))
    else vi.mocked(api.post).mockResolvedValueOnce({ ok: false, starred: false, fallback_to_web: true, repo_url: prompt.repo_url })
    mount()
    await userEvent.click(await screen.findByText("一键 Star"))
    expect(await screen.findByRole("status")).toHaveTextContent("可直接在浏览器打开 GitHub")
    expect(window.open).not.toHaveBeenCalled()
    expect(toast.success).not.toHaveBeenCalled()
    await userEvent.click(screen.getByText("前往 GitHub Star"))
    expect(window.open).toHaveBeenCalledWith(prompt.repo_url, "_blank", "noopener,noreferrer")
    expect(api.post).toHaveBeenLastCalledWith("/api/star-prompt/dismiss", { action: "opened_web" })
    await waitFor(() => expect(screen.queryByRole("complementary")).toBeNull())
  })

  it("另一标签页已处理时关闭过期提示，不引导再次 Star", async () => {
    vi.mocked(api.post).mockRejectedValueOnce(new ApiError(409, "Star 提示已失效"))
    mount()
    await userEvent.click(await screen.findByText("一键 Star"))
    await waitFor(() => expect(screen.queryByRole("complementary")).toBeNull())
    expect(window.open).not.toHaveBeenCalled()
    expect(toast.success).not.toHaveBeenCalled()
  })

  it("保存失败也先关闭，明确告知不再提示未保存", async () => {
    vi.mocked(api.post).mockRejectedValueOnce(new Error("offline"))
    mount()
    await userEvent.click(await screen.findByText("不再提示"))
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("未能保存选择，下次可能再次提示"))
    expect(screen.queryByRole("complementary")).toBeNull()
  })

  it("网页模式只打开仓库并记录 opened_web", async () => {
    mount({ mode: "web" })
    await userEvent.click(await screen.findByText("前往 GitHub Star"))
    expect(window.open).toHaveBeenCalledWith(prompt.repo_url, "_blank", "noopener,noreferrer")
    expect(api.post).toHaveBeenCalledExactlyOnceWith("/api/star-prompt/dismiss", { action: "opened_web" })
    expect(toast.success).not.toHaveBeenCalled()
    await waitFor(() => expect(screen.queryByRole("complementary")).toBeNull())
  })

  it.each([["稍后再说", "later"], ["不再提示", "never"], ["关闭提示，稍后再说", "later"]])("%s", async (name, action) => {
    mount()
    await userEvent.click(await screen.findByRole("button", { name }))
    expect(api.post).toHaveBeenCalledExactlyOnceWith("/api/star-prompt/dismiss", { action })
    await waitFor(() => expect(screen.queryByRole("complementary")).toBeNull())
  })

  it("Escape 跳过输入法组词和已被处理的按键", async () => {
    mount()
    await screen.findByText("喜欢 cc-stand 吗？")
    const prevented = new KeyboardEvent("keydown", { key: "Escape", cancelable: true })
    prevented.preventDefault()
    fireEvent(window, prevented)
    fireEvent.keyDown(window, { key: "Escape", isComposing: true })
    fireEvent.keyDown(window, { key: "Escape", keyCode: 229 })
    expect(api.post).not.toHaveBeenCalled()
    fireEvent.keyDown(window, { key: "Escape" })
    await waitFor(() => expect(api.post).toHaveBeenCalledExactlyOnceWith("/api/star-prompt/dismiss", { action: "later" }))
    expect(screen.queryByRole("complementary")).toBeNull()
  })
})
