import { useNavigate } from "@tanstack/react-router"
import { useSubscriptions } from "@/api/queries"
import { Sidebar } from "@/components/sidebar/sidebar"
import { useAppStore } from "@/stores/app-store"
import { useAllActivity } from "./activity"
import { ActivityList } from "./ConversationActivity"
import { SkippedConversationsHint } from "./SkippedConversations"
import { roadmapPage, roadmapTitle } from "./layout"

// 全局「动态」：全部对话里 Stand 做的一切，与对话侧栏的动态是同一份条目，只是不按对话筛选。
export function RoadmapActivityPage() {
  const subscriptions = useSubscriptions()
  const entries = useAllActivity()
  const navigate = useNavigate()
  const focusRound = useAppStore((state) => state.setFocusedInboxId)
  const conversationName = (id: string) => subscriptions.data?.find(sub => sub.id === id)?.name ?? id

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden sm:flex-row">
      <Sidebar stackedOnMobile />
      <section aria-labelledby="roadmap-activity-title" className="min-h-0 min-w-0 flex-1 overflow-y-auto">
        <div className={roadmapPage}>
          <header className="mb-6">
            <h1 id="roadmap-activity-title" className={roadmapTitle}>动态</h1>
          </header>
          <SkippedConversationsHint />
          <ActivityList entries={entries} conversationName={conversationName} pendingCards
            onOpenReply={({ inboxId, subscriptionId }) => {
              focusRound(inboxId)
              void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId } })
            }}
            onOpenMission={({ missionId, subscriptionId }) =>
              void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId }, search: { mission: missionId } })} />
        </div>
      </section>
    </div>
  )
}
