import { afterEach, expect, it, vi } from "vitest"
import { api } from "./client"

afterEach(() => { vi.unstubAllGlobals() })

it("sends multipart bytes without JSON encoding or overriding the browser boundary", async () => {
  const fetch = vi.fn().mockResolvedValue(new Response('{"id":"accepted"}', { status: 200 }))
  vi.stubGlobal("fetch", fetch)
  const form = new FormData()
  form.append("images", new File(["image"], "image.png", { type: "image/png" }))
  expect(await api.post("/api/subscriptions/synthetic/agent", form)).toEqual({ id: "accepted" })
  const init = fetch.mock.calls[0][1]
  expect(init.body).toBe(form)
  expect(init.headers).not.toHaveProperty("Content-Type")
})
