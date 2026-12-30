import * as React from "react"
import { ComboboxSelect } from "@/components/combobox-select"
import { Input } from "@/components/ui/input"
import { isIMEComposing } from "@/lib/ime"

type ModelChoice = {
  value: string
  label: string
}

const MODEL_CHOICES: Record<string, ModelChoice[]> = {
  codex: [
    { value: "gpt-5.5", label: "GPT-5.5" },
    { value: "gpt-5.4", label: "GPT-5.4" },
    { value: "gpt-5.4-mini", label: "GPT-5.4 Mini" },
    { value: "gpt-5.3-codex-spark", label: "GPT-5.3 Codex Spark" },
  ],
  claudecode: [
    { value: "opus", label: "Claude Opus" },
    { value: "sonnet", label: "Claude Sonnet" },
    { value: "opus[1m]", label: "Claude Opus 1M" },
    { value: "haiku", label: "Claude Haiku" },
  ],
  qoder: [
    { value: "auto", label: "Auto" },
    { value: "ultimate", label: "Ultimate" },
    { value: "performance", label: "Performance" },
    { value: "efficient", label: "Efficient" },
    { value: "lite", label: "Lite" },
  ],
}

function modelChoicesForAgent(agentType: string): ModelChoice[] {
  return MODEL_CHOICES[agentType.trim().toLowerCase()] ?? []
}

export function AgentModelSelect({
  id,
  agentType,
  value,
  disabled,
  placeholder = "留空使用 agent 默认模型",
  onChange,
  onCommit,
  compact = false,
}: {
  compact?: boolean
  id: string
  agentType: string
  value: string
  disabled?: boolean
  placeholder?: string
  onChange: (value: string) => void
  onCommit?: (value: string) => void
}) {
  const choices = React.useMemo(
    () => modelChoicesForAgent(agentType),
    [agentType],
  )
  const trimmed = value.trim()
  const known = trimmed === "" || choices.some((choice) => choice.value === trimmed)
  const [customEditing, setCustomEditing] = React.useState(!known)
  const [customValue, setCustomValue] = React.useState(known ? "" : trimmed)
  const customInputRef = React.useRef<HTMLInputElement>(null)
  const selectValue = customEditing || !known ? "__custom__" : trimmed
  const selectedChoice = choices.find((choice) => choice.value === trimmed)
  const selectedLabel = selectValue === "__custom__"
    ? "自定义模型..."
    : selectedChoice?.label || placeholder
  const entries = React.useMemo(
    () => [
      { value: "", label: placeholder },
      ...choices,
      { value: "__custom__", label: "自定义模型..." },
    ],
    [choices, placeholder],
  )

  React.useEffect(() => {
    setCustomEditing(!known)
    setCustomValue(known ? "" : trimmed)
  }, [known, trimmed])

  React.useEffect(() => {
    if (compact || !customEditing || disabled) return
    customInputRef.current?.focus()
    customInputRef.current?.select()
  }, [compact, customEditing, disabled])

  const commit = (next: string) => {
    const model = next.trim()
    setCustomEditing(model !== "" && !choices.some((choice) => choice.value === model))
    onChange(model)
    if (onCommit && model !== trimmed) {
      onCommit(model)
    }
  }

  const choose = (next: string) => {
    if (next === "__custom__") {
      setCustomEditing(true)
      setCustomValue(trimmed)
      return
    }
    commit(next)
  }

  if (compact) {
    return (
      <ComboboxSelect id={id} value={value} disabled={disabled} editable
        placeholder="输入或选择模型"
        entries={[{ value: "", label: "默认模型" }, ...choices]}
        renderButton={() => value || "默认模型"}
        renderEntry={(entry) => entry.value || entry.label}
        onChange={onChange}
        onCommit={onCommit} />
    )
  }

  return (
    <div className="space-y-2">
      <ComboboxSelect
        id={id}
        value={selectValue}
        entries={entries}
        disabled={disabled}
        onChange={choose}
        renderButton={() => (
          <span className={trimmed && selectValue !== "__custom__" ? "font-mono" : "text-text-muted"}>
            {selectedLabel}
          </span>
        )}
        renderEntry={(entry) => (
          <div className="flex flex-col">
            <span className={entry.value && entry.value !== "__custom__"
              ? "font-mono text-xs font-medium"
              : "text-xs font-medium"}
            >
              {entry.value && entry.value !== "__custom__" ? entry.value : entry.label}
            </span>
            {entry.value && entry.value !== "__custom__" && (
              <span className="text-xs text-text-muted">{entry.label}</span>
            )}
          </div>
        )}
      />
      {selectValue === "__custom__" && (
        <Input
          ref={customInputRef}
          value={customValue}
          disabled={disabled}
          onChange={(e) => setCustomValue(e.target.value)}
          onBlur={() => commit(customValue)}
          onKeyDown={(e) => {
            if (isIMEComposing(e)) return
            if (e.key === "Enter") {
              e.currentTarget.blur()
            }
          }}
          placeholder="输入供应商模型名"
          className="h-8 font-mono text-xs"
        />
      )}
      <p className="text-[11px] text-text-muted">
        {agentType
          ? choices.length > 0
            ? "预置候选模型，可手填其他供应商模型名。"
            : "该 agent 无预置候选，可手填供应商模型名。"
          : "无法识别 runtime 类型，可使用自定义模型名。"}
      </p>
    </div>
  )
}
