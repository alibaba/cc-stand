import { useEffect } from "react"
import { demoPlayer } from "../../controller"
import { groupReviewRoundId } from "../../data"
import { subscribeDemoApproval } from "../../transport"
import { delegateScript } from "./scenario"

// 剧本「托付一件事」停在「各自起草」时，你在页面上批准了评审 Stand 的草稿，播放器进到下一步
export function RoadmapPlayback() {
  useEffect(() => subscribeDemoApproval((itemId) => {
    const { script, stepIndex } = demoPlayer.getSnapshot()
    if (script.id === delegateScript.id && stepIndex === 3 && itemId === groupReviewRoundId) demoPlayer.next()
  }), [])
  return null
}
