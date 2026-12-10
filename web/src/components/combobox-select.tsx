import * as React from "react"
import { isIMEComposing } from "@/lib/ime"

type ComboboxEntry = {
  value: string
}

const BLUR_CLOSE_DELAY_MS = 120

export function ComboboxSelect<T extends ComboboxEntry>({
  id,
  value,
  entries,
  disabled,
  renderButton,
  renderEntry,
  onChange,
}: {
  id: string
  value: string
  entries: T[]
  disabled?: boolean
  renderButton: () => React.ReactNode
  renderEntry: (entry: T) => React.ReactNode
  onChange: (value: string) => void
}) {
  const listID = `${id}-listbox`
  const closeTimer = React.useRef<number | null>(null)
  const [open, setOpen] = React.useState(false)
  const [activeIndex, setActiveIndex] = React.useState(-1)

  React.useEffect(() => () => {
    if (closeTimer.current != null) {
      window.clearTimeout(closeTimer.current)
    }
  }, [])

  const close = () => {
    setOpen(false)
    setActiveIndex(-1)
  }

  const choose = (next: string) => {
    close()
    onChange(next)
  }

  const scheduleClose = () => {
    if (closeTimer.current != null) {
      window.clearTimeout(closeTimer.current)
    }
    closeTimer.current = window.setTimeout(close, BLUR_CLOSE_DELAY_MS)
  }

  return (
    <div className="relative">
      <button
        id={id}
        type="button"
        role="combobox"
        aria-controls={listID}
        aria-expanded={open}
        disabled={disabled}
        onClick={() => setOpen((next) => !next)}
        onBlur={scheduleClose}
        onKeyDown={(e) => {
          if (isIMEComposing(e)) return
          if (e.key === "ArrowDown") {
            e.preventDefault()
            setOpen(true)
            setActiveIndex((index) => Math.min(index + 1, entries.length - 1))
            return
          }
          if (e.key === "ArrowUp") {
            e.preventDefault()
            setOpen(true)
            setActiveIndex((index) => Math.max(index - 1, 0))
            return
          }
          if (e.key === "Enter" && open && entries[activeIndex]) {
            e.preventDefault()
            choose(entries[activeIndex].value)
            return
          }
          if (e.key === "Escape") {
            close()
          }
        }}
        className="flex h-8 w-full items-center justify-between rounded-md border border-border bg-surface px-2 text-left text-xs text-text-primary outline-none hover:bg-surface-muted focus:ring-1 focus:ring-primary disabled:cursor-not-allowed disabled:opacity-50"
      >
        {renderButton()}
        <span className="text-[10px] text-text-muted" aria-hidden="true">▼</span>
      </button>
      {open && (
        <div
          id={listID}
          role="listbox"
          className="absolute z-50 mt-1 max-h-56 w-full overflow-auto rounded-md border border-border bg-surface p-1 shadow-lg"
        >
          {entries.map((entry, index) => (
            <button
              key={`${entry.value || "__default__"}-${index}`}
              type="button"
              role="option"
              aria-selected={entry.value === value}
              onMouseEnter={() => setActiveIndex(index)}
              onMouseDown={(e) => {
                e.preventDefault()
                choose(entry.value)
              }}
              className={[
                "flex w-full rounded px-2.5 py-2 text-left text-xs",
                index === activeIndex || entry.value === value
                  ? "bg-primary-soft text-primary"
                  : "text-text-primary hover:bg-surface-muted",
              ].join(" ")}
            >
              {renderEntry(entry)}
            </button>
          ))}
        </div>
      )}
    </div>
  )
}
