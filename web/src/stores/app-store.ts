import { create } from "zustand"
import type { SendPolicyFilter } from "@/lib/labels"
import { getNotificationEnabledRaw } from "@/lib/notifications"
import {
  applyTheme,
  getStoredTheme,
  setStoredTheme,
  type Theme,
} from "@/lib/theme"

// 仅存放本地 UI 状态；服务端数据一律走 TanStack Query。
interface AppState {
  // 发送策略筛选
  sendPolicyFilter: SendPolicyFilter
  setSendPolicyFilter: (filter: SendPolicyFilter) => void

  // 订阅列表关键词搜索（名称/用户/群目标等维度，前端过滤）
  subscriptionQuery: string
  setSubscriptionQuery: (query: string) => void

  focusedInboxId: string | null
  setFocusedInboxId: (id: string | null) => void

  sidebarOpen: boolean
  setSidebarOpen: (open: boolean) => void

  sseConnected: boolean | null // null: 等待首次连接，尚未断线
  setSseConnected: (connected: boolean) => void

  notificationsEnabled: boolean
  setNotificationsEnabled: (enabled: boolean) => void

  // 主题偏好：light / dark / system。system 跟随 OS。
  theme: Theme
  setTheme: (theme: Theme) => void

  // 页面里的提示要求打开全局设置的某一类（如钉钉连接）；打开后清空
  settingsRequest: "connectors" | null
  requestSettings: (section: "connectors" | null) => void
}

export const useAppStore = create<AppState>((set) => ({
  sendPolicyFilter: "all",
  setSendPolicyFilter: (sendPolicyFilter) => set({ sendPolicyFilter }),

  subscriptionQuery: "",
  setSubscriptionQuery: (subscriptionQuery) => set({ subscriptionQuery }),

  focusedInboxId: null,
  setFocusedInboxId: (focusedInboxId) => set({ focusedInboxId }),

  sidebarOpen: false,
  setSidebarOpen: (sidebarOpen) => set({ sidebarOpen }),

  sseConnected: null,
  setSseConnected: (sseConnected) => set({ sseConnected }),

  notificationsEnabled: getNotificationEnabledRaw(),
  setNotificationsEnabled: (notificationsEnabled) =>
    set({ notificationsEnabled }),

  theme: getStoredTheme(),
  setTheme: (theme) => {
    setStoredTheme(theme)
    applyTheme(theme)
    set({ theme })
  },

  settingsRequest: null,
  requestSettings: (settingsRequest) => set({ settingsRequest }),
}))
