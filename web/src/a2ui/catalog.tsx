import { Fragment, useId, useState } from "react"
import { A2uiMcpApp, MCP_CATALOG_ID } from "@a2ui/catalog-mcp"
import { createComponentImplementation as define } from "@a2ui/react"
import { Catalog, createFunctionImplementation, type FunctionApi, type ResolvedChildRef } from "@a2ui/web_core"
import { CommonSchemas } from "@a2ui/web_core/v1_0"
import {
  BASIC_FUNCTIONS, ButtonApi, CardApi, CheckBoxApi, ChoicePickerApi, ColumnApi, DateTimeInputApi,
  DividerApi, ListApi, RowApi, SliderApi, TabsApi, TextApi, TextFieldApi,
} from "@a2ui/web_core/catalogs/basic/v1"
import { z } from "zod"
import { Button } from "@/components/ui/button"
import { Input, Textarea } from "@/components/ui/input"
import { cn } from "@/lib/utils"

function childrenOf(children: (string | ResolvedChildRef)[], build: (id: string, path?: string) => React.ReactNode) {
  return children.map(child => {
    const { id, basePath } = typeof child === "string" ? { id: child, basePath: "" } : child
    return <Fragment key={id + ":" + basePath}>{build(id, basePath || undefined)}</Fragment>
  })
}

const justify = {
  start: "justify-start", end: "justify-end", center: "justify-center", spaceAround: "justify-around",
  spaceEvenly: "justify-evenly", spaceBetween: "justify-between", stretch: "justify-stretch",
}
const align = { start: "items-start", center: "items-center", end: "items-end", stretch: "items-stretch" }

function Feedback({ errors }: { errors?: string[] }) {
  return errors?.length ? <span className="text-xs text-destructive">{errors.join("，")}</span> : null
}

// 仅注册本地绘制的组件。文本直接渲染，不读取模型指定的媒体、脚本或网页。
const components = [
  define(TextApi, ({ props }) => (
    <span className={cn("whitespace-pre-wrap break-words", props.variant === "caption" && "text-xs text-text-muted")}>{props.text}</span>
  )),
  ...[ColumnApi, RowApi].map(api => define(api, ({ props, buildChild }) => (
    <div className={cn("flex min-w-0 gap-2.5", api.name === "Row" ? "flex-row flex-wrap" : "flex-col",
      justify[props.justify ?? "start"], align[props.align ?? "stretch"])}>
      {childrenOf(props.children, buildChild)}
    </div>
  ))),
  define(ListApi, ({ props, buildChild }) => (
    <div className={cn("flex gap-2", props.direction === "horizontal" ? "overflow-x-auto" : "flex-col")}>
      {childrenOf(props.children, buildChild)}
    </div>
  )),
  define(CardApi, ({ props, buildChild }) => (
    <div className="rounded-xl border border-border bg-surface p-3 shadow-sm">{buildChild(props.child)}</div>
  )),
  define(DividerApi, () => <hr className="border-border" />),
  define(TabsApi, function Tabs({ props, buildChild }) {
    const [active, setActive] = useState(0)
    const current = props.tabs[active] ?? props.tabs[0]
    return <>
      <div className="mb-2 flex flex-wrap gap-1">{props.tabs.map((tab, index) => (
        <Button key={tab.child} size="sm" variant={tab === current ? "default" : "ghost"} type="button"
          onClick={() => setActive(index)}>{tab.title}</Button>
      ))}</div>
      {current && buildChild(current.child)}
    </>
  }),
  define(ButtonApi, ({ props, buildChild, accessibilityRef }) => (
    <>
      <Button type="button" ref={accessibilityRef} className="h-auto min-h-8 max-w-full py-1 whitespace-normal" disabled={props.isValid === false}
        variant={props.variant === "primary" ? "default" : props.variant === "borderless" ? "ghost" : "secondary"}
        onClick={() => void props.action()}>{buildChild(props.child)}</Button>
      <Feedback errors={props.validationErrors} />
    </>
  )),
  define(TextFieldApi, ({ props, accessibilityRef }) => {
    const field = { ref: accessibilityRef, value: props.value ?? "", placeholder: props.placeholder,
      onChange: (e: React.ChangeEvent<HTMLInputElement | HTMLTextAreaElement>) => props.setValue(e.target.value) }
    return <label className="grid min-w-0 gap-1.5">{props.label}
      {props.variant === "longText" ? <Textarea {...field} /> :
        <Input {...field} type={props.variant === "number" ? "number" : props.variant === "obscured" ? "password" : "text"} />}
      <Feedback errors={props.validationErrors} />
    </label>
  }),
  define(CheckBoxApi, ({ props, accessibilityRef }) => (
    <label className="flex items-center gap-2">
      <input type="checkbox" className="accent-primary" ref={accessibilityRef} checked={!!props.value} onChange={e => props.setValue(e.target.checked)} />
      {props.label}<Feedback errors={props.validationErrors} />
    </label>
  )),
  define(ChoicePickerApi, function ChoicePicker({ props }) {
    const group = useId()
    const multiple = props.variant === "multipleSelection"
    const values: string[] = props.value ?? []
    return <fieldset className="min-w-0">
      <legend className="mb-1.5">{props.label}</legend>
      <div className="flex flex-wrap gap-2">
        {props.options.map(({ label, value }) => {
          const checked = values.includes(value)
          return <label key={value} className={cn("flex cursor-pointer items-center gap-2 rounded-lg border px-2.5 py-1.5",
            checked ? "border-primary/50 bg-primary-soft text-primary" : "border-border hover:bg-surface-muted")}>
            <input type={multiple ? "checkbox" : "radio"} name={group} checked={checked} className="accent-primary"
              onChange={() => props.setValue(multiple ? checked ? values.filter(v => v !== value) : [...values, value] : [value])} />
            {label}
          </label>
        })}
      </div>
      <Feedback errors={props.validationErrors} />
    </fieldset>
  }),
  define(SliderApi, ({ props, accessibilityRef }) => (
    <label className="flex min-w-0 flex-wrap items-center gap-2">{props.label}
      <input ref={accessibilityRef} className="min-w-0 flex-1 accent-primary" type="range" min={props.min} max={props.max}
        step={props.steps ? (props.max - (props.min ?? 0)) / props.steps : undefined}
        value={props.value} onChange={e => props.setValue(e.target.valueAsNumber)} />
      <output>{props.value}</output>
    </label>
  )),
  define(DateTimeInputApi, ({ props, accessibilityRef }) => (
    <label className="grid gap-1.5">{props.label}
      <Input ref={accessibilityRef} type={props.enableTime ? props.enableDate ? "datetime-local" : "time" : "date"}
        min={props.min} max={props.max} value={props.value ?? ""} onChange={e => props.setValue(e.target.value)} />
      <Feedback errors={props.validationErrors} />
    </label>
  )),
  define({ name: "Progress", schema: z.object({
    label: CommonSchemas.DynamicString, value: CommonSchemas.DynamicNumber, max: z.number().positive().optional(),
  }) }, ({ props }) => (
    <label className="grid gap-1">{props.label}
      <progress value={props.value} max={props.max ?? 100} className="h-2 w-full accent-primary" />
    </label>
  )),
]

const functions: FunctionApi[] = [
  ...BASIC_FUNCTIONS.filter(fn => fn.name !== "openUrl"),
  createFunctionImplementation({
    name: "viewportWidth", returnType: "number", allowedCallers: "rendererOrAgent", schema: z.object({}).strict(),
  }, () => window.innerWidth),
  { name: "askStand", returnType: "string", schema: z.object({ question: z.string() }) },
]

const localCatalogs = ["cc-stand", "https://a2ui.org/specification/v1_0/catalogs/basic/catalog.json"]
  .map(id => new Catalog(id, "1.0", components, functions))

// 只注册官方沙箱组件，不提供 MCP 客户端、工具或脚本可调用的函数。
export const catalogs = [...localCatalogs, new Catalog(MCP_CATALOG_ID, "1.0", [A2uiMcpApp], [])]
