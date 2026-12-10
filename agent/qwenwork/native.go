package qwenwork

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

// nativeConfig is the original CN CLI's stream-json contract. ACP in 1.1.59
// cannot authenticate job tokens; see docs/qwenwork-provider-design.md.
type nativeConfig struct {
	Command, WorkDir, ConfigDir, Model, Mode, SystemPrompt string
	Env                                                    []string
}

func (c nativeConfig) permissionMode() string {
	mode := "default"
	if c.Mode == "yolo" && !isRootUser() {
		mode = "bypass_permissions"
	}
	return mode
}

func (c nativeConfig) args(cwd, id, name string) []string {
	args := []string{"--print", "--output-format", "stream-json", "--input-format", "stream-json",
		"--permission-prompt-tool", "stdio", "--cwd", cwd, "--config-dir", c.ConfigDir,
		"--permission-mode", c.permissionMode(), "--max-model-request-retries", "0"}
	if id != "" {
		args = append(args, "--resume", id)
	}
	if name != "" {
		args = append(args, "--name", name)
	}
	if c.Model != "" && c.Model != "auto" {
		args = append(args, "--model", c.Model)
	}
	return args
}

func canonicalDir(path string) (string, error) {
	abs, err := filepath.Abs(expandPath(path))
	if err != nil {
		return "", errors.New("qwenwork: 工作目录无法解析")
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return "", errors.New("qwenwork: 工作目录不存在或不可访问")
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return "", errors.New("qwenwork: 工作目录不是目录")
	}
	return abs, nil
}

type pendingPermission struct {
	input    map[string]any
	toolID   string
	nativeID string
}

var nativeGeneration atomic.Uint64

// The reader owns events and ready. Close cancels emission, closes stdin and
// reclaims the process group, then joins the reader before returning. Neither
// stderr nor arbitrary control responses (which include account data) are logged.
type nativeTurn struct {
	ctx                            context.Context
	cancel                         context.CancelFunc
	cmd                            *exec.Cmd
	stdin                          io.WriteCloser
	stdout                         *os.File
	writeMu                        sync.Mutex
	events                         chan agentruntime.Event
	ready                          chan error
	readyOnce                      sync.Once
	readDone, waitDone             chan struct{}
	secrets                        []string
	id                             atomic.Value
	mu                             sync.Mutex
	permissions                    map[string]pendingPermission
	permissionPrefix               string
	initialized                    bool
	requestedID, cwd, mode, prompt string
	command                        string
	closeOnce                      sync.Once
	closeErr                       error
}

func newNativeTurn(startupCtx, ctx context.Context, cfg nativeConfig, id, name string) (*nativeTurn, error) {
	if err := os.MkdirAll(expandPath(cfg.WorkDir), 0o755); err != nil {
		return nil, errors.New("qwenwork: 无法创建工作目录")
	}
	cwd, err := canonicalDir(cfg.WorkDir)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	cmd := exec.Command(cfg.Command, cfg.args(cwd, id, name)...)
	// nil stderr goes directly to /dev/null. io.Discard would create an exec
	// copy pipe whose inherited descriptor can delay Wait after the leader exits.
	cmd.Dir, cmd.Env = cwd, cfg.Env
	prepareNativeProcess(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, errors.New("qwenwork: 无法创建 CLI 输入")
	}
	// An owned OS pipe allows Wait to run concurrently without closing unread
	// stdout, unlike exec.StdoutPipe. All inherited descriptors are bounded below.
	stdout, writer, err := os.Pipe()
	if err != nil {
		cancel()
		_ = stdin.Close()
		return nil, errors.New("qwenwork: 无法创建 CLI 输出")
	}
	cmd.Stdout = writer
	release, err := agentruntime.StartOwnedCommandContext(startupCtx, cmd)
	if err != nil {
		cancel()
		_ = stdin.Close()
		_ = stdout.Close()
		_ = writer.Close()
		return nil, errors.New("qwenwork: 原生 CLI 启动失败")
	}
	_ = writer.Close()
	t := &nativeTurn{ctx: ctx, cancel: cancel, cmd: cmd, stdin: stdin, stdout: stdout,
		events: make(chan agentruntime.Event, 128), ready: make(chan error, 1),
		readDone: make(chan struct{}), waitDone: make(chan struct{}), permissions: make(map[string]pendingPermission),
		requestedID: id, cwd: cwd, mode: cfg.Mode, prompt: cfg.SystemPrompt}
	t.command = cfg.Command
	t.id.Store(id)
	t.permissionPrefix = fmt.Sprintf("qwenwork-%d-%d/", cmd.Process.Pid, nativeGeneration.Add(1))
	for _, item := range cfg.Env {
		key, value, _ := strings.Cut(item, "=")
		if key == "QODERCN_JOB_TOKEN" {
			var c struct {
				Token string `json:"token"`
			}
			if json.Unmarshal([]byte(value), &c) == nil && c.Token != "" {
				t.secrets = append(t.secrets, c.Token)
			}
		}
	}
	go func() {
		defer release()
		_ = cmd.Wait()
		close(t.waitDone)
		select {
		case <-t.readDone:
		case <-time.After(100 * time.Millisecond):
			_ = stdout.Close()
		}
	}()
	go t.readLoop()
	return t, nil
}

func (t *nativeTurn) signalReady(err error) { t.readyOnce.Do(func() { t.ready <- err }) }
func (t *nativeTurn) emit(e agentruntime.Event) {
	e.SessionID = t.CurrentSessionID()
	select {
	case t.events <- e:
	case <-t.ctx.Done():
	}
}
func (t *nativeTurn) write(v any) error {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	if t.ctx.Err() != nil {
		return errors.New("qwenwork: CLI 已关闭")
	}
	data, err := json.Marshal(v)
	if err != nil {
		return errors.New("qwenwork: CLI 输入无法编码")
	}
	if _, err := t.stdin.Write(append(data, '\n')); err != nil {
		return errors.New("qwenwork: CLI 输入已断开；任务没有自动重执行")
	}
	return nil
}

func (t *nativeTurn) SendWithProgress(ctx context.Context, prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment, progress func(agentruntime.SessionStartupProgress)) error {
	startup, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	// Bound even a large initialize/prompt write to a CLI that stops consuming
	// stdin. The hook is detached after delivery; ctx never owns model lifetime.
	stop := context.AfterFunc(startup, func() { _ = t.stdin.Close() })
	defer stop()
	if err := t.write(map[string]any{"type": "control_request", "request_id": "cc-stand-init",
		"request": map[string]any{"subtype": "initialize", "appendSystemPrompt": t.prompt}}); err != nil {
		return err
	}
	select {
	case err := <-t.ready:
		if err != nil {
			return err
		}
	case <-startup.Done():
		if progress != nil {
			progress(agentruntime.SessionStartupProgress{Phase: "initialize", Reason: "timeout", Attempt: 1, MaxAttempts: 1})
		}
		return errors.New("qwenwork: CLI 初始化超时或已取消；prompt 未投递")
	case <-t.ctx.Done():
		return errors.New("qwenwork: CLI 初始化已关闭；prompt 未投递")
	}
	if err := startup.Err(); err != nil {
		return err
	}
	content, err := nativeContent(t.cwd, prompt, images, files)
	if err != nil {
		return err
	}
	if err := startup.Err(); err != nil {
		return err
	}
	return t.submit(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}})
}

func (t *nativeTurn) submit(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return errors.New("qwenwork: prompt 无法编码，未投递")
	}
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	if t.ctx.Err() != nil {
		return errors.New("qwenwork: CLI 已关闭，prompt 未投递")
	}
	if _, err := t.stdin.Write(append(data, '\n')); err != nil {
		// Once a user write has been attempted, report failure asynchronously as a
		// delivered turn. bridge treats a synchronous Send failure as retryable
		// undelivered input; using that path here could repeat an uncertain task.
		t.emit(agentruntime.Event{Type: agentruntime.EventError, Error: errors.New("qwenwork: prompt 投递结果不明确；任务没有自动重执行")})
	}
	return nil
}

func nativeContent(cwd, prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment) (any, error) {
	// Save attachments through the shared traversal/symlink-safe writer; failure
	// is explicit so the model never silently receives a partial attachment set.
	for i, file := range files {
		name := filepath.Base(strings.ReplaceAll(file.FileName, "\\", "/"))
		if name == "" || name == "." || name == ".." {
			name = "attachment"
		}
		path, err := agentruntime.WriteWorkspaceAttachment(cwd, time.Now().Format("20060102T150405.000000000")+"-"+name, file.Data)
		if err != nil {
			return nil, errors.New("qwenwork: 附件保存失败；prompt 未投递")
		}
		if i == 0 {
			prompt += "\n\n请读取附件文件："
		}
		prompt += "\n" + path
	}
	if len(images) == 0 {
		return prompt, nil
	}
	parts := make([]map[string]any, 0, len(images)+1)
	for _, img := range images {
		mime := img.MimeType
		if mime == "" {
			mime = "image/png"
		}
		parts = append(parts, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": mime, "data": base64.StdEncoding.EncodeToString(img.Data)}})
	}
	return append(parts, map[string]any{"type": "text", "text": prompt}), nil
}

func (t *nativeTurn) readLoop() {
	defer close(t.readDone)
	defer close(t.events)
	defer t.signalReady(errors.New("qwenwork: CLI 在初始化完成前退出；prompt 未投递"))
	scanner := bufio.NewScanner(t.stdout)
	scanner.Buffer(make([]byte, 64*1024), 10*1024*1024)
	terminal := false
	for scanner.Scan() {
		line := scanner.Text()
		for _, secret := range t.secrets {
			line = strings.ReplaceAll(line, secret, "[REDACTED]")
		}
		var raw map[string]any
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			// Non-JSON output could contain sensitive diagnostics; discard it.
			continue
		}
		typeName, _ := raw["type"].(string)
		if sid := stringValue(raw, "session_id"); sid != "" {
			current := t.CurrentSessionID()
			if (current != "" && sid != current) || (t.requestedID != "" && sid != t.requestedID) {
				t.signalReady(errors.New("qwenwork: CLI 恢复了不同会话；prompt 未投递"))
				t.emit(agentruntime.Event{Type: agentruntime.EventError, Error: errors.New("qwenwork: 原生会话身份不一致")})
				return
			}
			t.id.Store(sid)
		}
		switch typeName {
		case "system":
			if stringValue(raw, "subtype") == "init" {
				cwd, err := canonicalDir(stringValue(raw, "cwd"))
				if err != nil || cwd != t.cwd || t.CurrentSessionID() == "" {
					t.signalReady(errors.New("qwenwork: CLI 工作目录或会话不一致；prompt 未投递"))
					return
				}
				t.initialized = true
			}
		case "control_response":
			r, _ := raw["response"].(map[string]any)
			if stringValue(r, "request_id") == "cc-stand-init" {
				if stringValue(r, "subtype") != "success" || !t.initialized {
					t.signalReady(errors.New("qwenwork: CLI 初始化被拒绝；prompt 未投递"))
				} else {
					t.signalReady(nil)
				}
			}
		case "control_request":
			t.controlRequest(raw)
		case "control_cancel_request", "control_cancel":
			t.mu.Lock()
			delete(t.permissions, t.permissionPrefix+stringValue(raw, "request_id"))
			t.mu.Unlock()
		case "assistant", "user":
			t.message(raw)
		case "result":
			sub := stringValue(raw, "subtype")
			if sub == "compact" || sub == "compaction" {
				continue
			}
			terminal = true
			e := agentruntime.Event{Type: agentruntime.EventResult, Done: true, Content: stringValue(raw, "result")}
			if credits, ok := raw["total_credits"].(float64); ok {
				e.Metadata = map[string]any{"native_total_credits": credits}
			}
			if failed, _ := raw["is_error"].(bool); failed {
				e.Type = agentruntime.EventError
				e.Content = ""
				e.Error = errors.New("qwenwork: 原生任务失败；任务没有自动重执行")
			}
			usage, _ := raw["usage"].(map[string]any)
			e.InputTokens = intValue(usage, "input_tokens")
			e.OutputTokens = intValue(usage, "output_tokens")
			e.CacheCreationInputTokens = intValue(usage, "cache_creation_input_tokens")
			e.CacheReadInputTokens = intValue(usage, "cache_read_input_tokens")
			t.emit(e)
		}
	}
	if !terminal && t.ctx.Err() == nil {
		t.emit(agentruntime.Event{Type: agentruntime.EventError, Error: errors.New("qwenwork: CLI 在终态前退出；任务没有自动重执行")})
	}
}

func stringValue(m map[string]any, key string) string { v, _ := m[key].(string); return v }
func intValue(m map[string]any, key string) int       { v, _ := m[key].(float64); return int(v) }

func (t *nativeTurn) message(raw map[string]any) {
	msg, _ := raw["message"].(map[string]any)
	content, _ := msg["content"].([]any)
	for _, item := range content {
		part, _ := item.(map[string]any)
		switch stringValue(part, "type") {
		case "text":
			if stringValue(raw, "type") == "assistant" {
				t.emit(agentruntime.Event{Type: agentruntime.EventText, Content: stringValue(part, "text")})
			}
		case "thinking":
			t.emit(agentruntime.Event{Type: agentruntime.EventThinking, Content: stringValue(part, "thinking")})
		case "tool_use":
			input, _ := part["input"].(map[string]any)
			encoded, _ := json.Marshal(input)
			t.emit(agentruntime.Event{Type: agentruntime.EventToolUse, ToolName: stringValue(part, "name"), ToolCallID: stringValue(part, "id"), ToolInput: string(encoded)})
		case "tool_result":
			success := true
			if failed, _ := part["is_error"].(bool); failed {
				success = false
			}
			status := "completed"
			if !success {
				status = "failed"
			}
			text := stringValue(part, "content")
			if text == "" {
				data, _ := json.Marshal(part["content"])
				text = string(data)
			}
			t.emit(agentruntime.Event{Type: agentruntime.EventToolResult, ToolCallID: stringValue(part, "tool_use_id"), ToolResult: text, ToolStatus: status, ToolSuccess: &success})
		}
	}
}

func (t *nativeTurn) controlRequest(raw map[string]any) {
	nativeID := stringValue(raw, "request_id")
	id := t.permissionPrefix + nativeID
	r, _ := raw["request"].(map[string]any)
	sub := stringValue(r, "subtype")
	if sub == "" {
		sub = stringValue(r, "type")
	}
	if sub != "can_use_tool" {
		_ = t.write(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": nativeID, "error": "Unsupported host control request"}})
		return
	}
	input, _ := r["input"].(map[string]any)
	t.mu.Lock()
	t.permissions[id] = pendingPermission{input: input, toolID: stringValue(r, "tool_use_id"), nativeID: nativeID}
	t.mu.Unlock()
	if t.mode == "yolo" && stringValue(r, "tool_name") != "AskUserQuestion" {
		_ = t.RespondPermission(id, agentruntime.PermissionResult{Behavior: "allow"})
		return
	}
	encoded, _ := json.Marshal(input)
	e := agentruntime.Event{Type: agentruntime.EventPermissionRequest, RequestID: id, ToolName: stringValue(r, "tool_name"), ToolInput: string(encoded), ToolInputRaw: input, ToolCallID: stringValue(r, "tool_use_id")}
	if e.ToolName == "AskUserQuestion" {
		data, _ := json.Marshal(input["questions"])
		_ = json.Unmarshal(data, &e.Questions)
	}
	t.emit(e)
}

func (t *nativeTurn) RespondPermission(id string, result agentruntime.PermissionResult) error {
	if result.Behavior != "allow" && result.Behavior != "deny" {
		return errors.New("qwenwork: 无效权限裁决")
	}
	t.mu.Lock()
	pending, ok := t.permissions[id]
	delete(t.permissions, id)
	t.mu.Unlock()
	if !ok {
		return errors.New("qwenwork: 权限请求已失效")
	}
	r := map[string]any{"behavior": result.Behavior, "toolUseID": pending.toolID}
	if result.Behavior == "allow" {
		if result.UpdatedInput == nil {
			result.UpdatedInput = pending.input
		}
		r["updatedInput"] = result.UpdatedInput
	} else {
		if result.Message == "" {
			result.Message = "The user denied this tool use. Stop and wait for instructions."
		}
		r["message"] = result.Message
	}
	return t.write(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": pending.nativeID, "response": r}})
}

func (t *nativeTurn) CurrentSessionID() string          { return t.id.Load().(string) }
func (t *nativeTurn) Events() <-chan agentruntime.Event { return t.events }
func (t *nativeTurn) CaptureTurnInterrupt() (func() error, bool) {
	if t.ctx.Err() != nil {
		return nil, false
	}
	return func() error {
		if t.ctx.Err() != nil {
			return nil
		}
		return t.write(map[string]any{"type": "control_request", "request_id": "cc-stand-interrupt", "request": map[string]any{"subtype": "interrupt"}})
	}, true
}

func (t *nativeTurn) Close() error {
	t.closeOnce.Do(func() {
		t.cancel()
		_ = t.stdin.Close()
		select {
		case <-t.waitDone:
		case <-time.After(2 * time.Second):
		}
		// Also kill descendants after a clean leader exit (MCP/hooks may own stdout).
		t.closeErr = killNativeProcess(t.cmd)
		_ = t.stdout.Close()
		select {
		case <-t.waitDone:
		case <-time.After(3 * time.Second):
			t.closeErr = errors.New("qwenwork: CLI 进程回收超时")
		}
		select {
		case <-t.readDone:
		case <-time.After(time.Second):
			t.closeErr = errors.New("qwenwork: CLI 输出回收超时")
		}
		if t.closeErr != nil {
			agentruntime.DefaultLeakRegistry().Record(agentruntime.ProcessLeak{Owner: "qwenwork", PID: t.cmd.Process.Pid, Command: t.command, Reason: t.closeErr.Error()})
		}
	})
	return t.closeErr
}
