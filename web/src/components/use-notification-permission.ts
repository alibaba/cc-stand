import { useEffect, useState } from "react"
import { getNotificationPermission, isNotificationSupported } from "@/lib/notifications"

export function useNotificationPermission() {
  const [permission, setPermission] = useState(getNotificationPermission)
  const supported = isNotificationSupported()

  useEffect(() => {
    let disposed = false
    let status: PermissionStatus | undefined
    const refresh = () => setPermission(getNotificationPermission())
    refresh()
    window.addEventListener("focus", refresh)
    document.addEventListener("visibilitychange", refresh)
    if (supported && navigator.permissions) {
      void navigator.permissions.query({ name: "notifications" }).then((result) => {
        if (disposed) return
        status = result
        status.addEventListener("change", refresh)
        refresh()
      }).catch(() => {})
    }
    return () => {
      disposed = true
      window.removeEventListener("focus", refresh)
      document.removeEventListener("visibilitychange", refresh)
      status?.removeEventListener("change", refresh)
    }
  }, [supported])

  return { permission, supported, refreshPermission: () => setPermission(getNotificationPermission()) }
}
