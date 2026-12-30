import { useState } from "react"
import { ShieldAlert } from "lucide-react"
import { useConfig, useUpdateConfig } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { Switch } from "@/components/ui/switch"
import { useNotificationPermission } from "./use-notification-permission"
import { isDemoMode } from "@/demo/transport"
import { errorToast } from "@/lib/error-toast"
import {
  requestNotificationPermission,
  setNotificationEnabled,
} from "@/lib/notifications"
import { useAppStore } from "@/stores/app-store"

export function NotificationSettings() {
  const { permission, supported, refreshPermission } = useNotificationPermission()
  const [requesting, setRequesting] = useState(false)
  const [testResult, setTestResult] = useState("")
  const config = useConfig()
  const update = useUpdateConfig()
  const localEnabled = useAppStore((state) => state.notificationsEnabled)
  const available = supported
  const granted = permission === "granted"
  const enabled = localEnabled && granted && config.data?.notifications?.enabled !== false
  // 浏览器拒绝了权限时，开关显示服务端的设置，让已开着的人还能在这里关掉
  const serverOn = localEnabled && config.data?.notifications?.enabled !== false

  const toggle = async (next: boolean) => {
    if (!config.data) return
    if (next && permission !== "granted") {
      setRequesting(true)
      try {
        const result = await requestNotificationPermission()
        refreshPermission()
        if (result !== "granted") {
          if (result === "denied") errorToast("请在浏览器站点设置中允许通知")
          return
        }
      } catch {
        errorToast("无法请求通知权限")
        return
      } finally {
        setRequesting(false)
      }
    }
    const defaults = { reply_sent: true, draft_ready: true, execution_done: true, failed: true, agent_notify: true }
    update.mutate({
      ...config.data,
      notifications: { ...defaults, ...config.data.notifications, enabled: next },
    }, {
      onSuccess: () => {
        setNotificationEnabled(next)
        useAppStore.getState().setNotificationsEnabled(next)
        setTestResult("")
      },
      onError: (error) => errorToast(`通知设置保存失败：${error.message}`),
    })
  }

  const test = () => {
    if (isDemoMode) {
      setTestResult("演示通知已触发。")
      return
    }
    try {
      const notification = new Notification("cc-stand 通知测试", { body: "浏览器通知已开启。", icon: "/favicon.svg" })
      setTestResult("测试通知已提交，等待系统显示。")
      notification.onshow = () => setTestResult("测试通知已显示。")
      notification.onerror = () => setTestResult("通知未能显示，请检查浏览器和系统通知权限。")
    } catch {
      setTestResult("无法发送通知，请检查浏览器通知权限。")
    }
  }

  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between gap-3">
        <div className="flex items-center gap-2">
          <label htmlFor="browser-notifications" className="text-sm font-medium">通知</label>
          {(!supported || permission !== "granted") && (
            <button type="button" className="inline-flex rounded text-warning hover:text-primary disabled:opacity-50"
              disabled={!supported || requesting || update.isPending || !config.data}
              onClick={() => void toggle(true)}
              aria-label={!supported ? "当前页面不支持通知" : "授权通知"}
              title={!supported ? "浏览器通知需要 HTTPS 或 localhost" : "授权通知"}>
              <ShieldAlert className="size-3.5" aria-hidden />
            </button>
          )}
        </div>
        <div className="flex shrink-0 items-center gap-2">
          {enabled && (
            <Button variant="ghost" size="sm" onClick={test}>测试通知</Button>
          )}
          <Switch id="browser-notifications" checked={permission === "denied" ? serverOn : enabled}
            disabled={!available || !config.data || requesting || update.isPending || (permission === "denied" && !serverOn)}
            onCheckedChange={(next) => void toggle(next)} />
        </div>
      </div>
      {testResult && <p role="status" className="text-xs text-text-muted">{testResult}</p>}
    </div>
  )
}
