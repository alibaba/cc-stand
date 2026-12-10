package claudecode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

// claudeSession manages a long-running Claude Code process using
// --input-format stream-json and --permission-prompt-tool stdio.
//
// In "auto" mode, permission requests are auto-approved internally
// (avoiding --dangerously-skip-permissions which fails under root).
type claudeSession struct {
	cmd             *exec.Cmd
	stdin           io.WriteCloser
	stdinMu         sync.Mutex
	events          chan agentruntime.Event
	sessionID       atomic.Value // stores string
	permissionMode  atomic.Value // stores string
	autoApprove     atomic.Bool
	acceptEditsOnly atomic.Bool
	dontAsk         atomic.Bool
	workDir         string
	ctx             context.Context
	cancel          context.CancelFunc
	done            chan struct{}
	alive           atomic.Bool

	// activeModel stores the model id reported by the CLI's init event (e.g.
	// "claude-opus-4-7[1m]"). It may be empty if the init event hasn't
	// carried a model field yet; callers should fall back to the Agent's
	// configured model.
	activeModel atomic.Value // stores string

	// usageMu guards lastUsage. Populated from the most recent result event.
	usageMu   sync.Mutex
	lastUsage *agentruntime.ContextUsage

	// gracefulStopTimeout is how long Close() waits for a clean exit
	// (stdin close → Stop hooks → process exit) before escalating to
	// SIGTERM and then SIGKILL. Default: 120s to match claude-mem's
	// Stop hook timeout. The wait ends as soon as the process exits,
	// so typical shutdowns take seconds, not the full timeout.
	gracefulStopTimeout time.Duration

	// startupWarning holds a one-time message to surface to the IM user at
	// session start (e.g. when a permission mode was silently downgraded).
	startupWarning string
}

// claudeCloseSIGTERMWait is the Phase 2 graceful window after SIGTERM before
// Close escalates to SIGKILL. var so tests can shrink it.
var claudeCloseSIGTERMWait = 5 * time.Second

// claudeCloseFinalWait caps the last Close() wait after the group SIGKILL.
// It is a var so tests can shrink it; production keeps it well below the
// bridge teardown join bound.
var claudeCloseFinalWait = 10 * time.Second

// safeModeCapabilities is process-local only. Dream creates a fresh Agent per
// subscription today, so the adapter package is the narrow shared runtime
// point where subscriptions using the same CLI invocation can reuse one probe.
var safeModeCapabilities sync.Map

// StartupWarning implements agentruntime.StartupWarner. Returns a non-empty string
// when the session was started under degraded conditions that the user should
// know about (e.g. bypassPermissions downgraded to auto under root).
func (cs *claudeSession) StartupWarning() string { return cs.startupWarning }

func newClaudeSession(ctx context.Context, workDir, cliBin string, cliExtraArgs []string, cliArgsFlag string, model, effort, sessionID, mode, systemPrompt string, forkSession bool, allowedTools, disallowedTools []string, extraEnv []string, disableVerbose bool, spawnOpts agentruntime.SpawnOptions, maxContextTokens int, disableTools bool) (*claudeSession, error) {
	sessionCtx, cancel := context.WithCancel(ctx)

	// Claude Code rejects bypassPermissions when running as root.
	// Downgrade to "auto" which auto-approves internally in cc-stand.
	var rootDowngradeWarning string
	if mode == "bypassPermissions" && os.Geteuid() == 0 {
		slog.Warn("claudeSession: bypassPermissions not allowed under root, downgrading to auto mode")
		mode = "auto"
		rootDowngradeWarning = "⚠️ Running as root: bypassPermissions mode is not supported and has been downgraded to auto. The agent may still pause on high-risk operations."
	}

	// innerArgs are Claude Code CLI flags — when a wrapper is used with
	// cliArgsFlag these get bundled into a single passthrough string.
	// outerArgs are flags the wrapper itself understands (e.g. --model).
	innerArgs := []string{
		"--output-format", "stream-json",
		"--input-format", "stream-json",
		"--permission-prompt-tool", "stdio",
		"--replay-user-messages",
	}
	if !disableVerbose {
		innerArgs = append(innerArgs, "--verbose")
	}

	if mode != "" && mode != "default" {
		innerArgs = append(innerArgs, "--permission-mode", mode)
	}
	switch sessionID {
	case "", agentruntime.ContinueSession:
		// Truly fresh session — no resume, no continue.
	default:
		// Resuming a known session ID — this is cc-stand's managed session
		// from a previous connection, safe to resume directly.
		innerArgs = append(innerArgs, "--resume", sessionID)
		if forkSession {
			innerArgs = append(innerArgs, "--fork-session")
		}
	}
	safeModeSupported := true
	if disableTools {
		safeModeSupported = claudeSafeModeSupported(sessionCtx, cliBin, cliExtraArgs, cliArgsFlag, spawnOpts, extraEnv)
	}
	innerArgs = appendClaudeToolArgs(innerArgs, allowedTools, disallowedTools, disableTools, safeModeSupported)

	// Handle custom system prompt
	if systemPrompt != "" {
		innerArgs = append(innerArgs, "--system-prompt", systemPrompt)
	}

	if effort != "" {
		innerArgs = append(innerArgs, "--effort", effort)
	}
	if maxContextTokens > 0 {
		innerArgs = append(innerArgs, "--max-context-tokens", strconv.Itoa(maxContextTokens))
	}

	// outerArgs are understood by both the wrapper and Claude CLI directly.
	var outerArgs []string
	if model != "" {
		outerArgs = append(outerArgs, "--model", model)
	}

	slog.Debug("claudeSession: starting", "innerArgs", agentruntime.RedactArgs(innerArgs), "outerArgs", agentruntime.RedactArgs(outerArgs), "dir", workDir, "mode", mode, "run_as_user", spawnOpts.RunAsUser)

	// Per-spawn defense in depth: if run_as_user is set, re-run the cheap
	// preflight (sudo still works + target still can't escalate) right
	// before we build the command. This catches sudoers being edited
	// between startup preflight and now.
	if spawnOpts.IsolationMode() {
		verifyCtx, verifyCancel := context.WithTimeout(sessionCtx, 10*time.Second)
		err := agentruntime.VerifyRunAsUserCheap(verifyCtx, agentruntime.ExecSudoRunner{}, spawnOpts.RunAsUser)
		verifyCancel()
		if err != nil {
			cancel()
			return nil, fmt.Errorf("claudeSession: run_as_user spawn refused: %w", err)
		}
	}

	// Build final argument list.
	// When cliArgsFlag is set (e.g. "-a"), inner args are bundled into a
	// single passthrough string via that flag, while outer args (--model etc.)
	// are appended directly so the wrapper can also interpret them.
	// Args containing spaces/newlines are quoted so the wrapper's command-line
	// parser (e.g. splitCommandLine) keeps them as single tokens.
	// Result: my-cli code -t foo -a "--verbose --append-system-prompt 'long text'" --model x
	var allArgs []string
	if cliArgsFlag != "" {
		allArgs = append(allArgs, cliExtraArgs...)
		allArgs = append(allArgs, cliArgsFlag, shellJoinArgs(innerArgs))
		allArgs = append(allArgs, outerArgs...)
	} else {
		allArgs = append(allArgs, cliExtraArgs...)
		allArgs = append(allArgs, innerArgs...)
		allArgs = append(allArgs, outerArgs...)
	}
	cmd := agentruntime.BuildSpawnCommand(sessionCtx, spawnOpts, cliBin, allArgs...)
	cmd.Dir = workDir
	// Put the child into its own process group so Close() can terminate the
	// entire descendant tree (claude CLI → MCP server bridges → ...) with a
	// single signal. Without this, killing only the direct child can leave
	// MCP grandchildren (e.g. the Telegram bridge bun process) spinning at
	// 100% CPU after their parent's stdio pipe closes.
	prepareCmdForKill(cmd)
	// Filter out CLAUDECODE env var to prevent "nested session" detection,
	// since cc-stand is a bridge, not a nested Claude Code session.
	env := filterEnv(os.Environ(), "CLAUDECODE")
	if len(extraEnv) > 0 {
		env = agentruntime.MergeEnv(env, extraEnv)
	}
	// When run_as_user is set, strip the supervisor's environment down to
	// the allowlist before passing it to sudo. sudo --preserve-env also
	// enforces this, but filtering here makes the cc-stand spawn argv
	// the single source of truth.
	env = agentruntime.FilterEnvForSpawn(env, spawnOpts)
	cmd.Env = env

	var providerEnvSnapshot []string
	for _, e := range env {
		for _, prefix := range []string{"ANTHROPIC_", "CLAUDE_", "AWS_", "NO_PROXY", "DISABLE_"} {
			if strings.HasPrefix(e, prefix) {
				providerEnvSnapshot = append(providerEnvSnapshot, e)
				break
			}
		}
	}
	slog.Debug("claudeSession: spawn details",
		"bin", cliBin,
		"allArgs", agentruntime.RedactArgs(allArgs),
		"model", model,
		"providerEnv", agentruntime.RedactEnv(providerEnvSnapshot))

	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("claudeSession: stdin pipe: %w", err)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("claudeSession: stdout pipe: %w", err)
	}

	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("claudeSession: start: %w", err)
	}

	cs := &claudeSession{
		cmd:                 cmd,
		stdin:               stdin,
		events:              make(chan agentruntime.Event, 64),
		workDir:             workDir,
		ctx:                 sessionCtx,
		cancel:              cancel,
		done:                make(chan struct{}),
		gracefulStopTimeout: 120 * time.Second,
		startupWarning:      rootDowngradeWarning,
	}
	cs.setPermissionMode(mode)
	cs.sessionID.Store(sessionID)
	cs.alive.Store(true)

	go cs.readLoop(stdout, &stderrBuf)

	return cs, nil
}

func appendClaudeToolArgs(args, allowedTools, disallowedTools []string, disableTools, safeModeSupported bool) []string {
	if disableTools {
		if safeModeSupported {
			args = append(args, "--safe-mode")
		} else {
			// TODO(cc-stand): This is a compatibility downgrade for old Claude
			// CLIs. Isolation is weaker without --safe-mode even though the
			// remaining empty-tool/MCP fences stay enabled. Remove it after the
			// unified Agent Runtime capability/minimum-version policy lands.
		}
		return append(args,
			"--tools", "",
			"--disallowedTools", "mcp__*",
			"--strict-mcp-config",
			"--disable-slash-commands",
		)
	}
	if len(allowedTools) > 0 {
		args = append(args, "--allowedTools", strings.Join(allowedTools, ","))
	}
	if len(disallowedTools) > 0 {
		args = append(args, "--disallowedTools", strings.Join(disallowedTools, ","))
	}
	return args
}

func claudeSafeModeSupported(ctx context.Context, cliBin string, cliExtraArgs []string, cliArgsFlag string, spawnOpts agentruntime.SpawnOptions, extraEnv []string) bool {
	key := cliBin + "\x00" + strings.Join(cliExtraArgs, "\x00") + "\x00" + cliArgsFlag
	if cached, ok := safeModeCapabilities.Load(key); ok {
		return cached.(bool)
	}

	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	args := append([]string(nil), cliExtraArgs...)
	if cliArgsFlag != "" {
		args = append(args, cliArgsFlag, "--help")
	} else {
		args = append(args, "--help")
	}
	cmd := agentruntime.BuildSpawnCommand(probeCtx, spawnOpts, cliBin, args...)
	env := filterEnv(os.Environ(), "CLAUDECODE")
	if len(extraEnv) > 0 {
		env = agentruntime.MergeEnv(env, extraEnv)
	}
	cmd.Env = agentruntime.FilterEnvForSpawn(env, spawnOpts)
	output, err := cmd.CombinedOutput()
	// Probe failure is fail-closed: retain --safe-mode and let the normal
	// startup path return its structured error instead of silently weakening
	// isolation for an unverified CLI.
	supported := err != nil || bytes.Contains(output, []byte("--safe-mode"))
	safeModeCapabilities.Store(key, supported)
	if !supported {
		slog.Warn("claudecode: Dream CLI lacks --safe-mode; using reduced legacy isolation", "cli", cliBin)
	}
	return supported
}

func (cs *claudeSession) readLoop(stdout io.ReadCloser, stderrBuf *bytes.Buffer) {
	waitErrCh, waitDone := cs.startReadLoopWait(stdout)
	defer cs.finishReadLoop(waitErrCh, stderrBuf)

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 10*1024*1024)
	for scanner.Scan() {
		cs.handleReadLoopLine(scanner.Text())
	}

	cs.handleReadLoopScanErr(scanner.Err(), waitDone)
}

func (cs *claudeSession) startReadLoopWait(stdout io.ReadCloser) (<-chan error, <-chan struct{}) {
	waitErrCh := make(chan error, 1)
	waitDone := make(chan struct{})

	go func() {
		waitErrCh <- cs.cmd.Wait()
		close(waitDone)
	}()

	go func() {
		select {
		case <-cs.ctx.Done():
			_ = stdout.Close()
			return
		case <-waitDone:
		}

		// Grace period: give scanner a brief window to drain any data the
		// agent wrote to the pipe buffer before exiting. If scanner finishes
		// on its own (pipe fully closed, no descendants holding it),
		// cs.done fires first and we skip the force-close entirely
		select {
		case <-cs.done:
			return
		case <-time.After(50 * time.Millisecond):
		}
		_ = stdout.Close()
	}()

	return waitErrCh, waitDone
}

func (cs *claudeSession) finishReadLoop(waitErrCh <-chan error, stderrBuf *bytes.Buffer) {
	err := <-waitErrCh

	cs.alive.Store(false)
	if err != nil {
		stderrMsg := ""
		if stderrBuf != nil {
			stderrMsg = strings.TrimSpace(stderrBuf.String())
		}
		runErr := err
		if stderrMsg != "" {
			runErr = fmt.Errorf("claudecode process failed: %w: %s", err, stderrMsg)
		}
		slog.Error("claudeSession: process failed", "error", runErr)
		evt := agentruntime.Event{Type: agentruntime.EventError, Error: runErr}
		select {
		case cs.events <- evt:
		case <-cs.ctx.Done():
			// INVARIANT: readLoop must close cs.events and cs.done exactly once
			// on every termination path. Callers (engine event loop) rely on
			// these closures to observe session end.
		}
	}
	close(cs.events)
	close(cs.done)
}

func (cs *claudeSession) handleReadLoopScanErr(err error, waitDone <-chan struct{}) {
	if err == nil {
		return
	}

	select {
	case <-cs.ctx.Done():
		return
	case <-waitDone:
		return
	default:
	}

	slog.Error("claudeSession: scanner error", "error", err)
	evt := agentruntime.Event{Type: agentruntime.EventError, Error: fmt.Errorf("read stdout: %w", err)}
	select {
	case cs.events <- evt:
	case <-cs.ctx.Done():
		return
	}
}

func (cs *claudeSession) handleReadLoopLine(line string) {
	if line == "" {
		return
	}

	var raw map[string]any
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		slog.Debug("claudeSession: non-JSON line", "line", line)
		return
	}

	eventType, _ := raw["type"].(string)
	slog.Debug("claudeSession: event", "type", eventType)

	switch eventType {
	case "system":
		cs.handleSystem(raw)
	case "assistant":
		cs.handleAssistant(raw)
	case "user":
		cs.handleUser(raw)
	case "result":
		cs.handleResult(raw)
	case "control_request":
		cs.handleControlRequest(raw)
	case "control_cancel_request":
		requestID, _ := raw["request_id"].(string)
		slog.Debug("claudeSession: permission cancelled", "request_id", requestID)
	}
}

func (cs *claudeSession) handleSystem(raw map[string]any) {
	if model, ok := raw["model"].(string); ok && model != "" {
		cs.activeModel.Store(model)
	}
	if sid, ok := raw["session_id"].(string); ok && sid != "" {
		cs.sessionID.Store(sid)
		evt := agentruntime.Event{Type: agentruntime.EventText, SessionID: sid}
		select {
		case cs.events <- evt:
		case <-cs.ctx.Done():
			return
		}
	}
}

// parseClaudeUsage extracts the four token counts Claude reports per API call.
// Missing fields default to zero.
func parseClaudeUsage(usage map[string]any) (input, output, cacheCreation, cacheRead int) {
	if v, ok := usage["input_tokens"].(float64); ok {
		input = int(v)
	}
	if v, ok := usage["output_tokens"].(float64); ok {
		output = int(v)
	}
	if v, ok := usage["cache_creation_input_tokens"].(float64); ok {
		cacheCreation = int(v)
	}
	if v, ok := usage["cache_read_input_tokens"].(float64); ok {
		cacheRead = int(v)
	}
	return
}

func (cs *claudeSession) handleAssistant(raw map[string]any) {
	msg, ok := raw["message"].(map[string]any)
	if !ok {
		return
	}

	// Capture per-sub-call input/cache values to drive the reply footer's
	// "ctx N%". Each tool-using turn produces several API sub-calls (one
	// per model turn between tool calls); the result event aggregates
	// usage across all of them, which sums cache_read_input_tokens — a
	// value that legitimately exceeds the context window once tool calls
	// recycle the same cached prefix many times. Using the LAST assistant
	// event's usage instead gives us the prompt size of the final
	// inference call, which is what "context used right now" actually
	// means.
	//
	// Note: `output_tokens` on stream-json assistant events is a placeholder
	// (typically 1), not the real per-call output. The accurate
	// turn-total output count only appears on the result event, so we
	// preserve any prior OutputTokens here and let handleResult populate
	// the final value.
	if usageRaw, ok := msg["usage"].(map[string]any); ok {
		input, _, cc, cr := parseClaudeUsage(usageRaw)
		used := input + cc + cr
		if used > 0 {
			model := cs.GetModel()
			window := claudeContextWindow(model)
			cs.usageMu.Lock()
			prevOutput := 0
			if cs.lastUsage != nil {
				prevOutput = cs.lastUsage.OutputTokens
			}
			cs.lastUsage = &agentruntime.ContextUsage{
				UsedTokens:               used,
				TotalTokens:              used + prevOutput,
				InputTokens:              input,
				CachedInputTokens:        cr,
				CacheCreationInputTokens: cc,
				OutputTokens:             prevOutput,
				ContextWindow:            window,
			}
			cs.usageMu.Unlock()
		}
	}

	contentArr, ok := msg["content"].([]any)
	if !ok {
		return
	}
	for _, contentItem := range contentArr {
		item, ok := contentItem.(map[string]any)
		if !ok {
			continue
		}
		contentType, _ := item["type"].(string)
		switch contentType {
		case "tool_use":
			toolName, _ := item["name"].(string)
			if toolName == "AskUserQuestion" {
				continue
			}
			inputSummary := summarizeInput(toolName, item["input"])
			evt := agentruntime.Event{Type: agentruntime.EventToolUse, ToolName: toolName, ToolInput: inputSummary}
			select {
			case cs.events <- evt:
			case <-cs.ctx.Done():
				return
			}
		case "thinking":
			if thinking, ok := item["thinking"].(string); ok && thinking != "" {
				evt := agentruntime.Event{Type: agentruntime.EventThinking, Content: thinking}
				select {
				case cs.events <- evt:
				case <-cs.ctx.Done():
					return
				}
			}
		case "text":
			if text, ok := item["text"].(string); ok && text != "" {
				evt := agentruntime.Event{Type: agentruntime.EventText, Content: text}
				select {
				case cs.events <- evt:
				case <-cs.ctx.Done():
					return
				}
			}
		}
	}
}

func (cs *claudeSession) handleUser(raw map[string]any) {
	msg, ok := raw["message"].(map[string]any)
	if !ok {
		return
	}
	contentArr, ok := msg["content"].([]any)
	if !ok {
		return
	}
	for _, contentItem := range contentArr {
		item, ok := contentItem.(map[string]any)
		if !ok {
			continue
		}
		contentType, _ := item["type"].(string)
		if contentType == "tool_result" {
			isError, _ := item["is_error"].(bool)
			if isError {
				slog.Debug("claudeSession: tool error")
				success := false
				evt := agentruntime.Event{
					Type:        agentruntime.EventToolResult,
					ToolStatus:  "failed",
					ToolSuccess: &success,
					Error:       errors.New("Claude Code tool failed"),
				}
				select {
				case cs.events <- evt:
				case <-cs.ctx.Done():
					return
				}
			}
		}
	}
}

// isCompactionResult reports whether a `type:"result"` event is actually
// a mid-turn compaction notification. Claude Code uses the value
// `compact` in newer CLI versions and `compaction` in older ones; we
// accept both to be safe across CLI rollouts.
// Ported from cc-connect upstream (issue #481).
func isCompactionResult(raw map[string]any) bool {
	return resultSubtype(raw) == "compact" || resultSubtype(raw) == "compaction"
}

// resultSubtype extracts the optional `subtype` field from a result
// event payload. Empty string when missing.
func resultSubtype(raw map[string]any) string {
	if s, ok := raw["subtype"].(string); ok {
		return s
	}
	return ""
}

func (cs *claudeSession) handleResult(raw map[string]any) {
	var content string
	if result, ok := raw["result"].(string); ok {
		content = result
	}
	if sid, ok := raw["session_id"].(string); ok && sid != "" {
		cs.sessionID.Store(sid)
	}
	if isError, _ := raw["is_error"].(bool); isError {
		errText := strings.TrimSpace(content)
		if errText == "" {
			errText = strings.TrimSpace(resultSubtype(raw))
		}
		if errText == "" {
			errText = "Claude Code turn failed"
		}
		evt := agentruntime.Event{Type: agentruntime.EventError, Error: fmt.Errorf("%s", errText)}
		select {
		case cs.events <- evt:
		case <-cs.ctx.Done():
		}
		return
	}

	// Compaction events arrive as `type:"result"` with `subtype:"compact"`
	// or `subtype:"compaction"`. They are NOT turn completion — the CLI
	// is mid-task and will keep streaming subsequent tool calls and
	// assistant messages after the compaction step. Treating these as
	// Done=true would make the engine's turn loop return early and drop
	// the rest of the turn.
	//
	// Ported from cc-connect upstream (issue #481). Consumers must check
	// evt.Done before treating an EventResult as turn-complete;
	// bridge.runAgentTurn is already patched to honour Done.
	isCompaction := isCompactionResult(raw)
	if isCompaction {
		slog.Info("claudeSession: mid-turn compaction event; continuing turn", "subtype", resultSubtype(raw))
	}

	// Aggregated usage across all sub-calls in this turn — used for billing-
	// style reporting in the EventResult event (slog turn-complete log etc.).
	// We do NOT pull input/cache values into cs.lastUsage from here:
	// cache_read_input_tokens is summed across every sub-call that hit the
	// cached prefix, so on long agentic turns it vastly exceeds the model
	// context window. The per-sub-call usage captured in handleAssistant
	// gives a faithful "context used right now" snapshot.
	//
	// We DO use the result's output_tokens to update lastUsage.OutputTokens
	// because output is additive (each sub-call's tokens are real new
	// tokens, never recycled) and the per-assistant-event output_tokens in
	// stream-json is a placeholder (typically 1). The result is the only
	// authoritative source of total tokens generated for this turn.
	var inputTokens, outputTokens, cacheCreationTokens, cacheReadTokens int
	if usage, ok := raw["usage"].(map[string]any); ok {
		inputTokens, outputTokens, cacheCreationTokens, cacheReadTokens = parseClaudeUsage(usage)
	}
	if outputTokens > 0 {
		cs.usageMu.Lock()
		if cs.lastUsage != nil {
			cs.lastUsage.OutputTokens = outputTokens
			cs.lastUsage.TotalTokens = cs.lastUsage.UsedTokens + outputTokens
		}
		cs.usageMu.Unlock()
	}

	evt := agentruntime.Event{
		Type:                     agentruntime.EventResult,
		Content:                  content,
		SessionID:                cs.CurrentSessionID(),
		Done:                     !isCompaction,
		InputTokens:              inputTokens,
		OutputTokens:             outputTokens,
		CacheCreationInputTokens: cacheCreationTokens,
		CacheReadInputTokens:     cacheReadTokens,
	}
	select {
	case cs.events <- evt:
	case <-cs.ctx.Done():
		return
	}
}

func (cs *claudeSession) handleControlRequest(raw map[string]any) {
	requestID, _ := raw["request_id"].(string)
	request, _ := raw["request"].(map[string]any)
	if request == nil {
		return
	}
	subtype, _ := request["subtype"].(string)
	if subtype != "can_use_tool" {
		slog.Debug("claudeSession: unknown control request subtype", "subtype", subtype)
		return
	}

	toolName, _ := request["tool_name"].(string)
	input, _ := request["input"].(map[string]any)

	if cs.autoApprove.Load() {
		slog.Debug("claudeSession: auto-approving", "request_id", requestID, "tool", toolName)
		_ = cs.RespondPermission(requestID, agentruntime.PermissionResult{
			Behavior:     "allow",
			UpdatedInput: input,
		})
		return
	}
	if cs.dontAsk.Load() {
		slog.Debug("claudeSession: auto-denying", "request_id", requestID, "tool", toolName)
		_ = cs.RespondPermission(requestID, agentruntime.PermissionResult{
			Behavior: "deny",
			Message:  "Permission mode is set to dontAsk.",
		})
		return
	}
	if cs.acceptEditsOnly.Load() && isClaudeEditTool(toolName) {
		slog.Debug("claudeSession: auto-approving edit tool", "request_id", requestID, "tool", toolName)
		_ = cs.RespondPermission(requestID, agentruntime.PermissionResult{
			Behavior:     "allow",
			UpdatedInput: input,
		})
		return
	}

	slog.Info("claudeSession: permission request", "request_id", requestID, "tool", toolName)
	evt := agentruntime.Event{
		Type:         agentruntime.EventPermissionRequest,
		RequestID:    requestID,
		ToolName:     toolName,
		ToolInput:    summarizeInput(toolName, input),
		ToolInputRaw: input,
	}

	if toolName == "AskUserQuestion" {
		evt.Questions = parseUserQuestions(input)
	}

	select {
	case cs.events <- evt:
	case <-cs.ctx.Done():
		return
	}
}

// Send writes a user message (with optional images and files) to the Claude process stdin.
// Images are sent as base64 in the multimodal content array.
// Files are saved to local temp files and referenced in the text prompt
// so Claude Code can read them with its built-in tools.
func (cs *claudeSession) Send(prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment) error {
	if !cs.alive.Load() {
		return fmt.Errorf("session process is not running")
	}

	if len(images) == 0 && len(files) == 0 {
		return cs.writeJSON(map[string]any{
			"type":    "user",
			"message": map[string]any{"role": "user", "content": prompt},
		})
	}

	var parts []map[string]any
	var savedPaths []string

	// Save and encode images
	for i, img := range images {
		ext := extFromMime(img.MimeType)
		fname := fmt.Sprintf("img_%d_%d%s", time.Now().UnixMilli(), i, ext)
		fpath, err := agentruntime.WriteWorkspaceImage(cs.workDir, fname, img.Data)
		if err != nil {
			slog.Error("claudeSession: save image failed", "error", err)
			continue
		}
		savedPaths = append(savedPaths, fpath)
		slog.Debug("claudeSession: image saved", "path", fpath, "size", len(img.Data))

		mimeType := img.MimeType
		if mimeType == "" {
			mimeType = "image/png"
		}
		parts = append(parts, map[string]any{
			"type": "image",
			"source": map[string]any{
				"type":       "base64",
				"media_type": mimeType,
				"data":       base64.StdEncoding.EncodeToString(img.Data),
			},
		})
	}

	// Save files to disk so Claude Code can read them
	filePaths := agentruntime.SaveFilesToDisk(cs.workDir, files)

	// Build text part: user prompt + file path references
	textPart := prompt
	if textPart == "" && len(filePaths) > 0 {
		textPart = "Please analyze the attached file(s)."
	} else if textPart == "" {
		textPart = "Please analyze the attached image(s)."
	}
	if len(savedPaths) > 0 {
		textPart += "\n\n(Images also saved locally: " + strings.Join(savedPaths, ", ") + ")"
	}
	if len(filePaths) > 0 {
		textPart += "\n\n(Files saved locally, please read them: " + strings.Join(filePaths, ", ") + ")"
	}
	parts = append(parts, map[string]any{"type": "text", "text": textPart})

	return cs.writeJSON(map[string]any{
		"type":    "user",
		"message": map[string]any{"role": "user", "content": parts},
	})
}

func extFromMime(mime string) string {
	switch mime {
	case "image/jpeg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	default:
		return ".png"
	}
}

// RespondPermission writes a control_response to the Claude process stdin.
func (cs *claudeSession) RespondPermission(requestID string, result agentruntime.PermissionResult) error {
	if !cs.alive.Load() {
		return fmt.Errorf("session process is not running")
	}

	var permResponse map[string]any
	if result.Behavior == "allow" {
		updatedInput := result.UpdatedInput
		if updatedInput == nil {
			updatedInput = make(map[string]any)
		}
		permResponse = map[string]any{
			"behavior":     "allow",
			"updatedInput": updatedInput,
		}
	} else {
		msg := result.Message
		if msg == "" {
			msg = "The user denied this tool use. Stop and wait for the user's instructions."
		}
		permResponse = map[string]any{
			"behavior": "deny",
			"message":  msg,
		}
	}

	controlResponse := map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": requestID,
			"response":   permResponse,
		},
	}

	slog.Debug("claudeSession: permission response", "request_id", requestID, "behavior", result.Behavior)
	return cs.writeJSON(controlResponse)
}

// Interrupt asks the Claude CLI to abort the current turn via the stream-json
// control protocol (the same mechanism as pressing Esc in the interactive UI).
// Best-effort: the CLI acknowledges with a control_response and ends the turn
// with a result message; callers that need a hard guarantee should Close() and
// resume the session instead.
func (cs *claudeSession) Interrupt() error {
	if !cs.alive.Load() {
		return fmt.Errorf("session process is not running")
	}
	return cs.writeJSON(map[string]any{
		"type":       "control_request",
		"request_id": fmt.Sprintf("interrupt-%d", time.Now().UnixNano()),
		"request":    map[string]any{"subtype": "interrupt"},
	})
}

var _ agentruntime.Interruptible = (*claudeSession)(nil)

func (cs *claudeSession) writeJSON(v any) error {
	cs.stdinMu.Lock()
	defer cs.stdinMu.Unlock()

	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	if _, err := cs.stdin.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("write stdin: %w", err)
	}
	return nil
}

func isClaudeEditTool(toolName string) bool {
	switch toolName {
	case "Edit", "Write", "NotebookEdit", "MultiEdit":
		return true
	default:
		return false
	}
}

func (cs *claudeSession) setPermissionMode(mode string) {
	cs.permissionMode.Store(mode)
	cs.autoApprove.Store(mode == "bypassPermissions")
	cs.acceptEditsOnly.Store(mode == "acceptEdits")
	cs.dontAsk.Store(mode == "dontAsk")
}

func (cs *claudeSession) SetLiveMode(mode string) bool {
	current, _ := cs.permissionMode.Load().(string)
	if mode == "auto" || mode == "plan" || current == "auto" || current == "plan" {
		return false
	}
	cs.setPermissionMode(mode)
	return true
}

func (cs *claudeSession) Events() <-chan agentruntime.Event {
	return cs.events
}

func (cs *claudeSession) CurrentSessionID() string {
	v, _ := cs.sessionID.Load().(string)
	return v
}

// GetModel returns the model id reported by the CLI's init event (e.g.
// "claude-opus-4-7[1m]"). Returns "" until the init event has been seen.
func (cs *claudeSession) GetModel() string {
	if v, ok := cs.activeModel.Load().(string); ok {
		return v
	}
	return ""
}

// GetWorkDir returns the working directory this session was started in.
func (cs *claudeSession) GetWorkDir() string {
	return cs.workDir
}

// GetContextUsage returns a snapshot of the most recent per-turn context
// usage, or nil if no result event has been observed yet.
func (cs *claudeSession) GetContextUsage() *agentruntime.ContextUsage {
	cs.usageMu.Lock()
	defer cs.usageMu.Unlock()
	if cs.lastUsage == nil {
		return nil
	}
	clone := *cs.lastUsage
	return &clone
}

func (cs *claudeSession) Alive() bool {
	return cs.alive.Load()
}

func (cs *claudeSession) PID() int {
	if cs.cmd == nil || cs.cmd.Process == nil {
		return 0
	}
	return cs.cmd.Process.Pid
}

func (cs *claudeSession) Close() error {
	// Phase 1: Close stdin to signal EOF. Claude Code exits cleanly on
	// stdin close, running Stop hooks (e.g. claude-mem session summary).
	cs.stdinMu.Lock()
	if err := cs.stdin.Close(); err != nil {
		slog.Warn("claudeSession: close stdin", "error", err)
	}
	cs.stdinMu.Unlock()

	graceful := cs.gracefulStopTimeout
	if graceful <= 0 {
		graceful = 8 * time.Second // legacy fallback
	}

	select {
	case <-cs.done:
		slog.Info("claudeSession: exited cleanly after stdin close")
		// done tracks the direct process, not its descendants. A wrapper may
		// exit while MCP children remain alive in the owned process group.
		return forceKillAndConfirmCmd(cs.cmd)
	case <-time.After(graceful):
		slog.Warn("claudeSession: graceful stop timed out, sending SIGTERM",
			"timeout", graceful)
	}

	// Phase 2: SIGTERM the whole process group — gives the process and its
	// descendants (e.g. MCP server bridges) a second chance to run cleanup
	// handlers that respond to signals but not stdin EOF.
	if err := signalProcessGroup(cs.cmd, syscall.SIGTERM); err != nil {
		slog.Warn("claudeSession: signal SIGTERM", "error", err)
	}

	select {
	case <-cs.done:
		slog.Info("claudeSession: exited after SIGTERM")
		return forceKillAndConfirmCmd(cs.cmd)
	case <-time.After(claudeCloseSIGTERMWait):
		slog.Warn("claudeSession: SIGTERM timed out, sending SIGKILL")
	}

	// Phase 3: SIGKILL the whole process group — last resort. Using a
	// group-wide kill ensures grandchildren (Claude Code's MCP servers
	// such as the Telegram bridge) are reaped along with the direct child;
	// otherwise they can survive as orphans and spin at 100% CPU.
	cs.cancel()
	if err := forceKillCmd(cs.cmd); err != nil {
		slog.Warn("claudeSession: force kill", "error", err)
	}
	select {
	case <-cs.done:
		return nil
	case <-time.After(claudeCloseFinalWait):
		// A descendant outside the process group (setsid child, MCP bridge)
		// can keep the stdout write end open so cmd.Wait never returns even
		// after the group kill. Abandon the wait instead of hanging Close:
		// bridge callers hold the runtime mutex, and a permanent hold would
		// wedge every future turn on the subscription (issue #692878).
		// 超时放弃后旧进程树可能成孤儿，靠 ERROR 日志可观测（#692878）。
		slog.Error("claudeSession: SIGKILL wait timed out; abandoning session reap",
			"timeout", claudeCloseFinalWait, "pid", cs.PID())
		return nil
	}
}

// CloseEphemeral tears down a one-shot session and its entire process group.
// Unlike Close, it does not wait for persistent-session Stop hooks: Dream owns
// no reusable Claude session, and returning while a wrapper descendant remains
// alive would leak one process tree per subscription.
func (cs *claudeSession) CloseEphemeral() error {
	cs.stdinMu.Lock()
	if err := cs.stdin.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		slog.Debug("claudeSession: close ephemeral stdin", "error", err)
	}
	cs.stdinMu.Unlock()

	cs.cancel()
	if err := signalProcessGroup(cs.cmd, syscall.SIGTERM); err != nil {
		slog.Warn("claudeSession: terminate ephemeral process group", "error", err)
	}

	select {
	case <-cs.done:
		// The direct wrapper may exit before its descendants. A final group
		// kill is harmless when the group is gone and reaps any survivors.
		return forceKillAndConfirmCmd(cs.cmd)
	case <-time.After(2 * time.Second):
	}

	if err := forceKillAndConfirmCmd(cs.cmd); err != nil {
		return fmt.Errorf("force kill ephemeral process group: %w", err)
	}
	select {
	case <-cs.done:
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("ephemeral Claude process did not exit after SIGKILL")
	}
}

var _ agentruntime.EphemeralSessionCloser = (*claudeSession)(nil)

// shellJoinArgs joins args into a single string, quoting any arg that
// contains whitespace so that a shell-style splitter (like my_cli's
// splitCommandLine) preserves each arg as one token.
//
// Uses single quotes because some splitters (e.g. my_cli) don't support
// backslash escapes inside double quotes. For values containing single
// quotes, we close the single-quoted segment, add an escaped single
// quote, and reopen: 'it'\”s' → it's
func shellJoinArgs(args []string) string {
	var b strings.Builder
	for i, a := range args {
		if i > 0 {
			b.WriteByte(' ')
		}
		if a == "" {
			b.WriteString("''")
			continue
		}
		if !strings.ContainsAny(a, " \t\n\r'\"\\") {
			b.WriteString(a)
			continue
		}
		b.WriteByte('\'')
		for _, c := range a {
			if c == '\'' {
				b.WriteString("'\\''")
			} else {
				b.WriteRune(c)
			}
		}
		b.WriteByte('\'')
	}
	return b.String()
}

// claudeContextWindow returns the context window size (tokens) that best
// matches the given Claude model id. Used as a fallback when the stream-json
// result event does not carry a modelUsage map. The "[1m]" suffix
// (case-insensitive) signals the 1M-context variants; everything else
// defaults to the standard 200k window.
func claudeContextWindow(model string) int {
	lower := strings.ToLower(strings.TrimSpace(model))
	if lower == "" {
		return 200_000
	}
	if strings.Contains(lower, "[1m]") {
		return 1_000_000
	}
	return 200_000
}

// filterEnv returns a copy of env with entries matching the given key removed.
func filterEnv(env []string, key string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env))
	for _, e := range env {
		if !strings.HasPrefix(e, prefix) {
			out = append(out, e)
		}
	}
	return out
}
