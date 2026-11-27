import { cleanup, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it } from "vitest"
import { ThemeToggle } from "@/components/layout/theme-toggle"
import { TooltipProvider } from "@/components/ui/tooltip"
import { useAppStore } from "@/stores/app-store"

describe("ThemeToggle", () => {
  beforeEach(() => {
    localStorage.clear()
    document.documentElement.classList.remove("dark")
    useAppStore.setState({ theme: "system" })
  })

  afterEach(() => {
    cleanup()
    document.documentElement.classList.remove("dark")
  })

  it("selects and persists the dark theme", async () => {
    const user = userEvent.setup()
    render(
      <TooltipProvider>
        <ThemeToggle />
      </TooltipProvider>,
    )

    await user.click(screen.getByRole("radio", { name: "暗色主题" }))

    expect(useAppStore.getState().theme).toBe("dark")
    expect(localStorage.getItem("cc-stand-theme")).toBe("dark")
    expect(document.documentElement).toHaveClass("dark")
    expect(screen.getByRole("radio", { name: "暗色主题" })).toBeChecked()
  })

  it("selects and persists the light theme", async () => {
    const user = userEvent.setup()
    document.documentElement.classList.add("dark")
    render(
      <TooltipProvider>
        <ThemeToggle />
      </TooltipProvider>,
    )

    await user.click(screen.getByRole("radio", { name: "浅色主题" }))

    expect(useAppStore.getState().theme).toBe("light")
    expect(localStorage.getItem("cc-stand-theme")).toBe("light")
    expect(document.documentElement).not.toHaveClass("dark")
    expect(screen.getByRole("radio", { name: "浅色主题" })).toBeChecked()
  })

  it("keeps system mode available", async () => {
    const user = userEvent.setup()
    useAppStore.setState({ theme: "dark" })
    render(
      <TooltipProvider>
        <ThemeToggle />
      </TooltipProvider>,
    )

    await user.click(screen.getByRole("radio", { name: "跟随系统" }))

    expect(useAppStore.getState().theme).toBe("system")
    expect(localStorage.getItem("cc-stand-theme")).toBe("system")
    expect(screen.getByRole("radio", { name: "跟随系统" })).toBeChecked()
  })
})
