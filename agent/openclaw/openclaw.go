// Package openclaw connects ACP to an existing OpenClaw Gateway.
package openclaw

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/alibaba/cc-stand/agent/acpsession"
	"github.com/alibaba/cc-stand/agent/runtime"
)

func init() { agentruntime.DefaultRegistry.MustRegister(Definition()) }

type Agent struct {
	mu                                               sync.RWMutex
	bin, workDir, model, mode, systemPrompt, agentID string
	env, sessionEnv                                  []string
}

func New(opts map[string]any) (agentruntime.Agent, error) {
	text := func(key string) string { s, _ := opts[key].(string); return strings.TrimSpace(s) }
	bin := text("openclaw_bin")
	if bin == "" {
		bin = "openclaw"
	}
	if strings.HasPrefix(bin, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			bin = filepath.Join(home, bin[2:])
		}
	}
	resolved, err := exec.LookPath(bin)
	if err != nil {
		return nil, fmt.Errorf("openclaw: 找不到可执行文件，请安装 OpenClaw 或配置 options.openclaw_bin")
	}
	workDir := text("work_dir")
	if workDir == "" {
		workDir = "."
	}
	var env []string
	switch values := opts["env"].(type) {
	case map[string]string:
		for key, value := range values {
			env = append(env, key+"="+value)
		}
	case map[string]any:
		for key, value := range values {
			s, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("openclaw: options.env 的值必须是字符串")
			}
			env = append(env, key+"="+s)
		}
	}
	sort.Strings(env)
	systemPrompt, _ := opts["system_prompt"].(string)
	return &Agent{bin: resolved, workDir: workDir, model: text("model"), mode: normalizeMode(text("mode")), systemPrompt: systemPrompt, agentID: text("agent_id"), env: env}, nil
}

func normalizeMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "yolo", "auto", "bypass", "bypasspermissions":
		return "yolo"
	default:
		return "default"
	}
}

func (*Agent) Name() string           { return "openclaw" }
func (*Agent) CLIBinaryName() string  { return "openclaw" }
func (*Agent) CLIDisplayName() string { return "OpenClaw" }

func (*Agent) Stop() error             { return nil }
func (a *Agent) SetWorkDir(dir string) { a.mu.Lock(); defer a.mu.Unlock(); a.workDir = dir }
func (a *Agent) GetWorkDir() string    { a.mu.RLock(); defer a.mu.RUnlock(); return a.workDir }
func (a *Agent) SetModel(model string) { a.mu.Lock(); defer a.mu.Unlock(); a.model = model }
func (a *Agent) GetModel() string      { a.mu.RLock(); defer a.mu.RUnlock(); return a.model }
func (a *Agent) SetMode(mode string)   { a.mu.Lock(); defer a.mu.Unlock(); a.mode = normalizeMode(mode) }
func (a *Agent) GetMode() string       { a.mu.RLock(); defer a.mu.RUnlock(); return a.mode }
func (a *Agent) SetSessionEnv(env []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sessionEnv = append([]string(nil), env...)
}
func (*Agent) AvailableModels(context.Context) []agentruntime.ModelOption { return nil }
func (*Agent) PermissionModes() []agentruntime.PermissionModeInfo {
	return []agentruntime.PermissionModeInfo{{Key: "default", Name: "Default", NameZh: "默认", DescZh: "按工具请求审批"}, {Key: "yolo", Name: "YOLO", NameZh: "全自动", DescZh: "逐次批准工具调用"}}
}

// Gateway tools run outside the ACP child. Changing this child's environment
// cannot update them; bridge supplies the subscription context file instead.
func (a *Agent) snapshot() (acpsession.Config, gateway) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	env := agentruntime.MergeEnv(agentruntime.MergeEnv(os.Environ(), a.env), a.sessionEnv)
	cfg := acpsession.Config{Command: a.bin, WorkDir: a.workDir, Env: env, Mode: a.mode, SystemPrompt: a.systemPrompt, PromptMeta: map[string]any{"deliver": false}}
	cfg.Args = func(_, _ string) []string {
		args := []string{"acp", "--no-prefix-cwd"}
		return args
	}
	return cfg, gateway{bin: a.bin, env: env, agentID: a.agentID, model: a.model}
}

func (a *Agent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	cfg, gw := a.snapshot()
	if err := gw.checkVersion(ctx); err != nil {
		return nil, err
	}
	cwd, err := acpsession.CanonicalWorkDir(cfg.WorkDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		return nil, fmt.Errorf("openclaw: create cwd: %w", err)
	}
	cwd, err = acpsession.CanonicalWorkDir(cwd)
	if err != nil {
		return nil, err
	}
	cfg.WorkDir = cwd
	key := strings.TrimSpace(sessionID)
	resume := key != "" && key != agentruntime.ContinueSession
	if resume {
		var listing struct {
			Sessions []gatewaySession `json:"sessions"`
		}
		if err := gw.call(ctx, "sessions.list", map[string]any{"search": key, "limit": 200}, &listing); err != nil {
			return nil, err
		}
		found := false
		for _, row := range listing.Sessions {
			if row.Key == key {
				if err := row.checkCWD(cwd); err != nil {
					return nil, err
				}
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("openclaw: Gateway session 不存在，无法恢复")
		}
		if gw.model != "" {
			var response map[string]any
			if err := gw.call(ctx, "sessions.patch", map[string]any{"key": key, "model": gw.model}, &response); err != nil {
				return nil, err
			}
		}
	} else {
		nonce := make([]byte, 16)
		if _, err := rand.Read(nonce); err != nil {
			return nil, err
		}
		key = "cc-stand:" + hex.EncodeToString(nonce)
		// A fresh random key identifies this one request. Do not ask for
		// principal-scoped idempotency: local token-auth Gateway clients may
		// have no user/device principal, and this adapter never retries create.
		params := map[string]any{"key": key, "cwd": cwd}
		if gw.agentID != "" {
			params["agentId"] = gw.agentID
		}
		if gw.model != "" {
			params["model"] = gw.model
		}
		var created struct {
			OK         bool           `json:"ok"`
			Key        string         `json:"key"`
			Entry      gatewaySession `json:"entry"`
			RunStarted bool           `json:"runStarted"`
		}
		if err := gw.call(ctx, "sessions.create", params, &created); err != nil {
			return nil, err
		}
		if !created.OK || created.Key == "" || created.RunStarted {
			return nil, fmt.Errorf("openclaw: Gateway 未返回已准备好的空闲 session")
		}
		if err := created.Entry.checkCWD(cwd); err != nil {
			return nil, err
		}
		key = created.Key
	}
	cfg.PersistentID = key
	cfg.SessionMeta = map[string]any{"sessionKey": key, "requireExistingSession": true, "prefixCwd": false}
	wireID := ""
	if resume {
		wireID = key
	}
	return acpsession.NewSession(ctx, cfg, wireID)
}

func (a *Agent) ListSessions(ctx context.Context) ([]agentruntime.AgentSessionInfo, error) {
	cfg, gw := a.snapshot()
	if err := gw.checkVersion(ctx); err != nil {
		return nil, err
	}
	cwd, err := acpsession.CanonicalWorkDir(cfg.WorkDir)
	if err != nil {
		return nil, err
	}
	var listing struct {
		Sessions []gatewaySession `json:"sessions"`
	}
	if err := gw.call(ctx, "sessions.list", map[string]any{"limit": 200}, &listing); err != nil {
		return nil, err
	}
	rows := make([]agentruntime.AgentSessionInfo, 0, len(listing.Sessions))
	for _, row := range listing.Sessions {
		if strings.TrimSpace(row.Key) == "" || row.checkCWD(cwd) != nil {
			continue
		}
		rows = append(rows, agentruntime.AgentSessionInfo{
			ID: row.Key, CWD: cwd, Status: agentruntime.AgentSessionStatusUnknown,
			Resumable: true, Source: "openclaw-gateway",
		})
	}
	return rows, nil
}

func (*Agent) ExternalSessionDiscoveryEnabled() {}

// Definition describes this compiled adapter without starting a process.
func Definition() agentruntime.Definition {
	return agentruntime.Definition{Type: "openclaw", DisplayName: "OpenClaw", New: New,
		Prompt: agentruntime.PromptDelivery{ContextFile: true, SystemPrompt: true, Contract: "openclaw/acp-bridge-prompt/v1", ExecutionContract: ""}}
}
