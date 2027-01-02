// 路线图模式：网址里的 player 是某个路线图剧本。旧网址 player=session-triggers（已清理的历史剧本）仍按路线图打开。
/** 路线图剧本的 id；顺序同需求文档的场景编号。vite 的演示入口分流也读这份。 */
export const roadmapPlayerIds = ["delegate", "activity", "tune", "first-contact", "name-stand", "launcher", "new-stand", "prep", "knowledge", "quiet-groups", "new-groups"] as const
export const legacyPlayerIds = ["session-triggers"]

export function isRoadmapMode() {
  const player = new URLSearchParams(location.search).get("player") ?? ""
  return (roadmapPlayerIds as readonly string[]).includes(player) || legacyPlayerIds.includes(player)
}
