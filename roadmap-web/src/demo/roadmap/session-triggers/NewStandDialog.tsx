import { useEffect, useState, type FormEvent } from "react"
import { Plus } from "lucide-react"
import { usePromptProfiles } from "@/api/queries"
import { StandCharacterPicker, type StandCharacter } from "@/components/stand-avatar"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Dialog, DialogContent, DialogDescription, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { buildPromptProfileSource } from "@/lib/prompt-profile"
import { nextStandCharacter, useRoadmapView } from "./stands"
import { useCreateStand, useStands } from "./api"

// 和 CC 编辑器里的选择块同一个样子：一行几个，选中的高亮
const presetChipClass = "flex min-h-8 items-center rounded-md px-2.5 text-sm ring-1 ring-border/70 hover:bg-surface-muted peer-checked:bg-primary-soft peer-checked:text-primary peer-checked:ring-primary/40 peer-focus-visible:outline-2 peer-focus-visible:outline-primary"

/** 新建 Stand：默认用图标按钮打开，也可传入文字按钮；compact 是侧栏标题旁的小号「＋」。 */
export function NewStandDialog({ onCreated, triggerLabel, compact = false }: {
  onCreated?: (id: string) => void
  triggerLabel?: string
  compact?: boolean
}) {
  const [open, setOpen] = useState(false)
  // 剧本这一步要求打开新建对话框
  const scriptUi = useRoadmapView((state) => state.scriptUi)
  useEffect(() => {
    if (scriptUi) setOpen(Boolean(scriptUi.newStandOpen))
  }, [scriptUi])
  const createStand = useCreateStand()
  const suggested = nextStandCharacter(useStands())
  const catalog = usePromptProfiles()
  const presets = catalog.data
  // 剧本预先填好的内容；换一份就重新渲染表单
  const draft = scriptUi?.newStandDraft
  const create = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    const fields = new FormData(event.currentTarget)
    const name = String(fields.get("name")).trim()
    if (!name) return
    // 模板可不选：选了就给 SOUL.md 填一份初稿，职责没写时用模板的说明
    const template = presets?.roles.find(({ id }) => id === fields.get("template"))
    const description = String(fields.get("description")).trim() || template?.description || ""
    const created = await createStand.mutateAsync({ name, description, preset: buildPromptProfileSource(template, undefined), character: fields.get("character") as StandCharacter })
    setOpen(false)
    onCreated?.(created.id)
  }

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        {triggerLabel ? (
          <button type="button" className="inline-flex items-center gap-1 rounded-md px-1 py-1 text-xs text-text-secondary hover:text-primary">
            <Plus className="size-3.5" aria-hidden />{triggerLabel}
          </button>
        ) : compact ? (
          <button type="button" aria-label="新建 Stand" title="新建 Stand"
            className="cursor-pointer rounded p-1 text-text-muted transition-colors hover:bg-surface-muted hover:text-text-primary">
            <Plus className="h-3.5 w-3.5" aria-hidden />
          </button>
        ) : (
          <button type="button" aria-label="新建 Stand" title="新建 Stand"
            className="grid size-8 shrink-0 place-items-center rounded-md text-text-muted hover:bg-surface-muted hover:text-text-primary">
            <Plus className="size-4" aria-hidden />
          </button>
        )}
      </DialogTrigger>
      <DialogContent className="overflow-y-auto">
        <DialogTitle>新建 Stand</DialogTitle>
        <DialogDescription className="sr-only">输入名称和职责，选一个形象，可以从模板开始。</DialogDescription>
        <form key={draft?.name ?? "blank"} className="mt-4 space-y-4" onSubmit={create}>
          <label className="block space-y-1 text-sm">
            <span>名称</span>
            <Input name="name" required maxLength={40} defaultValue={draft?.name} />
          </label>
          <label className="block space-y-1 text-sm">
            <span>职责</span>
            <Input name="description" maxLength={80} defaultValue={draft?.description} />
          </label>
          <StandCharacterPicker name="character" defaultValue={draft?.character ?? suggested} />
          {presets ? (
            <fieldset>
              {/* 选了模板就给身份填一份初稿；只放名称，说明在悬停提示里 */}
              <legend className="mb-2 text-sm">模板 <span className="text-xs text-text-muted">可选</span></legend>
              <div className="flex flex-wrap gap-1.5">
                {[{ id: "", label: "空白", description: "只用名称和职责" }, ...presets.roles].map(({ id, label, description }) => (
                  <label key={id || "none"} className="relative cursor-pointer" title={description}>
                    <input type="radio" name="template" value={id} defaultChecked={!id} className="peer sr-only" />
                    <span className={presetChipClass}>{label}</span>
                  </label>
                ))}
              </div>
            </fieldset>
          ) : catalog.isError ? (
            <Button type="button" variant="ghost" onClick={() => void catalog.refetch()}>模板加载失败，重试</Button>
          ) : <p role="status" className="text-xs text-text-muted">正在加载模板…</p>}
          <div className="flex justify-end"><Button type="submit">创建</Button></div>
        </form>
      </DialogContent>
    </Dialog>
  )
}

