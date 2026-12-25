import { useState } from "react"
import { useNavigate } from "@tanstack/react-router"
import { ChevronDown } from "lucide-react"
import { useBlockedInbox, useSubscriptions } from "@/api/queries"
import { BlockedPanel } from "@/components/dashboard/blocked-panel"
import { OnboardingPanel } from "@/components/dashboard/onboarding-panel"
import { Sidebar } from "@/components/sidebar/sidebar"
import { useAppStore } from "@/stores/app-store"
import { useAllActivity } from "./activity"
import { ActivityList } from "./ConversationActivity"
import { pageBody, pageTitle } from "./layout"

// 全局「动态」：全部对话里 Stand 做的一切，与对话侧栏的动态是同一份条目，只是不按对话筛选。
// 还没有对话时这里是上手引导；发出去没确认结果的消息单独列在最下面。
export function ActivityPage() {
  const subscriptions = useSubscriptions()
  const entries = useAllActivity()
  const blockedCount = useBlockedInbox().data?.length ?? 0
  const navigate = useNavigate()
  const focusRound = useAppStore((state) => state.setFocusedInboxId)
  const [addOpen, setAddOpen] = useState(false)
  const conversationName = (id: string) => subscriptions.data?.find(sub => sub.id === id)?.name ?? id
  const hasNoSubscriptions = subscriptions.data?.length === 0 && !entries.some(entry => entry.kind === "continuation" || entry.pluginEvent !== undefined)

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden sm:flex-row">
      <Sidebar addOpen={addOpen} onAddOpenChange={setAddOpen} stackedOnMobile useGuidedFirstSubscription />
      <section aria-labelledby="activity-title" className="min-h-0 min-w-0 flex-1 overflow-y-auto">
        <div className={pageBody}>
          <header className="mb-6">
            <h1 id="activity-title" className={pageTitle}>动态</h1>
          </header>
          {hasNoSubscriptions ? <OnboardingPanel onAddSubscription={() => setAddOpen(true)} /> : (
            <ActivityList entries={entries} conversationName={conversationName} pendingCards
              onOpenReply={({ inboxId, subscriptionId }) => {
                focusRound(inboxId)
                void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId } })
              }}
              onOpenMission={({ missionId, subscriptionId }) =>
                void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId }, search: { mission: missionId } })} />
          )}
          {blockedCount > 0 && (
            <details className="group mt-6 rounded-md bg-surface-muted/60">
              <summary className="flex cursor-pointer list-none items-center gap-2 px-3 py-2 text-sm text-text-secondary [&::-webkit-details-marker]:hidden">
                <ChevronDown className="size-4 -rotate-90 group-open:rotate-0" aria-hidden />
                {blockedCount} 条发送待核对
              </summary>
              <div className="px-3 pb-3"><BlockedPanel /></div>
            </details>
          )}
        </div>
      </section>
    </div>
  )
}
