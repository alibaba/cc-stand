import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import { InstructionBar } from "./message-bubble"

afterEach(() => { cleanup(); vi.restoreAllMocks() })

it.each(["reply_rules", "execution_rules"] as const)("keeps the full input visible and saves it to %s only on request", async (target) => {
  const content = "监控还没回复的话先等，不用重复催问。\n收到实际反馈后再更新进展，保留已经确认的补贴和排期。"
  const sub = { id: "a/b", reply_rules: "先说结论。\n\n", execution_rules: "先核实上下文。", send_policy: "approval" }
  const get = vi.spyOn(api, "get").mockResolvedValue(sub)
  const put = vi.spyOn(api, "put").mockResolvedValue(sub)
  render(<InstructionBar content={content} sender="你" at="2026-09-08T10:36:00+08:00" subscriptionId={sub.id} />)
  const body = screen.getByText(content, { normalizer: (text) => text })
  expect(body).toBeVisible()
  expect(body.parentElement).not.toContainElement(screen.getByText("你"))
  expect(screen.getByText("给 Agent")).toBeVisible()
  expect(screen.queryByRole("button", { name: "存为回复规则" })).not.toBeInTheDocument()
  expect(get).not.toHaveBeenCalled()
  expect(put).not.toHaveBeenCalled()

  const menu = screen.getByRole("button", { name: "存为规则" })
  fireEvent.click(menu)
  expect(menu).toHaveAttribute("aria-expanded", "true")
  expect(get).not.toHaveBeenCalled()
  expect(put).not.toHaveBeenCalled()
  fireEvent.click(screen.getByRole("button", { name: target === "reply_rules" ? "存为回复规则" : "存为执行规则" }))
  await waitFor(() => expect(put).toHaveBeenCalledWith("/api/subscriptions/a%2Fb", {
    ...sub, [target]: sub[target].replace(/\n*$/, "\n") + content,
  }))
  expect(get).toHaveBeenCalledWith("/api/subscriptions/a%2Fb")
  expect(put).toHaveBeenCalledTimes(1)
  expect(await screen.findByText("已保存")).toBeVisible()
  fireEvent.click(menu)
  expect(menu).toHaveAttribute("aria-expanded", "false")
  expect(body).toBeVisible()
})
