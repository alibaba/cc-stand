import { useLayoutEffect, useState } from "react"
import { useSubscriptions } from "@/api/queries"
import { useStandById } from "@/api/stands"
import { CrossOrgAuthorizeBar, ExternalOrgSecurityNotice } from "@/components/inbox/cross-org-notice"
import { MissionPanelBody } from "@/components/missions/mission-panel"
import { Timeline } from "@/components/timeline/timeline"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import { KnowledgePane } from "@/stand/KnowledgePage"
import { StandChat } from "@/stand/StandChatPage"
import { useStand } from "@/stand/api"
import { useBubbleIdentity } from "@/stand/bubble-identity"
import { PaneEditing, type PaneEditor, type PaneEditors } from "./editing"
import { knowledgeResource } from "./ResourcePicker"
import type { Pane, Resource } from "./model"

function Missing({ loading, error, retry }: { loading: boolean; error: Error | null; retry: () => void }) {
  return <div className="m-auto max-w-full space-y-2 p-5 text-center text-sm text-text-muted">
    <p role="status" className="break-words">{loading ? "正在载入…" : error?.message || "内容已移除，请切换窗格内容。"}</p>
    {error && <Button variant="secondary" size="sm" onClick={retry}>重新加载</Button>}
  </div>
}

function StandPane({ id }: { id: string }) {
  const stand = useStand(id)
  const query = useStandById(id)
  if (!stand) return <Missing loading={query.isLoading} error={query.error} retry={query.refetch} />
  return <StandChat stand={stand} compact />
}

function ConversationPane({ id }: { id: string }) {
  const query = useSubscriptions()
  const subscription = query.data?.find(sub => sub.id === id)
  const identity = useBubbleIdentity()
  const [mission, setMission] = useState<string>()
  if (!subscription) return <Missing loading={query.isLoading} error={query.error} retry={query.refetch} />
  return <>
    {subscription.enabled === false && <div className="px-3 py-1.5 text-xs text-warning">该对话已暂停</div>}
    <ExternalOrgSecurityNotice subscription={subscription} className="mx-2 mt-2" />
    <CrossOrgAuthorizeBar subscription={subscription} className="mx-2 mt-2" />
    <Timeline subscription={subscription} compact onOpenMission={setMission} bubbleIdentity={identity} />
    {mission && <Dialog open onOpenChange={open => { if (!open) setMission(undefined) }}>
      <DialogContent aria-describedby={undefined}>
        <DialogTitle>事项详情</DialogTitle>
        <div className="min-h-0 overflow-y-auto">
          <MissionPanelBody subscriptionId={id} view={{ kind: "detail", id: mission }} selectedId={mission} onSelect={setMission} />
        </div>
      </DialogContent>
    </Dialog>}
  </>
}

// 草稿只跟随本窗格，切换资源时重新挂载对应的编辑器。
export function PaneContent({ pane, onChange, active, editors }: {
  pane: Pane; onChange: (resource: Resource) => void; active: boolean; editors?: PaneEditors
}) {
  const [editor] = useState<PaneEditor>(() => ({ drafts: new Map() }))
  useLayoutEffect(() => {
    if (!editors) return
    editors.set(pane.id, editor)
    return () => { editors.delete(pane.id) }
  }, [editor, editors, pane.id])
  const { kind, id, title } = pane.resource
  return <PaneEditing.Provider value={editors ? editor : null}>
    <section key={kind + ":" + id} aria-label={title} data-active={active}
      className="flex h-full min-h-0 w-full min-w-0 flex-col overflow-hidden bg-background">
      {kind === "stand" ? <StandPane id={id} />
        : kind === "conversation" ? <ConversationPane id={id} />
        : <KnowledgePane path={id === "/" ? "" : id} onOpen={path => onChange(knowledgeResource(path))} />}
    </section>
  </PaneEditing.Provider>
}
