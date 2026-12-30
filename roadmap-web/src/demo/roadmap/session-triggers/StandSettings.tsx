import { useId, useState } from "react"
import { toast } from "sonner"
import { useConfig } from "@/api/queries"
import { ComboboxSelect } from "@/components/combobox-select"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { StandCharacterPicker } from "@/components/stand-avatar"
import { nextStandCharacter, type Stand } from "./stands"
import { usePatchStand, useStands } from "./api"

export function StandSettings({ stand }: { stand: Stand }) {
  const prefix = useId()
  const config = useConfig()
  const patchStand = usePatchStand()
  const saveSettings = (standId: string, settings: NonNullable<Stand["settings"]>) => patchStand({ standId, settings })
  const saveCharacter = (standId: string, character: NonNullable<Stand["character"]>) => patchStand({ standId, character })
  const fallbackCharacter = nextStandCharacter(useStands().filter(({ id }) => id !== stand.id))
  const [form, setForm] = useState(() => ({
    workDir: stand.settings?.workDir ?? "",
    proxyProfile: stand.settings?.proxyProfile ?? "",
    executionProfile: stand.settings?.executionProfile ?? "",
    executionWorkDir: stand.settings?.executionWorkDir ?? "",
    signature: stand.settings?.signature ?? "",
  }))
  const globalSignature = config.data?.runtime.reply_disclaimer ? config.data.runtime.reply_disclaimer_text : undefined
  const profiles = Object.entries(config.data?.agents ?? {}).map(([value, profile]) => ({
    value, label: `${value} · ${profile.type}${profile.model ? ` · ${profile.model}` : ""}`,
  }))
  const runtimeFields = [
    { title: "Proxy", profile: "proxyProfile", directory: "workDir", defaultProfile: config.data?.default_proxy_agent },
    { title: "Execution", profile: "executionProfile", directory: "executionWorkDir", defaultProfile: config.data?.default_execution_agent },
  ] as const

  return (
    <form aria-label="Stand 设置" className="space-y-7" onSubmit={(event) => {
      event.preventDefault()
      saveSettings(stand.id, {
        ...form,
        workDir: form.workDir.trim(),
        executionWorkDir: form.executionWorkDir.trim(),
        signature: form.signature.trim(),
      })
      toast.success("Stand 设置已保存")
    }}>
      {!stand.global && <div className="max-w-md">
        <StandCharacterPicker name={`${prefix}-character`} legendClassName="mb-4 text-sm font-semibold"
          value={stand.character ?? fallbackCharacter} onChange={(character) => saveCharacter(stand.id, character)} />
      </div>}
      <section aria-labelledby={`${prefix}-signature`} className="max-w-md space-y-2">
        <h3 id={`${prefix}-signature`} className="text-sm font-semibold">署名</h3>
        <Input aria-label="署名" value={form.signature} maxLength={40}
          placeholder={globalSignature ? `跟随全局：${globalSignature}` : `例如：由 ${stand.name} 代发`}
          onChange={(event) => setForm({ ...form, signature: event.target.value })} />
      </section>
      <section aria-labelledby={`${prefix}-runtime`} className="space-y-4">
        <h3 id={`${prefix}-runtime`} className="text-sm font-semibold">Agent</h3>
        <div className="grid gap-x-8 gap-y-5 lg:grid-cols-2">
          {runtimeFields.map(({ title, profile, directory, defaultProfile }) => {
            const options = [{ value: "", label: defaultProfile ? `使用全局默认 · ${defaultProfile}` : "使用全局默认" }, ...profiles]
            return (
              <fieldset key={profile} className="min-w-0 space-y-3">
                <legend className="mb-2 text-sm font-medium">{title}</legend>
                <div className="space-y-1">
                  <label htmlFor={`${prefix}-${profile}`} className="text-sm"><span className="sr-only">{title} </span>Agent</label>
                  <ComboboxSelect id={`${prefix}-${profile}`} value={form[profile]} entries={options} disabled={config.isLoading}
                    onChange={(value) => setForm((current) => ({ ...current, [profile]: value }))}
                    renderButton={() => options.find(({ value }) => value === form[profile])?.label ?? form[profile]}
                    renderEntry={({ label }) => label} />
                </div>
                <label className="block space-y-1 text-sm">
                  <span><span className="sr-only">{title} </span>工作目录</span>
                  <Input value={form[directory]} placeholder="使用默认目录"
                    onChange={(event) => setForm({ ...form, [directory]: event.target.value })} />
                </label>
              </fieldset>
            )
          })}
        </div>
      </section>
      <div className="flex justify-end">
        <Button type="submit" size="sm">保存设置</Button>
      </div>
    </form>
  )
}
