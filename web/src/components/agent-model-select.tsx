import * as React from "react"
import { ComboboxSelect } from "@/components/combobox-select"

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
  onChange,
  onCommit,
}: {
  id: string
  agentType: string
  value: string
  disabled?: boolean
  onChange: (value: string) => void
  onCommit?: (value: string) => void
}) {
  const choices = React.useMemo(
    () => modelChoicesForAgent(agentType),
    [agentType],
  )
  // DeepSeek 的模型是完整的 ACP 模型 ID，必须原样保存，不去首尾空格
  const isDeepSeek = agentType.trim().toLowerCase() === "deepseek"

  return (
    <>
      <ComboboxSelect id={id} value={value} disabled={disabled} editable
        preserveWhitespace={isDeepSeek}
        placeholder={isDeepSeek ? "输入完整 ACP 模型 ID" : "输入或选择模型"}
        entries={[{ value: "", label: "默认模型" }, ...choices]}
        renderButton={() => value || "默认模型"}
        renderEntry={(entry) => entry.value || entry.label}
        onChange={onChange}
        onCommit={onCommit} />
      {isDeepSeek && (
        <p className="mt-1.5 text-[11px] text-text-muted">
          留空使用 dsh 原生模型；自定义须填写目录中的完整 ACP 模型 ID，不是 API 模型名。
        </p>
      )}
    </>
  )
}
