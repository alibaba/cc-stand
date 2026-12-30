import * as React from "react"
import { cleanup, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, it, vi } from "vitest"
import { AgentModelSelect } from "./agent-model-select"
import { Dialog, DialogContent, DialogTitle } from "./ui/dialog"

afterEach(cleanup)

function ModelField({ onCommit }: { onCommit?: (value: string) => void }) {
  const [model, setModel] = React.useState("custom-model")
  return <><label htmlFor="model">模型</label><AgentModelSelect compact id="model" agentType="codex"
    value={model} onChange={setModel} onCommit={onCommit} /><button>保存</button></>
}

it("selects a preset with the keyboard and preserves custom model input", async () => {
  const user = userEvent.setup()
  const commit = vi.fn()
  render(<ModelField onCommit={commit} />)
  const input = screen.getByRole("combobox", { name: "模型" })
  await user.click(input)
  await user.keyboard("{ArrowDown}{ArrowDown}{Enter}")
  expect(input).toHaveValue("gpt-5.5")
  expect(commit).toHaveBeenLastCalledWith("gpt-5.5")
  expect(screen.queryByRole("listbox")).not.toBeInTheDocument()
  await user.clear(input)
  await user.type(input, " vendor/model ")
  await user.click(screen.getByRole("button", { name: "保存" }))
  expect(input).toHaveValue("vendor/model")
  expect(commit).toHaveBeenLastCalledWith("vendor/model")
  expect(screen.queryByRole("listbox")).not.toBeInTheDocument()
})

it("closes options before closing the containing dialog with Escape", async () => {
  const user = userEvent.setup()
  const change = vi.fn()
  render(<Dialog open onOpenChange={change}><DialogContent aria-describedby={undefined}>
    <DialogTitle>运行器</DialogTitle><ModelField />
  </DialogContent></Dialog>)
  await user.click(screen.getByRole("combobox", { name: "模型" }))
  await user.keyboard("{Escape}")
  expect(screen.queryByRole("listbox")).not.toBeInTheDocument()
  expect(screen.getByRole("combobox", { name: "模型" })).toHaveValue("custom-model")
  expect(change).not.toHaveBeenCalled()
  await user.keyboard("{Escape}")
  expect(change).toHaveBeenCalledWith(false)
})
