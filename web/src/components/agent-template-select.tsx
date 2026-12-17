import * as React from "react"
import { ComboboxSelect } from "@/components/combobox-select"
import { agentTypeLabel } from "@/lib/labels"

type AgentTemplateOption = {
  value: string
  label: string
}

export function AgentTemplateSelect({
  id,
  value,
  defaultLabel,
  options,
  disabled,
  onChange,
}: {
  id: string
  value: string
  defaultLabel?: string
  options: string[]
  disabled?: boolean
  onChange: (value: string) => void
}) {
  const entries = React.useMemo<AgentTemplateOption[]>(() => {
    const base = options.map((option) => ({ value: option, label: agentTypeLabel(option) }))
    return defaultLabel ? [{ value: "", label: defaultLabel }, ...base] : base
  }, [defaultLabel, options])
  const selectedLabel =
    entries.find((entry) => entry.value === value)?.label ||
    (value ? `${agentTypeLabel(value)}（未安装）` : defaultLabel || "选择 Agent 类型")

  return (
    <ComboboxSelect
      id={id}
      value={value}
      entries={entries}
      disabled={disabled}
      onChange={onChange}
      renderButton={() => (
        <span className={value ? undefined : "text-text-muted"}>
          {selectedLabel}
        </span>
      )}
      renderEntry={(entry) => (
        <span className={entry.value ? undefined : "text-text-muted"}>
          {entry.label}
        </span>
      )}
    />
  )
}
