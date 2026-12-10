package codex

import (
	"bufio"
	"bytes"
	"context"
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
	"time"
	"unicode/utf8"

	"github.com/alibaba/cc-stand/agent/runtime"
)

// codexSession manages a multi-turn Codex conversation.
// First Send() uses `codex exec`, subsequent ones use `codex exec resume <threadID>`.
type codexSession struct {
	workDir               string
	model                 string
	effort                string
	mode                  string
	baseURL               string // provider base URL; passed as -c openai_base_url=<url>
	modelProvider         string // Codex model_provider name; passed as -c model_provider=<name>
	developerInstructions string
	cliBin                string   // CLI binary, default "codex"
	cliExtraArgs          []string // extra args from cli_path, prepended before exec args
	exposeInCodexApp      bool
	extraEnv              []string
	events                chan agentruntime.Event
	threadID              atomic.Value // stores string — Codex thread_id
	ctx                   context.Context
	cancel                context.CancelFunc
	wg                    sync.WaitGroup
	alive                 atomic.Bool
	closeOnce             sync.Once
	cmdMu                 sync.Mutex
	cmds                  map[*exec.Cmd]chan struct{}
	turnGate              chan struct{}
	turnCompleted         atomic.Bool
	outputOnly            bool
	outputSchemaPath      string
	cleanupDir            string
	cleanupOnce           sync.Once

	pendingMsgs []string // buffered agent_message texts awaiting classification

	// Auto-resume 状态：upstream SSE 偶发中断时，先自动 resume 一次，避免整轮失败。
	// lastPrompt/lastImages/lastFiles 记录最近一次用户 Send，重试用同一 payload。
	// resumeRemaining 每次用户 Send 重置为 1；auto-resume 消费到 0 后不再重试。
	// autoResumeInFlight 提示 readLoop defer 抑制 cmd.Wait 的 EventError，
	// 由后续 subprocess 的事件来决定成败。
	lastMu             sync.Mutex
	lastPrompt         string
	lastImages         []agentruntime.ImageAttachment
	lastFiles          []agentruntime.FileAttachment
	resumeRemaining    atomic.Int32
	autoResumeInFlight atomic.Bool

	runtimeCfgMu       sync.Mutex
	runtimeCfgModel    string
	runtimeCfgEffort   string
	runtimeCfgFetched  time.Time
	runtimeCfgFetchErr error

	contextMu    sync.RWMutex
	contextUsage *agentruntime.ContextUsage
	sessionFile  string

	sessionNameMu sync.Mutex
	sessionName   string
	namingKey     string
	namedKey      string
	namingDone    chan struct{}
	renameThread  func(threadID, name string) error
}

var codexSessionCloseTimeout = 8 * time.Second
var codexSessionForceKillWait = 2 * time.Second
var codexTurnExitTimeout = 8 * time.Second
var codexRuntimeConfigCacheTTL = 5 * time.Second
var codexRuntimeConfigTimeout = 1500 * time.Millisecond
var codexContextUsageRetryDelay = 50 * time.Millisecond
var codexContextUsageRetryCount = 4

func newCodexSession(ctx context.Context, cliBin string, cliExtraArgs []string, workDir, model, effort, mode, resumeID, baseURL string, extraEnv []string, modelProvider string) (*codexSession, error) {
	sessionCtx, cancel := context.WithCancel(ctx)

	cs := &codexSession{
		workDir:          workDir,
		model:            normalizeCodexModel(model),
		effort:           effort,
		mode:             mode,
		baseURL:          baseURL,
		modelProvider:    modelProvider,
		cliBin:           cliBin,
		cliExtraArgs:     cliExtraArgs,
		exposeInCodexApp: true,
		extraEnv:         extraEnv,
		events:           make(chan agentruntime.Event, 64),
		ctx:              sessionCtx,
		cancel:           cancel,
		cmds:             make(map[*exec.Cmd]chan struct{}),
		turnGate:         make(chan struct{}, 1),
	}
	cs.renameThread = func(threadID, name string) error {
		renameCtx, renameCancel := context.WithTimeout(context.Background(), appServerThreadNameTimeout)
		defer renameCancel()
		return setCodexThreadNameViaAppServer(renameCtx, cs.cliBin, cs.cliExtraArgs, cs.workDir, cs.extraEnv, getenvFromList(cs.extraEnv, "CODEX_HOME"), threadID, name)
	}
	cs.turnGate <- struct{}{}
	cs.alive.Store(true)

	if resumeID != "" && resumeID != agentruntime.ContinueSession {
		cs.threadID.Store(resumeID)
	}

	return cs, nil
}

func (cs *codexSession) SetSessionName(name string) error {
	if !cs.exposeInCodexApp {
		return nil
	}
	name = normalizeCodexSessionName(name)
	cs.sessionNameMu.Lock()
	cs.sessionName = name
	cs.sessionNameMu.Unlock()
	cs.scheduleSessionName()
	return nil
}

func (cs *codexSession) scheduleSessionName() {
	threadID := strings.TrimSpace(cs.CurrentSessionID())
	cs.sessionNameMu.Lock()
	name := cs.sessionName
	key := threadID + "\x00" + name
	if threadID == "" || name == "" || cs.renameThread == nil || cs.namingKey == key || cs.namedKey == key {
		cs.sessionNameMu.Unlock()
		return
	}
	rename := cs.renameThread
	cs.namingKey = key
	done := make(chan struct{})
	cs.namingDone = done
	cs.sessionNameMu.Unlock()

	go func() {
		defer close(done)
		err := rename(threadID, name)
		cs.sessionNameMu.Lock()
		if cs.namingKey == key {
			cs.namingKey = ""
		}
		if cs.namingDone == done {
			cs.namingDone = nil
		}
		if err == nil {
			cs.namedKey = key
		}
		cs.sessionNameMu.Unlock()
		if err != nil {
			slog.Warn("codex exec: set thread name failed", "thread_id", threadID, "error", err)
		}
	}()
}

func (cs *codexSession) waitForSessionName() {
	cs.sessionNameMu.Lock()
	done := cs.namingDone
	cs.sessionNameMu.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(appServerThreadNameTimeout):
		slog.Warn("codex exec: timed out waiting for thread name")
	}
}

// Send launches a codex subprocess.
// If a threadID exists (from a prior turn or resume), uses `codex exec resume <id> <prompt>`.
// Otherwise uses `codex exec <prompt>` to start a new conversation.
func (cs *codexSession) Send(prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment) error {
	return cs.sendInternal(prompt, images, files, false)
}

// sendInternal 承载 Send 主体；isRetry=true 表示 auto-resume 触发的重跑，
// 此时不再存 lastPrompt/lastImages/lastFiles 也不重置 resumeRemaining。
func (cs *codexSession) sendInternal(prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment, isRetry bool) error {
	if err := cs.acquireTurn(isRetry); err != nil {
		return err
	}
	turnOwned := true
	defer func() {
		if turnOwned {
			cs.releaseTurn()
		}
	}()
	cs.turnCompleted.Store(false)
	// Auto-resume waits for the failed subprocess to exit before acquiring the
	// gate. Clearing this flag here therefore cannot expose the old stderr.
	cs.autoResumeInFlight.Store(false)

	// 快照必须发生在任何 payload 变换（AppendFileRefs / stageImages）之前，
	// 否则 retry 拿到的 lastPrompt 已经内嵌了文件引用，再走一遍 len(files)>0
	// 分支会把同一批 file refs 二次追加，导致 prompt 尾部污染。
	if !isRetry {
		cs.lastMu.Lock()
		cs.lastPrompt = prompt
		cs.lastImages = images
		cs.lastFiles = files
		cs.lastMu.Unlock()
		cs.resumeRemaining.Store(1)
	}
	if len(files) > 0 {
		filePaths := agentruntime.SaveFilesToDisk(cs.workDir, files)
		prompt = agentruntime.AppendFileRefs(prompt, filePaths)
	}
	if !cs.alive.Load() {
		return fmt.Errorf("session is closed")
	}

	prompt, imagePaths, err := cs.stageImages(prompt, images)
	if err != nil {
		return err
	}

	isResume := cs.CurrentSessionID() != ""
	args := cs.buildExecArgs(prompt, imagePaths)
	if len(cs.cliExtraArgs) > 0 {
		args = append(append([]string{}, cs.cliExtraArgs...), args...)
	}

	bin := cs.cliBin
	if bin == "" {
		bin = "codex"
	}

	slog.Debug("codexSession: launching", "resume", isResume, "args", agentruntime.RedactArgs(args))

	cmd := exec.CommandContext(cs.ctx, bin, args...)
	cmd.Dir = cs.workDir
	prepareCmdForKill(cmd)
	if len(cs.extraEnv) > 0 {
		cmd.Env = agentruntime.MergeEnv(os.Environ(), cs.extraEnv)
	}
	cmd.Stdin = strings.NewReader(prompt)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("codexSession: stdout pipe: %w", err)
	}

	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("codexSession: start: %w", err)
	}
	done := cs.addCmd(cmd)

	cs.wg.Add(1)
	go cs.readLoop(cmd, stdout, &stderrBuf, done)
	turnOwned = false

	return nil
}

func (cs *codexSession) acquireTurn(isRetry bool) error {
	select {
	case <-cs.turnGate:
		return nil
	default:
	}
	// A completed turn may still have a subprocess in its short exit tail. Wait
	// for that process before resume. Auto-resume likewise waits for the failed
	// process instead of launching a concurrent `codex exec resume`.
	if isRetry || cs.turnCompleted.Load() {
		timer := time.NewTimer(codexTurnExitTimeout)
		defer timer.Stop()
		select {
		case <-cs.turnGate:
			return nil
		case <-cs.ctx.Done():
			return cs.ctx.Err()
		case <-timer.C:
			return fmt.Errorf("previous codex exec turn did not exit within %s", codexTurnExitTimeout)
		}
	}
	return fmt.Errorf("codex exec turn is already active")
}

func (cs *codexSession) releaseTurn() {
	select {
	case cs.turnGate <- struct{}{}:
	default:
	}
}

func (cs *codexSession) stageImages(prompt string, images []agentruntime.ImageAttachment) (string, []string, error) {
	if len(images) == 0 {
		return prompt, nil, nil
	}

	imagePaths := make([]string, 0, len(images))
	for i, img := range images {
		ext := codexImageExt(img.MimeType)
		fname := fmt.Sprintf("img_%d_%d%s", time.Now().UnixMilli(), i, ext)
		fpath, err := agentruntime.WriteWorkspaceImage(cs.workDir, fname, img.Data)
		if err != nil {
			return "", nil, fmt.Errorf("codexSession: save image: %w", err)
		}
		imagePaths = append(imagePaths, fpath)
	}

	if strings.TrimSpace(prompt) == "" {
		prompt = "Please analyze the attached image(s)."
	}

	return prompt, imagePaths, nil
}

func (cs *codexSession) buildExecArgs(prompt string, imagePaths []string) []string {
	tid := cs.CurrentSessionID()
	isResume := tid != "" && !cs.outputOnly

	var args []string
	if isResume {
		// For resume: codex exec resume ... <thread_id> [--image ...] --json --cd <dir> <prompt>
		// The codex CLI requires --json after the thread_id positional argument.
		args = []string{"exec", "resume", "--skip-git-repo-check"}
	} else {
		args = []string{"exec", "--skip-git-repo-check"}
	}

	if !cs.outputOnly {
		switch cs.mode {
		case "auto-edit", "full-auto":
			args = append(args, "--full-auto")
		case "yolo":
			args = append(args, "--dangerously-bypass-approvals-and-sandbox")
		}
	}

	if cs.model != "" {
		args = append(args, "--model", cs.model)
	}
	if cs.modelProvider != "" {
		args = append(args, "-c", fmt.Sprintf("model_provider=%q", cs.modelProvider))
	}
	if cs.baseURL != "" {
		args = append(args, "-c", fmt.Sprintf("openai_base_url=%q", cs.baseURL))
	}
	if cs.effort != "" {
		args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", cs.effort))
	}
	if cs.developerInstructions != "" {
		args = append(args, "-c", "developer_instructions="+strconv.Quote(cs.developerInstructions))
	}

	if isResume {
		args = append(args, tid)
		for _, imagePath := range imagePaths {
			args = append(args, "--image", imagePath)
		}
		// codex exec resume does not support --cd; cmd.Dir handles cwd instead.
		// Use stdin ("-") so multiline prompts are preserved reliably on Windows.
		args = append(args, "--json", "-")
	} else {
		if cs.outputOnly {
			args = appendCodexOutputOnlyArgs(args, cs.outputSchemaPath)
		}
		for _, imagePath := range imagePaths {
			args = append(args, "--image", imagePath)
		}
		args = append(args, "--json", "--cd", cs.workDir, "-")
	}
	return args
}

var codexOutputOnlyDisabledFeatures = []string{
	"apps",
	"artifact",
	"browser_use",
	"browser_use_external",
	"browser_use_full_cdp_access",
	"code_mode",
	"code_mode_host",
	"computer_use",
	"enable_mcp_apps",
	"hooks",
	"image_generation",
	"in_app_browser",
	"multi_agent",
	"plugins",
	"request_permissions_tool",
	"shell_tool",
	"skill_mcp_dependency_install",
	"skill_search",
	"tool_call_mcp_elicitation",
	"tool_suggest",
	"unified_exec",
	"workspace_dependencies",
}

func appendCodexOutputOnlyArgs(args []string, schemaPath string) []string {
	args = append(args,
		"--ephemeral",
		"--sandbox", "read-only",
		"--ignore-user-config",
		"--ignore-rules",
		"-c", `web_search="disabled"`,
		"-c", `shell_environment_policy.inherit="none"`,
		"--output-schema", schemaPath,
	)
	for _, feature := range codexOutputOnlyDisabledFeatures {
		args = append(args, "--disable", feature)
	}
	return args
}

func codexImageExt(mime string) string {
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

func (cs *codexSession) readLoop(cmd *exec.Cmd, stdout io.ReadCloser, stderrBuf *bytes.Buffer, done chan struct{}) {
	defer cs.wg.Done()
	defer func() {
		err := cmd.Wait()
		cs.removeCmd(cmd)
		if err != nil {
			stderrMsg := strings.TrimSpace(stderrBuf.String())
			// autoResumeInFlight：turn.failed 已识别为瞬断并已成功排队重跑,
			// 本次 subprocess 的 stderr 就不再向上报 EventError,由重跑决定成败。
			if stderrMsg != "" && !cs.autoResumeInFlight.Load() {
				slog.Error("codexSession: process failed", "error", err, "stderr", stderrMsg)
				evt := agentruntime.Event{Type: agentruntime.EventError, Error: fmt.Errorf("%s", stderrMsg)}
				select {
				case cs.events <- evt:
				case <-cs.ctx.Done():
					return
				}
			}
		}
		if cs.exposeInCodexApp {
			if tid := cs.CurrentSessionID(); tid != "" {
				patchSessionSource(tid, getenvFromList(cs.extraEnv, "CODEX_HOME"))
			}
		}
		cs.releaseTurn()
		close(done)
	}()

	if err := readJSONLines(stdout, func(line []byte) error {
		lineText := string(line)
		if lineText == "" {
			return nil
		}

		slog.Debug("codexSession: raw", "line", truncate(lineText, 500))

		var raw map[string]any
		if err := json.Unmarshal(line, &raw); err != nil {
			slog.Debug("codexSession: non-JSON line", "line", lineText)
			return nil
		}

		cs.handleEvent(raw)
		return nil
	}); err != nil {
		slog.Error("codexSession: read stdout error", "error", err)
		evt := agentruntime.Event{Type: agentruntime.EventError, Error: fmt.Errorf("read stdout: %w", err)}
		select {
		case cs.events <- evt:
		case <-cs.ctx.Done():
			return
		}
	}
}

func readJSONLines(r io.Reader, handle func([]byte) error) error {
	reader := bufio.NewReader(r)

	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) && len(line) == 0 {
			return nil
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}

		line = bytes.TrimRight(line, "\r\n")
		if len(line) > 0 {
			if err := handle(line); err != nil {
				return err
			}
		}

		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

func (cs *codexSession) handleEvent(raw map[string]any) {
	eventType, _ := raw["type"].(string)

	switch eventType {
	case "thread.started":
		if tid, ok := raw["thread_id"].(string); ok {
			cs.threadID.Store(tid)
			cs.contextMu.Lock()
			cs.sessionFile = ""
			cs.contextUsage = nil
			cs.contextMu.Unlock()
			cs.scheduleSessionName()
			slog.Debug("codexSession: thread started", "thread_id", tid)
		}

	case "turn.started":
		cs.pendingMsgs = cs.pendingMsgs[:0]
		cs.contextMu.Lock()
		cs.contextUsage = nil
		cs.contextMu.Unlock()
		slog.Debug("codexSession: turn started")

	case "item.started":
		cs.handleItemStarted(raw)

	case "item.completed":
		cs.handleItemCompleted(raw)

	case "turn.completed":
		cs.refreshContextUsageFromRollout()
		cs.flushPendingAsText()
		cs.turnCompleted.Store(true)
		evt := agentruntime.Event{Type: agentruntime.EventResult, SessionID: cs.CurrentSessionID(), Done: true}
		select {
		case cs.events <- evt:
		case <-cs.ctx.Done():
			return
		}

	case "turn.failed":
		errMsg := ""
		if errObj, ok := raw["error"].(map[string]any); ok {
			errMsg, _ = errObj["message"].(string)
		}
		if errMsg == "" {
			errMsg = "turn failed (no details)"
		}
		// 上游 OpenAI SSE 偶发在收到 response.completed 前断流,codex CLI 会
		// 直接 turn.failed 退出。此时 thread_id 已在 codex/OpenAI 侧持久化,
		// 用 resume 再跑一次同样的 prompt 通常能恢复;失败上限用 resumeRemaining
		// 控制,防止上游持续故障时无限重试。
		if isCodexTransientStreamError(errMsg) && cs.resumeRemaining.Add(-1) >= 0 {
			slog.Warn("codexSession: transient stream error, auto-resuming", "error", errMsg)
			cs.autoResumeInFlight.Store(true)
			go func() {
				if err := cs.resendLastTurn(); err != nil {
					slog.Warn("codexSession: auto-resume dispatch failed", "error", err)
					cs.autoResumeInFlight.Store(false)
					evt := agentruntime.Event{Type: agentruntime.EventError, Error: fmt.Errorf("%s", friendlyCodexError(errMsg))}
					select {
					case cs.events <- evt:
					case <-cs.ctx.Done():
					}
				}
			}()
			return
		}
		slog.Warn("codexSession: turn failed", "error", errMsg)
		evt := agentruntime.Event{Type: agentruntime.EventError, Error: fmt.Errorf("%s", friendlyCodexError(errMsg))}
		select {
		case cs.events <- evt:
		case <-cs.ctx.Done():
			return
		}

	case "error":
		msg, _ := raw["message"].(string)
		if strings.Contains(msg, "Reconnecting") || strings.Contains(msg, "Falling back") {
			slog.Debug("codexSession: transient error", "message", msg)
		} else {
			slog.Warn("codexSession: error event", "message", msg)
		}

	default:
		slog.Debug("codexSession: unhandled event type", "type", eventType)
	}
}

// codexTransientStreamPatterns 是 codex CLI 的 turn.failed / stderr 中表明
// "上游 OpenAI SSE 断流"的关键词。命中即触发 auto-resume。
var codexTransientStreamPatterns = []string{
	"stream disconnected before completion",
	"stream closed before response.completed",
	"connection reset by peer",
	"unexpected eof",
}

func isCodexTransientStreamError(msg string) bool {
	if msg == "" {
		return false
	}
	lower := strings.ToLower(msg)
	for _, p := range codexTransientStreamPatterns {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

// friendlyCodexError 把 codex 上游 SSE 相关的原始错误替换成用户可读的中文提示,
// 原文仍在 slog.Warn 里留档给排查用。非瞬断类错误原样返回。
func friendlyCodexError(msg string) string {
	if isCodexTransientStreamError(msg) {
		return "上游模型 SSE 流意外中断（已自动重试），请稍后点击重跑"
	}
	return msg
}

// resendLastTurn 用最近一次用户 Send 的 payload 拉起一个新的 codex 子进程,
// 用于 auto-resume。resumeRemaining 由调用方在 turn.failed 分支已扣减,
// 这里只负责把 subprocess 起来。
func (cs *codexSession) resendLastTurn() error {
	cs.lastMu.Lock()
	prompt := cs.lastPrompt
	images := cs.lastImages
	files := cs.lastFiles
	cs.lastMu.Unlock()
	if prompt == "" && len(images) == 0 && len(files) == 0 {
		return fmt.Errorf("no previous turn to resume")
	}
	return cs.sendInternal(prompt, images, files, true)
}

// flushPendingAsThinking emits all buffered agent_messages as EventThinking.
func (cs *codexSession) flushPendingAsThinking() {
	if cs.ctx.Err() != nil {
		return
	}
	for _, text := range cs.pendingMsgs {
		if cs.ctx.Err() != nil {
			return
		}
		evt := agentruntime.Event{Type: agentruntime.EventThinking, Content: text}
		select {
		case cs.events <- evt:
		case <-cs.ctx.Done():
			return
		}
	}
	cs.pendingMsgs = cs.pendingMsgs[:0]
}

// flushPendingAsText emits all buffered agent_messages as EventText (final response).
func (cs *codexSession) flushPendingAsText() {
	if cs.ctx.Err() != nil {
		return
	}
	for _, text := range cs.pendingMsgs {
		if cs.ctx.Err() != nil {
			return
		}
		evt := agentruntime.Event{Type: agentruntime.EventText, Content: text}
		select {
		case cs.events <- evt:
		case <-cs.ctx.Done():
			return
		}
	}
	cs.pendingMsgs = cs.pendingMsgs[:0]
}

var codexToolNames = map[string]string{
	"web_search":       "WebSearch",
	"file_search":      "FileSearch",
	"code_interpreter": "CodeInterpreter",
	"computer_use":     "ComputerUse",
	"mcp_tool":         "MCP",
}

func (cs *codexSession) handleItemStarted(raw map[string]any) {
	item, ok := raw["item"].(map[string]any)
	if !ok {
		slog.Debug("codexSession: item.started missing item field")
		return
	}
	itemType, _ := item["type"].(string)
	toolCallID, _ := item["id"].(string)
	slog.Debug("codexSession: item.started", "item_type", itemType)

	if itemType == "agent_message" || itemType == "message" || itemType == "reasoning" {
		return
	}

	// Any non-message item is a tool use; flush pending messages as thinking first.
	cs.flushPendingAsThinking()

	switch itemType {
	case "command_execution":
		command, _ := item["command"].(string)
		evt := agentruntime.Event{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolCallID: toolCallID, ToolInput: command}
		select {
		case cs.events <- evt:
		case <-cs.ctx.Done():
			return
		}
	case "function_call":
		name, _ := item["name"].(string)
		args, _ := item["arguments"].(string)
		evt := agentruntime.Event{Type: agentruntime.EventToolUse, ToolName: name, ToolCallID: toolCallID, ToolInput: args}
		select {
		case cs.events <- evt:
		case <-cs.ctx.Done():
			return
		}
	}
	// Other tool types (web_search etc.) have empty fields at start;
	// their EventToolUse is emitted from handleItemCompleted instead.
}

func (cs *codexSession) handleItemCompleted(raw map[string]any) {
	item, ok := raw["item"].(map[string]any)
	if !ok {
		slog.Debug("codexSession: item.completed missing item field")
		return
	}
	itemType, _ := item["type"].(string)
	toolCallID, _ := item["id"].(string)
	slog.Debug("codexSession: item.completed", "item_type", itemType)

	switch itemType {
	case "reasoning":
		text := extractItemText(item, "summary", "summary_text")
		if text != "" {
			evt := agentruntime.Event{Type: agentruntime.EventThinking, Content: text}
			select {
			case cs.events <- evt:
			case <-cs.ctx.Done():
				return
			}
		}

	case "agent_message", "message":
		text := extractItemText(item, "content", "output_text")
		if text != "" {
			cs.pendingMsgs = append(cs.pendingMsgs, text)
		}

	case "command_execution":
		command, _ := item["command"].(string)
		status, _ := item["status"].(string)
		output, _ := item["aggregated_output"].(string)
		exitCode, _ := item["exit_code"].(float64)
		code := int(exitCode)
		success := codexToolSuccess(status, &code)

		slog.Debug("codexSession: command completed",
			"command", truncate(command, 100),
			"status", status,
			"exit_code", code,
			"output_len", len(output),
		)
		evt := agentruntime.Event{
			Type:         agentruntime.EventToolResult,
			ToolName:     "Bash",
			ToolCallID:   toolCallID,
			ToolResult:   truncate(strings.TrimSpace(output), 500),
			ToolStatus:   strings.TrimSpace(status),
			ToolExitCode: &code,
			ToolSuccess:  &success,
		}
		select {
		case cs.events <- evt:
		case <-cs.ctx.Done():
			return
		}

	case "function_call":
		name, _ := item["name"].(string)
		status, _ := item["status"].(string)
		output, _ := item["output"].(string)
		success := codexToolSuccess(status, nil)
		slog.Debug("codexSession: function_call completed",
			"name", name, "status", status, "output_len", len(output),
		)
		evt := agentruntime.Event{
			Type:        agentruntime.EventToolResult,
			ToolName:    name,
			ToolCallID:  toolCallID,
			ToolResult:  truncate(strings.TrimSpace(output), 500),
			ToolStatus:  strings.TrimSpace(status),
			ToolSuccess: &success,
		}
		select {
		case cs.events <- evt:
		case <-cs.ctx.Done():
			return
		}

	case "function_call_output":
		slog.Debug("codexSession: function_call_output")

	case "error":
		msg, _ := item["message"].(string)
		if msg != "" && !strings.Contains(msg, "Falling back") {
			slog.Warn("codexSession: item error", "message", msg)
		}

	default:
		if toolName, known := codexToolNames[itemType]; known {
			input := codexExtractToolInput(item)
			use := agentruntime.Event{Type: agentruntime.EventToolUse, ToolName: toolName, ToolCallID: toolCallID, ToolInput: input}
			select {
			case cs.events <- use:
			case <-cs.ctx.Done():
				return
			}
			status, _ := item["status"].(string)
			success := codexToolSuccess(status, nil)
			result := agentruntime.Event{
				Type: agentruntime.EventToolResult, ToolName: toolName, ToolCallID: toolCallID,
				ToolResult: truncate(strings.TrimSpace(codexExtractToolResult(item)), 500),
				ToolStatus: strings.TrimSpace(status), ToolSuccess: &success,
			}
			select {
			case cs.events <- result:
			case <-cs.ctx.Done():
				return
			}
		} else {
			slog.Debug("codexSession: unhandled item type", "item_type", itemType)
		}
	}
}

func codexExtractToolResult(item map[string]any) string {
	for _, key := range []string{"output", "result", "content"} {
		if value := item[key]; value != nil {
			if text, ok := value.(string); ok {
				return text
			}
			if data, err := json.Marshal(value); err == nil {
				return string(data)
			}
		}
	}
	return ""
}

// codexExtractToolInput extracts a human-readable input from a Codex tool item.
// For web_search, it reads action.queries[] or falls back to the top-level query.
func codexExtractToolInput(item map[string]any) string {
	if action, ok := item["action"].(map[string]any); ok {
		if queries, ok := action["queries"].([]any); ok && len(queries) > 0 {
			var parts []string
			for _, q := range queries {
				if s, ok := q.(string); ok && s != "" {
					parts = append(parts, s)
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, "\n")
			}
		}
		if q, _ := action["query"].(string); q != "" {
			return q
		}
	}
	if q, _ := item["query"].(string); q != "" {
		return q
	}
	if n, _ := item["name"].(string); n != "" {
		return n
	}
	return ""
}

func codexToolSuccess(status string, exitCode *int) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	if exitCode != nil {
		return *exitCode == 0
	}
	return s == "completed" || s == "success" || s == "succeeded" || s == "ok"
}

func loadCodexRuntimeConfig(ctx context.Context, workDir string, extraEnv []string) (string, string, error) {
	cmd := exec.CommandContext(ctx, "codex", "app-server")
	cmd.Dir = workDir
	prepareCmdForKill(cmd)
	if len(extraEnv) > 0 {
		cmd.Env = agentruntime.MergeEnv(os.Environ(), extraEnv)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", "", fmt.Errorf("runtime config stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", "", fmt.Errorf("runtime config stdout pipe: %w", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return "", "", fmt.Errorf("runtime config start app-server: %w", err)
	}
	defer func() {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	reader := bufio.NewReader(stdout)
	nextID := int64(1)

	if err := rpcRequestOverIO(stdin, reader, nextID, "initialize", map[string]any{
		"clientInfo": map[string]any{
			"name":    codexRuntimeConfigClientName,
			"title":   codexRuntimeConfigClientTitle,
			"version": "0.1.0",
		},
	}, nil); err != nil {
		return "", "", err
	}
	nextID++

	if err := rpcNotifyOverIO(stdin, "initialized", map[string]any{}); err != nil {
		return "", "", err
	}

	var resp struct {
		Config struct {
			Model                string  `json:"model"`
			ModelReasoningEffort *string `json:"model_reasoning_effort"`
		} `json:"config"`
	}
	if err := rpcRequestOverIO(stdin, reader, nextID, "config/read", map[string]any{
		"includeLayers": false,
	}, &resp); err != nil {
		return "", "", err
	}

	return strings.TrimSpace(resp.Config.Model), normalizeRuntimeReasoningEffort(stringValue(resp.Config.ModelReasoningEffort)), nil
}

func rpcRequestOverIO(stdin io.Writer, reader *bufio.Reader, id int64, method string, params any, out any) error {
	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	if err := writeRPCMessage(stdin, payload); err != nil {
		return err
	}

	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return fmt.Errorf("%s read response: %w", method, err)
		}

		var probe map[string]json.RawMessage
		if err := json.Unmarshal(bytes.TrimSpace(line), &probe); err != nil {
			continue
		}
		if _, ok := probe["id"]; !ok {
			continue
		}

		var resp rpcResponseEnvelope
		if err := json.Unmarshal(bytes.TrimSpace(line), &resp); err != nil {
			continue
		}
		respID, ok := rpcIDToInt64(resp.ID)
		if !ok || respID != id {
			continue
		}
		if resp.Error != nil {
			return fmt.Errorf("%s: %s", method, strings.TrimSpace(resp.Error.Message))
		}
		if out != nil {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("%s decode response: %w", method, err)
			}
		}
		return nil
	}
}

func rpcNotifyOverIO(stdin io.Writer, method string, params any) error {
	payload := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	}
	return writeRPCMessage(stdin, payload)
}

func writeRPCMessage(w io.Writer, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode rpc message: %w", err)
	}
	if _, err := w.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("write rpc message: %w", err)
	}
	return nil
}

// RespondPermission is a no-op for Codex — permissions are handled via CLI flags.
func (cs *codexSession) RespondPermission(_ string, _ agentruntime.PermissionResult) error {
	return nil
}

func (cs *codexSession) Events() <-chan agentruntime.Event {
	return cs.events
}

// Interrupt aborts the active exec turn without closing the reusable session.
// It is the exec-backend equivalent of app-server turn/interrupt and is used
// by bridge recovery to prevent a failed tool from being retried in-turn.
func (cs *codexSession) Interrupt() error {
	active := cs.activeExecs()
	for _, item := range active {
		if item.cmd.Process != nil {
			_ = item.cmd.Process.Kill()
		}
	}
	deadline := time.NewTimer(codexTurnExitTimeout)
	defer deadline.Stop()
	for _, item := range active {
		select {
		case <-item.done:
		case <-deadline.C:
			return fmt.Errorf("codex interrupt: process did not exit within %s", codexTurnExitTimeout)
		}
	}
	return nil
}

func (cs *codexSession) CurrentSessionID() string {
	v, _ := cs.threadID.Load().(string)
	return v
}

func (cs *codexSession) GetWorkDir() string {
	return cs.workDir
}

func (cs *codexSession) GetModel() string {
	if model := normalizeCodexModel(cs.model); model != "" {
		return model
	}
	model, _ := cs.runtimeConfig()
	return normalizeCodexModel(model)
}

func (cs *codexSession) GetReasoningEffort() string {
	if effort := strings.TrimSpace(cs.effort); effort != "" {
		return effort
	}
	_, effort := cs.runtimeConfig()
	return effort
}

func (cs *codexSession) Alive() bool {
	return cs.alive.Load()
}

func (cs *codexSession) PID() int {
	for _, cmd := range cs.activeCmds() {
		if cmd != nil && cmd.Process != nil {
			return cmd.Process.Pid
		}
	}
	return 0
}

func (cs *codexSession) GetContextUsage() *agentruntime.ContextUsage {
	cs.contextMu.RLock()
	defer cs.contextMu.RUnlock()
	return cloneContextUsage(cs.contextUsage)
}

func (cs *codexSession) runtimeConfig() (string, string) {
	cs.runtimeCfgMu.Lock()
	defer cs.runtimeCfgMu.Unlock()

	if !cs.runtimeCfgFetched.IsZero() && time.Since(cs.runtimeCfgFetched) < codexRuntimeConfigCacheTTL {
		return cs.runtimeCfgModel, cs.runtimeCfgEffort
	}

	ctx, cancel := context.WithTimeout(cs.ctx, codexRuntimeConfigTimeout)
	defer cancel()

	model, effort, err := loadCodexRuntimeConfig(ctx, cs.workDir, cs.extraEnv)
	if err == nil {
		cs.runtimeCfgModel = normalizeCodexModel(model)
		cs.runtimeCfgEffort = effort
		cs.runtimeCfgFetchErr = nil
		cs.runtimeCfgFetched = time.Now()
		return model, effort
	}

	cs.runtimeCfgFetchErr = err
	if !cs.runtimeCfgFetched.IsZero() {
		return cs.runtimeCfgModel, cs.runtimeCfgEffort
	}
	return "", ""
}

func (cs *codexSession) refreshContextUsageFromRollout() {
	sessionID := strings.TrimSpace(cs.CurrentSessionID())
	if sessionID == "" {
		return
	}

	for attempt := 0; attempt < codexContextUsageRetryCount; attempt++ {
		cs.contextMu.RLock()
		cachedPath := cs.sessionFile
		cs.contextMu.RUnlock()

		usage, path, err := loadContextUsageFromRollout(cs.extraEnv, sessionID, cachedPath)
		if err == nil && usage != nil {
			cs.contextMu.Lock()
			cs.sessionFile = path
			cs.contextUsage = cloneContextUsage(usage)
			cs.contextMu.Unlock()
			return
		}

		if attempt == codexContextUsageRetryCount-1 {
			if err != nil {
				slog.Debug("codexSession: context usage unavailable", "thread_id", sessionID, "error", err)
			}
			return
		}

		select {
		case <-time.After(codexContextUsageRetryDelay):
		case <-cs.ctx.Done():
			return
		}
	}
}

func (cs *codexSession) Close() error {
	defer cs.cleanupOnce.Do(func() {
		if cs.cleanupDir != "" {
			_ = os.RemoveAll(cs.cleanupDir)
		}
	})
	cs.alive.Store(false)
	cs.cancel()
	done := make(chan struct{})
	go func() {
		cs.wg.Wait()
		cs.waitForSessionName()
		close(done)
	}()
	select {
	case <-done:
		// readLoop has exited; safe to close the events channel.
		cs.closeOnce.Do(func() {
			close(cs.events)
		})
		return nil
	case <-time.After(codexSessionCloseTimeout):
		cmds := cs.activeCmds()
		slog.Warn("codexSession: graceful close timed out, killing active process groups",
			"wait", codexSessionCloseTimeout,
			"count", len(cmds))
		if err := forceKillAllCmds(cmds); err != nil {
			slog.Debug("codexSession: force kill failed", "error", err)
		}
		select {
		case <-done:
			cs.closeOnce.Do(func() {
				close(cs.events)
			})
			return nil
		case <-time.After(codexSessionForceKillWait):
			// Do not close(cs.events) here: readLoop may still be in handleEvent
			// (e.g. turn.completed -> flushPendingAsText) and would panic on send.
			slog.Warn("codexSession: force kill wait timed out, deferring events channel close until readLoop exits",
				"wait", codexSessionForceKillWait)
			go func() {
				<-done
				cs.closeOnce.Do(func() {
					close(cs.events)
				})
			}()
			return nil
		}
	}
}

type activeExec struct {
	cmd  *exec.Cmd
	done <-chan struct{}
}

func (cs *codexSession) addCmd(cmd *exec.Cmd) chan struct{} {
	done := make(chan struct{})
	cs.cmdMu.Lock()
	cs.cmds[cmd] = done
	cs.cmdMu.Unlock()
	return done
}

func (cs *codexSession) removeCmd(cmd *exec.Cmd) {
	cs.cmdMu.Lock()
	defer cs.cmdMu.Unlock()
	delete(cs.cmds, cmd)
}

func (cs *codexSession) activeCmds() []*exec.Cmd {
	cs.cmdMu.Lock()
	defer cs.cmdMu.Unlock()
	cmds := make([]*exec.Cmd, 0, len(cs.cmds))
	for cmd := range cs.cmds {
		cmds = append(cmds, cmd)
	}
	return cmds
}

func (cs *codexSession) activeExecs() []activeExec {
	cs.cmdMu.Lock()
	defer cs.cmdMu.Unlock()
	active := make([]activeExec, 0, len(cs.cmds))
	for cmd, done := range cs.cmds {
		active = append(active, activeExec{cmd: cmd, done: done})
	}
	return active
}

func forceKillAllCmds(cmds []*exec.Cmd) error {
	var errs []error
	for _, cmd := range cmds {
		if err := forceKillCmd(cmd); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// extractItemText extracts text from an item's array field (e.g. "summary" or "content").
// It looks for elements matching the given elementType and concatenates their "text" fields.
// Falls back to the item's top-level "text" field if the array is missing or empty.
func extractItemText(item map[string]any, arrayField, elementType string) string {
	if arr, ok := item[arrayField].([]any); ok {
		var parts []string
		for _, elem := range arr {
			m, ok := elem.(map[string]any)
			if !ok {
				continue
			}
			if elementType != "" {
				if t, _ := m["type"].(string); t != elementType {
					continue
				}
			}
			if t, _ := m["text"].(string); t != "" {
				parts = append(parts, t)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n")
		}
	}
	text, _ := item["text"].(string)
	return text
}

func truncate(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes]) + "..."
}
