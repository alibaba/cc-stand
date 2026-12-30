import { delegateScript } from "./session-triggers/scenario"
import { scenarioScripts } from "./session-triggers/scenarios"
import type { RoadmapScript } from "../types"

/** 路线图剧本：每个场景一个，顺序同需求文档的场景编号 */
export const roadmapScripts: RoadmapScript[] = [delegateScript, ...scenarioScripts]

export function roadmapHref(id: string, step?: number): string {
  const params = new URLSearchParams({ player: id, tab: "roadmap" })
  if (step !== undefined) params.set("step", String(step))
  return `?${params}`
}
