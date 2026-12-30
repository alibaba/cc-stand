import type { ReactionScope, SourceType } from "@/types/api"
import { Segmented } from "@/components/ui/segmented"

export function ReactionScopeControl({
  sourceType,
  value,
  disabled,
  onChange,
}: {
  sourceType: SourceType
  value?: ReactionScope
  disabled?: boolean
  onChange: (value: ReactionScope | undefined) => void
}) {
  if (sourceType !== "group") return null
  return (
    <Segmented<ReactionScope>
      aria-label="表情范围"
      value={value ?? "triggered"}
      onChange={(scope) => onChange(scope === "triggered" ? undefined : scope)}
      options={[
        { value: "triggered", label: "所有触发消息" },
        { value: "mentions", label: "仅 @ 我" },
      ]}
      disabled={disabled}
    />
  )
}
