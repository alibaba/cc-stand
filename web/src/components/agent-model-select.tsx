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
  qoderclicn: [
    { value: "auto", label: "Auto" },
    { value: "ultimate", label: "Ultimate" },
    { value: "performance", label: "Performance" },
    { value: "efficient", label: "Efficient" },
    { value: "lite", label: "Lite" },
  ],
  kimi: [
    { value: "kimi-for-coding", label: "Kimi for Coding" },
    { value: "kimi-k2.5", label: "Kimi K2.5" },
  ],
  qwen: [
    { value: "qwen3-coder-plus", label: "Qwen3 Coder Plus" },
    { value: "qwen-max-latest", label: "Qwen Max Latest" },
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
}: {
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
  const isDeepSeek = agentType.trim().toLowerCase() === "deepseek"
  const modelValue = isDeepSeek ? value : value.trim()
  const known = modelValue === "" || choices.some((choice) => choice.value === modelValue)
  const [customEditing, setCustomEditing] = React.useState(!known)
  const [customValue, setCustomValue] = React.useState(known ? "" : modelValue)
  const customInputRef = React.useRef<HTMLInputElement>(null)
  const selectValue = customEditing || !known ? "__custom__" : modelValue
  const selectedChoice = choices.find((choice) => choice.value === modelValue)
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
    setCustomValue(known ? "" : modelValue)
  }, [known, modelValue])

  React.useEffect(() => {
    if (!customEditing || disabled) return
    customInputRef.current?.focus()
    customInputRef.current?.select()
  }, [customEditing, disabled])

  const commit = (next: string) => {
    const model = isDeepSeek ? next : next.trim()
    setCustomEditing(model !== "" && !choices.some((choice) => choice.value === model))
    onChange(model)
    if (onCommit && model !== modelValue) {
      onCommit(model)
    }
  }

  const choose = (next: string) => {
    if (next === "__custom__") {
      setCustomEditing(true)
      setCustomValue(modelValue)
      return
    }
    commit(next)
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
          <span className={modelValue && selectValue !== "__custom__" ? "font-mono" : "text-text-muted"}>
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
          placeholder={isDeepSeek ? "输入完整 ACP 模型 ID" : "输入供应商模型名"}
          className="h-8 font-mono text-xs"
        />
      )}
      <p className="text-[11px] text-text-muted">
        {isDeepSeek
          ? "留空使用 dsh 原生模型；自定义须填写目录中的完整 ACP 模型 ID，不是 API 模型名。"
          : agentType
            ? choices.length > 0
              ? "预置候选模型，可手填其他供应商模型名。"
              : "该 agent 无预置候选，可手填供应商模型名。"
            : "无法识别 runtime 类型，可使用自定义模型名。"}
      </p>
    </div>
  )
}
