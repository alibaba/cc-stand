import * as React from "react"
import { ROOT_STAND_ID, standLabel, useStands, type StandInfo } from "@/api/stands"
import { NewStandDialog, type CreatedStand } from "@/components/stand/new-stand-dialog"

const NEW_STAND = "__new_stand__"

function optionLabel(stand: Pick<StandInfo, "id" | "name" | "path">): string {
  if (stand.id === ROOT_STAND_ID) return "根"
  return stand.path && stand.path !== stand.name ? `${standLabel(stand)}（${stand.path}）` : standLabel(stand)
}

/** 选一个 Stand；最后一项「新建 Stand…」打开新建对话框，建好后直接选中 */
export function StandPicker({
  id,
  value,
  onChange,
  disabled,
}: {
  id?: string
  value: string
  onChange: (standId: string) => void
  disabled?: boolean
}) {
  const { stands, isPending } = useStands()
  const [creating, setCreating] = React.useState(false)
  // 新建的 Stand 在列表刷新前先放进选项里
  const [created, setCreated] = React.useState<CreatedStand | null>(null)

  const options = React.useMemo(() => {
    const list: Pick<StandInfo, "id" | "name" | "path">[] = [...stands].sort((a, b) => a.path.localeCompare(b.path))
    if (created && !list.some((s) => s.id === created.id)) list.push(created)
    return list
  }, [stands, created])

  return (
    <>
      <select
        id={id}
        aria-label="交给哪个 Stand"
        value={value}
        disabled={disabled}
        onChange={(e) => {
          if (e.target.value === NEW_STAND) {
            setCreating(true)
            return
          }
          onChange(e.target.value)
        }}
        className="h-8 w-full rounded-md border border-border bg-surface px-2 text-sm text-text-primary disabled:opacity-50"
      >
        {!value && <option value="">{isPending ? "加载中…" : "选择 Stand"}</option>}
        {options.map((stand) => (
          <option key={stand.id} value={stand.id}>
            {optionLabel(stand)}
          </option>
        ))}
        <option value={NEW_STAND}>新建 Stand…</option>
      </select>
      <NewStandDialog
        open={creating}
        onOpenChange={setCreating}
        onCreated={(stand) => {
          setCreated(stand)
          onChange(stand.id)
          setCreating(false)
        }}
      />
    </>
  )
}
