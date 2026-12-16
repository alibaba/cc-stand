import { isDemoMode } from "../transport"
import { isRoadmapMode } from "./mode"
import { roadmapScripts } from "./index"

// 路由创建前定好路线图剧本这一步的页面：网址没有指定页面时，打开这一步的页面（含侧栏参数）。
// 必须先于应用模块执行，否则路由记下的是补页面之前的网址。
if (isDemoMode && isRoadmapMode() && !location.hash) {
  const params = new URLSearchParams(location.search)
  const script = roadmapScripts.find(({ id }) => id === params.get("player")) ?? roadmapScripts[0]
  const step = Math.max(0, Math.min(Number(params.get("step")) || 0, script.steps.length - 1))
  const route = script.steps[step]?.route
  if (route) history.replaceState(null, "", `#${route}`)
}
