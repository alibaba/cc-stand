import { create } from "zustand"
import type { SendPolicyFilter, StatusFilter } from "@/lib/labels"
import {
  getStoredInspectorOpen,
  setStoredInspectorOpen,
} from "@/lib/inspector-storage"
import {
  getStoredSubscriptionGrouping,
  setStoredSubscriptionGrouping,
  type SubscriptionGrouping,
} from "@/lib/sidebar-grouping"
import { getNotificationEnabledRaw } from "@/lib/notifications"
import {
  applyTheme,
  getStoredTheme,
  setStoredTheme,
  type Theme,
} from "@/lib/theme"

// 仅存放本地 UI 状态；服务端数据一律走 TanStack Query。
interface AppState {
  statusFilter: StatusFilter
  setStatusFilter: (filter: StatusFilter) => void

  // 发送策略筛选（订阅级第二维度，与 statusFilter AND 组合）
  sendPolicyFilter: SendPolicyFilter
  setSendPolicyFilter: (filter: SendPolicyFilter) => void

  // 订阅列表关键词搜索（名称/用户/群目标等维度，前端过滤）
  subscriptionQuery: string
  setSubscriptionQuery: (query: string) => void

  // 订阅列表分组方式：按消息类型 / 按钉钉会话分组
  subscriptionGrouping: SubscriptionGrouping
  setSubscriptionGrouping: (grouping: SubscriptionGrouping) => void

  focusedInboxId: string | null
  setFocusedInboxId: (id: string | null) => void

  selectedEventIndex: number | null
  setSelectedEventIndex: (index: number | null) => void

  inspectorOpen: boolean
  setInspectorOpen: (open: boolean) => void

  sidebarOpen: boolean
  setSidebarOpen: (open: boolean) => void

  sseConnected: boolean
  setSseConnected: (connected: boolean) => void

  notificationsEnabled: boolean
  setNotificationsEnabled: (enabled: boolean) => void

  // 主题偏好：light / dark / system。system 跟随 OS。
  theme: Theme
  setTheme: (theme: Theme) => void
}

export const useAppStore = create<AppState>((set) => ({
  statusFilter: "all",
  setStatusFilter: (statusFilter) => set({ statusFilter }),

  sendPolicyFilter: "all",
  setSendPolicyFilter: (sendPolicyFilter) => set({ sendPolicyFilter }),

  subscriptionQuery: "",
  setSubscriptionQuery: (subscriptionQuery) => set({ subscriptionQuery }),

  subscriptionGrouping: getStoredSubscriptionGrouping(),
  setSubscriptionGrouping: (subscriptionGrouping) => {
    setStoredSubscriptionGrouping(subscriptionGrouping)
    set({ subscriptionGrouping })
  },

  focusedInboxId: null,
  setFocusedInboxId: (focusedInboxId) => set({ focusedInboxId }),

  selectedEventIndex: null,
  setSelectedEventIndex: (selectedEventIndex) => set({ selectedEventIndex }),

  inspectorOpen: getStoredInspectorOpen(),
  setInspectorOpen: (inspectorOpen) => {
    setStoredInspectorOpen(inspectorOpen)
    set({ inspectorOpen })
  },

  sidebarOpen: false,
  setSidebarOpen: (sidebarOpen) => set({ sidebarOpen }),

  sseConnected: true,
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
}))
