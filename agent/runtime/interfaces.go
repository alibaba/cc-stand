package agentruntime

import (
	"context"
	"errors"
)

// ErrNotSupported indicates that an optional operation is unavailable.
var ErrNotSupported = errors.New("operation not supported by this platform")

// SessionEnvInjector is an optional interface for agents that accept
// per-session environment variables supplied by the caller.
type SessionEnvInjector interface {
	SetSessionEnv(env []string)
}

// StartBoundSessionEnv marks agents whose running session subprocess snapshots
// SessionEnvInjector values only at StartSession. Callers must close/resume the
// transport before relying on a newly injected per-Turn capability.
type StartBoundSessionEnv interface {
	SessionEnvIsStartBound()
}

// SessionIDValidator is an optional interface for agents that can validate
// whether a stored session ID actually belongs to the current project's
// session store. The engine uses this to prevent cross-project session
// context leakage (issue #599): a stale ID from another project's workspace
// would otherwise resume the wrong conversation history.
//
// Implementations should return false when:
//   - the session ID is empty
//   - the session file does not exist under the agent's per-project store
//   - the agent cannot determine the current project directory
//
// The engine treats a false return as "clear the stored ID and start fresh".
type SessionIDValidator interface {
	ValidateSessionID(ctx context.Context, sessionID string) bool
}

// Agent abstracts an AI coding assistant such as Claude Code or Codex.
// All agents must support persistent bidirectional sessions via StartSession.
type Agent interface {
	Name() string
	// StartSession creates or resumes an interactive session with a persistent process.
	StartSession(ctx context.Context, sessionID string) (AgentSession, error)
	// ListSessions returns sessions known to the agent backend.
	ListSessions(ctx context.Context) ([]AgentSessionInfo, error)
	Stop() error
}

// SessionForker creates a separate provider session from an existing one.
// A fork must never resume the source ID as the writable target. Adapters
// without a native fork operation leave this interface unimplemented.
type SessionForker interface {
	ForkSession(ctx context.Context, sourceID string) (AgentSession, error)
}

// ExternalSessionDiscoverer is an explicit opt-in for adapters whose
// ListSessions output is safe to expose as provider-native sessions that may
// later be resumed by cc-stand. ListSessions remains on Agent for legacy UI
// uses; this marker prevents every historical adapter from silently entering
// the Execution catalog.
type ExternalSessionDiscoverer interface {
	ExternalSessionDiscoveryEnabled()
}

// ExternalSessionStarter is implemented by adapters that discover provider
// sessions requiring a continuation transport other than StartSession's
// default one. The transport value is adapter-owned opaque metadata returned
// by AgentSessionInfo.Transport. Callers must not synthesize it.
type ExternalSessionStarter interface {
	StartExternalSession(ctx context.Context, sessionID, transport string) (AgentSession, error)
}

// ToollessSessionStarter is implemented only by agents that can enforce an
// output-only model session at the adapter boundary. Callers must not emulate
// this with permission prompts: bypass modes may execute tools without asking.
type ToollessSessionStarter interface {
	StartToollessSession(ctx context.Context) (AgentSession, error)
}

// StructuredToollessSessionStarter is the output-only variant for callers
// whose protocol has its own JSON schema. The adapter, not a prompt, must bind
// the schema to the model process. Existing ToollessSessionStarter callers keep
// their adapter default schema/format.
type StructuredToollessSessionStarter interface {
	StartToollessSessionWithSchema(ctx context.Context, schema string) (AgentSession, error)
}

// AgentSession represents a running interactive agent session with a persistent process.
type AgentSession interface {
	// Send sends a user message (with optional images and files) to the running agent process.
	Send(prompt string, images []ImageAttachment, files []FileAttachment) error
	// RespondPermission sends a permission decision back to the agent process.
	RespondPermission(requestID string, result PermissionResult) error
	// Events returns the channel that emits agent events (kept open across turns).
	Events() <-chan Event
	// CurrentSessionID returns the current agent-side session ID.
	CurrentSessionID() string
	// Alive returns true if the underlying process is still running.
	Alive() bool
	// Close terminates the session and its underlying process.
	Close() error
}

// SessionStartupProgress is harness state, never model output. Reason is a
// safe category (timeout, disconnected, internal, closed, system), not provider
// diagnostics. Phase is the latest failed step (initialize or process_start),
// or process_fallback when starting directly after guardian recovery is exhausted,
// independent of the shared launch cap used by Attempt and MaxAttempts.
type SessionStartupProgress struct {
	Phase       string
	Reason      string
	Attempt     int
	MaxAttempts int
}

// SessionProgressSender scopes startup cancellation and synchronous progress to
// one Send. Implementations must not retain the callback after Send returns or
// publish these notifications to Events. The session lifetime stays independent
// of ctx; callers continue to own cancellation of an already delivered turn.
type SessionProgressSender interface {
	SendWithProgress(ctx context.Context, prompt string, images []ImageAttachment, files []FileAttachment, progress func(SessionStartupProgress)) error
}

// EphemeralSessionCloser is implemented by sessions that can tear down an
// isolated, one-shot process tree without waiting for persistent-session stop
// hooks. Background model jobs use it so returning a result also releases any
// wrapper, MCP, or other descendant processes owned by that session.
type EphemeralSessionCloser interface {
	CloseEphemeral() error
}

// SessionNamer is an optional interface for agent sessions whose backend can
// persist a user-facing thread name independently of the first prompt.
type SessionNamer interface {
	SetSessionName(name string) error
}

// Interruptible is an optional interface for agent sessions that can abort the
// in-flight turn without terminating the underlying process (e.g. Claude Code's
// stream-json control_request interrupt, equivalent to pressing Esc).
// Callers must fall back to Close() + resume when a session does not implement
// it, and should treat Interrupt as best-effort: the turn may still complete.
type Interruptible interface {
	Interrupt() error
}

// TurnInterruptCapturer snapshots a protocol-level interrupt for the exact
// active turn. The returned function must remain bound to that turn even when
// the session starts a later turn before the function is invoked. Callers may
// invoke it without holding their own lifecycle mutex.
type TurnInterruptCapturer interface {
	CaptureTurnInterrupt() (func() error, bool)
}

// TurnSteerer is an optional interface for agent sessions that can append new
// user input to the currently active turn without starting a second turn.
// Implementations must fail when there is no active turn; Steer must never
// silently create a new turn.
type TurnSteerer interface {
	Steer(prompt string, images []ImageAttachment, files []FileAttachment) error
}

// TurnSteerCapturer snapshots a protocol-level steer operation for the exact
// active turn. Implementations must use an expected-turn guard; the returned
// function must never steer a replacement turn.
type TurnSteerCapturer interface {
	CaptureTurnSteer() (func(string, []ImageAttachment, []FileAttachment) error, bool)
}

// PermissionResult represents the user's decision on a permission request.
type PermissionResult struct {
	Behavior     string         `json:"behavior"`               // "allow" or "deny"
	UpdatedInput map[string]any `json:"updatedInput,omitempty"` // echoed back for allow
	Message      string         `json:"message,omitempty"`      // reason for deny
}

// HistoryProvider is an optional interface for agents that can retrieve
// conversation history from their backend session files.
type HistoryProvider interface {
	GetSessionHistory(ctx context.Context, sessionID string, limit int) ([]HistoryEntry, error)
}

// ProviderConfig holds API provider settings for an agent.
type ProviderConfig struct {
	Name     string
	APIKey   string
	BaseURL  string
	Model    string
	Models   []ModelOption     // pre-configured list of available models for this provider
	Thinking string            // override thinking type sent to this provider ("disabled", "enabled", or "" for no rewrite)
	Env      map[string]string // arbitrary extra env vars (e.g. CLAUDE_CODE_USE_BEDROCK=1)
	// Codex-specific provider config (maps to Codex model_providers.<name>)
	CodexWireAPI     string            // wire API format (e.g. "responses")
	CodexHTTPHeaders map[string]string // custom HTTP headers
}

// ModelSwitcher is an optional interface for agents that support runtime model switching.
// Model changes take effect on the next session (existing sessions keep their model).
type ModelSwitcher interface {
	SetModel(model string)
	GetModel() string
	// AvailableModels tries to fetch models from the provider API.
	// Falls back to a built-in list on failure.
	AvailableModels(ctx context.Context) []ModelOption
}

// ModelOption describes a selectable model.
type ModelOption struct {
	Name  string // model identifier passed to CLI
	Desc  string // short description (display_name or empty)
	Alias string // optional short alias for the /model command (e.g. "codex" for "gpt-5.3-codex")
}

// UsageReport is a provider-neutral quota snapshot returned by UsageReporter.
type UsageReport struct {
	Provider  string
	AccountID string
	UserID    string
	Email     string
	Plan      string
	Buckets   []UsageBucket
	Credits   *UsageCredits
}

// UsageBucket groups one logical quota, such as standard requests or code review.
type UsageBucket struct {
	Name         string
	Allowed      bool
	LimitReached bool
	Windows      []UsageWindow
}

// UsageWindow describes a single quota window.
type UsageWindow struct {
	Name              string
	UsedPercent       int
	WindowSeconds     int
	ResetAfterSeconds int
	ResetAtUnix       int64
}

// UsageCredits contains optional credit/balance metadata.
type UsageCredits struct {
	HasCredits bool
	Unlimited  bool
	Balance    string
}

// ContextUsageReporter is an optional interface for running agent sessions that
// can report real runtime context usage for the active conversation.
type ContextUsageReporter interface {
	GetContextUsage() *ContextUsage
}

// ContextUsage describes runtime context consumption for the active session.
type ContextUsage struct {
	// UsedTokens is the current token load to compare against ContextWindow when
	// computing remaining context capacity for the next turn.
	UsedTokens int
	// BaselineTokens is the portion of the context window always occupied by
	// fixed runtime/system instructions and therefore excluded from user-visible
	// "left" calculations when the agent provides it.
	BaselineTokens           int
	TotalTokens              int
	InputTokens              int
	CachedInputTokens        int // cache-read tokens (prior context retrieved from cache)
	CacheCreationInputTokens int // cache-write tokens (new content written to cache)
	OutputTokens             int
	ReasoningOutputTokens    int
	ContextWindow            int
}

// SessionRotatable is an optional harness-side capability: agents that opt in
// authorise the driving harness (e.g. bridge.Engine.maybeRotateForContextLoad)
// to Close their current session and start a fresh one when the reported
// context usage approaches the model window. Absent this interface — or when
// RotateOnContextPressure returns false — the harness treats the agent as
// self-managing and never rotates it.
//
// Split of responsibility:
//   - Whether to rotate at all is a joint decision: the agent opts in
//     (RotateOnContextPressure), the harness owns the machinery.
//   - What percentage of the model context window to treat as "close enough,
//     rotate now" is best-known by the agent (RotateThresholdPct): different
//     agents under-report cache/prefix usage by different margins, generate
//     different amounts of output per turn, and stream tokens at different
//     granularities. The agent returns its recommendation; the harness treats
//     it as advisory (uses it when > 0, falls back to its own default when
//     the agent returns 0 or a negative value, and may further clamp via
//     future config).
//
// Design note: this is deliberately separate from ContextCompressor. Whether
// an agent CLI exposes a `/compact` slash command (ContextCompressor) is an
// agent-side capability targeted at chat runtimes that forward slash commands;
// whether the harness is allowed to externally rotate an accumulating session
// is a harness-side concern that should not silently follow the CompressCommand
// declaration. Making it a distinct opt-in prevents a change to CompressCommand
// (say, an agent starts declaring /compact in the future) from surprise-flipping
// external rotate behaviour in downstream harnesses.
type SessionRotatable interface {
	RotateOnContextPressure() bool
	// RotateThresholdPct returns the agent's recommended threshold (as a
	// percentage of ContextWindow) at which the harness should rotate the
	// session. Return 0 (or any non-positive value) to defer to the
	// harness's own default. Values > 100 effectively disable rotation
	// (context usage can never exceed 100 % of the reported window).
	RotateThresholdPct() int
}

// StatelessTurnSession is an optional harness-side capability declared by agent
// SESSIONS whose every turn is an independent model context: nothing the model
// saw in turn N is available to it in turn N+1, because the underlying CLI has
// no continuation on the path the adapter drives (hermes' `-z` one-shot entry
// is the first such case — see agent/hermes/session.go buildArgs).
//
// A driving harness normally bootstraps conversation context only when it
// creates a session, because for a stateful agent the transcript IS the memory.
// For a stateless session that assumption silently loses everything after the
// first turn, and the only remaining recovery paths are non-deterministic: the
// model volunteering a history lookup, or a memory file it happened to write.
// Opting in tells the harness to re-establish the durable context every turn.
//
// It is deliberately an opt-in marker rather than an inference from another
// interface (e.g. SystemPromptSupporter): re-injecting bootstrap context on
// every turn costs prompt budget, so an agent must ask for it rather than get
// it as a side effect of an unrelated capability declaration.
type StatelessTurnSession interface {
	// StatelessTurns reports whether the session keeps no conversation state
	// across Send calls. Returning false means "behaves like a normal
	// stateful session" and the harness must treat it as such.
	StatelessTurns() bool
}

// SessionDeleter is an optional interface for agents that support deleting sessions.
type SessionDeleter interface {
	DeleteSession(ctx context.Context, sessionID string) error
}

// PermissionModeInfo describes a permission mode for display.
type PermissionModeInfo struct {
	Key    string
	Name   string
	NameZh string
	Desc   string
	DescZh string
}
