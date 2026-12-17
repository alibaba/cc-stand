import * as React from "react"
import { ApiError } from "@/api/client"
import {
  CC_ACTION_TYPES,
  newCCId,
  usePutCC,
  useStands,
  type CCActionType,
  type CCBoundary,
  type CCRule,
  type CCWhen,
} from "@/api/stands"
import type { SendPolicy } from "@/types/api"
import { SEND_POLICY_OPTIONS } from "@/lib/labels"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input, Textarea } from "@/components/ui/input"
import { Segmented } from "@/components/ui/segmented"
import { Switch } from "@/components/ui/switch"
import { StandPicker } from "@/components/cc/stand-picker"
import { CC_ACTION_LABELS, folderError, isEmptyWhen, normalizeFolder } from "@/components/cc/cc-labels"

type Scope = NonNullable<CCWhen["trigger_scope"]> | ""

interface Draft {
  standId: string
  folder: string
  /** 只对接管 CC 有意义：沿用对话的触发条件（when 为空） */
  inheritWhen: boolean
  scope: Scope
  keywords: string
  prompt: string
  allowAll: boolean
  actions: CCActionType[]
  sendPolicy: SendPolicy
}

function toDraft(rule: CCRule | undefined, takeover: boolean, defaultFolder: string): Draft {
  const when = rule?.when
  const allowed = rule?.boundary?.allowed_actions
  return {
    standId: rule?.stand_id ?? "",
    folder: rule?.folder ?? defaultFolder,
    inheritWhen: takeover && isEmptyWhen(when),
    scope: when?.trigger_scope ?? "",
    keywords: (when?.trigger_keywords ?? []).join("; "),
    prompt: rule?.prompt ?? "",
    allowAll: allowed == null,
    actions: allowed ?? [...CC_ACTION_TYPES],
    sendPolicy: rule?.boundary?.send_policy || "approval",
  }
}

function splitKeywords(text: string): string[] {
  return text
    .split(/[;；]/)
    .map((s) => s.trim())
    .filter(Boolean)
}

export function ccErrorMessage(err: unknown): string {
  if (err instanceof ApiError && err.status === 409) return "这个对话已经交给了别的 Stand"
  if (err instanceof Error) return err.message
  return String(err)
}

/** 新建或修改一条 CC；接管 CC 与叠加 CC 共用 */
export function CCEditorDialog({
  open,
  onOpenChange,
  subscriptionId,
  takeover,
  rule,
  defaultFolder,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  subscriptionId: string
  takeover: boolean
  /** 有值为修改，否则新建 */
  rule?: CCRule
  defaultFolder: string
}) {
  const { stands } = useStands()
  const put = usePutCC()
  const formId = React.useId()
  const [draft, setDraft] = React.useState(() => toDraft(rule, takeover, defaultFolder))
  const [error, setError] = React.useState("")
  const [submitted, setSubmitted] = React.useState(false)

  React.useEffect(() => {
    if (!open) return
    setDraft(toDraft(rule, takeover, defaultFolder))
    setError("")
    setSubmitted(false)
    put.reset()
    // 只在打开时重置草稿
  }, [open])

  const set = (change: Partial<Draft>) => setDraft((d) => ({ ...d, ...change }))
  const keywords = splitKeywords(draft.keywords)
  const customWhen = !(takeover && draft.inheritWhen)
  const standMissing = !draft.standId ? "请选择 Stand" : ""
  const folderProblem = folderError(draft.folder, draft.standId, stands)
  const triggerProblem = customWhen && !draft.scope && keywords.length === 0 ? "至少选一个触发范围或填写关键词" : ""
  const invalid = standMissing || folderProblem || triggerProblem

  const scopeOptions: { value: Scope; label: string }[] = [
    { value: "others", label: "他人" },
    { value: "all", label: "所有人" },
    { value: "me", label: "仅自己" },
    ...(draft.scope === "none" ? [{ value: "none" as Scope, label: "暂不触发" }] : []),
  ]

  function buildRule(): CCRule {
    let when: CCWhen | undefined
    if (customWhen) {
      when = {
        trigger_scope: draft.scope || undefined,
        trigger_keywords: keywords.length ? keywords : undefined,
        // 结构化条件和触发表情这里不编辑，原样保留
        trigger_match: rule?.when?.trigger_match,
        reaction_emoji: rule?.when?.reaction_emoji,
      }
    }
    const boundary: CCBoundary = {}
    if (!draft.allowAll) boundary.allowed_actions = CC_ACTION_TYPES.filter((a) => draft.actions.includes(a))
    if (draft.sendPolicy !== "approval") boundary.send_policy = draft.sendPolicy
    const prompt = draft.prompt.trim()
    return {
      ...rule,
      id: rule?.id ?? newCCId(),
      stand_id: draft.standId,
      folder: normalizeFolder(draft.folder),
      takeover: takeover || undefined,
      state: rule?.state ?? "active",
      source: { kind: "conversation", ref: subscriptionId },
      when,
      prompt: prompt || undefined,
      boundary: Object.keys(boundary).length ? boundary : undefined,
    }
  }

  function submit(e: React.FormEvent) {
    e.preventDefault()
    // 「新建 Stand」对话框的表单经 portal 渲染，提交事件会沿 React 树冒泡到这里
    if (e.target !== e.currentTarget) return
    setSubmitted(true)
    setError("")
    if (invalid) return
    put.mutate(buildRule(), {
      onSuccess: () => onOpenChange(false),
      onError: (err) => setError(ccErrorMessage(err)),
    })
  }

  const title = rule ? "修改 CC" : takeover ? "把对话交给 Stand" : "加一条 CC"
  const description = takeover
    ? "交出后，这个对话的消息都由这个 Stand 处理；撤销后回到原来的方式。"
    : "命中触发条件的消息额外交给这个 Stand 单独处理一轮，不影响对话原来的处理。"

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-w-xl">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <form id={formId} onSubmit={submit} className="-mx-1 min-h-0 space-y-4 overflow-y-auto px-1">
          <Field label="交给哪个 Stand" htmlFor={`${formId}-stand`} error={submitted ? standMissing : ""}>
            <StandPicker id={`${formId}-stand`} value={draft.standId} onChange={(standId) => set({ standId })} />
          </Field>

          <Field
            label="工作子目录"
            htmlFor={`${formId}-folder`}
            hint="Stand 底下的相对路径，这类事的记忆和产出都放在这里；同类的 CC 可以指向同一个目录。"
            error={submitted || draft.folder ? folderProblem : ""}
          >
            <Input
              id={`${formId}-folder`}
              value={draft.folder}
              onChange={(e) => set({ folder: e.target.value })}
              placeholder="如：评审请求"
            />
          </Field>

          <fieldset className="space-y-2">
            <legend className="text-xs font-medium text-text-secondary">触发条件</legend>
            {takeover && (
              <label className="flex items-center gap-2 text-sm text-text-primary">
                <Switch
                  aria-label="沿用对话的触发条件"
                  checked={draft.inheritWhen}
                  onCheckedChange={(inheritWhen) => set({ inheritWhen })}
                />
                沿用对话的触发条件
              </label>
            )}
            {customWhen && (
              <div className="space-y-2">
                <Segmented<Scope>
                  aria-label="触发范围"
                  value={draft.scope}
                  options={scopeOptions}
                  onChange={(scope) => set({ scope: draft.scope === scope ? "" : scope })}
                />
                <Input
                  aria-label="触发关键词"
                  value={draft.keywords}
                  onChange={(e) => set({ keywords: e.target.value })}
                  placeholder="关键词，用分号隔开，如：{me}; 评审"
                />
                {rule?.when?.trigger_match != null && (
                  <p className="text-[11px] text-text-muted">这条 CC 还有结构化触发条件，保存时原样保留。</p>
                )}
                {submitted && triggerProblem && <p className="text-xs text-destructive">{triggerProblem}</p>}
              </div>
            )}
          </fieldset>

          <Field label="交办说明" htmlFor={`${formId}-prompt`}>
            <Textarea
              id={`${formId}-prompt`}
              rows={3}
              value={draft.prompt}
              onChange={(e) => set({ prompt: e.target.value })}
              placeholder="这件事要 Stand 怎么处理，可不填"
            />
          </Field>

          <fieldset className="space-y-2">
            <legend className="text-xs font-medium text-text-secondary">允许的动作</legend>
            <label className="flex items-center gap-2 text-sm text-text-primary">
              <Switch
                aria-label="全部允许"
                checked={draft.allowAll}
                onCheckedChange={(allowAll) => set({ allowAll })}
              />
              全部允许
            </label>
            {!draft.allowAll && (
              <>
                <div role="group" aria-label="允许的动作" className="flex flex-wrap gap-x-4 gap-y-1">
                  {CC_ACTION_TYPES.map((action) => (
                    <label key={action} className="flex items-center gap-1.5 text-sm text-text-primary">
                      <input
                        type="checkbox"
                        className="size-3.5 accent-primary"
                        checked={draft.actions.includes(action)}
                        onChange={(e) =>
                          set({
                            actions: e.target.checked
                              ? [...draft.actions, action]
                              : draft.actions.filter((a) => a !== action),
                          })
                        }
                      />
                      {CC_ACTION_LABELS[action]}
                    </label>
                  ))}
                </div>
                {draft.actions.length === 0 && (
                  <p className="text-[11px] text-text-muted">一个都不选：只整理信息，不对外做任何动作。</p>
                )}
              </>
            )}
          </fieldset>

          <Field label="发送策略" htmlFor={`${formId}-send`}>
            <select
              id={`${formId}-send`}
              value={draft.sendPolicy}
              onChange={(e) => set({ sendPolicy: e.target.value as SendPolicy })}
              className="h-8 w-full rounded-md border border-border bg-surface px-2 text-sm text-text-primary"
            >
              {SEND_POLICY_OPTIONS.map((option) => (
                <option key={option.value} value={option.value}>
                  {option.label}
                  {option.description ? `：${option.description}` : ""}
                </option>
              ))}
            </select>
          </Field>

          {error && (
            <p role="alert" className="text-sm text-destructive">
              {error}
            </p>
          )}
        </form>
        <div className="mt-4 flex justify-end gap-2">
          <Button variant="secondary" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button type="submit" form={formId} loading={put.isPending}>
            保存
          </Button>
        </div>
      </DialogContent>
    </Dialog>
  )
}

function Field({
  label,
  htmlFor,
  hint,
  error,
  children,
}: {
  label: string
  htmlFor: string
  hint?: string
  error?: string
  children: React.ReactNode
}) {
  return (
    <div className="space-y-1">
      <label htmlFor={htmlFor} className="text-xs font-medium text-text-secondary">
        {label}
      </label>
      {children}
      {error ? (
        <p className="text-xs text-destructive">{error}</p>
      ) : hint ? (
        <p className="text-[11px] text-text-muted">{hint}</p>
      ) : null}
    </div>
  )
}
