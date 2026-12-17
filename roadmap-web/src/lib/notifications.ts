const STORAGE_KEY = "cc-stand-notifications-enabled"

export function isNotificationSupported(): boolean {
  return "Notification" in window
}

export function getNotificationPermission(): NotificationPermission {
  if (!isNotificationSupported()) return "denied"
  return Notification.permission
}

export async function requestNotificationPermission(): Promise<NotificationPermission> {
  if (!isNotificationSupported()) return "denied"
  return Notification.requestPermission()
}

export function isNotificationEnabled(): boolean {
  if (!isNotificationSupported()) return false
  if (Notification.permission !== "granted") return false
  return localStorage.getItem(STORAGE_KEY) !== "false"
}

export function setNotificationEnabled(enabled: boolean): void {
  localStorage.setItem(STORAGE_KEY, enabled ? "true" : "false")
}

export function getNotificationEnabledRaw(): boolean {
  return localStorage.getItem(STORAGE_KEY) !== "false"
}

/**
 * @param force 跳过页面可见性检查，始终弹出通知（用于 Agent 主动推送或需用户注意的事件）
 */
export function showNotification(
  title: string,
  options?: NotificationOptions & { force?: boolean },
): Notification | null {
  if (!isNotificationSupported()) return null
  if (Notification.permission !== "granted") {
    console.debug("[notification] skipped: permission not granted")
    return null
  }
  if (!isNotificationEnabled()) {
    console.debug("[notification] skipped: notifications disabled")
    return null
  }
  if (!options?.force && document.visibilityState === "visible") {
    console.debug("[notification] skipped: page visible (pass force=true to override)")
    return null
  }

  const { force: _, ...notifOptions } = options ?? {}
  const notification = new Notification(title, {
    icon: "/favicon.svg",
    ...notifOptions,
  })

  notification.onclick = () => {
    window.focus()
    notification.close()
  }

  return notification
}
