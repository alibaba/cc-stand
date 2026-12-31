import { DataModel } from "@a2ui/web_core"

type Message = Record<string, unknown>
export type Submission = {
  version: number
  summary: string
  action: string
  source_component_id?: string
  submitted_at: string
  messages: Message[]
}

export type SurfaceSnapshot = {
  instance_id: string
  version: number
  summary: string
  messages: Message[]
  submit_actions?: string[]
  submission?: Submission
}

export type Form = { key: string; version: number; submitActions: string[]; guest: boolean }

type Component = {
  id: string
  component: string
  variant?: string
  label?: unknown
  placeholder?: unknown
  value?: unknown
  text?: unknown
  options?: { label: unknown; value: string }[]
  child?: string
  children?: string[] | { path: string; componentId: string }
  tabs?: { child: string }[]
  action?: { event?: { name: string } }
  "@accessibility"?: { label?: unknown }
}

function binding(value: unknown, base: string) {
  const ref = value as Message | undefined
  const path = ref?.["@path"] ?? ref?.path
  if (typeof path === "string") return path === "." || !path ? base : DataModel.resolvePath(path, base)
}

function display(value: unknown): string {
  if (typeof value === "boolean") return value ? "是" : "否"
  if (typeof value === "string" || typeof value === "number") return String(value)
  return ""
}

type Answer = { label: string; answer: string }
type Field = Answer & { path?: string; value: unknown; hidden?: boolean }

// 回执只读组件的字面量和数据绑定。不能把历史快照交给处理器，连标签也可能含函数调用。
export function describeForm(messages: Message[], liveModel?: DataModel) {
  const create = messages[0]?.createSurface as { components?: Component[]; dataModel?: Message } | undefined
  const model = liveModel ?? new DataModel(create?.dataModel)
  const components = new Map(create?.components?.map(c => [c.id, c]))
  const fields: Field[] = []
  const texts = new Map<string, string>()
  const actions: { id: string; name: string; label: string }[] = []
  const visited = new Set<string>()

  function visit(id: string, base = "/", prompt = ""): string | undefined {
    const c = components.get(id)
    const key = base + ":" + id
    if (!c || visited.has(key)) return
    visited.add(key)
    function resolve(value: unknown) {
      const path = binding(value, base)
      return path ? model.get<unknown>(path) : value
    }
    const text = (value: unknown) => display(resolve(value))
    const label = text(c.label) || text(c["@accessibility"]?.label)
    switch (c.component) {
      case "Button": {
        const name = c.action?.event?.name
        if (name) actions.push({ id, name, label: text(components.get(c.child ?? "")?.text) || label || name })
        break
      }
      case "Text": {
        const content = text(c.text)
        texts.set(key, content)
        return content
      }
      case "Progress":
        texts.set(key, [label, text(c.value)].join(" "))
        break
      case "TextField": case "CheckBox": case "Slider": case "DateTimeInput": case "ChoicePicker": {
        const value = resolve(c.value)
        const hidden = c.variant === "obscured"
        const answer = Array.isArray(value)
          ? value.map(item => text(c.options?.find(o => o.value === item)?.label) || display(item)).join("、")
          : display(value)
        fields.push({
          label: label || prompt || text(c.placeholder) || c.id,
          answer: hidden && answer ? "已填写" : answer || "未填写",
          path: binding(c.value, base),
          hidden: hidden || undefined,
          value,
        })
        break
      }
      default:
        if (c.child) visit(c.child, base)
        c.tabs?.forEach(tab => visit(tab.child, base))
        if (Array.isArray(c.children)) {
          // 选择器和滑块可省略 label，题目常放在前一行 Text。
          let previous = ""
          for (const child of c.children) previous = visit(child, base, previous) ?? ""
        } else if (c.children) {
          const { componentId, path } = c.children
          const list = DataModel.resolvePath(path, base)
          const rows = model.get<unknown>(list)
          if (Array.isArray(rows)) rows.forEach((_, i) => visit(componentId, DataModel.resolvePath(String(i), list)))
        }
    }
  }
  visit("root")
  return { fields, texts, actions }
}

type Draft = { version: number; fields: (Field & { path: string })[] }
export type DraftState = { hint: string; canClear?: boolean; previous?: Answer[] }

// 只记实际改过的可编辑字段，不落盘整个快照或未参与填写的数据。
export function watchDraft(form: Form, messages: Message[], model: DataModel, report: (state: DraftState) => void) {
  const defaults = new DataModel(model.get("/"))
  const { key, version } = form
  try {
    const raw = localStorage.getItem(key)
    const draft: Draft | null = raw ? JSON.parse(raw) : null
    if (!draft) report({ hint: "草稿自动保存在此浏览器" })
    else if (version !== draft.version) {
      report({ hint: "表单已更新，重新填写会替换旧草稿", previous: draft.fields, canClear: true })
    } else {
      for (const { path, value } of draft.fields) model.set(path, value)
      report({ hint: "已恢复本地草稿", canClear: true })
    }
  } catch {
    report({ hint: "无法读取本地草稿，请重新填写", canClear: true })
  }

  // 同步写入，切换窗格或刷新无需等待定时器。
  const subscription = model.subscribe("/", () => {
    const changed = describeForm(messages, model).fields.filter(({ path, value }) =>
      path && JSON.stringify(value) !== JSON.stringify(defaults.get(path)))
    const fields = changed.filter(field => !field.hidden && !JSON.stringify(field).includes("/cc-stand/a2ui/#"))
    try {
      if (fields.length) localStorage.setItem(key, JSON.stringify({ version, fields }))
      else localStorage.removeItem(key)
      if (fields.length !== changed.length) report({ hint: "隐藏输入和含邀请链接的字段不会保存", canClear: true })
      else if (fields.length) report({ hint: "草稿已保存在此浏览器", canClear: true })
      else report({ hint: "已清除本地草稿" })
    } catch {
      report({ hint: fields.length ? "草稿保存失败，离开页面会丢失输入" : "无法清除本地草稿，请检查浏览器存储权限", canClear: true })
    }
  })

  return {
    ...form,
    unsubscribe: subscription.unsubscribe,
    clear: () => model.set("/", defaults.get("/")),
  }
}
