import type { DreamSummary, GlobalSettings } from "@/api/queries"
import type {
  Config,
  DaemonStatus,
  ExecutionSessionInfo,
  InboxItem,
  MissionLedgerEntry,
  MissionRecord,
  Subscription,
  SubscriptionInternalMessage,
  SubscriptionMessages,
} from "@/types/api"

export interface DemoState {
  subscriptions: Subscription[]
  inbox: InboxItem[]
  messages: Record<string, SubscriptionMessages>
  executionSessions: ExecutionSessionInfo[]
  missions: MissionRecord[]
  missionHistory: Record<string, SubscriptionInternalMessage[]>
  missionLedgers: Record<string, MissionLedgerEntry[]>
  config: Config
  settings: GlobalSettings
  daemon: DaemonStatus
  memory: Record<string, Record<string, string>>
  dreams: Record<string, DreamSummary[]>
}

export interface PlaybackStep {
  title: string
  caption: string
  captionTitle?: string
  plot: string
  operation: string
  decision?: string
}

export interface DemoScriptStep extends PlaybackStep {
  route: string
  apply: (state: DemoState) => void
}

export interface ScriptDescription {
  id: string
  name: string
  subtitle: string
  goal: string
  trigger: string
  outcome: string
}

export interface DemoScript extends ScriptDescription {
  track?: never
  setup?: (state: DemoState) => void
  steps: DemoScriptStep[]
}

/** 路线图剧本的一步：可以指定这一步打开的页面（含侧栏参数） */
export interface RoadmapStep extends PlaybackStep {
  route?: string
}

export interface RoadmapScript extends ScriptDescription {
  track: "roadmap"
  route: string
  apply: (stepIndex: number) => void
  steps: RoadmapStep[]
}

export type PlaybackScript = DemoScript | RoadmapScript

export interface DemoScriptText extends Omit<DemoScript, "steps" | "setup"> {
  steps: Array<Omit<DemoScriptStep, "apply"> & { mutation: string }>
}
