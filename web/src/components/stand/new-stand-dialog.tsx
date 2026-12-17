import * as React from "react"
import { useNavigate } from "@tanstack/react-router"
import { toast } from "sonner"
import { ApiError } from "@/api/client"
import { standLabel, useCreateTreeNode, useStands } from "@/api/stands"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input, Textarea } from "@/components/ui/input"
import { errorToast } from "@/lib/error-toast"

const CUSTOM = "__custom__"

export interface CreatedStand {
  id: string
  name: string
  path: string
}

/** 在 workspace 树里新建一个 Stand：指定上级目录和名称，可附 AGENTS.md 初稿 */
export function NewStandDialog({
  open,
  onOpenChange,
  defaultParent = "",
  onCreated,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** 上级目录路径，相对 workspace 根；根为 "" */
  defaultParent?: string
  /** 不传则创建后跳到新 Stand 页面 */
  onCreated?: (stand: CreatedStand) => void
}) {
  const { stands } = useStands()
  const create = useCreateTreeNode()
  const navigate = useNavigate()
  const [name, setName] = React.useState("")
  const [parent, setParent] = React.useState(defaultParent)
  const [custom, setCustom] = React.useState(false)
  const [agents, setAgents] = React.useState("")
  const [error, setError] = React.useState("")

  React.useEffect(() => {
    if (!open) return
    setName("")
    setParent(defaultParent)
    setCustom(false)
    setAgents("")
    setError("")
  }, [open, defaultParent])

  const standPaths = React.useMemo(() => new Set(stands.map((s) => s.path)), [stands])
  // 默认上级不是已有 Stand（普通目录）时，直接用输入框显示
  const showCustom = custom || (stands.length > 0 && !standPaths.has(parent))
  const trimmed = name.trim()
  const parentPath = parent.trim().replace(/^\/+|\/+$/g, "")

  const submit = (e: React.FormEvent) => {
    e.preventDefault()
    if (!trimmed) return
    setError("")
    create.mutate(
      { parent: parentPath, name: trimmed, kind: "stand", ...(agents.trim() ? { agents } : {}) },
      {
        onSuccess: (res) => {
          const stand = { id: res.id ?? "", name: res.name, path: res.path }
          toast.success(`已新建 Stand「${stand.name}」`)
          onOpenChange(false)
          if (onCreated) onCreated(stand)
          else if (stand.id) void navigate({ to: "/stands/$standId", params: { standId: stand.id } })
        },
        onError: (err) => {
          if (err instanceof ApiError && err.status === 409) {
            setError(`${parentPath ? `「${parentPath}」` : "根目录"}下已有叫「${trimmed}」的目录或 Stand，换个名字`)
          } else if (err instanceof ApiError && err.status === 404) {
            setError(`上级目录「${parentPath}」不存在`)
          } else if (err instanceof ApiError && err.status === 400) {
            setError(`名称或路径不合法：${err.message}`)
          } else {
            errorToast(err instanceof Error ? err.message : "新建失败")
          }
        },
      },
    )
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="overflow-y-auto">
        <DialogHeader>
          <DialogTitle>新建 Stand</DialogTitle>
          <DialogDescription>在 workspace 里建一个带 .stand/ 标记的目录；说明写在它的 AGENTS.md。</DialogDescription>
        </DialogHeader>
        <form className="space-y-4" onSubmit={submit}>
          <label className="block space-y-1 text-sm">
            <span className="text-text-secondary">名称</span>
            <Input
              autoFocus
              value={name}
              onChange={(e) => { setName(e.target.value); setError("") }}
              placeholder="例如：评审"
              aria-label="名称"
            />
          </label>
          <div className="space-y-1 text-sm">
            <label htmlFor="new-stand-parent" className="text-text-secondary">放在哪个目录下</label>
            <select
              id="new-stand-parent"
              aria-label="上级"
              className="h-8 w-full rounded-md border border-border bg-surface px-2 text-sm"
              value={showCustom ? CUSTOM : parent}
              onChange={(e) => {
                setError("")
                if (e.target.value === CUSTOM) { setCustom(true); return }
                setCustom(false)
                setParent(e.target.value)
              }}
            >
              {stands.map((s) => (
                <option key={s.id} value={s.path}>
                  {s.path ? `${standLabel(s)} · ${s.path}` : "根"}
                </option>
              ))}
              <option value={CUSTOM}>其他目录…</option>
            </select>
            {showCustom && (
              <Input
                value={parent}
                onChange={(e) => { setParent(e.target.value); setError("") }}
                placeholder="目录路径，相对 workspace 根，如 资料/项目"
                aria-label="上级目录路径"
              />
            )}
          </div>
          <label className="block space-y-1 text-sm">
            <span className="text-text-secondary">
              说明 AGENTS.md <span className="text-xs text-text-muted">可选，之后可在 Stand 页面修改</span>
            </span>
            <Textarea
              rows={5}
              value={agents}
              onChange={(e) => setAgents(e.target.value)}
              placeholder="它负责什么、怎么做、不做什么"
              aria-label="AGENTS.md 初稿"
            />
          </label>
          {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
          <div className="flex justify-end gap-2">
            <Button type="button" variant="ghost" onClick={() => onOpenChange(false)}>取消</Button>
            <Button type="submit" loading={create.isPending} disabled={!trimmed || create.isPending}>创建</Button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  )
}
