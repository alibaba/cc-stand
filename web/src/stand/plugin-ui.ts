import { create } from "zustand"
import {
  Bell,
  CalendarDays,
  Database,
  FileCheck2,
  FileText,
  Globe,
  ListTodo,
  Puzzle,
  Sparkles,
  Terminal,
  Users,
  Workflow,
  type LucideIcon,
} from "lucide-react"
import type { PluginEntry } from "./plugins"

const PLUGIN_ICONS: Record<string, LucideIcon> = {
  todos: ListTodo,
  calendar: CalendarDays,
  approvals: FileCheck2,
  contacts: Users,
  crm: Users,
  database: Database,
  file: FileText,
  globe: Globe,
  terminal: Terminal,
  workflow: Workflow,
  bell: Bell,
  sparkles: Sparkles,
}

export function resolvePluginIcon(
  plugin: Pick<PluginEntry, "id" | "nav_icon" | "runtime_kind">,
): LucideIcon {
  const key = (plugin.nav_icon || plugin.id || "").toLowerCase()
  if (PLUGIN_ICONS[key]) return PLUGIN_ICONS[key]
  if (key.includes("approv") || key.includes("oa")) return FileCheck2
  if (key.includes("crm") || key.includes("contact") || key.includes("people") || key.includes("graph")) return Users
  if (key.includes("doc") || key.includes("note") || key.includes("wiki") || key.includes("kbase")) return FileText
  if (key.includes("db") || key.includes("sql") || key.includes("data")) return Database
  if (key.includes("flow") || key.includes("ci") || key.includes("aone")) return Workflow
  if (key.includes("bell") || key.includes("alert") || key.includes("remind")) return Bell
  if (plugin.runtime_kind === "cli") return Terminal
  return Puzzle
}

/** 本地已就绪、等待用户确认权限安装的插件（例如全局 Stand 刚写完或放进 plugins/ 的插件） */
export function isPluginPendingInstall(plugin: PluginEntry): boolean {
  return !plugin.installed && !plugin.official && Boolean(plugin.manifest_path)
}

/** 已安装但申请了新权限或文件变了、暂停等待用户重新确认的插件 */
export function isPluginPendingReapproval(plugin: PluginEntry): boolean {
  return plugin.installed && plugin.status === "pending_reapproval"
}

/** 需要用户拍板确认的插件（待确认安装或待重新确认） */
export function isPluginAwaitingAttention(plugin: PluginEntry): boolean {
  return isPluginPendingInstall(plugin) || isPluginPendingReapproval(plugin)
}

/** 官方内置插件（待办/日历）默认固定在主导航，第三方插件安装后默认收在插件菜单里避免撑爆顶栏 */
export function isPluginDefaultPinned(plugin: Pick<PluginEntry, "id" | "official" | "builtin">): boolean {
  return Boolean(plugin.official || plugin.builtin || plugin.id === "todos" || plugin.id === "calendar")
}

const PIN_STORAGE_KEY = "cc-stand-plugin-pins-v1"

function loadPinOverrides(): Record<string, boolean> {
  try {
    const raw = localStorage.getItem(PIN_STORAGE_KEY)
    if (!raw) return {}
    const parsed = JSON.parse(raw)
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
      const out: Record<string, boolean> = {}
      for (const [k, v] of Object.entries(parsed)) {
        if (typeof v === "boolean") out[k] = v
      }
      return out
    }
  } catch {
    // 忽略本地存储读取异常
  }
  return {}
}

function savePinOverrides(overrides: Record<string, boolean>) {
  try {
    localStorage.setItem(PIN_STORAGE_KEY, JSON.stringify(overrides))
  } catch {
    // 忽略隐私模式或配额异常
  }
}

export const usePluginPinStore = create<{
  overrides: Record<string, boolean>
  isPinned: (plugin: Pick<PluginEntry, "id" | "official" | "builtin">) => boolean
  setPinned: (pluginId: string, pinned: boolean) => void
  togglePin: (plugin: Pick<PluginEntry, "id" | "official" | "builtin">) => boolean
}>((set, get) => ({
  overrides: loadPinOverrides(),
  isPinned: (plugin) => {
    const ov = get().overrides
    return plugin.id in ov ? ov[plugin.id] : isPluginDefaultPinned(plugin)
  },
  setPinned: (pluginId, pinned) => {
    const next = { ...get().overrides, [pluginId]: pinned }
    savePinOverrides(next)
    set({ overrides: next })
  },
  togglePin: (plugin) => {
    const nextPinned = !get().isPinned(plugin)
    get().setPinned(plugin.id, nextPinned)
    return nextPinned
  },
}))

/** 全局插件弹层控制：居中沙箱弹窗 + 原地权限确认窗（顶栏菜单、Stand 浮标、待你处理卡片共用） */
export const usePluginOverlayStore = create<{
  modalPluginId: string | null
  confirmPluginId: string | null
  openPluginModal: (pluginId: string) => void
  closePluginModal: () => void
  openPermissionModal: (pluginId: string) => void
  closePermissionModal: () => void
}>((set) => ({
  modalPluginId: null,
  confirmPluginId: null,
  openPluginModal: (pluginId) => set({ modalPluginId: pluginId }),
  closePluginModal: () => set({ modalPluginId: null }),
  openPermissionModal: (pluginId) => set({ confirmPluginId: pluginId }),
  closePermissionModal: () => set({ confirmPluginId: null }),
}))
