import type { DreamSummary, GlobalSettings } from "@/api/queries"
import type { CCRule, StandInfo } from "@/api/stands"
import type {
  Config,
  DaemonStatus,
  ExecutionSessionInfo,
  InboxItem,
  MissionRecord,
  Subscription,
  SubscriptionMessages,
} from "@/types/api"

export interface DemoState {
  subscriptions: Subscription[]
  inbox: InboxItem[]
  messages: Record<string, SubscriptionMessages>
  executionSessions: ExecutionSessionInfo[]
  missions: MissionRecord[]
  config: Config
  settings: GlobalSettings
  daemon: DaemonStatus
  memory: Record<string, Record<string, string>>
  dreams: Record<string, DreamSummary[]>
  // Stand 与知识库：路径相对 workspace 根目录，根为 ""
  stands: Omit<StandInfo, "description" | "cc_count">[]
  cc: CCRule[]
  folders: string[]
  files: Record<string, { content: string; modified_at: string }>
}

export interface DemoScriptStep {
  title: string
  caption: string
  focus?: string
  compose?: string
  draft?: string
  plot: string
  route: string
  operation: string
  decision?: string
  apply: (state: DemoState) => void
}

export interface DemoScript {
  id: string
  name: string
  subtitle: string
  goal: string
  trigger: string
  outcome: string
  stepDurationMs?: number
  setup?: (state: DemoState) => void
  steps: DemoScriptStep[]
}

export interface DemoScriptText extends Omit<DemoScript, "steps" | "setup"> {
  steps: Array<Omit<DemoScriptStep, "apply"> & { mutation: string }>
}
