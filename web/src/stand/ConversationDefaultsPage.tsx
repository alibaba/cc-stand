import { ConfigConflictBanner } from "@/components/config-conflict-banner"
import { Sidebar } from "@/components/sidebar/sidebar"
import { DefaultDelegationTemplates } from "./DefaultDelegationTemplates"
import { pageBody, pageTitle } from "./layout"

// 默认规则页：只放新私聊、新群聊两份默认 CC。新对话建立时照着它建接管 CC；之后在对话里改的以对话为准。
export function ConversationDefaultsPage() {
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden sm:flex-row">
      <Sidebar stackedOnMobile />
      <section aria-labelledby="conversation-defaults-title" className="min-h-0 min-w-0 flex-1 overflow-y-auto">
        <div className={`space-y-5 ${pageBody}`}>
          <header>
            <h1 id="conversation-defaults-title" className={pageTitle}>新对话的默认规则</h1>
            <p className="mt-1 text-sm text-text-muted">自动建立的对话交给谁、怎么处理；对话里单独改过的以对话为准。</p>
          </header>
          <ConfigConflictBanner />
          <DefaultDelegationTemplates />
        </div>
      </section>
    </div>
  )
}
