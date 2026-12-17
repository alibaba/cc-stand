// 插件：给 Stand 带来新的触发器、动作、产物类型，有的还带一个页面（导航分隔线后的图标）。
// 底座只留了接口（/api/plugins 返回已装的插件），还没有可装的插件。

export type PluginEntry = {
  id: string
  name: string
  summary?: string
  /** 有页面的插件在导航里占一个图标 */
  page?: string
  installed: boolean
  enabled: boolean
}
