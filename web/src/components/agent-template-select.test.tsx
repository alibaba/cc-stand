import { cleanup, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, it, vi } from "vitest"
import { AgentTemplateSelect } from "./agent-template-select"

afterEach(cleanup)
it("selects an installed custom agent from the server catalog", async () => {
 const onChange=vi.fn()
 render(<AgentTemplateSelect id="agent" value="custom-agent" options={["custom-agent", "codex"]} onChange={onChange} />)
 await userEvent.click(screen.getByRole("combobox"))
 await userEvent.click(screen.getByRole("option", { name: "Codex" }))
 expect(onChange).toHaveBeenCalledWith("codex")
})
it("labels the registered Pi type without changing its registry ID", async () => {
 const onChange=vi.fn()
 render(<AgentTemplateSelect id="agent" value="pi" options={["pi", "custom-agent"]} onChange={onChange} />)
 expect(screen.getByRole("combobox")).toHaveTextContent("Pi")
 await userEvent.click(screen.getByRole("combobox"))
 expect(screen.getByRole("option", { name: "custom-agent" })).toBeInTheDocument()
 await userEvent.click(screen.getByRole("option", { name: "Pi" }))
 expect(onChange).toHaveBeenCalledWith("pi")
})
it("keeps a missing configured agent visible without inventing installed choices", async () => {
 render(<AgentTemplateSelect id="agent" value="removed-agent" options={[]} onChange={vi.fn()} />)
 expect(screen.getByText("removed-agent（未安装）")).toBeInTheDocument()
 await userEvent.click(screen.getByRole("combobox"))
 expect(screen.queryByRole("option", {name:"codex"})).not.toBeInTheDocument()
})
