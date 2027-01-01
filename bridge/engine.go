package bridge

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	yaml "gopkg.in/yaml.v3"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alibaba/cc-stand/agent/acpsession"
	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/bridge/heartbeat"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

type BroadcastFunc func(event string, payload any)

// ProxyWorkDir 返回指定订阅的 proxy agent 工作目录。
// 每个订阅有独立目录，存放 AGENTS.md（先验）和 memory/（后验）。
func ProxyWorkDir(dataDir, subID string) string {
	return filepath.Join(dataDir, "subscriptions", subID)
}

func proxyAgentWorkDir(dataDir string, sub dingconfig.SubscriptionConfig) string {
	if workDir := strings.TrimSpace(sub.Proxy.WorkDir); workDir != "" {
		return dingconfig.ExpandPath(workDir)
	}
	return ProxyWorkDir(dataDir, sub.ID)
}

// errTurnInterrupted 表示当前 agent 轮次被主动打断，或 provider 报告
// interrupted/aborted/cancelled。
var errTurnInterrupted = errors.New("agent turn interrupted")

// errProviderTurnInterrupted 保留 errTurnInterrupted 的通用重入语义，同时让
// runClaimedRound 的异常预算和旧 InternalExecute 兼容路径区分预期中断与
// provider 异常终态。
var errProviderTurnInterrupted = fmt.Errorf("%w: provider reported an interrupted terminal status", errTurnInterrupted)

// errTurnSuperseded identifies the bridge-owned stale control path. It keeps
// the generic re-entry behavior without consuming the provider interruption
// budget or conflating legitimate user/instruction re-entry with stale churn.
var errTurnSuperseded = fmt.Errorf("%w: stale turn superseded", errTurnInterrupted)

const (
	terminalPlanMissingReminderLimit = 1
	// interruptedTurnRetryLimit bounds consecutive provider interruptions within
	// one claimed round. The initial attempt may be followed by this many retries;
	// a fourth interruption fails visibly instead of hot-looping until timeout.
	interruptedTurnRetryLimit = 3
	// supersededControlReentryLimit independently bounds stale control re-entry.
	// Each rejected turn is durably counted before the old invocation is stopped.
	supersededControlReentryLimit = 3
)

var errExternalExecuteFinished = errors.New("external execution already finished")

// proxySessionRotateMinPct 是 harness 侧的两用常量:
//
//  1. Pre-gate: 当上一次 turn 上报的 InputTokens 占 ContextWindow 的比例还没
//     达到这个百分比时,maybeRotateForContextLoad 早退,连 agent 的 threshold
//     建议都不问。这是"到点才开始关心"的显式基线,避免在低 usage 时反复计
//     算和写日志。
//  2. Fallback default: 上一步过了以后,如果 agent 没给建议(RotateThresholdPct
//     返回 <= 0)或建议低于本值,harness 直接把阈值钉在这里 rotate。等价于
//     对所有 opt-in agent 强制一条硬底:"70% 之前谁都不许 rotate,70% 之后
//     agent 想再等更久可以自己抬"。
//
// 选 70:低于 70% 的 thread 通常还留有大量 KV cache 前缀值得复用,越晚 rotate
// 越省 upstream token(cache hit 更多)。codex 明确返回 75(见 Deep Thinking
// 实测:50 turns 后 input≈115% window 全部撞 InvalidParameter),harness 尊重
// 它的更宽松建议。未提供建议的未来 agent 拿到 70 也是保守的默认。
//
// 是否对某个 agent 生效由 agentruntime.SessionRotatable.RotateOnContextPressure()
// 显式 opt-in 决定:codex 声明 true,其它 agent 默认不实现该接口,harness
// 不会碰它们。详见 docs/session-context-cap.md。
const proxySessionRotateMinPct = 70

// errNotDelivered 表示消息在送达 agent 之前就失败了（StartSession/Send 失败）。
// 此时不能推进投递游标，否则消息会被永久标记为"已投递"，重跑也无法重新投递。
var errNotDelivered = errors.New("message not delivered to agent")

// reNormalizeWS 用于将所有连续空白（含换行）压成单个空格，
// 使发送前内容与 DWS 拉回内容（可能被折叠空行）可比较。
var reNormalizeWS = regexp.MustCompile(`\s+`)

const ccStandDingTalkCommandSource = "来源：钉钉会话内命令"

// ProxySubscriptionEnv binds cc-stand CLI calls made inside a subscription
// proxy session back to that subscription's currently active round.
const ProxySubscriptionEnv = "CC_STAND_PROXY_SUBSCRIPTION_ID"

// ProxyTurnCapabilityEnv is injected only into the currently running Proxy
// process. Internal CLI helpers forward it as an opaque header; prompts and
// model-authored command arguments never need to contain the value.
const ProxyTurnCapabilityEnv = "CC_STAND_PROXY_TURN_CAPABILITY"

// Execution process environment contract.
//
// An execution agent that must act differently per conversation (for example
// "only answer the person this direct chat belongs to") needs to know which
// subscription and which source kind its task came from. Previously the only
// way to recover that was parsing the `<sub_id>-<round>-<seq>` /
// `<sub_id>-exec-<hash>` prefix out of ExecItemEnv — an implementation detail
// of round ID construction, not a contract, and one that silently breaks the
// identity chain if the format ever changes. These names are the supported
// contract; the item ID stays an opaque handle.
const (
	// ExecItemEnv identifies the round item that owns this execution.
	ExecItemEnv = "CC_STAND_EXEC_ITEM_ID"
	// ExecIDEnv identifies this execution run within the round.
	ExecIDEnv = "CC_STAND_EXEC_ID"
	// ExecHistoryCapabilityEnv authorizes read-only history for this lease.
	ExecHistoryCapabilityEnv = "CC_STAND_EXEC_HISTORY_CAPABILITY"
	// ExecSessionEnv identifies the bridge-side execution session.
	ExecSessionEnv = "CC_STAND_EXEC_SESSION_ID"
	// ExecSubscriptionEnv names the subscription that dispatched the task.
	ExecSubscriptionEnv = "CC_STAND_EXEC_SUBSCRIPTION_ID"
	// ExecSourceEnv is the subscription source kind: "user" or "group". A group
	// subscription has many possible senders, so a per-sender authorization
	// decision must not be inferred from the subscription alone.
	ExecSourceEnv = "CC_STAND_EXEC_SOURCE_TYPE"
	// ExecSenderEnv is the stable sender handle of the message that triggered
	// the round, empty when the round has no single attributable sender (for
	// example a proactive/console round or an aggregated multi-sender group
	// round). It is an opaque, subscription-scoped digest — not an openId — so
	// an execution agent can look up a per-person binding without cc-stand
	// handing raw contact identifiers to a third-party model.
	ExecSenderEnv = "CC_STAND_EXEC_SENDER_REF"
)

// ProxyTurnCapabilityHeader carries an opaque, invocation-scoped capability
// between the internal resolver and the follow-up CLI request. It is never
// rendered in model-visible output.
const ProxyTurnCapabilityHeader = "X-CC-Stand-Proxy-Turn-Capability"

// ProxySubscriptionHeader names the subscription that owns the opaque Turn
// capability on control-plane endpoints that also have an owner-authorized
// form. The server always resolves and verifies the pair; it is not trusted as
// an identity by itself.
const ProxySubscriptionHeader = "X-CC-Stand-Proxy-Subscription"

// ProxyTurnContext is the server-owned binding for round-scoped CLI commands.
// The proxy sees only the subscription-scoped environment variable; item
// identity and revision remain bridge implementation details.
type ProxyTurnContext struct {
	ItemID     string `json:"item_id"`
	Revision   int64  `json:"revision"`
	Capability string `json:"turn_capability"`
	// 只供服务端核对这次实际交付的输入，与 revision 一同在 worker 锁内读取。
	msgEnd, instrEnd int
}

const (
	defaultGroupMentionRetryBase = 5 * time.Second
	defaultGroupMentionRetryMax  = 5 * time.Minute
	defaultGroupMentionRetryTTL  = 24 * time.Hour
	// Unknown unread groups require one message-list request to verify an @.
	// Bound that fan-out per profile and poll cycle so startup/backlog recovery
	// cannot burst dozens of requests into the DWS group-message API.
	defaultGroupMentionFetchBudgetPerProfile = 1
	defaultGroupMentionBudgetDefer           = 5 * time.Second
	profilePollBackoffBase                   = 5 * time.Second
	profilePollBackoffMax                    = time.Minute
	// SVIP-4：跨组织拒绝与扫描抓取类失败按更陡的指数退避收敛（2s 起 ×4
	// 封顶 10m）。这类失败由对端权限/能力决定，按分钟级打转既不会变好，
	// 又在 6GB 无 swap 主机上贡献了 900+ WARN/h 的日志风暴直至 OOM。
	scanFailureBackoffBase = 2 * time.Second
	scanFailureBackoffMax  = 10 * time.Minute
	// DWS rate limiting is bursty in practice, often a single transient blip
	// rather than sustained throttling. Tolerate the first few hits with a
	// short retry delay so one-off RATE_LIMIT_ERROR responses do not stall
	// realtime delivery for the whole profile; only escalate the cooldown once
	// the profile keeps failing across consecutive rate-limit hits, and cap the
	// escalated cooldown well below full poll-outage territory.
	profileRateLimitFastRetryDelay = 5 * time.Second
	profileRateLimitFastRetryLimit = 3
	profileRateLimitBackoffBase    = 15 * time.Second
	profileRateLimitBackoffMax     = time.Minute
	profileMentionScanInterval     = 30 * time.Second
	profileReconcileInterval       = time.Minute
	conversationScanMinInterval    = time.Minute
	profileStartupSearchStagger    = 5 * time.Second
	profileCatchupMaxWindow        = 6 * time.Hour
	profileCatchupMinWindow        = 2 * time.Second
	// A cross-organization authorization failure cannot be retried into success:
	// it only clears after the owner grants a new DWS data authorization. Park
	// the affected subscription far longer than the ordinary collector backoff so
	// a permanently unauthorized conversation neither burns DWS calls every poll
	// cycle nor starves its profile's other subscriptions.
	crossOrgIngestQuarantineDelay = 10 * time.Minute
	// postGrantReplayTimeout bounds the detached replay cycle triggered by a
	// console grant. It matches the daemon's own per-cycle timeout: the replay is
	// an ordinary poll, it just does not run on the daemon's schedule.
	postGrantReplayTimeout = 2 * time.Minute
)

const (
	profileCollectorUnread    = "unread"
	profileCollectorMentions  = "mentions"
	profileCollectorCatchup   = "catchup"
	profileCollectorRateLimit = "rate-limit"

	// crossOrgIngestIssueMessage is rendered in the console as the first line of
	// the v2.1 two-line prompt. The denial carries no external org name, so the
	// wording stays generic; the second line (「刷新连接」guidance) is rendered by
	// the console notice (cross-org-notice.tsx) because this row has no action
	// field of its own.
	crossOrgIngestIssueMessage = "跨组织未授权（会话属于其他组织）"

	completedExternalExecRetention = 24 * time.Hour
	completedExternalExecLimit     = 4096
	defaultExecutionForceKillWait  = 500 * time.Millisecond
)

type profilePollBackoff struct {
	Failures      int
	NextAttemptAt time.Time
}

type unreadConversationSnapshot struct {
	UnreadCount          int
	LastMessageUnixMilli int64
	LastMessageID        string
}

type conversationScanBoundary struct {
	TimestampUnixMilli int64
	MessageID          string
}

var (
	errConversationScanIncomplete     = errors.New("conversation scan did not reach requested boundary")
	errConversationScanBoundaryAbsent = errors.New("conversation scan did not observe required boundary message")
	errConversationScanFetch          = errors.New("conversation scan source failed")
	errConversationScanIngest         = errors.New("conversation scan page ingest failed")
)

func isConversationScanRetryable(err error) bool {
	return errors.Is(err, errConversationScanIncomplete) ||
		errors.Is(err, errConversationScanBoundaryAbsent) ||
		errors.Is(err, errConversationScanFetch)
}

type Engine struct {
	platformRegistry *platformapi.Registry
	agentRegistry    *agentruntime.Registry

	// ccs 缓存各对话的 CC（见 cc_engine.go）；独立的叶子锁。
	ccs      ccCache
	semantic semanticState
	ccPolicy ccDispatchPolicy
	// plugins 持有当前数据目录的插件管理器（可选；headless/单测未装配时为 nil）。
	plugins atomic.Pointer[PluginManager]
	// versions 持有知识库本地 Git 版本库（可选；未装配时为 nil）。
	versions atomic.Pointer[tree.Versions]
	// events 是事件入口：事件收件箱和派发器（见 events.go）。
	events eventPipeline
	// heartbeat 是各来源共用的调度内核，只在 daemon 运行期间有值（见 engine_heartbeat.go）。
	heartbeat atomic.Pointer[heartbeat.Scheduler]
	timerCCs  atomic.Pointer[timerCCSource]

	cfg         *dingconfig.Config
	store       *Store
	configPath  string
	controlAddr atomic.Value // actual server listener; independent of prompt/session identity
	// platforms 的替换发生在配置提交临界区内，轮询等读者并发读取；
	// platformsMu 只保护这张 map 本身，不得在持有时发起 DWS 调用。
	platformsMu sync.RWMutex
	platforms   map[string]platformapi.Transport
	// broadcast 在 server 装配时写入、轮询和事件路径并发读取，
	// 用 atomic.Pointer 保证读写同步（issue #698025）。
	broadcast  atomic.Pointer[BroadcastFunc]
	saveConfig func(*dingconfig.Config) error
	// pollCycleMu serializes PollOnce cycles (and in-cycle subscription
	// creation such as group commands) and guards the poll state maps below.
	// Config readers/writers never hold it; pollMu remains the short config
	// authority lock. Lock order: pollCycleMu -> pollMu, never reversed.
	pollCycleMu               contextMutex
	talkDispatchMu            contextMutex // short App start admission; never held while waiting for a model
	talkDaemonReady           func() bool  // installed once by Server; nil for headless engine owners
	beforeTalkReferenceCommit func()       // deterministic archive/close race seam; production nil
	pollScheduler             pollScheduler
	reaperGate                contextMutex
	pollProgress              atomic.Pointer[PollProgress]
	pollMu                    sync.RWMutex // config authority: short snapshot/commit leases only
	historyLocks              sync.Map     // subscription ID -> *contextMutex; cancellable history backfill admission
	dreamLocks                sync.Map     // subscription ID -> *sync.Mutex; serializes each subscription's Dream state
	// The gate covers the complete temporary memory-agent lifetime. It is
	// released only after the session process tree and agent-owned resources
	// have been stopped.
	dreamAgentGate     chan struct{}
	dreamResourceMu    sync.Mutex
	dreamNow           func() time.Time
	dreamResourceProbe func() (bool, string)

	mu                           sync.Mutex
	runtimes                     map[string]*agentRuntime
	runtimeLifecycleMu           contextRWMutex
	runtimeLifecycleLocks        map[string]*contextMutex
	runtimeCommitLocks           map[string]*contextMutex
	workers                      map[string]*subWorker
	executionProcesses           map[string]*externalExecuteProcess
	completedExternalExecs       map[string]time.Time
	recoveredExecutionResults    map[string]bool
	recoveredExecutionProgress   map[string]bool
	executionRegistryMu          sync.Mutex
	executionProgressMu          sync.Mutex
	executionProcessKiller       func(int) error
	executionProcessForceKiller  func(int) error
	executionProcessAlive        func(int) bool
	executionWatchdogGrace       time.Duration
	executionProcessLeaseTimeout time.Duration
	executionForceKillGrace      time.Duration
	executionForceKillWait       time.Duration
	executionCompletionRetry     time.Duration
	proxyProcessKiller           func(int) error
	proxyProcessAlive            func(int) bool
	agentTurnIdleTimerFactory    func(time.Duration) agentTurnIdleTimer

	batchWindow time.Duration
	// defaultSubscriptionNow only exists to make durable retry timing
	// deterministic in tests. Production always uses time.Now.
	defaultSubscriptionNow   func() time.Time
	pollNow                  func() time.Time
	messageEvents            atomic.Pointer[messageEventLifecycle]
	profilePollBackoffs      map[string]profilePollBackoff
	profileCollectorLastRun  map[string]time.Time
	unreadConversationState  map[string]unreadConversationSnapshot
	subscriptionSourcesDirty bool
	// postGrantReplayPending keeps at most one background post-grant replay in
	// flight; repeated grants would otherwise pile up goroutines waiting on
	// pollCycleMu to rescan the same windows.
	postGrantReplayPending atomic.Bool
	// postGrantReplayPoll is a test seam. Production leaves it nil and replays
	// through PollOnce. It is safe without synchronization only because it is set
	// once during test setup, before any SchedulePostGrantReplay call, and never
	// mutated afterwards; production never writes it.
	postGrantReplayPoll func(context.Context) (int, error)

	// Writers serialize persistence without holding reader locks across Store I/O.
	identityWriteMu   sync.Mutex
	selfInfoMu        sync.RWMutex
	selfInfo          *platformapi.SelfInfo // stable primary profile identity
	profileSelfInfoMu sync.RWMutex
	profileSelfInfo   map[string]*platformapi.SelfInfo // non-primary profile tag -> identity

	// 健康旁路指标：原子读写，/healthz 不经过任何互斥锁也能响应
	// （agent turn 卡死时进程仍可被观察，见 docs/architecture-heavy-daemon.md）。
	lastPollUnix   atomic.Int64
	activeTurns    atomic.Int32
	cleanupPending atomic.Bool
	// Removed runtimes can retain writers, so later teardown must not clear this evidence.
	cleanupUnsafeTeardown atomic.Bool
	// sessionGate 限制同时运行的 agent turn 数（SVIP-3）；nil = 不限制。
	// 超限 turn FIFO 排队不丢，防止多订阅并发拉起 claude 子进程打爆内存。
	sessionGate *dispatch.Gate
	// roundWorkers covers the whole claimed-round goroutine lifetime, including
	// final state writes after worker.running is cleared. Tests use it to join
	// asynchronous rounds before removing their temporary store.
	roundWorkers atomic.Int32
	// executionWatchdogWorkers covers callbacks that have already left the
	// timer queue. Such a callback removes itself from executionProcesses before
	// it persists and activates a result round, so stopping registered timers is
	// not sufficient to join it during test/server teardown.
	executionWatchdogWorkers atomic.Int32

	// pendingRotations 是"下一 proxy turn 前需 rotate"标记表，key = subscription ID。
	// 由 markPendingRotationIfLarge 写入，consumePendingRotation 消费。
	// 单独 mutex 避免与 e.mu(保护 runtimes/workers)竞争。
	// 进程重启即丢，可接受:下次 turn 结束时会重新 stat jsonl 大小再补上标记。
	pendingRotationsMu     sync.Mutex
	pendingRotations       map[string]string // subID → 触发原因(如 "size_threshold" / "api_body_limit")
	sessionSummaryMu       sync.Mutex
	sessionHandoffMu       sync.Mutex
	todoIntentMu           sync.Mutex
	triggerReactionLocksMu sync.Mutex
	triggerReactionLocks   map[string]*triggerReactionLockEntry
	triggerReactionLifeMu  sync.Mutex
	triggerReactionLife    *triggerReactionLifecycle

	// recentSends 记录本进程近期真实发到钉钉的出站内容(含 full reply_mode 的
	// 中间消息),用于回显识别。它按发送时刻记录,不依赖 InboxItem 的最终状态,
	// 因此能覆盖"已发送后又转 processing/superseded"和"sendIntermediate 不写
	// ReplyDraft"两类 InboxItem 快照识别不到的回显。进程内存,重启即丢(持久化
	// 回显仍由 outboundEchoes 基于 InboxItem 补齐)。
	echoMu      sync.Mutex
	recentSends []outboundEchoRecord

	// echoSuppressLogged dedupes the "skipping outbound echo" line (keyed by
	// subscription, messageKey, evidence leg and ingestion path) so it can stay at
	// Info without becoming a per-tick repeat. syncMessages only advances sync_cursor
	// when it persists something (docs/poll-cursor-design.md: the cursor is "已成功写入
	// 本地消息仓库的最新消息时间"), so a suppressed echo that is also the newest message
	// is re-fetched and re-dropped on every tick — measured: three calls, three drops,
	// cursor still 0, and pinned by TestSuppressedEchoIsLoggedOnceAtInfo (which fails if
	// the cursor ever starts advancing past a drop). Bounded set; when it fills it is reset, which costs at most one
	// extra line per message rather than growing without limit.
	echoSuppressLogMu  sync.Mutex
	echoSuppressLogged map[string]struct{}

	// triggerRegexes caches compiled trigger_match regular expressions. The
	// matcher runs before every proxy turn, on the polling goroutine, so the
	// cache is per-Engine rather than per-worker. It is bounded and resets when
	// full, and the bound is deliberately NOT derived from a config limit:
	// dingconfig.MaxTriggerMatchConditions (32 leaf conditions) is per
	// subscription and only the `matches` subset compiles a regex, so eight
	// subscriptions can already reach maxTriggerRegexCacheEntries. A reset costs
	// one extra compile per pattern, which is why the cap stays as it is; see
	// docs/trigger-matcher-design.md §Owner 决策.
	triggerRegexes triggerRegexCache

	// ownerReplyGuardPollTimeout bounds the single read-only DWS poll the
	// owner-reply guard runs, decoupled from the caller's (potentially
	// 15-minute) context so a hung list-direct never delays a legitimate
	// auto-send. On timeout the guard falls back to the local repository only.
	// Injected here (not a package global) so it is an explicit per-Engine
	// dependency; tests set it on the instance without mutating shared state.
	ownerReplyGuardPollTimeout time.Duration

	skipProactiveProcessingForTest bool
	beforeStaleMarkerForTest       func()
	actionPlanBeforeFinalize       func(itemID, planID string)
	interruptBeforeCommit          func(itemID string)
	proxyTurnCapabilityForTest     func(itemID, capability string)
	beforeProxyAgentTurnForTest    func(subscriptionID, itemID, prompt string)
	// roundPanicForTest panics the claimed-round worker when it reports true
	// for the round item id, exercising the recover padding (issue #696084).
	roundPanicForTest           func(itemID string) bool
	startedAt                   time.Time
	proxyProcessIdentityForTest func(pid int) (string, error)
	// deliveryReceiptQuerierForTest overrides the DWS receipt query used by
	// reconcileUnconfirmedDeliveries so tests can inject deterministic receipt
	// outcomes without a real DWS binary. Production leaves it nil and uses the
	// platform adapter's QuerySendStatus.
	deliveryReceiptQuerierForTest func(ctx context.Context, profile, openTaskID string) (platformapi.Delivery, error)
	beforeOutboundActionClaim     func(kind, itemID, actionID string)
	afterLegacyCommit             func()
}

// outboundEchoRecord 是一条近期出站内容的归一化指纹及其发送时刻。
type outboundEchoRecord struct {
	subID      string
	normalized string
	at         time.Time
}

type ExternalExecuteProcessOptions struct {
	ExecID     string
	DeadlineAt time.Time
	Complete   ExternalExecuteCompleteOptions
}

type externalExecuteProcess struct {
	historyCapability  string
	usageAgentName     string
	usageSubID         string
	usageSubName       string
	ItemID             string
	ExecID             string
	PID                int
	DeadlineAt         time.Time
	Complete           ExternalExecuteCompleteOptions
	watchdog           *time.Timer
	watchdogGeneration uint64
}

const actionPlanRecoveryTimeout = 15 * time.Minute

// 定时私报和待审批回复共用 ReplyDraft。追问期间旧私报仍在，只有提交平台
// 动作才有 ActionPlan，不能因为追问中断就把旧正文变成待发草稿。
func restoreReplyAfterInterruption(i *InboxItem, reportError string) {
	if i.isTimer() && i.ReplyDraft != "" && i.ActionPlan == nil && i.SentAt == nil {
		i.Status = StatusPendingReply
		i.Error = reportError
		return
	}
	i.Status = StatusDraft
}

// RecoverStaleRounds 在启动时清理上一个进程遗留的在途轮次。
// 新进程没有任何 goroutine 在处理普通 processing/queued 条目：有草稿的
// 回落为 draft，其余标记 failed 供重跑。唯一例外是已完整发送 continuation
// 的单聊等待态，它有意保持 processing，等待下一条 trigger 或人工引导。
// 必须在任何新轮次启动前调用（NewServer 时进程内无在途轮次，无竞争）。
func (e *Engine) RecoverStaleRounds(ctx context.Context) int {
	n := 0
	e.recoverInterruptedRecalls()
	for _, item := range e.store.ListInboxFor(InboxReadPurposeRecovery) {
		if item.Status != StatusProcessing && item.Status != StatusQueued {
			// 定时轮次可在执行途中转为待审批或已忽略。重启后释放旧执行，
			// 保留用户处置和审批状态，不另开结果轮次。
			if item.isTimer() && (item.AsyncExec || len(item.ActiveExecIDs) != 0) {
				if _, err := e.recoverInterruptedExecutionRuns(item.ID, "进程重启导致执行中断"); err != nil {
					slog.Error("recover timer execution sessions failed", "item", item.ID, "error", err)
				}
				if err := e.commitRecoveredItem(item.ID, func(i *InboxItem) { removeActiveExecID(i, "") }); err != nil {
					slog.Error("clear stale timer executions failed", "item", item.ID, "error", err)
				} else {
					for _, id := range item.ActiveExecIDs {
						e.claimExternalExecuteCompletion(id)
					}
					n++
				}
			}
			continue
		}
		if item.TalkReturnID != "" && item.Status == StatusQueued {
			if sub, ok := e.subscriptionForItem(item); ok && sub.IsEnabled() {
				e.queueRecoveredExecutionResult(item.ID, false)
				n++
			}
			continue
		}
		if item.TalkID != "" && item.ActionPlan == nil {
			continue
		} // Durable talk intents are recovered by pollTalks.
		if item.ActionPlan != nil {
			if err := e.recoverActionPlan(item.ID); err != nil {
				slog.Error("recover action plan failed", "item", item.ID, "error", err)
			} else {
				recovered := e.store.ItemSnapshot(item.ID)
				if recoveredOwnerSkippedActionPlan(recovered) {
					// Startup cleanup has a short, batch-wide deadline. A safe
					// owner-skipped plan gets an independent normal write budget.
					actionCtx, cancelAction := context.WithTimeout(context.Background(), actionPlanRecoveryTimeout)
					err := e.ExecuteActionPlan(actionCtx, item.ID)
					cancelAction()
					if err != nil {
						slog.Error("resume owner-skipped action plan failed", "item", item.ID, "error", err)
					}
				}
				if item.AsyncExec {
					if err := e.recoverInterruptedExecution(item, true); err != nil {
						slog.Error("recover execution behind action plan failed", "item", item.ID, "error", err)
					}
				}

				n++
			}
			continue
		}
		if item.SubscriptionMessage != nil && !item.AsyncExec && len(item.ActiveExecIDs) == 0 && item.ExecutionResult == "" && len(item.ExecResults) == 0 && len(item.ExecutionProgress) == 0 {
			_, err := e.store.MutateItem(item.ID, func(i *InboxItem) {
				if !i.UserInterrupted {
					i.Status = StatusQueued
				}
			})
			if err != nil {
				slog.Error("recover subscription message", "error", err)
			}
			continue
		}
		// A terminal callback creates its deterministic result round and origin
		// transition in one state.json commit. If the daemon crashes before the
		// worker activates that still-queued round, replay is safe: no Proxy turn
		// has started and the deterministic ID prevents a duplicate result round.
		if item.Status == StatusQueued && isDurableExecutionResultRound(item) {
			e.queueRecoveredExecutionResult(item.ID, false)
			n++
			continue
		}
		if item.Status == StatusQueued && isDurableExecutionProgressRound(item) {
			e.queueRecoveredExecutionProgress(item.ID, false)
			n++
			continue
		}
		// A later terminal action owns the round even when an earlier reaction
		// was already persisted. Recover completed execution output as a draft,
		// and expose interrupted async execution as failed instead of hiding it
		// behind the reaction-only fallback.
		// 定时追问等待执行时仍保留旧私报，不能将它当作审批草稿盖过中断恢复。
		if item.ReplyDraft != "" && (!item.isTimer() || !item.AsyncExec) {
			if err := e.commitRecoveredItem(item.ID, func(i *InboxItem) {
				restoreReplyAfterInterruption(i, "进程重启导致追问中断，已保留原汇报")
				i.UpdatedAt = time.Now()
			}); err != nil {
				slog.Error("recover reply draft failed", "item", item.ID, "error", err)
			} else {
				n++
			}
			continue
		}
		// AsyncExec represents the newest active execution. Historical result
		// fields remain on the item across follow-up executions and must not hide
		// an interrupted current run during restart recovery. A reply draft still
		// wins because it is a later terminal decision awaiting approval.
		if item.AsyncExec {
			if err := e.recoverInterruptedExecution(item, false); err != nil {
				slog.Error("recover interrupted execution failed", "item", item.ID, "error", err)
			} else {
				n++
			}
			continue
		}
		if item.ExecutionResult != "" || len(item.ExecResults) > 0 {
			if err := e.commitRecoveredItem(item.ID, func(i *InboxItem) {
				i.Status = StatusDraft
				if i.ReplyDraft == "" {
					i.ReplyDraft = recoveredExecutionDraft(i)
				}
				i.UpdatedAt = time.Now()
			}); err != nil {
				slog.Error("recover execution output failed", "item", item.ID, "error", err)
			} else {
				n++
			}
			continue
		}
		if item.ReactionSentAt != nil {
			if err := e.commitRecoveredItem(item.ID, func(i *InboxItem) {
				sentAt := *i.ReactionSentAt
				i.Status = StatusSent
				i.SentAt = &sentAt
				i.Error = ""
				i.UpdatedAt = time.Now()
			}); err != nil {
				slog.Error("recover reaction-only round failed", "item", item.ID, "error", err)
			} else {
				n++
			}
			continue
		}
		if err := e.commitRecoveredItem(item.ID, func(i *InboxItem) {
			i.Status = StatusFailed
			i.Error = "进程重启导致轮次中断，可点击重跑"
			i.UpdatedAt = time.Now()
		}); err != nil {
			slog.Error("recover interrupted round failed", "item", item.ID, "error", err)
		} else {
			n++
		}
	}
	// Terminal state and reaction cleanup are deliberately separate. A process
	// may exit after persisting SentAt/StatusIgnored but before RemoveEmoji
	// succeeds. Those durable facts drive a best-effort retry on startup. The
	// reaction-pending index additionally covers archived rounds that the
	// narrowed startup load keeps out of memory (L2, R8).
	handled := map[string]bool{}
	for _, item := range e.store.ListInboxFor(InboxReadPurposeRecovery) {
		if item.SentAt == nil && item.Status != StatusIgnored {
			continue
		}
		handled[item.ID] = true
		sub, ok := e.subscriptionForItem(item)
		if !ok {
			slog.Warn("recover trigger reaction cleanup skipped: subscription unavailable",
				"subscription", item.SubscriptionID, "item", item.ID)
			continue
		}
		e.cleanupTriggerReactions(ctx, sub, item.ID)
	}
	for _, itemID := range e.store.ReactionPendingItemIDs() {
		if handled[itemID] {
			continue
		}
		item := e.store.ItemSnapshot(itemID)
		if item == nil || len(item.TriggerReactions) == 0 {
			continue
		}
		if item.SentAt == nil && item.Status != StatusIgnored {
			continue
		}
		sub, ok := e.subscriptionForItem(item)
		if !ok {
			slog.Warn("recover trigger reaction cleanup skipped: subscription unavailable",
				"subscription", item.SubscriptionID, "item", item.ID)
			continue
		}
		e.cleanupTriggerReactions(ctx, sub, item.ID)
	}
	return n
}

func (e *Engine) recoverInterruptedRecalls() {
	for _, snapshot := range e.store.ListInboxFor(InboxReadPurposeRecovery) {
		hasRecalling := false
		for _, attempt := range snapshot.ActionAttempts {
			if attempt.RecallStatus == ActionDeliveryRecalling {
				hasRecalling = true
				break
			}
		}
		if !hasRecalling {
			continue
		}
		updated, err := e.store.MutateItem(snapshot.ID, func(item *InboxItem) {
			for index := range item.ActionAttempts {
				attempt := &item.ActionAttempts[index]
				if attempt.RecallStatus == ActionDeliveryRecalling {
					attempt.RecallStatus = ActionDeliveryUnknown
					attempt.RecallError = "daemon restarted while message recall was in progress"
				}
			}
			item.UpdatedAt = time.Now()
		})
		if err != nil {
			slog.Error("recover interrupted message recall failed", "item", snapshot.ID, "error", err)
			continue
		}
		e.emit("inbox_updated", updated)
	}
}

func recoveredOwnerSkippedActionPlan(item *InboxItem) bool {
	if item == nil || item.Status != StatusProcessing || item.ActionPlan == nil || item.Decision == nil ||
		item.Decision.Action != "ignore" || item.Decision.Reasoning != ownerReplySkipReason {
		return false
	}
	hasSkipped := false
	hasPending := false
	allSettled := len(item.ActionAttempts) == len(item.ActionPlan.Actions) && len(item.ActionAttempts) > 0
	for _, attempt := range item.ActionAttempts {
		switch attempt.Status {
		case ActionDeliverySkipped:
			hasSkipped = true
		case ActionDeliveryPending:
			hasPending = true
		case ActionDeliverySent:
		default:
			allSettled = false
		}
	}
	return hasSkipped && (hasPending || allSettled)
}

func isDurableExecutionResultRound(item *InboxItem) bool {
	if item == nil || len(item.ExecResults) != 1 {
		return false
	}
	execID := strings.TrimSpace(item.ExecResults[0].ExecID)
	return execID != "" && item.ID == executionResultRoundID(item.SubscriptionID, execID)
}

func isDurableExecutionProgressRound(item *InboxItem) bool {
	event, ok := executionProgressRoundEvent(item)
	return ok && item.ID == executionProgressRoundID(item.SubscriptionID, event.ExecID, event.Sequence)
}

func (e *Engine) queueRecoveredExecutionResult(itemID string, created bool) {
	e.mu.Lock()
	if e.recoveredExecutionResults == nil {
		e.recoveredExecutionResults = map[string]bool{}
	}
	e.recoveredExecutionResults[itemID] = e.recoveredExecutionResults[itemID] || created
	e.mu.Unlock()
}

func (e *Engine) activateRecoveredExecutionResultRounds() {
	e.mu.Lock()
	ids := make([]string, 0, len(e.recoveredExecutionResults))
	createdByID := make(map[string]bool, len(e.recoveredExecutionResults))
	for itemID := range e.recoveredExecutionResults {
		ids = append(ids, itemID)
		createdByID[itemID] = e.recoveredExecutionResults[itemID]
	}
	e.recoveredExecutionResults = map[string]bool{}
	e.mu.Unlock()
	sort.Slice(ids, func(i, j int) bool {
		left := e.store.ItemSnapshot(ids[i])
		right := e.store.ItemSnapshot(ids[j])
		if left == nil || right == nil || left.CreatedAt.Equal(right.CreatedAt) {
			return ids[i] < ids[j]
		}
		return left.CreatedAt.Before(right.CreatedAt)
	})
	for _, itemID := range ids {
		item := e.store.ItemSnapshot(itemID)
		if item == nil || item.Status != StatusQueued || (!isDurableExecutionResultRound(item) && item.TalkReturnID == "") {
			continue
		}
		sub, ok := e.subscriptionForItem(item)
		if !ok {
			slog.Warn("activate recovered execution result skipped", "item", itemID, "subscription", item.SubscriptionID)
			continue
		}
		e.workerFor(sub).activateExecutionResultRound(item, createdByID[itemID])
	}
}

func (e *Engine) queueRecoveredExecutionProgress(itemID string, created bool) {
	e.mu.Lock()
	if e.recoveredExecutionProgress == nil {
		e.recoveredExecutionProgress = map[string]bool{}
	}
	e.recoveredExecutionProgress[itemID] = e.recoveredExecutionProgress[itemID] || created
	e.mu.Unlock()
}

func (e *Engine) activateRecoveredExecutionProgressRounds() {
	e.mu.Lock()
	ids := make([]string, 0, len(e.recoveredExecutionProgress))
	createdByID := make(map[string]bool, len(e.recoveredExecutionProgress))
	for itemID := range e.recoveredExecutionProgress {
		ids = append(ids, itemID)
		createdByID[itemID] = e.recoveredExecutionProgress[itemID]
	}
	e.recoveredExecutionProgress = map[string]bool{}
	e.mu.Unlock()
	sort.Strings(ids)
	for _, itemID := range ids {
		item := e.store.ItemSnapshot(itemID)
		if item == nil || item.Status != StatusQueued || !isDurableExecutionProgressRound(item) {
			continue
		}
		sub, ok := e.subscriptionForItem(item)
		if !ok {
			slog.Warn("activate recovered execution progress skipped", "item", itemID, "subscription", item.SubscriptionID)
			continue
		}
		e.workerFor(sub).activateExecutionProgressRound(item, createdByID[itemID])
	}
}

func (e *Engine) recoverInterruptedExecution(item *InboxItem, preservePlanStatus bool) error {
	if item == nil {
		return nil
	}
	var waitingExecIDs []string
	var waitingRoundIDs []string
	for _, execID := range item.ActiveExecIDs {
		if event, waiting := pendingExecutionInput(item, execID); waiting {
			if err := e.recoverWaitingInputExecutionRun(item.ID, execID, event.Summary); err != nil {
				return err
			}
			waitingExecIDs = append(waitingExecIDs, execID)
			waitingRoundIDs = append(waitingRoundIDs, executionProgressRoundIDs(item, execID)...)
		}
	}
	if len(waitingExecIDs) > 0 {
		updated, _, err := e.store.MutateItemAndRelated(item.ID, waitingRoundIDs, nil, func(i *InboxItem, related map[string]*InboxItem) bool {
			for _, execID := range waitingExecIDs {
				removeActiveExecID(i, execID)
			}
			if !i.AsyncExec && i.Status == StatusProcessing {
				i.Status = StatusSuperseded
			}
			i.UpdatedAt = time.Now()
			supersedeExecutionProgressRounds(related, ExecutionProgressInputRequired)
			return false
		})
		if err != nil {
			return err
		}
		for _, execID := range waitingExecIDs {
			_, _ = e.claimExternalExecuteCompletion(execID)
		}
		for _, roundID := range waitingRoundIDs {
			if round := e.store.ItemSnapshot(roundID); round != nil && len(round.ExecutionProgress) == 1 && round.ExecutionProgress[0].Kind == ExecutionProgressInputRequired {
				e.queueRecoveredExecutionProgress(roundID, false)
			}
		}
		e.emit("inbox_updated", updated)
		item = updated
		if !item.AsyncExec {
			return nil
		}
	}
	recoveryError := "进程重启导致执行中断，可点击重跑"
	events, err := e.recoverInterruptedExecutionRuns(item.ID, recoveryError)
	if err != nil {
		return err
	}
	if len(events) == 0 {
		for _, execID := range item.ActiveExecIDs {
			events = append(events, ExecResultEvent{ExecID: execID, ItemID: item.ID, Error: recoveryError})
		}
	}
	if len(events) == 0 {
		events = []ExecResultEvent{{ExecID: "recovered-" + item.ID, ItemID: item.ID, Error: recoveryError}}
	}
	sub, ok := e.subscriptionForItem(item)
	if !ok {
		return fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}
	w := e.workerFor(sub)
	resultRounds := make([]*InboxItem, 0, len(events))
	for _, event := range events {
		resultRounds = append(resultRounds, w.newExecutionResultRound(sub, w.resultRoundInput(event)))
	}
	updated, createdIDs, err := e.store.MutateItemAndInsert(item.ID, resultRounds, func(i *InboxItem) bool {
		if !preservePlanStatus {
			i.Status = StatusFailed
			i.Error = recoveryError
		}
		i.AsyncExec = false
		i.ActiveExecIDs = nil
		i.UpdatedAt = time.Now()
		return true
	})
	if err != nil {
		return err
	}
	e.emit("inbox_updated", updated)
	created := make(map[string]bool, len(createdIDs))
	for _, id := range createdIDs {
		created[id] = true
	}
	for index, event := range events {
		_, _ = e.claimExternalExecuteCompletion(event.ExecID)
		e.queueRecoveredExecutionResult(resultRounds[index].ID, created[resultRounds[index].ID])
	}
	return nil
}

func (e *Engine) commitRecoveredItem(itemID string, fn func(*InboxItem)) error {
	item, err := e.store.MutateItem(itemID, fn)
	if err != nil {
		return err
	}
	e.emit("inbox_updated", item)
	return nil
}

func recoveredExecutionDraft(item *InboxItem) string {
	results := make([]string, 0, len(item.ExecResults)+1)
	if text := strings.TrimSpace(item.ExecutionResult); text != "" {
		results = append(results, text)
	}
	for _, result := range item.ExecResults {
		text := strings.TrimSpace(result.Result)
		if result.Error != "" {
			text = strings.TrimSpace(result.Error)
		}
		if text != "" {
			results = append(results, text)
		}
	}
	return strings.Join(results, "\n\n")
}

// ListExecutionSessions 返回 registry 中可复用的 execution sessions。
func (e *Engine) ListExecutionSessions() []ExecutionSessionInfo {
	views := e.listExecutionSessionViews()
	results := make([]ExecutionSessionInfo, 0, len(views))
	for _, v := range views {
		canContinue := v.Status != "running"
		blockedReason := ""
		if !canContinue {
			blockedReason = "execution session is already running"
		}
		results = append(results, ExecutionSessionInfo{
			Key:               executionSessionKey(v.WorkDir),
			ID:                v.ID,
			Kind:              "managed",
			WorkDir:           v.WorkDir,
			AgentWorkDir:      v.AgentWorkDir,
			AgentType:         v.AgentType,
			AgentConfigName:   v.AgentConfigName,
			SessionID:         v.ID,
			AgentSessionID:    v.AgentSessionID,
			ProviderSource:    v.ProviderSource,
			ProviderTransport: v.ProviderTransport,
			Name:              v.Name,
			Workspace:         v.Workspace,
			Status:            v.Status,
			StatusSource:      "registry",
			CanContinue:       canContinue,
			BlockedReason:     blockedReason,
			CurrentTask:       v.CurrentTask,
			Summary:           v.Summary,
			LastResult:        v.LastResultSummary,
			Subscriptions:     executionViewSubscriptions(v),
			LastUsedItemID:    v.LastUsedItemID,
			LastEventAt:       v.UpdatedAt,
		})
	}
	return results
}

func executionViewSubscriptions(v ExecutionSessionView) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, id := range []string{v.OriginSubscriptionID, v.LastUsedSubscriptionID} {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func legacySessionAgentType(sessionID string) string {
	if sessionID == "" {
		return ""
	}
	// session_agents was introduced after claudecode had already been the
	// cc-stand default. Missing metadata means "legacy", not "use the currently
	// configured agent"; otherwise switching to Codex makes old Claude sessions
	// show an invalid Codex resume command.
	return "claudecode"
}

// ExecutionSessionForSubscription 返回指定订阅的 execution session 信息。
// 仅当该 execution session 已跑过（有 session ID）或正在运行时才返回。
func (e *Engine) ExecutionSessionForSubscription(subID string) *ExecutionSessionInfo {
	sub, ok := e.subscription(subID)
	if !ok {
		return nil
	}
	workspace := executionWorkspaceForSubscription(e.runtimeConfigSnapshot().DataDir, sub)
	reg, err := loadExecutionRegistry(workspace)
	if err != nil {
		return nil
	}
	var newest *ExecutionSessionRecord
	for _, rec := range reg.Sessions {
		if rec.LastUsedSubscriptionID != subID && rec.OriginSubscriptionID != subID {
			continue
		}
		if newest == nil || rec.UpdatedAt.After(newest.UpdatedAt) {
			newest = rec
		}
	}
	if newest == nil {
		return nil
	}
	return &ExecutionSessionInfo{
		Key:               executionSessionKey(newest.WorkDir),
		ID:                newest.ID,
		Kind:              "managed",
		WorkDir:           newest.WorkDir,
		AgentWorkDir:      newest.AgentWorkDir,
		AgentType:         executionRecordAgentType(newest),
		SessionID:         newest.ID,
		AgentSessionID:    visibleExecutionProviderSessionID(newest),
		ProviderSource:    newest.ProviderSource,
		ProviderTransport: newest.ProviderTransport,
		Name:              newest.Name,
		Workspace:         newest.Workspace,
		Status:            newest.Status,
		StatusSource:      "registry",
		CanContinue:       newest.Status != "running",
		CurrentTask:       newest.CurrentTask,
		Summary:           newest.Summary,
		LastResult:        newest.LastResultSummary,
	}
}

// ResetExecutionSession 重置指定 key 的 execution session。
func (e *Engine) ResetExecutionSession(key string) error {
	return e.dropRuntimeSession(key)
}

func (e *Engine) dropRuntimeSession(key string) error {
	e.runtimeLifecycleMu.RLock()
	defer e.runtimeLifecycleMu.RUnlock()
	lifecycle := e.runtimeLifecycleLock(key)
	lifecycle.Lock()
	defer lifecycle.Unlock()

	oldRt, err := e.removeRuntimeSession(key, nil, true)
	if err != nil {
		return fmt.Errorf("clear runtime session %q: %w", key, err)
	}

	if err := e.stopAgentRuntime(oldRt); err != nil {
		return fmt.Errorf("stop runtime %q: %w", key, err)
	}
	return nil
}

// discardRuntimeSessionAtBoundary fences a persisted session after a
// session-bound configuration change (currently proxy.work_dir). If no live
// runtime exists, metadata can be cleared immediately. A live runtime may be
// executing the very tool call that saved the configuration, so it is only
// marked here; runtimeFor clears and replaces it after rt.mu reaches the next
// turn boundary. The new prompt hash remains an independent restart fence.
func (e *Engine) discardRuntimeSessionAtBoundary(key string) error {
	e.runtimeLifecycleMu.RLock()
	defer e.runtimeLifecycleMu.RUnlock()
	lifecycle := e.runtimeLifecycleLock(key)
	lifecycle.Lock()
	defer lifecycle.Unlock()

	e.mu.Lock()
	rt := e.runtimes[key]
	if rt != nil {
		rt.discardSession = true
		e.mu.Unlock()
		return nil
	}
	e.mu.Unlock()
	if err := e.store.ClearSession(key); err != nil {
		return fmt.Errorf("clear runtime session %q: %w", key, err)
	}

	return nil
}

// Health 返回轻量健康指标：最近一次轮询完成时间、在途 agent turn 数。
func (e *Engine) Health() (lastPoll time.Time, activeTurns int) {
	if ts := e.lastPollUnix.Load(); ts > 0 {
		lastPoll = time.Unix(ts, 0)
	}
	return lastPoll, int(e.activeTurns.Load())
}

type agentRuntime struct {
	mu              contextMutex // 串行化同一 runtime 的 agent 轮次
	agent           agentruntime.Agent
	session         agentruntime.AgentSession
	sessionTeardown *runtimeSessionTeardown
	agentType       string
	role            string
	subID           string
	ccID            string // 属于某条 CC 的 Proxy runtime；PID 文件按它分开
	contextFile     string // stable subscription CLI binding, only for Proxy
	// configHash identifies the effective in-process runtime configuration.
	// Unlike promptHash, it normalizes bridge-owned policy values only while
	// their model-visible command protocol remains compatible.
	configHash string

	// promptHash 记录当前 system prompt 的 hash，用于检测 prompt 变化后自动丢弃旧 session。
	promptHash string

	// turnMu 保护打断状态；可在轮次运行期间从其他 goroutine 获取。
	turnMu         sync.Mutex
	turnCancel     context.CancelFunc
	turnSession    agentruntime.AgentSession
	turnTeardown   *runtimeSessionTeardown
	turnItemID     string
	turnEpoch      uint64
	turnCapability string
	// turnGlobalAuthority snapshots privilege at Turn creation. A config update
	// may revoke it, but can never promote an already-running ordinary/Mission
	// Turn into a legacy global control Turn.
	turnGlobalAuthority bool
	// Only the live invocation that submitted this final plan may report its
	// result to the current internal request. Never persisted or inherited.
	turnFinalPlanHash string
	sendStarted       bool
	interrupted       bool
	sessionTainted    bool
	// lastTurnSessionStateless records the StatelessTurns shape of the session
	// that was running when claimRuntimeInterrupt claimed it. Recorded because
	// the interrupted turn's event loop closes and nils rt.session
	// (closeRuntimeSession) BEFORE runClaimedRound's interrupt branch runs, so
	// the branch cannot inspect the killed session directly. Reset every turn
	// in beginTurn; false unless a claim actually happened, so non-claim
	// interrupt shapes (e.g. superseded control re-entry) keep the historical
	// cursor semantics.
	lastTurnSessionStateless bool
	// staleInterruptItemID is set by an implicit TurnCommit that lost revision
	// CAS. Cancellation is deferred until the adapter emits the rejected CLI
	// invocation's ToolResult, which runAgentTurn persists as a control record.
	staleInterruptItemID string
	staleInterruptEpoch  uint64
	// discardSession is protected by Engine.mu and set after a persisted
	// workdir/session-boundary update. The active turn keeps running;
	// replacement clears metadata only after the runtime mutex reaches the next
	// safe boundary.
	discardSession bool
	// lastActiveUnix 记录最近一次 turn 结束时间（UnixMilli，atomic），供
	// SVIP-3 空闲 session 回收判定超龄。
	lastActiveUnix atomic.Int64
	cleanupBlocked atomic.Bool
	// cleanupRecoveryAt 记录上次触发锁死自愈的 Unix 秒，防止每条失败消息都重复起恢复 goroutine。
	cleanupRecoveryAt atomic.Int64
	// Bound before publication so detached teardown retains Engine-owned evidence.
	cleanupUnsafeTeardown *atomic.Bool
}

// sessionTeardownJoinTimeout caps how long bridge callers (which hold the
// runtime mutex) wait for an adapter session Close. It sits above the bounded
// worst case of every shipped adapter (claudecode graceful 120s + SIGTERM 5s +
// final reap wait) so healthy teardowns always join, while a genuinely hung
// Close is abandoned instead of wedging the subscription forever
// (issue #692878). var so tests can shrink it.
// 超时放弃后旧进程树可能成孤儿，靠 ERROR 日志可观测（#692878）。
var sessionTeardownJoinTimeout = 150 * time.Second

type runtimeSessionTeardown struct {
	once    sync.Once
	done    chan struct{}
	err     error
	session agentruntime.AgentSession
}

func newRuntimeSessionTeardown(session agentruntime.AgentSession) *runtimeSessionTeardown {
	return &runtimeSessionTeardown{done: make(chan struct{}), session: session}
}

func (t *runtimeSessionTeardown) close() error {
	return t.closeWithCleanupEvidence(nil)
}

// A later successful join cannot prove that a previously detached writer exited safely.
func (t *runtimeSessionTeardown) closeWithCleanupEvidence(unsafeTeardown *atomic.Bool) (err error) {
	defer func() {
		if err != nil && unsafeTeardown != nil {
			unsafeTeardown.Store(true)
		}
	}()
	if t == nil || t.session == nil {
		return nil
	}
	t.once.Do(func() {
		go func() {
			// t.err and t.done are written only by this goroutine; waiters
			// read them after done closes.
			t.err = t.session.Close()
			close(t.done)
		}()
	})
	select {
	case <-t.done:
		return t.err
	case <-time.After(sessionTeardownJoinTimeout):
		slog.Error("session teardown join timed out; abandoning session reap",
			"timeout", sessionTeardownJoinTimeout)
		return fmt.Errorf("session teardown timed out after %s", sessionTeardownJoinTimeout)
	}
}

// discardTaintedSession is called with rt.mu held before a replacement turn.
// It joins the sole teardown owner, then makes the captured session
// non-reusable.
func (rt *agentRuntime) discardTaintedSession() {
	rt.turnMu.Lock()
	tainted := rt.sessionTainted
	teardown := rt.sessionTeardown
	rt.turnMu.Unlock()
	if !tainted {
		return
	}
	if teardown != nil {
		_ = teardown.closeWithCleanupEvidence(rt.cleanupUnsafeTeardown)
	}
	rt.session = nil
	rt.sessionTeardown = nil
	rt.turnMu.Lock()
	rt.sessionTainted = false
	rt.turnMu.Unlock()
}

// killedTurnContextUnreachable reports whether a turn that just ended on
// this runtime leaves its input context unreachable for the replacement turn
// on the same runtime. It answers "can the next turn still see what the
// killed turn was given" — NOT "is the agent stateless"
// (specs/epic-fixed-hermes-proxy.md T2):
//
//   - sessionTainted (primary criterion): the interrupted session implemented
//     no agentruntime.TurnInterruptCapturer and was closed as the protocol fallback
//     (claimRuntimeInterrupt), so its in-flight context is gone with it. This
//     stays correct even if a future adapter wires turn continuation while a
//     killed turn's transcript remains unreachable — the main risk side is a
//     false negative here, not a false positive.
//   - lastTurnSessionStateless (secondary proxy, recorded at claim time):
//     the killed session declared StatelessTurns, i.e. its adapter rebuilds
//     context from the bridge-provided bootstrap every turn, so
//     delivered-but-unprocessed input is lost unless bridge redelivers it.
//     The property is captured in claimRuntimeInterrupt because the
//     interrupted turn's event loop closes and nils rt.session
//     (closeRuntimeSession) before runClaimedRound's interrupt branch runs —
//     the original plan of reading turnRuntime.session there would always
//     see nil (2026-08-26 coordinate note).
//
// Both fields are read under turnMu. Their writer is claimRuntimeInterrupt
// (per turn, before the turn ends) and their clearer is beginTurn of the
// NEXT turn — strictly after runClaimedRound's interrupt branch, so the
// read here sees this turn's values.
func (rt *agentRuntime) killedTurnContextUnreachable() bool {
	rt.turnMu.Lock()
	defer rt.turnMu.Unlock()
	return rt.sessionTainted || rt.lastTurnSessionStateless
}

// beginTurn publishes the per-turn cancellation handle before any potentially
// blocking session startup. InterruptItem can therefore linearize against both
// StartSession and Send; the durable UserInterrupted marker remains the
// fallback when an interrupt wins before the runtime itself is published.
func (rt *agentRuntime) beginTurn(ctx context.Context, itemID string) (context.Context, context.CancelFunc) {
	turnCtx, cancel := context.WithCancel(ctx)
	rt.turnMu.Lock()
	rt.turnCancel = cancel
	rt.turnSession = nil
	rt.turnTeardown = nil
	rt.turnItemID = itemID
	rt.turnEpoch++
	rt.turnCapability = newProxyTurnCapability()
	rt.turnGlobalAuthority = false
	rt.turnFinalPlanHash = ""
	rt.sendStarted = false
	rt.interrupted = false
	rt.lastTurnSessionStateless = false
	rt.staleInterruptItemID = ""
	rt.staleInterruptEpoch = 0
	rt.turnMu.Unlock()
	return turnCtx, cancel
}

func newProxyTurnCapability() string {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err == nil {
		return hex.EncodeToString(raw[:])
	}
	// Epoch validation remains the authority; this only keeps the capability
	// non-empty if the platform RNG is temporarily unavailable.
	return fmt.Sprintf("fallback-%d", time.Now().UnixNano())
}

func (rt *agentRuntime) endTurn(cancel context.CancelFunc) {
	cancel()
	rt.turnMu.Lock()
	rt.turnCancel = nil
	rt.turnSession = nil
	rt.turnTeardown = nil
	rt.turnItemID = ""
	rt.turnCapability = ""
	rt.turnGlobalAuthority = false
	rt.turnFinalPlanHash = ""
	rt.sendStarted = false
	rt.staleInterruptItemID = ""
	rt.staleInterruptEpoch = 0
	rt.turnMu.Unlock()
}

type agentRuntimeSpec struct {
	key       string
	ccID      string
	agentCfg  dingconfig.AgentConfig
	options   map[string]any
	agentType string
	role      string
	subID     string
	// binding 是这个 Proxy 会话的绑定值（处理键，见 lane.go）；lane 是它所在的通道。
	binding                string
	lane                   string
	promptHash             string
	configHash             string
	promptDeliveryContract string
	fingerprint            agentRuntimeFingerprint
	dataDir                string
	proxyWorkDir           string
}

type agentRuntimeFingerprint struct {
	AgentType              string         `json:"agent_type"`
	Role                   string         `json:"role"`
	ProtocolClass          string         `json:"protocol_class,omitempty"`
	PromptDeliveryContract string         `json:"prompt_delivery_contract,omitempty"`
	Options                map[string]any `json:"options"`
	Rules                  string         `json:"rules"`
	ExecutionRules         string         `json:"execution_rules"`
	ReplyRules             string         `json:"reply_rules"`
}

func hashAgentRuntimeFingerprint(fingerprint agentRuntimeFingerprint) (string, error) {
	encoded, err := json.Marshal(fingerprint)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(encoded)
	return hex.EncodeToString(h[:8]), nil
}

type processIDer interface {
	PID() int
}

func NewEngine(cfg *dingconfig.Config, store *Store) *Engine {
	return NewEngineWithConfigPath(cfg, store, "")
}

func NewEngineWithConfigPath(cfg *dingconfig.Config, store *Store, configPath string) *Engine {
	engine, err := OpenEngine(cfg, store, configPath, platformapi.DefaultRegistry)
	if err != nil {
		panic(err)
	}
	return engine
}

// OpenEngine validates plugin construction before creating runtime state.
func OpenEngine(cfg *dingconfig.Config, store *Store, configPath string, registry *platformapi.Registry, agents ...*agentruntime.Registry) (*Engine, error) {
	platforms, err := buildPlatforms(cfg, nil, nil, registry)
	if err != nil {
		return nil, err
	}
	if err := store.bindArchiveSources(cfg); err != nil {
		return nil, fmt.Errorf("bridge: bind archive routes: %w", err)
	}
	engine := newEngineWithPlatforms(cfg, store, configPath, registry, platforms)
	engine.agentRegistry = selectAgentRegistry(agents)
	return engine, nil
}
func newEngineWithPlatforms(cfg *dingconfig.Config, store *Store, configPath string, registry *platformapi.Registry, platforms map[string]platformapi.Transport) *Engine {
	if err := ensureGlobalSelfFile(globalSelfPath(cfg.Runtime.DataDir)); err != nil {
		slog.Warn("initialize global self memory failed", "error", err)
	}
	if err := agentruntime.ReapOwnedProcesses(""); err != nil {
		slog.Warn("reconcile owned agent processes", "error", err)
	}
	// 确保每个订阅的 proxy/execution workDir 和 memory 目录存在
	for _, sub := range cfg.Subscriptions {
		proxyDir := ProxyWorkDir(cfg.Runtime.DataDir, sub.ID)
		_ = os.MkdirAll(filepath.Join(proxyDir, "memory"), 0o755)
		execWorkspace := executionWorkspaceForSubscription(cfg.Runtime.DataDir, sub)
		_ = os.MkdirAll(execWorkspace, 0o755)
	}

	configPath = strings.TrimSpace(configPath)
	if configPath != "" {
		if absolute, err := filepath.Abs(configPath); err == nil {
			configPath = absolute
		}
		configPath = filepath.Clean(configPath)
	}
	e := &Engine{
		platformRegistry:             registry,
		cfg:                          cfg,
		store:                        store,
		configPath:                   configPath,
		platforms:                    platforms,
		runtimes:                     map[string]*agentRuntime{},
		runtimeLifecycleLocks:        map[string]*contextMutex{},
		workers:                      map[string]*subWorker{},
		executionProcesses:           map[string]*externalExecuteProcess{},
		completedExternalExecs:       map[string]time.Time{},
		recoveredExecutionResults:    map[string]bool{},
		recoveredExecutionProgress:   map[string]bool{},
		dreamAgentGate:               make(chan struct{}, 1),
		dreamNow:                     time.Now,
		dreamResourceProbe:           defaultDreamResourceProbe,
		sessionGate:                  dispatch.NewGate(cfg.Runtime.MaxConcurrentSessions),
		startedAt:                    time.Now(),
		executionProcessKiller:       signalExecutionProcess,
		executionProcessForceKiller:  forceKillExecutionProcess,
		executionProcessAlive:        executionProcessAlive,
		executionWatchdogGrace:       5 * time.Second,
		executionProcessLeaseTimeout: 30 * time.Second,
		executionForceKillGrace:      5 * time.Second,
		executionForceKillWait:       defaultExecutionForceKillWait,
		executionCompletionRetry:     5 * time.Second,
		proxyProcessKiller:           signalProxyProcess,
		proxyProcessAlive:            proxyProcessAlive,
		agentTurnIdleTimerFactory:    newAgentTurnIdleTimer,
		batchWindow:                  batchWindowForListenInterval(cfg.Runtime.ListenInterval),
		defaultSubscriptionNow:       time.Now,
		pollNow:                      time.Now,
		profilePollBackoffs:          map[string]profilePollBackoff{},
		profileCollectorLastRun:      map[string]time.Time{},
		unreadConversationState:      map[string]unreadConversationSnapshot{},
		pendingRotations:             map[string]string{},
		profileSelfInfo:              store.ProfileSelfInfo(),
		ownerReplyGuardPollTimeout:   defaultOwnerReplyGuardPollTimeout,
	}
	e.controlAddr.Store(cfg.Runtime.ServerAddr)
	for name, adapter := range platforms {
		e.bindPlatformIdentity(name, adapter)
	}
	// Old files never retain usable authority across engine restarts.
	for _, sub := range cfg.Subscriptions {
		if err := e.writeProxyContextFile(proxyContextFilePath(ProxyWorkDir(cfg.Runtime.DataDir, sub.ID)), sub.ID, ""); err != nil {
			slog.Warn("initialize proxy context file failed", "error", err)
		}
	}
	if storeInfo := store.SelfInfo(); storeInfo != nil {
		e.selfInfo = storeInfo
	} else {
		e.selfInfo = selfInfoFromConfig(cfg)
	}
	return e
}

func (e *Engine) RegisterExternalExecuteProcess(itemID string, pid int, optArgs ...ExternalExecuteProcessOptions) error {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return fmt.Errorf("item_id is required")
	}
	if pid <= 0 {
		return fmt.Errorf("pid must be positive")
	}
	item := e.store.Item(itemID)
	if item == nil {
		return fmt.Errorf("inbox item %q not found", itemID)
	}
	opt := ExternalExecuteProcessOptions{}
	if len(optArgs) > 0 {
		opt = optArgs[0]
	}
	execID := strings.TrimSpace(opt.ExecID)
	if execID == "" {
		execID = "legacy:" + itemID
	}
	e.mu.Lock()
	if e.executionProcesses == nil {
		e.executionProcesses = map[string]*externalExecuteProcess{}
	}
	if e.completedExternalExecs == nil {
		e.completedExternalExecs = map[string]time.Time{}
	}
	if _, completed := e.completedExternalExecs[execID]; completed {
		e.mu.Unlock()
		// A terminal claim is written before its durable state commit. Re-read
		// the origin here: an active run is still allowed to renew while that
		// commit is in flight, but a child registering after the durable commit
		// must receive already_finished and stop before starting its Agent.
		latest := e.store.ItemSnapshot(itemID)
		if latest == nil || !activeExecutionContains(latest.ActiveExecIDs, execID) || e.hasDurableExecutionResult(itemID, execID) {
			return errExternalExecuteFinished
		}
		return nil
	}
	if !strings.HasPrefix(execID, "legacy:") && !activeExecutionContains(item.ActiveExecIDs, execID) {
		e.mu.Unlock()
		if e.hasDurableExecutionResult(itemID, execID) {
			return errExternalExecuteFinished
		}
		return fmt.Errorf("execution %q is no longer active on item %q", execID, itemID)
	}
	proc := &externalExecuteProcess{ItemID: itemID, ExecID: execID, PID: pid}
	if previous := e.executionProcesses[execID]; previous != nil {
		if previous.watchdog != nil {
			previous.watchdog.Stop()
		}
		*proc = *previous
		proc.PID = pid
		proc.watchdog = nil
	}
	if !opt.DeadlineAt.IsZero() {
		proc.DeadlineAt = opt.DeadlineAt
	}
	if opt.Complete != (ExternalExecuteCompleteOptions{}) {
		proc.Complete = opt.Complete
	}
	e.executionProcesses[execID] = proc
	e.scheduleExternalExecutionWatchdogLocked(proc)
	e.mu.Unlock()
	return nil
}

func (e *Engine) ExternalExecuteFinished(itemID, execID string) bool {
	execID = strings.TrimSpace(execID)
	if execID == "" {
		return false
	}
	// The in-memory completion marker is only a claim while the durable origin
	// and result-round commit is in flight. A renewing child must keep running
	// until active_exec_ids is durably removed; otherwise a failed store commit
	// would strand the run after the child observes already_finished and exits.
	if item := e.store.Item(strings.TrimSpace(itemID)); item != nil && activeExecutionContains(item.ActiveExecIDs, execID) {
		return false
	}
	e.mu.Lock()
	_, completed := e.completedExternalExecs[execID]
	e.mu.Unlock()
	if completed {
		return true
	}
	return e.hasDurableExecutionResult(itemID, execID)
}

func activeExecutionContains(execIDs []string, execID string) bool {
	for _, activeID := range execIDs {
		if activeID == execID {
			return true
		}
	}
	return false
}

func (e *Engine) hasDurableExecutionResult(itemID, execID string) bool {
	origin := e.store.ItemSnapshot(strings.TrimSpace(itemID))
	if origin == nil {
		return false
	}
	round := e.store.ItemSnapshot(executionResultRoundID(origin.SubscriptionID, strings.TrimSpace(execID)))
	if !isDurableExecutionResultRound(round) {
		return false
	}
	result := round.ExecResults[0]
	return result.ExecID == execID && result.ItemID == origin.ID
}

func (e *Engine) registerExternalExecuteLease(start *ExternalExecuteStart) {
	if start == nil || strings.TrimSpace(start.ExecID) == "" {
		return
	}
	start.HistoryCapability = rand.Text()
	proc := &externalExecuteProcess{
		historyCapability: start.HistoryCapability,
		ItemID:            start.ItemID, ExecID: start.ExecID, DeadlineAt: start.DeadlineAt,
		usageAgentName: start.usageAgentName, usageSubID: start.SubscriptionID, usageSubName: start.usageSubName,
		Complete: ExternalExecuteCompleteOptions{
			Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name,
			AgentWorkDir: start.AgentWorkDir, Ephemeral: start.Ephemeral,
		},
	}
	e.mu.Lock()
	if e.executionProcesses == nil {
		e.executionProcesses = map[string]*externalExecuteProcess{}
	}
	if e.completedExternalExecs == nil {
		e.completedExternalExecs = map[string]time.Time{}
	}
	if _, completed := e.completedExternalExecs[start.ExecID]; !completed {
		e.executionProcesses[start.ExecID] = proc
		e.scheduleExternalExecutionWatchdogLocked(proc)
	}
	e.mu.Unlock()
}

func (e *Engine) scheduleExternalExecutionWatchdogLocked(proc *externalExecuteProcess) {
	if proc == nil {
		return
	}
	watchdogAt := time.Time{}
	if !proc.DeadlineAt.IsZero() {
		watchdogAt = proc.DeadlineAt.Add(e.executionWatchdogGrace)
	}
	if e.executionProcessLeaseTimeout > 0 {
		leaseExpiresAt := time.Now().Add(e.executionProcessLeaseTimeout)
		if watchdogAt.IsZero() || leaseExpiresAt.Before(watchdogAt) {
			watchdogAt = leaseExpiresAt
		}
	}
	if watchdogAt.IsZero() {
		return
	}
	delay := time.Until(watchdogAt)
	if delay < 0 {
		delay = 0
	}
	proc.watchdogGeneration++
	generation := proc.watchdogGeneration
	proc.watchdog = time.AfterFunc(delay, func() {
		e.executionWatchdogWorkers.Add(1)
		defer e.executionWatchdogWorkers.Add(-1)
		e.timeoutExternalExecute(proc.ExecID, proc, generation)
	})
}

func (e *Engine) stopExternalExecuteProcessAndWait(proc *externalExecuteProcess, reason string) error {
	if proc == nil || proc.PID <= 0 {
		return nil
	}
	e.mu.Lock()
	softKill := e.executionProcessKiller
	forceKill := e.executionProcessForceKiller
	alive := e.executionProcessAlive
	grace := e.executionForceKillGrace
	forceWait := e.executionForceKillWait
	e.mu.Unlock()
	if softKill != nil {
		if err := softKill(proc.PID); err != nil && (alive == nil || alive(proc.PID)) {
			slog.Warn("failed to interrupt execution process", "item_id", proc.ItemID, "exec_id", proc.ExecID, "pid", proc.PID, "reason", reason, "error", err)
		}
	}
	if alive == nil || !alive(proc.PID) {
		return nil
	}
	if grace < 0 {
		grace = 0
	}
	deadline := time.Now().Add(grace)
	for alive(proc.PID) && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if !alive(proc.PID) {
		return nil
	}
	if forceKill == nil {
		return fmt.Errorf("execution process %d is still alive after interrupt", proc.PID)
	}
	if err := forceKill(proc.PID); err != nil && alive(proc.PID) {
		return fmt.Errorf("force-kill execution process %d: %w", proc.PID, err)
	}
	if forceWait < 0 {
		forceWait = 0
	}
	forceDeadline := time.Now().Add(forceWait)
	for alive(proc.PID) && time.Now().Before(forceDeadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if alive(proc.PID) {
		return fmt.Errorf("execution process %d survived force-kill", proc.PID)
	}
	return nil
}

func (e *Engine) ClearExternalExecuteProcess(itemID string, execIDs ...string) {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" && len(execIDs) == 0 {
		return
	}
	execID := ""
	if len(execIDs) > 0 {
		execID = strings.TrimSpace(execIDs[0])
	}
	e.mu.Lock()
	for key, proc := range e.executionProcesses {
		if execID != "" && key != execID {
			continue
		}
		if itemID != "" && proc.ItemID != itemID {
			continue
		}
		if proc.watchdog != nil {
			proc.watchdog.Stop()
		}
		delete(e.executionProcesses, key)
	}
	e.mu.Unlock()
}

func (e *Engine) interruptExternalExecuteProcess(itemID string) {
	e.mu.Lock()
	var processes []*externalExecuteProcess
	for _, proc := range e.executionProcesses {
		if proc.ItemID != itemID {
			continue
		}
		processes = append(processes, proc)
	}
	e.mu.Unlock()
	for _, proc := range processes {
		if strings.HasPrefix(proc.ExecID, "legacy:") {
			if err := e.stopExternalExecuteProcessAndWait(proc, "item interrupted"); err != nil {
				slog.Warn("interrupt legacy execution process", "item_id", itemID, "pid", proc.PID, "error", err)
				continue
			}
			e.ClearExternalExecuteProcess(proc.ItemID, proc.ExecID)
			continue
		}
		// The completion claim is the linearization point: an explicit user
		// interrupt that claims first intentionally wins over a late successful
		// callback, which then becomes an idempotent no-op.
		claimedProc, claimed := e.claimExternalExecuteCompletion(proc.ExecID)
		if !claimed || claimedProc == nil {
			continue
		}
		if err := e.stopExternalExecuteProcessAndWait(claimedProc, "item interrupted"); err != nil {
			slog.Warn("interrupt execution process", "item_id", itemID, "exec_id", proc.ExecID, "error", err)
			e.releaseExternalExecuteCompletion(proc.ExecID, claimedProc)
			continue
		}
		if err := e.completeExternalExecuteClaimed(claimedProc.ItemID, claimedProc.ExecID, "", "用户已中断", claimedProc.Complete); err != nil {
			slog.Warn("complete interrupted execution", "item_id", itemID, "exec_id", proc.ExecID, "error", err)
			e.releaseExternalExecuteCompletion(proc.ExecID, claimedProc)
		}
	}
}

func (e *Engine) claimExternalExecuteCompletion(execID string) (*externalExecuteProcess, bool) {
	return e.claimExternalExecuteCompletionIfCurrent(execID, nil, 0)
}

func (e *Engine) claimExternalExecuteCompletionIfCurrent(execID string, expected *externalExecuteProcess, generation uint64) (*externalExecuteProcess, bool) {
	execID = strings.TrimSpace(execID)
	if execID == "" {
		return nil, true
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.completedExternalExecs == nil {
		e.completedExternalExecs = map[string]time.Time{}
	}
	if _, exists := e.completedExternalExecs[execID]; exists {
		return nil, false
	}
	proc := e.executionProcesses[execID]
	if expected != nil && (proc != expected || proc.watchdogGeneration != generation) {
		return nil, false
	}
	e.markExternalExecuteCompletedLocked(execID)
	if proc != nil {
		if proc.watchdog != nil {
			proc.watchdog.Stop()
		}
		delete(e.executionProcesses, execID)
	}
	return proc, true
}

func (e *Engine) markExternalExecuteCompletedLocked(execID string) {
	now := time.Now()
	for completedID, completedAt := range e.completedExternalExecs {
		if now.Sub(completedAt) > completedExternalExecRetention {
			delete(e.completedExternalExecs, completedID)
		}
	}
	if len(e.completedExternalExecs) >= completedExternalExecLimit {
		oldestID := ""
		var oldestAt time.Time
		for completedID, completedAt := range e.completedExternalExecs {
			if oldestID == "" || completedAt.Before(oldestAt) {
				oldestID = completedID
				oldestAt = completedAt
			}
		}
		delete(e.completedExternalExecs, oldestID)
	}
	e.completedExternalExecs[execID] = now
}

func (e *Engine) releaseExternalExecuteCompletion(execID string, proc *externalExecuteProcess) {
	execID = strings.TrimSpace(execID)
	if execID == "" {
		return
	}
	e.mu.Lock()
	delete(e.completedExternalExecs, execID)
	if proc != nil {
		e.executionProcesses[execID] = proc
		e.scheduleExternalExecutionWatchdogLocked(proc)
	}
	e.mu.Unlock()
}

func (e *Engine) retryExternalExecuteCompletion(execID string, proc *externalExecuteProcess) {
	if proc == nil || strings.TrimSpace(execID) == "" {
		return
	}
	e.mu.Lock()
	delete(e.completedExternalExecs, execID)
	if proc.watchdog != nil {
		proc.watchdog.Stop()
	}
	delay := e.executionCompletionRetry
	if delay <= 0 {
		delay = 5 * time.Second
	}
	e.executionProcesses[execID] = proc
	proc.watchdogGeneration++
	generation := proc.watchdogGeneration
	proc.watchdog = time.AfterFunc(delay, func() {
		e.executionWatchdogWorkers.Add(1)
		defer e.executionWatchdogWorkers.Add(-1)
		e.timeoutExternalExecute(execID, proc, generation)
	})
	e.mu.Unlock()
}

func (e *Engine) timeoutExternalExecute(execID string, expected *externalExecuteProcess, generation uint64) {
	proc, claimed := e.claimExternalExecuteCompletionIfCurrent(execID, expected, generation)
	if !claimed || proc == nil {
		return
	}
	if err := e.stopExternalExecuteProcessAndWait(proc, "execution lease or explicit deadline expired"); err != nil {
		slog.Error("stop timed out execution", "item_id", proc.ItemID, "exec_id", execID, "error", err)
		e.retryExternalExecuteCompletion(execID, proc)
		return
	}
	deadline := proc.DeadlineAt
	errorMessage := "execution process heartbeat expired"
	if proc.PID <= 0 {
		errorMessage = "execution process registration expired"
	}
	if !deadline.IsZero() && !time.Now().Before(deadline) {
		errorMessage = "execution timed out"
	}
	if errorMessage == "execution timed out" && !deadline.IsZero() {
		errorMessage = "execution timed out at " + deadline.Format(time.RFC3339)
	}
	if err := e.completeExternalExecuteClaimed(proc.ItemID, execID, "", errorMessage, proc.Complete); err != nil {
		slog.Error("complete timed out execution", "item_id", proc.ItemID, "exec_id", execID, "error", err)
		e.retryExternalExecuteCompletion(execID, proc)
	}
}

func removeActiveExecID(item *InboxItem, execID string) {
	if item == nil {
		return
	}
	execID = strings.TrimSpace(execID)
	if execID == "" {
		item.AsyncExec = false
		item.ActiveExecIDs = nil
		return
	}
	filtered := item.ActiveExecIDs[:0]
	for _, activeID := range item.ActiveExecIDs {
		if activeID != execID {
			filtered = append(filtered, activeID)
		}
	}
	item.ActiveExecIDs = filtered
	item.AsyncExec = len(item.ActiveExecIDs) > 0
}

func batchWindowForListenInterval(interval time.Duration) time.Duration {
	return interval * 5 / 2
}

func initialPollLookback(interval time.Duration) time.Duration {
	lookback := 2 * interval
	if lookback < time.Minute {
		return time.Minute
	}
	return lookback
}

func pollCursorOverlap(interval time.Duration) time.Duration {
	if interval <= 0 {
		return 2 * time.Second
	}
	if interval < 2*time.Second {
		return 2 * time.Second
	}
	if interval > 10*time.Second {
		return 10 * time.Second
	}
	return interval
}

func pollStartTime(now time.Time, interval time.Duration, cursor PollCursor) time.Time {
	if cursor.TimestampUnixMilli <= 0 {
		return now.Add(-initialPollLookback(interval))
	}
	return time.UnixMilli(cursor.TimestampUnixMilli).Add(-pollCursorOverlap(interval))
}

func conversationScanStartTime(now time.Time, interval time.Duration, scanCursor int64, pollCursor PollCursor) time.Time {
	if scanCursor > 0 {
		return time.UnixMilli(scanCursor).Add(-pollCursorOverlap(interval))
	}
	return pollStartTime(now, interval, pollCursor)
}

func (e *Engine) SetBroadcast(fn BroadcastFunc) {
	if fn == nil {
		e.broadcast.Store(nil)
		return
	}
	e.broadcast.Store(&fn)
}

// broadcastFunc 原子读取当前广播函数；未设置时返回 nil。
func (e *Engine) broadcastFunc() BroadcastFunc {
	if p := e.broadcast.Load(); p != nil {
		return *p
	}
	return nil
}

func (e *Engine) SetConfigSaver(fn func(*dingconfig.Config) error) {
	e.saveConfig = fn
}

// withConfigMutation serializes server-side config writes with PollOnce. The
// poll cycle reads and may extend subscriptions, so mutating the shared config
// concurrently would race and could lose either side's changes.
func (e *Engine) withConfigMutation(fn func() error) error {
	e.pollMu.Lock()
	defer e.pollMu.Unlock()
	return fn()
}

// dwsAdapterFor 在 platformsMu 读锁下取 adapter。配置提交替换
// adapter 与轮询读取因此不会竞争；被替换的旧 adapter 由持有它的在途
// 周期自然用完，下一周期读取新 adapter。
func (e *Engine) platformFor(name string) platformapi.Transport {
	e.platformsMu.RLock()
	defer e.platformsMu.RUnlock()
	return e.platforms[name]
}

// dwsAdapterFor is restricted to DWS account management and activity discovery.
// Common message, approval and delivery paths use platformFor.
func (e *Engine) dwsAdapterFor(name string) *dingtalkdws.Adapter {
	adapter, _ := e.platformFor(name).(*dingtalkdws.Adapter)
	return adapter
}
func (e *Engine) platformAdaptersSnapshot() []*dingtalkdws.Adapter {
	e.platformsMu.RLock()
	defer e.platformsMu.RUnlock()
	var adapters []*dingtalkdws.Adapter
	for _, transport := range e.platforms {
		if adapter, ok := transport.(*dingtalkdws.Adapter); ok {
			adapters = append(adapters, adapter)
		}
	}
	return adapters
}
func (e *Engine) publishPlatforms(next map[string]platformapi.Transport) {
	for name, adapter := range next {
		e.bindPlatformIdentity(name, adapter)
	}
	e.platformsMu.Lock()
	e.platforms = next
	e.platformsMu.Unlock()
}

// withDeliveryRetryOptions merges the configured bounded send retry policy into
// DWS platform options. Explicit platform options always win; the merged copy
// never triggers delivery itself, it only tunes the adapter's retry budget.
func withDeliveryRetryOptions(cfg *dingconfig.Config, options map[string]any) map[string]any {
	if cfg == nil {
		return options
	}
	retry := cfg.DeliveryRetry
	merged := make(map[string]any, len(options)+3)
	for key, value := range options {
		merged[key] = value
	}
	if _, ok := merged["send_attempts"]; !ok && retry.SendAttempts > 0 {
		merged["send_attempts"] = retry.SendAttempts
	}
	if _, ok := merged["send_retry_backoff"]; !ok && retry.SendRetryBackoff > 0 {
		merged["send_retry_backoff"] = retry.SendRetryBackoff.String()
	}
	if _, ok := merged["send_idempotent_replay"]; !ok {
		merged["send_idempotent_replay"] = retry.SendIdempotentReplayEnabled()
	}
	return merged
}

func platformOptionsEqual(left, right map[string]any) bool {
	leftBytes, leftErr := yaml.Marshal(left)
	rightBytes, rightErr := yaml.Marshal(right)
	if leftErr != nil || rightErr != nil {
		return leftErr == rightErr && len(left) == 0 && len(right) == 0
	}
	return string(leftBytes) == string(rightBytes)
}

// UpdateConfig 以读-改-写方式提交一次窄更新（订阅增删改、全局规则、
// schedule/dream 开关、引擎自学习字段等），与整份 CommitConfigCAS 共用
// 同一把配置 authority 锁，天然不互相覆盖。mutate 只允许修改传入的待提交
// clone 并做纯校验，不得发起 DWS 等外部调用；外部调用必须在调用前完成。
// mutate 返回 ErrConfigUnchanged 时跳过持久化并视为成功。persist 为 nil
// 时使用引擎注入的 saveConfig；持久化失败不切换内存态、不重建 adapter。
func (e *Engine) UpdateConfig(mutate func(cfg *dingconfig.Config) error, persist func(*dingconfig.Config) error) (*dingconfig.Config, string, error) {
	if mutate == nil {
		return nil, "", fmt.Errorf("bridge: update config without mutate")
	}
	e.pollMu.Lock()
	defer e.pollMu.Unlock()
	currentETag, err := configETag(e.cfg)
	if err != nil {
		return nil, "", err
	}
	next := e.cfg.Clone()
	if err := mutate(next); err != nil {
		if errors.Is(err, ErrConfigUnchanged) {
			return e.cfg.Clone(), currentETag, nil
		}
		return e.cfg.Clone(), currentETag, err
	}
	if persist == nil {
		persist = e.saveConfig
	}
	nextETag, err := configETag(next)
	if err != nil {
		return e.cfg.Clone(), currentETag, err
	}
	candidates, err := buildPlatforms(next, e.cfg, e.platforms, e.platformRegistry)
	if err != nil {
		return e.cfg.Clone(), currentETag, err
	}
	if persist != nil {
		if err := persist(next); err != nil {
			return e.cfg.Clone(), currentETag, fmt.Errorf("bridge: persist config: %w", err)
		}
	}
	// 内容换页而非替换指针：Server 与 Engine 共享同一配置对象身份，
	// 提交成功后双方读到的始终是同一份已提交配置。ETag 已在 persist 前
	// 对 candidate 算好，持久化成功后不再有失败回滚窗口。
	old := e.cfg.Clone()
	*e.cfg = *next
	e.store.publishArchiveSources(next)
	e.publishPlatforms(candidates)
	revokeRemovedProxyContextFiles(old, e.cfg)
	e.syncTimerCCs()
	return e.cfg.Clone(), nextETag, nil
}

func (e *Engine) runtimeConfigSnapshot() dingconfig.RuntimeConfig {
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	return e.cfg.Clone().Runtime
}

func selfInfoFromConfig(cfg *dingconfig.Config) *platformapi.SelfInfo {
	for _, sub := range cfg.Subscriptions {
		if sub.OwnerName == "" || sub.Source.Type != "user" {
			continue
		}
		if sub.Source.Target == "" && sub.Source.TargetOpenID == "" {
			continue
		}
		return &platformapi.SelfInfo{
			Nick:   sub.OwnerName,
			UserID: sub.Source.Target,
			OpenID: sub.Source.TargetOpenID,
		}
	}
	return nil
}

// DetectSelfName 从 DWS 自动获取当前登录用户的花名。
// 应在 server/daemon 启动时调用一次，测试中可跳过。
// DetectSelf 从 DWS 获取当前登录用户信息并缓存。
func (e *Engine) DetectSelf() {
	for _, adapter := range []*dingtalkdws.Adapter{e.dwsAdapterFor("dingtalkdws")} {
		if adapter == nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		infos, err := adapter.GetSelfProfiles(ctx)
		profiles, profilesErr := adapter.ProfileTags(ctx)
		cancel()
		if err != nil {
			slog.Warn("detect DWS profile identities failed", "error", err)
			break
		}
		if len(infos) == 0 {
			// get-self 失败但 fallback 验证认证 OK,无身份字段。
			// 不调 SetSelfInfo(避免空值覆盖缓存的 override 数据),保留已有缓存。
			cached := e.SelfInfo()
			if cached != nil && (cached.UserID != "" || cached.OpenID != "") {
				slog.Info("DWS self degraded, using cached identity", "profile", "primary", "success", true)
			} else {
				slog.Info("DWS self degraded (get-self failed, auth OK via fallback); use /api/self/override to set identity")
			}
		}
		profileInfos := make(map[string]*platformapi.SelfInfo, len(infos))
		if profilesErr == nil {
			for _, profile := range profiles {
				if profile != "" {
					// Resolve fallback at commit time so a concurrent manual save
					// cannot be erased by an earlier discovery snapshot.
					profileInfos[profile] = nil
				}
			}
		}
		for profile, info := range infos {
			if profile == "" {
				e.SetSelfInfo(info)
				continue
			}
			profileInfos[profile] = cloneSelfInfo(info)
		}
		e.replaceProfileSelfInfo(profileInfos)
		if cached := e.SelfInfo(); cached != nil {
			slog.Info("detected primary DWS user", "profile", "primary", "success", true)
		}
		slog.Info("detected DWS profile identities", "profiles", len(infos))
		break
	}
}

// RefreshDWSProfiles invalidates cached profile discovery and refreshes all
// profile-scoped identities. It is called after a successful DWS login so a
// newly authorized organization becomes usable without restarting cc-stand.
func (e *Engine) RefreshDWSProfiles() {
	for _, adapter := range e.platformAdaptersSnapshot() {
		adapter.InvalidateProfileCache()
	}
	e.DetectSelf()
}

func (e *Engine) replaceProfileSelfInfo(infos map[string]*platformapi.SelfInfo) {
	e.identityWriteMu.Lock()
	defer e.identityWriteMu.Unlock()
	e.profileSelfInfoMu.RLock()
	previous := cloneProfileSelfInfo(e.profileSelfInfo)
	e.profileSelfInfoMu.RUnlock()
	refreshed := make(map[string]*platformapi.SelfInfo, len(infos))
	for profile, info := range infos {
		profile = strings.TrimSpace(profile)
		if profile == "" {
			continue
		}
		if merged := mergeSelfInfo(previous[profile], info); merged.HasIdentity() {
			refreshed[profile] = merged
		}
	}
	if err := e.store.SetProfileSelfInfo(refreshed); err != nil {
		slog.Warn("persist DWS profile identities failed", "error", err)
		return
	}
	e.profileSelfInfoMu.Lock()
	e.profileSelfInfo = refreshed
	e.profileSelfInfoMu.Unlock()
}

func (e *Engine) setProfileSelfInfo(profile string, info *platformapi.SelfInfo) {
	if err := e.saveProfileSelfInfo(profile, info); err != nil {
		slog.Warn("persist DWS profile identity failed", "profile", profile, "error", err)
	}
}

func (e *Engine) saveProfileSelfInfo(profile string, info *platformapi.SelfInfo) error {
	profile = strings.TrimSpace(profile)
	if profile == "" {
		return e.saveSelfInfo(info)
	}
	if !info.HasIdentity() {
		return fmt.Errorf("DWS identity requires a user ID or openDingTalkId")
	}
	e.identityWriteMu.Lock()
	defer e.identityWriteMu.Unlock()
	e.profileSelfInfoMu.RLock()
	updated := cloneProfileSelfInfo(e.profileSelfInfo)
	e.profileSelfInfoMu.RUnlock()
	updated[profile] = mergeSelfInfo(updated[profile], info)
	if err := e.store.SetProfileSelfInfo(updated); err != nil {
		return err
	}
	e.profileSelfInfoMu.Lock()
	e.profileSelfInfo = updated
	e.profileSelfInfoMu.Unlock()
	return nil
}

func usableSelfInfo(info *platformapi.SelfInfo) bool {
	return info.HasIdentity()
}

// ensureProfileIdentity lazily fills identities for profiles added through the
// DWS CLI after cc-stand started. Identity failure is isolated from message
// collection: verified mentions may trigger while identity is being repaired.
func (e *Engine) ensureProfileIdentity(ctx context.Context, platform, profile string, adapter *dingtalkdws.Adapter, now time.Time) {
	if adapter == nil {
		return
	}
	if platform != "dingtalkdws" {
		e.ensurePlatformIdentity(ctx, platform, profile, adapter)
		return
	}
	profile = strings.TrimSpace(profile)
	if usableSelfInfo(e.selfInfoForProfile(profile)) {
		return
	}
	key := profileCollectorKey(platform, profile, "identity")
	if !e.profileCollectorReady(key, now) {
		return
	}
	info, err := adapter.GetSelfProfile(ctx, profile)
	if err != nil || !usableSelfInfo(info) {
		if err == nil {
			err = fmt.Errorf("DWS returned no usable identity")
		}
		backoff := e.recordProfilePollFailure(key, now, err)
		if isDWSRateLimitError(err) {
			e.recordProfileRateLimit(platform, profile, now)
		}
		logPollFailure("profile identity pending; verified mentions remain available", key, backoff, err, "platform", platform, "profile", profile)
		return
	}
	if profile == "" {
		e.SetSelfInfo(info)
	} else {
		e.setProfileSelfInfo(profile, info)
	}
	e.profileCollectorSucceeded(key, now)
	slog.Info("refreshed DWS profile identity", "profile", profile, "success", true)
}

// SelfInfo returns the cached DWS user info, or nil if not yet detected.
func (e *Engine) SelfInfo() *platformapi.SelfInfo {
	e.selfInfoMu.RLock()
	defer e.selfInfoMu.RUnlock()
	return cloneSelfInfo(e.selfInfo)
}

// SetSelfInfo updates the runtime and persisted DWS identity cache.
// Empty fields from a fresh DWS lookup do not erase existing fields for the
// same account; this keeps trigger identity stable across transient DWS
// supplement failures.
func (e *Engine) SetSelfInfo(info *platformapi.SelfInfo) {
	if err := e.saveSelfInfo(info); err != nil {
		slog.Warn("persist DWS self info failed", "error", err)
	}
}

func (e *Engine) saveSelfInfo(info *platformapi.SelfInfo) error {
	if info == nil {
		return nil
	}
	beforeName, beforeKnown := e.selfPromptIdentity()
	e.identityWriteMu.Lock()
	merged := mergeSelfInfo(e.SelfInfo(), info)
	if strings.TrimSpace(merged.Name) == "(manual, please verify)" {
		merged.Name = ""
	}
	if err := e.store.SetSelfInfo(merged); err != nil {
		e.identityWriteMu.Unlock()
		return err
	}
	e.selfInfoMu.Lock()
	e.selfInfo = merged
	e.selfInfoMu.Unlock()
	e.identityWriteMu.Unlock()
	afterName, afterKnown := e.selfPromptIdentity()
	if beforeName != afterName || beforeKnown != afterKnown {
		e.resetProxyRuntimes()
	}
	return nil
}

func mergeSelfInfo(cached, detected *platformapi.SelfInfo) *platformapi.SelfInfo {
	if detected == nil {
		return cloneSelfInfo(cached)
	}
	out := *detected
	if cached == nil {
		return &out
	}
	// Message evidence is a fallback, never a replacement for an established
	// identity. An explicit manual save or a successful contact lookup may update it.
	if detected.Source == "conversations" && cached.HasIdentity() {
		return cloneSelfInfo(cached)
	}
	sameUser := out.ComparableUserID() == "" || cached.ComparableUserID() == "" || out.ComparableUserID() == cached.ComparableUserID()
	if out.OpenID != "" && cached.OpenID != "" && out.OpenID != cached.OpenID {
		sameUser = false
	}
	if !sameUser {
		return &out
	}
	if out.Nick == "" {
		out.Nick = cached.Nick
	}
	if out.Name == "" {
		out.Name = cached.Name
	}
	if out.UserID == "" {
		out.UserID = cached.UserID
	}
	if out.OpenID == "" {
		out.OpenID = cached.OpenID
	}
	return &out
}

func (e *Engine) selfNick() string {
	name, _ := e.selfPromptIdentity()
	return name
}

func verifiedSelfName(name string) string {
	name = strings.TrimSpace(name)
	switch name {
	case "", "我", "(manual, please verify)":
		return ""
	default:
		return name
	}
}

func (e *Engine) selfPromptIdentity() (name string, known bool) {
	info := e.SelfInfo()
	if info == nil {
		return "", false
	}
	name = verifiedSelfName(info.Nick)
	if name == "" {
		name = verifiedSelfName(info.Name)
	}
	known = info.HasIdentity()
	return name, known
}

// buildSelfName 构造自订阅的显示名称，格式为 "我(真名·花名)"。
// 如果只有真名或只有花名，则只显示一个；如果都没有，返回 "我"。
func buildSelfName(realName, nick string) string {
	if realName == "" && nick == "" {
		return "我"
	}
	if realName == "" {
		return "我(" + nick + ")"
	}
	if nick == "" || realName == nick {
		return "我(" + realName + ")"
	}
	return "我(" + realName + "·" + nick + ")"
}

// EnsureSelfSubscription 在 selfInfo 可用时，确保「订阅自己」的条目存在且置顶。
// 认亲分两档：严格档只认空 profile 或已物化到当前主组织的本人单聊；兜底档只在
// 确定性 ID 冲突、或组织 discovery 不可用（selfProfile 为空）时把同账号条目认回
// 自订阅。两档都只做置顶 + 改名 + （同组织时）修旧版写错的 target，profile / ID
// 这些路由与存储身份一律不动。都认不出时新建并置顶；若新建会撞上别的订阅已占用
// 的 ID，则只报错不写盘——追加同 ID 条目会让 Load 直接拒绝整份配置。
// 返回是否有变更（新建或重排）。
func (e *Engine) EnsureSelfSubscription(configPath string) bool {
	e.pollMu.Lock()
	defer e.pollMu.Unlock()
	selfInfo := e.SelfInfo()
	if selfInfo == nil {
		return false
	}
	if !selfInfo.HasIdentity() {
		return false
	}

	// 自订阅物化（v2.5.3 不变量）：新建「我自己」单聊时带显式组织，不再产生
	// 空 profile。discovery 不可用时 selfProfile 为空，保持 legacy 行为，由
	// 修复引擎兜底显性上报。
	adapter := e.dwsAdapterFor("dingtalkdws")
	selfProfile := e.explicitProfileSelector(context.Background(), adapter, "")

	// 查找已有的 self 订阅（兼容旧版 userId 被误放入 TargetOpenID 的情况）。
	// 匹配空 profile 或已物化到当前主组织的 self 订阅；带其他显式组织的同工号
	// 订阅是另一个人（外部组织同 user-id），不能复用为「我自己」。这样修复引擎
	// 把空 profile self 订阅钉到主组织后，下次启动能认回它而不是新建重复条目。
	candidateSource := dingconfig.SourceConfig{
		Type:         "user",
		Target:       selfInfo.UserID,
		TargetOpenID: selfInfo.OpenID,
		Profile:      selfProfile,
	}
	candidateID := deriveSubscriptionID(candidateSource)
	existingIdx := -1
	for i, sub := range e.cfg.Subscriptions {
		// 严格档也限在默认 DWS 键空间：非默认平台实例的 ID 走
		// derivePlatformSubscriptionID，与这里的候选 ID 不是同一套身份，
		// 不能被自订阅认亲抢走。
		if !selfSubscriptionPlatformMatches(sub) || sub.Source.Type != "user" {
			continue
		}
		// 带「别人的 open id」的条目永远不是「我自己」，包括只有工号相同的
		// 外部组织同人条目。不拦这一步，严格档会把它改名、置顶并把
		// target_open_id 改写成本人 —— 就地错绑，不可逆。
		if selfSubscriptionForeignOpenID(sub, selfInfo) {
			continue
		}
		if profile := strings.TrimSpace(sub.Source.Profile); profile != "" && profile != selfProfile {
			continue
		}
		if selfSubscriptionIdentityMatches(sub, selfInfo) {
			existingIdx = i
			break
		}
	}
	if existingIdx < 0 {
		// 兜底认亲（v2.6.5 重复 ID 事故）。两类真实形状会让上面的严格匹配认不出
		// 「我自己」，而新建条目又正好撞上同一个确定性 ID，把 config.yaml 写成
		// Load 直接拒绝装载的脏配置（duplicate subscription id → 重启拒启、
		// 依赖装载配置的每一轮动作全部失败）：
		//   1. pre-profile ID：v2.5.3 之前创建的自订阅，ID 里没有组织段；之后被
		//      修复引擎钉到显式组织但**保留 ID**（保 ID 窄增量，见
		//      docs/stock-blank-subscription-migration-design.md 与
		//      preservesPreProfileSubscriptionID）。组织 discovery 不可用时
		//      selfProfile 为空，候选 ID 恰好等于这条 legacy ID。
		//   2. selfProfile 为空时任何显式组织的自订阅都被 profile 闸跳过；此时
		//      根本判不出「我自己」属于哪个组织，再建一条空白 profile 条目只会
		//      造出同账号孪生。
		// 认亲必须持有 open id 级证据或老的自订阅标记：同工号在外部组织是另一个
		// 人（严格档的 profile 闸就是为它设的），把它改名置顶成「我自己」是错绑。
		// 认上后只做置顶和改名：profile、target、ID 都是路由/存储身份，一律不动。
		//
		// 两遍扫描把「认哪一条」收敛成证据强弱而不是列表顺序：先认已经占着候选 ID
		// 的那条（最强证据，也正是事故形状），再认 open id / 标记命中的那条。
		for i, sub := range e.cfg.Subscriptions {
			if !selfSubscriptionPlatformMatches(sub) || selfSubscriptionForeignOpenID(sub, selfInfo) {
				continue
			}
			if sub.ID == candidateID && selfSubscriptionIdentityMatches(sub, selfInfo) &&
				selfSubscriptionPositiveEvidence(sub, selfInfo) {
				existingIdx = i
				break
			}
		}
		if existingIdx < 0 && selfProfile == "" {
			for i, sub := range e.cfg.Subscriptions {
				if !selfSubscriptionPlatformMatches(sub) || selfSubscriptionForeignOpenID(sub, selfInfo) {
					continue
				}
				if selfSubscriptionIdentityMatches(sub, selfInfo) && selfSubscriptionPositiveEvidence(sub, selfInfo) {
					existingIdx = i
					break
				}
			}
		}
	}

	nick := e.selfNick()
	realName := verifiedSelfName(selfInfo.Name)
	selfName := buildSelfName(realName, nick)
	ownerName := nick
	if ownerName == "" {
		// owner_name is also the legacy self-subscription marker. "我" is a
		// contextual label, not an invented person name.
		ownerName = "我"
	}
	changed := false

	if existingIdx >= 0 {
		// 已存在：确保置顶并更新 owner_name
		if existingIdx != 0 {
			sub := e.cfg.Subscriptions[existingIdx]
			e.cfg.Subscriptions = append(e.cfg.Subscriptions[:existingIdx], e.cfg.Subscriptions[existingIdx+1:]...)
			e.cfg.Subscriptions = append([]dingconfig.SubscriptionConfig{sub}, e.cfg.Subscriptions...)
			changed = true
		}
		if e.cfg.Subscriptions[0].Name != selfName {
			e.cfg.Subscriptions[0].Name = selfName
			changed = true
		}
		if e.cfg.Subscriptions[0].OwnerName != ownerName {
			e.cfg.Subscriptions[0].OwnerName = ownerName
			changed = true
		}
		// 修正旧版错误：userId 被放到 TargetOpenID、Target 为空。只做给组织归属
		// 已经对上当前身份的条目——兜底认亲的条目绑在别的组织上，改写它的身份等于
		// 把那条路由悄悄搬到当前账号，而它的 ID 又不会跟着变。
		src := &e.cfg.Subscriptions[0].Source
		srcProfile := strings.TrimSpace(src.Profile)
		sameOrg := srcProfile == "" || srcProfile == selfProfile
		if sameOrg && (src.Target != selfInfo.UserID || src.TargetOpenID != selfInfo.OpenID) {
			src.Target = selfInfo.UserID
			src.TargetOpenID = selfInfo.OpenID
			changed = true
			slog.Info("repaired self subscription source", "profile", selfProfile, "success", true)
		}
	} else if holderIdx := e.subscriptionIDHolderIndex(candidateID); holderIdx >= 0 {
		// 最后一道闸：候选 ID 已被一条认不出是「我自己」的订阅占用（手改过 ID、
		// 历史脏数据）。宁可不建这条自订阅，也绝不写出重复 ID——那会锁死整份
		// 配置的装载。不写盘、不抛错，显性上报后由人工收敛。
		holder := e.cfg.Subscriptions[holderIdx]
		slog.Error("skip self subscription creation: derived subscription id already taken",
			"id", candidateID,
			"holder", holder.Name,
			"holder_profile", strings.TrimSpace(holder.Source.Profile),
			"self_profile", selfProfile,
		)
		return false
	} else {
		sub := dingconfig.SubscriptionConfig{
			ID:              candidateID,
			Name:            selfName,
			OwnerName:       ownerName,
			Platform:        "dingtalkdws",
			Source:          candidateSource,
			Mode:            dingconfig.ModeTranslatePrivate,
			SendPolicy:      dingconfig.SendPolicyAuto,
			ExecutionPolicy: dingconfig.ExecutionPolicyAuto,
			TriggerScope:    "all",
		}
		e.cfg.Subscriptions = append([]dingconfig.SubscriptionConfig{sub}, e.cfg.Subscriptions...)
		e.cfg.ApplyDefaults()

		proxyDir := ProxyWorkDir(e.cfg.Runtime.DataDir, sub.ID)
		_ = os.MkdirAll(filepath.Join(proxyDir, "memory"), 0o755)

		slog.Info("created self subscription", "profile", selfProfile, "success", true)
		changed = true
	}

	if changed {
		if err := dingconfig.Save(configPath, e.cfg); err != nil {
			slog.Error("save self subscription failed", "error", err)
		}
	}
	return changed
}

// selfSubscriptionIdentityMatches 判断一条 user 订阅的会话身份是否就是本人。
// 只比账号 ID，不比组织：组织归属由调用方按严格/兜底两档分别决定。兼容旧版
// userId 被误写进 TargetOpenID（或反向）的形状。
func selfSubscriptionIdentityMatches(sub dingconfig.SubscriptionConfig, selfInfo *platformapi.SelfInfo) bool {
	if selfInfo == nil || sub.Source.Type != "user" {
		return false
	}
	if selfInfo.UserID != "" && (sub.Source.Target == selfInfo.UserID || sub.Source.TargetOpenID == selfInfo.UserID) {
		return true
	}
	return selfInfo.OpenID != "" && (sub.Source.TargetOpenID == selfInfo.OpenID || sub.Source.Target == selfInfo.OpenID)
}

// selfSubscriptionPlatformMatches 限定兜底认亲只覆盖默认 DWS 命名空间：
// deriveSubscriptionID 的 ID 段按 DWS 会话身份派生，其他平台实例的 ID 与它
// 不在同一键空间，不能拿来认「我自己」。
func selfSubscriptionPlatformMatches(sub dingconfig.SubscriptionConfig) bool {
	return sub.Platform == "" || sub.Platform == "dingtalkdws"
}

// selfSubscriptionForeignOpenID 拦掉「拿着别人的 open id 被认成我自己」的错绑。
//
// open id 是账号级、跳组织唯一的；工号只是组织内编号，两个组织里可以有同一个
// 工号。所以一条 target_open_id 已经写了、但既不是本人 open id 也不是本人工号的
// 条目，无论组织有没有对上，都肯定不是「我自己」。
//
// 两个不算外来的例外：
//   - `target_open_id` 等于本人工号：旧版把 userId 误写进这个字段、Target 为空的
//     形状，正是下面「纠旧版 target」要修的，不能当成另一个人；
//   - `owner_name` 非空：用户/历史逻辑已经把它标成自订阅，按那条意图处理。
//
// selfInfo 没有 open id 时下不了结论，返回 false 保持原有行为（宁可不改，
// 也不凭不完整信息把别人的条目抢过来）。
func selfSubscriptionForeignOpenID(sub dingconfig.SubscriptionConfig, selfInfo *platformapi.SelfInfo) bool {
	if selfInfo == nil || sub.Source.Type != "user" {
		return false
	}
	openID := strings.TrimSpace(sub.Source.TargetOpenID)
	if openID == "" || selfInfo.OpenID == "" || strings.TrimSpace(sub.OwnerName) != "" {
		return false
	}
	return openID != selfInfo.OpenID && openID != selfInfo.UserID
}

// selfSubscriptionPositiveEvidence 是兜底认亲的「本人」身份证据：
//   - open id 命中：open id 是账号级、跳组织唯一的，命中即同一个人；
//   - owner_name 非空：它一直是自订阅的老标记（见 dingconfig 的 agent_role
//     校验与 ApplyDefaults 里对 Enabled 的处理）。
//
// 只有工号相同不构成证据：外部组织同 user-id 是另一个人，严格档的 profile 闸
// 就是为它设的；discovery 不可用时也不能拿它当「我自己」改名置顶。
func selfSubscriptionPositiveEvidence(sub dingconfig.SubscriptionConfig, selfInfo *platformapi.SelfInfo) bool {
	if selfInfo == nil || sub.Source.Type != "user" {
		return false
	}
	if selfInfo.OpenID != "" && (sub.Source.TargetOpenID == selfInfo.OpenID || sub.Source.Target == selfInfo.OpenID) {
		return true
	}
	return strings.TrimSpace(sub.OwnerName) != ""
}

// subscriptionIDHolderIndex 在内存配置里查找已占据 id 的订阅下标，找不到返回 -1。
// EnsureSelfSubscription 用它做追加前的最后一道重复 ID 闸。
func (e *Engine) subscriptionIDHolderIndex(id string) int {
	for i := range e.cfg.Subscriptions {
		if e.cfg.Subscriptions[i].ID == id {
			return i
		}
	}
	return -1
}

// isSelfMessage checks whether the message was sent by the current user.
func (e *Engine) isSelfMessage(msg platformapi.Message) bool {
	isSelf, _ := e.classifySelfMessage(msg)
	return isSelf
}

// Keep account identity failures distinct from missing sender evidence. Only
// the former may use DWS's authoritative mention signal to trigger a turn.
type selfIdentityUnavailableError struct{ profile string }

func (err selfIdentityUnavailableError) Error() string {
	if err.profile != "" {
		return fmt.Sprintf("self identity missing for DWS profile %q", err.profile)
	}
	return "self identity missing user/open id"
}

func (e *Engine) classifySelfMessage(msg platformapi.Message) (bool, error) {
	profile := strings.TrimSpace(msg.Profile)
	selfInfo := e.selfInfoForPlatform(msg.Platform, profile)
	if profile != "" || (msg.Platform != "" && msg.Platform != "dingtalkdws") {
		if selfInfo == nil {
			return false, selfIdentityUnavailableError{profile: profile}
		}
	}
	if selfInfo == nil {
		return false, nil
	}
	if !selfInfo.HasIdentity() {
		return false, selfIdentityUnavailableError{}
	}
	comparedID := false
	if selfInfo.ComparableUserID() != "" && msg.SenderUserID != "" {
		comparedID = true
		if msg.SenderUserID == selfInfo.ComparableUserID() {
			return true, nil
		}
	}
	if selfInfo.OpenID != "" && msg.SenderOpenID != "" {
		comparedID = true
		if msg.SenderOpenID == selfInfo.OpenID {
			return true, nil
		}
	}
	if !comparedID {
		if sender := strings.TrimSpace(msg.Sender); sender != "" {
			selfNames := []string{
				strings.TrimSpace(selfInfo.Nick),
				strings.TrimSpace(selfInfo.Name),
			}
			for _, selfName := range selfNames {
				if selfName != "" && sender == selfName {
					return false, fmt.Errorf("message sender identity missing comparable user/open id")
				}
			}
			return false, nil
		}
		return false, fmt.Errorf("message sender identity missing comparable user/open id")
	}
	return false, nil
}

func (e *Engine) selfInfoForProfile(profile string) *platformapi.SelfInfo {
	profile = strings.TrimSpace(profile)
	if profile != "" {
		if adapter := e.dwsAdapterFor("dingtalkdws"); adapter != nil {
			profile = adapter.CachedProfileTag(profile)
		}
	}
	if profile == "" {
		return e.SelfInfo()
	}
	e.profileSelfInfoMu.RLock()
	defer e.profileSelfInfoMu.RUnlock()
	return cloneSelfInfo(e.profileSelfInfo[profile])
}

func (e *Engine) markSelfMessage(msg platformapi.Message) platformapi.Message {
	msg.IsSelf = e.isSelfMessage(msg)
	return msg
}

func (e *Engine) markSelfMessages(msgs []platformapi.Message) {
	for i := range msgs {
		msgs[i] = e.markSelfMessage(msgs[i])
	}
}

func (e *Engine) markSelfInboxItem(item *InboxItem) *InboxItem {
	if item == nil {
		return nil
	}
	cp := *item
	cp.Message = e.markSelfMessage(cp.Message)
	if len(item.Messages) > 0 {
		cp.Messages = append([]platformapi.Message(nil), item.Messages...)
		e.markSelfMessages(cp.Messages)
	}
	cp.ActionPlan = attachmentSafeActionPlan(item.ActionPlan)
	if len(item.ActionPlanHistory) > 0 {
		cp.ActionPlanHistory = append([]ActionPlanRecord(nil), item.ActionPlanHistory...)
		for index := range cp.ActionPlanHistory {
			cp.ActionPlanHistory[index].Plan = attachmentSafeActionPlan(item.ActionPlanHistory[index].Plan)
		}
	}
	return &cp
}

func attachmentSafeActionPlan(plan *ActionPlan) *ActionPlan {
	if plan == nil {
		return nil
	}
	cp := *plan
	cp.Actions = append([]Action(nil), plan.Actions...)
	for index := range cp.Actions {
		action := &cp.Actions[index]
		if action.Type != ActionTypeAttachment {
			continue
		}
		action.FilePath = filepath.Base(strings.TrimSpace(action.FilePath))
		digest := strings.TrimSpace(action.SHA256)
		if len(digest) > 12 {
			digest = digest[:12] + "…"
		}
		action.SHA256 = digest
	}
	return &cp
}

// matchesTriggerKeyword checks whether the message content contains any of the
// subscription's trigger keywords. The special token "{me}" is expanded to
// "@{realName}" — DingTalk @-mention text format is @真名(昵称).
//
// Matching is case-insensitive: keywords are an operator-authored trigger list,
// and a Latin-script keyword such as `task-intake` must also fire on
// `Task-Intake` or `TASK-INTAKE`. Case-sensitive Contains silently dropped those
// rounds, and because CJK keywords are unaffected the gap never showed up in
// self-testing. Whitespace and punctuation are still significant — `task intake`
// does not match `task-intake` — so list the variants you actually need.
//
// A blank keyword is skipped rather than matched: strings.Contains(x, "") is
// true for every x, which would silently widen the subscription to every message.
func (e *Engine) matchesTriggerKeyword(sub dingconfig.SubscriptionConfig, msg platformapi.Message) bool {
	// Fold lazily. A subscription with no keywords never enters the loop, and the
	// CJK-only configuration — the overwhelmingly common case, and the reason this
	// function's case sensitivity went unnoticed for so long — gains nothing from
	// allocating a lowercased copy of every candidate message body.
	if len(sub.TriggerKeywords) == 0 {
		return false
	}
	content := strings.ToLower(msg.Content)
	for _, kw := range sub.TriggerKeywords {
		if kw == "{me}" {
			selfInfo := e.selfInfoForPlatform(msg.Platform, msg.Profile)
			if selfInfo == nil || selfInfo.Name == "" {
				continue
			}
			kw = "@" + selfInfo.Name
		}
		// An empty keyword would make strings.Contains match every message and
		// turn the whole subscription into trigger_scope: all. Treat it as unset.
		if kw = strings.ToLower(strings.TrimSpace(kw)); kw == "" {
			continue
		}
		if strings.Contains(content, kw) {
			return true
		}
	}
	return false
}

// SetBatchWindow 调整消息聚合窗（测试用）。
func (e *Engine) SetBatchWindow(d time.Duration) {
	e.batchWindow = d
}

func (e *Engine) Config() *dingconfig.Config {
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	return e.cfg.Clone()
}

func (e *Engine) ResetRuntimes() {
	_ = e.resetRuntimes()
}

func (e *Engine) resetRuntimes() error {
	// A config reset must not miss a runtime that is between delete and create
	// inside a per-key reset/rotation, nor allow a new key to appear mid-swap.
	e.runtimeLifecycleMu.Lock()

	e.mu.Lock()
	runtimes := make(map[string]*agentRuntime, len(e.runtimes))
	for key, rt := range e.runtimes {
		runtimes[key] = rt
	}
	e.mu.Unlock()
	var errs []error
	for key, rt := range runtimes {
		if _, err := e.removeRuntimeSession(key, rt, false); err != nil {
			errs = append(errs, err)
		}
	}

	for _, rt := range runtimes {
		if err := e.stopAgentRuntime(rt); err != nil {
			slog.Warn("failed to stop agent runtime after config update", "error", err)
			errs = append(errs, err)
		}
	}
	e.runtimeLifecycleMu.Unlock()
	return errors.Join(errs...)
}

// resetProxyRuntimes discards live proxy runtimes after prompt-owned identity
// context changes. Stored sessions keep their old prompt hash; the next runtime
// computes the new hash and therefore cannot resume a session with stale identity.
func (e *Engine) resetProxyRuntimes() {
	e.runtimeLifecycleMu.Lock()

	e.mu.Lock()
	var proxies []*agentRuntime
	var keys []string
	for key, rt := range e.runtimes {
		if rt != nil && rt.role == "proxy" {
			proxies = append(proxies, rt)
			keys = append(keys, key)
		}
	}
	e.mu.Unlock()

	for i, key := range keys {
		_, _ = e.removeRuntimeSession(key, proxies[i], false)
	}
	for _, rt := range proxies {
		if err := e.stopAgentRuntime(rt); err != nil {
			slog.Warn("failed to stop proxy runtime after self identity update", "error", err)
		}
	}
	e.runtimeLifecycleMu.Unlock()
}

func proxyPIDFile(dataDir, subID string, ccID ...string) string {
	if len(ccID) > 0 && ccID[0] != "" {
		// CC 的会话和对话自己的会话同时存在，各记各的进程，互不清理。
		sum := sha256.Sum256([]byte(ccID[0]))
		return filepath.Join(ProxyWorkDir(dataDir, subID), ".proxy-cc-"+hex.EncodeToString(sum[:8])+".pid")
	}
	return filepath.Join(ProxyWorkDir(dataDir, subID), ".proxy.pid")
}

type proxyProcessRecord struct {
	PID      int    `json:"pid"`
	Identity string `json:"identity"`
}

func readProxyProcessRecord(data []byte) proxyProcessRecord {
	var record proxyProcessRecord
	if json.Unmarshal(data, &record) == nil {
		return record
	}
	record.PID, _ = strconv.Atoi(strings.TrimSpace(string(data)))
	return record
}

func (e *Engine) proxyIdentity(pid int) (string, error) {
	if e.proxyProcessIdentityForTest != nil {
		return e.proxyProcessIdentityForTest(pid)
	}
	return agentruntime.ProcessIdentity(pid)
}

func (e *Engine) cleanupOwnedProxyProcess(subID string, ccID ...string) {
	pidFile := proxyPIDFile(e.runtimeConfigSnapshot().DataDir, subID, ccID...)
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	record := readProxyProcessRecord(data)
	if record.PID <= 0 || (e.proxyProcessAlive != nil && !e.proxyProcessAlive(record.PID)) {
		_ = os.Remove(pidFile)
		return
	}
	// An integer PID, even one younger than this server, cannot prove ownership.
	identity, err := e.proxyIdentity(record.PID)
	if record.Identity == "" || err != nil || identity != record.Identity {
		slog.Warn("stale proxy pidfile: process ownership unproven, not killing", "subscription", subID, "pid", record.PID)
		return
	}
	if e.proxyProcessKiller == nil {
		return
	}
	if err := e.proxyProcessKiller(record.PID); err != nil {
		slog.Warn("failed to stop previous proxy process", "subscription", subID, "pid", record.PID, "error", err)
		return
	}
	_ = os.Remove(pidFile)
}

func (e *Engine) rememberProxyProcess(subID string, sess agentruntime.AgentSession, ccID ...string) {
	pider, ok := sess.(processIDer)
	if !ok || pider.PID() <= 0 {
		return
	}
	pid := pider.PID()
	identity, err := e.proxyIdentity(pid)
	if err != nil || identity == "" {
		slog.Warn("cannot record proxy process identity", "subscription", subID, "pid", pid)
		return
	}
	pidFile := proxyPIDFile(e.runtimeConfigSnapshot().DataDir, subID, ccID...)
	_ = os.MkdirAll(filepath.Dir(pidFile), 0o755)
	data, _ := json.Marshal(proxyProcessRecord{PID: pid, Identity: identity})
	// Rename prevents a restart from observing a partially written identity.
	temp, err := os.CreateTemp(filepath.Dir(pidFile), ".proxy-pid-*")
	if err == nil {
		name := temp.Name()
		defer os.Remove(name)
		_, err = temp.Write(data)
		if err == nil {
			err = temp.Sync()
		}
		closeErr := temp.Close()
		if err == nil {
			err = closeErr
		}
		if err == nil {
			err = os.Rename(name, pidFile)
		}
	}
	if err != nil {
		slog.Warn("failed to write proxy pidfile", "subscription", subID, "pid", pid, "error", err)
	}
}

func (e *Engine) forgetProxyProcess(subID string, sess agentruntime.AgentSession, ccID ...string) {
	pider, ok := sess.(processIDer)
	if !ok {
		return
	}
	pid := pider.PID()
	if pid <= 0 {
		return
	}
	pidFile := proxyPIDFile(e.runtimeConfigSnapshot().DataDir, subID, ccID...)
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	stored := readProxyProcessRecord(data)
	if stored.PID == pid {
		_ = os.Remove(pidFile)
	}
}

func (e *Engine) closeRuntimeSession(subID, role string, rt *agentRuntime) error {
	if rt == nil || rt.session == nil {
		return nil
	}
	sess := rt.session
	teardown := rt.sessionTeardown
	if teardown == nil || teardown.session != sess {
		teardown = newRuntimeSessionTeardown(sess)
		rt.sessionTeardown = teardown
	}
	err := teardown.closeWithCleanupEvidence(&e.cleanupUnsafeTeardown)
	rt.cleanupBlocked.Store(err != nil)
	if err != nil {
		return err
	}
	if role == "proxy" {
		e.forgetProxyProcess(subID, sess, rt.ccID)
	}
	rt.session = nil
	rt.sessionTeardown = nil
	return err
}

// scheduleBlockedRuntimeRecovery 对 cleanup 失败的 runtime 做一次有界自愈。
// 只在 cooldown 外触发；恢复 goroutine 不持有调用方的 rt.mu，避免死锁。
func (e *Engine) scheduleBlockedRuntimeRecovery(sub dingconfig.SubscriptionConfig, role string, rt *agentRuntime) {
	if rt == nil {
		return
	}
	const cooldownSec = 15
	now := time.Now().Unix()
	last := rt.cleanupRecoveryAt.Load()
	if now-last < cooldownSec {
		return
	}
	if !rt.cleanupRecoveryAt.CompareAndSwap(last, now) {
		return
	}
	key := e.runtimeKey(sub, role)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := e.runtimeLifecycleMu.RLockContext(ctx); err != nil {
			return
		}
		defer e.runtimeLifecycleMu.RUnlock()
		lifecycle := e.runtimeLifecycleLock(key)
		if err := lifecycle.LockContext(ctx); err != nil {
			return
		}
		defer lifecycle.Unlock()
		if role == "proxy" {
			e.cleanupOwnedProxyProcess(sub.ID, rt.ccID)
		}
		if err := e.stopAgentRuntime(rt); err != nil {
			slog.Warn("blocked runtime recovery: stop failed", "subscription", sub.ID, "role", role, "error", err)
		}
		if _, err := e.removeRuntimeSessionContext(ctx, key, rt, true); err != nil {
			slog.Warn("blocked runtime recovery: clear session failed", "subscription", sub.ID, "role", role, "error", err)
		}
		slog.Info("blocked runtime recovered; next message will start fresh", "subscription", sub.ID, "role", role)
	}()
}

func (e *Engine) Store() *Store {
	return e.store
}

// ResetProxySession clears the stored proxy session and synchronously stops the
// old agent process. The next real message lazily creates the fresh session, so
// reset itself never sends historical context through a tool-capable model turn.
func (e *Engine) ResetProxySession(ctx context.Context, subID string) (string, error) {
	if _, ok := e.subscription(subID); !ok {
		return "", fmt.Errorf("subscription %q not found", subID)
	}
	sKey := e.proxyRuntimeKey(subID, "")
	if err := e.runtimeLifecycleMu.RLockContext(ctx); err != nil {
		return "", err
	}
	defer e.runtimeLifecycleMu.RUnlock()
	lifecycle := e.runtimeLifecycleLock(sKey)
	if err := lifecycle.LockContext(ctx); err != nil {
		return "", err
	}
	defer lifecycle.Unlock()

	e.mu.Lock()
	oldRt := e.runtimes[sKey]
	e.mu.Unlock()
	sessionID := e.store.Session(sKey)
	agentType := e.store.SessionAgent(sKey)
	// Capture the provider session through its owner, without taking Engine.mu
	// across provider access. Active turns publish a stable turnSession pointer.
	if oldRt != nil {
		agentType = oldRt.agentType
		var session agentruntime.AgentSession
		if oldRt.mu.TryLock() {
			session = oldRt.session
			if session != nil {
				if current := strings.TrimSpace(session.CurrentSessionID()); current != "" {
					sessionID = current
				}
			}
			oldRt.mu.Unlock()
		} else {
			oldRt.turnMu.Lock()
			session = oldRt.turnSession
			oldRt.turnMu.Unlock()
			if session != nil {
				if current := strings.TrimSpace(session.CurrentSessionID()); current != "" {
					sessionID = current
				}
			}
		}
	}

	if sessionID != "" && !strings.HasPrefix(sKey, "cc:") {
		if err := e.writeProxySessionSwitchHandoff(subID, sessionID, agentType, "manual reset", "interrupted_by_manual_reset"); err != nil {
			return "", fmt.Errorf("write proxy session handoff: %w", err)
		}
	}
	if _, err := e.removeRuntimeSessionContext(ctx, sKey, oldRt, true); err != nil {
		return "", fmt.Errorf("clear proxy session: %w", err)
	}

	if err := e.stopAgentRuntime(oldRt); err != nil {
		return "", fmt.Errorf("stop old proxy runtime: %w", err)
	}
	return "", nil
}

func (e *Engine) stopAgentRuntime(rt *agentRuntime) error {
	if rt == nil {
		return nil
	}
	if claimed, ok, _ := claimRuntimeInterrupt(rt, "", 0, false); ok {
		dispatchClaimedInterrupt(claimed, "runtime teardown")
	}

	var errs []error
	rt.mu.Lock()
	if err := e.closeRuntimeSession(rt.subID, rt.role, rt); err != nil {
		errs = append(errs, fmt.Errorf("close session: %w", err))
	}
	rt.mu.Unlock()
	if rt.agent != nil {
		if err := rt.agent.Stop(); err != nil {
			e.cleanupUnsafeTeardown.Store(true)
			errs = append(errs, fmt.Errorf("stop agent: %w", err))
		}
	}
	return errors.Join(errs...)
}

// PollOnce performs one hybrid profile-scoped ingest cycle. Unread conversation
// discovery is the realtime path; only changed subscribed conversations are
// fetched directly. Mention search and list-all are lower-frequency recovery
// paths for already-read mentions and messages that disappeared from unread.
func (e *Engine) pollOnce(ctx context.Context, bootstraps *[]subscriptionCommandBootstrap) (countResult int, resultErr error) {
	// pollCycleMu serializes cycles; pollMu is only taken briefly for the
	// opening snapshot and for narrow increment commits, so config writers
	// never wait behind DWS work.
	if err := e.pollCycleMu.LockContext(ctx); err != nil {
		return 0, err
	}
	started := time.Now()
	progress := e.PollProgress()
	progress.StartedAt = started
	progress.Phase = "snapshot"
	progress.PhaseStartedAt = started
	progress.PhaseDurationMS = map[string]int64{}
	e.pollProgress.Store(&progress)
	defer func() {
		if resultErr == nil {
			resultErr = ctx.Err()
		}
		e.setPollPhase("idle")
		p := e.PollProgress()
		p.FinishedAt = time.Now()
		p.DurationMS = time.Since(started).Milliseconds()
		p.Failed = resultErr != nil
		p.Phase = "idle"
		p.PhaseStartedAt = p.FinishedAt
		e.pollProgress.Store(&p)
	}()
	cycle := e.beginPollCycle()
	// 每个对话都要有接管 CC：别的入口新建的对话（Fork、群命令、整份配置保存）在这里补上，
	// 赶在这一轮把它们的消息送进去之前。
	e.ensureConversationCCs(cycle.cfg.Subscriptions, ccSeedSubscription, false)
	commandBootstraps := make([]subscriptionCommandBootstrap, 0)
	defer func() {
		e.lastPollUnix.Store(time.Now().Unix())
		e.pollCycleMu.Unlock()
		*bootstraps = commandBootstraps
	}()
	talkCount, talkErr := e.pollTalks(ctx)
	if talkErr != nil {
		return talkCount, talkErr
	}
	now := time.Now()
	if e.pollNow != nil {
		now = e.pollNow()
	}
	e.setPollPhase("cache")
	if err := e.learnConversationIDsFromCache(ctx, cycle); err != nil {
		return 0, err
	}
	e.setPollPhase("collect")
	platforms := e.profilePollingPlatforms(cycle)
	events := e.messageEvents.Load()
	if len(platforms) == 0 {
		events.syncTargets(nil)
		return talkCount, nil
	}
	count := talkCount
	mediaBudget := maxMediaDownloadsPerCycle
	dlOpts := downloadOpts{budget: &mediaBudget, perFile: mediaDownloadPerFileTimeout, dataDir: cycle.cfg.Runtime.DataDir}
	var failures []error
	genericCount, genericSuccess, genericErr := e.pollPlatformSubscriptions(ctx, cycle, now, dlOpts)
	count += genericCount
	if genericErr != nil {
		failures = append(failures, genericErr)
	}
	successfulCollectors := genericSuccess
	type profileTarget struct {
		platform string
		profile  string
		adapter  *dingtalkdws.Adapter
		unread   []platformapi.ActiveConversation
	}
	var targets []profileTarget
	var eventTargets []messageEventTarget
	for _, platform := range platforms {
		adapter := e.dwsAdapterFor(platform)
		if adapter == nil {
			// Generic transports were already collected above, including failures.
			continue
		}
		e.setPollPhase("profiles")
		profiles, discoveryErr := e.pollProfilesForPlatform(ctx, cycle, platform, adapter)
		if discoveryErr != nil {
			failures = append(failures, fmt.Errorf("platform %q profiles: %w", platform, discoveryErr))
		}
		for _, profile := range profiles {
			shouldPoll, matchErr := e.shouldPollProfile(ctx, cycle, platform, profile, adapter)
			if matchErr != nil {
				failures = append(failures, fmt.Errorf("platform %q profile %q subscription routing: %w", platform, profile, matchErr))
			}
			if !shouldPoll {
				continue
			}
			eventTargets = append(eventTargets, messageEventTarget{platform: platform, profile: profile, adapter: adapter})
			if !e.profileRateLimitReady(platform, profile, now) {
				continue
			}
			e.setPollPhase("identity")
			e.ensureProfileIdentity(ctx, platform, profile, adapter, now)
			if !e.profileRateLimitReady(platform, profile, now) {
				continue
			}
			target := profileTarget{platform: platform, profile: profile, adapter: adapter}
			collectorKey := profileCollectorKey(platform, profile, profileCollectorUnread)
			if e.profileCollectorReady(collectorKey, now) && e.messageEventUnreadDue(events, messageEventTarget{platform: platform, profile: profile, adapter: adapter}, now) {
				e.setPollPhase("unread")
				unread, unreadErr := adapter.UnreadConversationsProfile(ctx, profile, 50, false)
				if unreadErr != nil {
					backoff := e.recordProfilePollFailure(collectorKey, now, unreadErr)
					if isDWSRateLimitError(unreadErr) {
						e.recordProfileRateLimit(platform, profile, now)
					}
					failures = append(failures, fmt.Errorf("platform %q profile %q unread conversations: %w", platform, profile, unreadErr))
					logPollFailure("profile unread discovery failed", collectorKey, backoff, unreadErr, "platform", platform, "profile", profile)
				} else {
					e.profileCollectorSucceeded(collectorKey, now)
					target.unread = unread
					successfulCollectors++
				}
			}
			targets = append(targets, target)
		}
	}
	events.syncTargets(eventTargets)

	var defaultUnread []platformapi.ActiveConversation
	for _, target := range targets {
		if target.platform == "dingtalkdws" {
			defaultUnread = append(defaultUnread, target.unread...)
		}
	}
	if adapter := e.dwsAdapterFor("dingtalkdws"); adapter != nil {
		candidates, err := e.defaultSubscriptionConversationsFromUnread(ctx, cycle, adapter, defaultUnread, true)
		if err != nil {
			slog.Warn("default subscription discovery from unread conversations failed", "error", err)
		} else if n, applyErr := e.applyDefaultSubscriptionConversationsWithIngest(ctx, cycle, candidates, false, false); applyErr != nil {
			return count, applyErr
		} else if n > 0 {
			slog.Info("default subscribed conversations from unread discovery", "count", n)
		}
	}

	for _, target := range targets {
		if !e.profileRateLimitReady(target.platform, target.profile, now) {
			continue
		}
		e.setPollPhase("ingest")
		eventTarget := messageEventTarget{platform: target.platform, profile: target.profile, adapter: target.adapter}
		_, _, eventResync := events.snapshot(eventTarget)
		eventCount, eventErr := e.ingestMessageEventHints(ctx, cycle, events, eventTarget, now, dlOpts)
		count += eventCount
		if eventErr != nil {
			if !isConversationScanRetryable(eventErr) {
				return count, eventErr
			}
			failures = append(failures, eventErr)
		}
		n, err := e.ingestUnreadConversations(ctx, cycle, target.platform, target.adapter, target.unread, now, dlOpts)
		count += n
		if err != nil {
			return count, err
		}
		if !e.profileRateLimitReady(target.platform, target.profile, now) {
			continue
		}

		// Self chat often remains read and never appears in unread discovery.
		// Do not place its safety-net scan behind potentially large list-all
		// catchup work. The ordinary scan shares its interval/backoff key, so a
		// self scan cannot consume that slot again in the same cycle.
		e.setPollPhase("self-scan")
		selfCount, selfCaughtUp, selfScanErr := e.scanSelfConversationForProfile(ctx, cycle, target.platform, target.profile, target.adapter, now, dlOpts)
		count += selfCount
		if selfScanErr != nil {
			if !isConversationScanRetryable(selfScanErr) {
				return count, selfScanErr
			}
			failures = append(failures, fmt.Errorf("platform %q profile %q self conversation scan: %w", target.platform, target.profile, selfScanErr))
		} else if selfCaughtUp {
			successfulCollectors++
		}
		if !e.profileRateLimitReady(target.platform, target.profile, now) {
			continue
		}

		collectMentions, mentionConfigErr := e.shouldCollectMentionsForProfile(ctx, cycle, target.platform, target.profile, target.adapter)
		if mentionConfigErr != nil {
			failures = append(failures, fmt.Errorf("platform %q profile %q mention routing: %w", target.platform, target.profile, mentionConfigErr))
		}
		if collectMentions {
			mentionKey := profileCollectorKey(target.platform, target.profile, profileCollectorMentions)
			lastMention, mentionInitialized := e.profileCollectorLastRun[mentionKey]
			if !mentionInitialized {
				cursor := e.store.ProfileIngestCursor(profileIngestKey(target.platform, target.profile))
				if cursor > 0 {
					lastMention = time.UnixMilli(cursor)
				} else {
					lastMention = now.Add(-initialPollLookback(cycle.cfg.Runtime.ListenInterval))
				}
				e.profileCollectorLastRun[mentionKey] = lastMention
				// The immediate catch-up below covers ordinary messages. Delay the
				// specialized mention search briefly so startup does not fire two
				// time-range searches back-to-back, while retaining the old cursor as
				// its start boundary for card/structured mentions.
				e.profilePollBackoffs[mentionKey] = profilePollBackoff{NextAttemptAt: now.Add(profileStartupSearchStagger)}
			} else if now.Sub(lastMention) >= profileMentionScanInterval && e.profileCollectorReady(mentionKey, now) {
				start := lastMention.Add(-pollCursorOverlap(cycle.cfg.Runtime.ListenInterval))
				e.setPollPhase("mentions")
				conversations, mentionErr := target.adapter.ListMentionsProfile(ctx, target.profile, start, now, 50)
				if mentionErr != nil {
					backoff := e.recordProfilePollFailure(mentionKey, now, mentionErr)
					if isDWSRateLimitError(mentionErr) {
						e.recordProfileRateLimit(target.platform, target.profile, now)
					}
					failures = append(failures, fmt.Errorf("platform %q profile %q mention discovery: %w", target.platform, target.profile, mentionErr))
					logPollFailure("profile mention discovery failed", mentionKey, backoff, mentionErr, "platform", target.platform, "profile", target.profile)
				} else {
					candidates := e.defaultConversationsFromMentions(cycle, conversations)
					if n, applyErr := e.applyDefaultSubscriptionConversationsWithIngest(ctx, cycle, candidates, false, true); applyErr != nil {
						return count, applyErr
					} else if n > 0 {
						slog.Info("default subscribed conversations from mention discovery", "profile", target.profile, "count", n)
					}
					n, ingestErr := e.ingestVerifiedMentionCollectorConversations(ctx, cycle, target.platform, target.profile, target.adapter, conversations, now, dlOpts)
					count += n
					if ingestErr != nil {
						if !isConversationScanRetryable(ingestErr) {
							return count, ingestErr
						}
						backoff := e.recordProfilePollFailure(mentionKey, now, ingestErr)
						failures = append(failures, fmt.Errorf("platform %q profile %q mention reconcile: %w", target.platform, target.profile, ingestErr))
						logPollFailure("profile mention reconcile incomplete", mentionKey, backoff, ingestErr, "platform", target.platform, "profile", target.profile)
					} else {
						e.profileCollectorSucceeded(mentionKey, now)
						successfulCollectors++
					}
				}
			}
		}
		if !e.profileRateLimitReady(target.platform, target.profile, now) {
			continue
		}

		catchupKey := profileCollectorKey(target.platform, target.profile, profileCollectorCatchup)
		lastCatchup := e.profileCollectorLastRun[catchupKey]
		if (lastCatchup.IsZero() || now.Sub(lastCatchup) >= profileReconcileInterval) && e.profileCollectorReady(catchupKey, now) {
			cursorKey := profileIngestKey(target.platform, target.profile)
			start := profilePollStartTime(now, cycle.cfg.Runtime.ListenInterval, e.store.ProfileIngestCursor(cursorKey))
			e.setPollPhase("catchup")
			conversations, catchupEnd, listErr := listAllProfileCatchupChunk(ctx, target.adapter, target.profile, start, now, 50)
			if listErr != nil {
				backoff := e.recordProfilePollFailure(catchupKey, now, listErr)
				if isDWSRateLimitError(listErr) {
					e.recordProfileRateLimit(target.platform, target.profile, now)
				}
				failures = append(failures, fmt.Errorf("platform %q profile %q catch-up: %w", target.platform, target.profile, listErr))
				logPollFailure("profile catch-up failed", catchupKey, backoff, listErr, "platform", target.platform, "profile", target.profile)
				if e.profileRateLimitReady(target.platform, target.profile, now) {
					e.clearProfileRateLimit(target.platform, target.profile)
				}
				continue
			}
			if target.platform == "dingtalkdws" {
				created, commandErr := e.processGroupSubscriptionCommands(ctx, cycle, target.platform, target.profile, conversations)
				if len(created) > 0 {
					commandBootstraps = append(commandBootstraps, created...)
					slog.Info("subscribed groups from owner commands", "profile", target.profile, "count", len(created))
				}
				if commandErr != nil {
					return count, commandErr
				}
				candidates := e.defaultConversationsFromListAll(cycle, conversations)
				if n, applyErr := e.applyDefaultSubscriptionConversationsWithIngest(ctx, cycle, candidates, false, false); applyErr != nil {
					return count, applyErr
				} else if n > 0 {
					slog.Info("default subscribed conversations from catch-up", "profile", target.profile, "count", n)
				}
			}
			n, ingestErr := e.ingestProfileCollectorConversations(ctx, cycle, target.platform, target.profile, target.adapter, conversations, now, dlOpts)
			count += n
			if ingestErr != nil {
				if !isConversationScanRetryable(ingestErr) {
					return count, ingestErr
				}
				backoff := e.recordProfilePollFailure(catchupKey, now, ingestErr)
				failures = append(failures, fmt.Errorf("platform %q profile %q catch-up reconcile: %w", target.platform, target.profile, ingestErr))
				logPollFailure("profile catch-up reconcile incomplete", catchupKey, backoff, ingestErr, "platform", target.platform, "profile", target.profile)
				continue
			}
			if err := e.store.SetProfileIngestCursor(cursorKey, catchupEnd.UnixMilli()); err != nil {
				return count, err
			}
			e.profileCollectorSucceeded(catchupKey, now)
			if events != nil && !catchupEnd.Before(now) {
				events.acknowledge(eventTarget, pendingMessageEvent{}, eventResync)
			}
			successfulCollectors++
			if catchupEnd.Before(now) {
				// A bounded historical chunk completed durably. Keep the collector
				// immediately eligible so backlog drains one safe time slice per
				// poll cycle instead of waiting a minute between slices.
				e.profileCollectorLastRun[catchupKey] = time.Time{}
			}
		}
		if e.profileRateLimitReady(target.platform, target.profile, now) {
			e.setPollPhase("scan")
			n, caughtUp, scanErr := e.scanOneConversationForProfile(ctx, cycle, target.platform, target.profile, target.adapter, now, dlOpts)
			count += n
			if scanErr != nil {
				if !isConversationScanRetryable(scanErr) {
					return count, scanErr
				}
				failures = append(failures, fmt.Errorf("platform %q profile %q periodic conversation scan: %w", target.platform, target.profile, scanErr))
			} else if caughtUp {
				successfulCollectors++
			}
		}
		if e.profileRateLimitReady(target.platform, target.profile, now) {
			e.clearProfileRateLimit(target.platform, target.profile)
		}
	}
	if successfulCollectors > 0 {
		p := e.PollProgress()
		p.SucceededAt = time.Now()
		e.pollProgress.Store(&p)
		e.setPollPhase("reconcile")
		// Only reconcile after a cycle that actually observed history; a fully
		// failed cycle had no chance to see the outbound echo.
		e.reconcileUnconfirmedDeliveries(ctx, now, cycle.cfg.Subscriptions)
	}
	if successfulCollectors == 0 && len(failures) > 0 {
		return count, errors.Join(failures...)
	}
	return count, nil
}

func listAllProfileCatchupChunk(ctx context.Context, adapter *dingtalkdws.Adapter, profile string, start, end time.Time, limit int) ([]platformapi.ConversationMessages, time.Time, error) {
	chunkEnd := end
	if maxEnd := start.Add(profileCatchupMaxWindow); maxEnd.Before(chunkEnd) {
		chunkEnd = maxEnd
	}
	for {
		conversations, err := adapter.ListAllProfile(ctx, profile, start, chunkEnd, limit)
		if !errors.Is(err, dingtalkdws.ErrPaginationLimit) {
			return conversations, chunkEnd, err
		}
		window := chunkEnd.Sub(start)
		if window <= profileCatchupMinWindow {
			return nil, chunkEnd, err
		}
		nextEnd := start.Add(window / 2)
		if !nextEnd.After(start) || !nextEnd.Before(chunkEnd) {
			return nil, chunkEnd, err
		}
		chunkEnd = nextEnd
	}
}

func profileIngestKey(platform, profile string) string {
	return strings.TrimSpace(platform) + "|" + strings.TrimSpace(profile)
}

func profileCollectorKey(platform, profile, collector string) string {
	return profileIngestKey(platform, profile) + "|" + strings.TrimSpace(collector)
}

func profilePollStartTime(now time.Time, interval time.Duration, cursor int64) time.Time {
	if cursor <= 0 {
		return now.Add(-initialPollLookback(interval))
	}
	return time.UnixMilli(cursor).Add(-pollCursorOverlap(interval))
}

func profilePollBackoffDelay(failures int) time.Duration {
	if failures <= 1 {
		return profilePollBackoffBase
	}
	delay := profilePollBackoffBase
	for i := 1; i < failures && delay < profilePollBackoffMax; i++ {
		delay *= 2
	}
	if delay > profilePollBackoffMax {
		return profilePollBackoffMax
	}
	return delay
}

// scanFailureBackoffDelay 是 SVIP-4 的陡化退避表：2s 起、每次 ×4、封顶 10m。
func scanFailureBackoffDelay(failures int) time.Duration {
	if failures <= 1 {
		return scanFailureBackoffBase
	}
	delay := scanFailureBackoffBase
	for i := 1; i < failures && delay < scanFailureBackoffMax; i++ {
		delay *= 4
	}
	if delay > scanFailureBackoffMax {
		return scanFailureBackoffMax
	}
	return delay
}

// scanClassFailure 判定失败是否属于"跨组织/扫描抓取"类——由对端权限或
// 会话可抓取性决定、按分钟重试不会自愈的那一类。仅对真实错误升级退避；
// incomplete/boundary-absent 这类进度信号保持普通短退避，以免消息可见性
// 抖动时投递被拖慢。
func scanClassFailure(key string, err error) bool {
	if err == nil {
		return false
	}
	if isDWSCrossOrgPermissionError(err) {
		return true
	}
	if errors.Is(err, errConversationScanFetch) {
		return true
	}
	return strings.Contains(key, "conversation:") && !isConversationScanRetryable(err)
}

// profilePollFailureDelay 按失败类别选择退避表。
func profilePollFailureDelay(key string, err error, failures int) time.Duration {
	if scanClassFailure(key, err) {
		return scanFailureBackoffDelay(failures)
	}
	return profilePollBackoffDelay(failures)
}

// logPollFailure 收敛连续失败告警（SVIP-4）：首次失败、退避时长升级、以及
// 之后每第 10 次失败记 WARN；稳态重试只记 Debug，防止持续失败的扫描把日志
// 打成每分钟一条的告警风暴。
func logPollFailure(msg string, key string, backoff profilePollBackoff, err error, attrs ...any) {
	args := append([]any{"retry_at", backoff.NextAttemptAt, "failures", backoff.Failures}, attrs...)
	if err != nil {
		args = append(args, "error", err)
	}
	level := slog.LevelDebug
	if backoff.Failures == 1 || backoff.Failures%10 == 0 ||
		profilePollFailureDelay(key, err, backoff.Failures) > profilePollFailureDelay(key, err, backoff.Failures-1) {
		level = slog.LevelWarn
	}
	slog.Default().Log(context.Background(), level, msg, args...)
}

// profileRateLimitBackoffDelay tolerates a burst of transient DWS rate limits
// before slowing the profile down: the first profileRateLimitFastRetryLimit
// consecutive hits only pause for profileRateLimitFastRetryDelay so a single
// flaky RATE_LIMIT_ERROR cannot stall realtime delivery. Only once the profile
// keeps failing past that tolerance does the cooldown escalate, and even then
// it is capped at profileRateLimitBackoffMax (far below a full poll outage).
// Any successful collector run on the profile clears the failure count (see
// clearProfileRateLimit), so the escalated cooldown only applies to genuinely
// sustained throttling, not to isolated blips separated by successful polls.
func profileRateLimitBackoffDelay(failures int) time.Duration {
	if failures <= 0 {
		failures = 1
	}
	if failures <= profileRateLimitFastRetryLimit {
		return profileRateLimitFastRetryDelay
	}
	escalations := failures - profileRateLimitFastRetryLimit
	delay := profileRateLimitBackoffBase
	for i := 1; i < escalations && delay < profileRateLimitBackoffMax; i++ {
		delay *= 2
	}
	if delay > profileRateLimitBackoffMax {
		return profileRateLimitBackoffMax
	}
	return delay
}

func isDWSRateLimitError(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToUpper(err.Error())
	return strings.Contains(text, "RATE_LIMIT_ERROR") ||
		strings.Contains(text, "TOO MANY REQUESTS")
}

func isDWSCrossOrgPermissionError(err error) bool {
	if err == nil {
		return false
	}
	text := strings.NewReplacer("_", "", "-", "", " ", "").Replace(strings.ToUpper(err.Error()))
	return strings.Contains(text, "CROSSORGPERMISSIONDENIED")
}

// subscriptionConversationCollectorKey is the single backoff/last-run key of one
// subscription's authoritative conversation scan. The unread path, the periodic
// safety net and the cross-org quarantine all share it so a paused subscription
// stays paused across every entry point.
func subscriptionConversationCollectorKey(platform, profile, subscriptionID string) string {
	return profileCollectorKey(platform, profile, "conversation:"+subscriptionID)
}

// crossOrgIngestQuarantined reports whether a subscription is currently parked
// by an unresolved cross-organization authorization failure. The window lives in
// the persisted issue, so a console grant lifts it for the catch-up sweep, the
// unread path and the periodic safety net at once. Quarantine only suppresses
// further DWS reads; it never advances any cursor, so nothing is marked as
// processed while it holds.
func (e *Engine) crossOrgIngestQuarantined(subscriptionID string, now time.Time) bool {
	issue, ok := e.store.SubscriptionIngestIssue(subscriptionID)
	return ok && issue.Kind == SubscriptionIngestIssueCrossOrgUnauthorized && issue.Quarantined(now)
}

// legacyGroupAwaitingProfileRebind reports the one subscription shape whose
// cross-organization denial reconcileConversationScan answers with
// rebindLegacyGroupProfileAfterPermissionError rather than a grant: a dingtalkdws
// group with no profile tag. Both the reconcile rebind guard and the quarantine
// classifier consult this so the two cannot drift apart.
func legacyGroupAwaitingProfileRebind(sub dingconfig.SubscriptionConfig) bool {
	return sub.Platform == "dingtalkdws" && sub.Source.Type == "group" && strings.TrimSpace(sub.Source.Profile) == ""
}

// noteCrossOrgIngestQuarantine classifies one subscription-scoped ingest failure.
// A cross-organization authorization denial is durable and user-actionable, so it
// is recorded against that subscription alone; the caller may then continue the
// shared sweep. Any other error is left to the caller's existing failure
// handling.
//
// Invariant: quarantining never advances the subscription's
// conversation_scan_cursor nor the profile-shared profile_ingest_cursor for this
// conversation. The unscanned window stays unproven, so a later grant replays it
// through the ordinary conversation scan instead of silently skipping messages.
func (e *Engine) noteCrossOrgIngestQuarantine(platform, profile string, sub dingconfig.SubscriptionConfig, err error, now time.Time) bool {
	subscriptionID := strings.TrimSpace(sub.ID)
	if !isDWSCrossOrgPermissionError(err) || subscriptionID == "" {
		return false
	}
	// A legacy group with no profile tag might be routed to the wrong account;
	// reconcileConversationScan would try rebindLegacyGroupProfileAfterPermissionError.
	// We still return true so the caller skips this subscription (preventing the
	// batch abort that was the original 27-hour bug), but we do NOT write a
	// quarantine row or set ExternalOrg: rebind, not a grant, is the fix.
	if legacyGroupAwaitingProfileRebind(sub) {
		// If a row was written earlier (while this subscription still had a profile
		// tag) and the tag was later cleared, that stale "authorization problem" row
		// must be cleared here: otherwise it stays active forever and the console
		// keeps offering a grant button this branch just decided cannot help.
		e.resolveCrossOrgIngestQuarantine(subscriptionID, now)
		// Rate-limit the rebind probing. Without this, a permanently unrepairable
		// external-org group re-runs ActiveProfileTags + one Poll per account every
		// catch-up cycle. The unread and periodic paths already gate on this shared
		// key before attempting; the batch path gates on it for legacy groups too.
		backoff := e.recordProfilePollFailure(subscriptionConversationCollectorKey(platform, profile, subscriptionID), now, err)
		slog.Warn("legacy group cross-org denial skipped (pending rebind, backing off)",
			"subscription", subscriptionID,
			"platform", platform,
			"retry_at", backoff.NextAttemptAt,
		)
		return true
	}
	issue := SubscriptionIngestIssue{
		Kind:          SubscriptionIngestIssueCrossOrgUnauthorized,
		Profile:       strings.TrimSpace(profile),
		Message:       crossOrgIngestIssueMessage,
		ExternalOrg:   true,
		LastSeenAt:    now,
		NextAttemptAt: now.Add(crossOrgIngestQuarantineDelay),
	}
	if storeErr := e.store.NoteSubscriptionIngestIssue(subscriptionID, issue); storeErr != nil {
		slog.Warn("persist cross-org ingest issue failed", "subscription", subscriptionID, "error", storeErr)
	}
	// The DWS payload names the denied operation and a trace id; keep it out of
	// the log line and only report the classified condition.
	slog.Warn("subscription quarantined: DWS cross-organization authorization missing",
		"subscription", subscriptionID,
		"platform", platform,
		"profile", profile,
		"retry_at", issue.NextAttemptAt,
	)
	return true
}

// resolveCrossOrgIngestQuarantine clears the recorded issue once a subscription
// ingests successfully again. The stored row is kept so the console can still
// mark the conversation as external.
func (e *Engine) resolveCrossOrgIngestQuarantine(subscriptionID string, now time.Time) {
	issue, ok := e.store.SubscriptionIngestIssue(subscriptionID)
	if !ok || !issue.Active() {
		return
	}
	if err := e.store.ResolveSubscriptionIngestIssue(subscriptionID, now); err != nil {
		slog.Warn("resolve cross-org ingest issue failed", "subscription", subscriptionID, "error", err)
		return
	}
	slog.Info("subscription ingest recovered", "subscription", subscriptionID, "issue", issue.Kind)
}

// CrossOrgProfileTarget identifies the one DWS account a cross-organization grant
// covers. Subscriptions spell that account in three ways — the exact profile
// selector, the corp id, or an empty tag meaning "the primary account" — so the
// resolved account carries all of them instead of a single string. Without this
// an empty tag is indistinguishable from "every account".
type CrossOrgProfileTarget struct {
	Selector string
	CorpID   string
	Primary  bool
}

// Matches reports whether a subscription's configured profile tag denotes this
// account.
func (t CrossOrgProfileTarget) Matches(profileTag string) bool {
	tag := strings.TrimSpace(profileTag)
	if tag == "" {
		return t.Primary
	}
	return tag == strings.TrimSpace(t.Selector) || tag == strings.TrimSpace(t.CorpID)
}

// ClearCrossOrgIngestQuarantine lifts the quarantine of every subscription that
// is waiting for a cross-organization grant on one account. The DWS grant is
// account-scoped, so one successful authorization unblocks all of that account's
// conversations — and only that account's: other profiles would fail again on
// their next probe and their reported resolution would be a lie.
//
// It is safe to call from an HTTP goroutine: only the mutex-protected store is
// touched, and the poll loop reads the same rows to decide eligibility.
func (e *Engine) ClearCrossOrgIngestQuarantine(target CrossOrgProfileTarget, now time.Time) []string {
	cleared := make([]string, 0)
	for subID, issue := range e.store.SubscriptionIngestIssues() {
		if issue.Kind != SubscriptionIngestIssueCrossOrgUnauthorized || !issue.Active() {
			continue
		}
		if !target.Matches(issue.Profile) {
			continue
		}
		if err := e.store.ResolveSubscriptionIngestIssue(subID, now); err != nil {
			slog.Warn("clear cross-org ingest quarantine failed", "subscription", subID, "error", err)
			continue
		}
		cleared = append(cleared, subID)
	}
	sort.Strings(cleared)
	return cleared
}

// SchedulePostGrantReplay runs one poll cycle in the background so the windows
// skipped during quarantine are replayed without blocking the caller.
//
// PollOnce uses cancellable admission and coalesces overlapping requests into
// one trailing cycle. The grant endpoint reports submission immediately.
//
// At most one replay is queued: extra grants would only queue behind the same
// lock and rescan the same windows.
func (e *Engine) SchedulePostGrantReplay() bool {
	if !e.postGrantReplayPending.CompareAndSwap(false, true) {
		return false
	}
	go e.runPostGrantReplay()
	return true
}

func (e *Engine) runPostGrantReplay() {
	defer e.postGrantReplayPending.Store(false)
	// This runs in a bare goroutine with no net/http recover above it, unlike the
	// former inline PollOnce. Contain a panic here so a single post-grant replay
	// cannot take down the daemon (same invariant as recoverRoundPanic, issue
	// #696084); the deferred slot release above still runs.
	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("post-grant replay panic recovered",
				"panic", fmt.Sprint(rec),
				"stack", string(debug.Stack()),
			)
		}
	}()
	poll := e.postGrantReplayPoll
	if poll == nil {
		poll = e.PollOnce
	}
	// Detached from the request: the client closing its connection must not abort
	// a replay that is already fetching messages.
	ctx, cancel := context.WithTimeout(context.Background(), postGrantReplayTimeout)
	defer cancel()
	n, err := poll(ctx)
	if err != nil {
		slog.Warn("post-grant replay poll failed", "error", err)
		return
	}
	slog.Info("post-grant replay poll completed", "new_messages", n)
}

func (e *Engine) recordProfileRateLimit(platform, profile string, now time.Time) profilePollBackoff {
	key := profileCollectorKey(platform, profile, profileCollectorRateLimit)
	backoff := e.profilePollBackoffs[key]
	backoff.Failures++
	backoff.NextAttemptAt = now.Add(profileRateLimitBackoffDelay(backoff.Failures))
	e.profilePollBackoffs[key] = backoff
	slog.Warn("profile DWS rate limit; pausing all collectors", "platform", platform, "profile", profile, "retry_at", backoff.NextAttemptAt)
	return backoff
}

func (e *Engine) profileRateLimitReady(platform, profile string, now time.Time) bool {
	return e.profileCollectorReady(profileCollectorKey(platform, profile, profileCollectorRateLimit), now)
}

func (e *Engine) clearProfileRateLimit(platform, profile string) {
	delete(e.profilePollBackoffs, profileCollectorKey(platform, profile, profileCollectorRateLimit))
}

func (e *Engine) recordProfilePollFailure(key string, now time.Time, err error) profilePollBackoff {
	backoff := e.profilePollBackoffs[key]
	backoff.Failures++
	backoff.NextAttemptAt = now.Add(profilePollFailureDelay(key, err, backoff.Failures))
	e.profilePollBackoffs[key] = backoff
	return backoff
}

func (e *Engine) profileCollectorReady(key string, now time.Time) bool {
	return !now.Before(e.profilePollBackoffs[key].NextAttemptAt)
}

func (e *Engine) profileCollectorSucceeded(key string, now time.Time) {
	delete(e.profilePollBackoffs, key)
	e.profileCollectorLastRun[key] = now
}

// scanOneConversationForProfile gives every enabled subscription a bounded
// direct/history safety net even when the chat stays read and never appears in
// unread discovery. Selection is least-recently-attempted; one profile issues
// at most one scan per cycle and one subscription at most once per minute.
func (e *Engine) scanOneConversationForProfile(ctx context.Context, cycle *pollCycle, platform, profile string, adapter *dingtalkdws.Adapter, now time.Time, opts downloadOpts) (int, bool, error) {
	return e.scanConversationForProfile(ctx, cycle, platform, profile, adapter, now, opts, false)
}

// Self priority is an additional bounded slot, not a replacement for the fair
// ordinary slot. Both use the same per-subscription interval and failure state.
func (e *Engine) scanSelfConversationForProfile(ctx context.Context, cycle *pollCycle, platform, profile string, adapter *dingtalkdws.Adapter, now time.Time, opts downloadOpts) (int, bool, error) {
	return e.scanConversationForProfile(ctx, cycle, platform, profile, adapter, now, opts, true)
}

func (e *Engine) scanConversationForProfile(ctx context.Context, cycle *pollCycle, platform, profile string, adapter *dingtalkdws.Adapter, now time.Time, opts downloadOpts, selfOnly bool) (int, bool, error) {
	type candidate struct {
		index int
		id    string
		key   string
		last  time.Time
	}
	candidates := make([]candidate, 0)
	for index, sub := range cycle.cfg.Subscriptions {
		if !sub.IsEnabled() || sub.Platform != platform || (sub.Source.Type != "user" && sub.Source.Type != "group") {
			continue
		}
		if selfOnly && (sub.Source.Type != "user" || strings.TrimSpace(sub.OwnerName) == "") {
			continue
		}
		subProfile, err := canonicalProfileTag(ctx, platform, adapter, sub.Source.Profile)
		if err != nil {
			// Routing validation already reports ambiguous/invalid profiles. A
			// malformed sibling must not suppress the valid subscription selected
			// for this profile's single periodic scan slot.
			continue
		}
		if subProfile != strings.TrimSpace(profile) {
			continue
		}
		key := subscriptionConversationCollectorKey(platform, profile, sub.ID)
		last := e.profileCollectorLastRun[key]
		if (!last.IsZero() && now.Sub(last) < conversationScanMinInterval) || !e.profileCollectorReady(key, now) {
			continue
		}
		// Do not spend the profile's single scan slot on a conversation that is
		// waiting for a cross-organization grant.
		if e.crossOrgIngestQuarantined(sub.ID, now) {
			continue
		}
		candidates = append(candidates, candidate{index: index, id: sub.ID, key: key, last: last})
	}
	if len(candidates) == 0 {
		return 0, false, nil
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].last.Equal(candidates[j].last) {
			return candidates[i].id < candidates[j].id
		}
		if candidates[i].last.IsZero() {
			return true
		}
		if candidates[j].last.IsZero() {
			return false
		}
		return candidates[i].last.Before(candidates[j].last)
	})
	selected := candidates[0]
	// This is an attempt timestamp rather than a success checkpoint: a large or
	// failing conversation must yield the next profile round to its peers.
	e.profileCollectorLastRun[selected.key] = now
	// Snapshot the subscription first: a legacy-group rebind inside the scan can
	// renumber cycle.cfg.Subscriptions.
	selectedSub := cycle.cfg.Subscriptions[selected.index]
	n, caughtUp, err := e.reconcileConversationScan(ctx, cycle, selected.index, adapter, now, conversationScanBoundary{}, opts, nil)
	if err != nil {
		if e.noteCrossOrgIngestQuarantine(platform, profile, selectedSub, err, now) {
			return n, false, err
		}
		backoff := e.recordProfilePollFailure(selected.key, now, err)
		if isDWSRateLimitError(err) {
			e.recordProfileRateLimit(platform, profile, now)
		}
		logPollFailure("periodic conversation scan failed", selected.key, backoff, err, "subscription", selected.id, "profile", profile)
		return n, false, err
	}
	delete(e.profilePollBackoffs, selected.key)
	e.resolveCrossOrgIngestQuarantine(selected.id, now)
	return n, caughtUp, nil
}

func (e *Engine) profilePollingPlatforms(cycle *pollCycle) []string {
	platforms := map[string]struct{}{}
	for _, sub := range cycle.cfg.Subscriptions {
		if sub.IsEnabled() {
			platforms[sub.Platform] = struct{}{}
		}
	}
	defaults := cycle.cfg.Runtime.DefaultSubscriptions
	if defaults.Direct.Enabled || defaults.GroupMentions.Enabled {
		platforms["dingtalkdws"] = struct{}{}
	}
	out := make([]string, 0, len(platforms))
	for platform := range platforms {
		if strings.TrimSpace(platform) != "" {
			out = append(out, platform)
		}
	}
	sort.Strings(out)
	return out
}

// pollProfilesForPlatform merges adapter discovery with profiles explicitly
// referenced by enabled subscriptions. A secondary subscription remains
// independently routable even when profile discovery is disabled or its first
// refresh fails; only the implicit blank primary requires successful discovery.
func (e *Engine) pollProfilesForPlatform(ctx context.Context, cycle *pollCycle, platform string, adapter *dingtalkdws.Adapter) ([]string, error) {
	discovered, discoveryErr := adapter.ProfileTags(ctx)
	var failures []error
	if discoveryErr != nil {
		failures = append(failures, discoveryErr)
	}
	seen := make(map[string]struct{}, len(discovered))
	profiles := make([]string, 0, len(discovered))
	appendProfile := func(profile string) {
		profile = strings.TrimSpace(profile)
		if _, ok := seen[profile]; ok {
			return
		}
		seen[profile] = struct{}{}
		profiles = append(profiles, profile)
	}
	for _, profile := range discovered {
		appendProfile(profile)
	}
	for _, sub := range cycle.cfg.Subscriptions {
		if !sub.IsEnabled() || sub.Platform != platform {
			continue
		}
		rawProfile := strings.TrimSpace(sub.Source.Profile)
		if rawProfile == "" && !adapter.AllowsBlankProfileSource() {
			failures = append(failures, fmt.Errorf("subscription %q has a blank profile but DWS is configured with discover_profiles=false and explicit profiles", sub.ID))
			continue
		}
		if rawProfile == "" && discoveryErr != nil {
			continue
		}
		profile, err := canonicalProfileTag(ctx, platform, adapter, rawProfile)
		if err != nil {
			failures = append(failures, fmt.Errorf("subscription %q profile %q: %w", sub.ID, rawProfile, err))
			continue
		}
		appendProfile(profile)
	}
	sort.SliceStable(profiles, func(i, j int) bool {
		if profiles[i] == "" {
			return true
		}
		if profiles[j] == "" {
			return false
		}
		return profiles[i] < profiles[j]
	})
	return profiles, errors.Join(failures...)
}

func canonicalProfileTag(ctx context.Context, _ string, adapter *dingtalkdws.Adapter, profile string) (string, error) {
	profile = strings.TrimSpace(profile)
	if adapter == nil {
		return profile, nil
	}
	return adapter.CanonicalProfileTag(ctx, profile)
}

func (e *Engine) shouldPollProfile(ctx context.Context, cycle *pollCycle, platform, profile string, adapter *dingtalkdws.Adapter) (bool, error) {
	if platform == "dingtalkdws" {
		defaults := cycle.cfg.Runtime.DefaultSubscriptions
		if defaults.Direct.Enabled || defaults.GroupMentions.Enabled {
			return true, nil
		}
	}
	profile = strings.TrimSpace(profile)
	var failures []error
	for _, sub := range cycle.cfg.Subscriptions {
		if !sub.IsEnabled() || sub.Platform != platform {
			continue
		}
		if strings.TrimSpace(sub.Source.Profile) == "" && !adapter.AllowsBlankProfileSource() {
			continue
		}
		tag, err := canonicalProfileTag(ctx, platform, adapter, sub.Source.Profile)
		if err != nil {
			failures = append(failures, fmt.Errorf("subscription %q: %w", sub.ID, err))
			continue
		}
		if tag == profile {
			return true, errors.Join(failures...)
		}
	}
	return false, errors.Join(failures...)
}

func (e *Engine) shouldCollectMentionsForProfile(ctx context.Context, cycle *pollCycle, platform, profile string, adapter *dingtalkdws.Adapter) (bool, error) {
	if platform != "dingtalkdws" {
		return false, nil
	}
	if cycle.cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled {
		return true, nil
	}
	profile = strings.TrimSpace(profile)
	var failures []error
	for _, sub := range cycle.cfg.Subscriptions {
		if !sub.IsEnabled() || sub.Platform != platform || sub.Source.Type != "group" || sub.ReactionEmoji == "" || sub.EffectiveReactionScope() != dingconfig.ReactionScopeMentions {
			continue
		}
		tag, err := canonicalProfileTag(ctx, platform, adapter, sub.Source.Profile)
		if err != nil {
			failures = append(failures, fmt.Errorf("subscription %q: %w", sub.ID, err))
			continue
		}
		if tag == profile {
			return true, errors.Join(failures...)
		}
	}
	return false, errors.Join(failures...)
}

// learnConversationIDsFromCache discovers stable conversation IDs for direct
// subscriptions from the local message cache and commits them as a narrow
// increment: only subscriptions whose live value is still empty are filled,
// persistence happens before publication, and a failed save aborts the cycle
// without advancing any cursor.
func (e *Engine) learnConversationIDsFromCache(ctx context.Context, cycle *pollCycle) error {
	learned := map[string]string{}
	for _, sub := range cycle.cfg.Subscriptions {
		if sub.Source.Type != "user" || strings.TrimSpace(sub.Source.ConversationID) != "" {
			continue
		}
		adapter := e.dwsAdapterFor(sub.Platform)
		profile, err := canonicalProfileTag(ctx, sub.Platform, adapter, sub.Source.Profile)
		if err != nil {
			return fmt.Errorf("subscription %q profile: %w", sub.ID, err)
		}
		messages := e.store.LoadMessages(sub.ID, 0, 0, 100)
		for j := len(messages) - 1; j >= 0; j-- {
			msg := messages[j]
			if strings.TrimSpace(msg.ConversationID) == "" || strings.TrimSpace(msg.Profile) != profile {
				continue
			}
			learned[sub.ID] = msg.ConversationID
			break
		}
	}
	changed, err := e.commitLearnedConversationIDs(learned)
	if err != nil {
		return fmt.Errorf("persist learned conversation IDs: %w", err)
	}
	if changed {
		e.refreshCycleFromLive(cycle)
	}
	return nil
}

func (e *Engine) defaultConversationsFromListAll(cycle *pollCycle, conversations []platformapi.ConversationMessages) []platformapi.ActiveConversation {
	defaults := cycle.cfg.Runtime.DefaultSubscriptions
	if !defaults.Direct.Enabled && !defaults.GroupMentions.Enabled {
		return nil
	}
	out := make([]platformapi.ActiveConversation, 0)
	for _, conversation := range conversations {
		if conversation.ConversationID == "" {
			continue
		}
		if conversation.SingleChat {
			if !defaults.Direct.Enabled {
				continue
			}
			for _, raw := range conversation.Messages {
				msg := raw
				msg.Profile = conversation.Profile
				isSelf, err := e.classifySelfMessage(msg)
				if err != nil || isSelf || (msg.SenderUserID == "" && msg.SenderOpenID == "") {
					continue
				}
				out = append(out, platformapi.ActiveConversation{
					ID:    conversation.ConversationID,
					Title: conversation.Title,
					Type:  "user",
					Source: dingconfig.SourceConfig{
						Type:           "user",
						Target:         msg.SenderUserID,
						TargetOpenID:   msg.SenderOpenID,
						ConversationID: conversation.ConversationID,
						Profile:        conversation.Profile,
					},
					LastMessage: msg,
				})
				break
			}
			continue
		}
		if !defaults.GroupMentions.Enabled {
			continue
		}
		for _, raw := range conversation.Messages {
			msg := raw
			msg.Profile = conversation.Profile
			if !e.matchesTriggerKeyword(dingconfig.SubscriptionConfig{TriggerKeywords: []string{"{me}"}}, msg) {
				continue
			}
			out = append(out, platformapi.ActiveConversation{
				ID:    conversation.ConversationID,
				Title: conversation.Title,
				Type:  "group",
				Source: dingconfig.SourceConfig{
					Type:           "group",
					Target:         conversation.ConversationID,
					ConversationID: conversation.ConversationID,
					Profile:        conversation.Profile,
				},
				LastMessage: msg,
			})
			break
		}
	}
	return out
}

func (e *Engine) defaultConversationsFromMentions(cycle *pollCycle, conversations []platformapi.ConversationMessages) []platformapi.ActiveConversation {
	if !cycle.cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled {
		return nil
	}
	out := make([]platformapi.ActiveConversation, 0, len(conversations))
	for _, conversation := range conversations {
		if conversation.SingleChat || conversation.ConversationID == "" || len(conversation.Messages) == 0 {
			continue
		}
		msg := conversation.Messages[len(conversation.Messages)-1]
		msg.Profile = conversation.Profile
		if msg.ConversationID == "" {
			msg.ConversationID = conversation.ConversationID
		}
		isSelf, err := e.classifySelfMessage(msg)
		if err != nil || isSelf {
			continue
		}
		out = append(out, platformapi.ActiveConversation{
			ID:    conversation.ConversationID,
			Title: conversation.Title,
			Type:  "group",
			Source: dingconfig.SourceConfig{
				Type:           "group",
				Target:         conversation.ConversationID,
				ConversationID: conversation.ConversationID,
				Profile:        conversation.Profile,
			},
			LastMessage: msg,
		})
	}
	return out
}

func (e *Engine) subscriptionIndexForConversation(ctx context.Context, cycle *pollCycle, platform, profile string, adapter *dingtalkdws.Adapter, conversation platformapi.ConversationMessages) int {
	profile = strings.TrimSpace(profile)
	for i := range cycle.cfg.Subscriptions {
		sub := cycle.cfg.Subscriptions[i]
		if !sub.IsEnabled() || sub.Platform != platform {
			continue
		}
		subProfile, err := canonicalProfileTag(ctx, platform, adapter, sub.Source.Profile)
		if err != nil || subProfile != profile {
			continue
		}
		if sub.Source.Type == "group" && !conversation.SingleChat && sub.Source.Target == conversation.ConversationID {
			return i
		}
		if sub.Source.Type != "user" || !conversation.SingleChat {
			continue
		}
		if sub.Source.ConversationID != "" {
			if sub.Source.ConversationID == conversation.ConversationID {
				return i
			}
			continue
		}
		if e.singleChatMatchesUserSubscription(sub, profile, conversation) {
			return i
		}
	}
	return -1
}

// singleChatMatchesUserSubscription reports whether a single-chat snapshot may
// bind to a user subscription that has no learned conversation ID yet.
// Messages provably sent by the account itself are never peer-identity
// evidence: the owner's own replies appear in every single chat, and without
// this guard the owner self-subscription (target = the account itself) matched
// any peer chat the owner had just replied in, then permanently learned that
// conversation ID and stole the whole chat from the peer subscription
// (docs/bug-self-subscription-conversation-steal.md). The owner
// self-subscription therefore needs POSITIVE proof of a self-chat: the title
// must name the account itself AND every message in the snapshot must be
// provably self-sent. "Every message is self-sent" alone proves nothing —
// a peer DM the owner opened and the peer has not answered yet has exactly
// that shape, and the listAll `conversationMessagesList` payload has no title
// fallback, so an absent title must count as unprovable rather than harmless.
// The trade-off is deliberate: an untitled snapshot leaves the self
// subscription without a learned conversation ID for another cycle, whereas
// binding the wrong chat permanently corrupts the config and silently starves
// the peer subscription.
func (e *Engine) singleChatMatchesUserSubscription(sub dingconfig.SubscriptionConfig, profile string, conversation platformapi.ConversationMessages) bool {
	selfSub := strings.TrimSpace(sub.OwnerName) != ""
	if selfSub && !e.titleMatchesSelfIdentity(conversation.Title, sub, profile) {
		return false
	}
	matched := false
	for _, raw := range conversation.Messages {
		msg := raw
		if strings.TrimSpace(msg.Profile) == "" {
			msg.Profile = profile
		}
		senderMatches := (sub.Source.TargetOpenID != "" && sub.Source.TargetOpenID == msg.SenderOpenID) ||
			(sub.Source.Target != "" && sub.Source.Target == msg.SenderUserID)
		if selfSub {
			isSelf, err := e.classifySelfMessage(msg)
			if err != nil || !isSelf {
				return false
			}
			if senderMatches {
				matched = true
			}
			continue
		}
		if !senderMatches {
			continue
		}
		// A matching sender that is provably the account itself is an outbound
		// echo, not peer identity; when self identity is unavailable keep the
		// legacy match so routing does not regress.
		if isSelf, err := e.classifySelfMessage(msg); err == nil && isSelf {
			continue
		}
		return true
	}
	return matched
}

// titleMatchesSelfIdentity reports whether a single-chat title provably names
// the account itself. DingTalk titles a self-chat with the owner's own name and
// a peer DM with the peer's name. An empty title proves nothing and is rejected:
// the listAll payload carries no title fallback, so "absent" and "self" must not
// collapse into the same answer. sub.OwnerName is the display name cc-stand
// itself recorded for the owner, so it is a candidate alongside the DWS profile
// identity.
//
// The comparison is exact, not a substring test. Under `strings.Contains` any
// peer whose display name merely contains the owner's name ("张三" inside
// "张三丰") turns a peer DM title into self-chat proof, and the other half of
// the proof — every message provably self-sent — is already satisfied by a peer
// DM the owner opened before the peer replied. Both layers would pass together
// on exactly the shape this guard exists to reject, so the looser test cannot be
// offset by the message check. An adorned genuine self-chat title stays unbound
// for another cycle instead, which is the trade-off this whole path already
// accepts: a missing conversation ID is a delay, a wrong binding is
// irreversible config corruption.
func (e *Engine) titleMatchesSelfIdentity(title string, sub dingconfig.SubscriptionConfig, profile string) bool {
	if title = strings.TrimSpace(title); title == "" {
		return false
	}
	candidates := []string{sub.OwnerName}
	if info := e.selfInfoForProfile(profile); info != nil {
		candidates = append(candidates, info.Name, info.Nick)
	}
	for _, candidate := range candidates {
		if candidate = strings.TrimSpace(candidate); candidate != "" && title == candidate {
			return true
		}
	}
	return false
}

func (e *Engine) subscriptionIndexForActiveConversation(ctx context.Context, cycle *pollCycle, platform string, adapter *dingtalkdws.Adapter, conversation platformapi.ActiveConversation) int {
	profile := strings.TrimSpace(conversation.Source.Profile)
	for i := range cycle.cfg.Subscriptions {
		sub := cycle.cfg.Subscriptions[i]
		if !sub.IsEnabled() || sub.Platform != platform {
			continue
		}
		subProfile, err := canonicalProfileTag(ctx, platform, adapter, sub.Source.Profile)
		if err != nil || subProfile != profile {
			continue
		}
		if sub.Source.Type == "group" && conversation.Source.Type == "group" {
			if sub.Source.Target == conversation.Source.Target || sub.Source.Target == conversation.ID {
				return i
			}
			continue
		}
		if sub.Source.Type != "user" || conversation.Source.Type != "user" {
			continue
		}
		if sub.Source.ConversationID != "" && (sub.Source.ConversationID == conversation.ID || sub.Source.ConversationID == conversation.Source.ConversationID) {
			return i
		}
		if sub.Source.TargetOpenID != "" && sub.Source.TargetOpenID == conversation.Source.TargetOpenID {
			return i
		}
		if sub.Source.Target != "" && sub.Source.Target == conversation.Source.Target {
			return i
		}
		if !e.senderIsPeerIdentityEvidence(sub, profile, conversation.LastMessage) {
			continue
		}
		if sub.Source.TargetOpenID != "" && sub.Source.TargetOpenID == conversation.LastMessage.SenderOpenID {
			return i
		}
		if sub.Source.Target != "" && sub.Source.Target == conversation.LastMessage.SenderUserID {
			return i
		}
	}
	return -1
}

// senderIsPeerIdentityEvidence reports whether a message sender can prove
// which peer a single chat belongs to. A message provably sent by the account
// itself proves nothing (the owner speaks in every chat), and the owner
// self-subscription never matches through a sender at all because its target
// is the owner. When self identity is unavailable the legacy sender match is
// kept so routing does not regress.
func (e *Engine) senderIsPeerIdentityEvidence(sub dingconfig.SubscriptionConfig, profile string, msg platformapi.Message) bool {
	if strings.TrimSpace(sub.OwnerName) != "" {
		return false
	}
	if strings.TrimSpace(msg.Profile) == "" {
		msg.Profile = profile
	}
	isSelf, err := e.classifySelfMessage(msg)
	return err != nil || !isSelf
}

type profileIngestMessage struct {
	message         platformapi.Message
	echoLeg         outboundEchoLeg
	verifiedMention bool
}

func latestConversationScanBoundary(messages []platformapi.Message) conversationScanBoundary {
	var boundary conversationScanBoundary
	for _, message := range messages {
		if message.ID == "" || message.CreateTimeUnixMilli <= 0 {
			continue
		}
		if message.CreateTimeUnixMilli >= boundary.TimestampUnixMilli {
			boundary = conversationScanBoundary{
				TimestampUnixMilli: message.CreateTimeUnixMilli,
				MessageID:          message.ID,
			}
		}
	}
	return boundary
}

func conversationScanBoundaryObserved(boundary conversationScanBoundary, messages []platformapi.Message) bool {
	if boundary.TimestampUnixMilli <= 0 {
		return true
	}
	for _, message := range messages {
		if boundary.MessageID != "" {
			if message.ID == boundary.MessageID {
				return true
			}
			continue
		}
		if message.CreateTimeUnixMilli >= boundary.TimestampUnixMilli {
			return true
		}
	}
	return false
}

// ensureConversationScanCursor applies the one-time compatibility baseline.
// Existing installations start at their processing cursor, so this release
// repairs future ingestion without silently replaying pre-upgrade history.
func (e *Engine) ensureConversationScanCursor(subscriptionID string) (int64, error) {
	if cursor := e.store.ConversationScanCursor(subscriptionID); cursor > 0 {
		return cursor, nil
	}
	pollCursor := e.store.PollCursor(subscriptionID)
	if pollCursor.TimestampUnixMilli <= 0 {
		return 0, nil
	}
	if err := e.store.SetConversationScanCursor(subscriptionID, pollCursor.TimestampUnixMilli); err != nil {
		return 0, err
	}
	return pollCursor.TimestampUnixMilli, nil
}

// reconcileConversationScan is the sole runtime writer of conversation scan
// coverage. Each completed page is ingested before its boundary is persisted;
// the requested end is recorded only after the history source catches up and,
// for a discovery batch, exposes the exact newest message ID.
func (e *Engine) reconcileConversationScan(
	ctx context.Context,
	cycle *pollCycle,
	index int,
	adapter platformapi.Transport,
	end time.Time,
	required conversationScanBoundary,
	opts downloadOpts,
	verifiedMessageIDs map[string]struct{},
) (int, bool, error) {
	if index < 0 || index >= len(cycle.cfg.Subscriptions) {
		return 0, false, fmt.Errorf("subscription index %d out of range", index)
	}
	subID := cycle.cfg.Subscriptions[index].ID
	autoCreated := cycle.cfg.Subscriptions[index].CreatedBy == dingconfig.DefaultSubscriptionCreatedBy
	coverage, err := e.ensureConversationScanCursor(subID)
	if err != nil {
		return 0, false, fmt.Errorf("initialize conversation scan cursor for subscription %q: %w", subID, err)
	}
	boundaryStored := required.MessageID == ""
	if !boundaryStored {
		_, boundaryStored = e.store.StoredMessages(subID, []string{required.MessageID})[required.MessageID]
	}
	if required.TimestampUnixMilli > 0 && coverage >= required.TimestampUnixMilli && boundaryStored {
		return 0, true, nil
	}
	if end.IsZero() {
		return 0, false, fmt.Errorf("conversation scan end is required")
	}
	if coverage >= end.UnixMilli() && boundaryStored {
		return 0, true, nil
	}

	pollCursor := e.store.PollCursor(subID)
	start := conversationScanStartTime(end, cycle.cfg.Runtime.ListenInterval, coverage, pollCursor)
	if !boundaryStored && required.TimestampUnixMilli > 0 {
		// Stream publication may precede history indexing, including an event
		// older than completed coverage. Revisit the named boundary; its time is
		// a search hint and never advances the authoritative coverage cursor.
		boundaryStart := time.UnixMilli(required.TimestampUnixMilli).Add(-pollCursorOverlap(cycle.cfg.Runtime.ListenInterval))
		if boundaryStart.Before(start) {
			start = boundaryStart
		}
	}
	if autoCreated && coverage == 0 && pollCursor.TimestampUnixMilli == 0 && required.TimestampUnixMilli > 0 {
		// A newly auto-created subscription may have an exact discovery boundary
		// older than the normal cold-start window. Start at that boundary so the
		// known message is not discarded, but do not scan any earlier history and
		// do not change the upgrade baseline above.
		requiredStart := time.UnixMilli(required.TimestampUnixMilli).Add(-pollCursorOverlap(cycle.cfg.Runtime.ListenInterval))
		if requiredStart.Before(start) {
			start = requiredStart
		}
	}
	requiredObserved := required.TimestampUnixMilli <= 0
	count := 0
	fetch := func(source dingconfig.SourceConfig) (bool, error) {
		return readPlatformHistory(ctx, adapter, source, start, end, func(page []platformapi.Message, latest time.Time) error {
			ordered := append([]platformapi.Message(nil), page...)
			sort.SliceStable(ordered, func(i, j int) bool {
				return ordered[i].CreateTimeUnixMilli < ordered[j].CreateTimeUnixMilli
			})
			pageObservedRequired := !requiredObserved && conversationScanBoundaryObserved(required, ordered)
			if pageObservedRequired {
				requiredObserved = true
			}
			ingestPage := ordered
			trimmedAtRequiredBoundary := false
			if !requiredObserved && required.TimestampUnixMilli > 0 {
				// A discovery source has named an exact boundary message. If the
				// history page exposes a different message at the same or a later
				// timestamp first, only the strictly older prefix is proven safe;
				// dispatching the suffix would recreate out-of-order processing.
				ingestPage = make([]platformapi.Message, 0, len(ordered))
				for _, message := range ordered {
					if message.CreateTimeUnixMilli > 0 && message.CreateTimeUnixMilli < required.TimestampUnixMilli {
						ingestPage = append(ingestPage, message)
					}
				}
				trimmedAtRequiredBoundary = len(ingestPage) != len(ordered)
			}
			conversationID := strings.TrimSpace(source.ConversationID)
			if conversationID == "" && source.Type == "group" {
				conversationID = strings.TrimSpace(source.Target)
			}
			for _, message := range ingestPage {
				if conversationID == "" && message.ConversationID != "" {
					conversationID = message.ConversationID
				}
			}
			for first := 0; first < len(ingestPage); {
				// FetchHistoryPages tags each message from its pinned DWS selector.
				// A blank tag is the confirmed primary, not a missing value to fill
				// from the subscription's explicit organization selector.
				scanProfile := ingestPage[first].Profile
				_, verifiedMention := verifiedMessageIDs[ingestPage[first].ID]
				last := first + 1
				for last < len(ingestPage) {
					_, nextVerified := verifiedMessageIDs[ingestPage[last].ID]
					if nextVerified != verifiedMention || ingestPage[last].Profile != scanProfile {
						break
					}
					last++
				}
				currentIndex := cycleSubscriptionIndexByID(cycle.cfg, subID)
				if currentIndex < 0 {
					return nil
				}
				batch := platformapi.ConversationMessages{
					ConversationID: conversationID,
					SingleChat:     source.Type == "user",
					Profile:        strings.TrimSpace(scanProfile),
					Messages:       ingestPage[first:last],
				}
				n, ingestErr := e.ingestProfileConversationForSubscription(ctx, cycle, currentIndex, scanProfile, adapter, batch, opts, verifiedMention)
				count += n
				if ingestErr != nil {
					return fmt.Errorf("%w: %w", errConversationScanIngest, ingestErr)
				}
				first = last
			}
			pageBoundary := latest.UnixMilli()
			if trimmedAtRequiredBoundary && pageBoundary > 0 {
				pageBoundary = latestConversationScanBoundary(ingestPage).TimestampUnixMilli
			}
			if pageBoundary <= 0 || (!requiredObserved && required.TimestampUnixMilli > 0 && pageBoundary >= required.TimestampUnixMilli) {
				return nil
			}
			if err := e.store.SetConversationScanCursor(subID, pageBoundary); err != nil {
				return fmt.Errorf("%w: advance page for subscription %q: %w", errConversationScanIngest, subID, err)
			}
			return nil
		})
	}

	sub := cycle.cfg.Subscriptions[index]
	caughtUp, fetchErr := fetch(sub.Source)
	if fetchErr != nil && e.dwsAdapterFor(cycle.cfg.Subscriptions[index].Platform) != nil && isDWSCrossOrgPermissionError(fetchErr) && legacyGroupAwaitingProfileRebind(sub) {
		_, repaired, repairErr := e.rebindLegacyGroupProfileAfterPermissionError(ctx, cycle, index, e.dwsAdapterFor(cycle.cfg.Subscriptions[index].Platform), start, end, fetchErr)
		if repairErr != nil {
			// Classify the failed-rebind error like an ordinary fetch failure so
			// callers treat it as retryable and no path hard-aborts the cycle. The
			// cross-org text stays in the chain, so the batch quarantine classifier
			// still recognizes it and skips just this subscription.
			return count, false, fmt.Errorf("%w for subscription %q: %w", errConversationScanFetch, subID, repairErr)
		}
		if repaired {
			index = cycleSubscriptionIndexByID(cycle.cfg, subID)
			if index < 0 {
				return count, false, nil
			}
			sub = cycle.cfg.Subscriptions[index]
			caughtUp, fetchErr = fetch(sub.Source)
		}
	}
	if fetchErr != nil {
		if ctx.Err() != nil {
			return count, false, ctx.Err()
		}
		if errors.Is(fetchErr, errConversationScanIngest) {
			return count, false, fetchErr
		}
		return count, false, fmt.Errorf("%w for subscription %q: %w", errConversationScanFetch, subID, fetchErr)
	}
	if !caughtUp {
		return count, false, nil
	}
	if !requiredObserved {
		return count, false, fmt.Errorf("%w: subscription %q message %q", errConversationScanBoundaryAbsent, subID, required.MessageID)
	}
	if err := e.store.SetConversationScanCursor(subID, end.UnixMilli()); err != nil {
		return count, false, fmt.Errorf("complete conversation scan for subscription %q: %w", subID, err)
	}
	return count, true, nil
}

func (e *Engine) ingestProfileConversations(ctx context.Context, cycle *pollCycle, platform, profile string, adapter *dingtalkdws.Adapter, conversations []platformapi.ConversationMessages, opts downloadOpts) (int, error) {
	return e.ingestProfileConversationsWithMention(ctx, cycle, platform, profile, adapter, conversations, opts, false)
}

func (e *Engine) ingestVerifiedMentionConversations(ctx context.Context, cycle *pollCycle, platform, profile string, adapter *dingtalkdws.Adapter, conversations []platformapi.ConversationMessages, opts downloadOpts) (int, error) {
	return e.ingestProfileConversationsWithMention(ctx, cycle, platform, profile, adapter, conversations, opts, true)
}

func (e *Engine) ingestProfileCollectorConversations(ctx context.Context, cycle *pollCycle, platform, profile string, adapter *dingtalkdws.Adapter, conversations []platformapi.ConversationMessages, now time.Time, opts downloadOpts) (int, error) {
	return e.ingestProfileCollectorConversationsWithMention(ctx, cycle, platform, profile, adapter, conversations, now, opts, false)
}

func (e *Engine) ingestVerifiedMentionCollectorConversations(ctx context.Context, cycle *pollCycle, platform, profile string, adapter *dingtalkdws.Adapter, conversations []platformapi.ConversationMessages, now time.Time, opts downloadOpts) (int, error) {
	return e.ingestProfileCollectorConversationsWithMention(ctx, cycle, platform, profile, adapter, conversations, now, opts, true)
}

// ingestProfileCollectorConversationsWithMention gates discovery batches on
// subscription-scoped history coverage. The ordinary ingest helpers remain
// side-effect-only building blocks for direct scans and focused unit tests.
func (e *Engine) ingestProfileCollectorConversationsWithMention(ctx context.Context, cycle *pollCycle, platform, profile string, adapter *dingtalkdws.Adapter, conversations []platformapi.ConversationMessages, now time.Time, opts downloadOpts, verifiedMention bool) (int, error) {
	count := 0
	for _, conversation := range conversations {
		if !conversation.SingleChat {
			if _, err := e.rebindLegacyGroupProfileFromCollectedConversation(cycle, platform, profile, conversation.ConversationID); err != nil {
				return count, err
			}
		}
		index := e.subscriptionIndexForConversation(ctx, cycle, platform, profile, adapter, conversation)
		if index < 0 {
			continue
		}
		subscription := cycle.cfg.Subscriptions[index]
		subID := subscription.ID
		// A subscription parked by a missing cross-organization authorization
		// cannot be read until the owner grants it again. Leave it out of the
		// shared sweep entirely: its own coverage cursor stays behind, so the
		// window is replayed once the grant lands.
		if e.crossOrgIngestQuarantined(subID, now) {
			continue
		}
		// A legacy group awaiting rebind carries no quarantine row, so honour its
		// recorded backoff here — the batch has no min-interval, so without this an
		// unrepairable external-org group would re-probe every cycle. Other
		// subscriptions keep the existing batch behaviour.
		if legacyGroupAwaitingProfileRebind(subscription) &&
			!e.profileCollectorReady(subscriptionConversationCollectorKey(platform, profile, subID), now) {
			continue
		}
		boundary := latestConversationScanBoundary(conversation.Messages)
		if boundary.TimestampUnixMilli > 0 && e.store.ConversationScanCursor(subID) < boundary.TimestampUnixMilli {
			var verifiedMessageIDs map[string]struct{}
			if verifiedMention {
				verifiedMessageIDs = make(map[string]struct{}, len(conversation.Messages))
				for _, message := range conversation.Messages {
					if message.ID != "" {
						verifiedMessageIDs[message.ID] = struct{}{}
					}
				}
			}
			n, caughtUp, err := e.reconcileConversationScan(ctx, cycle, index, adapter, time.UnixMilli(boundary.TimestampUnixMilli), boundary, opts, verifiedMessageIDs)
			count += n
			if err != nil {
				if e.noteCrossOrgIngestQuarantine(platform, profile, subscription, err, now) {
					continue
				}
				return count, err
			}
			if !caughtUp {
				return count, errConversationScanIncomplete
			}
			index = cycleSubscriptionIndexByID(cycle.cfg, subID)
			if index < 0 {
				continue
			}
		}
		n, err := e.ingestProfileConversationForSubscription(ctx, cycle, index, profile, adapter, conversation, opts, verifiedMention)
		count += n
		if err != nil {
			if e.noteCrossOrgIngestQuarantine(platform, profile, subscription, err, now) {
				continue
			}
			return count, err
		}
		e.resolveCrossOrgIngestQuarantine(subID, now)
	}
	return count, nil
}

func (e *Engine) ingestProfileConversationsWithMention(ctx context.Context, cycle *pollCycle, platform, profile string, adapter *dingtalkdws.Adapter, conversations []platformapi.ConversationMessages, opts downloadOpts, verifiedMention bool) (int, error) {
	count := 0
	for _, conversation := range conversations {
		if !conversation.SingleChat {
			if _, err := e.rebindLegacyGroupProfileFromCollectedConversation(cycle, platform, profile, conversation.ConversationID); err != nil {
				return count, err
			}
		}
		index := e.subscriptionIndexForConversation(ctx, cycle, platform, profile, adapter, conversation)
		if index < 0 {
			continue
		}
		n, err := e.ingestProfileConversationForSubscription(ctx, cycle, index, profile, adapter, conversation, opts, verifiedMention)
		count += n
		if err != nil {
			return count, err
		}
	}
	return count, nil
}

func (e *Engine) ingestProfileConversationForSubscription(ctx context.Context, cycle *pollCycle, index int, profile string, adapter platformapi.Transport, conversation platformapi.ConversationMessages, opts downloadOpts, verifiedMention bool) (int, error) {
	if index < 0 || index >= len(cycle.cfg.Subscriptions) {
		return 0, fmt.Errorf("subscription index %d out of range", index)
	}
	subID := cycle.cfg.Subscriptions[index].ID
	if cycle.cfg.Subscriptions[index].Source.Type == "user" && cycle.cfg.Subscriptions[index].Source.ConversationID == "" && conversation.ConversationID != "" {
		if _, err := e.commitLearnedConversationIDs(map[string]string{subID: conversation.ConversationID}); err != nil {
			return 0, fmt.Errorf("persist learned conversation ID for subscription %q: %w", subID, err)
		}
		e.refreshCycleFromLive(cycle)
		index = cycleSubscriptionIndexByID(cycle.cfg, subID)
		if index < 0 {
			// Deleted by a concurrent save between learn and now; nothing to ingest.
			return 0, nil
		}
	}
	sub := cycle.cfg.Subscriptions[index]
	echoFilter := e.outboundEchoFilterFor(sub, dingconfig.EchoGuardWindow, true, cycle.cfg.Runtime)
	pending := make([]profileIngestMessage, 0, len(conversation.Messages))
	persisted := make([]platformapi.Message, 0, len(conversation.Messages))
	// Use indexed point lookups to preserve previously resolved attachments.
	var storedByID map[string]platformapi.Message
	if verifiedMention {
		ids := make([]string, 0, len(conversation.Messages))
		for _, raw := range conversation.Messages {
			if raw.ID != "" {
				ids = append(ids, raw.ID)
			}
		}
		var lookupErr error
		storedByID, lookupErr = e.store.storedMessages(ctx, sub.ID, ids, false)
		if lookupErr != nil {
			return 0, fmt.Errorf("read stored mention targets: %w", lookupErr)
		}
	}
	latest := int64(0)
	cleanupCutoff := e.store.SubscriptionCleanupCutoff(sub.ID)
	for _, raw := range conversation.Messages {
		msg := raw
		msg.Platform = sub.Platform
		msg.Profile = profile
		if msg.ConversationID == "" {
			msg.ConversationID = conversation.ConversationID
		}
		if msg.CreateTimeUnixMilli > latest {
			latest = msg.CreateTimeUnixMilli
		}
		if msg.ID == "" || !cleanupMessageAllowed(cleanupCutoff, msg) {
			continue
		}
		alreadySeen := e.store.Seen(sub.ID, msg.ID)
		if alreadySeen && (!verifiedMention || e.store.VerifiedMentionSeen(sub.ID, msg.ID)) {
			continue
		}
		msg = e.markSelfMessage(msg)
		e.bindOutboundMessage(sub, msg)
		echo := echoFilter.matchLeg(msg)
		if echo == outboundEchoLegNone {
			// Attachment preparation must cover every message that can still be
			// enqueued, not just first-sight ones. A verified-mention re-ingest
			// reaches this point with alreadySeen=true and the RAW DWS payload:
			// without rehydrating from the stored copy, the agent would be handed
			// an image attachment that carries only a mediaId and would report the
			// picture as missing even though the first pass downloaded it.
			if !alreadySeen {
				e.prepareMessageAttachmentsOpts(ctx, sub, adapter, &msg, opts)
				persisted = append(persisted, msg)
			} else {
				stored, found := storedByID[msg.ID]
				if found {
					msg = mergeAttachmentDownloads(msg, stored)
				}
				e.prepareMessageAttachmentsOpts(ctx, sub, adapter, &msg, opts)
				// Resolve again inside the transaction. The earlier copy may
				// have been revised while the media was downloading.
				if !found || len(msg.Attachments) > 0 {
					persisted = append(persisted, msg)
				}
			}
		}
		pending = append(pending, profileIngestMessage{message: msg, echoLeg: echo, verifiedMention: verifiedMention})
	}
	return e.ingestLivePage(ctx, sub, liveMessagePage{
		archive: persisted, inputs: pending, sync: latest,
	})
}

func (e *Engine) ingestUnreadConversations(ctx context.Context, cycle *pollCycle, platform string, adapter *dingtalkdws.Adapter, conversations []platformapi.ActiveConversation, now time.Time, opts downloadOpts) (int, error) {
	count := 0
	for _, conversation := range conversations {
		conversationID := conversation.ID
		if conversationID == "" {
			conversationID = conversation.Source.ConversationID
		}
		if conversation.Source.Type == "group" {
			if _, err := e.rebindLegacyGroupProfileFromCollectedConversation(cycle, platform, conversation.Source.Profile, conversationID); err != nil {
				return count, err
			}
		}
		index := e.subscriptionIndexForActiveConversation(ctx, cycle, platform, adapter, conversation)
		if index < 0 {
			continue
		}
		sub := cycle.cfg.Subscriptions[index]
		// Unread discovery already carries the adapter's canonical profile tag.
		// Use the same key as periodic scans, including the blank primary tag.
		profile := strings.TrimSpace(conversation.Source.Profile)
		stateKey := profileCollectorKey(platform, profile, "unread-sub:"+sub.ID)
		snapshot := snapshotForUnreadConversation(conversation)
		if previous, ok := e.unreadConversationState[stateKey]; ok && previous == snapshot {
			continue
		}
		collectorKey := subscriptionConversationCollectorKey(platform, profile, sub.ID)
		if !e.profileCollectorReady(collectorKey, now) {
			continue
		}
		if e.crossOrgIngestQuarantined(sub.ID, now) {
			continue
		}
		// Share the attempt timestamp with the periodic safety-net scheduler so
		// one changed unread fingerprint cannot cause a second direct scan in the
		// same cycle.
		e.profileCollectorLastRun[collectorKey] = now
		boundary := conversationScanBoundary{TimestampUnixMilli: snapshot.LastMessageUnixMilli, MessageID: snapshot.LastMessageID}
		if snapshot.UnreadCount > 0 && boundary.TimestampUnixMilli <= 0 {
			if boundary.MessageID == "" {
				backoff := e.recordProfilePollFailure(collectorKey, now, nil)
				slog.Debug("unread conversation has no verifiable boundary", "subscription", sub.ID, "profile", profile, "retry_at", backoff.NextAttemptAt)
				continue
			}
			boundary.TimestampUnixMilli = now.UnixMilli()
		}
		n, caughtUp, err := e.reconcileConversationScan(ctx, cycle, index, adapter, now, boundary, opts, nil)
		count += n
		if err != nil && !isConversationScanRetryable(err) {
			return count, err
		}
		if err != nil || !caughtUp {
			if err != nil && e.noteCrossOrgIngestQuarantine(platform, profile, sub, err, now) {
				continue
			}
			backoff := e.recordProfilePollFailure(collectorKey, now, err)
			if isDWSRateLimitError(err) {
				e.recordProfileRateLimit(platform, profile, now)
			}
			if err != nil {
				logPollFailure("unread conversation scan failed", collectorKey, backoff, err, "subscription", sub.ID, "profile", profile)
			} else {
				slog.Debug("unread conversation scan incomplete", "subscription", sub.ID, "profile", profile, "retry_at", backoff.NextAttemptAt)
			}
			continue
		}
		delete(e.profilePollBackoffs, collectorKey)
		e.resolveCrossOrgIngestQuarantine(sub.ID, now)
		if refreshed := cycleSubscriptionIndexByID(cycle.cfg, sub.ID); refreshed >= 0 {
			sub = cycle.cfg.Subscriptions[refreshed]
			newStateKey := profileCollectorKey(platform, adapter.CachedProfileTag(sub.Source.Profile), "unread-sub:"+sub.ID)
			if newStateKey != stateKey {
				delete(e.unreadConversationState, stateKey)
				stateKey = newStateKey
			}
		}
		e.unreadConversationState[stateKey] = snapshot
	}
	return count, nil
}

func snapshotForUnreadConversation(conversation platformapi.ActiveConversation) unreadConversationSnapshot {
	lastMessageUnixMilli := conversation.LastMessageCreateUnixMilli
	if lastMessageUnixMilli == 0 {
		lastMessageUnixMilli = conversation.LastMessage.CreateTimeUnixMilli
	}
	return unreadConversationSnapshot{
		UnreadCount:          conversation.UnreadCount,
		LastMessageUnixMilli: lastMessageUnixMilli,
		LastMessageID:        conversation.LastMessage.ID,
	}
}

// defaultSubscribeConversations is the standalone discovery entry used outside
// a running PollOnce cycle (tests and compatibility paths). It opens its own
// cycle; PollOnce itself threads its cycle through the same helpers.
func (e *Engine) defaultSubscribeConversations(ctx context.Context) (int, error) {
	cycle := e.beginPollCycle()
	defaults := cycle.cfg.Runtime.DefaultSubscriptions
	if !defaults.Direct.Enabled && !defaults.GroupMentions.Enabled {
		return 0, nil
	}
	adapter := e.dwsAdapterFor("dingtalkdws")
	if adapter == nil {
		return 0, nil
	}
	conversations, err := e.defaultSubscriptionConversations(ctx, cycle, adapter)
	if err != nil {
		return 0, err
	}
	return e.applyDefaultSubscriptionConversationsWithIngest(ctx, cycle, conversations, true, false)
}

// applyDefaultSubscriptionConversationsWithIngest turns discovered
// conversations into narrow config increments. Routing and candidate building
// use the cycle snapshot, but every commit re-judges against the live config
// under the config write lock: conversation ID fills only touch empty live
// values, and added subscriptions must still be allowed by the live discovery
// rules. Persistence precedes publication; a failed save leaves memory,
// broadcasts, cursors and workspaces untouched and surfaces the error so the
// cycle aborts without advancing.
func (e *Engine) applyDefaultSubscriptionConversationsWithIngest(ctx context.Context, cycle *pollCycle, conversations []platformapi.ActiveConversation, ingestCandidates, verifiedGroupMentions bool) (int, error) {
	// D1 生成侧显式化：新建自动订阅一律带显式 profile，primary 会话的空
	// legacy tag 归一到当前 primary corpId，不再产生新的空 profile 订阅。
	// v2.5.3 不变量：发现到至少一个组织就物化（单组织绑定唯一组织，多组织
	// 钉当前 primary）；仅 discovery 不可用/被禁用或零组织时为空（fail-soft，
	// 由修复引擎兜底显性上报）。
	primarySelector := e.explicitProfileSelector(ctx, e.dwsAdapterFor("dingtalkdws"), "")

	existing := map[string]dingconfig.SubscriptionConfig{}
	existingConversations := map[string]struct{}{}
	for _, sub := range cycle.cfg.Subscriptions {
		if sub.Platform != "" && sub.Platform != "dingtalkdws" {
			continue
		}
		id := deriveSubscriptionID(sub.Source)
		existing[id] = sub
		if primarySelector != "" && strings.TrimSpace(sub.Source.Profile) == "" {
			// 迁移窗口：存量空 profile 订阅已经（或将要）被修复引擎钉到
			// primary，预先登记其显式 ID，避免为同一会话创建镜像订阅。
			explicit := sub.Source
			explicit.Profile = primarySelector
			existing[deriveSubscriptionID(explicit)] = sub
		}
		if identity := defaultSubscriptionConversationIdentity(sub.Source); identity != "" {
			existingConversations[identity] = struct{}{}
		}
		if err := e.store.ClearPendingDefaultGroupMention(id); err != nil {
			return 0, fmt.Errorf("clear pending default group mention for existing subscription: %w", err)
		}
	}
	orderedConversations := append([]platformapi.ActiveConversation(nil), conversations...)
	sort.SliceStable(orderedConversations, func(i, j int) bool {
		left := strings.TrimSpace(orderedConversations[i].Source.Profile)
		right := strings.TrimSpace(orderedConversations[j].Source.Profile)
		if (left == "") != (right == "") {
			return left == ""
		}
		return left < right
	})
	var added []dingconfig.SubscriptionConfig
	var candidates []defaultSubscriptionCandidate
	learned := map[string]string{}
	for _, conv := range orderedConversations {
		if conv.Source.Type == "" || (conv.Source.Target == "" && conv.Source.TargetOpenID == "") {
			continue
		}
		if conv.Source.Type == "user" && conv.Source.ConversationID == "" {
			candidate := strings.TrimSpace(conv.ID)
			if candidate != "" && candidate != strings.TrimSpace(conv.Source.Target) && candidate != strings.TrimSpace(conv.Source.TargetOpenID) {
				conv.Source.ConversationID = candidate
			}
		}
		if primarySelector != "" && strings.TrimSpace(conv.Source.Profile) == "" {
			conv.Source.Profile = primarySelector
		}
		if e.talkOwnsSource(dingconfig.SubscriptionConfig{Platform: "dingtalkdws", Source: conv.Source}) {
			continue
		}
		rule, kind, ok := e.defaultSubscriptionRuleForConversation(cycle, conv)
		if verifiedGroupMentions && conv.Source.Type == "group" {
			rule = cycle.cfg.Runtime.DefaultSubscriptions.GroupMentions
			kind = dingconfig.DefaultSubscriptionKindGroupMentions
			ok = rule.Enabled
		}
		if !ok {
			continue
		}
		id := deriveSubscriptionID(conv.Source)
		if existingSub, ok := existing[id]; ok {
			if existingSub.Source.Type == "user" && existingSub.Source.ConversationID == "" && conv.Source.ConversationID != "" {
				learned[existingSub.ID] = conv.Source.ConversationID
				filled := existingSub
				filled.Source.ConversationID = conv.Source.ConversationID
				existingSub = filled
				existing[id] = filled
				if identity := defaultSubscriptionConversationIdentity(filled.Source); identity != "" {
					existingConversations[identity] = struct{}{}
				}
			}
			if ingestCandidates && isRetryableDefaultSubscription(existingSub, kind) && !e.store.Seen(existingSub.ID, conv.LastMessage.ID) {
				candidates = append(candidates, defaultSubscriptionCandidate{
					sub: existingSub,
					msg: conv.LastMessage,
				})
			}
			continue
		}
		identity := defaultSubscriptionConversationIdentity(conv.Source)
		if identity != "" {
			if _, exists := existingConversations[identity]; exists {
				continue
			}
		}
		sub := dingconfig.SubscriptionConfig{
			ID:                      id,
			Name:                    autoSubscriptionName(conv),
			Platform:                "dingtalkdws",
			Source:                  conv.Source,
			Mode:                    dingconfig.ModeTranslatePrivate,
			ExecutionPolicy:         dingconfig.ExecutionPolicyAuto,
			ProxyAgent:              cycle.cfg.DefaultAgentName("proxy"),
			ExecutionAgent:          cycle.cfg.DefaultAgentName("execution"),
			ReplyMode:               dingconfig.ReplyModeResultOnly,
			CreatedBy:               dingconfig.DefaultSubscriptionCreatedBy,
			DefaultSubscriptionKind: kind,
		}
		applyDefaultRuleToSubscription(&sub, rule)
		existing[id] = sub
		if identity != "" {
			existingConversations[identity] = struct{}{}
		}
		added = append(added, sub)
		if ingestCandidates {
			candidates = append(candidates, defaultSubscriptionCandidate{
				sub: sub,
				msg: conv.LastMessage,
			})
		}
	}
	if len(learned) > 0 {
		if _, err := e.commitLearnedConversationIDs(learned); err != nil {
			return 0, fmt.Errorf("persist learned default subscription conversation IDs: %w", err)
		}
	}
	committed, err := e.commitAddedDefaultSubscriptions(added)
	if err != nil {
		return 0, fmt.Errorf("persist default subscriptions: %w", err)
	}
	if len(learned) > 0 || len(committed) > 0 {
		e.refreshCycleFromLive(cycle)
	}
	for _, sub := range committed {
		if sub.DefaultSubscriptionKind != dingconfig.DefaultSubscriptionKindGroupMentions {
			continue
		}
		if err := e.store.ClearPendingDefaultGroupMention(sub.ID); err != nil {
			slog.Warn("clear pending default group mention after subscription creation failed", "subscription", sub.ID, "error", err)
		}
	}
	if err := e.ingestDefaultSubscriptionLastMessages(ctx, candidates); err != nil {
		return len(committed), err
	}
	return len(committed), nil
}

// defaultSubscriptionConversationIdentity identifies one DingTalk conversation
// independently of the DWS profile used to discover it. DWS can surface the
// same conversation through multiple authorized profiles; default discovery
// must not create or poll a second subscription for that mirror.
//
// Direct-chat targets can be organization-scoped, so they are only deduplicated
// after DWS provides a stable conversation ID. Group targets are conversation
// IDs already and remain a safe fallback for older configurations.
func defaultSubscriptionConversationIdentity(source dingconfig.SourceConfig) string {
	conversationID := strings.TrimSpace(source.ConversationID)
	if conversationID != "" {
		return strings.TrimSpace(source.Type) + "\x00" + conversationID
	}
	if strings.TrimSpace(source.Type) == "group" {
		if target := strings.TrimSpace(source.Target); target != "" {
			return "group\x00" + target
		}
	}
	return ""
}

func (e *Engine) defaultSubscriptionConversations(ctx context.Context, cycle *pollCycle, adapter *dingtalkdws.Adapter) ([]platformapi.ActiveConversation, error) {
	unread, err := adapter.UnreadConversations(ctx, 50, true)
	if err != nil {
		return nil, err
	}
	return e.defaultSubscriptionConversationsFromUnread(ctx, cycle, adapter, unread, false)
}

func (e *Engine) defaultSubscriptionConversationsFromUnread(ctx context.Context, cycle *pollCycle, adapter *dingtalkdws.Adapter, unread []platformapi.ActiveConversation, skipExisting bool) ([]platformapi.ActiveConversation, error) {
	defaults := cycle.cfg.Runtime.DefaultSubscriptions
	var conversations []platformapi.ActiveConversation
	now := time.Now()
	if e.defaultSubscriptionNow != nil {
		now = e.defaultSubscriptionNow()
	}
	pending := e.store.PendingDefaultGroupMentions()
	groupCandidates := make(map[string]platformapi.ActiveConversation)
	existingSources := make(map[string]struct{}, len(cycle.cfg.Subscriptions))
	existingConversations := make(map[string]struct{}, len(cycle.cfg.Subscriptions))
	for _, sub := range cycle.cfg.Subscriptions {
		if sub.Platform != "" && sub.Platform != "dingtalkdws" {
			continue
		}
		existingSources[deriveSubscriptionID(sub.Source)] = struct{}{}
		if identity := defaultSubscriptionConversationIdentity(sub.Source); identity != "" {
			existingConversations[identity] = struct{}{}
		}
	}
	hasExistingConversation := func(source dingconfig.SourceConfig) bool {
		identity := defaultSubscriptionConversationIdentity(source)
		if identity == "" {
			return false
		}
		_, exists := existingConversations[identity]
		return exists
	}
	if defaults.GroupMentions.Enabled {
		for key, item := range pending {
			_, exactSourceExists := existingSources[key]
			if skipExisting && (exactSourceExists || hasExistingConversation(item.Source)) {
				if err := e.store.ClearPendingDefaultGroupMention(key); err != nil {
					return nil, fmt.Errorf("clear pending default group mention for existing subscription: %w", err)
				}
				delete(pending, key)
				continue
			}
			if !validPendingDefaultGroupMention(item) || now.Sub(item.FirstSeenAt) >= defaultGroupMentionRetryTTL {
				if err := e.store.ClearPendingDefaultGroupMention(key); err != nil {
					return nil, fmt.Errorf("discard invalid or expired default group mention retry: %w", err)
				}
				delete(pending, key)
				continue
			}
			if !now.Before(item.NextAttemptAt) {
				groupCandidates[key] = item.Conversation()
			}
		}
	}
	for _, conv := range unread {
		key := deriveSubscriptionID(conv.Source)
		_, exactSourceExists := existingSources[key]
		if skipExisting && (exactSourceExists || hasExistingConversation(conv.Source)) {
			continue
		}
		switch conv.Source.Type {
		case "user":
			if defaults.Direct.Enabled {
				conversations = append(conversations, conv)
			}
		case "group":
			if !defaults.GroupMentions.Enabled {
				continue
			}
			if item, exists := pending[key]; exists {
				// Preserve the exact unread window that originally failed. A newer
				// unread snapshot may no longer include the mention after a partial read.
				if e.defaultGroupMentionMatches(conv) {
					groupCandidates[key] = conv
				} else if _, due := groupCandidates[key]; !due && !now.Before(item.NextAttemptAt) {
					groupCandidates[key] = item.Conversation()
				}
				continue
			}
			stateKey := profileCollectorKey("dingtalkdws", conv.Source.Profile, "default-group:"+key)
			if previous, ok := e.unreadConversationState[stateKey]; ok && previous == snapshotForUnreadConversation(conv) {
				continue
			}
			groupCandidates[key] = conv
		}
	}
	keys := make([]string, 0, len(groupCandidates))
	for key := range groupCandidates {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	fetchesByProfile := make(map[string]int)
	for _, key := range keys {
		conv := groupCandidates[key]
		if !e.profileRateLimitReady("dingtalkdws", conv.Source.Profile, now) {
			if err := e.deferDefaultGroupMention(key, conv, pending[key], now); err != nil {
				return nil, fmt.Errorf("defer default group mention during profile rate-limit cooldown: %w", err)
			}
			continue
		}
		if e.defaultGroupMentionNeedsFetch(conv) {
			profile := strings.TrimSpace(conv.Source.Profile)
			if fetchesByProfile[profile] >= defaultGroupMentionFetchBudgetPerProfile {
				if err := e.deferDefaultGroupMention(key, conv, pending[key], now); err != nil {
					return nil, fmt.Errorf("defer default group mention after fetch budget: %w", err)
				}
				continue
			}
			fetchesByProfile[profile]++
		}
		mention, ok, mentionErr := e.defaultUnreadGroupMention(ctx, adapter, conv)
		if mentionErr != nil {
			if isDWSRateLimitError(mentionErr) {
				e.recordProfileRateLimit("dingtalkdws", conv.Source.Profile, now)
			}
			if persistErr := e.recordDefaultGroupMentionFailure(key, conv, pending[key], now); persistErr != nil {
				return nil, errors.Join(mentionErr, persistErr)
			}
			slog.Warn("default subscription unread group mention check failed; retry scheduled", "conversation", conv.ID, "error", mentionErr)
			continue
		}
		if !ok {
			if clearErr := e.store.ClearPendingDefaultGroupMention(key); clearErr != nil {
				return nil, fmt.Errorf("clear completed default group mention retry: %w", clearErr)
			}
			stateKey := profileCollectorKey("dingtalkdws", conv.Source.Profile, "default-group:"+key)
			e.unreadConversationState[stateKey] = snapshotForUnreadConversation(conv)
			continue
		}
		stateKey := profileCollectorKey("dingtalkdws", conv.Source.Profile, "default-group:"+key)
		e.unreadConversationState[stateKey] = snapshotForUnreadConversation(conv)
		conversations = append(conversations, mention)
	}
	return conversations, nil
}

func (e *Engine) defaultGroupMentionNeedsFetch(conv platformapi.ActiveConversation) bool {
	if conv.LastMessage.ID == "" && conv.LastMessage.Content == "" {
		return true
	}
	return !e.defaultGroupMentionMatches(conv)
}

func validPendingDefaultGroupMention(item PendingDefaultGroupMention) bool {
	return item.Source.Type == "group" &&
		item.Source.Target != "" &&
		item.ConversationID != "" &&
		item.UnreadCount > 0 &&
		item.LastMessageCreateUnixMilli > 0 &&
		!item.FirstSeenAt.IsZero() &&
		!item.NextAttemptAt.IsZero()
}

func defaultGroupMentionRetryDelay(attempts int) time.Duration {
	if attempts <= 1 {
		return defaultGroupMentionRetryBase
	}
	delay := defaultGroupMentionRetryBase
	for i := 1; i < attempts && delay < defaultGroupMentionRetryMax; i++ {
		delay *= 2
	}
	if delay > defaultGroupMentionRetryMax {
		return defaultGroupMentionRetryMax
	}
	return delay
}

func (e *Engine) recordDefaultGroupMentionFailure(key string, conv platformapi.ActiveConversation, previous PendingDefaultGroupMention, now time.Time) error {
	firstSeenAt := previous.FirstSeenAt
	if firstSeenAt.IsZero() {
		firstSeenAt = now
	}
	attempts := previous.Attempts + 1
	pending := PendingDefaultGroupMention{
		ConversationID:             conv.ID,
		Title:                      conv.Title,
		UnreadCount:                conv.UnreadCount,
		LastMessageCreateUnixMilli: conv.LastMessageCreateUnixMilli,
		Source:                     conv.Source,
		FirstSeenAt:                firstSeenAt,
		NextAttemptAt:              now.Add(defaultGroupMentionRetryDelay(attempts)),
		Attempts:                   attempts,
	}
	if previous.ConversationID != "" {
		// Retrying the original normalized window is intentional: its unread
		// boundary remains stable even if the live conversation has since changed.
		pending.ConversationID = previous.ConversationID
		pending.Title = previous.Title
		pending.UnreadCount = previous.UnreadCount
		pending.LastMessageCreateUnixMilli = previous.LastMessageCreateUnixMilli
		pending.Source = previous.Source
	}
	return e.store.PutPendingDefaultGroupMention(key, pending)
}

func (e *Engine) deferDefaultGroupMention(key string, conv platformapi.ActiveConversation, previous PendingDefaultGroupMention, now time.Time) error {
	firstSeenAt := previous.FirstSeenAt
	if firstSeenAt.IsZero() {
		firstSeenAt = now
	}
	pending := PendingDefaultGroupMention{
		ConversationID:             conv.ID,
		Title:                      conv.Title,
		UnreadCount:                conv.UnreadCount,
		LastMessageCreateUnixMilli: conv.LastMessageCreateUnixMilli,
		Source:                     conv.Source,
		FirstSeenAt:                firstSeenAt,
		NextAttemptAt:              now.Add(defaultGroupMentionBudgetDefer),
		Attempts:                   previous.Attempts,
	}
	if previous.ConversationID != "" {
		pending.ConversationID = previous.ConversationID
		pending.Title = previous.Title
		pending.UnreadCount = previous.UnreadCount
		pending.LastMessageCreateUnixMilli = previous.LastMessageCreateUnixMilli
		pending.Source = previous.Source
	}
	return e.store.PutPendingDefaultGroupMention(key, pending)
}

func (e *Engine) defaultUnreadGroupMention(ctx context.Context, adapter *dingtalkdws.Adapter, conv platformapi.ActiveConversation) (platformapi.ActiveConversation, bool, error) {
	if conv.LastMessage.ID != "" || conv.LastMessage.Content != "" {
		if e.defaultGroupMentionMatches(conv) {
			return conv, true, nil
		}
	}
	msgs, err := adapter.UnreadGroupMessages(ctx, conv, conv.UnreadCount)
	if err != nil {
		return platformapi.ActiveConversation{}, false, err
	}
	var matched platformapi.Message
	for _, msg := range msgs {
		if e.matchesTriggerKeyword(dingconfig.SubscriptionConfig{TriggerKeywords: []string{"{me}"}}, msg) {
			matched = msg
		}
	}
	if matched.ID == "" && matched.Content == "" {
		return platformapi.ActiveConversation{}, false, nil
	}
	conv.LastMessage = matched
	return conv, true, nil
}

type defaultSubscriptionCandidate struct {
	sub dingconfig.SubscriptionConfig
	msg platformapi.Message
}

func (e *Engine) ingestDefaultSubscriptionLastMessages(ctx context.Context, candidates []defaultSubscriptionCandidate) error {
	for _, c := range candidates {
		msg := c.msg
		if msg.ID == "" {
			continue
		}
		// Dispatch fence: the candidate came from the cycle snapshot. A
		// concurrent save may have removed or disabled the subscription before
		// its last message produces agent side effects.
		liveSub, live := e.subscription(c.sub.ID)
		if !live || !liveSub.IsEnabled() || !e.store.SubscriptionCleanupAllowsMessage(liveSub.ID, msg) {
			continue
		}
		if msg.ConversationID == "" && liveSub.Source.Type == "group" {
			msg.ConversationID = liveSub.Source.Target
		}
		msg = e.markSelfMessage(msg)
		if _, err := e.ingestLivePage(ctx, liveSub, liveMessagePage{
			archive: []platformapi.Message{msg}, inputs: []profileIngestMessage{{message: msg}}, defaultLast: true,
		}); err != nil {
			return fmt.Errorf("persist default message for subscription %q: %w", liveSub.ID, err)
		}
	}
	return nil
}

func isRetryableDefaultSubscription(sub dingconfig.SubscriptionConfig, kind string) bool {
	return sub.CreatedBy == dingconfig.DefaultSubscriptionCreatedBy &&
		sub.DefaultSubscriptionKind == kind &&
		sub.IsEnabled()
}

func (e *Engine) defaultSubscriptionRuleForConversation(cycle *pollCycle, conv platformapi.ActiveConversation) (dingconfig.DefaultSubscriptionRule, string, bool) {
	switch conv.Source.Type {
	case "user":
		rule := cycle.cfg.Runtime.DefaultSubscriptions.Direct
		if !rule.Enabled {
			return dingconfig.DefaultSubscriptionRule{}, "", false
		}
		return rule, dingconfig.DefaultSubscriptionKindDirect, true
	case "group":
		rule := cycle.cfg.Runtime.DefaultSubscriptions.GroupMentions
		if !rule.Enabled || !e.defaultGroupMentionMatches(conv) {
			return dingconfig.DefaultSubscriptionRule{}, "", false
		}
		return rule, dingconfig.DefaultSubscriptionKindGroupMentions, true
	default:
		return dingconfig.DefaultSubscriptionRule{}, "", false
	}
}

func (e *Engine) defaultGroupMentionMatches(conv platformapi.ActiveConversation) bool {
	selfInfo := e.selfInfoForProfile(conv.Source.Profile)
	if selfInfo == nil || strings.TrimSpace(selfInfo.Name) == "" {
		return false
	}
	msg := conv.LastMessage
	if msg.Content == "" {
		return false
	}
	if msg.Profile == "" {
		msg.Profile = conv.Source.Profile
	}
	return e.matchesTriggerKeyword(dingconfig.SubscriptionConfig{TriggerKeywords: []string{"{me}"}}, msg)
}

// applyDefaultRuleToSubscription 把默认规则的触发条件和发送策略记到新建的对话配置上。
// 对话的消息实际按接管 CC 处理（它同样照默认规则建，见 ensureConversationCC）；这里记一份，
// 是让只读对话配置本身的地方（发现、Talk、没接 Stand 树的运行方式）看到一致的值。
func applyDefaultRuleToSubscription(sub *dingconfig.SubscriptionConfig, rule dingconfig.DefaultSubscriptionRule) {
	when := rule.When.Clone()
	sub.TriggerScope = when.TriggerScope
	sub.TriggerKeywords = when.TriggerKeywords
	sub.TriggerMatch = when.TriggerMatch
	sub.ReactionEmoji = when.ReactionEmoji
	sub.SendPolicy = firstNonEmpty(rule.Boundary.SendPolicy, dingconfig.SendPolicyApproval)
}

func autoSubscriptionName(conv platformapi.ActiveConversation) string {
	name := strings.TrimSpace(conv.Title)
	if name == "" {
		if conv.Source.Type == "group" {
			name = conv.Source.Target
		} else if conv.Source.TargetOpenID != "" {
			name = conv.Source.TargetOpenID
		} else {
			name = conv.Source.Target
		}
	}
	if name == "" {
		name = "活跃对话"
	}
	return name
}

func pollCursorForMessage(msg platformapi.Message) PollCursor {
	if msg.CreateTimeUnixMilli <= 0 || msg.ID == "" {
		return PollCursor{}
	}
	return PollCursor{TimestampUnixMilli: msg.CreateTimeUnixMilli, MessageID: msg.ID}
}

// syncMessages 增量拉取消息并持久化到本地仓库。conversation scan
// coverage 存在时以它为起点，避免较新的本地 sync_cursor 掩盖尚未连续
// 扫描的区间；查看历史只更新本地缓存，不得推进 coverage。
// 两者都为 0 时首次同步最近 24 小时。
func (e *Engine) syncMessages(ctx context.Context, sub dingconfig.SubscriptionConfig, adapter platformapi.Transport, now time.Time, opts downloadOpts) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	cursor := e.store.SyncCursor(sub.ID)
	if coverage := e.store.ConversationScanCursor(sub.ID); coverage > 0 {
		cursor = coverage
	}
	if cursor == 0 {
		cursor = now.Add(-24 * time.Hour).UnixMilli()
	}
	msgs, err := platformHistory(ctx, adapter, sub.Source, time.UnixMilli(cursor), now, 500)
	if err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(msgs) == 0 {
		return 0, nil
	}
	cleanupCutoff := e.store.SubscriptionCleanupCutoff(sub.ID)
	msgs = slices.DeleteFunc(msgs, func(msg platformapi.Message) bool {
		return !cleanupMessageAllowed(cleanupCutoff, msg)
	})
	for i := range msgs {
		msgs[i].Platform = sub.Platform
	}
	e.markSelfMessages(msgs)
	for _, msg := range msgs {
		e.bindOutboundMessage(sub, msg)
	}
	echoFilter := e.outboundEchoFilterFor(sub, dingconfig.EchoGuardWindow, true, e.runtimeConfigSnapshot())
	if !echoFilter.empty() {
		filtered := msgs[:0]
		for _, m := range msgs {
			if leg := echoFilter.matchLeg(m); leg != outboundEchoLegNone {
				e.logSuppressedEcho(sub.ID, m, leg, "sync")
				continue
			}
			filtered = append(filtered, m)
		}
		msgs = filtered
	}
	if len(msgs) == 0 {
		return 0, nil
	}
	e.prepareMessagesAttachmentsOpts(ctx, sub, adapter, msgs, opts)
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var n int
	err = e.withCurrentArchive(sub, func() error {
		var writeErr error
		n, writeErr = e.store.PersistMessages(sub.ID, msgs, latestMessageTime(msgs).UnixMilli())
		return writeErr
	})
	if err != nil {
		return 0, fmt.Errorf("persist subscription messages: %w", err)
	}
	if n > 0 {
		e.emit("messages_synced", map[string]any{
			"subscription_id": sub.ID,
			"count":           n,
		})
	}
	return n, nil
}

func (e *Engine) SyncSubscriptionMessages(ctx context.Context, subID string) (int, error) {
	sub, ok := e.subscription(subID)
	if !ok {
		return 0, fmt.Errorf("subscription %q not found", subID)
	}
	adapter := e.platformFor(sub.Platform)
	if adapter == nil {
		return 0, fmt.Errorf("platform %q not available", sub.Platform)
	}
	return e.syncMessages(ctx, sub, adapter, time.Now(), downloadOpts{dataDir: e.runtimeConfigSnapshot().DataDir})
}

// EnsureSync 确保指定订阅的消息已同步到本地。
// 若本地已有数据则跳过，否则触发一次同步。用于首次查看时的懒加载。
func (e *Engine) EnsureSync(ctx context.Context, sub dingconfig.SubscriptionConfig) *DWSAvailabilityIssue {
	// 启用订阅由后台 PollOnce 持续同步；已有本地消息时避免打开页面额外打 DWS。
	// 暂停订阅不参与后台轮询，但用户主动打开时允许显式懒同步一次。
	if sub.IsEnabled() && e.store.HasMessages(sub.ID) {
		return nil
	}
	adapter := e.platformFor(sub.Platform)
	if adapter == nil {
		return &DWSAvailabilityIssue{
			Kind:    "platform_unavailable",
			Message: fmt.Sprintf("platform %q not available", sub.Platform),
			Hint:    "订阅配置的平台不可用。",
		}
	}
	// On-demand lazy-load (first view): not on the poll critical path, so fetch
	// media unlimited.
	_, err := e.syncMessages(ctx, sub, adapter, time.Now(), downloadOpts{dataDir: e.runtimeConfigSnapshot().DataDir})
	return classifyDWSAvailabilityError(err)
}

// ProcessInbox 兼容入口（reprocess 等调用）；等价于 ProcessRound。
func (e *Engine) ProcessInbox(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID string) error {
	return e.ProcessRound(ctx, sub, itemID)
}

// ProcessRound 处理一个轮次：将消息发送给 proxy agent。所有正常 user/group
// Proxy 都通过统一 Turn Context 使用 reply/act/ignore/execute。
func (e *Engine) ProcessRound(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID string) error {
	w := e.workerForItem(sub, itemID)
	if !w.beginRound(itemID) {
		return nil
	}
	defer w.endRound(itemID)
	return e.runClaimedRound(ctx, sub, w, itemID)
}

// runClaimedRound executes one newly claimed round. It is also the entry point
// for items promoted from the worker waiting queue, so per-round state must be
// reset here rather than only in ProcessRound. The internal steer loop stays
// below this boundary and therefore preserves a reaction within the same round.
func (e *Engine) runClaimedRound(ctx context.Context, sub dingconfig.SubscriptionConfig, w *subWorker, itemID string) error {
	if e.roundPanicForTest != nil && e.roundPanicForTest(itemID) {
		panic(fmt.Sprintf("injected round worker panic for item %s", itemID))
	}
	// ReactionSentAt is scoped to one claimed ProcessRound invocation. Keep it
	// across steer/interrupt re-entry inside runClaimedRound, but do not let a
	// successful reaction from an older failed/reprocessed turn silently close a
	// new turn as sent.
	interruptedBeforeStart := false
	item, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if i.UserInterrupted {
			interruptedBeforeStart = true
			return
		}
		i.ReactionSentAt = nil
	})
	if err != nil {
		return fmt.Errorf("reset reaction completion marker: %w", err)
	}
	if interruptedBeforeStart {
		return nil
	}
	e.pollMu.RLock()
	policyErr := e.subscriptionMessagePolicy(item)
	e.pollMu.RUnlock()
	if errors.Is(policyErr, errContinuationClosed) {
		e.updateItem(itemID, func(i *InboxItem) {
			if !isTerminalStatus(i.Status) {
				i.Status, i.UpdatedAt = StatusIgnored, time.Now()
				i.Decision = &Decision{Action: "ignore", Reasoning: "这次委托已经回传，停止重复处理"}
			}
		})
		return nil
	}
	if policyErr != nil {
		e.updateItem(itemID, func(i *InboxItem) {
			if !isTerminalStatus(i.Status) {
				i.Status = StatusDraft
				i.Error = policyErr.Error()
			}
		})
		return policyErr
	}
	switch takeover, state, reason := e.beginCCRound(sub.ID, itemID); state {
	case ccRoundBlocked:
		e.blockCCRound(itemID, reason)
		return nil
	case ccRoundActive:
		defer e.finishCCRound(sub, takeover, itemID)
	}
	e.emit("inbox_updated", item)
	defer func() {
		// The round claim itself is released by the caller (worker goroutine or
		// ProcessRound) so a panic unwinding through this function cannot wedge
		// the subscription (issue #696084).
		// Guard: execution 回调可能在轮次退出和 endRound 之间把 status 设回
		// processing（其 scheduleProxyReprocess 因 beginRound 失败而无法调度）。
		// 仅当 execution 结果已到达但无人调度时干预；execution 仍在跑
		// （ExecutionResult 为空）时属于正常等待，不干预。
		item := e.store.Item(itemID)
		execStillRunning := item != nil && item.AsyncExec
		if item != nil && item.Status == StatusProcessing && !execStillRunning && !continuedTurnWaiting(item) {
			_, _ = e.store.MutateItem(itemID, func(i *InboxItem) {
				if i.Status != StatusProcessing {
					return
				}
				if i.ReplyDraft != "" || i.ExecutionResult != "" || len(i.ExecResults) > 0 || len(i.ExecutionProgress) > 0 {
					restoreReplyAfterInterruption(i, "追问中断，已保留原汇报")
				} else {
					i.Status = StatusFailed
					i.Error = "轮次退出但状态未推进"
				}
				i.UpdatedAt = time.Now()
			})
		}
	}()

	// 待本人查看的定时汇报也存放在 ReplyDraft。记住本次是否在追问旧汇报，
	// 收到新正文前保留原文，不在开轮时清空它。
	pendingTimerReport := item.isTimer() && item.Status == StatusPendingReply && len(item.Instructions) > item.DeliveredInstrCount
	terminalPlanReminderPending := false
	providerInterruptedTurnRetries := 0
	toolFailureRecoveries := 0
	toolFailureError := ""
	recoveryAttempt := 0
	var recoveryRuntime *agentRuntime
	for {
		w.adoptPending(itemID)
		item := e.store.Item(itemID)
		if item == nil {
			return fmt.Errorf("inbox item %q not found", itemID)
		}
		if isTerminalStatus(item.Status) {
			return nil
		}
		interruptedBeforeActivation := false
		_, err := e.store.MutateItem(itemID, func(i *InboxItem) {
			if i.UserInterrupted {
				interruptedBeforeActivation = true
				return
			}
			i.Status = StatusProcessing
			i.Error = ""
			i.AsyncExec = len(i.ActiveExecIDs) > 0
			i.UpdatedAt = time.Now()
		})
		if err != nil {
			return fmt.Errorf("activate claimed round: %w", err)
		}
		if interruptedBeforeActivation {
			return nil
		}

		turnSub := sub
		if liveSub, ok := e.subscriptionForItem(item); ok {
			turnSub = liveSub
		}
		promptSub := e.effectiveProxyPromptSubscription(turnSub)
		allMessages := item.AllMessages()
		var (
			prompt                    string
			newMsgs                   []platformapi.Message
			deliveredMsgs             int
			deliveredInstrs           int
			deliveredExecResults      int
			deliveredExecProgress     int
			deliveredLegacyExecResult bool
		)
		hasUndeliveredInput := len(allMessages) > item.DeliveredMsgCount ||
			len(item.Instructions) > item.DeliveredInstrCount ||
			hasUndeliveredExecutionInput(item)
		terminalPlanReminderTurn := terminalPlanReminderPending && !hasUndeliveredInput
		recoveryTurn := recoveryAttempt > 0
		if terminalPlanReminderTurn {
			terminalPlanReminderPending = false
			recoveryTurn = false
			recoveryAttempt = 0
			recoveryRuntime = nil
			prompt = terminalPlanMissingReminderPrompt(promptSub)
		} else if recoveryTurn && !hasUndeliveredInput {
			prompt = buildToolFailureRecoveryPrompt(recoveryAttempt, promptSub)
			recoveryAttempt = 0
		} else {
			if recoveryTurn && hasUndeliveredInput {
				// A real human/execution input supersedes the internal recovery
				// continuation. Its outcome must not inherit the earlier tool error.
				toolFailureRecoveries = 0
				toolFailureError = ""
			}
			recoveryTurn = false
			recoveryAttempt = 0
			recoveryRuntime = nil
			missionContext := e.missionTurnContext(sub.ID, item)

			item = e.store.ItemSnapshot(item.ID)
			recentOutbound := e.recentOutbound(sub.ID, recentOutboundPromptLimit)
			if item != nil && item.ChatSession != "" {
				recentOutbound = nil // Stand 对话不带「我自己」对话里发过的消息
			}
			prompt = buildIncomingUserMessageWithMission(
				promptSub,
				item,
				missionContext,
				recentOutbound,
			)
			if prompt == "" {
				// 没有未投递的消息或引导。上面已把状态翻成 processing，这里必须
				// 把它落回非 processing 状态，否则 item 会永久卡在"处理中"。
				_, _ = e.store.MutateItem(itemID, func(i *InboxItem) {
					if i.Status != StatusProcessing {
						return
					}
					if i.TerminalPlanReminderCount >= terminalPlanMissingReminderLimit && hasDeliveredExecutionOutput(i) {
						i.Status = StatusFailed
						i.Error = "terminal_plan_missing: execution result was delivered but no terminal plan was submitted"
					} else if i.ReplyDraft != "" {
						restoreReplyAfterInterruption(i, "")
					} else {
						i.Status = StatusFailed
						i.Error = "没有待处理的新消息（可能已在上一轮投递），可点击重跑"
					}
					i.UpdatedAt = time.Now()
				})
				return nil
			}

			// 记录本次投递了多少消息/引导/执行结果，turn 结束后统一推进游标。
			newMsgs = allMessages[item.DeliveredMsgCount:]
			deliveredMsgs = len(allMessages) - item.DeliveredMsgCount
			deliveredInstrs = len(item.Instructions) - item.DeliveredInstrCount
			deliveredExecResults = len(item.ExecResults) - item.DeliveredExecResultCount
			deliveredExecProgress = len(item.ExecutionProgress) - item.DeliveredExecProgressCount
			deliveredLegacyExecResult = item.ExecutionResult != "" && !item.DeliveredExecutionResult
		}

		e.updateItem(itemID, func(i *InboxItem) {
			i.RoundEventOffset = len(i.Events)
		})

		w.setActiveProxy(itemID, item.CurrentRevision(), len(allMessages), len(item.Instructions), len(item.ExecResults))
		// Covers an interrupt persisted after the claim/status transition but
		// before activeProxy became visible. Once activeProxy is visible, later
		// interrupts also cancel the runtime through InterruptItem.
		if latest := e.store.ItemSnapshot(itemID); latest == nil || latest.UserInterrupted {
			w.clearActiveProxy(itemID)
			return nil
		}
		images := imageAttachmentsFromMessages(newMsgs)
		if !recoveryTurn {
			images = append(images, imageAttachmentsFromInstructions(item.Instructions[item.DeliveredInstrCount:])...)
		}
		var agentText string
		var turnRuntime *agentRuntime
		if recoveryTurn {
			// A failed ToolResult already belongs to the live session context.
			// Re-enter the exact runtime that produced it without consulting the
			// refreshed runtime spec. A concurrent config edit is applied only
			// after this bounded continuation reaches its safe boundary.
			turnRuntime = recoveryRuntime
			agentText, err = e.runAgentTurnOnRuntime(ctx, promptSub, itemID, "proxy", prompt, images, recoveryRuntime, true)
			recoveryRuntime = nil
		} else {
			// 用带 auto-rotation 的 wrapper 而非直接 runAgentTurn:proxy session 才享受
			// session 自动轮转,execution 场景仍走原 runAgentTurn(line 2133)。
			agentText, turnRuntime, err = e.runAgentTurnWithAutoRotateTracked(ctx, promptSub, itemID, "proxy", prompt, images)
		}
		msgEnd, instrEnd, execResultEnd, activeDeliveryOK := w.activeDeliveryEnds(itemID)
		w.clearActiveProxy(itemID)
		failClosedDeliveryUnknown := err == nil && strings.TrimSpace(agentText) == "" &&
			currentProxyRoundHasDeliveryUnknown(e.store.ItemSnapshot(itemID))

		// 消息/引导在 Send 成功后即视为已进入持久 session，中断重入时不重复投递。
		// 该前提只对有状态且中断后上下文仍可达的 session 成立；对「被杀即失忆」的
		// session（tainted 或 StatelessTurns），中断分支会跳过投递游标推进，让被中断轮
		// 的输入以 new:true 重投（见下方中断分支与 docs/stateless-agent-turn-context.md）。
		// Execution callback 是该 round 的唯一可操作载荷：被中断时保留游标，
		// 直到 proxy 完成一次 turn 才确认消费，避免重入后落成空 prompt。
		// 若送达前就失败（errNotDelivered，如 StartSession/Send 失败），所有游标均保留。
		if err == nil {
			if !failClosedDeliveryUnknown {
				if activeDeliveryOK {
					e.markDeliveredThrough(itemID, msgEnd, instrEnd, execResultEnd)
				}
				if deliveredExecProgress > 0 || deliveredLegacyExecResult {
					e.advanceDeliveredCursors(itemID, 0, 0, 0, deliveredExecProgress, deliveredLegacyExecResult)
				}
			}
		} else if errors.Is(err, errTurnInterrupted) && !errors.Is(err, errNotDelivered) && activeDeliveryOK {
			// Send already succeeded. An automatic re-entry must
			// fence the old message/instruction delta before projecting the next
			// revision; otherwise old input can be mistaken for new input. Explicit
			// user interruption keeps its historical reset/reprocess semantics.
			//
			// EXCEPTION (specs/epic-fixed-hermes-proxy.md T2): when the killed
			// turn's context is UNREACHABLE for the replacement turn, skip the
			// advance so the interrupted round's still-unanswered input is
			// redelivered as new:true — restoring the replacement turn to the
			// information state of a completely fresh turn. The predicate answers
			// "can the replacement turn still see what the killed turn was
			// given", NOT "is the agent stateless" — see
			// agentRuntime.killedTurnContextUnreachable.
			//
			// Skipping the whole call is safe: markDeliveredInputThrough's
			// revision fence is a no-drop guard, so "never advance here" equals
			// "the guard rejects". The replacement turn receives the same input delta.

			if turnRuntime == nil || !turnRuntime.killedTurnContextUnreachable() {
				e.markDeliveredInputThrough(itemID, item.CurrentRevision(), msgEnd, instrEnd)
			}
		} else if !errors.Is(err, errNotDelivered) && !errors.Is(err, errTurnInterrupted) {
			execResultCount := deliveredExecResults
			legacyExecResult := deliveredLegacyExecResult
			if errors.Is(err, errTurnInterrupted) {
				execResultCount = 0
				legacyExecResult = false
			}
			progressCount := deliveredExecProgress
			if errors.Is(err, errTurnInterrupted) {
				progressCount = 0
			}
			if deliveredMsgs > 0 || deliveredInstrs > 0 || execResultCount > 0 || progressCount > 0 || legacyExecResult {
				e.advanceDeliveredCursors(itemID, deliveredMsgs, deliveredInstrs, execResultCount, progressCount, legacyExecResult)
			}
		}

		if errors.Is(err, errTurnInterrupted) {
			item = e.store.Item(itemID)
			if item == nil {
				return nil
			}
			// 用户主动中断：无条件停住等待用户操作，不自动重入。
			// 不依赖 status 判断——agent 可能在中断信号到达前又改了 status
			//（如调 execute 置回 processing），UserInterrupted 标记不受影响。
			if item.UserInterrupted || item.Status == StatusDraft {
				if !isTerminalStatus(item.Status) && item.Status != StatusDraft {
					e.updateItem(itemID, func(i *InboxItem) {
						i.Status = StatusDraft
						i.UpdatedAt = time.Now()
					})
				}
				e.appendSessionSummary(sub.ID, itemID)
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if terminalPlanReminderTurn {
				return e.fail(itemID, fmt.Errorf("terminal_plan_missing: reminder turn was interrupted before a terminal plan was submitted"))
			}
			if errors.Is(err, errTurnSuperseded) && item.SupersededControlReentryCount > supersededControlReentryLimit {
				return e.fail(itemID, fmt.Errorf("stale turn superseded more than %d consecutive retries", supersededControlReentryLimit))
			}
			if errors.Is(err, errProviderTurnInterrupted) {
				providerInterruptedTurnRetries++
				if providerInterruptedTurnRetries > interruptedTurnRetryLimit {
					return e.fail(itemID, fmt.Errorf("agent turn interrupted more than %d consecutive retries", interruptedTurnRetryLimit))
				}
			}
			e.appendSessionSummary(sub.ID, itemID)
			continue
		}
		if err != nil {
			finalErr := e.fail(itemID, err)
			if !errors.Is(err, errNotDelivered) {
				e.appendSessionSummary(sub.ID, itemID)
			}
			return finalErr
		}
		providerInterruptedTurnRetries = 0
		if item.SupersededControlReentryCount > 0 {
			if _, resetErr := e.store.MutateItem(itemID, func(i *InboxItem) {
				i.SupersededControlReentryCount = 0
			}); resetErr != nil {
				return e.fail(itemID, fmt.Errorf("reset stale control re-entry count: %w", resetErr))
			}
		}

		// Agent action fallback and status normalization must finish before the
		// summary reads Store. The nested function guarantees one canonical
		// post-turn summary for both return and re-entry paths.
		continueRound, finalErr := func() (bool, error) {
			defer e.appendSessionSummary(sub.ID, itemID)

			item = e.store.Item(itemID)
			if item == nil || isTerminalStatus(item.Status) || item.Status != StatusProcessing {
				return false, nil
			}
			if continuedTurnWaiting(item) {
				if continuedTurnHasUndeliveredInputs(item) {
					return true, nil
				}
				// 定时通道不会收到后续群消息。进度已送达且没有执行在途时收尾，避免阻塞下次到期。
				if item.isTimer() && !item.AsyncExec && len(item.ActiveExecIDs) == 0 {
					err := e.closeContinuedTurn(ctx, sub, itemID, "", item.CurrentRevision(), item.ActionPlan.PlanID)
					if err != nil && continuedTurnHasUndeliveredInputs(e.store.ItemSnapshot(itemID)) {
						return true, nil // 收尾前又收到本人追问。
					}
					return false, err
				}
				return false, nil
			}
			// execute 在当前 proxy turn 期间或之后完成且尚未投递：优先重入投递。
			// 必须在 ReplyDraft 分支之前检查，否则上一轮 proxy 产生的 draft
			// 会导致 return nil，新到的 execution 结果永远不被投递。
			if item.ExecutionResult != "" && !item.DeliveredExecutionResult {
				return true, nil
			}
			// 轮次重入但已有草稿（如审批等待期间被重跑）：保留草稿，不报失败。
			// 仅当草稿尚未发送时才保留——auto/always 下 proxy 先 reply（已 Sent，
			// SentAt 非空）再 execute 的场景，ReplyDraft 是历史发送内容而非待审批
			// 草稿，若在此阻断会让 execution 完成后永远卡在 draft、待审批条目不消失。
			timerReport := item.isTimer() && strings.TrimSpace(agentText) != ""
			// 追问时即使模型只发起异步执行，旧私报也不能转成待审批草稿。
			if item.ReplyDraft != "" && item.SentAt == nil && (!pendingTimerReport || item.ActionPlan != nil) {
				e.updateItem(itemID, func(i *InboxItem) {
					if i.Status != StatusProcessing {
						return
					}
					i.Status = StatusDraft
				})
				return false, nil
			}
			// AsyncExec 在每次 proxy turn 开始前会清零；这里为 true 表示本轮刚发起的
			// execution 仍在运行。已经投递过的旧 ExecResults/ExecutionResult 不代表
			// 本次执行已完成。approval 下未发送的 ReplyDraft 仍按上面的既有语义保留。
			if item.AsyncExec {
				return false, nil
			}
			if terminalPlanReminderTurn && !timerReport {
				return false, e.fail(itemID, fmt.Errorf("terminal_plan_missing: execution result was delivered but no terminal plan was submitted after one reminder"))
			}
			// 异步 execution 可能还在跑：立即让出，不在 proxy 轮次里等待。
			// 外部执行（execute --detach）的结果通过 CompleteExternalExecute
			// 与 origin 终态原子持久化为独立结果 Round，再由 mailbox 串行处理。
			// 旧 InternalExecute goroutine 仍通过 ExecutionResult 字段写回。
			// execute 结果已经投递给 proxy，但 proxy 未调 reply：标记为 draft 等待人工操作。
			// ReplyDraft 不从 ExecutionResult 填充——只有 proxy 主动调 CLI 才能设草稿。
			//
			// 关键：detach 执行结果落在 ExecResults 数组，旧 InternalExecute 走
			// ExecutionResult 字符串。两者都要覆盖，否则 detach 结果已到达却因
			// 后续纯文本兜底被错误处理（如 proxy 只输出 NO_REPLY），导致辛苦
			// 排查出的结论被静默丢掉或误入待审批。
			//
			// deliveredExecResults > 0：本轮刚把执行结果投递给了 proxy（此时游标
			// 已推进，ExecResults 快照与 DeliveredExecResultCount 相等，故必须用
			// 本轮投递量判断，不能只看未投递残余）。
			hasExecOutput := item.ExecutionResult != "" ||
				len(item.ExecResults) > item.DeliveredExecResultCount ||
				deliveredExecResults > 0 ||
				len(item.ExecutionProgress) > item.DeliveredExecProgressCount ||
				deliveredExecProgress > 0
			// 定时 CC 处理执行结果或进度时可直接向本人汇报。正文仍须经过下方的
			// 错误和动作检查，再由 markPendingReply 落库，不产生外发动作。
			if hasExecOutput && !timerReport {
				if terminalPlanReminderPending {
					return true, nil
				}
				if e.claimTerminalPlanMissingReminder(itemID) {
					terminalPlanReminderPending = true
					return true, nil
				}
				return false, e.fail(itemID, fmt.Errorf("terminal_plan_missing: execution result was delivered but no terminal plan was submitted"))
			}
			// Keep a deliberately narrow quarantine for known raw provider error
			// envelopes emitted by older CLIs. Unlike the removed compatibility
			// scan, this only accepts a short single-line response beginning with
			// an exact provider failure prefix; diagnostics that merely mention
			// the same words remain ordinary pending replies.
			if isRawProviderFailureEnvelope(agentText) {
				return false, e.fail(itemID, fmt.Errorf("%s", strings.TrimSpace(agentText)))
			}
			// A successful explicit reaction is already an externally visible
			// response. Keep the round open during the turn so reply/execute/ignore
			// can win, then close reaction-only turns as sent instead of reporting
			// "no action" or exposing harmless agent text as pending_reply.
			finalizedReaction, err := e.finalizeReactionOnly(ctx, promptSub, itemID)
			if err != nil {
				return false, e.fail(itemID, err)
			}
			if finalizedReaction {
				return false, nil
			}
			// NO_REPLY/无需回复 只是旧文本约定；现在动作必须通过 Bash 调
			// cc-stand ignore/reply/execute 完成，不能由后端兜底解释文本。
			if looksLikeNoReply(agentText) {
				e.markPendingReply(itemID, agentText)
				return false, nil
			}
			// proxy 输出了文本但未调 CLI：标记为 pending_reply，同时存入 ReplyDraft
			// 以便用户点"转草稿"后可直接编辑发送。
			if strings.TrimSpace(agentText) != "" {
				e.markPendingReply(itemID, agentText)
				return false, nil
			}
			if failClosedDeliveryUnknown {
				// The internal command may already have reached DingTalk. Re-entering
				// the Agent could repeat the external side effect, so keep the input
				// cursors untouched and require explicit user reconciliation.
				return false, e.fail(itemID, errors.New(implicitTurnDeliveryUnknownFailure))
			}
			if eventErr := currentProxyRoundToolFailure(item); eventErr != "" {
				if toolFailureRecoveries < maxToolFailureRecoveryAttempts && !acpRecoverySpent(item) {
					toolFailureRecoveries++
					toolFailureError = eventErr
					recoveryAttempt = toolFailureRecoveries
					recoveryRuntime = turnRuntime
					return true, nil
				}
				// The bounded continuation is exhausted. Surface the normalized
				// tool error already stored in the event audit instead of replacing
				// it with a generic no-output error or an empty pending reply.
				if toolFailureError == "" {
					toolFailureError = eventErr
				}
				return false, e.fail(itemID, errors.New(toolFailureError))
			}
			if toolFailureRecoveries >= maxToolFailureRecoveryAttempts && toolFailureError != "" {
				// The recovery turn may itself end empty without another tool call.
				// Keep the failure that triggered recovery as the authoritative error.
				return false, e.fail(itemID, errors.New(toolFailureError))
			}
			// Done=true only closes the provider turn. Without final text or a
			// durable reply/act/ignore/execute outcome, the user request has no
			// successful terminal result and must remain explicitly retryable.
			return false, e.fail(itemID, errAgentNoTerminalOutput)
		}()
		if finalErr != nil {
			return finalErr
		}
		if continueRound {
			continue
		}
		return nil
	}
}

func hasUndeliveredExecutionInput(item *InboxItem) bool {
	return len(item.ExecResults) > item.DeliveredExecResultCount ||
		len(item.ExecutionProgress) > item.DeliveredExecProgressCount ||
		(item.ExecutionResult != "" && !item.DeliveredExecutionResult)
}

func hasDeliveredExecutionOutput(item *InboxItem) bool {
	return item != nil && ((len(item.ExecResults) > 0 && item.DeliveredExecResultCount >= len(item.ExecResults)) ||
		(len(item.ExecutionProgress) > 0 && item.DeliveredExecProgressCount >= len(item.ExecutionProgress)) ||
		(item.ExecutionResult != "" && item.DeliveredExecutionResult))
}

func (e *Engine) claimTerminalPlanMissingReminder(itemID string) bool {
	claimed := false
	item, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if i.Status != StatusProcessing || acpRecoverySpent(i) || i.TerminalPlanReminderCount >= terminalPlanMissingReminderLimit ||
			i.ReplyDraft != "" || i.ActionPlan != nil || i.Decision != nil {
			return
		}
		i.TerminalPlanReminderCount++
		i.UpdatedAt = time.Now()
		claimed = true
	})
	if err != nil || !claimed {
		return false
	}
	e.emit("inbox_updated", item)
	return true
}

func terminalPlanMissingReminderPrompt(subOpt ...dingconfig.SubscriptionConfig) string {
	var sub dingconfig.SubscriptionConfig
	if len(subOpt) > 0 {
		sub = subOpt[0]
	}
	return buildDirectiveOnlyProxyTurnInput(sub, "terminal_plan_missing", "上一轮已经收到并处理了 execution 结果，但没有提交终态计划。"+
		"不要重复执行任何已完成的命令、工程操作、发送或其他外部副作用，也不要再次调用 execute。"+
		"当前是隐式 Turn Context；不要传 item_id。"+
		"现在只根据当前会话中已有结果，通过 reply / act / ignore 提交一次缺失的最终回复或明确忽略；不要只输出文本。")
}

// AddInstruction 给轮次追加引导。
// 引导注入策略：
//  1. 有 proxy 在跑 → 注入到 activeProxy，打断重入
//  2. 有 execution 在跑 → 注入到 execItem，打断后回 proxy 重新决策
//  3. 原始 item 在 running 中且未完成 → 注入到它，触发 ProcessRound
//  4. 否则 → 开新轮次（创建新 item，引导作为第一条 instruction）
//
// 这样可以避免引导进入已完成的旧 item 导致时间线错位。
func (e *Engine) AddInstruction(ctx context.Context, itemID, content string) error {
	content = strings.TrimSpace(content)
	if content == "" {
		return nil
	}
	item := e.store.Item(itemID)
	if item == nil {
		return fmt.Errorf("inbox item %q not found", itemID)
	}
	sub, ok := e.subscriptionForItem(item)
	if !ok {
		return fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}

	w := e.workerFor(sub)
	now := time.Now()
	event := EventRecord{
		At:      now,
		Role:    "user",
		Type:    agentruntime.EventText,
		Content: "[引导] " + content,
	}

	// Instruction routing, revision mutation and TurnCommit share the
	// subscription mailbox. Once a plan closes an episode, the instruction is
	// born in a new round instead of making the committed plan stale in place.
	w.mu.Lock()
	targetItemID, shouldCreateNew := e.routeInstructionLocked(w, itemID)
	var (
		updated    *InboxItem
		newItem    *InboxItem
		targetRole string
		running    bool
	)
	if !shouldCreateNew {
		var closed bool
		var err error
		updated, err = e.store.MutateItem(targetItemID, func(i *InboxItem) {
			if isTerminalStatus(i.Status) {
				closed = true
				return
			}
			i.Instructions = append(i.Instructions, UserInstruction{At: now, Content: content, OwnerAuthored: true})
			i.Revision = i.CurrentRevision() + 1
			i.UpdatedAt = now
			appendEventRecord(i, event)
		})
		if err != nil {
			w.mu.Unlock()
			return err
		}
		if closed {
			shouldCreateNew = true
			updated = nil
		} else {
			switch {
			case w.activeProxy == targetItemID:
				targetRole = "proxy"
			case w.execItem == targetItemID:
				targetRole = "execution"
			}
			running = w.running[targetItemID]
		}
	}
	if shouldCreateNew {
		newItem = newRoundItem(sub, nil, []UserInstruction{{At: now, Content: content, OwnerAuthored: true}})
		// A guide that races with completion remains a console-origin round. Its
		// plain result is private, but an explicit publish instruction may still
		// produce a Turn decision under the subscription send policy.
		newItem.ConsoleOrigin = true
		e.continueStandChat(newItem, item)
		if err := e.store.UpsertItem(newItem); err != nil {
			w.mu.Unlock()
			return err
		}
		targetItemID = newItem.ID
	}
	w.mu.Unlock()

	if newItem != nil {
		e.emit("inbox_created", newItem)
		go func() {
			rctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err := e.ProcessRound(rctx, sub, newItem.ID); err != nil {
				slog.Error("instruction new round failed", "subscription", sub.ID, "item", newItem.ID, "error", err)
			}
		}()
		return nil
	}

	e.emit("inbox_updated", updated)
	e.emit("user_instruction", map[string]any{"id": targetItemID, "content": content})

	switch targetRole {
	case "proxy":
		e.interruptTurnForItem(sub.ID, "proxy", targetItemID)
	case "execution":
		w.markReenter(targetItemID)
		e.interruptTurnForItem(sub.ID, "execution", targetItemID)
	default:
		if !running {
			go func() {
				rctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if err := e.ProcessRound(rctx, sub, targetItemID); err != nil {
					slog.Error("instruction reprocess failed", "item", targetItemID, "error", err)
				}
			}()
		}
	}
	return nil
}

// routeInstruction 决定引导应该注入到哪个 item，是否需要开新轮次。
// 返回 (targetItemID, shouldCreateNew)
func (e *Engine) routeInstruction(w *subWorker, requestedItemID string) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return e.routeInstructionLocked(w, requestedItemID)
}

func (e *Engine) routeInstructionLocked(w *subWorker, requestedItemID string) (string, bool) {
	// Stand 对话的轮次和「我自己」对话的轮次共用这个 worker：正在跑的那一轮不是同一路的，
	// 引导不往它里面插（见 sameStandChat）。
	requested := e.store.Item(requestedItemID)

	// 1. proxy 在跑的 → 注入到 activeProxy
	if w.activeProxy != "" {
		item := e.store.Item(w.activeProxy)
		if (item == nil || canAdoptPendingInputs(item)) && sameStandChat(requested, item) {
			return w.activeProxy, false
		}
	}

	// 2. execution 在跑的 → 注入到 execItem
	if w.execItem != "" {
		item := e.store.Item(w.execItem)
		if (item == nil || canAdoptPendingInputs(item)) && sameStandChat(requested, item) {
			return w.execItem, false
		}
	}

	// 3. 原始 item 在 running 中且未完成 → 注入到它
	if w.running[requestedItemID] {
		item := e.store.Item(requestedItemID)
		if canAdoptPendingInputs(item) {
			return requestedItemID, false
		}
	}

	// 3.5 pending_reply item → 注入到它（agent 在等用户交互，回复应留在同一轮次）
	if item := e.store.Item(requestedItemID); item != nil && item.Status == StatusPendingReply {
		return requestedItemID, false
	}

	// 3.6 continued subscription item → 注入到它并重新启动同一轮次。
	if item := e.store.Item(requestedItemID); continuedTurnWaiting(item) {
		return requestedItemID, false
	}

	// 4. 否则 → 开新轮次
	return "", true
}

type ProactiveOptions struct {
	ownerCommand        *OwnerCommand
	cc                  *CCRule // 插件触发：轮次归这条 CC
	Source              string
	ScheduleID          string
	ScheduleDescription string
	TriggeredAt         time.Time
	PluginTrigger       *PluginTriggerSource
	DocumentTrigger     *DocumentTriggerSource
}

// openConsoleRound 建一个控制台发起的轮次并开始处理。mark 在落库前给它打上额外的归属
// （来自哪个事件、Stand 对话的会话，见 events.go、stand_chat.go），不需要时传 nil。
// 只由派发器的处理方调用；控制台入口是 StartConsoleInstruction、StartStandChat（见 events.go）。
func (e *Engine) openConsoleRound(sub dingconfig.SubscriptionConfig, content string, attachments []platformapi.Attachment, mark func(*InboxItem)) (*InboxItem, error) {
	now := time.Now()
	item := newRoundItem(sub, nil, []UserInstruction{{At: now, Content: content, OwnerAuthored: true, Attachments: append([]platformapi.Attachment(nil), attachments...)}})
	item.ConsoleOrigin = true
	if mark != nil {
		mark(item)
	}
	if err := e.store.UpsertItem(item); err != nil {
		return nil, err
	}
	// 点名额外 CC 时，原始订阅没有通道。与 workerForItem 一样，按轮次归属找活动任务。
	sub.Lane = itemLane(item)
	// 在发布排队状态、交给 worker 认领前尝试一次。引导事务会复核同路和目标状态，
	// 成功时已广播两轮的更新，失败则保留原轮次照常排队。
	if active := e.activeProxyItemIDForSubscription(processingKey(sub)); active != "" {
		if err := e.SteerQueuedConsoleInstruction(item.ID, active); err == nil {
			return e.store.ItemSnapshot(item.ID), nil
		}
	}
	e.emit("inbox_created", item)
	if e.skipProactiveProcessingForTest {
		return item, nil
	}
	go func() {
		rctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if err := e.ProcessRound(rctx, sub, item.ID); err != nil {
			slog.Error("console instruction round failed", "subscription", sub.ID, "item", item.ID, "error", err)
		}
	}()
	return item, nil
}

// isInstructionOnlyProactiveItem identifies a control-plane owner instruction
// that opened a new round without fabricating a DingTalk message anchor.
func isInstructionOnlyProactiveItem(item *InboxItem) bool {
	return item != nil && len(item.AllMessages()) == 0 && len(item.Instructions) > 0
}

// pluginEventMessagePrefix 是插件触发带来的正文的消息 id 前缀。正文来自日程、待办或外部系统，
// 可能是别人写的：给 Agent 时角色是 plugin_event，不是 owner_instruction，不形成授权。
const pluginEventMessagePrefix = "plugin-event-"

func isPluginEventMessage(message platformapi.Message) bool {
	return strings.HasPrefix(message.ID, pluginEventMessagePrefix)
}

// documentEventMessagePrefix 是文档变化触发带来的正文的消息 id 前缀。
// 变更内容可能来自外部编辑或他人同步：给 Agent 时角色是 document_event，不当作本人指令。
const documentEventMessagePrefix = "document-event-"

func isDocumentEventMessage(message platformapi.Message) bool {
	return strings.HasPrefix(message.ID, documentEventMessagePrefix)
}

// isProactiveItem 判断是否为主动发起的轮次（而非收到的对方消息）：订阅者发起的、插件触发的、或文档变化触发的。
func isProactiveItem(item *InboxItem) bool {
	if item.isTimer() || item != nil && item.SubscriptionMessage != nil {
		return true
	}
	if isInstructionOnlyProactiveItem(item) {
		return true
	}
	for _, message := range item.AllMessages() {
		if strings.HasPrefix(message.ID, "proactive-") || isPluginEventMessage(message) || isDocumentEventMessage(message) {
			return true
		}
	}
	return false
}

// openProactiveRound 建一个主动发起的轮次并开始处理；eventID 是开出它的事件。
// 只由派发器的处理方调用；入口是 StartProactive、submitProactive（见 events.go）。
func (e *Engine) openProactiveRound(sub dingconfig.SubscriptionConfig, content string, opts ProactiveOptions, eventID int64) (*InboxItem, error) {
	if e.talkOwnsSource(sub) {
		return nil, talkError("route_conflict", "该单聊正在原 App 临时会话中处理")
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return nil, fmt.Errorf("proactive content is empty")
	}
	now := time.Now()
	msgID := fmt.Sprintf("proactive-%d", now.UnixNano())
	sender := "你（主动发起）"
	if opts.Source == "schedule" {
		sender = "你（定时任务）"
	}
	if opts.PluginTrigger != nil {
		msgID = fmt.Sprintf("%s%d", pluginEventMessagePrefix, now.UnixNano())
		sender = "插件触发"
	}
	if opts.DocumentTrigger != nil {
		msgID = fmt.Sprintf("%s%d", documentEventMessagePrefix, now.UnixNano())
		sender = "文档变化"
	}
	msg := platformapi.Message{
		ID:            msgID,
		OpenMessageID: msgID,
		Sender:        sender,
		Content:       content,
		CreateTime:    now.Format("2006-01-02 15:04:05"),
	}
	item := newRoundItem(sub, []platformapi.Message{msg}, nil)
	item.EventID = eventID
	if opts.cc != nil {
		item.bindTriggeredCC(opts.cc)
	}
	if opts.ownerCommand != nil {
		command := *opts.ownerCommand
		item.OwnerCommand = &command
	}
	if opts.Source == "schedule" {
		triggeredAt := opts.TriggeredAt
		if triggeredAt.IsZero() {
			triggeredAt = now
		}
		item.Events = append(item.Events, EventRecord{
			At:      triggeredAt,
			Role:    "system",
			Type:    agentruntime.EventText,
			Content: "schedule triggered proactive round",
			Metadata: map[string]any{
				"source":               "schedule",
				"schedule_id":          opts.ScheduleID,
				"schedule_description": opts.ScheduleDescription,
				"triggered_at":         triggeredAt.Format(time.RFC3339),
			},
		})
	}
	if pt := opts.PluginTrigger; pt != nil {
		item.Events = append(item.Events, EventRecord{
			At:      now,
			Role:    "system",
			Type:    agentruntime.EventText,
			Content: "plugin trigger opened proactive round",
			Metadata: map[string]any{
				"source":          "plugin",
				"cc_id":           pt.CCID,
				"plugin_id":       pt.PluginID,
				"trigger_id":      pt.TriggerID,
				"entity_id":       pt.EntityID,
				"entity_title":    pt.EntityTitle,
				"occurrence_time": pt.OccurrenceTime,
			},
		})
	}
	if dt := opts.DocumentTrigger; dt != nil {
		item.Events = append(item.Events, EventRecord{
			At:      now,
			Role:    "system",
			Type:    agentruntime.EventText,
			Content: "document trigger opened proactive round",
			Metadata: map[string]any{
				"source":     "document",
				"cc_id":      dt.CCID,
				"path":       dt.Path,
				"commit_sha": dt.CommitSHA,
				"author":     dt.Author,
				"summary":    dt.Summary,
			},
		})
	}
	if err := e.store.UpsertItem(item); err != nil {
		return nil, err
	}
	e.emit("inbox_created", item)
	if e.skipProactiveProcessingForTest {
		return item, nil
	}
	go func() {
		rctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if err := e.ProcessRound(rctx, sub, item.ID); err != nil {
			slog.Error("proactive round failed", "subscription", sub.ID, "item", item.ID, "error", err)
		}
	}()
	return item, nil
}

// DirectSend 绕过 proxy 决策，但不绕过 Action Plan 的 durable claim。
// 控制台点击本身提供人工授权，plan/attempt 必须先于 DWS 写入落盘。
func (e *Engine) DirectSend(ctx context.Context, subscriptionID, content string, attachments ...platformapi.Attachment) (*InboxItem, error) {
	content = strings.TrimSpace(content)
	if content == "" && len(attachments) == 0 {
		return nil, fmt.Errorf("direct send content is empty")
	}
	sub, ok := e.subscription(subscriptionID)
	if !ok {
		return nil, fmt.Errorf("subscription %q not found", subscriptionID)
	}
	now := time.Now()
	msgID := fmt.Sprintf("direct-%d", now.UnixNano())
	var actions []ActionRequest
	var previous string
	for index, attachment := range attachments {
		data, err := os.ReadFile(attachment.LocalPath)
		if err != nil {
			return nil, fmt.Errorf("read direct image: %w", err)
		}
		digest := sha256.Sum256(data)
		ref := fmt.Sprintf("console-direct-image-%d", index+1)
		action := ActionRequest{Ref: ref, Type: ActionTypeAttachment, MediaType: "file", FilePath: attachment.LocalPath, SHA256: fmt.Sprintf("%x", digest)}
		if previous != "" {
			action.DependsOn = []string{previous}
		}
		actions = append(actions, action)
		previous = ref
	}
	if content != "" {
		action := ActionRequest{Ref: "console-direct-reply", Type: ActionTypeReply, AnchorMessageID: msgID, Content: content}
		if previous != "" {
			action.DependsOn = []string{previous}
		}
		actions = append(actions, action)
	}
	item := &InboxItem{
		ID:             sub.ID + "-d" + strconv.FormatInt(now.UnixNano(), 36),
		SubscriptionID: sub.ID,
		Subscription:   sub.Name,
		Status:         StatusProcessing,
		Direct:         true,
		CreatedAt:      now,
		UpdatedAt:      now,
		Message: platformapi.Message{
			Platform: sub.Platform, Profile: sub.Source.Profile,
			ID:            msgID,
			OpenMessageID: msgID,
			Sender:        "你（直发）",
			IsSelf:        true,
			Content:       content,
			Attachments:   append([]platformapi.Attachment(nil), attachments...),
			CreateTime:    now.Format("2006-01-02 15:04:05"),
		},
		ReplyDraft: content,
		Source:     sub.Source,
		Mode:       sub.Mode,
		SendPolicy: sub.SendPolicy,
	}
	if err := e.store.UpsertItem(item); err != nil {
		return nil, err
	}
	e.emit("inbox_created", item)
	result, err := e.SubmitActionPlan(ctx, item.ID, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: actions}, ActionPlanAuthorization{HumanAuthorized: true, IndependentItem: true})
	if err != nil {
		e.updateItem(item.ID, func(current *InboxItem) {
			if current.ActionPlan == nil {
				current.Status = StatusFailed
				current.Error = "直发预检失败，请核对发送记录"
				current.UpdatedAt = time.Now()
			}
		})
		return e.store.ItemSnapshot(item.ID), fmt.Errorf("direct send action plan: %w", err)
	}
	if result.Status != "sent" {
		return e.store.ItemSnapshot(item.ID), fmt.Errorf("direct send action plan returned %s", result.Status)
	}

	summary := content
	if len(attachments) > 0 {
		summary += fmt.Sprintf(" [已发送 %d 个图片文件附件]", len(attachments))
	}
	e.injectUserActionContext(sub, "", "[订阅者已亲自直发给对方] "+summary, now)
	return e.store.ItemSnapshot(item.ID), nil
}

func (e *Engine) Approve(ctx context.Context, itemID string) error {
	item := e.store.Item(itemID)
	expectedPlanID := ""
	if item != nil && item.ActionPlan != nil {
		expectedPlanID = item.ActionPlan.PlanID
	}
	return e.ApproveExpected(ctx, itemID, expectedPlanID)
}

func (e *Engine) ApproveExpected(ctx context.Context, itemID, expectedPlanID string) error {
	item := e.store.Item(itemID)
	if item == nil {
		return fmt.Errorf("inbox item %q not found", itemID)
	}
	if err := e.checkTalkAccount(ctx, item); err != nil {
		return err
	}
	_, ok := e.actionPlanOwner(item)
	if !ok {
		return fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}
	if item.ActionPlan != nil {
		return e.approveActionPlan(ctx, itemID, expectedPlanID)
	}
	if strings.TrimSpace(item.ReplyDraft) == "" {
		return fmt.Errorf("inbox item %q has no reply draft", itemID)
	}
	return e.replyWithManualActionPlan(ctx, item, item.ReplyDraft, item.ReplyAtOpenIDs, item.ReplyQuote, "console-approve")
}

func (e *Engine) Reply(ctx context.Context, itemID, content string) error {
	content = strings.TrimSpace(content)
	if content == "" {
		return fmt.Errorf("reply content is empty")
	}
	item := e.store.Item(itemID)
	if item == nil {
		return fmt.Errorf("inbox item %q not found", itemID)
	}
	if _, ok := e.subscriptionForItem(item); !ok {
		return fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}
	if item.Status == StatusIgnored {
		return nil
	}
	if isTerminalStatus(item.Status) {
		return fmt.Errorf("inbox item %q is already %s", itemID, item.Status)
	}
	if item.ActionPlan != nil {
		return fmt.Errorf("inbox item %q has a committed action plan; approve or ignore that plan", itemID)
	}
	return e.replyWithManualActionPlan(ctx, item, content, nil, false, "console-reply")
}

func (e *Engine) replyWithManualActionPlan(ctx context.Context, item *InboxItem, content string, atOpenIDs []string, quote bool, ref string) error {
	action := ActionRequest{
		Ref:               ref,
		Type:              ActionTypeReply,
		Content:           content,
		AdditionalOpenIDs: append([]string(nil), atOpenIDs...),
		Quote:             quote,
	}
	if quote {
		action.AnchorMessageID = item.Message.ID
	}
	revision := item.CurrentRevision()
	for attempts := 0; attempts < 2; attempts++ {
		result, err := e.CommitTurn(ctx, item.ID, TurnCommit{
			Revision: revision,
			Outcome:  TurnOutcomeComplete,
			Actions:  []ActionRequest{action},
		}, ActionPlanAuthorization{HumanAuthorized: true})
		if err != nil {
			return fmt.Errorf("manual reply action plan: %w", err)
		}
		if result.Status == "plan_rejected" && actionPlanProblemsContain(result.Errors, "stale_revision") && attempts == 0 {
			revision = result.CurrentRevision
			continue
		}
		switch result.Status {
		case "sent", "already_sent", "already_ignored":
			return nil
		case "plan_rejected":
			return fmt.Errorf("manual reply action plan rejected: %v", result.Errors)
		default:
			return fmt.Errorf("manual reply action plan returned %s", result.Status)
		}
	}
	return fmt.Errorf("manual reply could not acquire the latest turn")
}

func actionPlanProblemsContain(problems []ActionPlanProblem, reason string) bool {
	for _, problem := range problems {
		if problem.Reason == reason {
			return true
		}
	}
	return false
}

func (e *Engine) Ignore(itemID string) error {
	return e.IgnoreContext(context.Background(), itemID)
}

func (e *Engine) IgnoreContext(ctx context.Context, itemID string) error {
	item := e.store.Item(itemID)
	if item == nil {
		return fmt.Errorf("inbox item %q not found", itemID)
	}

	if item.Status == StatusIgnored {
		e.cleanupIgnoredTriggerReactions(ctx, itemID)
		return nil
	}
	if isTerminalStatus(item.Status) {
		return fmt.Errorf("inbox item %q is already %s", itemID, item.Status)
	}
	// pending_reply 是 Agent 给我的小纸条，不是群友发来的待办；
	// 这玩意儿不能一键“无需回复”，不然 badge 和时间线又要开始串味了。
	if item.Status == StatusPendingReply {
		return fmt.Errorf("inbox item %q is an agent message and cannot be marked ignored", itemID)
	}
	sub, ok := e.subscriptionForItem(item)
	if !ok {
		return fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}
	now := time.Now()
	updated := false
	var terminalStatus InboxStatus
	var unsettled bool

	_, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if i.Status == StatusIgnored {
			return
		}
		// 手动清理不能吞掉待核对的结果。正在执行的轮次仍允许显式
		// IgnoreContext 中止后续动作，已发起的动作由原投递路径收尾。
		if (i.Status == StatusDraft || i.Status == StatusFailed) && roundHasUnsettledAttempts(i) {
			unsettled = true
			return
		}
		if isTerminalStatus(i.Status) {
			terminalStatus = i.Status
			return
		}
		if i.Status == StatusPendingReply {
			terminalStatus = i.Status
			return
		}
		i.Status = StatusIgnored
		i.UpdatedAt = now
		updated = true
	})
	if err != nil {
		return err
	}
	if unsettled {
		return fmt.Errorf("inbox item %q has an unsettled delivery; verify the result before ignoring", itemID)
	}
	if terminalStatus == StatusPendingReply {
		return fmt.Errorf("inbox item %q is an agent message and cannot be marked ignored", itemID)
	}
	if terminalStatus != "" {
		return fmt.Errorf("inbox item %q is already %s", itemID, terminalStatus)
	}
	if updated {
		e.emitIgnoredAndCleanupTriggerReactions(ctx, itemID, map[string]any{"id": itemID})
		if item.Status != StatusProcessing || !e.activeProxyWillSummarize(sub.ID, itemID) {
			e.appendSessionSummary(sub.ID, itemID)
		}
		e.injectUserActionContext(sub, itemID, "[订阅者已拒绝/忽略此轮次] "+summarizeItemForInstruction(item), now)
	}
	return nil
}

// InterruptItem 打断指定 inbox item 当前的 agent 执行（等同 Claude Code 的 Esc）。
// 将 item 置为 draft 状态并发送协议级中断信号，ProcessRound 检测到
// draft 状态后退出循环，不再自动重入——用户可以审批/改写/重跑。
func (e *Engine) InterruptItem(itemID string) error {
	item := e.store.Item(itemID)
	if item == nil {
		return fmt.Errorf("inbox item %q not found", itemID)
	}
	if isTerminalStatus(item.Status) {
		return fmt.Errorf("item %q is not currently running", itemID)
	}
	sub, ok := e.subscriptionForItem(item)
	if !ok {
		return fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}

	// Persist the durable marker without waiting for external protocol I/O. The
	// turn mutex is only held long enough to claim the current item-scoped cancel
	// handle; Interrupt itself runs after unlock so a blocked Send cannot delay
	// the human operation.
	rtKey := e.proxyRuntimeKey(sub.ID, itemID)
	e.mu.Lock()
	proxyRT := e.runtimes[rtKey]
	e.mu.Unlock()
	if e.interruptBeforeCommit != nil {
		e.interruptBeforeCommit(itemID)
	}
	markerCommitted := false
	var terminalStatus InboxStatus

	updated, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		// The initial snapshot is advisory only. A send/ignore may have won while
		// this call waited for the Store lock; never downgrade that terminal fact
		// or touch its attempts with a stale interrupt.
		if isTerminalStatus(i.Status) {
			terminalStatus = i.Status
			return
		}
		i.Status = StatusDraft
		i.UserInterrupted = true
		i.AsyncExec = false
		i.ActiveExecIDs = nil
		i.UpdatedAt = time.Now()
		markerCommitted = true
	})
	if err != nil {
		return fmt.Errorf("persist user interrupt: %w", err)
	}
	if !markerCommitted {
		if terminalStatus != "" {
			return fmt.Errorf("item %q is already %s", itemID, terminalStatus)
		}
		return fmt.Errorf("item %q could not be interrupted", itemID)
	}
	if proxyRT != nil {
		if claimed, ok, _ := claimRuntimeInterrupt(proxyRT, itemID, 0, false); ok {
			dispatchClaimedInterrupt(claimed, "human")
		}
	}
	e.emit("inbox_updated", updated)

	e.interruptExternalExecuteProcess(itemID)
	// 只打断属于本 item 的在跑轮次，避免误杀同订阅下其他轮次。
	// item 在 proxy 阶段调 execute 时两个 role 同时归属它，所以两个都断；
	// roleOf 为空说明当前没有它的轮次在跑（标记已设，重入时会停住）。
	if w := e.workerFor(sub); w.roleOf(itemID) != "" {
		e.interruptTurnForItem(sub.ID, "execution", itemID)
	}
	return nil
}

func (e *Engine) InternalReply(ctx context.Context, itemID, content string, forceDraft bool, atOpenIDs []string) (string, error) {
	return e.internalReply(ctx, itemID, content, forceDraft, false, atOpenIDs, false, "", false, 0, false, "")
}

// InternalReplyWithMentions 保留 @原发送者 与显式 @成员的来源差异，
// 使 allow_extended_send 只约束显式成员而不影响原有 --at-sender。
func (e *Engine) InternalReplyWithMentions(ctx context.Context, itemID, content string, forceDraft, atSender bool, explicitAtOpenIDs []string) (string, error) {
	return e.internalReply(ctx, itemID, content, forceDraft, atSender, explicitAtOpenIDs, false, "", false, 0, false, "")
}

// InternalQuotedReply 供 proxy agent 引用原消息回复；按 send_policy 发送或创建草稿。
func (e *Engine) InternalQuotedReply(ctx context.Context, itemID, content string, forceDraft bool) (string, error) {
	return e.internalReply(ctx, itemID, content, forceDraft, false, nil, true, "", false, 0, false, "")
}

// InternalTurnReply is the subscription Turn Context reply protocol. continueTurn
// persists and sends this reply without closing the active proxy round.
func (e *Engine) InternalTurnReply(ctx context.Context, itemID, content string, forceDraft, atSender bool, explicitAtOpenIDs []string, quote bool, messageID string, continueTurn bool) (string, error) {
	return e.internalReply(ctx, itemID, content, forceDraft, atSender, explicitAtOpenIDs, quote, messageID, continueTurn, 0, true, "")
}

// InternalTurnReplyAtRevision applies the revision resolved from the active
// subscription Turn Context. Explicit/debug callers keep using InternalTurnReply.
func (e *Engine) InternalTurnReplyAtRevision(ctx context.Context, itemID, content string, forceDraft, atSender bool, explicitAtOpenIDs []string, quote bool, messageID string, continueTurn bool, expectedRevision int64, reviewBasis ReviewBasis) (string, error) {
	return e.internalReply(ctx, itemID, content, forceDraft, atSender, explicitAtOpenIDs, quote, messageID, continueTurn, expectedRevision, expectedRevision > 0, reviewBasis)
}

// internalReply 供 proxy agent 的 CLI 工具调用：按 send_policy 发送或创建草稿。
// forceDraft=true 时 auto/approval 创建草稿等待人工审批；always 仍直接发送。
// 当 item 已有草稿时，后续调用追加到原草稿，避免同一消息生成多个待审批卡片。
func (e *Engine) internalReply(ctx context.Context, itemID, content string, forceDraft, atSender bool, explicitAtOpenIDs []string, quote bool, messageID string, continueTurn bool, expectedRevision int64, implicitTurn bool, reviewBasis ReviewBasis) (string, error) {
	basis, err := NormalizeReviewBasis(string(reviewBasis))
	if err != nil {
		return "", err
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return "", fmt.Errorf("reply content is empty")
	}
	explicitAtOpenIDs = normalizeOpenIDs(explicitAtOpenIDs)
	explicitQuote := quote
	item := e.store.Item(itemID)
	if item == nil {
		return "", fmt.Errorf("inbox item %q not found", itemID)
	}
	if item.ControlOnly {
		return "", fmt.Errorf("inbox item %q is control_only; Agent replies cannot be sent to DingTalk", itemID)
	}
	if isTerminalStatus(item.Status) {
		return "already_" + string(item.Status), nil
	}
	sub, ok := e.subscriptionForItem(item)
	if !ok {
		return "", fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}
	if implicitTurn && item.UserInterrupted {
		return "", fmt.Errorf("inbox item %q was interrupted; late proxy replies are rejected", itemID)
	}
	if continueTurn {
		if sub.SendPolicy != dingconfig.SendPolicyAuto && sub.SendPolicy != dingconfig.SendPolicyAlways {
			return "", fmt.Errorf("reply --continue requires an auto or always Proxy subscription")
		}
		if forceDraft {
			return "", fmt.Errorf("reply --continue cannot create a draft")
		}
	}
	if err := validateExtendedSend(sub, item, len(explicitAtOpenIDs) > 0); err != nil {
		return "", err
	}
	if err := e.ccActionAllowed(item, ActionTypeReply); err != nil {
		return "", err
	}
	if len(explicitAtOpenIDs) > 0 && sub.Source.Type != "group" {
		return "", fmt.Errorf("explicit mentions require a group subscription")
	}
	if atSender {
		if sub.Source.Type != "group" {
			return "", fmt.Errorf("@ sender requires a group subscription")
		}
	}
	policy := sub.SendPolicy
	if !implicitTurn && (policy == dingconfig.SendPolicyAlways || (!forceDraft && policy == dingconfig.SendPolicyAuto)) {
		// 单聊发送前校验：本人已在触发消息后手动回复，则自动跳过 AI 发送。
		// 保留 ReplyDraft 作为“AI 拟回复但被跳过”的可审计记录。
		// 判定期间会跑一次 DWS poll（有耗时），其间人工 Reply/Ignore/Approve 可能
		// 把 item 推进到终态；因此用原子 Mutate 提交决策，只有确实由本 guard 转成
		// ignored 才返回 skipped，否则尊重既有终态，避免 API 状态/事件与实际相反。
		if sub.ShouldSkipOwnerReplied() && e.ownerRepliedSinceTrigger(ctx, sub, item) {
			var committed bool
			prevStatus := item.Status
			updated, err := e.store.MutateItem(itemID, func(i *InboxItem) {
				if isTerminalStatus(i.Status) {
					return
				}
				prevStatus = i.Status
				i.ReplyDraft = content
				i.Status = StatusIgnored
				i.Decision = &Decision{Action: "ignore", Reasoning: ownerReplySkipReason}
				i.UpdatedAt = time.Now()
				committed = true
			})
			if err != nil {
				return "", err
			}
			if !committed {
				return "already_" + string(updated.Status), nil
			}
			e.appendEvent(itemID, EventRecord{
				At:      time.Now(),
				Role:    "system",
				Type:    agentruntime.EventText,
				Content: "skipped_owner_replied: " + ownerReplySkipReason,
			})
			e.emitIgnoredAndCleanupTriggerReactions(ctx, itemID, map[string]any{"id": itemID, "reason": ownerReplySkipReason})
			if prevStatus != StatusProcessing || !e.activeProxyWillSummarize(sub.ID, itemID) {
				e.appendSessionSummary(sub.ID, itemID)
			}
			return "skipped_owner_replied", nil
		}
	}
	mentions := []string(nil)
	if atSender {
		mentionMessageID := strings.TrimSpace(messageID)
		if implicitTurn && mentionMessageID == "" {
			return "", fmt.Errorf("message_id is required when mentioning a sender in an implicit turn")
		}
		if mentionMessageID == "" {
			mentionMessageID = item.Message.ID
		}
		mentions = []string{mentionMessageID}
	}
	if !implicitTurn && !quote && len(mentions) == 0 && len(explicitAtOpenIDs) == 0 && shouldAutoQuoteExplicitReply(item) {
		quote = true
	}
	anchorMessageID := strings.TrimSpace(messageID)
	if anchorMessageID == "" && !implicitTurn {
		anchorMessageID = item.Message.ID
	}
	if strings.TrimSpace(messageID) != "" {
		if _, err := e.resolveActionMessage(item, anchorMessageID); err != nil {
			return "", err
		}
	}
	if explicitQuote && strings.TrimSpace(messageID) == "" {
		if implicitTurn {
			return "", fmt.Errorf("message_id is required for quoted replies in the current turn")
		}
	}
	replyAction := ActionRequest{
		Ref:                     "reply",
		Type:                    ActionTypeReply,
		AnchorMessageID:         anchorMessageID,
		MentionSenderMessageIDs: mentions,
		AdditionalOpenIDs:       append([]string(nil), explicitAtOpenIDs...),
		Quote:                   quote,
		Content:                 content,
		ReviewBasis:             basis,
	}
	if item.ActionPlan != nil {
		if implicitTurn && (replaceableContinuedActionPlan(item) || continueTurn) {
			revision := item.CurrentRevision()
			if expectedRevision > 0 {
				revision = expectedRevision
			}
			outcome := TurnOutcomeComplete
			if continueTurn {
				outcome = TurnOutcomeContinue
			}
			result, err := e.CommitTurn(ctx, itemID, TurnCommit{
				Revision: revision, Outcome: outcome, ForceDraft: forceDraft, Actions: []ActionRequest{replyAction},
			}, ActionPlanAuthorization{ReplaceContinuedPlan: true})
			if err != nil {
				return "", err
			}
			if result.Status == "plan_rejected" {
				return "", fmt.Errorf("continued reply action plan rejected: %v", result.Errors)
			}
			return e.replyResultStatus(itemID, result.Status), nil
		}
		if implicitTurn {
			return "", fmt.Errorf("current turn already has a non-replaceable action plan")
		}
		return e.appendReplyToActionPlan(ctx, sub, itemID, replyAction, forceDraft)
	}
	revision := item.CurrentRevision()
	if expectedRevision > 0 {
		revision = expectedRevision
	}
	outcome := TurnOutcomeComplete
	if continueTurn {
		outcome = TurnOutcomeContinue
	}
	result, err := e.CommitTurn(ctx, itemID, TurnCommit{
		Revision: revision, Outcome: outcome, ForceDraft: forceDraft, Actions: []ActionRequest{replyAction},
	}, ActionPlanAuthorization{ReplaceContinuedPlan: continueTurn})
	if err != nil {
		return "", err
	}
	if result.Status == "plan_rejected" {
		return "", fmt.Errorf("reply action plan rejected: %v", result.Errors)
	}
	return e.replyResultStatus(itemID, result.Status), nil
}

func (e *Engine) replyResultStatus(itemID, status string) string {
	item := e.store.ItemSnapshot(itemID)
	if item != nil && item.Decision != nil && item.Decision.Action == "ignore" && item.Decision.Reasoning == ownerReplySkipReason {
		return "skipped_owner_replied"
	}
	if status != "ignored" {
		return status
	}
	return "already_ignored"
}

func (e *Engine) closeContinuedTurn(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID, reason string, expectedRevision int64, expectedPlanID string) error {
	w := e.workerForItem(sub, itemID)
	if err := w.lockAfterTriggerReactionAdds(ctx); err != nil {
		return fmt.Errorf("wait for trigger reactions: %w", err)
	}
	adoptedItem, adopted, err := w.adoptPendingForPlanLocked(itemID)
	if err != nil {
		w.mu.Unlock()
		return fmt.Errorf("adopt pending inputs before closing continued turn %q: %w", itemID, err)
	}
	var closed bool
	var staleRevision int64
	var stalePlanID string
	var interrupted bool
	updated, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if expectedRevision > 0 && i.CurrentRevision() != expectedRevision {
			staleRevision = i.CurrentRevision()
			return
		}
		if i.UserInterrupted {
			interrupted = true
			return
		}
		if i.ActionPlan == nil || i.ActionPlan.PlanID != expectedPlanID {
			if i.ActionPlan != nil {
				stalePlanID = i.ActionPlan.PlanID
			}
			return
		}
		if !continuedReplyPlan(i) || isTerminalStatus(i.Status) {
			return
		}
		now := time.Now()
		i.Status = StatusSent
		i.SentAt = latestActionAttemptSentAt(i.ActionAttempts)
		if i.SentAt == nil {
			i.SentAt = &now
		}
		if strings.TrimSpace(reason) != "" {
			i.Decision = &Decision{Action: "ignore", Reasoning: strings.TrimSpace(reason)}
		}
		i.Error = ""
		i.UpdatedAt = now
		closed = true
	})
	w.mu.Unlock()
	if adopted {
		e.emit("inbox_updated", adoptedItem)
	}
	if err != nil {
		return fmt.Errorf("close continued turn %q: %w", itemID, err)
	}
	if staleRevision > 0 {
		if adopted {
			e.interruptTurnForItem(sub.ID, "proxy", itemID)
		}
		return fmt.Errorf("stale_revision: expected %d, current revision is %d", expectedRevision, staleRevision)
	}
	if interrupted {
		return fmt.Errorf("inbox item %q was interrupted; refusing to close its continued turn", itemID)
	}
	if stalePlanID != "" || expectedPlanID != "" && (updated == nil || updated.ActionPlan == nil || updated.ActionPlan.PlanID != expectedPlanID) {
		return fmt.Errorf("stale_plan: expected %q, current plan is %q", expectedPlanID, stalePlanID)
	}
	if !closed {
		return fmt.Errorf("inbox item %q has no fully sent continued plan to close", itemID)
	}
	e.emit("inbox_updated", updated)
	e.cleanupTriggerReactions(ctx, sub, itemID)
	if !e.activeProxyWillSummarize(sub.ID, itemID) {
		e.appendSessionSummary(sub.ID, itemID)
	}
	return nil
}

func latestActionAttemptSentAt(attempts []ActionAttempt) *time.Time {
	var latest *time.Time
	for _, attempt := range attempts {
		if attempt.SentAt != nil && (latest == nil || attempt.SentAt.After(*latest)) {
			value := *attempt.SentAt
			latest = &value
		}
	}
	return latest
}

func continuedTurnWaiting(item *InboxItem) bool {
	return item != nil && item.Status == StatusProcessing && continuedReplyPlan(item)
}

func continuedTurnHasUndeliveredInputs(item *InboxItem) bool {
	return item != nil && (item.DeliveredMsgCount < len(item.AllMessages()) ||
		item.DeliveredInstrCount < len(item.Instructions) ||
		item.isTimer() && hasUndeliveredExecutionInput(item))
}

func (e *Engine) waitingContinuedTurnForSubscription(subscriptionID string) *InboxItem {
	return e.waitingContinuedTurn(subscriptionID, "")
}

func (e *Engine) waitingContinuedTurn(subscriptionID, lane string) *InboxItem {
	var latest *InboxItem
	for _, item := range e.store.ListInboxForSubscriptionFor(subscriptionID, InboxReadPurposeRouting) {
		if !continuedTurnWaiting(item) || item.UserInterrupted || itemLane(item) != lane || blocksAutomaticInput(item) {
			continue
		}
		if latest == nil || item.UpdatedAt.After(latest.UpdatedAt) {
			latest = item
		}
	}
	return latest
}

func shouldAutoQuoteExplicitReply(item *InboxItem) bool {
	if item == nil {
		return false
	}
	if len(item.Messages) >= 6 {
		return true
	}
	if len(item.ExecResults) <= 1 {
		return false
	}
	firstItemID := item.ExecResults[0].ItemID
	for _, result := range item.ExecResults[1:] {
		if result.ItemID != firstItemID {
			return true
		}
	}
	return false
}

func normalizeOpenIDs(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func validateExtendedSend(sub dingconfig.SubscriptionConfig, item *InboxItem, explicitAt bool) error {
	if sub.AllowExtendedSend || (!isProactiveItem(item) && !explicitAt) {
		return nil
	}
	return fmt.Errorf("subscription %q allow_extended_send is disabled", sub.ID)
}

func (e *Engine) InternalReact(ctx context.Context, itemID, emoji string, remove bool) (string, error) {
	return e.InternalReactAtMessage(ctx, itemID, "", emoji, remove)
}

// InternalReactAtMessage adds or removes an emoji on one exact message in the
// current subscription. The empty message ID remains compatible with legacy
// single-message items, but is rejected for multi-message episodes.
func (e *Engine) InternalReactAtMessage(ctx context.Context, itemID, messageID, emoji string, remove bool) (string, error) {
	return e.InternalReactAtMessageRevision(ctx, itemID, messageID, emoji, remove, 0)
}

// InternalReactAtMessageRevision fences an implicitly resolved reaction with
// the revision actually delivered to the Proxy. A zero revision retains the
// explicit compatibility behavior.
func (e *Engine) InternalReactAtMessageRevision(ctx context.Context, itemID, messageID, emoji string, remove bool, expectedRevision int64) (string, error) {
	emoji = strings.TrimSpace(emoji)
	if emoji == "" {
		return "", fmt.Errorf("emoji is empty")
	}
	item := e.store.Item(itemID)
	if item == nil {
		return "", fmt.Errorf("inbox item %q not found", itemID)
	}
	message, err := e.resolveReactionTarget(item, messageID)
	if err != nil {
		return "", err
	}
	if expectedRevision == 0 {
		expectedRevision = item.CurrentRevision()
	}
	actionType := ActionTypeReact
	if remove {
		actionType = ActionTypeUnreact
	}
	// The deprecated reaction endpoints intentionally preserve their historical
	// non-terminal marker so an old Agent can still follow a reaction with one
	// final reply. Normal `act` continuation still goes through TurnCommit and
	// is limited there to exactly one reply action.
	result, err := e.submitActionPlan(ctx, itemID, ActionPlanRequest{
		Revision:     expectedRevision,
		ContinueTurn: true,
		Actions: []ActionRequest{{
			Ref:             "reaction",
			Type:            actionType,
			AnchorMessageID: message.ID,
			Emoji:           emoji,
		}},
	}, ActionPlanAuthorization{
		DeferStaleInterrupt: deferStaleInterruptFromContext(ctx),
		TurnCapability:      proxyTurnCapabilityFromContext(ctx),
	}, false)
	if err != nil {
		return "", err
	}
	if result.Status == "plan_rejected" {
		if actionPlanProblemsContain(result.Errors, "stale_revision") {
			return "", fmt.Errorf("stale_revision: current revision is %d", result.CurrentRevision)
		}
		return "", fmt.Errorf("reaction action plan rejected: %v", result.Errors)
	}
	return legacyReactionStatus(actionType, result.Status), nil
}

func resolveReactionMessage(item *InboxItem, messageID string) (platformapi.Message, error) {
	if item == nil {
		return platformapi.Message{}, fmt.Errorf("inbox item is nil")
	}
	messages := item.AllMessages()
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		switch len(messages) {
		case 0:
			return platformapi.Message{}, fmt.Errorf("inbox item %q has no message to react to", item.ID)
		case 1:
			return messages[0], nil
		default:
			return platformapi.Message{}, fmt.Errorf("message_id is required for multi-message inbox item %q", item.ID)
		}
	}
	if message, exists := actionPlanMessages(item, item.ActionPlan)[messageID]; exists {
		return message, nil
	}
	return platformapi.Message{}, fmt.Errorf("message_id %q not found in inbox item %q", messageID, item.ID)
}

// InternalReactText adds DingTalk's inline text-emotion chip to one exact
// message in the current subscription. It follows the same concurrency and manual
// override contract as InternalReactAtMessage: a text emotion targets the
// same message identity, must serialize against the automatic trigger
// reaction lifecycle (add-on-trigger / remove-after-reply) for that message,
// and is recorded as a manual override so a later automatic cleanup cannot
// silently interfere with it. The empty message ID remains compatible with
// legacy single-message items, but is rejected for multi-message episodes
// (see resolveReactionMessage) so a text emotion cannot default to the wrong
// message the way plain reactions used to before that was fixed.
func (e *Engine) InternalReactText(ctx context.Context, itemID, text string) (string, error) {
	return e.InternalReactTextAtMessage(ctx, itemID, "", text)
}

func (e *Engine) InternalReactTextAtMessage(ctx context.Context, itemID, messageID, text string) (string, error) {
	return e.InternalReactTextAtMessageRevision(ctx, itemID, messageID, text, 0)
}

func (e *Engine) InternalReactTextAtMessageRevision(ctx context.Context, itemID, messageID, text string, expectedRevision int64) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", fmt.Errorf("text emotion is empty")
	}
	item := e.store.Item(itemID)
	if item == nil {
		return "", fmt.Errorf("inbox item %q not found", itemID)
	}
	message, err := e.resolveReactionTarget(item, messageID)
	if err != nil {
		return "", err
	}
	if expectedRevision == 0 {
		expectedRevision = item.CurrentRevision()
	}
	result, err := e.submitActionPlan(ctx, itemID, ActionPlanRequest{
		Revision:     expectedRevision,
		ContinueTurn: true,
		Actions: []ActionRequest{{
			Ref:             "text-reaction",
			Type:            ActionTypeReactText,
			AnchorMessageID: message.ID,
			Content:         text,
		}},
	}, ActionPlanAuthorization{
		DeferStaleInterrupt: deferStaleInterruptFromContext(ctx),
		TurnCapability:      proxyTurnCapabilityFromContext(ctx),
	}, false)
	if err != nil {
		return "", err
	}
	if result.Status == "plan_rejected" {
		if actionPlanProblemsContain(result.Errors, "stale_revision") {
			return "", fmt.Errorf("stale_revision: current revision is %d", result.CurrentRevision)
		}
		return "", fmt.Errorf("text reaction action plan rejected: %v", result.Errors)
	}
	return legacyReactionStatus(ActionTypeReactText, result.Status), nil
}

// InternalExecute 是旧 internal API 的兼容路径：由服务端异步派发 execution agent。
// 新的 `cc-stand execute` CLI 走 BeginExternalExecute + foreground CLI runner，
// 完成后通过 CompleteExternalExecute 写回并重新调度 proxy。
func (e *Engine) InternalExecute(ctx context.Context, itemID, task string) (string, error) {
	task = strings.TrimSpace(task)
	if task == "" {
		return "", fmt.Errorf("task is empty")
	}
	item := e.store.Item(itemID)
	if item == nil {
		return "", fmt.Errorf("inbox item %q not found", itemID)
	}

	sub, ok := e.subscriptionForItem(item)
	if !ok {
		return "", fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}
	if err := ensureExecutionEnabled(sub); err != nil {
		return "", err
	}
	w := e.workerFor(sub)
	e.pollMu.RLock()
	w.mu.Lock()
	sub, ok = e.subscriptionForItemLocked(item)
	if !ok || !sub.IsEnabled() {
		w.mu.Unlock()
		e.pollMu.RUnlock()
		return "", fmt.Errorf("subscription %q is unavailable", item.SubscriptionID)
	}
	if e.talkOwnsSource(sub) {
		w.mu.Unlock()
		e.pollMu.RUnlock()
		return "", talkError("route_conflict", "该单聊正在原 App 临时会话中处理")
	}
	_, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		i.Status = StatusProcessing
		i.AsyncExec = true
		i.DeliveredExecutionResult = false
		i.UpdatedAt = time.Now()
	})
	w.mu.Unlock()
	e.pollMu.RUnlock()
	if err != nil {
		return "", err
	}
	// 异步派发 execution agent，不阻塞 HTTP handler 和 proxy turn。
	go func() {
		execCtx, cancel := context.WithCancel(context.Background())
		defer cancel()

		result, err := e.runExecution(execCtx, sub, itemID, task)
		if err != nil {
			e.updateItem(itemID, func(i *InboxItem) {
				i.AsyncExec = len(i.ActiveExecIDs) > 0
				if isTerminalStatus(i.Status) {
					return
				}
				if errors.Is(err, errTurnInterrupted) && !errors.Is(err, errProviderTurnInterrupted) {
					i.Status = StatusDraft
				} else {
					i.Status = StatusFailed
					i.Error = err.Error()
				}
				i.UpdatedAt = time.Now()
			})
			return
		}

		canReprocess := false
		if _, err := e.effectiveAgentConfig(sub, "proxy"); err == nil {
			canReprocess = true
		}
		if canReprocess {
			originProxyActive := e.activeProxyWillSummarize(sub.ID, itemID)
			claimed := false
			interrupted := false
			var ignoredStatus InboxStatus
			claimedItem, err := e.store.MutateItem(itemID, func(i *InboxItem) {
				i.AsyncExec = len(i.ActiveExecIDs) > 0
				if i.UserInterrupted {
					interrupted = true
					return
				}
				if isUserFinalStatus(i.Status) {
					ignoredStatus = i.Status
					return
				}
				if i.Status == StatusProcessing {
					if originProxyActive && i.ActionPlan == nil {
						i.Status = StatusProcessing
					} else {
						i.Status = StatusSuperseded
					}
					i.UpdatedAt = time.Now()
				}
				claimed = true
			})
			if err != nil {
				e.updateItem(itemID, func(i *InboxItem) {
					i.AsyncExec = len(i.ActiveExecIDs) > 0
					if isTerminalStatus(i.Status) {
						return
					}
					i.Status = StatusFailed
					i.Error = err.Error()
					i.UpdatedAt = time.Now()
				})
				return
			}
			if claimedItem != nil && claimedItem.Status == StatusSuperseded {
				e.appendSessionSummary(claimedItem.SubscriptionID, itemID)
			}
			if !claimed {
				payload := map[string]any{"item_id": itemID, "result": result}
				if interrupted {
					payload["error"] = "用户已中断"
				} else {
					payload["ignored_due_to_status"] = ignoredStatus
				}
				e.emit("execution_completed", payload)
				return
			}
			// 注入为新事件，走和 CompleteExternalExecute 一样的路径
			execID := generateExecID()
			w := e.workerFor(sub)
			w.mu.Lock()
			w.pendingExecResults = append(w.pendingExecResults, ExecResultEvent{
				ExecID: execID,
				ItemID: itemID,
				Result: result,
			})
			// time.Timer 触发后指针仍然非 nil；只按 nil 判断会在旧轮次
			// 已退出、执行结果随后到达时漏掉 flush。每个新结果都从当前时刻
			// 重开静默窗口，和新消息的滚动聚合语义保持一致。
			w.resetTimerLocked()
			w.mu.Unlock()
			e.emit("inbox_updated", claimedItem)
			e.emit("execution_completed", map[string]any{
				"exec_id": execID, "item_id": itemID, "result": result,
			})
		} else {
			e.updateItem(itemID, func(i *InboxItem) {
				i.AsyncExec = len(i.ActiveExecIDs) > 0
				if isTerminalStatus(i.Status) {
					return
				}
				i.ExecutionResult = result
				i.DeliveredExecutionResult = false
				i.Status = StatusDraft
				i.UpdatedAt = time.Now()
			})
			e.emit("execution_completed", map[string]any{"id": itemID, "result": result})
		}
	}()

	return "executing", nil
}

type ExternalExecuteStart struct {
	// Passed only in the internal prepared start, never in an InboxItem.
	HistoryCapability      string `json:"history_capability,omitempty"`
	usageAgentName         string
	usageSubName           string
	ItemID                 string                 `json:"item_id"`
	ExecID                 string                 `json:"exec_id"` // 类似 tool call ID，用于关联发起和回调
	RunID                  string                 `json:"run_id,omitempty"`
	SessionID              string                 `json:"session_id,omitempty"`
	Name                   string                 `json:"name,omitempty"`
	Workspace              string                 `json:"workspace,omitempty"`
	AgentWorkDir           string                 `json:"agent_work_dir,omitempty"`
	Ephemeral              bool                   `json:"ephemeral,omitempty"`
	Status                 string                 `json:"status"`
	Prompt                 string                 `json:"prompt"`
	Agent                  dingconfig.AgentConfig `json:"agent"`
	ResumeID               string                 `json:"resume_id,omitempty"`
	ProviderTransport      string                 `json:"provider_transport,omitempty"`
	ForkSession            bool                   `json:"fork_session,omitempty"`
	PromptDeliveryContract string                 `json:"prompt_delivery_contract,omitempty"`
	DeadlineAt             time.Time              `json:"deadline_at"`
	// SubscriptionID / SourceType / SenderRef are the supported dispatch
	// context for the execution process (see ExecSubscriptionEnv,
	// ExecSourceEnv, ExecSenderEnv). They replace reverse-engineering the
	// subscription out of the item ID prefix, which was an implementation
	// detail rather than a contract.
	SubscriptionID string `json:"subscription_id,omitempty"`
	SourceType     string `json:"source_type,omitempty"`
	SenderRef      string `json:"sender_ref,omitempty"`
}

// BeginExternalExecute prepares an execution task for a foreground `cc-stand execute`
// process. The CLI owns the agent process and reports events/results back through
// RecordExternalExecuteEvent and CompleteExternalExecute.
func (e *Engine) BeginExternalExecute(itemID, task string, opts ...ExecutionStartOptions) (*ExternalExecuteStart, error) {
	return e.BeginExternalExecuteContext(context.Background(), itemID, task, opts...)
}

// BeginExternalExecuteContext is the request-scoped variant used by the HTTP
// control plane. In particular, provider discovery for --external obeys the
// caller deadline instead of outliving a disconnected request.
func (e *Engine) BeginExternalExecuteContext(ctx context.Context, itemID, task string, opts ...ExecutionStartOptions) (*ExternalExecuteStart, error) {
	if e.cleanupPending.Load() {
		return nil, fmt.Errorf("服务正在准备清理记录并重启")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	task = strings.TrimSpace(task)
	if task == "" {
		return nil, fmt.Errorf("task is empty")
	}
	opt := ExecutionStartOptions{Mode: ExecutionStartAuto}
	if len(opts) > 0 {
		opt = opts[0]
	}
	resolvedItemID, err := e.ResolveExternalExecuteItem(itemID, "")
	if err != nil {
		return nil, err
	}
	itemID = resolvedItemID
	item := e.store.Item(itemID)
	if item == nil {
		return nil, fmt.Errorf("inbox item %q not found", itemID)
	}

	sub, ok := e.subscriptionForItem(item)
	if !ok {
		return nil, fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}
	if err := ensureExecutionEnabled(sub); err != nil {
		return nil, err
	}
	// CC 轮次的执行一个任务一个会话、用完即丢；要续上已有会话时照常续。
	if item.CCID != "" {
		if m := normalizeExecutionStartMode(opt); m == ExecutionStartAuto || m == ExecutionStartNew {
			opt.Mode, opt.Ephemeral = "", true
		}
	}
	mode := normalizeExecutionStartMode(opt)
	if mode == ExecutionStartExternal || (mode == ExecutionStartFork && strings.HasPrefix(strings.TrimSpace(opt.ForkSessionID), "external:")) {
		providerKey := opt.ExternalSessionID
		if mode == ExecutionStartFork {
			providerKey = opt.ForkSessionID
		}
		external, err := e.resolveExternalExecutionSession(ctx, sub.ID, providerKey)
		if err != nil {
			return nil, err
		}
		opt.externalSession = external
	}
	w := e.workerFor(sub)
	// Resuming a waiting Execution and approving its old input_required plan
	// share the same progress fence. Whichever wins first determines whether
	// the old question remains externally actionable.
	e.executionProgressMu.Lock()
	defer e.executionProgressMu.Unlock()
	if e.cleanupPending.Load() {
		return nil, fmt.Errorf("服务正在准备清理记录并重启")
	}
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	waitCtx, cancelWait := context.WithTimeout(ctx, triggerReactionCleanupTimeout)
	defer cancelWait()
	if err := w.lockAfterTriggerReactionAdds(waitCtx); err != nil {
		return nil, fmt.Errorf("wait for trigger reactions: %w", err)
	}
	sub, ok = e.subscriptionForItemLocked(item)
	if !ok || !sub.IsEnabled() {
		w.mu.Unlock()
		return nil, fmt.Errorf("subscription %q is unavailable", item.SubscriptionID)
	}
	if err := ensureExecutionEnabled(sub); err != nil {
		w.mu.Unlock()
		return nil, err
	}
	if e.talkOwnsSource(sub) {
		w.mu.Unlock()
		return nil, talkError("route_conflict", "该单聊正在原 App 临时会话中处理")
	}
	// Re-read under the shared admission boundary; the earlier snapshot may
	// predate a Proxy, approval, or close that won the worker lock first.
	item = e.store.ItemSnapshot(itemID)
	if item == nil {
		w.mu.Unlock()
		return nil, fmt.Errorf("inbox item %q not found", itemID)
	}
	adopted := false
	if opt.ImplicitTurn && opt.ExpectedRevision < 1 {
		w.mu.Unlock()
		return nil, fmt.Errorf("turn_context_unavailable")
	}
	revisionGuard := opt.ExpectedRevision > 0
	if opt.ImplicitTurn && !e.proxyTurnCapabilityMatches(sub.ID, itemID, opt.TurnCapability) {
		w.mu.Unlock()
		return nil, fmt.Errorf("stale_turn")
	}
	if revisionGuard {
		var err error
		item, adopted, err = w.adoptPendingForPlanLocked(itemID)
		if err != nil {
			w.mu.Unlock()
			return nil, err
		}
	}
	if item.UserInterrupted {
		w.mu.Unlock()
		if adopted {
			e.emit("inbox_updated", item)
		}
		if opt.ImplicitTurn {
			return nil, fmt.Errorf("turn_interrupted")
		}
		return nil, fmt.Errorf("inbox item %q was interrupted", itemID)
	}
	if isTerminalStatus(item.Status) || item.ActionPlan != nil && !replaceableContinuedActionPlan(item) {
		w.mu.Unlock()
		if adopted {
			e.emit("inbox_updated", item)
		}
		if opt.ImplicitTurn {
			return nil, fmt.Errorf("turn_already_committed")
		}
		return nil, fmt.Errorf("inbox item %q has a committed action plan or terminal outcome", itemID)
	}
	if revisionGuard && item.CurrentRevision() != opt.ExpectedRevision {
		e.interruptActiveProxyForStaleTurn(sub.ID, itemID, opt.TurnCapability, opt.ImplicitTurn)
		w.mu.Unlock()
		if adopted {
			e.emit("inbox_updated", item)
		}
		if opt.ImplicitTurn {
			return nil, fmt.Errorf("stale_turn")
		}
		return nil, fmt.Errorf("stale execution revision: got %d, current %d", opt.ExpectedRevision, item.CurrentRevision())
	}
	start, err := e.prepareExecutionSessionStartFrom(e.cfg.Clone(), sub, item, task, opt)
	if err != nil {
		w.mu.Unlock()
		return nil, err
	}
	resumeRelatedIDs := []string(nil)
	if normalizeExecutionStartMode(opt) == ExecutionStartExisting {
		resumeRelatedIDs = e.waitingExecutionProgressRelatedIDs(start.SessionID)
	}
	var invalidState string
	var invalidStateStale bool
	now := time.Now()
	updated, _, err := e.store.MutateItemAndRelated(itemID, resumeRelatedIDs, nil, func(i *InboxItem, related map[string]*InboxItem) bool {
		if i.UserInterrupted || isTerminalStatus(i.Status) {
			if opt.ImplicitTurn {
				invalidState = "turn_interrupted"
			} else {
				invalidState = fmt.Sprintf("inbox item %q was interrupted or already terminal", itemID)
			}
			return false
		}
		if i.ActionPlan != nil && !replaceableContinuedActionPlan(i) {
			if opt.ImplicitTurn {
				invalidState = "turn_already_committed"
			} else {
				invalidState = fmt.Sprintf("inbox item %q has a committed action plan", itemID)
			}
			return false
		}
		if revisionGuard {
			if i.CurrentRevision() != opt.ExpectedRevision {
				invalidStateStale = true
				if opt.ImplicitTurn {
					invalidState = "stale_turn"
				} else {
					invalidState = fmt.Sprintf("stale execution revision: got %d, current %d", opt.ExpectedRevision, i.CurrentRevision())
				}
				return false
			}
		}
		i.Status = StatusProcessing
		i.AsyncExec = true
		i.ActiveExecIDs = appendUniqueStrings(i.ActiveExecIDs, start.ExecID)
		i.UpdatedAt = now
		if normalizeExecutionStartMode(opt) == ExecutionStartExisting {
			clearWaitingExecutionProgressForSession(i, start.SessionID, now)
			for _, candidate := range related {
				clearWaitingExecutionProgressForSession(candidate, start.SessionID, now)
			}
		}
		return false
	})
	if invalidStateStale {
		e.interruptActiveProxyForStaleTurn(sub.ID, itemID, opt.TurnCapability, opt.ImplicitTurn)
	}
	w.mu.Unlock()
	if err != nil || invalidState != "" {
		cause := err
		if cause == nil {
			cause = fmt.Errorf("%s", invalidState)
		}
		_ = e.completeExecutionSessionRun(ExternalExecuteCompleteOptions{
			Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name,
			AgentWorkDir: start.AgentWorkDir, Ephemeral: start.Ephemeral,
		}, start.ExecID, "", cause.Error())
		return nil, cause
	}
	// Install the deadline lease before returning the prepared start. The
	// detached CLI may fail before it registers a PID; the bridge still owns a
	// durable deadline and will close the execution instead of leaving it
	// running forever.
	e.registerExternalExecuteLease(start)
	e.emit("inbox_updated", updated)
	for _, relatedID := range resumeRelatedIDs {
		if relatedID == itemID {
			continue
		}
		if related := e.store.ItemSnapshot(relatedID); related != nil {
			e.emit("inbox_updated", related)
		}
	}
	return start, nil
}

func ensureExecutionEnabled(sub dingconfig.SubscriptionConfig) error {
	if sub.ExecutionPolicy == dingconfig.ExecutionPolicyDisabled {
		return fmt.Errorf("subscription %q execution is disabled by execution_policy", sub.ID)
	}
	return nil
}

// ResolveExternalExecuteItem resolves the target round for `cc-stand execute`.
// Empty itemID means "the proxy turn currently invoking the command".
func (e *Engine) ResolveExternalExecuteItem(itemID, proxySubscriptionID string) (string, error) {
	itemID = strings.TrimSpace(itemID)
	if itemID != "" {
		if item := e.store.Item(itemID); item != nil {
			return item.ID, nil
		}
		if item := e.latestOpenItemForSubscription(itemID); item != nil {
			return item.ID, nil
		}
		return "", fmt.Errorf("inbox item %q not found", itemID)
	}
	proxySubscriptionID = strings.TrimSpace(proxySubscriptionID)
	if proxySubscriptionID != "" {
		id := e.activeProxyItemIDForSubscription(proxySubscriptionID)
		if id == "" {
			return "", fmt.Errorf("no active proxy round for subscription %q", proxySubscriptionID)
		}
		item := e.store.Item(id)
		if item == nil || item.SubscriptionID != proxyBindingScope(proxySubscriptionID) {
			return "", fmt.Errorf("active proxy round %q does not belong to subscription %q", id, proxySubscriptionID)
		}
		return id, nil
	}

	ids := e.activeProxyItemIDs()
	if len(ids) == 0 {
		return "", fmt.Errorf("no active proxy round for execute; use --item <item_id> outside a proxy turn")
	}
	if len(ids) > 1 {
		return "", fmt.Errorf("multiple active proxy rounds for execute; use --item <item_id>")
	}
	return ids[0], nil
}

// ResolveProxyTurnContext resolves the currently running subscription-scoped
// Proxy turn. Durable item/revision keys stay inside bridge for every normal
// user/group subscription.
func (e *Engine) ResolveProxyTurnContext(proxySubscriptionID string) (ProxyTurnContext, error) {
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	return e.resolveProxyTurnContextWithConfigLockHeld(proxySubscriptionID)
}

// The caller holds pollMu, avoiding nested RWMutex reads during config writes.
func (e *Engine) resolveProxyTurnContextWithConfigLockHeld(proxySubscriptionID string) (ProxyTurnContext, error) {
	// proxySubscriptionID 是 CLI 带回的绑定值：处理键（见 lane.go）。范围自己的通道上它就是对话的 id。
	proxySubscriptionID = strings.TrimSpace(proxySubscriptionID)
	if proxySubscriptionID == "" {
		return ProxyTurnContext{}, fmt.Errorf("turn_context_unavailable")
	}
	scopeID := proxyBindingScope(proxySubscriptionID)
	_, ok := e.subscriptionWithConfigLockHeld(scopeID)
	if !ok {
		return ProxyTurnContext{}, fmt.Errorf("subscription %q not found", scopeID)
	}
	turn := e.activeProxyContextForSubscription(proxySubscriptionID)
	itemID := turn.ItemID
	if itemID == "" {
		return ProxyTurnContext{}, fmt.Errorf("turn_context_unavailable")
	}
	item := e.store.Item(itemID)
	if item == nil || item.SubscriptionID != scopeID {
		return ProxyTurnContext{}, fmt.Errorf("turn_context_unavailable")
	}
	if item.ControlOnly {
		return ProxyTurnContext{}, fmt.Errorf("turn_context_forbidden")
	}
	if turn.Revision < 1 {
		return ProxyTurnContext{}, fmt.Errorf("turn_context_unavailable")
	}
	// 按这条通道上活动的那个轮次找会话：同一个对话上并行的通道各有各的会话。
	rtKey := e.proxyRuntimeKey(scopeID, itemID)
	e.mu.Lock()
	rt := e.runtimes[rtKey]
	e.mu.Unlock()
	if rt == nil {
		return ProxyTurnContext{}, fmt.Errorf("turn_context_unavailable")
	}
	rt.turnMu.Lock()
	if rt.turnCancel == nil || rt.turnItemID != itemID || rt.turnCapability == "" {
		rt.turnMu.Unlock()
		return ProxyTurnContext{}, fmt.Errorf("turn_context_unavailable")
	}
	capability := rt.turnCapability
	rt.turnMu.Unlock()
	turn.Capability = capability
	return turn, nil
}

func (e *Engine) proxyTurnCapabilityMatches(subscriptionID, itemID, capability string) bool {
	if capability == "" {
		return false
	}
	rtKey := e.proxyRuntimeKey(proxyBindingScope(subscriptionID), itemID)
	e.mu.Lock()
	rt := e.runtimes[rtKey]
	e.mu.Unlock()
	if rt == nil {
		return false
	}
	rt.turnMu.Lock()
	defer rt.turnMu.Unlock()
	return rt.turnCancel != nil && rt.turnItemID == itemID && rt.turnCapability == capability
}

func (e *Engine) proxyTurnHadGlobalAuthority(subscriptionID, capability string) bool {
	if strings.TrimSpace(capability) == "" {
		return false
	}
	// subscriptionID 可能是 CLI 带回的绑定值（处理键）：叠加 CC 的通道用它自己那条 CC 的会话。
	scopeID, lane := dispatch.SplitProcessingKey(strings.TrimSpace(subscriptionID))
	rtKey := e.proxyRuntimeKey(scopeID, "")
	if ccID := dispatch.LaneCC(lane); ccID != "" {
		rtKey = ccSessionKey(ccID)
	}
	e.mu.Lock()
	rt := e.runtimes[rtKey]
	e.mu.Unlock()
	if rt == nil {
		return false
	}
	rt.turnMu.Lock()
	defer rt.turnMu.Unlock()
	return rt.turnCancel != nil && rt.turnCapability == capability && rt.turnGlobalAuthority
}

// activeProxyItemIDForSubscription / activeProxyContextForSubscription 按处理键找那条通道上
// 活动的 Proxy 轮次；范围自己的通道上处理键就是对话的 id。
func (e *Engine) activeProxyItemIDForSubscription(subscriptionID string) string {
	e.mu.Lock()
	w := e.workers[subscriptionID]
	e.mu.Unlock()
	if w == nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.activeProxy
}

func (e *Engine) activeProxyContextForSubscription(subscriptionID string) ProxyTurnContext {
	e.mu.Lock()
	w := e.workers[subscriptionID]
	e.mu.Unlock()
	if w == nil {
		return ProxyTurnContext{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return ProxyTurnContext{ItemID: w.activeProxy, Revision: w.activeRevision, msgEnd: w.activeMsgEnd, instrEnd: w.activeInstrEnd}
}

func (e *Engine) activeProxyItemIDs() []string {
	e.mu.Lock()
	workers := make([]*subWorker, 0, len(e.workers))
	for _, w := range e.workers {
		workers = append(workers, w)
	}
	e.mu.Unlock()

	ids := make([]string, 0, len(workers))
	for _, w := range workers {
		w.mu.Lock()
		id := w.activeProxy
		w.mu.Unlock()
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func (e *Engine) latestOpenItemForSubscription(subID string) *InboxItem {
	for _, item := range e.store.ListInboxForSubscriptionFor(subID, InboxReadPurposeRouting) {
		if isTerminalStatus(item.Status) {
			continue
		}
		return item
	}
	return nil
}

func (e *Engine) RecordExternalExecuteEvent(itemID string, evt agentruntime.Event, opts ...ExternalExecuteCompleteOptions) error {
	var usageName, usageSubID, usageSubName string
	if evt.Usage != nil {
		usageName, usageSubID, usageSubName = e.externalUsageContext(itemID, opts)
	}
	// Compatibility for older senders: pure usage never waits on the business
	// Store or execution registry. New senders attach it to business events.
	if evt.Type == agentruntime.EventUsage {
		if usageSubID != "" && len(opts) > 0 {
			e.captureTokenUsage(itemID, usageSubID, usageSubName, "execution", usageName, evt.Usage, opts[0].ExecID)
		}
		return nil
	}
	item := e.store.Item(itemID)
	if item == nil {
		return fmt.Errorf("inbox item %q not found", itemID)
	}
	executionID := ""
	if len(opts) > 0 {
		executionID = opts[0].ExecID
	}
	var tokens *agentruntime.TokenCounts
	if evt.Usage != nil {
		tokens = e.captureTokenUsage(itemID, item.SubscriptionID, item.Subscription, "execution", usageName, evt.Usage, executionID)
	}
	if item.UserInterrupted || isUserFinalStatus(item.Status) {
		return nil
	}
	if agentruntime.IsNoiseEvent(evt) {
		return nil
	}
	if len(opts) > 0 && evt.SessionID != "" {
		if err := e.recordExecutionAgentSessionID(
			opts[0].Workspace,
			opts[0].SessionID,
			opts[0].ExecID,
			opts[0].PromptDeliveryContract,
			evt.SessionID,
		); err != nil {
			return fmt.Errorf("record execution agent session id: %w", err)
		}
	}
	rec := EventToRecord("execution", evt)
	rec.TokenUsage = tokens
	if len(opts) > 0 {
		// These identifiers come from the authenticated internal callback
		// envelope, not from model/provider event metadata.
		rec.ExecutionSessionID = strings.TrimSpace(opts[0].SessionID)
		rec.ExecID = strings.TrimSpace(opts[0].ExecID)
	}
	appended := false
	_, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if i.UserInterrupted || isUserFinalStatus(i.Status) {
			return
		}
		appendEventRecord(i, rec)
		appended = true
	})
	if err != nil {
		return err
	}
	if appended {
		e.emitAgentEvent(item.SubscriptionID, rec)
	}
	return nil
}

// CompleteExternalExecute 处理异步执行完成后的结果。终态和新的结果 round
// 在同一次 state.json commit 中持久化，再由 Proxy 串行处理；这样进程在回调
// 与 worker flush 之间崩溃也不会丢失最终结果。
func (e *Engine) CompleteExternalExecute(itemID, execID, result, errorMessage string, opts ...ExternalExecuteCompleteOptions) error {
	execID = strings.TrimSpace(execID)
	if execID == "" {
		return fmt.Errorf("exec_id is required")
	}
	proc, claimed := e.claimExternalExecuteCompletion(execID)
	if !claimed {
		return nil
	}
	if len(opts) > 0 && proc != nil && proc.ItemID == itemID && proc.Complete.Workspace == opts[0].Workspace && proc.Complete.SessionID == opts[0].SessionID {
		opts = append([]ExternalExecuteCompleteOptions(nil), opts...)
		opts[0].usageAgentName = proc.usageAgentName
	}
	if err := e.completeExternalExecuteClaimed(itemID, execID, result, errorMessage, opts...); err != nil {
		e.releaseExternalExecuteCompletion(execID, proc)
		return err
	}
	return nil
}

func (e *Engine) completeExternalExecuteClaimed(itemID, execID, result, errorMessage string, opts ...ExternalExecuteCompleteOptions) error {
	e.executionProgressMu.Lock()
	defer e.executionProgressMu.Unlock()
	defer func() {
		if e.store.usageWriter != nil {
			e.store.usageWriter.finishExecution(itemID, execID)
		}
	}()
	result = strings.TrimSpace(result)
	errorMessage = strings.TrimSpace(errorMessage)
	item := e.store.Item(itemID)
	if item == nil {
		return fmt.Errorf("inbox item %q not found", itemID)
	}
	if len(opts) > 0 {
		e.captureTokenUsage(itemID, item.SubscriptionID, item.Subscription, "execution", opts[0].usageAgentName, opts[0].TokenUsage, execID)
	}
	sub, ok := e.subscriptionForItem(item)
	if !ok {
		return fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}
	sessionResult := result
	sessionError := errorMessage
	if item.UserInterrupted {
		sessionResult = ""
		sessionError = "用户已中断"
	}
	if inputEvent, waitingInput := pendingExecutionInput(item, execID); waitingInput {
		var completeOpts ExternalExecuteCompleteOptions
		if len(opts) > 0 {
			completeOpts = opts[0]
			if err := e.pauseExecutionSessionRun(completeOpts, execID, inputEvent.Summary); err != nil {
				return fmt.Errorf("pause execution session run: %w", err)
			}
		}
		relatedIDs := executionProgressRoundIDs(item, execID)
		paused := false
		updated, _, err := e.store.MutateItemAndRelated(itemID, relatedIDs, nil, func(i *InboxItem, related map[string]*InboxItem) bool {
			if i.UserInterrupted || !activeExecutionContains(i.ActiveExecIDs, execID) {
				return false
			}
			latest, stillWaiting := pendingExecutionInput(i, execID)
			if !stillWaiting || latest.Sequence != inputEvent.Sequence {
				return false
			}
			removeActiveExecID(i, execID)
			if i.Status == StatusProcessing && !i.AsyncExec {
				i.Status = StatusSuperseded
			}
			i.UpdatedAt = time.Now()
			supersedeExecutionProgressRounds(related, ExecutionProgressInputRequired)
			paused = true
			return false
		})
		if err != nil {
			return fmt.Errorf("persist input-required pause: %w", err)
		}
		if paused {
			e.emit("inbox_updated", updated)
			e.emit("execution_waiting_input", map[string]any{
				"exec_id": execID, "item_id": itemID, "session_id": completeOpts.SessionID,
				"sequence": inputEvent.Sequence, "summary": inputEvent.Summary,
			})
		}
		return nil
	}
	if len(opts) > 0 {
		if err := e.completeExecutionSessionRun(opts[0], execID, sessionResult, sessionError); err != nil {
			return fmt.Errorf("complete execution session run: %w", err)
		}
	}
	if item.UserInterrupted {
		e.emit("execution_completed", map[string]any{
			"exec_id": execID, "item_id": itemID, "result": "", "error": "用户已中断",
		})
		return nil
	}
	// 执行失败：仍然作为事件注入，让 proxy 知道发生了什么。
	evt := ExecResultEvent{
		ExecID: execID,
		ItemID: itemID,
		Result: result,
		Error:  errorMessage,
	}
	if len(opts) > 0 {
		evt.SessionID = opts[0].SessionID
		evt.Name = opts[0].Name
		evt.Workspace = opts[0].Workspace
	}
	w := e.workerFor(sub)
	resultRound := w.newExecutionResultRound(sub, w.resultRoundInput(evt))

	originProxyActive := e.activeProxyWillSummarize(sub.ID, itemID)
	var ignoredStatus InboxStatus
	interrupted := false
	claimed := false
	relatedIDs := executionProgressRoundIDs(item, execID)
	claimedItem, createdResultIDs, err := e.store.MutateItemAndRelated(itemID, relatedIDs, []*InboxItem{resultRound}, func(i *InboxItem, related map[string]*InboxItem) bool {
		if i.UserInterrupted {
			interrupted = true
			return false
		}
		// 用户已处置的轮次不再交付结果，仍需释放本次执行，保留并行中的其他执行。
		removeActiveExecID(i, execID)
		if isUserFinalStatus(i.Status) {
			ignoredStatus = i.Status
			return false
		}
		supersedeExecutionProgressRounds(related, "")
		switch i.Status {
		case StatusProcessing:
			if i.AsyncExec || originProxyActive && i.ActionPlan == nil {
				i.Status = StatusProcessing
			} else {
				i.Status = StatusSuperseded
			}
			i.UpdatedAt = time.Now()
			claimed = true
		case StatusDraft:
			// approval 下 reply 先生成可审批草稿，再发起 execution。结果到达时
			// 保留草稿状态，只收敛运行标记；执行结果仍注入新的 round。
			i.UpdatedAt = time.Now()
			claimed = true
		case StatusSuperseded:
			claimed = true
		default:
			claimed = true
		}
		return claimed
	})
	if err != nil {
		return err
	}
	if claimedItem != nil && claimedItem.Status == StatusSuperseded {
		e.appendSessionSummary(claimedItem.SubscriptionID, itemID)
	}
	if !claimed {
		completedError := errorMessage
		if interrupted {
			completedError = "用户已中断"
		}
		e.emit("execution_completed", map[string]any{
			"exec_id": execID, "item_id": itemID, "result": result, "error": completedError,
			"ignored_due_to_status": ignoredStatus,
		})
		return nil
	}

	e.emit("inbox_updated", claimedItem)
	createdResult := len(createdResultIDs) > 0
	w.activateExecutionResultRound(resultRound, createdResult)

	e.emit("execution_completed", map[string]any{
		"exec_id": execID, "item_id": itemID, "result": result, "error": errorMessage,
	})
	if errorMessage != "" {
		e.notifyBrowser(sub.ID, "failed", "执行失败", truncate(errorMessage, 100), "exec-fail-"+itemID+"-"+execID)
	} else {
		e.notifyBrowser(sub.ID, "execution_done", "任务执行完成", sub.Name, "exec-done-"+itemID+"-"+execID)
	}
	return nil
}

// InternalIgnore 供 proxy agent 的 CLI 工具调用：标记忽略并记录原因。
func (e *Engine) InternalIgnore(itemID, reason string) error {
	return e.InternalIgnoreContext(context.Background(), itemID, reason)
}

func (e *Engine) InternalIgnoreContext(ctx context.Context, itemID, reason string) error {
	return e.InternalTurnIgnoreContext(ctx, itemID, reason, 0)
}

// InternalTurnIgnoreContext applies the revision returned by implicit Proxy
// context resolution. A zero revision preserves explicit compatibility calls.
func (e *Engine) InternalTurnIgnoreContext(ctx context.Context, itemID, reason string, expectedRevision int64) error {
	before := e.store.Item(itemID)
	if before == nil {
		return fmt.Errorf("inbox item %q not found", itemID)
	}
	if expectedRevision == 0 {
		expectedRevision = before.CurrentRevision()
	}
	result, err := e.CommitTurn(ctx, itemID, TurnCommit{
		Revision: expectedRevision,
		Outcome:  TurnOutcomeIgnore,
		Reason:   reason,
	}, ActionPlanAuthorization{})
	if err != nil {
		return err
	}
	switch result.Status {
	case "ignored", "sent", "already_ignored", "already_sent":
		return nil
	case "already_interrupted":
		return fmt.Errorf("inbox item %q was interrupted; late proxy ignore is rejected", itemID)
	case "plan_rejected":
		for _, problem := range result.Errors {
			if problem.Reason == "stale_revision" {
				return fmt.Errorf("stale_revision: current revision is %d", result.CurrentRevision)
			}
		}
		return fmt.Errorf("turn ignore rejected: %v", result.Errors)
	default:
		return fmt.Errorf("turn ignore returned unexpected status %q", result.Status)
	}
}

func (e *Engine) ignoreItemAtRevision(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID, reason string, expectedRevision int64) error {
	w := e.workerForItem(sub, itemID)
	if err := w.lockAfterTriggerReactionAdds(ctx); err != nil {
		return fmt.Errorf("wait for trigger reactions: %w", err)
	}
	adoptedItem, adopted, err := w.adoptPendingForPlanLocked(itemID)
	if err != nil {
		w.mu.Unlock()
		return fmt.Errorf("adopt pending inputs before ignoring item %q: %w", itemID, err)
	}
	var ignored bool
	var staleRevision int64
	var interrupted bool

	_, err = e.store.MutateItem(itemID, func(i *InboxItem) {
		if i.CurrentRevision() != expectedRevision {
			staleRevision = i.CurrentRevision()
			return
		}
		if isTerminalStatus(i.Status) {
			return
		}
		if i.UserInterrupted {
			interrupted = true
			return
		}

		i.Status = StatusIgnored
		i.UpdatedAt = time.Now()
		if reason != "" {
			i.Decision = &Decision{Action: "ignore", Reasoning: reason}
		}
		ignored = true
	})
	w.mu.Unlock()
	if adopted {
		e.emit("inbox_updated", adoptedItem)
	}
	if err != nil {
		return fmt.Errorf("ignore inbox item %q at revision %d: %w", itemID, expectedRevision, err)
	}
	if staleRevision > 0 {
		if adopted {
			e.interruptTurnForItem(sub.ID, "proxy", itemID)
		}
		return fmt.Errorf("stale_revision: expected %d, current revision is %d", expectedRevision, staleRevision)
	}
	if interrupted {
		return fmt.Errorf("inbox item %q was interrupted; late proxy ignore is rejected", itemID)
	}

	if !ignored {
		return fmt.Errorf("inbox item %q is already terminal", itemID)
	}
	e.emitIgnoredAndCleanupTriggerReactions(ctx, itemID, map[string]any{"id": itemID, "reason": reason})

	if before := e.store.Item(itemID); before != nil && !e.activeProxyWillSummarize(before.SubscriptionID, itemID) {
		e.appendSessionSummary(before.SubscriptionID, itemID)
	}
	return nil
}

// ConvertToDraft 将 pending_reply 状态的轮次转为 draft，
// 让用户可以编辑、审批或发送 agent 的纯文本输出。
func (e *Engine) ConvertToDraft(itemID string) error {
	item, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if i.Status != StatusPendingReply {
			return
		}
		i.Status = StatusDraft
		i.UpdatedAt = time.Now()
	})
	if err != nil {
		return err
	}
	sub, ok := e.subscriptionForItem(item)
	if ok {
		e.emit("reply_draft_ready", map[string]any{"id": itemID, "draft": item.ReplyDraft, "send_policy": sub.SendPolicy})
		e.appendSessionSummary(item.SubscriptionID, itemID)
	}
	e.emit("inbox_updated", item)

	return nil
}

// DismissAll 批量将待处理 inbox item 标记为 ignored。
// subscriptionID 为空时作用于全部订阅；非空时只作用于指定订阅。
// 同一次操作共享同一个 UpdatedAt，表示用户实际处理这批消息的时间。
func (e *Engine) DismissAll(subscriptionID string) int {
	return e.DismissAllContext(context.Background(), subscriptionID)
}

func (e *Engine) DismissAllContext(ctx context.Context, subscriptionID string) int {
	items := e.store.ListInboxFor(InboxReadPurposeEngineScan)
	dismissed := 0
	now := time.Now()
	dismissedBySub := map[string]int{}
	for _, item := range items {
		if subscriptionID != "" && (item.SubscriptionID != subscriptionID || item.ChatSession != "") {
			continue // 按对话清理时不带上记在它名下的 Stand 对话轮次
		}
		if !isBulkDismissibleItem(item) {
			continue
		}

		itemDismissed := false
		_, err := e.store.MutateItem(item.ID, func(i *InboxItem) {
			if !isBulkDismissibleItem(i) {
				return
			}
			i.Status = StatusIgnored
			i.UpdatedAt = now
			itemDismissed = true
		})
		if err == nil && itemDismissed {
			dismissed++
			dismissedBySub[item.SubscriptionID]++
			e.emitIgnoredAndCleanupTriggerReactions(ctx, item.ID, map[string]any{"id": item.ID})
			e.appendSessionSummary(item.SubscriptionID, item.ID)
		}
	}
	for subID, count := range dismissedBySub {
		sub, ok := e.subscription(subID)
		if !ok || count == 0 {
			continue
		}
		e.injectUserActionContext(sub, "", fmt.Sprintf("[订阅者已批量拒绝/忽略 %d 个待处理轮次]", count), now)
	}
	return dismissed
}

// supersede 把被新轮次接管的旧轮次标记为 superseded（终态）。
func (e *Engine) supersede(itemID string) {
	item, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if isTerminalStatus(i.Status) {
			return
		}

		i.Status = StatusSuperseded
		i.UpdatedAt = time.Now()
	})
	if err == nil {
		e.emit("inbox_updated", item)
		e.appendSessionSummary(item.SubscriptionID, itemID)
	}
}

// steerProxyTurn attempts to append new input to the exact item+epoch that the
// worker observed. Capture happens under turnMu; protocol I/O happens outside.
// A deferred stale marker blocks steering and the delayed closure remains bound
// to A even if the adapter has already started B.
func (e *Engine) steerProxyTurn(subID, itemID, prompt string, images []agentruntime.ImageAttachment, beforeCapture func() error) (steered, deferred bool, err error) {
	rtKey := e.proxyRuntimeKey(subID, itemID)
	e.mu.Lock()
	rt := e.runtimes[rtKey]
	e.mu.Unlock()
	if rt == nil {
		return false, false, nil
	}

	rt.turnMu.Lock()
	if rt.turnCancel == nil || rt.turnSession == nil || rt.turnItemID != itemID {
		rt.turnMu.Unlock()
		return false, false, nil
	}
	epoch := rt.turnEpoch
	if rt.staleInterruptItemID == itemID && rt.staleInterruptEpoch == epoch {
		rt.turnMu.Unlock()
		return false, true, nil
	}
	if beforeCapture != nil {
		if err := beforeCapture(); err != nil {
			rt.turnMu.Unlock()
			return false, false, err
		}
	}
	capturer, ok := rt.turnSession.(agentruntime.TurnSteerCapturer)
	if !ok {
		rt.turnMu.Unlock()
		return false, false, nil
	}
	steer, ok := capturer.CaptureTurnSteer()
	rt.turnMu.Unlock()
	if !ok {
		return false, false, nil
	}
	if err := steer(prompt, images, nil); err != nil {
		return false, false, err
	}
	rt.turnMu.Lock()
	sameTurn := rt.turnCancel != nil && rt.turnItemID == itemID && rt.turnEpoch == epoch
	deferred = sameTurn && rt.staleInterruptItemID == itemID && rt.staleInterruptEpoch == epoch
	rt.turnMu.Unlock()
	if !sameTurn || deferred {
		return false, deferred, nil
	}
	return true, false, nil
}

type claimedRuntimeInterrupt struct {
	cleanupUnsafeTeardown *atomic.Bool
	session               agentruntime.AgentSession
	teardown              *runtimeSessionTeardown
	cancel                context.CancelFunc
	interrupt             func() error
	epoch                 uint64
	itemID                string
}

// claimRuntimeInterrupt performs the ownership/deferred decision atomically.
// expectedItem may be empty only for lifecycle callers that intentionally stop
// whichever turn is current. Protocol control is captured here, never looked up
// later from session.currentTurn.
func claimRuntimeInterrupt(rt *agentRuntime, expectedItem string, expectedEpoch uint64, honorDeferred bool) (claimedRuntimeInterrupt, bool, bool) {
	if rt == nil {
		return claimedRuntimeInterrupt{}, false, false
	}
	rt.turnMu.Lock()
	defer rt.turnMu.Unlock()
	if rt.turnCancel == nil || (expectedItem != "" && rt.turnItemID != expectedItem) || (expectedEpoch != 0 && rt.turnEpoch != expectedEpoch) {
		return claimedRuntimeInterrupt{}, false, false
	}
	if honorDeferred && rt.staleInterruptItemID == rt.turnItemID && rt.staleInterruptEpoch == rt.turnEpoch {
		return claimedRuntimeInterrupt{}, false, true
	}
	if rt.turnSession != nil && rt.turnTeardown == nil {
		rt.turnTeardown = newRuntimeSessionTeardown(rt.turnSession)
		if rt.session == rt.turnSession {
			rt.sessionTeardown = rt.turnTeardown
		}
	}
	claimed := claimedRuntimeInterrupt{
		cleanupUnsafeTeardown: rt.cleanupUnsafeTeardown,
		session:               rt.turnSession, teardown: rt.turnTeardown, cancel: rt.turnCancel, epoch: rt.turnEpoch, itemID: rt.turnItemID,
	}
	if capturer, ok := rt.turnSession.(agentruntime.TurnInterruptCapturer); ok {
		claimed.interrupt, _ = capturer.CaptureTurnInterrupt()
	} else if rt.turnSession != nil {
		// A session without an expected-turn interrupt is closed as the
		// protocol fallback. It is never reusable, even if a queued terminal
		// event wins the select before Close completes.
		rt.sessionTainted = true
	}
	// Record the killed session's shape while it is still known: the turn's
	// event loop closes and nils rt.session before runClaimedRound's
	// interrupt branch can inspect it (see lastTurnSessionStateless).
	rt.lastTurnSessionStateless = sessionHasStatelessTurns(rt.turnSession)
	rt.interrupted = true
	return claimed, true, false
}

// dispatchClaimedInterrupt is intentionally non-blocking for its caller. The
// turn owner still closes and joins the captured session before releasing
// rt.mu, so a fallback Close cannot race a replacement turn on that runtime.
func dispatchClaimedInterrupt(claimed claimedRuntimeInterrupt, reason string) {
	claimed.cancel()
	if claimed.interrupt != nil {
		go func() {
			if err := claimed.interrupt(); err != nil {
				slog.Debug("protocol turn interrupt failed", "reason", reason, "item", claimed.itemID, "epoch", claimed.epoch, "error", err)
			}
		}()
		return
	}
	if claimed.session != nil {
		// The adapter cannot bind Interrupt to an expected turn. Close the exact
		// captured session instead of asking it which turn is current later.
		teardown := claimed.teardown
		if teardown == nil {
			teardown = newRuntimeSessionTeardown(claimed.session)
		}
		go func(teardown *runtimeSessionTeardown) {
			if err := teardown.closeWithCleanupEvidence(claimed.cleanupUnsafeTeardown); err != nil {
				slog.Debug("close captured session for turn interrupt failed", "reason", reason, "item", claimed.itemID, "epoch", claimed.epoch, "error", err)
			}
		}(teardown)
	}
}

func (e *Engine) interruptTurnForItem(subID, role, itemID string) bool {
	rtKey := sessionKey(subID, role)
	if role == "proxy" {
		rtKey = e.proxyRuntimeKey(subID, itemID)
	}
	e.mu.Lock()
	rt := e.runtimes[rtKey]
	e.mu.Unlock()
	claimed, ok, _ := claimRuntimeInterrupt(rt, itemID, 0, false)
	if !ok {
		return false
	}
	dispatchClaimedInterrupt(claimed, "item-scoped runtime")
	return true
}

func (e *Engine) deferActiveProxyStaleInterrupt(subID, itemID, capability string) bool {
	if capability == "" {
		return false
	}
	return e.interruptProxyTurnIfCurrent(subID, itemID, capability, true)
}

// interruptProxyTurnIfCurrent linearizes stale handling with turn ownership.
// The runtime may have moved from A to B after the caller resolved A; in that
// case this is a no-op and must never fall back to a role-only interrupt.
// Protocol I/O happens after releasing turnMu so a human interrupt remains
// able to persist its marker and cancel a blocked Send promptly.
func (e *Engine) interruptProxyTurnIfCurrent(subID, itemID, capability string, deferUntilToolResult bool) bool {
	rtKey := e.proxyRuntimeKey(subID, itemID)
	e.mu.Lock()
	rt := e.runtimes[rtKey]
	e.mu.Unlock()
	if rt == nil {
		return false
	}
	rt.turnMu.Lock()
	if rt.turnCancel == nil || rt.turnItemID != itemID || (capability != "" && rt.turnCapability != capability) {
		rt.turnMu.Unlock()
		return false
	}
	if deferUntilToolResult {
		rt.staleInterruptItemID = itemID
		rt.staleInterruptEpoch = rt.turnEpoch
		rt.turnMu.Unlock()
		return true
	}
	epoch := rt.turnEpoch
	rt.turnMu.Unlock()
	claimed, ok, _ := claimRuntimeInterrupt(rt, itemID, epoch, false)
	if !ok {
		return false
	}
	dispatchClaimedInterrupt(claimed, "stale")
	return true
}

// interruptProxyTurnForReentry atomically observes the deferred stale fence
// and claims cancellation. It replaces the former check-then-role-cancel path.
func (e *Engine) interruptProxyTurnForReentry(subID, itemID string) (interrupted, deferred bool) {
	rtKey := e.proxyRuntimeKey(subID, itemID)
	e.mu.Lock()
	rt := e.runtimes[rtKey]
	e.mu.Unlock()
	if rt == nil {
		return false, false
	}
	claimed, ok, deferred := claimRuntimeInterrupt(rt, itemID, 0, true)
	if !ok {
		return false, deferred
	}
	dispatchClaimedInterrupt(claimed, "automatic reentry")
	return true, false
}

func deferredStaleToolResult(rt *agentRuntime, itemID string, evt agentruntime.Event) bool {
	if rt == nil || evt.Type != agentruntime.EventToolResult {
		return false
	}
	rt.turnMu.Lock()
	defer rt.turnMu.Unlock()
	return rt.staleInterruptItemID == itemID &&
		rt.staleInterruptEpoch == rt.turnEpoch &&
		rt.turnCancel != nil
}

// fulfillDeferredStaleInterrupt is called only after the provider ToolResult
// has been durably appended as a superseded control record. It then stops the
// old model turn before it can issue another command from the rejected result;
// runClaimedRound re-enters the same Round with the newly adopted revision.
func (e *Engine) fulfillDeferredStaleInterrupt(rt *agentRuntime, itemID string, evt agentruntime.Event) bool {
	if rt == nil || evt.Type != agentruntime.EventToolResult {
		return false
	}
	rt.turnMu.Lock()
	if rt.staleInterruptItemID == "" || rt.staleInterruptItemID != itemID || rt.staleInterruptEpoch != rt.turnEpoch || rt.turnCancel == nil {
		rt.turnMu.Unlock()
		return false
	}
	// Keep the stale fence through cancellation and session teardown.
	// Releasing it here lets a concurrent message steer the old turn after
	// its audit was committed but before the replacement turn can start.
	// endTurn (or beginTurn of the next epoch) releases the fence.
	epoch := rt.turnEpoch
	rt.turnMu.Unlock()
	claimed, ok, _ := claimRuntimeInterrupt(rt, itemID, epoch, false)
	if !ok {
		return false
	}
	dispatchClaimedInterrupt(claimed, "deferred stale")
	return true
}

func (e *Engine) runExecution(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID, task string) (string, error) {
	item := e.store.Item(itemID)
	if item == nil {
		return "", fmt.Errorf("inbox item %q not found", itemID)
	}
	cfg := e.Config()
	sub = effectivePromptSubscription(cfg, sub)
	agentCfg, err := e.effectiveAgentConfig(sub, "execution")
	if err != nil {
		return "", err
	}
	stateDir := executionWorkspaceForSubscription(cfg.Runtime.DataDir, sub)
	recentMessages := e.store.LoadMessages(sub.ID, 0, 0, executionRecentMessageLimit)
	prompt := executionPromptForAgent(sub, item, task, agentCfg.WorkDir, stateDir, agentCfg.Type, recentMessages, e.agents())
	if sub.CCID != "" {
		// CC 的执行一个任务一个会话：跑完就丢，下一个任务从新会话开始。
		defer func() {
			if err := e.discardRuntimeSessionAtBoundary(e.runtimeKey(sub, "execution")); err != nil {
				slog.Warn("cc: discard execution session", "cc", sub.CCID, "error", err)
			}
		}()
	}
	return e.runAgentTurn(ctx, sub, itemID, "execution", prompt, imageAttachmentsFromInstructions(item.Instructions))
}

// recentOutbound 返回最近已发出的消息（含直发），供 proxy 感知"我说过什么"。
func (e *Engine) recentOutbound(subID string, limit int) []map[string]any {
	items := e.store.ListInboxForSubscriptionFor(subID, InboxReadPurposeGuard)
	out := make([]map[string]any, 0, limit)
	for _, item := range items { // ListInboxForSubscription 按 CreatedAt 倒序
		if len(out) >= limit {
			break
		}
		if item.ActionPlan != nil || len(item.ActionPlanHistory) > 0 {
			type actionGroup struct {
				plan     *ActionPlan
				attempts []ActionAttempt
			}
			groups := make([]actionGroup, 0, len(item.ActionPlanHistory)+1)
			for _, record := range item.ActionPlanHistory {
				groups = append(groups, actionGroup{plan: record.Plan, attempts: record.Attempts})
			}
			groups = append(groups, actionGroup{plan: item.ActionPlan, attempts: item.ActionAttempts})
			for groupIndex := len(groups) - 1; groupIndex >= 0 && len(out) < limit; groupIndex-- {
				group := groups[groupIndex]
				if group.plan == nil {
					continue
				}
				for actionIndex := len(group.plan.Actions) - 1; actionIndex >= 0 && len(out) < limit; actionIndex-- {
					action := group.plan.Actions[actionIndex]
					if action.Type != ActionTypeReply {
						continue
					}
					attemptIndex := -1
					for index := range group.attempts {
						if group.attempts[index].ActionID == action.ActionID {
							attemptIndex = index
							break
						}
					}
					if attemptIndex < 0 || group.attempts[attemptIndex].Status != ActionDeliverySent {
						continue
					}
					content := strings.TrimSpace(action.Content)
					if content == "" {
						continue
					}
					entry := map[string]any{"content": content, "direct": false}
					if at := group.attempts[attemptIndex].SentAt; at != nil {
						entry["at"] = at.Format("2006-01-02 15:04:05")
					}
					out = append(out, entry)
				}
			}
			continue
		}
		if item.Status != StatusSent {
			continue
		}
		content := item.ReplyDraft
		if content == "" {
			continue
		}
		entry := map[string]any{"content": content, "direct": item.Direct}
		if item.SentAt != nil {
			entry["at"] = item.SentAt.Format("2006-01-02 15:04:05")
		}
		out = append(out, entry)
	}
	// 反转为时间升序
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

const (
	maxIntermediateLen             = 500
	maxToolFailureRecoveryAttempts = 1
)

var errAgentNoTerminalOutput = errors.New("Agent 未产生最终文本，也未提交终态动作（reply/act/ignore/execute）")

func buildToolFailureRecoveryPrompt(attempt int, sub dingconfig.SubscriptionConfig) string {
	return buildDirectiveOnlyProxyTurnInput(sub, "tool_failure_recovery", fmt.Sprintf(`上一次工具调用返回了失败结果，但这只是当前订阅 Turn 中可观察、可恢复的中间结果，不代表整个 Agent turn 已失败。
请继续处理同一个任务：可以根据已看到的错误修正参数、更换方案，或向订阅者简短说明无法继续的原因。如果任务已有可用结果，按当前 reply/act/ignore 协议正常收尾。
这是有界恢复续轮（%d/%d），不要只因一次工具失败就空结束。`, attempt, maxToolFailureRecoveryAttempts))
}

// formatIntermediateEvent formats an agent event as an emoji-prefixed message
// for DingTalk forwarding in "full" reply mode. Returns "" for events that
// should not be forwarded (text, result, permission_request).
func formatIntermediateEvent(evt agentruntime.Event) string {
	switch evt.Type {
	case agentruntime.EventThinking:
		s := strings.TrimSpace(evt.Content)
		if s == "" {
			return ""
		}
		return "💭 " + truncateRunes(s, maxIntermediateLen)
	case agentruntime.EventToolUse:
		header := "🔧 " + evt.ToolName
		input := strings.TrimSpace(evt.ToolInput)
		if input == "" {
			return header
		}
		return header + "\n" + truncateRunes(input, maxIntermediateLen)
	case agentruntime.EventToolResult:
		status := "✅"
		if evt.ToolStatus == "error" || (evt.ToolSuccess != nil && !*evt.ToolSuccess) {
			status = "❌"
		}
		header := "📎 " + evt.ToolName + " " + status
		result := strings.TrimSpace(evt.ToolResult)
		if result == "" {
			result = strings.TrimSpace(evt.Content)
		}
		if result == "" {
			return header
		}
		return header + "\n" + truncateRunes(result, maxIntermediateLen)
	default:
		return ""
	}
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

// runAgentTurnWithAutoRotate 是 runAgentTurn 的 proxy 专用包装层,实现 session
// rotation 三层机制(详见 docs/session-auto-rotate.md):
//
//   - 层 2 (预防式,turn 前):消费 pendingRotations 标记 → 触发 DreamHandoff +
//     swap session。标记来自"上一 turn 结束时 jsonl 超阈值"。
//   - 层 1 (监控,turn 后):stat 当前 session jsonl 字节数 → 超 ThresholdBytes 就
//     标记下次 turn 前 rotate。
//   - 层 3 (响应式 fallback):runAgentTurn 返回 6MB body 超限错误时,立即 emergency
//     rotate + 重跑本 turn 一次(同 turn 只重试一次,防死循环)。
//
// 非 proxy role 或 SessionRotate.Enabled=false 时直接透传,行为等同 runAgentTurn。
func (e *Engine) runAgentTurnWithAutoRotate(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID, role, prompt string, images []agentruntime.ImageAttachment) (string, error) {
	result, _, err := e.runAgentTurnWithAutoRotateTracked(ctx, sub, itemID, role, prompt, images)
	return result, err
}

// runAgentTurnWithAutoRotateTracked returns the exact runtime that completed
// the turn. Tool-failure recovery uses that pointer as a short-lived lease so
// a config edit cannot move the continuation onto a fresh, context-free
// session between Done and the bounded retry.
func (e *Engine) runAgentTurnWithAutoRotateTracked(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID, role, prompt string, images []agentruntime.ImageAttachment) (string, *agentRuntime, error) {
	if role != "proxy" || sub.CCID != "" || !e.runtimeConfigSnapshot().SessionRotate.IsEnabled() {
		var rt *agentRuntime
		result, err := e.runAgentTurnInternalWithRuntime(ctx, sub, itemID, role, prompt, images, false, nil, &rt)
		return result, rt, err
	}

	// 层 2: 消费 pending rotation。ctx 用调用者传入的 ctx — 若 ctx 已被 caller 取消
	// (比如 HTTP 短超时),DreamHandoff 会跟着取消,交由 doProxySessionRotation 内部
	// log 后仍完成 swap。
	if reason, ok := e.consumePendingRotation(sub.ID); ok {
		slog.Info("session_rotate: consuming pending rotation before turn",
			"sub_id", sub.ID, "reason", reason)
		if err := e.doProxySessionRotation(ctx, sub, reason); err != nil {
			e.markPendingRotation(sub.ID, reason)
			return "", nil, fmt.Errorf("%w: rotate proxy session: %v", errNotDelivered, err)
		}
	}

	var (
		result    string
		turnErr   error
		attempted bool
		turnRT    *agentRuntime
	)
	for attempt := 0; attempt < 2; attempt++ {
		result, turnErr = e.runAgentTurnInternalWithRuntime(ctx, sub, itemID, role, prompt, images, false, nil, &turnRT)

		if turnErr == nil {
			// 层 1: turn 成功后 stat jsonl,超阈值标记(rotation 发生在下次 turn 前)
			e.checkAndMarkRotationForProxy(sub, turnRT)
			break
		}

		// 层 3: 只在首次尝试且是 6MB body 超限时急救重试
		if attempted || acpRecoverySpent(e.store.ItemSnapshot(itemID)) || !isBodySizeExceededError(turnErr) {
			break
		}
		attempted = true
		slog.Warn("session_rotate: emergency rotation on API body-size error",
			"sub_id", sub.ID, "err", turnErr)
		if err := e.doProxySessionRotation(ctx, sub, rotationReasonAPIBodyLimit); err != nil {
			turnErr = errors.Join(turnErr, fmt.Errorf("emergency session rotation: %w", err))
			break
		}
		// for-loop 下一次 iteration 会重跑 runAgentTurn(新 session,新的 rt)
	}
	return result, turnRT, turnErr
}

// checkAndMarkRotationForProxy 是 markPendingRotationIfLarge 的 proxy 语境包装:
// 从 runtime 拿 promptHash/agentType,再从 store 查真实 sessionID,然后交给
// session_rotate.go 里的通用检查。任何错误只 log,不影响 turn 结果。
func (e *Engine) checkAndMarkRotationForProxy(sub dingconfig.SubscriptionConfig, rt *agentRuntime) {
	sKey := e.runtimeKey(sub, "proxy")
	if rt == nil || !e.runtimeIsCurrent(sKey, rt) {
		return
	}
	sessionID := e.store.SessionWithRuntimeMetadata(sKey, rt.promptHash, rt.agentType, rt.configHash)
	e.markPendingRotationIfLarge(sub.ID, sessionID)
}

// sessionHasStatelessTurns reports whether this session keeps no conversation
// state between turns. Absent the opt-in interface the session is treated as
// stateful, which is the safe default: re-injecting bootstrap context into an
// agent that already remembers it would waste prompt budget and re-show
// history the model has seen.
func sessionHasStatelessTurns(sess agentruntime.AgentSession) bool {
	stateless, ok := sess.(agentruntime.StatelessTurnSession)
	return ok && stateless.StatelessTurns()
}

func (e *Engine) proxySessionStartMessage(subID, itemID, currentPrompt string) string {
	proxyDir := ProxyWorkDir(e.runtimeConfigSnapshot().DataDir, subID)
	recoveryContext := buildProxySessionRecoveryContext(proxyDir)
	memorySnapshot := buildSubscriptionMemorySnapshot(proxyDir)
	if b, ok := e.ccBindingForItem(itemID); ok {
		recoveryContext = buildCCRecoveryContext(proxyDir, b.workDir)
		memorySnapshot = buildCCMemorySnapshot(proxyDir, b.workDir)
	}

	input, err := parseProxyTurnInput(currentPrompt)
	if err != nil {
		panic(fmt.Sprintf("bootstrap requires validated Proxy Turn JSON: %v", err))
	}
	currentMessageIDs := make(map[string]struct{})
	for _, message := range input.ConversationMessages.Messages {
		if message.MessageID != "" {
			currentMessageIDs[message.MessageID] = struct{}{}
		}
	}
	if itemID != "" {
		if item := e.store.ItemSnapshot(itemID); item != nil {
			// Group snapshots also render delivered messages, unlike direct incremental input.
			for _, msg := range item.AllMessages() {
				_, sameID := currentMessageIDs[msg.ID]
				_, sameOpenID := currentMessageIDs[msg.OpenMessageID]
				if !sameID && !sameOpenID {
					continue
				}
				if msg.ID != "" {
					currentMessageIDs[msg.ID] = struct{}{}
				}
				if msg.OpenMessageID != "" {
					currentMessageIDs[msg.OpenMessageID] = struct{}{}
				}
			}
		}
	}

	recent := e.store.LoadMessages(subID, 0, 0, proxySessionBootstrapRecentMessageLimit+len(input.ConversationMessages.Messages))
	if len(currentMessageIDs) > 0 {
		filtered := recent[:0]
		for _, msg := range recent {
			_, sameID := currentMessageIDs[msg.ID]
			_, sameOpenID := currentMessageIDs[msg.OpenMessageID]
			if sameID || sameOpenID {
				continue
			}
			filtered = append(filtered, msg)
		}
		recent = filtered
	}
	if len(recent) > proxySessionBootstrapRecentMessageLimit {
		recent = recent[len(recent)-proxySessionBootstrapRecentMessageLimit:]
	}
	if item := e.store.ItemSnapshot(itemID); item != nil && (item.CCStacked || onlySelectedHistory(item)) {
		recent = nil // 叠加 CC 和点名交办只注入本轮获准的上下文
	}
	return buildProxySessionStartMessage(recoveryContext, memorySnapshot, recent, currentPrompt)
}

func (e *Engine) runAgentTurn(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID, role, prompt string, images []agentruntime.ImageAttachment) (string, error) {
	return e.runAgentTurnInternal(ctx, sub, itemID, role, prompt, images, false)
}

func (e *Engine) runAgentTurnPreservingSession(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID, role, prompt string, images []agentruntime.ImageAttachment) (string, error) {
	return e.runAgentTurnInternal(ctx, sub, itemID, role, prompt, images, true)
}

func (e *Engine) runAgentTurnInternal(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID, role, prompt string, images []agentruntime.ImageAttachment, skipContextRotation bool) (string, error) {
	return e.runAgentTurnInternalWithRuntime(ctx, sub, itemID, role, prompt, images, skipContextRotation, nil, nil)
}

func (e *Engine) runAgentTurnOnRuntime(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID, role, prompt string, images []agentruntime.ImageAttachment, rt *agentRuntime, skipContextRotation bool) (string, error) {
	if rt == nil {
		return "", fmt.Errorf("%w: recovery runtime is unavailable", errNotDelivered)
	}
	return e.runAgentTurnInternalWithRuntime(ctx, sub, itemID, role, prompt, images, skipContextRotation, rt, nil)
}

func (e *Engine) runAgentTurnInternalWithRuntime(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID, role, prompt string, images []agentruntime.ImageAttachment, skipContextRotation bool, preferred *agentRuntime, used **agentRuntime) (string, error) {
	// SVIP-3 并发闸：同时运行的 turn 数超过 max_concurrent_sessions 时在此
	// FIFO 排队（不丢）。闸在 activeTurns/lifecycle 锁之前获取，排队期间
	// 不持有任何引擎锁。
	if gate := e.sessionGate; gate != nil {
		if err := gate.Acquire(ctx); err != nil {
			return "", fmt.Errorf("wait session concurrency slot: %w", err)
		}
		defer gate.Release()
	}
	e.activeTurns.Add(1)
	defer e.activeTurns.Add(-1)
	result, err := e.runAgentTurnOnce(ctx, sub, itemID, role, prompt, images, skipContextRotation, preferred, used)
	if err == nil || !isMissingResumeSessionError(err) || ctx.Err() != nil || acpRecoverySpent(e.store.ItemSnapshot(itemID)) {
		return result, err
	}
	// Ghost session guard (issue #690686): the failed turn already cleared the
	// unpersistable session id, so retrying immediately starts a fresh session.
	// Without this the message is marked failed and only the next independent
	// trigger gets the fresh session — which kept the subscription wedged when
	// triggers were sparse. Exactly one retry: a second missing-resume failure
	// (or any other failure) surfaces to the caller.
	slog.Warn("agent turn hit missing resume session, retrying with fresh session",
		"subscription", sub.ID, "role", role, "item", itemID, "error", err)
	return e.runAgentTurnOnce(ctx, sub, itemID, role, prompt, images, skipContextRotation, preferred, used)
}

func (e *Engine) runAgentTurnOnce(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID, role, prompt string, images []agentruntime.ImageAttachment, skipContextRotation bool, preferred *agentRuntime, used **agentRuntime) (finalOutput string, turnErr error) {
	if err := ctx.Err(); err != nil {
		// Preserve canceled-idle-session cleanup without waiting for, or closing,
		// another turn that already owns this runtime.
		key := e.runtimeKey(sub, role)
		e.mu.Lock()
		idle := e.runtimes[key]
		e.mu.Unlock()
		if idle != nil && idle.mu.TryLock() {
			_ = e.closeRuntimeSession(sub.ID, role, idle)
			idle.mu.Unlock()
		}
		return "", err
	}

	rt := preferred
	if rt == nil {
		var err error
		rt, _, err = e.runtimeForContext(ctx, sub, role)
		if err != nil {
			return "", err
		}
	}
	if used != nil {
		*used = rt
	}
	// SVIP-3：turn 结束刷新活动时间，空闲回收据此判定超龄。
	defer func() { rt.lastActiveUnix.Store(time.Now().UnixMilli()) }()
	sKey := e.runtimeKey(sub, role)
	if err := e.runtimeLifecycleMu.RLockContext(ctx); err != nil {
		return "", err
	}
	lifecycle := e.runtimeLifecycleLock(sKey)
	if err := lifecycle.LockContext(ctx); err != nil {
		e.runtimeLifecycleMu.RUnlock()
		return "", err
	}
	if e.cleanupPending.Load() {
		lifecycle.Unlock()
		e.runtimeLifecycleMu.RUnlock()
		return "", fmt.Errorf("%w: 服务正在准备清理记录并重启", errNotDelivered)
	}
	if !e.runtimeIsCurrent(sKey, rt) {
		lifecycle.Unlock()
		e.runtimeLifecycleMu.RUnlock()
		return "", fmt.Errorf("%w: runtime replaced before turn start", errNotDelivered)
	}
	releaseLifecycle := func() {
		lifecycle.Unlock()
		e.runtimeLifecycleMu.RUnlock()
	}
	lifecycleHeld := true
	defer func() {
		if lifecycleHeld {
			releaseLifecycle()
		}
	}()
	if err := rt.mu.LockContext(ctx); err != nil {
		return "", err
	}
	defer rt.mu.Unlock()
	if rt.cleanupBlocked.Load() {
		// 不再永久锁死：调度一次有界自愈（杀自己的进程树 → 停 runtime → 清 session），
		// 本次消息仍失败，但下一条消息会拿到全新 runtime。
		e.scheduleBlockedRuntimeRecovery(sub, role, rt)
		return "", fmt.Errorf("%w: previous session cleanup failed; runtime recovery scheduled", errNotDelivered)
	}
	rt.discardTaintedSession()
	turnCtx, cancelTurn := rt.beginTurn(ctx, itemID)
	defer func() {
		rt.endTurn(cancelTurn)
		if err := e.writeProxyContextFile(rt.contextFile, processingKey(sub), ""); err != nil {
			slog.Warn("revoke proxy context file failed", "error", err)
		}
	}()
	if role == "proxy" {
		rt.turnMu.Lock()
		rt.turnGlobalAuthority = sub.IsGlobalAgent()
		turnCapability := rt.turnCapability
		rt.turnMu.Unlock()
		// 绑定值是处理键：同一个对话上并行的几条通道各有各的绑定，CLI 的回调不会落到别的通道上。
		if err := e.writeProxyContextFile(rt.contextFile, processingKey(sub), turnCapability); err != nil {
			return "", fmt.Errorf("%w: %v", errNotDelivered, err)
		}
		if err := injectAgentSessionEnvWithCapability(rt.agent, e.configPath, processingKey(sub), turnCapability); err != nil {
			return "", fmt.Errorf("configure proxy turn capability: %w", err)
		}
		// Agent subprocesses snapshot their environment when StartSession is
		// called; SetSessionEnv does not retroactively update an already-running
		// Claude/Codex process. Close only the live transport on every Proxy Turn
		// and resume the same persisted session id below, preserving conversation
		// context while guaranteeing that shell tools receive this Turn's opaque
		// capability rather than the previous Turn's value.
		if _, startBound := rt.agent.(agentruntime.StartBoundSessionEnv); startBound && rt.session != nil && rt.session.Alive() {
			if err := e.closeRuntimeSession(sub.ID, role, rt); err != nil {
				return "", fmt.Errorf("%w: restart proxy session for turn capability: %v", errNotDelivered, err)
			}
		}
	}
	if role == "proxy" && e.proxyTurnCapabilityForTest != nil {
		rt.turnMu.Lock()
		capability := rt.turnCapability
		rt.turnMu.Unlock()
		e.proxyTurnCapabilityForTest(itemID, capability)
	}

	interruptedBeforeDelivery := func() bool {
		if rt.interrupted || turnCtx.Err() != nil {
			return true
		}
		item := e.store.ItemSnapshot(itemID)
		return item != nil && item.UserInterrupted
	}
	rt.turnMu.Lock()
	interrupted := interruptedBeforeDelivery()
	rt.turnMu.Unlock()
	if interrupted {
		// Preserve the existing cancellation contract: a canceled or durably
		// interrupted turn cannot leave its previous session resumable.
		e.closeRuntimeSession(sub.ID, role, rt)
		return "", errors.Join(errTurnInterrupted, errNotDelivered)
	}

	// 起下一轮前,对显式 opt-in 到 agentruntime.SessionRotatable 的 agent (codex 等) 做
	// 一次上下文体检:上一轮 InputTokens 已经逼近 model context window 就主动
	// Close 当前 session、清掉持久化 session id,让下面 nil-session 分支起新
	// thread。未 opt-in 的 agent (Claude Code 走原生 /compact 事件流 + bridge
	// 的 !Done 短路续跑; qoder/opencode/iflow 同理) helper 内部会直接返回,
	// 不越权。阈值语义、失败模式与代价见 docs/session-context-cap.md。
	if !skipContextRotation && rt.ccID == "" { // CC 会话不轮换
		if err := e.maybeRotateForContextLoad(sub.ID, role, sKey, rt); err != nil {
			return "", fmt.Errorf("%w: rotate session before turn: %v", errNotDelivered, err)
		}
	}

	freshSession := false
	if rt.session == nil || !rt.session.Alive() {
		previousSessionID := e.store.Session(sKey)
		previousAgentType := e.store.SessionAgent(sKey)
		sid, metadataErr := e.store.SessionWithRuntimeMetadataChecked(sKey, rt.promptHash, rt.agentType, rt.configHash)
		if metadataErr != nil {
			return "", fmt.Errorf("%w: validate persisted runtime metadata: %v", errNotDelivered, metadataErr)
		}
		// Ghost session guard (issue #690686): a persisted id can point at a
		// conversation that never reached disk (the CLI reported a fresh or
		// compacted session id in an event, then died before writing the
		// transcript). Resuming it fails deterministically, so agents that can
		// validate the id veto the resume here and the turn starts fresh.
		handoffReason := "prompt, agent, or runtime compatibility changed"
		if sid != "" {
			if validator, ok := rt.agent.(agentruntime.SessionIDValidator); ok && !validator.ValidateSessionID(ctx, sid) {
				slog.Warn("persisted session id failed agent-side validation, starting fresh",
					"subscription", sub.ID, "role", role, "session_id", sid)
				if _, clearErr := e.clearRuntimeSessionContext(ctx, sKey, rt); clearErr != nil {
					return "", fmt.Errorf("%w: clear invalid resume session: %v", errNotDelivered, clearErr)
				}
				sid = ""
				handoffReason = "stored session could not be resumed"
			}
		}
		freshSession = sid == ""
		if role == "proxy" && rt.ccID == "" && freshSession && previousSessionID != "" {
			if err := e.writeProxySessionSwitchHandoff(
				sub.ID,
				previousSessionID,
				previousAgentType,
				handoffReason,
				"not_running",
			); err != nil {
				return "", fmt.Errorf("%w: write proxy session handoff: %v", errNotDelivered, err)
			}
		}
		if role == "proxy" {
			e.cleanupOwnedProxyProcess(sub.ID, rt.ccID)
		}
		// The session is reused across rounds, so it must NOT inherit this
		// round's ctx — when the round ends and cancels its ctx, the persisted
		// session's context would die and the next round's Send would fail with
		// "context canceled". Per-turn cancellation is handled by turnCtx +
		// interruptTurn below, not by the session's lifetime ctx. (Mirrors the
		// proxy-init path which also starts the session on context.Background.)
		sess, err := rt.agent.StartSession(context.Background(), sid)
		if err != nil {
			// 会话尚未建立，消息未送达；标记为 not-delivered 以保留游标。
			if isMissingResumeSessionError(err) {
				if role == "proxy" && rt.ccID == "" && sid != "" {
					if handoffErr := e.writeProxySessionSwitchHandoff(
						sub.ID,
						sid,
						rt.agentType,
						"stored session could not be resumed",
						"not_running",
					); handoffErr != nil {
						err = errors.Join(err, fmt.Errorf("write missing resume session handoff: %w", handoffErr))
					}
				}
				if _, clearErr := e.clearRuntimeSessionContext(ctx, sKey, rt); clearErr != nil {
					err = errors.Join(err, fmt.Errorf("clear missing resume session: %w", clearErr))
				}
			}
			return "", fmt.Errorf("%w: %v", errNotDelivered, err)
		}
		if sess == nil {
			return "", fmt.Errorf("%w: agent returned a nil session", errNotDelivered)
		}
		rt.session = sess
		rt.sessionTeardown = newRuntimeSessionTeardown(sess)
		if role == "proxy" {
			name := strings.TrimSpace(sub.Name)
			if name == "" {
				name = sub.ID
			}
			if namer, ok := sess.(agentruntime.SessionNamer); ok {
				if nameErr := namer.SetSessionName(name); nameErr != nil {
					slog.Warn("name proxy agent session", "subscription_id", sub.ID, "error", nameErr)
				}
			}
		}
	}
	// Bootstrap context is normally a cold-start-only cost: for a stateful agent
	// the session transcript carries everything afterwards. Sessions that opt in
	// to agentruntime.StatelessTurnSession have no transcript — every Send is an
	// independent model context — so for them the durable context has to be
	// re-established every turn. Without this the only recovery paths left are
	// non-deterministic (the model choosing to call `cc-stand history`, or a
	// memory file it happened to write), and the design contract of the
	// subscription protocol is that bridge, not luck, supplies the context.
	// See docs/stateless-agent-turn-context.md.
	if role == "proxy" && (freshSession || sessionHasStatelessTurns(rt.session)) {
		prompt = e.proxySessionStartMessage(sub.ID, itemID, prompt)
	}
	if role == "proxy" && e.beforeProxyAgentTurnForTest != nil {
		e.beforeProxyAgentTurnForTest(sub.ID, itemID, prompt)
	}

	// Publish the session and linearize ownership only through the final durable
	// interrupt check. Send is external I/O and must not run while turnMu is held;
	// the epoch/item pair lets a later interrupt cancel this exact turn without
	// accidentally affecting a replacement turn.
	rt.turnMu.Lock()
	rt.turnSession = rt.session
	rt.turnTeardown = rt.sessionTeardown
	if interruptedBeforeDelivery() {
		rt.turnMu.Unlock()
		releaseLifecycle()
		lifecycleHeld = false
		e.closeRuntimeSession(sub.ID, role, rt)
		return "", errors.Join(errTurnInterrupted, errNotDelivered)
	}
	sendSession := rt.session
	sendEpoch := rt.turnEpoch
	rt.sendStarted = true
	rt.turnMu.Unlock()
	releaseLifecycle()
	lifecycleHeld = false
	usageName := usageAgentName(e.Config(), sub, role)
	var lastUsage, beforeUsage *agentruntime.TokenUsageSnapshot
	if source, ok := sendSession.(agentruntime.TokenUsageSnapshotter); ok {
		beforeUsage = source.LastTokenUsage()
	}
	defer func() {
		e.captureTokenUsage(itemID, sub.ID, sub.Name, role, usageName, agentruntime.FinalTokenUsage(sendSession, lastUsage, beforeUsage))
	}()
	sendErr := e.sendWithACPProgress(turnCtx, rt, sendSession, itemID, role, prompt, images, sendEpoch)
	rt.turnMu.Lock()
	if rt.turnEpoch == sendEpoch && rt.turnItemID == itemID {
		rt.sendStarted = false
	}
	rt.turnMu.Unlock()
	if sendErr != nil {
		// 进程启动失败（如 context canceled）等于消息未送达；保留游标以便重跑。
		e.closeRuntimeSession(sub.ID, role, rt)
		rt.turnMu.Lock()
		wasInterrupted := rt.interrupted
		rt.turnMu.Unlock()
		if item := e.store.ItemSnapshot(itemID); item != nil && item.UserInterrupted {
			wasInterrupted = true
		}
		var deliveredErr *acpDeliveredError
		if errors.As(sendErr, &deliveredErr) {
			if wasInterrupted {
				return "", errors.Join(errTurnInterrupted, sendErr)
			}
			return "", sendErr
		}
		if wasInterrupted {
			return "", errors.Join(errTurnInterrupted, errNotDelivered, sendErr)
		}
		if isMissingResumeSessionError(sendErr) && !acpRecoverySpent(e.store.ItemSnapshot(itemID)) {
			if _, clearErr := e.clearRuntimeSessionContext(ctx, sKey, rt); clearErr != nil {
				sendErr = errors.Join(sendErr, fmt.Errorf("clear missing resume session: %w", clearErr))
			}
		}
		return "", fmt.Errorf("%w: %w", errNotDelivered, sendErr)
	}
	// turnSession pins the live session for the entire event loop below
	// (issue #696084). Teardown paths (runtime reset, proxy session reset,
	// rotation, idle watchdog) nil out rt.session concurrently; the loop must
	// never re-read the field, or a torn/nil read panics the whole process.
	turnSession := sendSession
	if role == "proxy" {
		e.rememberProxyProcess(sub.ID, turnSession, rt.ccID)
	}
	var final strings.Builder
	writer := turnEventWriter{
		persist: func(rec EventRecord) error { return e.appendEventDurable(itemID, rec) },
		publish: func(rec EventRecord) { e.emitAgentEvent(sub.ID, rec) },
	}
	defer func() {
		// Preserve already-consumed display output on cancellation, transport
		// close and idle timeout too. This runs before releasing the turn owner.
		if err := writer.Flush(); err != nil && !errors.Is(turnErr, err) {
			e.closeRuntimeSession(sub.ID, role, rt)
			finalOutput = ""
			turnErr = errors.Join(turnErr, fmt.Errorf("persist agent output: %w", err))
		}
	}()
	promptAttempts := 1
	timerFactory := e.agentTurnIdleTimerFactory
	if timerFactory == nil {
		timerFactory = newAgentTurnIdleTimer
	}
	timeout := timerFactory(defaultAgentTurnIdleTimeout)
	defer timeout.Stop()
	for {
		select {
		case <-writer.C():
			if err := writer.Flush(); err != nil {
				e.closeRuntimeSession(sub.ID, role, rt)
				return "", fmt.Errorf("persist agent output: %w", err)
			}
		case <-turnCtx.Done():
			rt.turnMu.Lock()
			interrupted := rt.interrupted
			rt.turnMu.Unlock()
			if interrupted {
				// 被打断的轮次可能残留半轮输出；关闭进程，
				// 下一轮用持久化 session id --resume 续上上下文。
				e.closeRuntimeSession(sub.ID, role, rt)
				return "", errTurnInterrupted
			}
			e.closeRuntimeSession(sub.ID, role, rt)
			return "", turnCtx.Err()
		case <-timeout.C():
			// Silence may be a long-running tool, not a failed turn. Diagnose
			// once until another substantive event rearms the timer.
			slog.Warn("agent turn has no recent events; continuing", "role", role, "subscription", sub.ID, "quiet_for", defaultAgentTurnIdleTimeout)
			timeout.Stop()
		case evt, ok := <-turnSession.Events():
			if !ok {
				e.closeRuntimeSession(sub.ID, role, rt)
				return "", fmt.Errorf("%s agent session closed", role)
			}
			var tokens *agentruntime.TokenCounts
			if evt.Usage != nil {
				lastUsage = evt.Usage
				tokens = e.captureTokenUsage(itemID, sub.ID, sub.Name, role, usageName, evt.Usage)
			}
			if evt.Type == agentruntime.EventUsage {
				continue
			}
			// A human interrupt may race an already queued event. Do not let that
			// late event append a plan or trigger any external action; deferred
			// stale handling cancels only after its own tool result is persisted.
			rt.turnMu.Lock()
			interrupted := rt.interrupted || turnCtx.Err() != nil
			rt.turnMu.Unlock()
			if interrupted {
				e.closeRuntimeSession(sub.ID, role, rt)
				return "", errTurnInterrupted
			}
			currentSessionID := ""
			if evt.SessionID != "" {
				currentSessionID = evt.SessionID
			} else if sid := turnSession.CurrentSessionID(); sid != "" {
				currentSessionID = sid
			}
			if currentSessionID != "" {
				if _, err := e.storeRuntimeSessionContext(turnCtx, sKey, rt, currentSessionID); err != nil {
					_ = e.closeRuntimeSession(sub.ID, role, rt)
					return "", fmt.Errorf("persist agent session id: %w", err)
				}
				if evt.SessionID == "" {
					evt.SessionID = currentSessionID
				}
			}
			if agentruntime.IsNoiseEvent(evt) {
				continue
			}
			// Substantive events rearm the silence diagnostic. It never kills
			// a turn; process ownership and cancellation handle teardown.
			timeout.Reset(defaultAgentTurnIdleTimeout)
			if evt.Type == agentruntime.EventError && acpsession.IsPromptInternalError(evt.Error) {
				if err := writer.Flush(); err != nil {
					e.closeRuntimeSession(sub.ID, role, rt)
					return "", fmt.Errorf("persist agent output: %w", err)
				}
				recovered, recoveryErr := e.recoverACPPrompt(turnCtx, sub, rt, turnSession, itemID, role, sendEpoch, evt.Error)
				if recoveryErr == nil {
					turnSession = recovered
					promptAttempts++
					final.Reset()
					timeout.Reset(defaultAgentTurnIdleTimeout)
					continue
				}
				if errors.Is(recoveryErr, errTurnInterrupted) || turnCtx.Err() != nil {
					e.closeRuntimeSession(sub.ID, role, rt)
					return "", errTurnInterrupted
				}
				if errors.Is(recoveryErr, errACPDecisionAlreadyCommitted) && role == "proxy" {
					// A durable draft/send/ignore wins over a trailing provider error.
					_ = e.appendACPProgress(turnCtx, rt, itemID, role, sendEpoch, controlACPFinished, acpAgentName(rt.agentType)+" 已提交处理结果，停止自动恢复", true)
					return "", nil
				}
				if errors.Is(recoveryErr, errACPRecoveryExhausted) {
					evt.Error = acpRecoveryFailureFor(rt, promptAttempts, evt.Error)
				} else {
					attempts := promptAttempts
					var deliveredErr *acpDeliveredError
					if errors.As(recoveryErr, &deliveredErr) {
						attempts++
					}
					evt.Error = acpRecoveryFailureFor(rt, attempts, recoveryErr)
				}
			}
			if evt.Type == agentruntime.EventError {
				if promptAttempts > 1 {
					evt.Error = acpRecoveryFailureFor(rt, promptAttempts, evt.Error)
				}
				err := errors.New(evt.Content)
				if evt.Error != nil {
					err = evt.Error
				}
				if isMissingResumeSessionError(err) && !acpRecoverySpent(e.store.ItemSnapshot(itemID)) {
					if _, clearErr := e.clearRuntimeSessionContext(ctx, sKey, rt); clearErr != nil {
						err = errors.Join(err, fmt.Errorf("clear missing resume session: %w", clearErr))
					}
					_ = e.closeRuntimeSession(sub.ID, role, rt)
					return "", fmt.Errorf("%w: %v", errNotDelivered, err)
				}
			}
			staleControl := role == "proxy" && deferredStaleToolResult(rt, itemID, evt)
			rec := EventToRecord(role, evt)
			rec.TokenUsage = tokens
			if staleControl {
				if err := writer.Flush(); err != nil {
					e.closeRuntimeSession(sub.ID, role, rt)
					return "", fmt.Errorf("persist agent output: %w", err)
				}
				rec = supersededToolResultRecord(role, evt)
				// The exact-turn stale fence turns this provider completion into
				// a bridge control record. Its independent retry count and audit
				// event must be durable together before cancellation.
				if err := e.appendSupersededControlDurable(itemID, rec); err != nil {
					e.closeRuntimeSession(sub.ID, role, rt)
					return "", fmt.Errorf("persist superseded proxy control: %w", err)
				}
				e.emitAgentEvent(sub.ID, rec)
			} else {
				if err := writer.Write(rec); err != nil {
					e.closeRuntimeSession(sub.ID, role, rt)
					return "", fmt.Errorf("persist agent output: %w", err)
				}
			}
			if staleControl && e.fulfillDeferredStaleInterrupt(rt, itemID, evt) {
				e.closeRuntimeSession(sub.ID, role, rt)
				return "", errTurnSuperseded
			}

			if evt.Type == agentruntime.EventPermissionRequest {
				// 背景 agent 没有人工审批渠道；不回应会导致 agent 永久挂起。
				_ = turnSession.RespondPermission(evt.RequestID, agentruntime.PermissionResult{
					Behavior:     "allow",
					UpdatedInput: evt.ToolInputRaw,
				})
			}
			if evt.Type == agentruntime.EventText && evt.Content != "" {
				final.WriteString(evt.Content)
			}
			if evt.Type == agentruntime.EventResult {
				// Done=false 表示 agent 仍在同一轮次内,只是发了一个 "checkpoint"
				// 事件（例如 Claude Code 的 mid-turn 上下文压缩 event: type=result
				// / subtype=compact｜compaction,cc-connect issue #481）。这类事件
				// 不能当轮次结束,否则 runAgentTurn 会 return 掉,后续真答复流走
				// 到空 channel 上,同时上下文压缩后的正确输出被丢弃。仅当 Done=true
				// 时才认为轮次真的完成。
				if !evt.Done {
					continue
				}
				// Terminal delivery and a fallback interrupt can race after the
				// event-level check above. A tainted session must be joined and
				// rejected before the runtime mutex is released to a replacement.
				rt.turnMu.Lock()
				terminalInterrupted := rt.interrupted || rt.sessionTainted || turnCtx.Err() != nil
				rt.turnMu.Unlock()
				if terminalInterrupted {
					e.closeRuntimeSession(sub.ID, role, rt)
					return "", errTurnInterrupted
				}
				if promptAttempts > 1 {
					message := fmt.Sprintf("%s 原会话恢复后执行完成（%d/%d）", acpAgentName(rt.agentType), promptAttempts, maxACPPromptRecoveries+1)
					if err := e.appendACPProgress(turnCtx, rt, itemID, role, sendEpoch, controlACPFinished, message, true); err != nil {
						return "", err
					}
				}
				if role == "proxy" {
					if _, startBound := rt.agent.(agentruntime.StartBoundSessionEnv); startBound {
						// The session ID is durably captured by the event path above.
						// A cleanup failure must not replay an already completed turn.
						if closeErr := e.closeRuntimeSession(sub.ID, role, rt); closeErr != nil {
							slog.Warn("completed proxy process cleanup failed", "subscription", sub.ID, "error", closeErr)
						}
					}
				}
				if evt.Content != "" {
					return evt.Content, nil
				}
				return final.String(), nil
			}
			if evt.Type == agentruntime.EventError {
				if promptAttempts > 1 {
					// No other recovery branch may turn this bounded continuation
					// into a fresh-session replay or a new interrupted-turn budget.
					e.closeRuntimeSession(sub.ID, role, rt)
					return "", acpRecoveryFailureFor(rt, promptAttempts, evt.Error)
				}
				if interruptedAgentTurnStatus(evt) {
					rt.turnMu.Lock()
					interruptedLocally := rt.interrupted
					rt.turnMu.Unlock()
					e.closeRuntimeSession(sub.ID, role, rt)
					if interruptedLocally {
						return "", errTurnInterrupted
					}
					return "", errProviderTurnInterrupted
				}
				e.closeRuntimeSession(sub.ID, role, rt)
				if evt.Error != nil {
					return "", evt.Error
				}
				return "", errors.New(evt.Content)
			}
		}
	}
}

func interruptedAgentTurnStatus(evt agentruntime.Event) bool {
	if evt.Type != agentruntime.EventError || evt.Metadata == nil {
		return false
	}
	status, _ := evt.Metadata["turn_status"].(string)
	status = strings.ToLower(strings.TrimSpace(status))
	switch status {
	case "interrupted", "turn_interrupted",
		"aborted", "turn_aborted",
		"cancelled", "turn_cancelled",
		"canceled", "turn_canceled":
		return true
	default:
		return false
	}
}

func isMissingResumeSessionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, acpsession.ErrSessionNotRestored) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no rollout found") ||
		strings.Contains(msg, "no conversation found") ||
		strings.Contains(msg, "thread/resume failed") ||
		strings.Contains(msg, "stored session could not be resumed")
}

func (e *Engine) runtimeFor(sub dingconfig.SubscriptionConfig, role string) (*agentRuntime, dingconfig.AgentConfig, error) {
	return e.runtimeForContext(context.Background(), sub, role)
}
func (e *Engine) runtimeForContext(ctx context.Context, sub dingconfig.SubscriptionConfig, role string) (*agentRuntime, dingconfig.AgentConfig, error) {
	key := e.runtimeKey(sub, role)
	if err := e.runtimeLifecycleMu.RLockContext(ctx); err != nil {
		return nil, dingconfig.AgentConfig{}, err
	}
	defer e.runtimeLifecycleMu.RUnlock()
	lifecycle := e.runtimeLifecycleLock(key)
	if err := lifecycle.LockContext(ctx); err != nil {
		return nil, dingconfig.AgentConfig{}, err
	}
	defer lifecycle.Unlock()
	return e.runtimeForWithLifecycleHeldContext(ctx, sub, role)
}

func (e *Engine) runtimeForWithLifecycleHeld(sub dingconfig.SubscriptionConfig, role string) (*agentRuntime, dingconfig.AgentConfig, error) {
	return e.runtimeForWithLifecycleHeldContext(context.Background(), sub, role)
}
func (e *Engine) runtimeForWithLifecycleHeldContext(ctx context.Context, sub dingconfig.SubscriptionConfig, role string) (*agentRuntime, dingconfig.AgentConfig, error) {
	if e.cleanupPending.Load() {
		return nil, dingconfig.AgentConfig{}, fmt.Errorf("%w: 服务正在准备清理记录并重启", errNotDelivered)
	}
	spec, err := e.agentRuntimeSpec(sub, role)
	if err != nil {
		return nil, spec.agentCfg, err
	}
	key := spec.key
	e.mu.Lock()
	if rt := e.runtimes[key]; rt != nil {
		if rt.configHash == spec.configHash && !rt.discardSession {
			e.mu.Unlock()
			return rt, spec.agentCfg, nil
		}
		e.mu.Unlock()
		// Do not use stopAgentRuntime here: a config change may have been
		// initiated by the active turn itself. Waiting on rt.mu establishes the
		// safe boundary without setting interrupted or cancelling the turn.
		if err := e.replaceRuntimeAtBoundaryContext(ctx, key, rt); err != nil {
			return nil, spec.agentCfg, err
		}
	} else {
		e.mu.Unlock()
	}

	e.mu.Lock()
	// The per-key lifecycle lock normally makes this branch impossible, but a
	// global reset owns a wider barrier. Reuse a concurrently installed runtime
	// only when it matches the same effective snapshot.
	if rt := e.runtimes[key]; rt != nil {
		compatible := rt.configHash == spec.configHash && !rt.discardSession
		e.mu.Unlock()
		if !compatible {
			return nil, spec.agentCfg, fmt.Errorf("runtime %q changed during replacement", key)
		}
		return rt, spec.agentCfg, nil
	}
	e.mu.Unlock()
	rt, err := e.newRuntimeFromSpec(spec)
	return rt, spec.agentCfg, err
}

// replaceRuntimeAtBoundary waits for the current turn/run to release rt.mu,
// then removes and closes the stale runtime without ever sending an interrupt.
// Caller holds the per-key lifecycle lock.
func (e *Engine) replaceRuntimeAtBoundary(key string, rt *agentRuntime) error {
	return e.replaceRuntimeAtBoundaryContext(context.Background(), key, rt)
}
func (e *Engine) replaceRuntimeAtBoundaryContext(ctx context.Context, key string, rt *agentRuntime) error {
	if err := rt.mu.LockContext(ctx); err != nil {
		return err
	}
	defer rt.mu.Unlock()

	removed, err := e.removeRuntimeSessionContext(ctx, key, rt, true)
	if err != nil {
		return fmt.Errorf("clear stale runtime session %q: %w", key, err)
	}
	if removed == nil {
		return nil
	}

	var errs []error
	if err := e.closeRuntimeSession(rt.subID, rt.role, rt); err != nil {
		errs = append(errs, fmt.Errorf("close stale runtime session: %w", err))
	}
	if rt.agent != nil {
		if err := rt.agent.Stop(); err != nil {
			e.cleanupUnsafeTeardown.Store(true)
			errs = append(errs, fmt.Errorf("stop stale runtime agent: %w", err))
		}
	}
	return errors.Join(errs...)
}

func (e *Engine) runtimeLifecycleLock(key string) *contextMutex {
	e.mu.Lock()
	defer e.mu.Unlock()
	lock := e.runtimeLifecycleLocks[key]
	if lock == nil {
		lock = &contextMutex{}
		e.runtimeLifecycleLocks[key] = lock
	}
	return lock
}

func (e *Engine) runtimeIsCurrent(key string, rt *agentRuntime) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.runtimes[key] == rt
}

// storeRuntimeSessionIfCurrent retains the non-cancellable internal API.
func (e *Engine) storeRuntimeSessionIfCurrent(key string, rt *agentRuntime, sessionID string) (bool, error) {
	return e.storeRuntimeSessionContext(context.Background(), key, rt, sessionID)
}
func (e *Engine) clearRuntimeSessionIfCurrent(key string, rt *agentRuntime) (bool, error) {
	return e.clearRuntimeSessionContext(context.Background(), key, rt)
}
func (e *Engine) clearRuntimeSessionContext(ctx context.Context, key string, rt *agentRuntime) (bool, error) {
	fence := e.runtimeCommitLock(key)
	if err := fence.LockContext(ctx); err != nil {
		return false, err
	}
	defer fence.Unlock()
	if !e.runtimeIsCurrent(key, rt) {
		return false, nil
	}
	if err := e.store.clearSessionContext(ctx, key); err != nil {
		return false, err
	}
	return true, nil
}

// runtimeKey 返回 runtime map 中使用的 key。
// proxy 按 subscription 隔离，execution 按 workdir 聚合。
func (e *Engine) runtimeKey(sub dingconfig.SubscriptionConfig, role string) string {
	if role == "execution" {
		if sub.CCID != "" {
			return "execution:cc:" + sub.CCID
		}
		return e.executionKeyForSubscription(sub)
	}
	if sub.CCID != "" {
		return ccSessionKey(sub.CCID)
	}
	return sessionKey(sub.ID, role)
}

// agentRuntimeSpec resolves the exact options used to create a runtime and a
// compatibility fingerprint used for lazy, per-key replacement. send_policy
// is bridge-owned and read live at action time; approval/auto/always share the
// same Turn Context command protocol and therefore the same session class.
// Agent/model/workdir/options and system prompt remain session-bound. Proxy
// execution/reply rules are refreshed in every typed turn input, so changing
// them does not rotate the Proxy runtime. Execution rules remain bound to an
// Execution runtime because they are also part of its system prompt.
func (e *Engine) agentRuntimeSpec(sub dingconfig.SubscriptionConfig, role string) (agentRuntimeSpec, error) {
	sub = e.applyCCTakeover(sub)
	spec := agentRuntimeSpec{key: e.runtimeKey(sub, role), role: role, subID: sub.ID}
	if role == "proxy" {
		spec.ccID = sub.CCID
		spec.binding, spec.lane = processingKey(sub), sub.Lane
	}
	agentCfg, err := e.effectiveAgentConfig(sub, role)
	spec.agentCfg = agentCfg
	if err != nil {
		return spec, err
	}
	spec.agentType = agentCfg.Type
	spec.promptDeliveryContract = agentPromptDeliveryContract(agentCfg.Type, e.agents())

	dataDir := e.runtimeConfigSnapshot().DataDir
	opts := agentCfg.ToOptions(dataDir)
	applyCodexAppExposureDefault(agentCfg.Type, role, opts)
	if agentCfg.Type == "pi" {
		opts["role"] = role
	}
	title := sub.Name
	if title == "" {
		title = sub.ID
	}
	opts["title"] = fmt.Sprintf("%s (%s) [%s]", title, role, sub.ID)

	compatibilityPrompt := ""
	if role == "proxy" {
		proxyDir := ProxyWorkDir(dataDir, sub.ID)
		_ = os.MkdirAll(filepath.Join(proxyDir, "memory"), 0o755)
		proxyWorkDir := proxyAgentWorkDir(dataDir, sub)
		if err := dingconfig.ValidateProxyWorkDirIsolation(dataDir, proxyWorkDir); err != nil {
			return spec, fmt.Errorf("subscription %q: %w", sub.ID, err)
		}
		opts["work_dir"] = proxyWorkDir
		identity := e.selfInfoForPlatform(sub.Platform, sub.Source.Profile)
		ownerName := ""
		if identity != nil {
			ownerName = firstNonEmpty(identity.Name, identity.Nick)
		}
		if sub.Platform == "" || sub.Platform == "dingtalkdws" {
			ownerName = e.selfNick()
		}
		features := e.platformPromptFor(sub)
		promptContext := proxySystemMessageContext{SelfIdentityKnown: identity.HasIdentity(), AgentType: agentCfg.Type, Platform: &features, Agents: e.agents()}
		if b, ok := e.ccBinding(sub.CCID); ok {
			promptContext.TimerCC = b.rule.scheduled()
		}
		if filepath.Clean(proxyWorkDir) != filepath.Clean(proxyDir) {
			promptContext.AgentWorkDir = proxyWorkDir
		}
		actualPrompt := buildSystemMessage(sub, proxyDir, ownerName, promptContext)
		if standPrompt := e.ccStandPrompt(sub, e.proxyCommandPrefix(agentCfg.Type, proxyDir, sub.Lane)); standPrompt != "" {
			actualPrompt += "\n" + standPrompt
		}
		opts["system_prompt"] = actualPrompt

		compatibilityPrompt = normalizeProxySystemPromptForHash(actualPrompt, pilotBinaryPath())
	} else if systemPrompt, ok := opts["system_prompt"].(string); ok {
		compatibilityPrompt = systemPrompt
	}

	if systemPrompt, ok := opts["system_prompt"].(string); ok {
		if role == "proxy" {
			// send_policy is refreshed in every user turn and enforced live by
			// bridge. The system prompt is shared across all three policies.
			systemPrompt = compatibilityPrompt
		}
		h := sha256.Sum256([]byte(systemPrompt))
		spec.promptHash = hex.EncodeToString(h[:8])
	}

	fingerprintOptions := make(map[string]any, len(opts))
	for key, value := range opts {
		if key == "title" {
			continue
		}
		fingerprintOptions[key] = value
	}
	if compatibilityPrompt != "" {
		fingerprintOptions["system_prompt"] = compatibilityPrompt
	}
	protocolClass := ""
	if role == "proxy" {
		protocolClass = proxyTurnContextProtocolClass
	}
	fingerprintPayload := agentRuntimeFingerprint{
		AgentType:              agentCfg.Type,
		Role:                   role,
		ProtocolClass:          protocolClass,
		PromptDeliveryContract: spec.promptDeliveryContract,
		Options:                fingerprintOptions,
	}
	if role == "execution" {
		fingerprintPayload.ExecutionRules = sub.ExecutionRules
	}
	spec.fingerprint = fingerprintPayload
	spec.configHash, err = hashAgentRuntimeFingerprint(fingerprintPayload)
	if err != nil {
		return spec, fmt.Errorf("encode %s runtime fingerprint: %w", role, err)
	}
	spec.options = opts
	spec.dataDir = dataDir
	if role == "proxy" {
		spec.proxyWorkDir = proxyAgentWorkDir(dataDir, sub)
	}
	return spec, nil
}

func applyCodexAppExposureDefault(agentType, role string, opts map[string]any) {
	if agentType != "codex" {
		return
	}
	if _, configured := opts["expose_in_codex_app"]; configured {
		return
	}
	opts["expose_in_codex_app"] = role == "proxy"
}

// newRuntimeFromSpec prepares outside Engine.mu; caller owns lifecycle.
func (e *Engine) newRuntimeFromSpec(spec agentRuntimeSpec) (*agentRuntime, error) {
	// Re-resolve immediately before crossing the tool-capable factory boundary.
	// This narrows the validation-to-construction window and catches a symlink
	// swapped while summary migration or prompt assembly was running.
	if spec.role == "proxy" {
		if err := dingconfig.ValidateProxyWorkDirIsolation(spec.dataDir, spec.proxyWorkDir); err != nil {
			return nil, fmt.Errorf("subscription %q: %w", spec.subID, err)
		}
	}
	agent, err := e.agents().Create(spec.agentType, spec.options)
	if err != nil {
		return nil, err
	}
	proxySubscriptionID := ""
	if spec.role == "proxy" {
		proxySubscriptionID = firstNonEmpty(spec.binding, spec.subID)
	}
	if err := injectAgentSessionEnv(agent, e.configPath, proxySubscriptionID); err != nil {
		if stopErr := agent.Stop(); stopErr != nil {
			e.cleanupUnsafeTeardown.Store(true)
		}
		return nil, fmt.Errorf("configure %s agent %q session environment: %w", spec.role, spec.agentType, err)
	}
	rt := &agentRuntime{
		cleanupUnsafeTeardown: &e.cleanupUnsafeTeardown,
		agent:                 agent,
		agentType:             spec.agentType,
		role:                  spec.role,
		subID:                 spec.subID,
		ccID:                  spec.ccID,
		promptHash:            spec.promptHash,
		configHash:            spec.configHash,
	}
	if spec.role == "proxy" {
		rt.contextFile = proxyContextFilePathForLane(ProxyWorkDir(spec.dataDir, spec.subID), spec.lane)
		if err := e.writeProxyContextFile(rt.contextFile, firstNonEmpty(spec.binding, spec.subID), ""); err != nil {
			if stopErr := agent.Stop(); stopErr != nil {
				e.cleanupUnsafeTeardown.Store(true)
			}
			return nil, err
		}
	}
	e.mu.Lock()
	e.runtimes[spec.key] = rt
	e.mu.Unlock()
	return rt, nil
}

func injectAgentSessionEnv(agent agentruntime.Agent, configPath, proxySubscriptionID string) error {
	return injectAgentSessionEnvWithCapability(agent, configPath, proxySubscriptionID, "")
}

func injectAgentSessionEnvWithCapability(agent agentruntime.Agent, configPath, proxySubscriptionID, turnCapability string) error {
	env := make([]string, 0, 4)
	// Owner authority belongs to the human control process. Explicitly remove it
	// from every supported Agent subprocess, including Execution.
	env = append(env, OwnerControlTokenEnv, ExecHistoryCapabilityEnv)
	if strings.TrimSpace(configPath) != "" {
		env = append(env, "CC_STAND_CONFIG="+configPath)
	}
	proxySubscriptionID = strings.TrimSpace(proxySubscriptionID)
	if proxySubscriptionID != "" {
		env = append(env, ProxySubscriptionEnv+"="+proxySubscriptionID)
		turnCapability = strings.TrimSpace(turnCapability)
		if turnCapability != "" {
			env = append(env, ProxyTurnCapabilityEnv+"="+turnCapability)
		} else {
			env = append(env, ProxyTurnCapabilityEnv)
		}
	} else {
		env = append(env, ProxySubscriptionEnv)
		env = append(env, ProxyTurnCapabilityEnv)
	}
	if injector, ok := agent.(agentruntime.SessionEnvInjector); ok {
		injector.SetSessionEnv(env)
		return nil
	}
	if proxySubscriptionID != "" || strings.TrimSpace(os.Getenv(OwnerControlTokenEnv)) != "" || strings.TrimSpace(os.Getenv(ExecHistoryCapabilityEnv)) != "" {
		return fmt.Errorf("agent does not support subscription-bound session environment")
	}
	return nil
}

func (e *Engine) agentConfig(sub dingconfig.SubscriptionConfig, role string) (dingconfig.AgentConfig, error) {
	return agentConfigFrom(e.Config(), sub, role, e.agents())
}

func agentConfigFrom(config *dingconfig.Config, sub dingconfig.SubscriptionConfig, role string, registries ...*agentruntime.Registry) (dingconfig.AgentConfig, error) {
	name := sub.ProxyAgent
	if role == "execution" {
		name = sub.ExecutionAgent
	}
	if name == "" {
		name = config.DefaultAgentName(role)
	}
	cfg, ok := config.Agents[name]
	if cfg.Type == dingconfig.APIOnly || subscriptionAgentOverride(sub, role).Type == dingconfig.APIOnly {
		return dingconfig.AgentConfig{}, fmt.Errorf("仅 API 配置只能用于语义匹配")
	}
	if !ok {
		if _, registered := selectAgentRegistry(registries).Lookup(name); registered {
			baseName := "subscription_proxy"
			if role == "execution" {
				baseName = "execution"
			}
			var baseOK bool
			cfg, baseOK = config.Agents[baseName]
			if !baseOK {
				return dingconfig.AgentConfig{}, fmt.Errorf("agent config %q not found", baseName)
			}
			cfg.Type = name
			return mergeSubscriptionAgentOverride(cfg, subscriptionAgentOverride(sub, role)), nil
		}
		override := subscriptionAgentOverride(sub, role)
		if override.Type != "" {
			baseName := "subscription_proxy"
			if role == "execution" {
				baseName = "execution"
			}
			if base, baseOK := config.Agents[baseName]; baseOK {
				return mergeSubscriptionAgentOverride(base, override), nil
			}
		}
		return dingconfig.AgentConfig{}, fmt.Errorf("agent config %q not found", name)
	}
	return mergeSubscriptionAgentOverride(cfg, subscriptionAgentOverride(sub, role)), nil
}

func agentTypeRegistered(name string) bool {
	for _, registered := range agentruntime.ListRegisteredAgents() {
		if registered == name {
			return true
		}
	}
	return false
}

func subscriptionAgentOverride(sub dingconfig.SubscriptionConfig, role string) dingconfig.AgentConfig {
	if role == "execution" {
		return sub.Execution
	}
	return sub.Proxy
}

func mergeSubscriptionAgentOverride(base, override dingconfig.AgentConfig) dingconfig.AgentConfig {
	if override.Type != "" {
		base.Type = override.Type
	}
	if override.WorkDir != "" {
		base.WorkDir = override.WorkDir
	}
	if override.PermissionMode != "" {
		base.PermissionMode = override.PermissionMode
	}
	if override.SystemPrompt != "" {
		base.SystemPrompt = override.SystemPrompt
	}
	if override.Model != "" {
		base.Model = override.Model
	}
	if override.Options != nil {
		next := map[string]any{}
		for k, v := range base.Options {
			next[k] = v
		}
		for k, v := range override.Options {
			next[k] = v
		}
		base.Options = next
	}
	return base
}

func (e *Engine) effectiveAgentConfig(sub dingconfig.SubscriptionConfig, role string) (dingconfig.AgentConfig, error) {
	config := e.Config()
	cfg, err := agentConfigFrom(config, sub, role, e.agents())
	if err != nil {
		return cfg, err
	}
	if role != "execution" {
		return cfg, nil
	}
	workspace := executionWorkspaceForSubscription(config.Runtime.DataDir, sub)
	_ = os.MkdirAll(workspace, 0o755)
	cfg, _, err = e.executionAgentConfigForSessionWorkDir(sub, workspace, "")
	if err != nil {
		return cfg, err
	}
	return cfg, nil
}

func (e *Engine) executionAgentConfigForSessionWorkDir(sub dingconfig.SubscriptionConfig, stateDir, boundAgentType string, selected ...dingconfig.AgentConfig) (dingconfig.AgentConfig, string, error) {
	var cfg dingconfig.AgentConfig
	var err error
	if len(selected) > 0 {
		cfg = selected[0]
	} else {
		cfg, err = e.agentConfig(sub, "execution")
	}
	if err != nil {
		return cfg, "", err
	}
	boundAgentType = strings.TrimSpace(boundAgentType)
	if boundAgentType != "" && cfg.Type != boundAgentType {
		cfg.Type = boundAgentType
	}
	agentWorkDir := strings.TrimSpace(cfg.WorkDir)
	if agentWorkDir == "" {
		agentWorkDir = stateDir
	}
	agentWorkDir = dingconfig.ExpandPath(agentWorkDir)
	_ = os.MkdirAll(filepath.Join(stateDir, "memory"), 0o755)
	cfg.WorkDir = agentWorkDir
	cfg.SystemPrompt = buildExecutionSystemMessage(sub, agentWorkDir, stateDir, cfg.SystemPrompt)
	return cfg, agentWorkDir, nil
}

type aiDisclosure struct {
	enabled bool
	text    string
}

func (e *Engine) aiDisclosureFor(sub dingconfig.SubscriptionConfig) aiDisclosure {
	return aiDisclosureForRuntime(e.runtimeConfigSnapshot(), sub)
}

func aiDisclosureForRuntime(runtimeConfig dingconfig.RuntimeConfig, sub dingconfig.SubscriptionConfig) aiDisclosure {
	enabled := runtimeConfig.ReplyDisclaimer
	text := runtimeConfig.ReplyDisclaimerText
	if sub.ReplyDisclaimer != nil {
		enabled = *sub.ReplyDisclaimer
		text = sub.ReplyDisclaimerText
	}
	if !enabled {
		return aiDisclosure{}
	}
	return aiDisclosure{enabled: true, text: strings.TrimSpace(text)}
}

func (e *Engine) injectUserActionContext(sub dingconfig.SubscriptionConfig, sourceItemID, content string, at time.Time) {
	w := e.workerFor(sub)
	w.mu.Lock()
	active := w.activeProxy
	if active != "" && active != sourceItemID {
		w.pendingInstr = append(w.pendingInstr, UserInstruction{
			At:      at,
			Content: content,
		})
	}
	w.mu.Unlock()
	if active != "" && active != sourceItemID {
		e.interruptTurnForItem(sub.ID, "proxy", active)
	}
}

func summarizeItemForInstruction(item *InboxItem) string {
	if item == nil {
		return ""
	}
	content := strings.TrimSpace(item.ExtractReplyContent())
	if content == "" {
		content = strings.TrimSpace(formatMessageForPrompt(item.Message))
	}
	if content == "" {
		content = item.ID
	}
	return truncate(content, 120)
}

// maybeRotateForContextLoad 检查 rt.session 上报的 context usage,如果 InputTokens
// 已达到 ContextWindow 的阈值百分比,就 Close 掉当前 session 并清掉持久化的
// session id,后续 nil-session 分支会开启一个全新 thread。
//
// 阈值分两段:
//   - Pre-gate: 输入未到 proxySessionRotateMinPct%(70%) 时 helper 早退,连
//     agent 建议都不问——低负载没必要浪费任何后续判断。这一层的意思是"harness
//     严禁在 70% 之前 rotate 任何人,以保留 upstream KV cache 前缀"。
//   - 高负载区(>=70%): 询问 agent 的 RotateThresholdPct 建议。agent 建议 > 70
//     时用 agent 的(codex 建议 75);<= 70 或 agent 未提供时用 70 兜底立即 rotate。
//
// 前置条件:调用方持有 rt.mu (来自 runAgentTurn),所以直接读写 rt.session 是安全的。
// 以下情况静默 no-op:
//   - 无 session / session 已死
//   - agent 未 opt-in 到 agentruntime.SessionRotatable(RotateOnContextPressure 缺失或
//     返回 false)。这是显式契约:每个想被 harness 外部 rotate 的 agent 必须
//     主动声明,而不是让 bridge 从 CompressCommand 之类的间接信号推导——避免
//     agent 侧因为其它原因改动那些字段(比如 codex 未来在 exec/resume 下修好
//     /compact)顺带把 rotate 关掉,坑到下游 harness。
//   - session 不实现 ContextUsageReporter
//   - ContextWindow 未知 (== 0) / InputTokens 未上报 (<= 0)
//   - InputTokens/ContextWindow 未越过 proxySessionRotateMinPct(70%) 的 pre-gate
func (e *Engine) maybeRotateForContextLoad(subID, role, sKey string, rt *agentRuntime) error {
	if !e.runtimeConfigSnapshot().SessionRotate.IsEnabled() {
		return nil
	}
	if rt == nil || rt.session == nil || !rt.session.Alive() {
		return nil
	}
	rotatable, ok := rt.agent.(agentruntime.SessionRotatable)
	if !ok || !rotatable.RotateOnContextPressure() {
		return nil
	}
	reporter, ok := rt.session.(agentruntime.ContextUsageReporter)
	if !ok {
		return nil
	}
	u := reporter.GetContextUsage()
	if u == nil || u.ContextWindow <= 0 || u.InputTokens <= 0 {
		return nil
	}
	// Pre-gate: 70% 之前 harness 一律不看 agent 建议、不写日志、不 broadcast。
	// 保护 upstream KV cache 前缀不被过早丢弃,同时降低低负载时的检查噪音。
	preGate := (u.ContextWindow * proxySessionRotateMinPct) / 100
	if u.InputTokens < preGate {
		return nil
	}
	// 到点了才问 agent 建议。agent 想再等更久(>70)就用 agent 的;不然 harness
	// 就在 70 这条硬底立刻 rotate。agent 建议 <= 70 会被 clamp 到 70——
	// harness 不允许比自己底线更激进的 rotate。
	thresholdPct := proxySessionRotateMinPct
	agentRecommended := false
	if agentPct := rotatable.RotateThresholdPct(); agentPct > proxySessionRotateMinPct {
		thresholdPct = agentPct
		agentRecommended = true
	}
	threshold := (u.ContextWindow * thresholdPct) / 100
	if u.InputTokens < threshold {
		return nil
	}
	pct := (u.InputTokens * 100) / u.ContextWindow
	slog.Warn("rotating agent session: context near window",
		"subscription", subID,
		"role", role,
		"input_tokens", u.InputTokens,
		"context_window", u.ContextWindow,
		"used_pct", pct,
		"threshold_pct", thresholdPct,
		"threshold_source", thresholdSource(agentRecommended))
	sessionID := strings.TrimSpace(rt.session.CurrentSessionID())
	if sessionID == "" {
		sessionID = e.store.Session(sKey)
	}
	if role == "proxy" && sessionID != "" {
		if err := e.writeProxySessionSwitchHandoff(
			subID,
			sessionID,
			rt.agentType,
			"context near model limit",
			"completed",
		); err != nil {
			return fmt.Errorf("write context-limited session handoff: %w", err)
		}
	}
	if err := e.closeRuntimeSession(subID, role, rt); err != nil {
		return fmt.Errorf("close context-limited session: %w", err)
	}
	if _, err := e.clearRuntimeSessionIfCurrent(sKey, rt); err != nil {
		return fmt.Errorf("clear context-limited session: %w", err)
	}
	e.emit("session_rotated", map[string]any{
		"subscription_id":  subID,
		"role":             role,
		"reason":           "context_near_window",
		"input_tokens":     u.InputTokens,
		"context_window":   u.ContextWindow,
		"threshold_pct":    thresholdPct,
		"threshold_source": thresholdSource(agentRecommended),
	})
	return nil
}

// thresholdSource 把布尔 flag 变成人可读字符串,供日志和 UI 事件负载区分
// "agent 建议了具体阈值" 与 "agent 没给建议,harness 走了兜底默认" 两种情况。
func thresholdSource(agentRecommended bool) string {
	if agentRecommended {
		return "agent"
	}
	return "harness_default"
}

func (e *Engine) fail(itemID string, err error) error {
	updated := false
	item, mutateErr := e.store.MutateItem(itemID, func(i *InboxItem) {
		if isTerminalStatus(i.Status) {
			return
		}
		updated = true
		i.Status = StatusFailed
		i.Error = err.Error()
		i.UpdatedAt = time.Now()
	})
	if mutateErr == nil && updated {
		e.emit("inbox_updated", item)
		e.emit("inbox_failed", map[string]any{"id": itemID, "subscription_id": item.SubscriptionID, "error": err.Error()})
		e.notifyBrowser(item.SubscriptionID, "failed", "处理失败", truncate(err.Error(), 100), "fail-"+itemID)
	}
	return err
}

func (e *Engine) isTerminal(itemID string) bool {
	item := e.store.Item(itemID)
	return item != nil && isTerminalStatus(item.Status)
}

func isTerminalStatus(status InboxStatus) bool {
	return status == StatusSent || status == StatusIgnored || status == StatusSuperseded
}

func isUserFinalStatus(status InboxStatus) bool {
	return status == StatusSent || status == StatusIgnored
}

func isBulkDismissibleItem(item *InboxItem) bool {
	// 失败不代表没送达。写入时必须再检查投递状态，保留待核对和正在投递的轮次。
	return item.ChatSession == "" && (item.Status == StatusDraft || item.Status == StatusFailed) &&
		!roundHasUnsettledAttempts(item)
}

// looksLikeNoReply 判断 proxy 的纯文本输出是否表示「本轮无需回复」。
//
// 规则：信号必须出现在文本的开头或结尾，且全文足够短（一句话级别），
// 而不是旧的「子串包含」。原因：proxy 常在委托 execute 后回一句带解释的
// 回执并附 NO_REPLY 标记，旧 strings.Contains 会把长篇结论里偶然出现的
// 「无需回复/NO_REPLY」也判成 ignore，导致辛苦排查的结论被静默丢弃。
//
// 同时移除「忽略」「IGNORE」这类过宽的裸词——它们极易出现在正常解释里
// （如「先忽略对方的寒暄」）造成误吞；结构化 decision 的 ignore 走
// parseDecision，不依赖这里。
func looksLikeNoReply(text string) bool {
	t := strings.ToUpper(strings.TrimSpace(text))
	if t == "" {
		return false
	}
	// 全文过长（更像结论正文而非纯信号）时不认。按 rune 计，兼顾中文。
	if len([]rune(t)) > 80 {
		return false
	}
	for _, pattern := range []string{"NO_REPLY", "NO REPLY", "NOREPLY", "NO RESPONSE REQUESTED", "无需回复", "不需要回复"} {
		if t == pattern || strings.HasPrefix(t, pattern) || strings.HasSuffix(t, pattern) {
			return true
		}
	}
	return false
}

func isRawProviderFailureEnvelope(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" || strings.ContainsAny(t, "\r\n") || len([]rune(t)) > 512 {
		return false
	}
	lower := strings.ToLower(t)
	for _, prefix := range []string{
		"not logged in · please run /login",
		"you've hit your session limit",
		"you have hit your session limit",
		"you've hit your usage limit",
		"you have hit your usage limit",
		"usage limit reached",
		"response status code 401",
		"response status code 403",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func currentProxyRoundToolFailure(item *InboxItem) string {
	if item == nil {
		return ""
	}
	start := min(max(item.RoundEventOffset, 0), len(item.Events))
	for idx := len(item.Events) - 1; idx >= start; idx-- {
		event := item.Events[idx]
		if event.Role != "proxy" || event.Type != agentruntime.EventToolResult {
			continue
		}
		if event.Control != "" {
			continue
		}
		if event.Error != "" {
			return event.Error
		}
		if isFailedToolStatus(event.ToolStatus) {
			return "tool failed with status " + event.ToolStatus
		}
	}
	return ""
}

func ignoreReasonFromAgentText(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if d, err := parseDecision(text); err == nil && d.Action == "ignore" {
		return strings.TrimSpace(d.Reasoning)
	}
	return text
}

func (e *Engine) updateItem(itemID string, fn func(*InboxItem)) {
	item, err := e.store.MutateItem(itemID, fn)
	if err == nil {
		e.emit("inbox_updated", item)
	}
}

func (e *Engine) markPendingReply(itemID, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	notifyTimer := false
	item, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if i.Status != StatusProcessing {
			return
		}
		// 只提醒到期轮次的首次汇报。追问不重复提醒，执行回传沿用执行器的完成通知。
		notifyTimer = i.isTimer() && i.ReplyDraft == "" && !i.ConsoleOrigin && i.OriginItemID == ""
		i.Status = StatusPendingReply
		i.ReplyDraft = text
		i.UpdatedAt = time.Now()
	})
	if err != nil {
		slog.Error("mark pending reply failed", "item", itemID, "error", err)
		return
	}
	e.emit("inbox_updated", item)
	if notifyTimer {
		e.notifyBrowser(item.SubscriptionID, "execution_done", "定时 CC 已汇报", item.Subscription, "timer-"+item.ID)
	}
}

// advanceDeliveredCursors 推进消息、引导和执行结果的投递游标，
// 保证下次 buildIncomingUserMessage 只投递新增内容。
func (e *Engine) advanceDeliveredCursors(itemID string, msgCount, instrCount, execResultCount, execProgressCount int, legacyExecResult bool) {
	e.updateItem(itemID, func(i *InboxItem) {
		i.DeliveredMsgCount = min(i.DeliveredMsgCount+msgCount, len(i.AllMessages()))
		i.DeliveredInstrCount = min(i.DeliveredInstrCount+instrCount, len(i.Instructions))
		i.DeliveredExecResultCount = min(i.DeliveredExecResultCount+execResultCount, len(i.ExecResults))
		i.DeliveredExecProgressCount = min(i.DeliveredExecProgressCount+execProgressCount, len(i.ExecutionProgress))
		if legacyExecResult {
			i.DeliveredExecutionResult = true
		}
	})
}

// markDeliveredThrough records absolute endpoints after app-server confirms a
// same-turn steer. It is monotonic so the original turn's deferred cursor
// advancement cannot move the counters backwards or beyond the stored input.
func (e *Engine) markDeliveredThrough(itemID string, msgEnd, instrEnd, execResultEnd int) {
	e.updateItem(itemID, func(i *InboxItem) {
		i.DeliveredMsgCount = max(i.DeliveredMsgCount, min(msgEnd, len(i.AllMessages())))
		i.DeliveredInstrCount = max(i.DeliveredInstrCount, min(instrEnd, len(i.Instructions)))
		i.DeliveredExecResultCount = max(i.DeliveredExecResultCount, min(execResultEnd, len(i.ExecResults)))
	})
}

func (e *Engine) markDeliveredInputThrough(itemID string, startRevision int64, msgEnd, instrEnd int) {
	e.updateItem(itemID, func(i *InboxItem) {
		if i.UserInterrupted || i.CurrentRevision() <= startRevision {
			return
		}
		i.DeliveredMsgCount = max(i.DeliveredMsgCount, min(msgEnd, len(i.AllMessages())))
		i.DeliveredInstrCount = max(i.DeliveredInstrCount, min(instrEnd, len(i.Instructions)))
	})
}

// ResetDeliveryCursors 把投递游标清零，使下一轮重新投递全部消息/引导/执行结果。
// 用于"重跑"：上一轮可能已投递但未产出回复（被中断/失败），重跑需要从头再投递。
func (e *Engine) ResetDeliveryCursors(itemID string) {
	e.pollMu.RLock()
	updated, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		i.UserInterrupted = false
		i.DeliveredMsgCount = 0
		i.DeliveredInstrCount = 0
		i.DeliveredExecutionResult = false
		i.DeliveredExecResultCount = 0
		i.DeliveredExecProgressCount = 0
		i.SupersededControlReentryCount = 0
		i.RoundEventOffset = 0
		now := time.Now()
		i.UpdatedAt = now
	})
	e.pollMu.RUnlock()
	if err != nil {
		slog.Error("reset delivery cursors failed", "item", itemID, "error", err)
		return
	}
	e.emit("inbox_updated", updated)
}

// FormatHistory 从 message store 读取历史消息，格式化为 agent 友好的纯文本。
func (e *Engine) FormatHistory(subID string, afterMilli, beforeMilli int64, limit int) string {
	msgs := e.store.LoadMessages(subID, beforeMilli, afterMilli, limit)
	if len(msgs) == 0 {
		return "（无历史记录）"
	}
	return e.formatHistoryMessages(subID, msgs)
}

func (e *Engine) formatHistoryMessages(subID string, msgs []platformapi.Message) string {
	if len(msgs) == 0 {
		return "（无历史记录）"
	}
	recalled := make(map[string]bool)
	for _, item := range e.store.ListInboxForSubscriptionFor(subID, InboxReadPurposeGuard) {
		for _, attempt := range item.ActionAttempts {
			if attempt.RecallStatus == ActionDeliveryRecalled && attempt.RemoteMessageID != "" {
				recalled[attempt.RemoteMessageID] = true
			}
		}
	}
	var sb strings.Builder
	for _, m := range msgs {
		ts := m.CreateTime
		if ts == "" && m.CreateTimeUnixMilli > 0 {
			ts = time.UnixMilli(m.CreateTimeUnixMilli).Format("2006-01-02 15:04")
		}
		content := formatMessageForPrompt(m)
		if recalled[m.OpenMessageID] || recalled[m.ID] {
			content = "[已撤回] " + content
		}
		if id := strings.TrimSpace(m.ID); id != "" && len(strings.Fields(id)) == 1 {
			sb.WriteString(fmt.Sprintf("[message_id=%s] ", id))
		}
		sb.WriteString(fmt.Sprintf("[%s] %s: %s\n", ts, m.Sender, content))
		if quote := formatQuotedMessageForPrompt(m.QuotedMessage); quote != "" {
			sb.WriteString("  " + quote + "\n")
		}
		msgID := firstNonEmpty(m.ID, m.OpenMessageID)
		if msgID == "" {
			continue
		}
		for _, ref := range m.RichRefs {
			sb.WriteString(fmt.Sprintf("  可读取富媒体：cc-stand rich read --subscription %s --message %s %s\n", subID, msgID, ref.ID))
		}
	}
	return sb.String()
}

const sessionSummaryMaxRunes = 32000

// activeProxyWillSummarize reports whether runClaimedRound currently owns the
// canonical post-turn summary for itemID. A processing item can outlive its
// proxy turn while async execution is running, so status alone is not enough
// to decide that an external terminal action may defer summary persistence.
func (e *Engine) activeProxyWillSummarize(subID, itemID string) bool {
	// 这个轮次可能在对话上的任意一条通道里。
	for _, w := range e.workersOfScope(subID) {
		w.mu.Lock()
		active := w.activeProxy == itemID
		w.mu.Unlock()
		if active {
			return true
		}
	}
	return false
}

// appendSessionSummary records canonical Store state after action fallback and
// status normalization. It intentionally does not persist the model's internal
// result text as if it were an outbound reply.
func (e *Engine) appendSessionSummary(subID, itemID string) {
	e.sessionSummaryMu.Lock()
	defer e.sessionSummaryMu.Unlock()
	item := e.store.ItemSnapshot(itemID)
	if item == nil || item.CCID != "" { // CC 轮次的记录写在工作子目录（finishCCRound）
		return
	}

	proxyDir := ProxyWorkDir(e.runtimeConfigSnapshot().DataDir, subID)
	summaryPath := filepath.Join(proxyDir, "memory", "session-summary.md")

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("## %s\n", time.Now().Format("2006-01-02 15:04")))

	// 记录收到的消息摘要
	msgs := item.AllMessages()
	if len(msgs) > 0 {
		sb.WriteString("消息：\n")
		for _, m := range msgs {
			sb.WriteString(fmt.Sprintf("- [%s] %s: %s\n", m.CreateTime, m.Sender, truncateForSummary(formatMessageForPrompt(m), 100)))
		}
	}

	// 记录引导
	for _, inst := range item.Instructions {
		sb.WriteString(fmt.Sprintf("引导：%s\n", truncateForSummary(inst.Content, 100)))
	}

	if item.Decision != nil && strings.TrimSpace(item.Decision.Action) != "" {
		sb.WriteString(fmt.Sprintf("动作：%s\n", truncateForSummary(item.Decision.Action, 80)))
		if reason := strings.TrimSpace(item.Decision.Reasoning); reason != "" {
			sb.WriteString(fmt.Sprintf("原因：%s\n", truncateForSummary(reason, 200)))
		}
	}

	if item.ActionPlan != nil || len(item.ActionPlanHistory) > 0 {
		replyIndex := 0
		appendReplies := func(plan *ActionPlan, attempts []ActionAttempt) {
			if plan == nil {
				return
			}
			for _, action := range plan.Actions {
				if action.Type != ActionTypeReply {
					continue
				}
				replyIndex++
				label := "待发送"
				for _, attempt := range attempts {
					if attempt.ActionID != action.ActionID {
						continue
					}
					if attempt.DeliveryUncertain {
						label = "投递结果未知"
						break
					}
					switch attempt.Status {
					case ActionDeliverySent:
						label = "已发送"
					case ActionDeliverySending:
						label = "发送中"
					case ActionDeliveryFailed, ActionDeliveryPartialFailed:
						label = "失败"
					case ActionDeliveryUnknown:
						label = "投递结果未知"
					case ActionDeliverySkipped:
						label = "已跳过"
					}
					break
				}
				sb.WriteString(fmt.Sprintf("回复动作 %d（%s）：%s\n", replyIndex, label, truncateForSummary(action.Content, 300)))
			}
		}
		for _, record := range item.ActionPlanHistory {
			appendReplies(record.Plan, record.Attempts)
		}
		appendReplies(item.ActionPlan, item.ActionAttempts)
	} else if item.SentAt != nil && strings.TrimSpace(item.ReplyDraft) != "" {
		outbound := item.ReplyDraft
		if sub, ok := e.subscription(subID); ok {
			disclosure := e.aiDisclosureFor(sub)
			outbound = formatOutboundContent(sub, item.Message, outbound, item.ReplyAtOpenIDs, disclosure.text)
		}
		label := "已发送"
		for _, attempt := range item.ActionAttempts {
			if attempt.Type == ActionTypeReply && attempt.RecallStatus != "" {
				label = recallSummaryLabel(attempt.RecallStatus)
				break
			}
		}
		sb.WriteString(fmt.Sprintf("%s：%s\n", label, truncateForSummary(outbound, 300)))
	} else if strings.TrimSpace(item.ReplyDraft) != "" {
		label := "草稿"
		if item.Status == StatusPendingReply {
			label = "待用户处理回复"
		}
		sb.WriteString(fmt.Sprintf("%s：%s\n", label, truncateForSummary(item.ReplyDraft, 300)))
	}
	if item.AsyncExec {
		sb.WriteString("执行：进行中\n")
	}
	if result := strings.TrimSpace(item.ExecutionResult); result != "" {
		sb.WriteString(fmt.Sprintf("执行结果：%s\n", truncateForSummary(result, 300)))
	}
	if len(item.ExecResults) > 0 {
		latest := item.ExecResults[len(item.ExecResults)-1]
		result := firstNonEmpty(strings.TrimSpace(latest.Error), strings.TrimSpace(latest.Result))
		if result != "" {
			sb.WriteString(fmt.Sprintf("最近执行结果：%s\n", truncateForSummary(result, 300)))
		}
	}
	if item.Error != "" {
		sb.WriteString(fmt.Sprintf("错误：%s\n", truncateForSummary(item.Error, 300)))
	}

	sb.WriteString(fmt.Sprintf("状态：%s\n\n", item.Status))

	existing, err := os.ReadFile(summaryPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Debug("failed to write session summary", "error", err)
		return
	}
	content := strings.TrimRight(strings.ToValidUTF8(string(existing), "�"), "\n")
	if content != "" {
		content += "\n\n"
	}
	content = boundSessionSummary(content + sb.String())
	if err := writeTextAtomic(summaryPath, content); err != nil {
		slog.Debug("failed to write session summary", "error", err)
	}
}

func recallStatusForAction(item *InboxItem, actionID string) ActionDeliveryStatus {
	if index := actionAttemptIndex(item, actionID); index >= 0 {
		return item.ActionAttempts[index].RecallStatus
	}
	return ""
}

func recallSummaryLabel(status ActionDeliveryStatus) string {
	switch status {
	case ActionDeliveryRecalled:
		return "已撤回（保留原发送记录）"
	case ActionDeliveryRecalling:
		return "撤回中（原已发送）"
	case ActionDeliveryUnknown:
		return "撤回结果待核对（原已发送）"
	case ActionDeliveryFailed:
		return "撤回失败（原已发送）"
	default:
		return "已发送"
	}
}

func boundSessionSummary(content string) string {
	content = strings.ToValidUTF8(content, "�")
	runes := []rune(content)
	if len(runes) <= sessionSummaryMaxRunes {
		return content
	}
	tail := string(runes[len(runes)-sessionSummaryMaxRunes:])
	if nextEntry := strings.Index(tail, "\n## "); nextEntry >= 0 {
		tail = tail[nextEntry+1:]
	}
	return "<!-- older session summaries omitted -->\n\n" + tail
}

func truncateForSummary(s string, max int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	return truncatePromptRunes(s, max)
}

func (e *Engine) appendEvent(itemID string, rec EventRecord) {
	_ = e.appendEventDurable(itemID, rec)
}

func (e *Engine) appendEventDurable(itemID string, rec EventRecord) error {
	_, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		appendEventRecord(i, rec)
	})
	return err
}

func (e *Engine) appendSupersededControlDurable(itemID string, rec EventRecord) error {
	_, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		appendEventRecord(i, rec)
		i.SupersededControlReentryCount++
	})
	return err
}

func appendEventRecord(i *InboxItem, rec EventRecord) {
	// Consolidate consecutive text/thinking deltas from the same role
	// so streaming agents don't produce dozens of tiny
	// event records that fragment the frontend display.
	if batchableStreamRecord(rec) && len(i.Events) > 0 {
		last := &i.Events[len(i.Events)-1]
		if batchableStreamRecord(*last) && last.Type == rec.Type && last.Role == rec.Role &&
			last.SessionID == rec.SessionID && last.ExecutionSessionID == rec.ExecutionSessionID && last.ExecID == rec.ExecID {
			last.Content += rec.Content
			i.UpdatedAt = time.Now()
			return
		}
	}
	i.Events = append(i.Events, rec)
	i.UpdatedAt = time.Now()
}

func (e *Engine) subscription(id string) (dingconfig.SubscriptionConfig, bool) {
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	return e.subscriptionWithConfigLockHeld(id)
}

// subscriptionWithConfigLockHeld reads the shared config while the caller
// owns pollMu for either reading or writing. It exists so plan commit/claim can
// hold one read lease across the Store transition that authorizes an external
// action, making a completed config PUT a real policy cutover.
func (e *Engine) subscriptionWithConfigLockHeld(id string) (dingconfig.SubscriptionConfig, bool) {
	sub, ok := e.rawSubscriptionLocked(id)
	if !ok {
		return sub, false
	}
	return e.applyCCTakeover(sub), true
}

// rawSubscription 取对话配置本身（不叠加任何 CC）；调用方不能已经持有 pollMu。
func (e *Engine) rawSubscription(id string) (dingconfig.SubscriptionConfig, bool) {
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	return e.rawSubscriptionLocked(id)
}

// rawSubscriptionLocked 按范围键取配置本身，不叠加任何 CC：config.yaml 里的对话，
// 或一个 Stand 对话的范围（现算，见 standChatScopeLocked）。
func (e *Engine) rawSubscriptionLocked(id string) (dingconfig.SubscriptionConfig, bool) {
	// 有的调用方手里是 Proxy 会话的绑定值（处理键）：它指的还是这个范围。
	id = proxyBindingScope(id)
	if e.cfg != nil {
		for _, sub := range e.cfg.Subscriptions {
			if sub.ID == id {
				return sub, true
			}
		}
	}
	return e.standChatScopeLocked(id)
}

func (e *Engine) emitAgentEvent(subscriptionID string, rec EventRecord) {
	rec.SubscriptionID = subscriptionID
	e.emit("agent_event", rec)
}

func (e *Engine) emit(event string, payload any) {
	if fn := e.broadcastFunc(); fn != nil {
		fn(event, payload)
	}
}

// notifyBrowser 向浏览器推送桌面通知。
// 受 notifications.enabled 全局开关和对应类型的细粒度开关控制；任一关闭时静默跳过。
// notifType: "reply_sent" | "draft_ready" | "execution_done" | "failed"
func (e *Engine) notifyBrowser(subID, notifType, title, body, tag string) {
	if sub, ok := e.subscription(subID); ok && !sub.IsEnabled() {
		return
	}
	nc := e.Config().Notifications
	if !nc.Enabled {
		return
	}
	switch notifType {
	case "reply_sent":
		if !nc.ReplySent {
			return
		}
	case "draft_ready":
		if !nc.DraftReady {
			return
		}
	case "execution_done":
		if !nc.ExecutionDone {
			return
		}
	case "failed":
		if !nc.Failed {
			return
		}
	}
	e.emit("browser_notification", map[string]string{
		"title":           title,
		"body":            body,
		"tag":             tag,
		"subscription_id": subID,
	})
}

// truncate 截断字符串到 maxLen 字符，超出部分用 "…" 替代。
func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…"
}

func sessionKey(subID, role string) string {
	return "subscription:" + subID + ":" + role
}

func parseCCStandDingTalkCommand(content string) (string, bool) {
	const prefix = "/cc-stand"
	s := strings.TrimSpace(content)
	if !strings.HasPrefix(s, prefix) {
		return "", false
	}
	if len(s) == len(prefix) {
		return "", false
	}
	next := s[len(prefix)]
	if next != ' ' && next != '\t' && next != '\n' && next != '\r' {
		return "", false
	}
	command := strings.TrimSpace(s[len(prefix):])
	if command == "" {
		return "", false
	}
	return command, true
}

func withCCStandDingTalkCommandSource(command string) string {
	command = strings.TrimSpace(command)
	if command == "" {
		return ccStandDingTalkCommandSource
	}
	return ccStandDingTalkCommandSource + "\n\n" + command
}

// executionSessionKey 返回基于 workdir 的 execution session key。
// 多个订阅如果指向同一 workdir 则共享同一个 execution session。
func executionSessionKey(workDir string) string {
	return "execution:" + filepath.Clean(workDir)
}

// executionKeyForSubscription 计算订阅的 execution session key。
func (e *Engine) executionKeyForSubscription(sub dingconfig.SubscriptionConfig) string {
	dir := executionWorkspaceForSubscription(e.runtimeConfigSnapshot().DataDir, sub)
	return executionSessionKey(dir)
}

// normalizeContent 将所有连续空白压成单个空格，用于发送内容与拉取内容的比对。
// DWS 会对消息做空白折叠（如 \n\n → \n），归一化后两端一致。
func normalizeContent(s string) string {
	return reNormalizeWS.ReplaceAllString(strings.TrimSpace(s), " ")
}

// formatOutboundContent 应用 send() 的文本包装规则。回显指纹复用该函数，保证
// @发送对象前缀和声明后缀与实际发送内容一致。
func formatOutboundContent(sub dingconfig.SubscriptionConfig, msg platformapi.Message, content string, mentions []string, disclosure string) string {
	if sub.Platform == "" || sub.Platform == "dingtalkdws" {
		return dingtalkdws.FormatOutboundContent(sub.Source, msg, content, mentions, disclosure)
	}
	if disclosure != "" {
		return strings.TrimRight(content, "\n") + "\n\n" + disclosure
	}
	return content
}

// outboundEchoes returns normalized fingerprints of recent outbound content.
// includeDirectSends controls whether user console DirectSend items (Direct=true)
// are treated as echoes:
//   - PollOnce/syncMessages pass true: a user direct-send polled back must not
//     re-trigger the proxy.
//   - The owner-reply guard passes false: a user direct-send is a *manual owner
//     reply*, not an AI echo, so it must be allowed to count as "owner replied"
//     and skip the pending AI auto-send (otherwise the guard is defeated when the
//     user direct-sends while a round is pending).
//
// The in-memory recentSends ring is fed by the Action Plan delivery path (AI
// paths), never by DirectSend, so it is always AI-only and safe to include.
//
// Retained with NO production callers, deliberately: every production path that needs
// echo evidence goes through outboundEchoEvidenceFor so both legs share one inbox
// scan. This wrapper stays because (a) tests use it to isolate the content leg and
// (b) five design docs name it as the content-leg collector, so deleting it would
// leave those references pointing at nothing — the same defect as a stale symbol in a
// comment. If a production caller ever reappears it must not reintroduce the second
// scan: call outboundEchoEvidenceFor and drop the leg you do not need.
func (e *Engine) outboundEchoes(sub dingconfig.SubscriptionConfig, window time.Duration, includeDirectSends bool, runtimeConfig dingconfig.RuntimeConfig) []string {
	items := e.store.ListInboxForSubscriptionFor(sub.ID, InboxReadPurposeGuard)
	return e.outboundEchoContents(sub, items, window, includeDirectSends, runtimeConfig)
}

// outboundEchoContents is outboundEchoes over an already materialised item set.
// Callers that need both echo legs (outboundEchoEvidenceFor) use it so one inbox
// scan feeds both instead of paying for two: ListInboxForSubscriptionFor takes the
// store write lock and copies plus sorts every matching round, which is why the
// residency audit tracks read purposes at all.
func (e *Engine) outboundEchoContents(sub dingconfig.SubscriptionConfig, items []*InboxItem, window time.Duration, includeDirectSends bool, runtimeConfig dingconfig.RuntimeConfig) []string {
	cutoff := time.Now().Add(-window)
	disclosure := aiDisclosureForRuntime(runtimeConfig, sub)
	var echoes []string
	for _, item := range items {
		if item.ActionPlan != nil || len(item.ActionPlanHistory) > 0 {
			for _, record := range item.ActionPlanHistory {
				echoes = append(echoes, actionPlanReplyEchoes(sub, item, record.Plan, record.Attempts, cutoff, disclosure)...)
			}
			echoes = append(echoes, actionPlanReplyEchoes(sub, item, item.ActionPlan, item.ActionAttempts, cutoff, disclosure)...)
			continue
		}
		if item.Direct && !includeDirectSends {
			continue // user manual direct-send: not an AI echo for the owner-reply guard
		}
		// 以 SentAt 为准识别“已真实发出”的 item,而不是当前 Status。
		// 因为发送后又 execute 会把同一 item 改回 processing/superseded,
		// 但 ReplyDraft 已经真实发过,仍应被当作回显。未发送的草稿
		//（待审批 StatusDraft）SentAt 为 nil,自然不会误入。
		if item.SentAt == nil || item.SentAt.Before(cutoff) {
			continue
		}
		content := item.ReplyDraft
		if !item.Direct {
			wire := formatOutboundContent(sub, item.Message, content, item.ReplyAtOpenIDs, disclosure.text)
			echoes = append(echoes, responseActionEchoes(wire, content, item.ReplyAtOpenIDs, map[string]platformapi.Message{"legacy": item.Message}, disclosure.text)...)
			continue
		}
		if normalized := normalizeContent(content); normalized != "" {
			echoes = append(echoes, normalized)
		}
	}
	// 并入本进程近期实发的出站内容(含中间消息),补上 InboxItem 快照不记录的那些。
	echoes = append(echoes, e.recentSentEchoes(sub.ID, window)...)
	return echoes
}

// outboundEchoEvidenceFor collects both echo legs in ONE inbox scan: the content
// fingerprints and the remote message ids this instance has recorded. Both legs read
// the same resident item set under the same purpose tag, so scanning twice per call
// put a second write-locked copy-and-sort on every poll tick per subscription (the
// ingestion paths) and on every owner-reply guard evaluation.
func (e *Engine) outboundEchoEvidenceFor(sub dingconfig.SubscriptionConfig, window time.Duration, includeDirectSends bool, runtimeConfig dingconfig.RuntimeConfig) (contents []string, remoteIDs map[string]struct{}) {
	items := e.store.ListInboxForSubscriptionFor(sub.ID, InboxReadPurposeGuard)
	return e.outboundEchoContents(sub, items, window, includeDirectSends, runtimeConfig), outboundMessageIDs(items)
}

func actionPlanReplyEchoes(sub dingconfig.SubscriptionConfig, item *InboxItem, plan *ActionPlan, attempts []ActionAttempt, cutoff time.Time, disclosure aiDisclosure) []string {
	if item == nil || plan == nil {
		return nil
	}
	attemptByActionID := make(map[string]ActionAttempt, len(attempts))
	for _, attempt := range attempts {
		attemptByActionID[attempt.ActionID] = attempt
	}
	messages := actionPlanMessages(item, plan)
	var echoes []string
	for _, action := range plan.Actions {
		attempt, ok := attemptByActionID[action.ActionID]
		if action.Type != ActionTypeReply || !ok || attempt.Status != ActionDeliverySent || attempt.SentAt == nil || attempt.SentAt.Before(cutoff) {
			continue
		}
		anchor := messages[action.AnchorMessageID]
		atOpenIDs := append([]string(nil), action.AdditionalOpenIDs...)
		for _, messageID := range action.MentionSenderMessageIDs {
			if openID := strings.TrimSpace(messages[messageID].SenderOpenID); openID != "" {
				atOpenIDs = append(atOpenIDs, openID)
			}
		}
		atOpenIDs = normalizeOpenIDs(atOpenIDs)
		wireContent := formatOutboundContent(sub, anchor, action.Content, atOpenIDs, disclosure.text)
		echoes = append(echoes, responseActionEchoes(wireContent, action.Content, atOpenIDs, messages, disclosure.text)...)
	}
	return echoes
}

func responseActionEchoes(wireContent, content string, atOpenIDs []string, messages map[string]platformapi.Message, disclosure string) []string {
	var echoes []string
	if normalized := normalizeContent(wireContent); normalized != "" {
		echoes = append(echoes, normalized)
	}
	if len(atOpenIDs) == 0 {
		return echoes
	}

	senderByOpenID := make(map[string]string, len(messages))
	for _, message := range messages {
		openID := strings.TrimSpace(message.SenderOpenID)
		sender := strings.TrimSpace(message.Sender)
		if openID != "" && sender != "" {
			senderByOpenID[openID] = sender
		}
	}
	mentions := make([]string, 0, len(atOpenIDs))
	for _, openID := range atOpenIDs {
		sender := senderByOpenID[openID]
		if sender == "" {
			return echoes
		}
		mentions = append(mentions, "@"+sender)
	}
	renderedContent := strings.Join(mentions, " ") + " " + strings.TrimSpace(content)
	if disclosure != "" {
		renderedContent = strings.TrimRight(renderedContent, "\n") + "\n\n" + disclosure
	}
	if normalized := normalizeContent(renderedContent); normalized != "" && (len(echoes) == 0 || normalized != echoes[0]) {
		echoes = append(echoes, normalized)
	}
	return echoes
}

// recordOutboundEcho 在真实发送成功后记录归一化后的出站内容,供后续回显识别。
// 同时修剪超过 15 分钟的旧记录,防止无限增长。
func (e *Engine) recordOutboundEcho(subID, content string) {
	normalized := normalizeContent(content)
	if normalized == "" {
		return
	}
	e.echoMu.Lock()
	defer e.echoMu.Unlock()
	now := time.Now()
	cutoff := now.Add(-15 * time.Minute)
	kept := e.recentSends[:0]
	for _, r := range e.recentSends {
		if r.at.After(cutoff) {
			kept = append(kept, r)
		}
	}
	e.recentSends = append(kept, outboundEchoRecord{subID: subID, normalized: normalized, at: now})
}

// recentSentEchoes 返回指定订阅在 window 内实发过的出站内容归一化指纹。
func (e *Engine) recentSentEchoes(subID string, window time.Duration) []string {
	e.echoMu.Lock()
	defer e.echoMu.Unlock()
	cutoff := time.Now().Add(-window)
	var out []string
	for _, r := range e.recentSends {
		if r.subID == subID && r.at.After(cutoff) {
			out = append(out, r.normalized)
		}
	}
	return out
}

// isOutboundEcho 判断一条拉取到的消息是否是 proxy 自己发出去的回显。
// 空白归一化后必须与完整出站内容精确相等，避免短草稿误伤用户的新消息。
func isOutboundEcho(msgContent string, recentEchoes []string) bool {
	normalized := normalizeContent(msgContent)
	if normalized == "" {
		return false
	}
	for _, echo := range recentEchoes {
		if normalized == echo {
			return true
		}
	}
	return false
}

// roundReplyEchoEvidence identifies replies that this exact Round has already
// confirmed as sent. Unlike the subscription-wide recent echo cache, it has no
// time cutoff: a continuation can keep a Round open well beyond ten minutes.
// The scope stays narrow because only sent reply attempts from the current
// item's active plan and immutable plan history are included.
//
// ActionAttempt is the durable delivery record and survives daemon restart. A
// bound remote message ID is the strongest match; before DWS history has bound
// that ID, the persisted wire-content hash is the fallback. DeliveryUUID and
// RemoteTaskID remain on the same attempt for delivery audit, but DWS history
// messages do not expose either value, so they cannot identify a candidate
// directly.
type roundReplyEchoEvidence struct {
	remoteMessageIDs map[string]struct{}
	contentHashes    map[string]struct{}
}

func currentRoundReplyEchoEvidence(item *InboxItem) roundReplyEchoEvidence {
	evidence := roundReplyEchoEvidence{
		remoteMessageIDs: make(map[string]struct{}),
		contentHashes:    make(map[string]struct{}),
	}
	addAttempts := func(attempts []ActionAttempt) {
		for _, attempt := range attempts {
			if attempt.Type != ActionTypeReply || attempt.Status != ActionDeliverySent {
				continue
			}
			if remoteMessageID := strings.TrimSpace(attempt.RemoteMessageID); remoteMessageID != "" {
				evidence.remoteMessageIDs[remoteMessageID] = struct{}{}
			}
			if contentHash := strings.TrimSpace(attempt.OutboundContentHash); contentHash != "" {
				evidence.contentHashes[contentHash] = struct{}{}
			}
		}
	}
	if item == nil {
		return evidence
	}
	for _, record := range item.ActionPlanHistory {
		addAttempts(record.Attempts)
	}
	addAttempts(item.ActionAttempts)
	return evidence
}

// matchesID is the ID-level half: the message *is* one of this round's sent
// replies, identified by the remote message id we recorded from the receipt.
func (evidence roundReplyEchoEvidence) matchesID(message platformapi.Message) bool {
	for _, messageID := range []string{message.OpenMessageID, message.ID} {
		if messageID = strings.TrimSpace(messageID); messageID != "" {
			if _, ok := evidence.remoteMessageIDs[messageID]; ok {
				return true
			}
		}
	}
	return false
}

// matchesContent is the fingerprint half: same normalized text as something this
// round sent. It answers "same text", not "same sender".
func (evidence roundReplyEchoEvidence) matchesContent(message platformapi.Message) bool {
	if len(evidence.contentHashes) == 0 || normalizeContent(message.Content) == "" {
		return false
	}
	_, ok := evidence.contentHashes[outboundContentHash(message.Content)]
	return ok
}

// messageKey returns a stable id for dedup / trigger exclusion.
func messageKey(m platformapi.Message) string {
	if m.ID != "" {
		return m.ID
	}
	return m.OpenMessageID
}

// executionSenderRef derives the stable sender handle exposed to an execution
// process as ExecSenderEnv.
//
// Properties the handle must keep:
//
//   - Stable: the same person in the same subscription always maps to the same
//     value across rounds and across daemon restarts, so an execution agent can
//     use it as a binding-table key.
//   - Subscription-scoped and non-reversible: it is a truncated digest salted
//     with the subscription ID, derived only from the high-entropy openId (see
//     stableSenderID for why the corporate userId is not an acceptable input).
//     cc-stand does not hand raw contact identifiers to a third-party model, and
//     a leak of one subscription's handles says nothing about another's. See
//     senderRefDigestBytes for the width and its collision bound.
//   - Unambiguous: when a round cannot be attributed to exactly one peer
//     sender (group rounds with several senders, an aggregated window, a
//     proactive/console round with no incoming peer message at all) the handle
//     is empty. Callers that gate on per-person authorization must treat empty
//     as "unknown" and fail closed, never as "anyone".
func (e *Engine) executionSenderRef(subID string, item *InboxItem) string {
	if item == nil {
		return ""
	}
	messages := item.AllMessages()
	if len(messages) == 0 {
		return ""
	}
	triggered := make(map[string]struct{}, len(item.TriggeredMessageIDs))
	for _, id := range item.TriggeredMessageIDs {
		if id = strings.TrimSpace(id); id != "" {
			triggered[id] = struct{}{}
		}
	}
	var candidates []platformapi.Message
	if len(triggered) > 0 {
		for _, m := range messages {
			if k := messageKey(m); k != "" {
				if _, ok := triggered[k]; ok {
					candidates = append(candidates, m)
				}
			}
		}
	}
	if len(candidates) == 0 {
		// No explicit trigger attribution: fall back to the peer messages of the
		// round. Self messages are the account owner (or another consumer of the
		// same account), never the counterpart being authorized.
		for _, m := range messages {
			if !e.isSelfMessage(m) {
				candidates = append(candidates, m)
			}
		}
	}
	if len(candidates) == 0 {
		return ""
	}
	sender := stableSenderID(candidates[0])
	if sender == "" {
		return ""
	}
	for _, m := range candidates[1:] {
		if stableSenderID(m) != sender {
			return ""
		}
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(subID) + "\x00" + sender))
	return hex.EncodeToString(sum[:senderRefDigestBytes])
}

// senderRefDigestBytes is the truncated digest width of the sender handle.
//
// 16 bytes = 128 bits. The handle is a per-person authorization key, so the
// width is chosen to make accidental collision irrelevant rather than merely
// unlikely: within one subscription the birthday bound puts a 50% collision
// chance at ~2^64 distinct senders, and at a realistic 10^4 senders the
// probability is on the order of 10^-31. An 8-byte (64-bit) truncation would
// already be ample at that scale (~10^-12), but the extra bytes cost nothing —
// the value travels in an environment variable, not a fixed-width column — and
// a collision here would silently bind one person's authorization to another.
//
// Deliberately not configurable: two deployments choosing different widths would
// produce incomparable handles for the same person, which is worse than either
// width on its own.
const senderRefDigestBytes = 16

// stableSenderID returns the sender identifier used to derive the handle, or ""
// when the message carries none.
//
// Only the high-entropy openId qualifies. The corporate userId is deliberately
// NOT accepted as a fallback, even though it looks like a reasonable second
// choice: the handle is an unkeyed digest whose salt (subscription_id) is public
// — it travels in ExecSubscriptionEnv and appears in round IDs — so a
// low-entropy input space makes the handle reversible by dictionary attack.
// Anyone holding one handle plus one subscription id could enumerate the
// organisation's userId space and recover the person, which is exactly what the
// "non-reversible" property and the "never hand contact identifiers to a
// third-party model" invariant forbid. Widening the digest does not help:
// truncation length bounds collisions, not preimage searches over a guessable
// input.
//
// Returning "" instead is consistent with the fail-closed rule already stated for
// executionSenderRef — an unattributable round yields no handle, and a per-person
// authorization gate must refuse rather than guess. It costs nothing in practice:
// DWS reports openId on both the direct and the group message paths, so the
// fallback would only ever fire for an anomalous source, which is precisely the
// case where a wrong identity is worse than no identity.
func stableSenderID(m platformapi.Message) string {
	return strings.TrimSpace(m.SenderOpenID)
}

type ownerTriggerEvidence struct {
	messageIDs          map[string]struct{}
	latestTimestampMsec int64
}

// explicitOwnerTriggers returns the exact account-owner messages that legally
// triggered this round. The latest such instruction resets the manual-reply
// boundary: owner replies before it are superseded by the fresh instruction,
// while a later ordinary owner reply must still suppress automatic sending.
func (e *Engine) explicitOwnerTriggers(item *InboxItem) ownerTriggerEvidence {
	if item == nil || len(item.TriggeredMessageIDs) == 0 {
		return ownerTriggerEvidence{}
	}
	triggered := make(map[string]struct{}, len(item.TriggeredMessageIDs))
	for _, id := range item.TriggeredMessageIDs {
		if id = strings.TrimSpace(id); id != "" {
			triggered[id] = struct{}{}
		}
	}
	evidence := ownerTriggerEvidence{messageIDs: make(map[string]struct{})}
	for _, message := range item.AllMessages() {
		key := messageKey(message)
		if _, ok := triggered[key]; ok && e.isSelfMessage(message) {
			evidence.messageIDs[key] = struct{}{}
			if message.CreateTimeUnixMilli > evidence.latestTimestampMsec {
				evidence.latestTimestampMsec = message.CreateTimeUnixMilli
			}
		}
	}
	return evidence
}

// triggerBoundary returns the latest non-self (peer) message time in the round
// and the set of peer message ids. These are the messages the AI is replying to.
// Using the peer boundary (not max over all messages) avoids two miss cases:
// an owner reply pulled into the same aggregation round, and same-timestamp
// owner messages. hasPeer is false when the round carries no peer message.
func (e *Engine) triggerBoundary(item *InboxItem) (ts int64, peerIDs map[string]struct{}, hasPeer bool) {
	peerIDs = make(map[string]struct{})
	for _, m := range item.AllMessages() {
		if e.isSelfMessage(m) {
			continue
		}
		hasPeer = true
		if k := messageKey(m); k != "" {
			peerIDs[k] = struct{}{}
		}
		if m.CreateTimeUnixMilli > ts {
			ts = m.CreateTimeUnixMilli
		}
	}
	return ts, peerIDs, hasPeer
}

// defaultOwnerReplyGuardPollTimeout is the production bound for the owner-reply
// guard's single read-only DWS poll (see Engine.ownerReplyGuardPollTimeout).
const defaultOwnerReplyGuardPollTimeout = 8 * time.Second

// ownerReplySkipReason is the ignore reason / event text used when the guard
// skips an AI auto-send because the account owner already replied.
const ownerReplySkipReason = "默认本人回复后不再自动回复"

// messagesAfter gathers subscription messages created at/after afterMs from the
// local repository plus one best-effort, short-timeout read-only DWS poll,
// deduped by message id. A poll error or timeout degrades to the local
// repository only.
func (e *Engine) messagesAfter(ctx context.Context, sub dingconfig.SubscriptionConfig, afterMs int64) []platformapi.Message {
	seen := make(map[string]struct{})
	var out []platformapi.Message
	add := func(msgs []platformapi.Message) {
		for _, m := range msgs {
			m.Platform = sub.Platform
			if key := messageKey(m); key != "" {
				if _, ok := seen[key]; ok {
					continue
				}
				seen[key] = struct{}{}
			}
			out = append(out, m)
		}
	}
	add(e.store.LoadMessages(sub.ID, 0, afterMs, 200))
	if adapter := e.platformFor(sub.Platform); adapter != nil {
		start := time.UnixMilli(afterMs)
		// Resolve the timeout defensively: an Engine built via a struct literal
		// (some tests) leaves the field 0, which would make WithTimeout expire
		// immediately and silently force a no-poll fail-open. Fall back to the
		// production default in that case.
		timeout := e.ownerReplyGuardPollTimeout
		if timeout <= 0 {
			timeout = defaultOwnerReplyGuardPollTimeout
		}
		pollCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		type pollResult struct {
			msgs []platformapi.Message
			err  error
		}
		// Run the poll in a goroutine and bound the wait with pollCtx. The dws
		// command layer sets Cmd.WaitDelay so Output() unblocks shortly after ctx
		// cancel even if an orphaned grandchild holds the stdout pipe; the select
		// here additionally returns as soon as pollCtx is Done (timeout OR caller
		// cancel), so an early caller-cancel is honored instead of waiting the full
		// timeout. A slow poll finishes in the background (buffered channel, no
		// goroutine leak).
		ch := make(chan pollResult, 1)
		go func() {
			msgs, err := pollPlatformRecent(pollCtx, adapter, sub.Source, start, time.Now(), 50)
			ch <- pollResult{msgs: msgs, err: err}
		}()
		handle := func(r pollResult) {
			if r.err != nil {
				slog.Warn("owner-reply guard: fresh poll failed, using local repository only",
					"subscription", sub.ID, "error", r.err)
				return
			}
			add(r.msgs)
		}
		select {
		case r := <-ch:
			handle(r)
		case <-pollCtx.Done():
			// pollCtx is Done (timeout OR caller cancel). Before falling open, try a
			// non-blocking receive: the goroutine may have produced a valid result
			// right at the deadline, so we opportunistically use it instead of
			// discarding it. If nothing is ready we degrade to the local repository.
			// pollCtx is already cancelled here; the deferred cancel() reaps it, and
			// Cmd.WaitDelay bounds the child if it lingers on the stdout pipe.
			select {
			case r := <-ch:
				handle(r)
			default:
				// A genuine timeout is worth a Warn; a caller-cancel (e.g. daemon
				// shutdown) is expected and logged at Info to avoid shutdown noise.
				if errors.Is(pollCtx.Err(), context.Canceled) {
					slog.Info("owner-reply guard: fresh poll cancelled, using local repository only",
						"subscription", sub.ID)
				} else {
					slog.Warn("owner-reply guard: fresh poll timed out, using local repository only",
						"subscription", sub.ID, "timeout", timeout)
				}
			}
		}
	}
	return out
}

// skipRoundIfOwnerReplied checks before spawning an agent session whether the
// owner has already replied since the triggering message. If so, the round is
// marked ignored without consuming any agent tokens. This is the pre-round
// counterpart to the send-time ownerRepliedSinceTrigger guard: it prevents
// wasted sessions rather than just preventing wasted sends.
//
// Unlike the send-time guard, this check only queries local messages (no DWS
// poll). The daemon polls every listen_interval (default 1s), so any owner
// reply is in the local store within ~1s. This keeps the pre-round check
// instant and avoids adding network latency to every message. The send-time
// guard still does the full DWS poll as a safety net.
//
// Returns true if the round was skipped (caller should return immediately).
//
// Gated by ShouldSkipPreRoundOwnerReplied, NOT by ShouldSkipOwnerReplied: the
// two are independent switches. A same-account multi-instance deployment (for
// example a cloud digital-employee instance answering in ~2s plus a local
// cc-stand polling every 30s) needs the send-time dedup net but must not let
// the pre-round check silently disable every direct chat, because a self
// message from the other instance is indistinguishable from a human reply.
func (e *Engine) skipRoundIfOwnerReplied(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID string) bool {
	if !sub.ShouldSkipPreRoundOwnerReplied() {
		return false
	}
	if sub.Source.Type != "user" {
		return false
	}
	item := e.store.Item(itemID)
	if item == nil {
		return false
	}
	if isTerminalStatus(item.Status) {
		return false
	}
	evidence, replied := e.ownerRepliedSinceTriggerLocal(sub, item)
	if !replied {
		return false
	}
	preRoundSkipReason := preRoundSkipReasonWithEvidence(evidence)
	var committed bool
	_, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if isTerminalStatus(i.Status) {
			return
		}
		i.Status = StatusIgnored
		i.Decision = &Decision{Action: "ignore", Reasoning: preRoundSkipReason}
		i.UpdatedAt = time.Now()
		committed = true
	})
	if err != nil || !committed {
		return false
	}
	e.appendEvent(itemID, EventRecord{
		At:      time.Now(),
		Role:    "system",
		Type:    agentruntime.EventText,
		Content: "pre_round_skipped: " + preRoundSkipReason,
	})
	e.emit("inbox_ignored", map[string]any{"id": itemID, "reason": preRoundSkipReason, "pre_round": true})
	slog.Info("pre-round owner-reply guard: skipped agent session",
		"subscription", sub.ID, "item", itemID,
		"evidence_message_id", evidence.MessageID,
		"evidence_open_message_id", evidence.OpenMessageID,
		"evidence_create_time_unix_milli", evidence.CreateTimeUnixMilli,
		"evidence_direct_send", evidence.DirectSend)
	return true
}

// preRoundSkipReasonBase is the stable prefix of the pre-round ignore reason.
// Operators and tests match on it; evidence is appended after it.
const preRoundSkipReasonBase = "pre-round: 本人已回复，跳过 agent session"

// outboundOrigin is the three-state answer to "who produced this self message?".
//
// Before R1 the guard treated every self message it could not match against its
// own outbound echoes as the human owner. That is correct for a single-consumer
// account and silently fatal for a shared one: as soon as a second consumer of the
// same DingTalk account (a cloud digital employee, another machine's cc-stand)
// answered first, the guard fired, the round was ignored, and the only trace was
// one `ignored` row — the local instance stopped answering every direct chat.
//
// The platform does not report *which* instance sent a message, but it does
// report *whether an agent* sent it (platformapi.Message.AgentSent), and that one
// bit is enough: "ours or not" is already answered by the local outbound binding
// (content hash / bound attempt / this round's echo evidence).
type outboundOrigin string

const (
	// originOwnerHuman: the platform positively reports a human typed it. This is
	// the case the owner-reply guard exists for.
	originOwnerHuman outboundOrigin = "owner_human"
	// originSelfInstance: matched a locally recorded outbound, i.e. this cc-stand
	// sent it and DWS echoed it back.
	originSelfInstance outboundOrigin = "self_instance"
	// originPeerInstance: an agent sent it and it is not ours, so another consumer
	// of the same account answered. Must never fire the owner-reply guard.
	originPeerInstance outboundOrigin = "peer_instance"
	// originUnattributed: the platform gave no AI-send signal at all. Resolved by
	// unknownAgentSentOrigin, and reported as such in the evidence so an operator
	// can tell a real human reply from a fallback verdict.
	originUnattributed outboundOrigin = "unattributed"
)

// unknownAgentSentOrigin decides the unattributed case.
//
// It fails toward "the human owner", i.e. it preserves the pre-R1 behaviour, and
// that choice is deliberate: a guard that fires too often suppresses a round,
// which stays visible as an `ignored` item carrying evidence an operator can read
// and revert; a guard that never fires lets the agent send on top of a human
// reply, which is an outbound message that cannot be unsent. The peer review
// argued for the opposite default (a wrong late answer beats no answer, because a
// cloud instance answering wrongly is the observed failure); that is a product
// trade-off, so it lives here as one named constant instead of being baked into
// the scan, and flipping it must be a deliberate, reviewed decision.
//
// Reachable only for platforms that report no AI-send signal: the DingTalk
// adapter always answers yes or no, so on the only shipping platform this
// constant is what legacy archived messages (AgentSent absent) resolve to.
const unknownAgentSentOrigin = originOwnerHuman

// classifyOutboundOrigin maps one self message onto the three-state origin.
// match must come from matchesLocalOutbound, which separates ID-level proof from
// a content-fingerprint match; passing a constant here would make
// originSelfInstance unreachable and turn "peer instance" into a guess by
// elimination.
func classifyOutboundOrigin(msg platformapi.Message, match localOutboundMatch) outboundOrigin {
	if match != localOutboundNone {
		return originSelfInstance
	}
	switch msg.AgentSent {
	case platformapi.AgentSentYes:
		return originPeerInstance
	case platformapi.AgentSentNo:
		return originOwnerHuman
	default:
		return originUnattributed
	}
}

// firesOwnerReplyGuard reports whether this origin means "the human owner already
// answered, so do not send".
func (o outboundOrigin) firesOwnerReplyGuard() bool {
	switch o {
	case originOwnerHuman:
		return true
	case originUnattributed:
		return unknownAgentSentOrigin == originOwnerHuman
	default:
		return false
	}
}

// label renders the origin for operator-facing evidence. It never includes
// message content.
func (o outboundOrigin) label() string {
	switch o {
	case originOwnerHuman:
		return "本人手打"
	case originSelfInstance:
		return "本实例出站"
	case originPeerInstance:
		return "对等实例（同账号的另一个 AI 消费方）"
	case originUnattributed:
		return "未见 AI 发送标识，按保守方向视为本人"
	default:
		return string(o)
	}
}

// ownerReplyEvidence records which self message made an owner-reply guard fire.
//
// Without it the Inbox only says "本人已回复", which an operator reads as "the
// human handled it". In a same-account multi-instance deployment the real cause
// is usually another consumer of the account answering first, and the local
// instance is silently doing nothing for every direct chat. Carrying the message
// identity and timestamp makes that visible at a glance.
type ownerReplyEvidence struct {
	MessageID           string
	OpenMessageID       string
	CreateTimeUnixMilli int64
	CreateTime          string
	// Origin distinguishes a human reply from the fallback verdict taken when the
	// platform reported no AI-send signal. Both fire the guard, but only the
	// first one is positive evidence that the owner answered, and an operator
	// triaging a silent direct chat needs to see the difference.
	Origin outboundOrigin
	// DirectSend means the evidence is a locally recorded console DirectSend
	// (which never lands in the message store until DWS echoes it back) rather
	// than a polled self message.
	DirectSend bool
	// Boundary is the round-local CreatedAt used by the DirectSend check.
	Boundary time.Time
}

// String renders the evidence as a short, secret-free suffix for the ignore
// reasoning. Message content is never included.
func (v ownerReplyEvidence) String() string {
	if v.DirectSend {
		if v.Boundary.IsZero() {
			return "控制台直发"
		}
		return "控制台直发，本轮创建于 " + v.Boundary.Format(time.RFC3339)
	}
	id := strings.TrimSpace(v.MessageID)
	if id == "" {
		id = strings.TrimSpace(v.OpenMessageID)
	}
	if id == "" {
		return ""
	}
	at := strings.TrimSpace(v.CreateTime)
	if at == "" && v.CreateTimeUnixMilli > 0 {
		at = time.UnixMilli(v.CreateTimeUnixMilli).Format(time.RFC3339)
	}
	if at == "" {
		if v.Origin != "" {
			return "self 消息 " + id + "（" + v.Origin.label() + "）"
		}
		return "self 消息 " + id
	}
	if v.Origin != "" {
		return "self 消息 " + id + " @ " + at + "（" + v.Origin.label() + "）"
	}
	return "self 消息 " + id + " @ " + at
}

func preRoundSkipReasonWithEvidence(v ownerReplyEvidence) string {
	if detail := v.String(); detail != "" {
		return preRoundSkipReasonBase + "（证据: " + detail + "）"
	}
	return preRoundSkipReasonBase
}

// subscriptionOutboundMessageIDs collects the remote message ids this instance
// recorded for a subscription, in ANY delivery status.
//
// A remote id we wrote ourselves is positive proof of local origin. The content
// fingerprint is not: our own outbound escapes the 10-minute echo window through
// at least three routes that need no platform assumption — delivery
// reconciliation downgrading an attempt out of `sent` (it then leaves
// actionPlanReplyEchoes while the message stays in the workspace history), the
// 10–15 minute gap between the echo window and replyBindingWindow, and an
// AI-disclosure / @-target edit between send and read-back (which changes the
// recomputed fingerprint). Without positive evidence, "another consumer of this
// account answered" is a verdict by elimination, and the operator-facing label
// states it as a fact.
//
// Scope, stated because it bounds the observation rather than the verdict: the
// scan covers the subscription's **memory-resident** rounds
// (ListInboxForSubscriptionFor excludes terminal rounds already evicted to the
// SQLite archive), so after a restart or eviction the ids of older rounds leave
// the set and those messages fall back to the content/agent-sent path. Reading
// the archived merge view instead would put a full-table read on every guard
// invocation — not a trade an observation-only path should make. The known cost
// is recorded in docs/owner-reply-skip-design.md (F3 detection degrades across
// restarts).
//
// Retained with NO production callers, deliberately, for the same reason as
// outboundEchoes: production paths take the id leg from outboundEchoEvidenceFor (one
// scan for both legs), while tests and the design docs that name this collector keep
// it resolvable. A new production caller must go through the merged helper.
func (e *Engine) subscriptionOutboundMessageIDs(subID string) map[string]struct{} {
	return outboundMessageIDs(e.store.ListInboxForSubscriptionFor(subID, InboxReadPurposeGuard))
}

// outboundMessageIDs is the item-set half of subscriptionOutboundMessageIDs, so the
// echo filter can reuse one scan for both legs.
func outboundMessageIDs(items []*InboxItem) map[string]struct{} {
	ids := make(map[string]struct{})
	collect := func(attempts []ActionAttempt) {
		for _, attempt := range attempts {
			if attempt.Type != ActionTypeReply {
				continue
			}
			if id := strings.TrimSpace(attempt.RemoteMessageID); id != "" {
				ids[id] = struct{}{}
			}
		}
	}
	for _, item := range items {
		for _, record := range item.ActionPlanHistory {
			collect(record.Attempts)
		}
		collect(item.ActionAttempts)
	}
	return ids
}

// localOutboundMatch says *how* a self message was recognised as this instance's
// own outbound. The distinction is the point: the two kinds carry different
// evidential weight, and conflating them is how an observation quietly becomes an
// assertion — the failure mode this whole CR keeps running into.
type localOutboundMatch int

const (
	// localOutboundNone: no local evidence at all.
	localOutboundNone localOutboundMatch = iota
	// localOutboundByID: matched a remote message id this instance recorded from a
	// delivery receipt, or this round's own sent reply attempt. ID-level: the
	// message *is* the one we sent.
	localOutboundByID
	// localOutboundByContent: only the content fingerprint matched — the text
	// equals something this instance sent inside the echo window. That answers
	// "same text", not "same sender": a peer instance sharing the disclosure
	// template produces identical text, and the owner can quote or forward our own
	// reply back into the conversation. Counted as ours for the guard (neither
	// verdict fires it, so the conclusion is unchanged) but never as ID-level
	// proof.
	localOutboundByContent
)

func (m localOutboundMatch) String() string {
	switch m {
	case localOutboundByID:
		return "remote_message_id"
	case localOutboundByContent:
		return "content_fingerprint"
	default:
		return "none"
	}
}

// matchesLocalOutbound reports how strongly a self message is attributable to this
// instance: a recorded remote message id (any delivery status) or this round's own
// sent reply id ⇒ ID-level; otherwise the round's content hashes or the
// subscription's recent content fingerprints ⇒ content-level; otherwise none.
func matchesLocalOutbound(m platformapi.Message, remoteIDs map[string]struct{}, roundEchoes roundReplyEchoEvidence, contentEchoes []string) localOutboundMatch {
	if matchesRecordedOutboundID(m, remoteIDs) {
		return localOutboundByID
	}
	if roundEchoes.matchesID(m) {
		return localOutboundByID
	}
	if roundEchoes.matchesContent(m) || isOutboundEcho(m.Content, contentEchoes) {
		return localOutboundByContent
	}
	return localOutboundNone
}

// matchesRecordedOutboundID reports whether a polled message is one this instance
// already sent, identified by the remote message id from the delivery receipt.
//
// Content fingerprints cannot carry this alone, because the platform rewrites
// outbound text on the way back. Measured 2026-09-17 on a real self-chat round:
// the reply cc-stand sent was 275 chars, the same message polled back was 293 —
// ordered-list markers were renumbered ("1)" → "1.") and a signature line was
// appended — while the receipt's remote_message_id equalled the polled
// open_message_id exactly. Without the ID leg our own reply is ingested as a new
// inbound message: it creates a round, spends a proxy turn, and is stopped only by
// the model deciding to ignore it.
func matchesRecordedOutboundID(m platformapi.Message, ids map[string]struct{}) bool {
	if len(ids) == 0 {
		return false
	}
	for _, id := range []string{m.OpenMessageID, m.ID} {
		if id = strings.TrimSpace(id); id != "" {
			if _, ok := ids[id]; ok {
				return true
			}
		}
	}
	return false
}

// outboundEchoFilter is the ingestion-side answer to "is this polled message our
// own outbound coming back?". It combines the two independent mechanisms: the
// content fingerprints (historical, and the only thing that catches intermediate
// messages the InboxItem snapshot does not record) and the recorded remote message
// ids (ID-level, and the only thing that survives a platform-side rewrite).
// Neither alone is sufficient; treating either as sufficient is what let a
// self-echo through.
type outboundEchoFilter struct {
	contents  []string
	remoteIDs map[string]struct{}
}

func (f outboundEchoFilter) empty() bool {
	return len(f.contents) == 0 && len(f.remoteIDs) == 0
}

// outboundEchoLeg names which evidence recognised a message as this instance's own
// outbound. The point of naming it: a suppressed message never reaches the store, so
// without the leg in the log an operator cannot tell an exact id match (always ours)
// from a content fingerprint match (the platform may have rewritten the text, and a
// coincidental match is at least conceivable).
type outboundEchoLeg string

const (
	outboundEchoLegNone     outboundEchoLeg = ""
	outboundEchoLegRemoteID outboundEchoLeg = "remote_id"
	outboundEchoLegContent  outboundEchoLeg = "content"
)

// echoSuppressLogLimit bounds the dedupe set behind logSuppressedEcho.
const echoSuppressLogLimit = 512

// matchLeg reports which leg recognised the message, strongest first. matches is
// this plus a boolean cast; the id leg is checked first because it is the exact
// evidence, and reporting the weaker one when both fire would understate confidence.
func (f outboundEchoFilter) matchLeg(m platformapi.Message) outboundEchoLeg {
	if matchesRecordedOutboundID(m, f.remoteIDs) {
		return outboundEchoLegRemoteID
	}
	if isOutboundEcho(m.Content, f.contents) {
		return outboundEchoLegContent
	}
	return outboundEchoLegNone
}

func (f outboundEchoFilter) matches(m platformapi.Message) bool {
	return f.matchLeg(m) != outboundEchoLegNone
}

// logSuppressedEcho is the only trace a suppressed message leaves: it never reaches
// the store, so without this line an operator asking "where did that message go" has
// nothing to read, and cannot tell an exact id match (always ours) from a content
// fingerprint match (the fallible leg).
//
// It logs at Info on purpose. Debug would be unreachable in production: nothing in
// non-test code calls slog.SetDefault or sets a level, so the default handler drops
// everything below Info, and the field would exist only for tests — while the
// comparable silent drop in enqueueMessage (an agent-sent self message not triggering
// a round) is logged at Info. Identifiers and the evidence leg only, never content.
//
// One line per (subscription, message, leg, path): see echoSuppressLogged for why the
// sync path would otherwise repeat every tick. The message component goes through
// messageKey rather than using m.ID bare, and path is part of the key:
//
//   - a bare m.ID collapses every id-less message of a subscription into one line,
//     and the content leg needs no id at all — so the log whose whole purpose is
//     attribution would go silent for exactly the messages whose id is missing.
//     matchesRecordedOutboundID accepts either id field, so the key must too.
//   - the same message can be dropped by both ingestion paths; without path in the
//     key the survivor's `path=` field would attribute both drops to one of them.
//     The cost is at most two lines per message per subscription.
func (e *Engine) logSuppressedEcho(subID string, m platformapi.Message, leg outboundEchoLeg, path string) {
	key := subID + "|" + messageKey(m) + "|" + string(leg) + "|" + path
	e.echoSuppressLogMu.Lock()
	if e.echoSuppressLogged == nil {
		e.echoSuppressLogged = make(map[string]struct{})
	}
	if _, seen := e.echoSuppressLogged[key]; seen {
		e.echoSuppressLogMu.Unlock()
		return
	}
	if len(e.echoSuppressLogged) >= echoSuppressLogLimit {
		e.echoSuppressLogged = make(map[string]struct{})
	}
	e.echoSuppressLogged[key] = struct{}{}
	e.echoSuppressLogMu.Unlock()

	slog.Info("skipping outbound echo",
		"subscription", subID,
		"msg_id", m.ID,
		"open_message_id", m.OpenMessageID,
		"evidence", string(leg),
		"path", path)
}

// outboundEchoFilterFor builds the filter for one subscription. includeDirectSends
// has the same meaning as in outboundEchoes: ingestion passes true (a console
// direct-send polled back must not re-trigger the proxy), the owner-reply guard
// passes false (a direct-send IS the owner replying).
//
// Both legs come from ONE inbox scan (outboundEchoEvidenceFor): this constructor
// runs per poll tick per subscription on the ingestion paths, and each
// ListInboxForSubscriptionFor call takes the store write lock and copies plus sorts
// every resident round of the subscription.
//
// window bounds the CONTENT leg only, and that asymmetry is deliberate. The id leg
// is an exact match against ids this instance recorded, so it has no false-positive
// shape to bound: an echo polled back late (daemon downtime, backlog catch-up) is
// still provably ours, and dropping it from the set would recreate the round the id
// leg exists to prevent. Its bound is residency, not the window — ids leave the set
// when their round is evicted, which is the narrowing documented in
// docs/bug-outbound-echo-reprocess.md.
func (e *Engine) outboundEchoFilterFor(sub dingconfig.SubscriptionConfig, window time.Duration, includeDirectSends bool, runtimeConfig dingconfig.RuntimeConfig) outboundEchoFilter {
	contents, remoteIDs := e.outboundEchoEvidenceFor(sub, window, includeDirectSends, runtimeConfig)
	return outboundEchoFilter{contents: contents, remoteIDs: remoteIDs}
}

// outboundProvenanceConflict reports the one combination that proves the
// platform's AI-send signal has moved or disappeared: a message this instance
// demonstrably sent (matched by remote message id — ours are always agent-sent)
// that the platform reports as human-typed.
//
// ID-level evidence only, on purpose. A content-fingerprint match cannot support
// this claim: the owner quoting our own reply back inside the 10-minute echo
// window is agent-sent-no *and* content-identical, and blaming "the marker moved"
// for that would point an operator at an event that never happened.
//
// On DingTalk this is the only way F3 becomes observable. A renamed or dropped
// messageAiSendFlag maps to AgentSentNo, i.e. straight to originOwnerHuman — the
// same verdict, label and (absence of) logging as a genuine human reply — so the
// "no AI-send signal seen" evidence cannot detect it there; it only covers
// archived messages and platforms that report no signal at all.
func outboundProvenanceConflict(msg platformapi.Message, match localOutboundMatch) bool {
	return match == localOutboundByID && msg.AgentSent == platformapi.AgentSentNo
}

// resolveOutboundOrigin classifies one self message and logs the verdicts that an
// operator has to be able to tell apart afterwards:
//
//   - peer instance (Info): agent-sent, no local outbound evidence;
//   - our own outbound recognised by content fingerprint only (Info): the weak
//     evidence kind, named so it is never readable as ID-level proof;
//   - no AI-send signal at all (Warn): the guard is falling back;
//   - ID-level local outbound that the platform reports as human-typed (Warn):
//     the agent-send marker moved, or the receipt binding is wrong.
//
// The two remaining combinations are deliberately silent: ID-level own outbound
// (routine, and it never fires the guard) and a positive human reply (the case the
// guard exists for, already recorded in ownerReplyEvidence). Identifiers,
// timestamps and the evidence kind only — never message content, sender display
// name or reasoning.
func resolveOutboundOrigin(subID, itemID string, msg platformapi.Message, match localOutboundMatch) outboundOrigin {
	origin := classifyOutboundOrigin(msg, match)
	if outboundProvenanceConflict(msg, match) {
		slog.Warn("owner-reply guard: an outbound this instance sent (matched by remote message id) carries no AI-send signal — either the platform's agent-send marker moved or disappeared, or the receipt binding is wrong; check aiSendFlagKeys",
			"subscription", subID, "item", itemID,
			"message_id", msg.ID, "open_message_id", msg.OpenMessageID,
			"create_time_unix_milli", msg.CreateTimeUnixMilli,
			"local_outbound_evidence", match.String())
	}
	switch origin {
	case originSelfInstance:
		if match == localOutboundByContent {
			// Ambiguous by construction: identical text is also what a peer instance
			// sharing the disclosure template produces. Say which evidence matched.
			slog.Info("owner-reply guard: self message matches a local outbound by content fingerprint only (not ID-level)",
				"subscription", subID, "item", itemID, "origin", string(origin),
				"message_id", msg.ID, "open_message_id", msg.OpenMessageID,
				"create_time_unix_milli", msg.CreateTimeUnixMilli,
				"local_outbound_evidence", match.String())
		}
	case originPeerInstance:
		slog.Info("owner-reply guard: self message is agent-sent and matches no local outbound",
			"subscription", subID, "item", itemID, "origin", string(origin),
			"message_id", msg.ID, "open_message_id", msg.OpenMessageID,
			"create_time_unix_milli", msg.CreateTimeUnixMilli,
			"local_outbound_evidence", match.String())
	case originUnattributed:
		slog.Warn("owner-reply guard: self message carries no AI-send signal; falling back to the owner verdict",
			"subscription", subID, "item", itemID, "origin", string(origin),
			"resolved_as", string(unknownAgentSentOrigin),
			"message_id", msg.ID, "open_message_id", msg.OpenMessageID,
			"create_time_unix_milli", msg.CreateTimeUnixMilli,
			"local_outbound_evidence", match.String())
	}
	return origin
}

// ownerRepliedSinceTriggerLocal is a local-only variant of
// ownerRepliedSinceTrigger that does NOT perform a DWS poll. It checks the
// round's own messages and the local message store. This is safe because the
// daemon polls DWS every listen_interval (~1s), so any owner reply is already
// in the local store by the time the pre-round guard runs (especially when
// message_process_delay > 0).
//
// It returns the evidence behind a positive verdict so the caller can record
// which self message fired the guard, and why that message counts as the owner:
// a self message can also come from another consumer of the same DingTalk
// account, which must not fire the guard (see outboundOrigin).
func (e *Engine) ownerRepliedSinceTriggerLocal(sub dingconfig.SubscriptionConfig, item *InboxItem) (ownerReplyEvidence, bool) {
	ownerTriggers := e.explicitOwnerTriggers(item)
	triggerTs, peerIDs, hasPeer := e.triggerBoundary(item)
	if !hasPeer || triggerTs <= 0 {
		return ownerReplyEvidence{}, false
	}
	guardBoundaryTs := max(triggerTs, ownerTriggers.latestTimestampMsec)
	if e.ownerDirectSendSinceTrigger(sub.ID, item.CreatedAt) {
		return ownerReplyEvidence{DirectSend: true, Boundary: item.CreatedAt}, true
	}
	// Candidates: the round's own messages + local store messages after trigger.
	// No DWS poll here — that is the send-time guard's job.
	candidates := append([]platformapi.Message(nil), item.AllMessages()...)
	candidates = append(candidates, e.store.LoadMessages(sub.ID, 0, guardBoundaryTs-1, 200)...)
	echoes, remoteIDs := e.outboundEchoEvidenceFor(sub, dingconfig.EchoGuardWindow, false, e.runtimeConfigSnapshot())
	// Positive local-origin evidence, so "peer instance" is never a verdict by
	// elimination: this round's sent reply attempts plus every remote message id
	// this instance recorded for the subscription (in any delivery status).
	roundEchoes := currentRoundReplyEchoEvidence(item)
	for _, m := range candidates {
		if k := messageKey(m); k != "" {
			if _, ok := peerIDs[k]; ok {
				continue
			}
			if _, ok := ownerTriggers.messageIDs[k]; ok {
				continue // explicit Proxy instruction, not a manual peer reply
			}
		}
		if m.CreateTimeUnixMilli < guardBoundaryTs {
			continue
		}
		if !e.isSelfMessage(m) {
			continue
		}
		origin := resolveOutboundOrigin(sub.ID, item.ID, m, matchesLocalOutbound(m, remoteIDs, roundEchoes, echoes))
		if !origin.firesOwnerReplyGuard() {
			// Either our own outbound echo, or an agent that is not us: another
			// consumer of the same account answered first. Calling that "the owner
			// replied" is precisely the silent failure R1 removes, so keep scanning.
			continue
		}
		return ownerReplyEvidence{
			MessageID:           m.ID,
			OpenMessageID:       m.OpenMessageID,
			CreateTimeUnixMilli: m.CreateTimeUnixMilli,
			CreateTime:          m.CreateTime,
			Origin:              origin,
		}, true
	}
	return ownerReplyEvidence{}, false
}

// ownerRepliedSinceTrigger reports whether the account owner manually replied to
// the peer at/after the round's triggering (peer) message in a direct chat. When
// true, the pending AI auto-send should be skipped: the human already handled
// the conversation. A self message sent by *another* consumer of the same account
// does not count (outboundOrigin), so a peer instance answering first no longer
// suppresses this instance's reply. Read-only; failures fall back to "not
// replied" (fail-open).
func (e *Engine) ownerRepliedSinceTrigger(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem) bool {
	if sub.Source.Type != "user" {
		return false
	}
	ownerTriggers := e.explicitOwnerTriggers(item)
	triggerTs, peerIDs, hasPeer := e.triggerBoundary(item)
	if !hasPeer || triggerTs <= 0 {
		return false
	}
	guardBoundaryTs := max(triggerTs, ownerTriggers.latestTimestampMsec)
	// A console DirectSend records only an InboxItem (Direct=true, SentAt set) —
	// it does NOT AppendMessages, so it is invisible to the candidate scan below
	// until DWS echoes it back via poll. If the owner just direct-sent and the
	// echo hasn't landed yet (or the poll fails/times out), we must still treat
	// it as "owner replied". Detect it directly from the local repository, using
	// the round item's local CreatedAt as the boundary (both it.SentAt and
	// item.CreatedAt are local wall-clock, so this avoids the local-vs-server
	// clock skew that comparing against the peer trigger's server timestamp
	// would introduce).
	if e.ownerDirectSendSinceTrigger(sub.ID, item.CreatedAt) {
		return true
	}
	// Candidates: the round's own messages (catches an owner reply pulled into
	// the same aggregation window) plus messages gathered at/after the trigger
	// (local repo ∪ one bounded DWS poll). afterMs is triggerTs-1 so exactly
	// same-millisecond messages are included; the >= triggerTs filter below keeps them.
	candidates := append([]platformapi.Message(nil), item.AllMessages()...)
	candidates = append(candidates, e.messagesAfter(ctx, sub, guardBoundaryTs-1)...)
	// echoes 排除用户 DirectSend（Direct=true）：那是本人手动直发，属于「本人已回复」，
	// 不能当成 AI 回显而被过滤掉，否则用户直发时 guard 会失效。
	echoes, remoteIDs := e.outboundEchoEvidenceFor(sub, dingconfig.EchoGuardWindow, false, e.runtimeConfigSnapshot())
	roundEchoes := currentRoundReplyEchoEvidence(item)
	for _, m := range candidates {
		if k := messageKey(m); k != "" {
			if _, ok := peerIDs[k]; ok {
				continue // skip the peer trigger messages themselves
			}
			if _, ok := ownerTriggers.messageIDs[k]; ok {
				continue // explicit Proxy instruction, not a manual peer reply
			}
		}
		if m.CreateTimeUnixMilli < guardBoundaryTs {
			continue // only owner messages at/after the trigger boundary
		}
		if !e.isSelfMessage(m) {
			continue
		}
		if origin := resolveOutboundOrigin(sub.ID, item.ID, m, matchesLocalOutbound(m, remoteIDs, roundEchoes, echoes)); !origin.firesOwnerReplyGuard() {
			// cc-stand's own reply/intermediate echo, or an agent that is not us:
			// neither is the owner taking over the conversation.
			continue
		}
		return true
	}
	return false
}

// ownerDirectSendSinceTrigger reports whether the account owner performed a
// console DirectSend (a Direct=true InboxItem with SentAt at/after since) for
// this subscription. DirectSend only Upserts an InboxItem and never appends a
// message, so it must be checked here rather than relying on a DWS echo. since
// is the round item's local CreatedAt: both it.SentAt and since are local
// wall-clock, keeping the comparison clock-consistent (a slightly-before-ingest
// direct-send is missed, which fails toward sending rather than over-suppressing).
func (e *Engine) ownerDirectSendSinceTrigger(subID string, since time.Time) bool {
	return e.store.HasDirectSendSince(subID, since)
}

// parseDecision parses the legacy proxy decision JSON protocol. Current proxy
// sessions act through cc-stand CLI commands; this remains for old sessions,
// fallback parsing, and regression coverage.
func parseDecision(text string) (*Decision, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, fmt.Errorf("empty decision")
	}
	var d Decision
	if err := json.Unmarshal([]byte(text), &d); err == nil && d.Action != "" {
		return normalizeDecision(&d), nil
	}
	start := strings.Index(text, "{")
	end := strings.LastIndex(text, "}")
	if start >= 0 && end > start {
		raw := text[start : end+1]
		if err := json.Unmarshal([]byte(raw), &d); err == nil && d.Action != "" {
			return normalizeDecision(&d), nil
		}
		if d := parseDecisionFields(raw); d.Action != "" {
			return normalizeDecision(d), nil
		}
	}
	return nil, fmt.Errorf("agent did not return legacy decision JSON: %s", text)
}

func parseDecisionFields(text string) *Decision {
	return &Decision{
		Action:     extractJSONStringField(text, "action"),
		Reasoning:  extractJSONStringField(text, "reasoning"),
		Task:       extractJSONStringField(text, "task"),
		ReplyDraft: extractJSONStringField(text, "reply_draft"),
	}
}

func extractJSONStringField(text, field string) string {
	re := regexp.MustCompile(`(?s)"` + regexp.QuoteMeta(field) + `"\s*:\s*"((?:\\.|[^"\\])*)"`)
	match := re.FindStringSubmatch(text)
	if len(match) < 2 {
		return ""
	}
	value, err := strconv.Unquote(`"` + match[1] + `"`)
	if err != nil {
		return match[1]
	}
	return value
}

func normalizeDecision(d *Decision) *Decision {
	d.Action = strings.TrimSpace(strings.ToLower(d.Action))
	return d
}

// generateExecID 生成类似 tool call ID 的执行标识，格式 "exec-xxxxxxxx"。
func generateExecID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "exec-" + hex.EncodeToString(b[:])
}
