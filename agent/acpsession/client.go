package acpsession

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	acp "github.com/coder/acp-go-sdk"

	"github.com/alibaba/cc-stand/agent/runtime"
)

const (
	permissionTimeout   = 5 * time.Minute
	terminalOutputLimit = 1024 * 1024
	terminalOutputMax   = 10 * 1024 * 1024
)

type client struct {
	ctx      context.Context
	root     string
	mode     string
	extraEnv []string
	events   *eventSink

	turnMu       sync.Mutex
	turnText     strings.Builder
	turnProduced bool
	tools        map[string]*toolState
	active       bool
	sessionID    string
	persistentID string

	permissionSeq atomic.Uint64
	permissionsMu sync.Mutex
	permissions   map[string]*pendingPermission

	terminalSeq     atomic.Uint64
	terminalsMu     sync.Mutex
	terminals       map[string]*terminal
	terminalsClosed bool
}

type pendingPermission struct {
	options []acp.PermissionOption
	result  chan agentruntime.PermissionResult
}

type toolState struct {
	name   string
	input  any
	result string
	done   bool
}

func newClient(ctx context.Context, root, mode string, extraEnv []string, events *eventSink) *client {
	return &client{
		ctx: ctx, root: root, mode: mode, extraEnv: slices.Clone(extraEnv), events: events,
		permissions: map[string]*pendingPermission{}, terminals: map[string]*terminal{},
	}
}

func (c *client) beginTurn() {
	c.turnMu.Lock()
	c.turnText.Reset()
	c.turnProduced = false
	c.tools = make(map[string]*toolState)
	c.active = true
	c.turnMu.Unlock()
}

func (c *client) endTurn() (string, bool) {
	c.turnMu.Lock()
	defer c.turnMu.Unlock()
	c.active = false
	return c.turnText.String(), c.turnProduced
}

func (c *client) markTurnProduced() {
	c.turnProduced = true
}

func (c *client) emit(event agentruntime.Event) {
	if c.events == nil {
		return
	}
	c.events.emit(c.ctx, event)
}

func (c *client) RequestPermission(ctx context.Context, request acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	if c.mode == "yolo" {
		for _, option := range request.Options {
			if option.Kind == acp.PermissionOptionKindAllowOnce {
				return selectedACPResponse(option.OptionId), nil
			}
		}
		return cancelledACPResponse(), nil
	}

	requestID := fmt.Sprintf("acp-permission-%d", c.permissionSeq.Add(1))
	pending := &pendingPermission{
		options: append([]acp.PermissionOption(nil), request.Options...), result: make(chan agentruntime.PermissionResult, 1),
	}
	c.permissionsMu.Lock()
	c.permissions[requestID] = pending
	c.permissionsMu.Unlock()
	defer func() {
		c.permissionsMu.Lock()
		delete(c.permissions, requestID)
		c.permissionsMu.Unlock()
	}()

	rawInput := anyToStringMap(request.ToolCall.RawInput)
	rawInput["permission_options"] = permissionOptionsForEvent(request.Options)
	toolName := "Agent tool"
	if request.ToolCall.Title != nil && strings.TrimSpace(*request.ToolCall.Title) != "" {
		toolName = strings.TrimSpace(*request.ToolCall.Title)
	}
	c.emit(agentruntime.Event{
		Type: agentruntime.EventPermissionRequest, RequestID: requestID,
		ToolName: toolName, ToolCallID: string(request.ToolCall.ToolCallId),
		ToolInput: compactJSON(request.ToolCall.RawInput), ToolInputRaw: rawInput,
	})

	timer := time.NewTimer(permissionTimeout)
	defer timer.Stop()
	select {
	case result := <-pending.result:
		allow := strings.EqualFold(strings.TrimSpace(result.Behavior), "allow")
		if option, ok := selectACPOption(request.Options, allow, false); ok {
			return selectedACPResponse(option.OptionId), nil
		}
		return cancelledACPResponse(), nil
	case <-ctx.Done():
		return cancelledACPResponse(), nil
	case <-c.ctx.Done():
		return cancelledACPResponse(), nil
	case <-timer.C:
		return cancelledACPResponse(), nil
	}
}

func (c *client) respondPermission(requestID string, result agentruntime.PermissionResult) error {
	c.permissionsMu.Lock()
	pending := c.permissions[strings.TrimSpace(requestID)]
	c.permissionsMu.Unlock()
	if pending == nil {
		return fmt.Errorf("acp: no pending permission request %q", requestID)
	}
	select {
	case pending.result <- result:
		return nil
	default:
		return fmt.Errorf("acp: permission request %q was already answered", requestID)
	}
}

func (c *client) cancelPendingPermissions() {
	c.permissionsMu.Lock()
	pending := make([]*pendingPermission, 0, len(c.permissions))
	for _, request := range c.permissions {
		pending = append(pending, request)
	}
	c.permissionsMu.Unlock()
	for _, request := range pending {
		select {
		case request.result <- agentruntime.PermissionResult{Behavior: "deny", Message: "session closed"}:
		default:
		}
	}
}

func selectACPOption(options []acp.PermissionOption, allow, persistent bool) (acp.PermissionOption, bool) {
	wanted := []acp.PermissionOptionKind{acp.PermissionOptionKindRejectOnce, acp.PermissionOptionKindRejectAlways}
	if allow {
		wanted = []acp.PermissionOptionKind{acp.PermissionOptionKindAllowOnce, acp.PermissionOptionKindAllowAlways}
		if persistent {
			wanted[0], wanted[1] = wanted[1], wanted[0]
		}
	}
	for _, kind := range wanted {
		for _, option := range options {
			if option.Kind == kind {
				return option, true
			}
		}
	}
	return acp.PermissionOption{}, false
}

func selectedACPResponse(optionID acp.PermissionOptionId) acp.RequestPermissionResponse {
	return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{
		Selected: &acp.RequestPermissionOutcomeSelected{OptionId: optionID},
	}}
}

func cancelledACPResponse() acp.RequestPermissionResponse {
	return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{
		Cancelled: &acp.RequestPermissionOutcomeCancelled{},
	}}
}

func permissionOptionsForEvent(options []acp.PermissionOption) []map[string]string {
	out := make([]map[string]string, 0, len(options))
	for _, option := range options {
		out = append(out, map[string]string{
			"id": string(option.OptionId), "kind": string(option.Kind), "name": option.Name,
		})
	}
	return out
}

func (c *client) SessionUpdate(_ context.Context, notification acp.SessionNotification) error {
	c.turnMu.Lock()
	defer c.turnMu.Unlock()
	active := c.active && (c.sessionID == "" || c.sessionID == string(notification.SessionId))
	if !active {
		return nil
	} // discard load replay and updates outside a prompt
	update := notification.Update
	sessionID := c.persistentID
	if sessionID == "" {
		sessionID = string(notification.SessionId)
	}
	switch {
	case update.AgentMessageChunk != nil:
		text := contentBlockText(update.AgentMessageChunk.Content)
		if text != "" {
			c.turnText.WriteString(text)
			c.markTurnProduced()
			c.emit(agentruntime.Event{Type: agentruntime.EventText, Content: text, SessionID: sessionID})
		}
	case update.AgentThoughtChunk != nil:
		if text := contentBlockText(update.AgentThoughtChunk.Content); text != "" {
			c.markTurnProduced()
			c.emit(agentruntime.Event{Type: agentruntime.EventThinking, Content: text, SessionID: sessionID})
		}
	case update.ToolCall != nil:
		tool := update.ToolCall
		c.updateTool(string(tool.ToolCallId), tool.Title, tool.RawInput,
			tool.RawOutput, tool.Content, tool.Status, sessionID)
	case update.ToolCallUpdate != nil:
		tool := update.ToolCallUpdate
		title, status := "", acp.ToolCallStatus("")
		if tool.Title != nil {
			title = *tool.Title
		}
		if tool.Status != nil {
			status = *tool.Status
		}
		c.updateTool(string(tool.ToolCallId), title, tool.RawInput,
			tool.RawOutput, tool.Content, status, sessionID)
	case update.Plan != nil:
		parts := make([]string, 0, len(update.Plan.Entries))
		for _, entry := range update.Plan.Entries {
			parts = append(parts, fmt.Sprintf("[%s] %s", entry.Status, entry.Content))
		}
		if len(parts) > 0 {
			c.markTurnProduced()
			c.emit(agentruntime.Event{Type: agentruntime.EventThinking, Content: strings.Join(parts, "\n"), SessionID: sessionID})
		}
	}
	return nil
}

// ACP updates may contain partial input/output and repeat terminal status. Keep
// one use/result pair per tool ID and retain the name through its final update.
// SessionUpdate holds turnMu for this method.
func (c *client) updateTool(id, title string, input, output any, contents []acp.ToolCallContent, status acp.ToolCallStatus, sessionID string) {
	if id == "" {
		return
	}
	tool := c.tools[id]
	if tool == nil {
		if title == "" {
			title = "Agent tool"
		}
		tool = &toolState{name: title}
		c.tools[id] = tool
		c.markTurnProduced()
		c.emit(agentruntime.Event{Type: agentruntime.EventToolUse, ToolName: title, ToolCallID: id,
			ToolInput: compactJSON(input), ToolInputRaw: anyToStringMap(input), SessionID: sessionID})
	}
	if tool.done {
		return
	}
	if title != "" {
		tool.name = title
	}
	if input != nil {
		tool.input = input
	}
	if result := toolCallResultText(output, contents); result != "" {
		tool.result = result
	}
	if status == acp.ToolCallStatusCompleted || status == acp.ToolCallStatusFailed {
		tool.done = true
		success := status == acp.ToolCallStatusCompleted
		if !success {
			// Error payloads can contain HTTP authorization headers or secrets.
			tool.result = "Agent tool failed; inspect the agent's local diagnostics."
		}
		c.emit(agentruntime.Event{Type: agentruntime.EventToolResult, ToolName: tool.name, ToolCallID: id,
			ToolInput: compactJSON(tool.input), ToolInputRaw: anyToStringMap(tool.input),
			ToolResult: tool.result, ToolStatus: string(status), ToolSuccess: &success, SessionID: sessionID})
	}
}

func contentBlockText(block acp.ContentBlock) string {
	switch {
	case block.Text != nil:
		return block.Text.Text
	case block.Resource != nil && block.Resource.Resource.TextResourceContents != nil:
		return block.Resource.Resource.TextResourceContents.Text
	default:
		return ""
	}
}

func toolCallResultText(raw any, contents []acp.ToolCallContent) string {
	if raw != nil {
		if text := compactJSON(raw); text != "" && text != "null" {
			return text
		}
	}
	parts := make([]string, 0, len(contents))
	for _, content := range contents {
		switch {
		case content.Content != nil:
			if text := contentBlockText(content.Content.Content); text != "" {
				parts = append(parts, text)
			}
		case content.Diff != nil:
			parts = append(parts, fmt.Sprintf("updated %s", content.Diff.Path))
		case content.Terminal != nil:
			parts = append(parts, "terminal "+content.Terminal.TerminalId)
		}
	}
	return strings.Join(parts, "\n")
}

func anyToStringMap(value any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	if direct, ok := value.(map[string]any); ok {
		out := make(map[string]any, len(direct))
		for key, item := range direct {
			out[key] = item
		}
		return out
	}
	data, err := json.Marshal(value)
	if err != nil {
		return map[string]any{"value": fmt.Sprint(value)}
	}
	var out map[string]any
	if json.Unmarshal(data, &out) != nil || out == nil {
		return map[string]any{"value": string(data)}
	}
	return out
}

func compactJSON(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(data)
}

func (c *client) ReadTextFile(_ context.Context, request acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	path, err := resolvePath(c.root, request.Path, false)
	if err != nil {
		return acp.ReadTextFileResponse{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return acp.ReadTextFileResponse{}, err
	}
	content := string(data)
	if request.Line != nil || request.Limit != nil {
		lines := strings.Split(content, "\n")
		start := 0
		if request.Line != nil && *request.Line > 1 {
			start = *request.Line - 1
			if start > len(lines) {
				start = len(lines)
			}
		}
		end := len(lines)
		if request.Limit != nil && *request.Limit >= 0 && start+*request.Limit < end {
			end = start + *request.Limit
		}
		content = strings.Join(lines[start:end], "\n")
	}
	return acp.ReadTextFileResponse{Content: content}, nil
}

func (c *client) WriteTextFile(_ context.Context, request acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	path, err := resolvePath(c.root, request.Path, true)
	if err != nil {
		return acp.WriteTextFileResponse{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return acp.WriteTextFileResponse{}, err
	}
	return acp.WriteTextFileResponse{}, os.WriteFile(path, []byte(request.Content), 0o644)
}

func resolvePath(root, raw string, allowMissing bool) (string, error) {
	if !filepath.IsAbs(raw) {
		return "", fmt.Errorf("acp: path must be absolute: %q", raw)
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	rootAbs = filepath.Clean(rootAbs)
	pathAbs := filepath.Clean(raw)
	if !pathInside(rootAbs, pathAbs) {
		return "", fmt.Errorf("acp: path %q is outside session cwd %q", pathAbs, rootAbs)
	}
	resolvedRoot, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", fmt.Errorf("acp: resolve session cwd: %w", err)
	}
	if !allowMissing {
		resolved, err := filepath.EvalSymlinks(pathAbs)
		if err != nil {
			return "", err
		}
		if !pathInside(resolvedRoot, resolved) {
			return "", fmt.Errorf("acp: resolved path %q escapes session cwd %q", resolved, resolvedRoot)
		}
		return resolved, nil
	}

	ancestor := pathAbs
	missing := []string{}
	for {
		if _, err := os.Lstat(ancestor); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return "", fmt.Errorf("acp: no existing ancestor for %q", pathAbs)
		}
		missing = append(missing, filepath.Base(ancestor))
		ancestor = parent
	}
	resolvedAncestor, err := filepath.EvalSymlinks(ancestor)
	if err != nil {
		return "", err
	}
	if !pathInside(resolvedRoot, resolvedAncestor) {
		return "", fmt.Errorf("acp: resolved parent %q escapes session cwd %q", resolvedAncestor, resolvedRoot)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		resolvedAncestor = filepath.Join(resolvedAncestor, missing[i])
	}
	return resolvedAncestor, nil
}

func pathInside(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

type terminal struct {
	cmd    *exec.Cmd
	output *terminalTailBuffer
	done   chan struct{}

	mu       sync.Mutex
	exitCode *int
	signal   *string
}

func (c *client) CreateTerminal(_ context.Context, request acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	cwd := c.root
	if request.Cwd != nil {
		resolved, err := resolvePath(c.root, *request.Cwd, false)
		if err != nil {
			return acp.CreateTerminalResponse{}, err
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			return acp.CreateTerminalResponse{}, fmt.Errorf("acp: terminal cwd is not a directory: %q", resolved)
		}
		cwd = resolved
	}
	limit := terminalOutputLimit
	if request.OutputByteLimit != nil && *request.OutputByteLimit > 0 {
		limit = *request.OutputByteLimit
		if limit > terminalOutputMax {
			limit = terminalOutputMax
		}
	}
	cmd := exec.Command(request.Command, request.Args...) //nolint:gosec -- ACP terminal is an explicitly authorized agent tool.
	cmd.Dir = cwd
	env := c.extraEnv
	if env == nil {
		env = os.Environ()
	}
	env = append([]string{}, env...)
	for _, variable := range request.Env {
		if strings.TrimSpace(variable.Name) == "" || strings.ContainsAny(variable.Name, "=\x00") || strings.ContainsRune(variable.Value, 0) {
			return acp.CreateTerminalResponse{}, fmt.Errorf("acp: invalid terminal environment variable %q", variable.Name)
		}
		env = append(env, variable.Name+"="+variable.Value)
	}
	cmd.Env = agentruntime.MergeEnv(nil, env)
	prepareCmdForKill(cmd)
	output := &terminalTailBuffer{limit: limit}
	cmd.Stdout = output
	cmd.Stderr = output
	cmd.WaitDelay = 2 * time.Second
	c.terminalsMu.Lock()
	defer c.terminalsMu.Unlock()
	if c.terminalsClosed || c.ctx.Err() != nil {
		return acp.CreateTerminalResponse{}, errors.New("acp: session is closed")
	}
	if err := cmd.Start(); err != nil {
		return acp.CreateTerminalResponse{}, err
	}
	terminal := &terminal{cmd: cmd, output: output, done: make(chan struct{})}
	id := fmt.Sprintf("acp-terminal-%d", c.terminalSeq.Add(1))
	c.terminals[id] = terminal
	go terminal.wait()
	return acp.CreateTerminalResponse{TerminalId: id}, nil
}

func (t *terminal) wait() {
	err := t.cmd.Wait()
	exitCode := 0
	var signal *string
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
			text := err.Error()
			signal = &text
		}
	}
	t.mu.Lock()
	t.exitCode = &exitCode
	t.signal = signal
	t.mu.Unlock()
	close(t.done)
}

func (c *client) terminal(id string) (*terminal, error) {
	c.terminalsMu.Lock()
	defer c.terminalsMu.Unlock()
	terminal := c.terminals[id]
	if terminal == nil {
		return nil, fmt.Errorf("acp: terminal %q not found", id)
	}
	return terminal, nil
}

func (c *client) KillTerminal(_ context.Context, request acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	terminal, err := c.terminal(request.TerminalId)
	if err != nil {
		return acp.KillTerminalResponse{}, err
	}
	select {
	case <-terminal.done:
		return acp.KillTerminalResponse{}, nil
	default:
	}
	return acp.KillTerminalResponse{}, forceKillCmd(terminal.cmd)
}

func (c *client) TerminalOutput(_ context.Context, request acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	terminal, err := c.terminal(request.TerminalId)
	if err != nil {
		return acp.TerminalOutputResponse{}, err
	}
	response := acp.TerminalOutputResponse{Output: terminal.output.String(), Truncated: terminal.output.Truncated()}
	select {
	case <-terminal.done:
		terminal.mu.Lock()
		response.ExitStatus = &acp.TerminalExitStatus{ExitCode: terminal.exitCode, Signal: terminal.signal}
		terminal.mu.Unlock()
	default:
	}
	return response, nil
}

func (c *client) WaitForTerminalExit(ctx context.Context, request acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	terminal, err := c.terminal(request.TerminalId)
	if err != nil {
		return acp.WaitForTerminalExitResponse{}, err
	}
	select {
	case <-terminal.done:
		terminal.mu.Lock()
		defer terminal.mu.Unlock()
		return acp.WaitForTerminalExitResponse{ExitCode: terminal.exitCode, Signal: terminal.signal}, nil
	case <-ctx.Done():
		return acp.WaitForTerminalExitResponse{}, ctx.Err()
	case <-c.ctx.Done():
		return acp.WaitForTerminalExitResponse{}, c.ctx.Err()
	}
}

func (c *client) ReleaseTerminal(_ context.Context, request acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	c.terminalsMu.Lock()
	terminal := c.terminals[request.TerminalId]
	if terminal != nil {
		delete(c.terminals, request.TerminalId)
	}
	c.terminalsMu.Unlock()
	if terminal == nil {
		return acp.ReleaseTerminalResponse{}, fmt.Errorf("acp: terminal %q not found", request.TerminalId)
	}
	select {
	case <-terminal.done:
	default:
		_ = forceKillCmd(terminal.cmd)
	}
	return acp.ReleaseTerminalResponse{}, nil
}

func (c *client) closeTerminals() {
	c.terminalsMu.Lock()
	c.terminalsClosed = true
	ids := make([]string, 0, len(c.terminals))
	for id := range c.terminals {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	terminals := make([]*terminal, 0, len(ids))
	for _, id := range ids {
		terminals = append(terminals, c.terminals[id])
		delete(c.terminals, id)
	}
	c.terminalsMu.Unlock()
	for _, terminal := range terminals {
		select {
		case <-terminal.done:
		default:
			_ = forceKillCmd(terminal.cmd)
		}
	}
}

type terminalTailBuffer struct {
	mu        sync.Mutex
	data      []byte
	limit     int
	truncated bool
}

func (b *terminalTailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	b.data = append(b.data, p...)
	if b.limit > 0 && len(b.data) > b.limit {
		cut := len(b.data) - b.limit
		for cut < len(b.data) && !utf8.RuneStart(b.data[cut]) {
			cut++
		}
		b.data = append([]byte(nil), b.data[cut:]...)
		b.truncated = true
	}
	return n, nil
}

func (b *terminalTailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(append([]byte(nil), b.data...))
}

func (b *terminalTailBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

var _ acp.Client = (*client)(nil)
