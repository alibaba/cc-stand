import type { GlobalSettings } from "@/api/queries"
import type { CCRule, StandInfo } from "@/api/stands"
import type { PluginEntry, TodoTask } from "@/stand/plugins"
import type { StandChat } from "@/stand/chat"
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
  todoDemo?: { plugin: PluginEntry; tasks: TodoTask[] }
  subscriptions: Subscription[]
  inbox: InboxItem[]
  messages: Record<string, SubscriptionMessages>
  executionSessions: ExecutionSessionInfo[]
  missions: MissionRecord[]
  config: Config
  settings: GlobalSettings
  daemon: DaemonStatus
  // Stand 与知识库：路径相对 workspace 根目录，根为 ""。每个对话自带一个 Stand（没起名时在 conversations/ 下）和一条接管 CC
  stands: Omit<StandInfo, "description" | "cc_count">[]
  cc: CCRule[]
  // 和 Stand 直接对话（右下角浮标、对话整页）当前所在的会话，按 Stand id；轮次在 inbox 里，带着 chat_session
  standChats: Record<string, Pick<StandChat, "session_id" | "started_at">>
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
