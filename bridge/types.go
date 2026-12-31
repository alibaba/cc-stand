package bridge

import (
	"fmt"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

type InboxStatus string

const (
	StatusQueued     InboxStatus = "queued"
	StatusProcessing InboxStatus = "processing"
	StatusDraft      InboxStatus = "draft"
	StatusSent       InboxStatus = "sent"
	StatusIgnored    InboxStatus = "ignored"
	StatusFailed     InboxStatus = "failed"
	// StatusSuperseded 表示该轮被后续轮次接管（消息或执行结果已并入新轮次）。
	StatusSuperseded InboxStatus = "superseded"
	// StatusPendingReply 表示 agent 直接输出文本（如向用户提问、汇报状态），
	// 未调用 CLI 工具。文本仅用户可见，保存在 ReplyDraft 里方便用户改写后发送。
	// 它不是开放待办：前端不计数、不进入“全部”命中导航，也不能被标为 ignored。
	StatusPendingReply InboxStatus = "pending_reply"
)

// openClass reports whether a status is an operator-facing todo, and separately
// whether that verdict was reached by an explicit case.
//
// The second return value exists so a test can prove exhaustiveness: a newly
// declared InboxStatus that nobody classified falls into default and fails the
// guard in types_open_status_test.go, instead of silently becoming "not open" on
// one side of the CLI/Web pair and "open" on the other. Keeping the two answers
// separate is what lets the conservative default coexist with a loud test.
func (s InboxStatus) openClass() (open, classified bool) {
	switch s {
	// Waiting on the operator: a draft to review/send, or a round that failed and
	// needs a decision.
	case StatusDraft, StatusFailed:
		return true, true
	// Not a todo: still running (queued/processing), already terminal
	// (sent/ignored/superseded), or the Agent talking to the operator rather than
	// asking for one (pending_reply — see its declaration above).
	case StatusQueued, StatusProcessing, StatusSent, StatusIgnored,
		StatusSuperseded, StatusPendingReply:
		return false, true
	default:
		return false, false
	}
}

// IsOpen reports whether a round in this status is waiting on the operator.
//
// This is the single source of truth for the "still needs attention" question.
// It lives next to the status constants on purpose: the CLI (`inbox list -open`)
// and the web console badge used to carry one copy each, in two languages, and
// P9 existed precisely because those two copies disagreed about pending_reply.
// web/src/lib/labels.ts isOpenItem is the TypeScript mirror and must be changed
// in lockstep. Two guards cover it, with different scopes AND different reach:
// types_open_status_test.go pins THIS side's exhaustiveness (every declared
// status classified in openClass), while web/scripts/inbox-status-parity.test.mjs
// pins the pair — the Go open set and the TS whitelist must be equal — and runs
// via `cd web && pnpm test` / `make test-web-ci`. Both run in CI: the Go check in
// the test job, the web check in the web job. Classifying a new status only here
// still fails the web guard, so change both sides in the same commit.
//
// Unknown statuses are conservatively NOT open: inventing a todo out of a status
// this build does not understand would put unactionable rows in front of the
// operator, which is the failure mode P9 was filed for.
func (s InboxStatus) IsOpen() bool {
	open, _ := s.openClass()
	return open
}

type Decision struct {
	Action     string `json:"action"`
	Reasoning  string `json:"reasoning"`
	Task       string `json:"task,omitempty"`
	ReplyDraft string `json:"reply_draft,omitempty"`
}

type EventRecord struct {
	At         time.Time              `json:"at"`
	Role       string                 `json:"role"`
	Type       agentruntime.EventType `json:"type"`
	Content    string                 `json:"content,omitempty"`
	ToolName   string                 `json:"tool_name,omitempty"`
	ToolCallID string                 `json:"tool_call_id,omitempty"`
	ToolInput  string                 `json:"tool_input,omitempty"`
	ToolResult string                 `json:"tool_result,omitempty"`
	ToolStatus string                 `json:"tool_status,omitempty"`
	SessionID  string                 `json:"session_id,omitempty"`
	// ExecutionSessionID and ExecID are bridge-owned attribution. SessionID is
	// the provider-native id emitted by the Agent and is not sufficient to
	// distinguish multiple cc-stand execution runs in the same subscription.
	ExecutionSessionID string                      `json:"execution_session_id,omitempty"`
	ExecID             string                      `json:"exec_id,omitempty"`
	RequestID          string                      `json:"request_id,omitempty"`
	Done               bool                        `json:"done"`
	Error              string                      `json:"error,omitempty"`
	InputTokens        int                         `json:"input_tokens,omitempty"`
	OutputTokens       int                         `json:"output_tokens,omitempty"`
	TokenUsage         *agentruntime.TokenCounts   `json:"token_usage,omitempty"`
	Metadata           map[string]any              `json:"metadata,omitempty"`
	RawToolInput       map[string]any              `json:"raw_tool_input,omitempty"`
	Questions          []agentruntime.UserQuestion `json:"questions,omitempty"`
	// Control classifies bridge-owned turn lifecycle records that must remain
	// auditable without becoming Agent/UI tool failures.
	Control string `json:"control,omitempty"`
	// ToolProvenance is populated by the replay recorder only after a paired
	// ToolResult carries a real internal result envelope. Bash source text alone
	// is never execution provenance.
	ToolProvenance string `json:"tool_provenance,omitempty"`
}

// TriggerReaction records a reaction added automatically by the trigger
// lifecycle. Manual react commands are intentionally not represented here.
type TriggerReaction struct {
	MessageID      string     `json:"message_id"`
	OpenMessageID  string     `json:"open_message_id"`
	ConversationID string     `json:"conversation_id"`
	Emoji          string     `json:"emoji"`
	AddedAt        time.Time  `json:"added_at"`
	ManualOverride bool       `json:"manual_override,omitempty"`
	RemovedAt      *time.Time `json:"removed_at,omitempty"`
	RemoveAttempts int        `json:"remove_attempts,omitempty"`
	LastError      string     `json:"last_error,omitempty"`
}

// OwnerCommand preserves the provenance of an explicit command received from IM.
type OwnerCommand struct {
	MessageID string `json:"message_id"`
	Content   string `json:"content"`
}

// InboxItem 是一个处理轮次（round）：5 秒滚动窗内的一批消息共享一次
// proxy 决策和至多一次 execution。Message 保留首条消息以兼容旧数据。
type InboxItem struct {
	// UIActor 标识来客或渲染器回传。本人点击只记录 UIInstanceID。
	UIActor             string                `json:"ui_actor,omitempty"`
	UIInstanceID        string                `json:"ui_instance_id,omitempty"`
	TalkReturnID        string                `json:"talk_return_id,omitempty"`
	TalkID              string                `json:"talk_id,omitempty"`
	TalkGeneration      uint64                `json:"talk_generation,omitempty"`
	SubscriptionMessage *SubscriptionMessage  `json:"subscription_message,omitempty"`
	Continuation        *Continuation         `json:"continuation,omitempty"`
	ID                  string                `json:"id"`
	SubscriptionID      string                `json:"subscription_id"`
	Subscription        string                `json:"subscription"`
	Status              InboxStatus           `json:"status"`
	CreatedAt           time.Time             `json:"created_at"`
	UpdatedAt           time.Time             `json:"updated_at"`
	Message             platformapi.Message   `json:"message"`
	Messages            []platformapi.Message `json:"messages,omitempty"`
	// TriggerReactions contains only reactions successfully added by the
	// automatic trigger path, including the concrete emoji selected for random.
	TriggerReactions []TriggerReaction `json:"trigger_reactions,omitempty"`
	Direct           bool              `json:"direct,omitempty"`
	// ControlOnly marks a control-plane request whose Agent-authored output is
	// never allowed to produce an external side effect.
	ControlOnly bool `json:"control_only,omitempty"`
	// ConsoleOrigin marks an operator instruction entered in the Web control
	// plane. Plain Agent output stays private, while an explicit operator request
	// to publish may still produce an Action Plan under normal send policy.
	ConsoleOrigin bool `json:"console_origin,omitempty"`
	// OwnerCommand identifies a verified self-authored IM command. It does not
	// change ConsoleOrigin or grant additional outbound permissions.
	OwnerCommand *OwnerCommand `json:"owner_command,omitempty"`
	// SteeredTo records an atomic transfer of queued owner input. The source
	// remains an audit record and must never be processed again.
	SteeredTo       string                  `json:"steered_to,omitempty"`
	Source          dingconfig.SourceConfig `json:"source"`
	Mode            string                  `json:"mode"`
	SendPolicy      string                  `json:"send_policy"`
	Decision        *Decision               `json:"decision,omitempty"`
	ExecutionResult string                  `json:"execution_result,omitempty"`
	ReplyDraft      string                  `json:"reply_draft,omitempty"`
	ReplyQuote      bool                    `json:"reply_quote,omitempty"`
	ReplyAtOpenIDs  []string                `json:"reply_at_open_ids,omitempty"`
	ReplyExplicitAt bool                    `json:"reply_explicit_at,omitempty"`
	SentAt          *time.Time              `json:"sent_at,omitempty"`
	// ReactionSentAt records a successful explicit react/react-text side effect
	// during the current ProcessRound invocation. The round remains open so a
	// later reply/execute/ignore can take precedence; if no later terminal action
	// occurs, ProcessRound promotes this timestamp to SentAt and closes as sent.
	ReactionSentAt *time.Time        `json:"reaction_sent_at,omitempty"`
	Error          string            `json:"error,omitempty"`
	Instructions   []UserInstruction `json:"instructions,omitempty"`
	Events         []EventRecord     `json:"events,omitempty"`

	Revision int64 `json:"revision"`
	// TriggeredMessageIDs records which messages opened or explicitly
	// retriggered this episode. Later same-group messages still enter the
	// episode even when they do not match trigger keywords themselves.
	TriggeredMessageIDs []string           `json:"triggered_message_ids,omitempty"`
	ActionPlan          *ActionPlan        `json:"action_plan,omitempty"`
	ActionAttempts      []ActionAttempt    `json:"action_attempts,omitempty"`
	ActionPlanHistory   []ActionPlanRecord `json:"action_plan_history,omitempty"`
	// KnowledgeReads 是这一轮查过的资料和当时的版本，审批草稿时给本人看，不随回复发送。
	KnowledgeReads []KnowledgeRead `json:"knowledge_reads,omitempty"`
	// KnowledgeProposals 是这一轮提的资料修改建议的 id；建议本身和它的状态在版本库里。
	KnowledgeProposals []string `json:"knowledge_proposals,omitempty"`
	// ActionPlanApproved records the operator decision separately from the
	// immutable, model-authored plan payload. In particular, approval must not
	// rewrite ContinueTurn after the card has been presented for review.
	ActionPlanApproved bool `json:"action_plan_approved,omitempty"`
	// UserInterrupted 表示用户主动中断了本轮（等同 Esc）。
	// ProcessRound 优先尊重它：即使 agent 在中断信号到达前又改了 status
	//（如恰好调用 execute 把状态改回 processing），也不再自动重入。
	// 只有显式 reprocess 清除；普通 claimed Round 不得覆盖人工终态。
	UserInterrupted bool `json:"user_interrupted,omitempty"`
	// ACPPromptRecoveryCount is a durable, Round-wide quota. Child/session
	// replacement and other continuation paths must never reset it.
	ACPPromptRecoveryCount int `json:"acp_prompt_recovery_count,omitempty"`

	// DeliveredMsgCount 记录已投递给 agent 的消息数量。
	// 每次 agent turn 完成后推进，保证重入时只发送新增消息。
	//
	// 「delivered」指的是**投递给模型**，不是投递到钉钉：这是 turn 输入游标
	// （turn_input 用 msgs[DeliveredMsgCount:] 取增量），与外发条数无关，因此一个
	// 只发出 1 条钉钉消息的 sent 轮次完全可能带 DeliveredMsgCount=3（该轮聚合了
	// 3 条入站消息）。核对「到底发出去几条、发到哪」只能用 ActionPlan 与
	// ActionAttempt（remote_message_id / sent_at / status），不能用本字段。对外
	// 投影（cc-stand inbox 的 -metadata-only 视图）已把它改名为
	// agent_input_msg_count 以消除这一误读；这里的字段名是持久化状态，不改。
	DeliveredMsgCount int `json:"delivered_msg_count,omitempty"`
	// DeliveredInstrCount 记录已投递给 agent 的引导数量。
	// 与消息共用推进时机，保证引导不重复。
	DeliveredInstrCount int `json:"delivered_instr_count,omitempty"`
	// DeliveredExecutionResult 记录 execution_result 是否已投递给 proxy。
	DeliveredExecutionResult bool `json:"delivered_execution_result,omitempty"`
	// DeliveredExecResultCount 记录已投递给 agent 的 ExecResults 数量。
	DeliveredExecResultCount int `json:"delivered_exec_result_count,omitempty"`
	// DeliveredExecProgressCount 记录已投递给 agent 的 ExecutionProgress 数量。
	DeliveredExecProgressCount int `json:"delivered_exec_progress_count,omitempty"`
	// TerminalPlanReminderCount durably bounds the recovery prompt sent after
	// an execution result turn finishes without a terminal plan.
	TerminalPlanReminderCount int `json:"terminal_plan_reminder_count,omitempty"`
	// SupersededControlReentryCount durably bounds stale-control re-entry. It is
	// independent from legitimate user/instruction re-entry and provider errors.
	SupersededControlReentryCount int `json:"superseded_control_reentry_count,omitempty"`

	// RoundEventOffset 记录当前轮 proxy turn 开始时 Events 的长度。
	// 前端据此只展示当前轮产出的事件，避免跨轮次内容堆叠。
	RoundEventOffset int `json:"round_event_offset,omitempty"`

	// AsyncExec 标记本轮是否已异步派发 execution agent。
	// runClaimedRound 据此决定是否轮询等待结果。
	AsyncExec bool `json:"async_exec,omitempty"`
	// ActiveExecIDs records every detached execution still owned by this round.
	// AsyncExec is the compatibility summary and must equal len(ActiveExecIDs)>0
	// for newly started executions.
	ActiveExecIDs []string `json:"active_exec_ids,omitempty"`

	// ParentID 关联子草稿 item 到原始 round item。
	// proxy agent 对同一轮多次 reply --draft 时，首个草稿留在 parent，
	// 后续草稿创建为 child item（ID 格式 {parentID}-d{N}）。
	ParentID string `json:"parent_id,omitempty"`

	// OriginItemID 关联 execution 结果轮次 / 进度轮次到发起它的那一轮。
	//
	// 一次 execute --detach 会产生两条 item：承载执行结果的确定 ID 轮次
	//（`<sub>-exec-<hash>`）和原始消息轮次（`<sub>-<round>-<seq>`）。终态
	// decision 只落在结果轮次上，运维核对「这轮到底有没有外发」时两个视图
	// 会互相矛盾。OriginItemID 让结果/进度轮次可确定性地回指原始轮次，
	// 不再依赖解析 item ID 前缀这类实现细节。
	OriginItemID string `json:"origin_item_id,omitempty"`

	// ProgramNotification 标记本轮由程序通知入口（`cc-stand subs send
	// --source ...`）建立，而非钉钉消息。它保存去重索引的主键来源
	//（调用方身份、目标订阅、request_id）与请求正文摘要，使同一请求的
	// 重放解析到本条投递记录，而不是新建第二条消息。
	ProgramNotification *ProgramNotificationInfo `json:"program_notification,omitempty"`

	// ExecResults 存放通过 worker 事件队列注入的异步执行结果。
	// 每个结果带有 ExecID 用于关联发起时的 tool call。
	ExecResults []ExecResultEvent `json:"exec_results,omitempty"`
	// ExecutionProgress 只出现在独立 Progress Round 中，供 Proxy 决定
	// ignore 或生成 Action Plan；Execution 本身不能发送外部消息。
	ExecutionProgress []ExecutionProgressEvent `json:"execution_progress,omitempty"`
	// ExecutionProgressStates 只保存在 origin round，持久化每个 exec 的
	// sequence、可见轮次和 input_required 等待状态。
	ExecutionProgressStates []ExecutionProgressState `json:"execution_progress_states,omitempty"`

	// 由 CC 路径处理的轮次记下交给的 Stand 和命中的 CC；旧订阅体系处理的轮次为空。
	StandID   string `json:"stand_id,omitempty"`
	CCID      string `json:"cc_id,omitempty"`
	CCStacked bool   `json:"cc_stacked,omitempty"` // 额外通道，不占对话的消息去重索引
	// 只在业务命中时记录，派生轮次沿用。检查异常不获得该事件的动作权限。
	ScriptHitEventID    int64             `json:"script_hit_event_id,omitempty"`
	ScriptResult        string            `json:"script_result,omitempty"`  // 脚本检查结果的固定文案，与交办要求分离
	ScriptMessage       string            `json:"script_message,omitempty"` // 业务命中附带的外部说明
	TimerDueAt          *time.Time        `json:"timer_due_at,omitempty"`   // 定时 CC 的原计划时刻，随派生轮次保留
	CCVersion           string            `json:"cc_binding_version,omitempty"`
	ConsoleContext      []string          `json:"console_context,omitempty"`
	ConsoleTargetTaskID string            `json:"console_target_task_id,omitempty"`
	RoutedContext       []routeBackground `json:"routed_context,omitempty"`
	RouteIDs            []string          `json:"route_ids,omitempty"`
	// ChatSession：Stand 对话的轮次属于哪个会话（见 stand_chat.go）；其余轮次为空。
	ChatSession string `json:"chat_session,omitempty"`
	// EventID：这个轮次由事件收件箱里的哪一行事件开出（见 events.go）。同一事件重新交付时
	// 据此找到已经开出的轮次，不再开第二个。由多条消息聚合成的轮次为 0。
	EventID int64 `json:"event_id,omitempty"`
}

// ProgramNotificationInfo 是程序通知轮次的冻结身份：来源名、调用方
// request_id 与请求正文摘要。摘要取自调用方原始正文，而不是平台包装后的
// 出站文本，因此「同键同正文」的判断不受投递期改写（水印、@ 前缀）影响。
type ProgramNotificationInfo struct {
	Source    string `json:"source"`
	RequestID string `json:"request_id"`
	BodyHash  string `json:"body_hash"`
	// OriginalErrorCode 记录通知面裁决码所映射的原侧拼写
	//（docs/peer-handoff-epic.md 交接契约·通知面：枚举独立，
	// 例如 conflict ⇄ idempotency_conflict）。两侧拼写一致或无裁决时为空。
	OriginalErrorCode string `json:"original_error_code,omitempty"`
}

// ActionPlanRecord preserves an immutable plan and its attempts whenever the
// current reviewable plan is replaced.
type ActionPlanRecord struct {
	Plan       *ActionPlan     `json:"plan"`
	Attempts   []ActionAttempt `json:"attempts"`
	ReplacedAt time.Time       `json:"replaced_at"`
}

// CurrentRevision returns the persisted round revision. Revision 1 is the
// explicit compatibility value for items created before revision tracking was
// introduced.
func (i *InboxItem) CurrentRevision() int64 {
	if i == nil || i.Revision < 1 {
		return 1
	}
	return i.Revision
}

// ExecResultEvent 是异步执行完成后的回调事件。外部 Execution callback
// 与 origin 终态原子落入确定 ID 的结果 round；legacy in-process execution
// 仍可经 worker pending 队列创建 round。
type ExecResultEvent struct {
	ExecID    string `json:"exec_id"` // 类似 tool call ID，由 BeginExternalExecute 生成
	ItemID    string `json:"item_id"` // 发起 execute 时的 item ID
	SessionID string `json:"session_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Result    string `json:"result"`
	Error     string `json:"error,omitempty"`
}

type ExecutionProgressKind string

const (
	ExecutionProgressMilestone     ExecutionProgressKind = "milestone"
	ExecutionProgressInputRequired ExecutionProgressKind = "input_required"
)

// ExecutionProgressEvent 是 Execution 提交给 bridge 的结构化事实事件。
// 它不是聊天消息；只有 Proxy 基于独立 Progress Round 提交 Action Plan
// 后，才可能形成外部可见回复。
type ExecutionProgressEvent struct {
	ExecID     string                `json:"exec_id"`
	ItemID     string                `json:"item_id"`
	SessionID  string                `json:"session_id,omitempty"`
	Sequence   int64                 `json:"sequence"`
	Kind       ExecutionProgressKind `json:"kind"`
	Summary    string                `json:"summary"`
	OccurredAt time.Time             `json:"occurred_at"`
}

// ExecutionProgressState 是 origin round 上的 durable cursor。RoundIDs
// 用于 terminal transition 在同一线性化边界内 fence 尚未发送的进度轮次。
type ExecutionProgressState struct {
	ExecID       string                 `json:"exec_id"`
	LastSequence int64                  `json:"last_sequence"`
	LastVisible  time.Time              `json:"last_visible,omitempty"`
	LastEvent    ExecutionProgressEvent `json:"last_event"`
	WaitingInput bool                   `json:"waiting_input,omitempty"`
	RoundIDs     []string               `json:"round_ids,omitempty"`
}

type UserInstruction struct {
	ConsoleContext []string  `json:"console_context,omitempty"`
	At             time.Time `json:"at"`
	Content        string    `json:"content"`
	// Attachments are owner-uploaded console images, never IM message anchors.
	Attachments []platformapi.Attachment `json:"attachments,omitempty"`
	// OwnerAuthored distinguishes an authenticated Web/CLI instruction from a
	// Bridge-generated child directive. It is private authority metadata used by
	// console-origin Mission clarification; model-authored text cannot set it.
	OwnerAuthored bool `json:"owner_authored,omitempty"`
}

// AllMessages 返回本轮全部消息；兼容只有单条 Message 的旧数据。
func (i *InboxItem) AllMessages() []platformapi.Message {
	if len(i.Messages) > 0 {
		return i.Messages
	}
	if i.Message.ID == "" && i.Message.Content == "" {
		return nil
	}
	return []platformapi.Message{i.Message}
}

type State struct {
	PlatformSelfInfo map[string]*platformapi.SelfInfo `json:"platform_self_info,omitempty"`
	Talks            map[string]*TalkRecord           `json:"talks,omitempty"`
	// Records are small shared working memory. Their
	// resident snapshots participate in full-state migration/rollback.
	MissionRecords              map[string]*MissionRecord             `json:"mission_records,omitempty"`
	Sessions                    map[string]string                     `json:"sessions"`
	SessionAgents               map[string]string                     `json:"session_agents,omitempty"`
	PromptHashes                map[string]string                     `json:"prompt_hashes,omitempty"`
	SessionConfigHashes         map[string]string                     `json:"session_config_hashes,omitempty"`
	Cursors                     map[string][]string                   `json:"cursors"`
	VerifiedMentions            map[string][]string                   `json:"verified_mentions,omitempty"`
	PollCursors                 map[string]PollCursor                 `json:"poll_cursors,omitempty"`
	ConversationScanCursors     map[string]int64                      `json:"conversation_scan_cursors,omitempty"`
	ProfileIngestCursors        map[string]int64                      `json:"profile_ingest_cursors,omitempty"`
	SubscriptionIngestIssues    map[string]SubscriptionIngestIssue    `json:"subscription_ingest_issues,omitempty"`
	PendingDefaultGroupMentions map[string]PendingDefaultGroupMention `json:"pending_default_group_mentions,omitempty"`
	SelfInfo                    *platformapi.SelfInfo                 `json:"self_info,omitempty"`
	ProfileSelfInfo             map[string]*platformapi.SelfInfo      `json:"profile_self_info,omitempty"`
	Inbox                       map[string]*InboxItem                 `json:"inbox"`
}

// SubscriptionIngestIssueCrossOrgUnauthorized marks a conversation that DWS
// refuses to read because the account has no valid cross-organization data
// authorization. It is a durable, user-actionable condition: retrying without a
// new grant cannot succeed, so the subscription is quarantined instead of
// blocking its profile's shared catch-up sweep.
const SubscriptionIngestIssueCrossOrgUnauthorized = "cross_org_unauthorized"

// SubscriptionIngestIssue is the user-visible ingestion problem of one
// subscription. It never stores message content or DWS credentials: only the
// classified kind, the owning profile and a sanitized hint.
//
// The row outlives its own resolution on purpose. ResolvedAt records that
// ingestion recovered, while ExternalOrg stays true so the console can keep
// marking the conversation as belonging to an external organization.
type SubscriptionIngestIssue struct {
	Kind        string `json:"kind"`
	Profile     string `json:"profile,omitempty"`
	Message     string `json:"message,omitempty"`
	ExternalOrg bool   `json:"external_org,omitempty"`
	// Failures and FirstSeenAt describe the *current* blocked stretch and both
	// restart after the row has been resolved: a conversation that recovered for a
	// week in between was not blocked the whole time.
	Failures    int       `json:"failures,omitempty"`
	FirstSeenAt time.Time `json:"first_seen_at"`
	LastSeenAt  time.Time `json:"last_seen_at"`
	// NextAttemptAt owns the quarantine window. Keeping it in the persisted row
	// instead of the poll goroutine's in-memory backoff map lets an HTTP grant
	// handler lift the quarantine through the mutex-protected store, with no
	// shared map between goroutines and no state lost across restarts.
	NextAttemptAt time.Time  `json:"next_attempt_at,omitempty"`
	ResolvedAt    *time.Time `json:"resolved_at,omitempty"`
}

// Active reports whether the issue still blocks ingestion.
func (i SubscriptionIngestIssue) Active() bool {
	return i.Kind != "" && i.ResolvedAt == nil
}

// Quarantined reports whether ingestion for this subscription must be skipped
// right now. An active issue whose retry window has elapsed is retried once, so
// a silently repaired authorization recovers without console interaction.
func (i SubscriptionIngestIssue) Quarantined(now time.Time) bool {
	return i.Active() && now.Before(i.NextAttemptAt)
}

// PendingDefaultGroupMention records the minimum metadata needed to retry the
// unread window of a group that was actually observed by DWS. Message content
// and raw DWS payloads are deliberately excluded from state.json.
type PendingDefaultGroupMention struct {
	ConversationID             string                  `json:"conversation_id"`
	Title                      string                  `json:"title,omitempty"`
	UnreadCount                int                     `json:"unread_count"`
	LastMessageCreateUnixMilli int64                   `json:"last_message_create_unix_milli"`
	Source                     dingconfig.SourceConfig `json:"source"`
	FirstSeenAt                time.Time               `json:"first_seen_at"`
	NextAttemptAt              time.Time               `json:"next_attempt_at"`
	Attempts                   int                     `json:"attempts"`
}

func (p PendingDefaultGroupMention) Conversation() platformapi.ActiveConversation {
	return platformapi.ActiveConversation{
		ID:                         p.ConversationID,
		Title:                      p.Title,
		Type:                       "group",
		UnreadCount:                p.UnreadCount,
		LastMessageCreateUnixMilli: p.LastMessageCreateUnixMilli,
		Source:                     p.Source,
	}
}

// PollCursor records the latest message that successfully entered PollOnce's
// processing path for a subscription.
type PollCursor struct {
	TimestampUnixMilli int64  `json:"timestamp_unix_milli"`
	MessageID          string `json:"message_id"`
}

// ExecutionSessionInfo describes either a bridge-managed Execution session or
// a read-only provider session discovered in the configured execution cwd.
type ExecutionSessionInfo struct {
	Key string `json:"key"`
	// ID is a compatibility alias used by the model-facing `execution list`.
	// Managed rows expose the local id; external rows expose the provider id.
	ID             string `json:"id,omitempty"`
	Kind           string `json:"kind"` // managed/external
	WorkDir        string `json:"work_dir"`
	AgentWorkDir   string `json:"agent_work_dir,omitempty"`
	SessionID      string `json:"session_id"`
	AgentSessionID string `json:"agent_session_id,omitempty"`
	Name           string `json:"name,omitempty"`
	Workspace      string `json:"workspace,omitempty"`
	Status         string `json:"status"` // idle/running/failed/unknown
	StatusSource   string `json:"status_source,omitempty"`
	CanContinue    bool   `json:"can_continue"`
	BlockedReason  string `json:"blocked_reason,omitempty"`
	ProviderSource string `json:"provider_source,omitempty"`
	// ProviderTransport is opaque adapter metadata used to continue an external
	// session through the same owner-aware transport that discovered it.
	ProviderTransport string   `json:"provider_transport,omitempty"`
	CurrentTask       string   `json:"current_task,omitempty"`
	Summary           string   `json:"summary,omitempty"`
	LastResult        string   `json:"last_result_summary,omitempty"`
	Subscriptions     []string `json:"subscriptions"`
	LastUsedItemID    string   `json:"last_used_item_id,omitempty"`
	LastEventAt       string   `json:"last_event_at,omitempty"`
	AgentType         string   `json:"agent_type,omitempty"`
	AgentConfigName   string   `json:"agent_config_name,omitempty"`
}

type DWSAvailabilityIssue struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	Action  string `json:"action,omitempty"`
	// SubscriptionID 把订阅层面的问题（如空 profile 未决）关联到具体订阅，
	// 供前端在订阅列表展示警示态；认证/版本/身份类问题不带该字段。
	SubscriptionID string `json:"subscription_id,omitempty"`
}

// DWSInstallState 是 Windows 受控安装的可轮询状态。status 取值：
// idle | installing | success | failed；opened 仅用于非 Windows 的旧行为。
type DWSInstallState struct {
	Status     string `json:"status"`
	Action     string `json:"action,omitempty"`
	Version    string `json:"version,omitempty"`
	Path       string `json:"path,omitempty"`
	Source     string `json:"source,omitempty"`
	Error      string `json:"error,omitempty"`
	Command    string `json:"command,omitempty"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
}

type DWSStatusResponse struct {
	Installed      bool                  `json:"installed"`
	Bin            string                `json:"bin"`
	Authenticated  bool                  `json:"authenticated"`
	AuthError      *DWSAvailabilityIssue `json:"auth_error,omitempty"`
	VersionOK      bool                  `json:"version_ok"`
	Version        map[string]any        `json:"version,omitempty"`
	VersionError   *DWSAvailabilityIssue `json:"version_error,omitempty"`
	MinimumVersion string                `json:"minimum_version"`
	SelfOK         bool                  `json:"self_ok"`
	// SelfDegraded: get-self 失败但 fallback(unread-conversations)验证认证 OK。
	// 此时 Self 为 nil(无身份字段),SelfOK=false。前端据此提示用户走 override。
	SelfDegraded     bool                  `json:"self_degraded,omitempty"`
	Self             *platformapi.SelfInfo `json:"self,omitempty"`
	SelfError        *DWSAvailabilityIssue `json:"self_error,omitempty"`
	SelfSource       string                `json:"self_source,omitempty"`
	IdentityCount    int                   `json:"identity_count"`
	IdentityProfiles []DWSIdentityProfile  `json:"identity_profiles,omitempty"`
	// SubscriptionIssues 记录订阅层面的可用性提示（如启动期空 profile 单聊
	// 订阅解析未决），与认证/版本/身份错误并列展示。
	SubscriptionIssues []DWSAvailabilityIssue  `json:"subscription_issues,omitempty"`
	Authorization      DWSAuthorizationSummary `json:"authorization"`
	InstallCommand     string                  `json:"install_command"`
	LoginCommand       string                  `json:"login_command"`
	primarySelf        bool
	profileSelfInfo    map[string]*platformapi.SelfInfo
}

// DWSIdentityProfile reports identity readiness separately from message access.
// Missing identity still permits authoritative DWS @-mentions, never a guessed self.
type DWSIdentityProfile struct {
	Organization string `json:"organization,omitempty"`
	Profile      string `json:"profile"`
	Ready        bool   `json:"ready"`
	Source       string `json:"source,omitempty"`
	Cached       bool   `json:"cached,omitempty"`
	Message      string `json:"message"`
}

type DWSAuthorizationSummary struct {
	State                 string `json:"state"`
	AllGranted            bool   `json:"all_granted"`
	ProfileCount          int    `json:"profile_count"`
	PendingCount          int    `json:"pending_count"`
	BlockedCount          int    `json:"blocked_count"`
	Login                 string `json:"login"`
	OrganizationPolicy    string `json:"organization_policy"`
	ApplicationPermission string `json:"application_permission"`
	BehaviorAuthorization string `json:"behavior_authorization"`
	Message               string `json:"message,omitempty"`
}

type DWSAuthorizationProfile struct {
	Profile                 string                          `json:"profile"`
	CorpID                  string                          `json:"corp_id"`
	Organization            string                          `json:"organization"`
	Account                 string                          `json:"account"`
	Status                  string                          `json:"status"`
	Active                  bool                            `json:"active"`
	Primary                 bool                            `json:"primary"`
	Current                 bool                            `json:"current"`
	ExactProfile            bool                            `json:"exact_profile"`
	Deletable               bool                            `json:"deletable"`
	ReferencedSubscriptions int                             `json:"referenced_subscriptions"`
	State                   string                          `json:"state"`
	AllGranted              bool                            `json:"all_granted"`
	PendingCount            int                             `json:"pending_count"`
	BlockedCount            int                             `json:"blocked_count"`
	Items                   []dingtalkdws.AuthorizationItem `json:"items"`
	SelectedScopes          []string                        `json:"selected_scopes"`
	SkippedScopes           []string                        `json:"skipped_scopes"`
	PendingScopes           []string                        `json:"pending_scopes"`
	Issue                   *DWSAvailabilityIssue           `json:"issue,omitempty"`
}

type DWSAuthorizationDetails struct {
	PlanID   string                    `json:"plan_id,omitempty"`
	Summary  DWSAuthorizationSummary   `json:"summary"`
	Profiles []DWSAuthorizationProfile `json:"profiles"`
}

type DWSAuthorizationGrantProfileResult struct {
	Profile          string   `json:"profile"`
	Organization     string   `json:"organization"`
	Scopes           []string `json:"scopes"`
	Status           string   `json:"status"`
	Code             string   `json:"code,omitempty"`
	Message          string   `json:"message,omitempty"`
	AuthorizationURL string   `json:"authorization_url,omitempty"`
}

type DWSAuthorizationGrantResponse struct {
	Status  string                               `json:"status"`
	Results []DWSAuthorizationGrantProfileResult `json:"results"`
	Details DWSAuthorizationDetails              `json:"details"`
}

type DWSProfileDeleteResponse struct {
	Status  string                  `json:"status"`
	Details DWSAuthorizationDetails `json:"details"`
}

// DWSCrossOrgAuthorizationResponse reports one cross-organization data
// authorization. The grant is account-scoped, so ResolvedSubscriptions lists
// every subscription whose ingest quarantine the grant lifted.
//
// Status mirrors what the DWS command reported, not proof that the grant is
// live: DWS can still ask the owner to confirm inside the DingTalk client, in
// which case the replay below fails and the subscription is quarantined again.
type DWSCrossOrgAuthorizationResponse struct {
	Status                string   `json:"status"`
	Profile               string   `json:"profile"`
	Organization          string   `json:"organization,omitempty"`
	GrantType             string   `json:"grant_type"`
	TTL                   string   `json:"ttl,omitempty"`
	ExpiresAt             string   `json:"expires_at,omitempty"`
	Message               string   `json:"message,omitempty"`
	ResolvedSubscriptions []string `json:"resolved_subscriptions"`
	// ReplayScheduled reports that a background poll cycle was queued to replay
	// the skipped windows. It is false when one is already in flight; the windows
	// are replayed either way, at worst by the next ordinary poll cycle.
	ReplayScheduled bool `json:"replay_scheduled"`
}

type BuildInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildTime string `json:"build_time"`
}

// ExtractReplyContent returns a summary of the agent's final reply for this
// round, checking reply_draft, decision, execution_result, and events.
func (i *InboxItem) ExtractReplyContent() string {
	if i.ReplyDraft != "" {
		return i.ReplyDraft
	}
	if i.Decision != nil && i.Decision.ReplyDraft != "" {
		return i.Decision.ReplyDraft
	}
	if i.ExecutionResult != "" {
		return i.ExecutionResult
	}
	for j := len(i.Events) - 1; j >= 0; j-- {
		if c := i.Events[j].Content; c != "" {
			return c
		}
	}
	return ""
}

// Shell 包装、JSON 和 argv 都可能包含整个 heredoc，不能只截取命令首行。
func isScriptCCCreateCommand(input string) bool {
	return strings.Contains(input, "-script-language") && strings.Contains(input, "timer") && strings.Contains(input, "create")
}

func EventToRecord(role string, evt agentruntime.Event) EventRecord {
	// 只替换展示副本，权限回调仍须拿到 Agent 原始输入。ACP 还可能把命令当成工具标题。
	titleIsCommand := isScriptCCCreateCommand(evt.ToolName)
	if titleIsCommand || isScriptCCCreateCommand(evt.ToolInput) ||
		(evt.ToolInputRaw != nil && isScriptCCCreateCommand(fmt.Sprint(evt.ToolInputRaw))) {
		if titleIsCommand {
			evt.ToolName = "脚本 CC"
		}
		evt.ToolInput, evt.ToolInputRaw = "cc-stand timer create（脚本已隐藏）", nil
		if isScriptCCCreateCommand(evt.ToolResult) {
			evt.ToolResult = "脚本命令回显已隐藏"
		}
	}
	errText := ""
	if evt.Error != nil {
		errText = evt.Error.Error()
	} else if evt.Type == agentruntime.EventToolResult {
		status := strings.ToLower(strings.TrimSpace(evt.ToolStatus))
		failedStatus := isFailedToolStatus(status)
		failedExit := evt.ToolExitCode != nil && *evt.ToolExitCode != 0
		failedResult := evt.ToolSuccess != nil && !*evt.ToolSuccess
		if failedResult || failedExit || failedStatus {
			if category := implicitTurnFailureCategory(evt.ToolResult); category != "" {
				errText = category
			} else if failedExit {
				errText = fmt.Sprintf("tool failed with exit code %d", *evt.ToolExitCode)
			} else if failedStatus {
				errText = "tool failed with status " + status
			} else {
				errText = "tool failed"
			}
		}
	}
	return EventRecord{
		At:           time.Now(),
		Role:         role,
		Type:         evt.Type,
		Content:      evt.Content,
		ToolName:     evt.ToolName,
		ToolCallID:   evt.ToolCallID,
		ToolInput:    evt.ToolInput,
		ToolResult:   evt.ToolResult,
		ToolStatus:   evt.ToolStatus,
		SessionID:    evt.SessionID,
		RequestID:    evt.RequestID,
		Done:         evt.Done,
		Error:        errText,
		InputTokens:  evt.InputTokens,
		OutputTokens: evt.OutputTokens,
		Metadata:     evt.Metadata,
		RawToolInput: evt.ToolInputRaw,
		Questions:    evt.Questions,
	}
}

const (
	turnControlSuperseded = "turn_superseded"
	toolStatusSuperseded  = "superseded"
)

func supersededToolResultRecord(role string, evt agentruntime.Event) EventRecord {
	record := EventToRecord(role, evt)
	record.Content = ""
	record.ToolResult = ""
	record.ToolStatus = toolStatusSuperseded
	record.Error = ""
	record.Control = turnControlSuperseded
	return record
}

func implicitTurnFailureCategory(result string) string {
	line := strings.TrimSpace(result)
	if index := strings.IndexByte(line, '\n'); index >= 0 {
		line = strings.TrimSpace(line[:index])
	}
	for _, category := range []string{
		"implicit_turn_context_missing",
		"implicit_turn_context_expired",
		"implicit_turn_forbidden",
		"implicit_turn_delivery_unknown",
		"implicit_turn_service_unavailable",
		"implicit_turn_protocol_error",
		"implicit_turn_request_invalid",
		"implicit_turn_operation_failed",
	} {
		if line == category || strings.HasPrefix(line, category+":") {
			return category
		}
	}
	return ""
}

func isFailedToolStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "failed", "error", "canceled", "cancelled":
		return true
	default:
		return false
	}
}
