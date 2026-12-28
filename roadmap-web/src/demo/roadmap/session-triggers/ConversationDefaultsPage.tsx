import { ConfigConflictBanner } from "@/components/config-conflict-banner"
import { Sidebar } from "@/components/sidebar/sidebar"
import { ConversationRules } from "./ConversationRules"
import { DefaultDelegationTemplates } from "./DefaultDelegationTemplates"
import { SkippedConversations } from "./SkippedConversations"
import { roadmapPage, roadmapTitle } from "./layout"

// 默认规则页：新私聊、新群聊两份默认 CC，下面是按一类对话设的对话规则，和没有自动建立的对话。消息轮询间隔挪回了设置；跨会话协作不再单独设开关——
// 专职 Stand 本来就跨对话，去别的对话发消息由 CC 边界的「主动发消息」按条管。
export function ConversationDefaultsPage() {
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden sm:flex-row">
      <Sidebar stackedOnMobile />
      <section aria-labelledby="conversation-defaults-title" className="min-h-0 min-w-0 flex-1 overflow-y-auto">
        <div className={`space-y-5 ${roadmapPage}`}>
          <header>
            <h1 id="conversation-defaults-title" className={roadmapTitle}>新对话的默认规则</h1>
            <p className="mt-1 text-sm text-text-muted">自动建立的对话交给谁、怎么处理；对话里单独改过的以对话为准。</p>
          </header>
          <ConfigConflictBanner />
          <DefaultDelegationTemplates />
          <ConversationRules />
          <SkippedConversations />
        </div>
      </section>
    </div>
  )
}
