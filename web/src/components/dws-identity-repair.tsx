import * as React from "react"
import { toast } from "sonner"
import { useOverrideSelf } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { isIMEComposing } from "@/lib/ime"
import type { DWSStatusResponse } from "@/types/api"

export function needsIdentityRepair(status?: DWSStatusResponse) {
  return !!status?.authenticated && !!status.version_ok && (
    status.identity_profiles?.some((identity) => !identity.ready)
    || !status.self_ok || !!status.self_degraded
  )
}

// The repair dialog, settings, and onboarding use the same profile-bound save.
export function DwsIdentityRepair({ status, onSaved }: {
  status?: DWSStatusResponse
  onSaved?: () => void
}) {
  const override = useOverrideSelf()
  const [userId, setUserId] = React.useState("")
  const [openId, setOpenId] = React.useState("")
  const [name, setName] = React.useState("")
  const [selectedProfile, setSelectedProfile] = React.useState("")
  const [error, setError] = React.useState("")
  const pending = status?.identity_profiles?.filter((identity) => !identity.ready) ?? []
  const targets = pending.length > 0 ? pending : [{ profile: "", organization: "", ready: false, message: "" }]
  const target = targets.find((identity) => identity.profile === selectedProfile) ?? targets[0]

  const save = (direct: boolean) => {
    const value = (direct ? openId : userId).trim()
    if (!value) {
      setError(direct ? "请填写 openDingTalkId" : "请填写工号")
      return
    }
    setError("")
    override.mutate({
      ...(direct ? { openId: value, name: name.trim() || undefined } : { userId: value }),
      ...(target.profile ? { profile: target.profile } : {}),
    }, {
      onSuccess: (info) => {
        toast.success(`已保存当前账号：${info.name || info.openId || info.userId}`)
        setOpenId("")
        setUserId("")
        setName("")
        onSaved?.()
      },
      onError: (e) => setError(`保存失败：${e.message}`),
    })
  }

  return (
    <div className="mt-3 space-y-3 rounded-md bg-surface-muted px-3 py-3">
      <p className="text-sm font-medium text-text-primary">补全账号身份</p>
      <p className="text-xs leading-relaxed text-text-muted">
        {target.message || "暂时无法自动确认本人身份。公共账号可直接填写 openDingTalkId，无需工号；个人账号也可用工号反推。"}
      </p>
      {targets.length > 1 || target.profile ? (
        <label className="block space-y-1 text-xs text-text-secondary">
          <span>需要补全的账号</span>
          <select
            aria-label="需要补全的账号"
            className="h-9 w-full rounded-md border border-border bg-surface px-2 text-text-primary"
            value={target.profile}
            disabled={override.isPending}
            onChange={(event) => { setSelectedProfile(event.target.value); setOpenId(""); setName(""); setUserId(""); setError("") }}
          >
            {targets.map((identity) => (
              <option key={identity.profile} value={identity.profile}>{identity.organization || (identity.profile ? "组织名称不可用" : "主账号")}{identity.profile ? `（${identity.profile}）` : ""}</option>
            ))}
          </select>
        </label>
      ) : null}
      <form className="space-y-2" onKeyDown={(event) => { if (event.key === "Enter" && isIMEComposing(event)) event.preventDefault() }} onSubmit={(event) => { event.preventDefault(); save(true) }}>
        <Input aria-label="openDingTalkId" placeholder="openDingTalkId" value={openId} onChange={(event) => setOpenId(event.target.value)} />
        <Input aria-label="账号名称（可选）" placeholder="账号名称（可选）" value={name} onChange={(event) => setName(event.target.value)} />
        <Button size="sm" type="submit" loading={override.isPending}>直接保存</Button>
      </form>
      <form className="flex flex-wrap gap-2" onKeyDown={(event) => { if (event.key === "Enter" && isIMEComposing(event)) event.preventDefault() }} onSubmit={(event) => { event.preventDefault(); save(false) }}>
        <Input aria-label="工号" placeholder="工号(如 356259 或 WB12345)" className="min-w-0 flex-1" value={userId} onChange={(event) => setUserId(event.target.value)} />
        <Button size="sm" type="submit" loading={override.isPending}>反推并保存</Button>
      </form>
      {error ? <p role="alert" className="text-xs text-destructive">{error}</p> : null}
      <p className="text-xs text-text-subtle">
        请确认标识属于所选账号。身份保存后立即用于真实消息触发，并在重启后保留。每个账号在本次服务运行期间可成功保存一次；需再次修改时请重启 cc-stand。
      </p>
    </div>
  )
}
