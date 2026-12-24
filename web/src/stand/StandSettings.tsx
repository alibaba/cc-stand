import { useId, useState } from "react"
import { toast } from "sonner"
import { useConfig } from "@/api/queries"
import { ComboboxSelect } from "@/components/combobox-select"
import { Button } from "@/components/ui/button"
import { StandCharacterPicker } from "@/components/stand-avatar"
import { agentTypeLabel } from "@/lib/labels"
import { nextStandCharacter, type Stand } from "./stands"
import { isWorkerProfile } from "./cc"
import { usePatchStand, useStands } from "./api"

export function StandSettings({ stand }: { stand: Stand }) {
  const prefix = useId()
  const config = useConfig()
  const patchStand = usePatchStand()
  const fallbackCharacter = nextStandCharacter(useStands().filter(({ id }) => id !== stand.id))
  const [form, setForm] = useState(() => ({
    proxyAgent: stand.proxyAgent ?? "",
    executionAgent: stand.executionAgent ?? "",
  }))
  const profiles = Object.entries(config.data?.agents ?? {}).filter(([name, profile]) => isWorkerProfile(name, profile.type)).map(([value, profile]) => ({
    value, label: `${value} · ${agentTypeLabel(profile.type)}${profile.model ? ` · ${profile.model}` : ""}`,
  }))
  const runtimeFields = [
    { title: "Proxy", profile: "proxyAgent", defaultProfile: config.data?.default_proxy_agent },
    { title: "Execution", profile: "executionAgent", defaultProfile: config.data?.default_execution_agent },
  ] as const

  return (
    <form aria-label="Stand 设置" className="space-y-7" onSubmit={(event) => {
      event.preventDefault()
      patchStand({ standId: stand.id, ...form }, { onSuccess: () => toast.success("Stand 设置已保存") })
    }}>
      {!stand.global && <div className="max-w-md">
        <StandCharacterPicker name={`${prefix}-character`} legendClassName="mb-4 text-sm font-semibold"
          value={stand.character ?? fallbackCharacter} onChange={(character) => patchStand({ standId: stand.id, character })} />
      </div>}
      <section aria-labelledby={`${prefix}-runtime`} className="space-y-4">
        <h3 id={`${prefix}-runtime`} className="text-sm font-semibold">Agent</h3>
        <div className="grid gap-x-8 gap-y-5 lg:grid-cols-2">
          {runtimeFields.map(({ title, profile, defaultProfile }) => {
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
              </fieldset>
            )
          })}
        </div>
        <p className="text-xs text-text-muted">工作目录就是 Stand 自己的目录{stand.path ? `（${stand.path}）` : ""}，每类 CC 在它底下各用一个子目录。</p>
      </section>
      <div className="flex justify-end">
        <Button type="submit" size="sm">保存设置</Button>
      </div>
    </form>
  )
}
