import * as React from "react"
import { Check, ChevronDown } from "lucide-react"
import { formControlClass, floatingPanelClass } from "./ui/styles"
import { isIMEComposing } from "@/lib/ime"

type ComboboxEntry = {
  value: string
  disabled?: boolean
}

export function ComboboxSelect<T extends ComboboxEntry>({
  id,
  value,
  entries,
  disabled,
  editable = false,
  preserveWhitespace = false,
  placeholder,
  renderButton,
  renderEntry,
  onChange,
  onCommit,
}: {
  id: string
  value: string
  entries: T[]
  disabled?: boolean
  editable?: boolean
  /** 可编辑时，提交的输入默认去掉首尾空格；值必须原样保留时传 true */
  preserveWhitespace?: boolean
  placeholder?: string
  renderButton: () => React.ReactNode
  renderEntry: (entry: T) => React.ReactNode
  onChange: (value: string) => void
  onCommit?: (value: string) => void
}) {
  const listID = `${id}-listbox`
  const root = React.useRef<HTMLDivElement>(null)
  const [open, setOpen] = React.useState(false)
  const [activeIndex, setActiveIndex] = React.useState(-1)

  const close = () => {
    setOpen(false)
    setActiveIndex(-1)
  }

  React.useEffect(() => {
    if (!open) return
    const outside = (event: PointerEvent) => {
      if (!root.current?.contains(event.target as Node)) {
        setOpen(false)
        setActiveIndex(-1)
      }
    }
    document.addEventListener("pointerdown", outside)
    return () => document.removeEventListener("pointerdown", outside)
  }, [open])

  const normalize = (text: string) => preserveWhitespace ? text : text.trim()
  // 可编辑输入拿到焦点时的值（之后是上次提交的值）；提交时没变就不触发 onCommit
  const committed = React.useRef(normalize(value))

  const choose = (next: string) => {
    close()
    onChange(next)
    if (next !== (editable ? committed.current : value)) onCommit?.(next)
    committed.current = next
  }

  const commitInput = () => {
    const next = normalize(value)
    if (next !== value) onChange(next)
    if (next === committed.current) return
    committed.current = next
    onCommit?.(next)
  }

  const onKeyDown = (event: React.KeyboardEvent) => {
    if (isIMEComposing(event)) return
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault()
      setOpen(true)
      setActiveIndex((index) => {
        const direction = event.key === "ArrowDown" ? 1 : -1
        let next = index + direction
        if (next < 0) next = 0
        while (next >= 0 && next < entries.length && entries[next].disabled) next += direction
        return next >= 0 && next < entries.length ? next : index
      })
    } else if (event.key === "Enter" && open && entries[activeIndex] && !entries[activeIndex].disabled) {
      event.preventDefault()
      choose(entries[activeIndex].value)
    } else if (event.key === "Enter" && editable) {
      event.preventDefault()
      close()
      commitInput()
    } else if (event.key === "Escape" && open) {
      event.preventDefault()
      event.stopPropagation()
      close()
    }
  }

  const aria = {
    role: "combobox" as const,
    "aria-controls": listID,
    "aria-expanded": open,
    "aria-activedescendant": open && activeIndex >= 0 ? `${listID}-${activeIndex}` : undefined,
  }
  const arrow = <ChevronDown className={`size-4 shrink-0 text-text-muted transition-transform ${open ? "rotate-180" : ""}`} aria-hidden />

  return (
    <div ref={root} className="relative" data-select-open={open}
      onBlur={(event) => {
        if (event.currentTarget.contains(event.relatedTarget as Node | null)) return
        close()
        if (editable) commitInput()
      }}>
      {editable ? (
        <div className={`${formControlClass} flex w-full items-center !px-0 focus-within:border-primary ${disabled ? "opacity-50" : ""}`}>
          <input {...aria} id={id} value={value} disabled={disabled} placeholder={placeholder}
            aria-autocomplete="list" autoComplete="off"
            className="h-full min-w-0 flex-1 bg-transparent px-2.5 text-sm text-text-primary placeholder:text-text-muted focus-visible:outline-none disabled:cursor-not-allowed"
            onFocus={() => { committed.current = normalize(value) }}
            onClick={() => setOpen(true)}
            onKeyDown={onKeyDown}
            onChange={(event) => {
              onChange(event.target.value)
              setOpen(true)
              setActiveIndex(-1)
            }} />
          <button type="button" tabIndex={-1} disabled={disabled}
            aria-label={open ? "收起选项" : "展开选项"} aria-controls={listID} aria-expanded={open}
            className="flex h-full w-8 shrink-0 items-center justify-center rounded-r-md hover:bg-surface-muted disabled:cursor-not-allowed"
            onMouseDown={(event) => event.preventDefault()}
            onClick={() => setOpen((next) => !next)}>{arrow}</button>
        </div>
      ) : (
        <button {...aria} id={id} type="button" disabled={disabled}
          onClick={() => setOpen((next) => !next)} onKeyDown={onKeyDown}
          className={`${formControlClass} flex w-full items-center justify-between gap-2 text-left hover:bg-surface-muted`}>
          <span className="min-w-0 truncate">{renderButton()}</span>
          {arrow}
        </button>
      )}
      {open && !disabled && (
        <div id={listID} role="listbox"
          className={`${floatingPanelClass} absolute z-50 mt-1 max-h-56 w-full overflow-auto p-1`}>
          {entries.map((entry, index) => (
            <button key={`${entry.value || "__default__"}-${index}`} id={`${listID}-${index}`}
              type="button" role="option" tabIndex={-1} aria-selected={entry.value === value} disabled={entry.disabled}
              onMouseEnter={() => { if (!entry.disabled) setActiveIndex(index) }}
              onMouseDown={(event) => event.preventDefault()}
              onClick={() => choose(entry.value)}
              className={`flex w-full items-center justify-between gap-3 rounded px-2.5 py-2 text-left text-sm disabled:cursor-not-allowed disabled:opacity-50 ${index === activeIndex || entry.value === value ? "bg-primary-soft text-primary" : "text-text-primary hover:enabled:bg-surface-muted"}`}>
              <span className="min-w-0 break-words">{renderEntry(entry)}</span>
              {entry.value === value && <Check className="size-3.5 shrink-0" aria-hidden />}
            </button>
          ))}
        </div>
      )}
    </div>
  )
}
