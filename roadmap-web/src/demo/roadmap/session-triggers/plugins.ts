// 插件：给 Stand 带来新的触发器、动作、产物类型，有的还带一个页面（侧栏分隔线下的图标）。
// 参照 herdr app 的 mod：一个插件是数据目录 plugins/<id>/ 下的一个文件夹，改完即生效；可以从插件库装，也可以让 Stand 装。
// 全局安装，再按 Stand 授权（和 CC 边界「允许的动作」一个思路）。目录写死在这里（作者、链接是示例），安装状态在 mock 后端。

export type PluginId = "todos" | "calendar" | "crm" | "approval"

export type PluginInfo = {
  id: PluginId
  name: string
  /** 来自哪个平台 */
  source: string
  author: string
  /** 插件库里的地址；让 Stand 装时贴的就是它 */
  url: string
  summary: string
  triggers: string[]
  actions: string[]
  artifacts: string[]
  /** 有页面的插件在侧栏占一个图标 */
  page?: "/todos" | "/calendar"
  /** 需要的授权 */
  permissions: string
  /** 出厂预装，可卸载 */
  preinstalled?: boolean
  /** 官方内置还是社区 GitHub Topic 收录 */
  official?: boolean
  /** 原 GitHub 仓库 Star 数（贡献者 credit） */
  stars?: number
  /** 最近更新时间（ISO8601） */
  updatedAt?: string
}

export type PluginState = { installed: boolean; enabled: boolean; /** 能用的 Stand；不填为全部 */ standIds?: string[] }
export type PluginEntry = PluginInfo & PluginState

export const pluginCatalog: PluginInfo[] = [
  {
    id: "todos", name: "待办", source: "钉钉 / 飞书", author: "cc-stand 官方", url: "plugins.cc-stand.dev/todos", summary: "让 Stand 替你建待办、跟进到期的事。",
    triggers: ["待办快到期时"], actions: ["创建待办", "完成待办"], artifacts: ["待办"], page: "/todos",
    permissions: "读写你的待办", preinstalled: true, official: true,
  },
  {
    id: "calendar", name: "日历", source: "钉钉 / 飞书", author: "cc-stand 官方", url: "plugins.cc-stand.dev/calendar", summary: "按日程触发 Stand，也让它替你约会议。",
    triggers: ["日程开始前"], actions: ["建日程", "改时间"], artifacts: ["日程"], page: "/calendar",
    permissions: "读写你的日历", preinstalled: true, official: true,
  },
  {
    id: "crm", name: "客户管理", source: "外部 CRM", author: "社区 · 周杨", url: "github.com/zhouyang/cc-stand-crm", summary: "商机有变化时通知 Stand，让它记跟进。",
    triggers: ["商机阶段变化时"], actions: ["新建客户", "记录跟进"], artifacts: ["跟进记录"],
    permissions: "读写客户和商机", stars: 128, updatedAt: "2026-12-16T09:00:00Z",
  },
  {
    id: "approval", name: "审批", source: "钉钉", author: "cc-stand 官方", url: "plugins.cc-stand.dev/approval", summary: "有审批等你处理时，Stand 先把材料整理好。",
    triggers: ["有审批待我处理时"], actions: ["整理审批材料"], artifacts: ["审批摘要"],
    permissions: "读你的审批单", official: true, stars: 86, updatedAt: "2026-12-18T08:00:00Z",
  },
]

export function defaultPluginStates(): Record<PluginId, PluginState> {
  return Object.fromEntries(pluginCatalog.map(({ id, preinstalled }) => [id, { installed: Boolean(preinstalled), enabled: true }])) as Record<PluginId, PluginState>
}
