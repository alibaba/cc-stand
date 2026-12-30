import { useState } from "react"
import { useInbox, useSubscriptions } from "@/api/queries"
import { OnboardingPanel } from "@/components/dashboard/onboarding-panel"
import { Sidebar } from "@/components/sidebar/sidebar"
import { Button } from "@/components/ui/button"
import { useAllActivity } from "./activity"
import { ActivityQueue } from "./ActivityQueue"
import { pageBody, pageTitle } from "./layout"

export function ActivityPage() {
  const subscriptions = useSubscriptions()
  const inbox = useInbox()
  const entries = useAllActivity()
  const [addOpen, setAddOpen] = useState(false)
  const onboarding = subscriptions.data?.length === 0 && !entries.some(entry => entry.kind === "continuation" || entry.pluginEvent !== undefined)
  const failed = inbox.isError || subscriptions.isError
  const loading = inbox.isLoading || subscriptions.isLoading
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden sm:flex-row">
      <Sidebar addOpen={addOpen} onAddOpenChange={setAddOpen} stackedOnMobile useGuidedFirstSubscription />
      <section aria-labelledby="activity-title" className="@container flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-surface">
        {failed || loading || onboarding ? (
          <div className={pageBody + " overflow-y-auto"}>
            <h1 id="activity-title" className={pageTitle + " mb-6"}>动态</h1>
            {failed ? <p role="alert" className="text-sm text-text-secondary">
              动态暂时无法加载。<Button variant="link" onClick={() => { void inbox.refetch(); void subscriptions.refetch() }}>重新加载</Button>
            </p> : loading ? <p role="status" className="text-sm text-text-muted">正在加载动态…</p> :
              <OnboardingPanel onAddSubscription={() => setAddOpen(true)} />}
          </div>
        ) : <ActivityQueue entries={entries} subscriptions={subscriptions.data ?? []} />}
      </section>
    </div>
  )
}
