package pi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

const (
	defaultCLIName         = "pi"
	sessionDirName         = "sessions"
	requiredRuntimeVersion = "1.5.0-cc-stand.1"
)

func init() {
	agentruntime.DefaultRegistry.MustRegister(Definition())
}

// Agent owns immutable launch options and the per-session environment snapshot.
// It deliberately does not implement external discovery, forking, steering,
// usage reporting, or harness-driven context rotation.
type Agent struct {
	mu             sync.RWMutex
	workDir        string
	dataDir        string
	sessionRoot    string
	command        string
	extraArgs      []string
	model          string
	thinking       string
	systemPrompt   string
	role           string
	configEnv      []string
	sessionEnv     []string
	startOwned     ownedStarter
	startDirect    ownedStarter
	leakRegistry   *agentruntime.LeakRegistry
	closeGrace     timeDuration
	closeKillWait  timeDuration
	closeReadWait  timeDuration
	runtimeMu      sync.Mutex
	runtimeChecked bool
}

// timeDuration is an alias used to keep test-injected lifecycle budgets small
// without exposing lifecycle internals as agent options.
type timeDuration = time.Duration

type ownedStarter func(context.Context, *exec.Cmd) (func(), error)

// New validates all options locally. Provider authentication remains Pi's own
// responsibility and is inherited only through the normal child environment.
func New(opts map[string]any) (agentruntime.Agent, error) {
	mode, _ := opts["mode"].(string)
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "auto", "yolo":
	default:
		return nil, errors.New("pi: only auto and yolo permission modes are supported (bypassPermissions)")
	}
	command, _ := opts["cli_path"].(string)
	if strings.TrimSpace(command) == "" {
		command = defaultCLIName
	}
	if strings.ContainsAny(command, "\x00\r\n") {
		return nil, errors.New("pi: invalid CLI path")
	}
	resolved, err := exec.LookPath(command)
	if err != nil {
		return nil, fmt.Errorf("pi: CLI %q not found in PATH", command)
	}
	command = resolved
	extraArgs, err := stringSliceOption(opts["cli_args"])
	if err != nil {
		return nil, errors.New("pi: cli_args must be a string array")
	}
	workDir, _ := opts["work_dir"].(string)
	if workDir == "" {
		workDir = "."
	}
	dataDir, _ := opts["cc_data_dir"].(string)
	if dataDir == "" {
		dataDir, _ = opts["data_dir"].(string)
	}
	sessionRoot, _ := opts["session_root"].(string)
	if sessionRoot == "" && dataDir != "" {
		sessionRoot = filepath.Join(dataDir, "pi", sessionDirName)
	}
	if sessionRoot == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, errors.New("pi: session storage root is unavailable")
		}
		sessionRoot = filepath.Join(home, ".cc-stand", "pi", sessionDirName)
	}
	role, _ := opts["role"].(string)
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "" {
		role = "proxy"
	}
	if role != "proxy" && role != "execution" {
		return nil, errors.New("pi: role must be proxy or execution")
	}
	model, _ := opts["model"].(string)
	thinking, _ := opts["thinking"].(string)
	if thinking == "" {
		thinking, _ = opts["reasoning_effort"].(string)
	}
	systemPrompt, _ := opts["system_prompt"].(string)
	return &Agent{
		workDir: workDir, dataDir: dataDir, sessionRoot: sessionRoot,
		command: command, extraArgs: extraArgs, model: model, thinking: thinking,
		systemPrompt: systemPrompt, role: role, configEnv: envOption(opts["env"]),
		startOwned: agentruntime.StartOwnedCommandContext, startDirect: agentruntime.StartDirectCommandContext,
		leakRegistry: agentruntime.DefaultLeakRegistry(), closeGrace: 2 * time.Second,
		closeKillWait: 3 * time.Second, closeReadWait: time.Second,
	}, nil
}

func stringSliceOption(value any) ([]string, error) {
	switch values := value.(type) {
	case nil:
		return nil, nil
	case []string:
		return append([]string(nil), values...), nil
	case []any:
		out := make([]string, 0, len(values))
		for _, value := range values {
			text, ok := value.(string)
			if !ok {
				return nil, errors.New("not a string")
			}
			out = append(out, text)
		}
		return out, nil
	default:
		return nil, errors.New("not a string array")
	}
}

func envOption(value any) []string {
	var values map[string]string
	switch typed := value.(type) {
	case map[string]string:
		values = typed
	case map[string]any:
		values = make(map[string]string, len(typed))
		for key, value := range typed {
			if text, ok := value.(string); ok {
				values[key] = text
			}
		}
	}
	out := make([]string, 0, len(values))
	for key, value := range values {
		out = append(out, key+"="+value)
	}
	return out
}

func (a *Agent) Name() string { return "pi" }

func (a *Agent) SetSessionEnv(env []string) {
	a.mu.Lock()
	a.sessionEnv = append([]string(nil), env...)
	a.mu.Unlock()
}

func (*Agent) SessionEnvIsStartBound() {}

func (a *Agent) snapshot() sessionConfig {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return sessionConfig{
		workDir: a.workDir, sessionRoot: a.sessionRoot, command: a.command,
		extraArgs: append([]string(nil), a.extraArgs...), model: a.model,
		thinking: a.thinking, systemPrompt: a.systemPrompt, role: a.role,
		env:        agentruntime.MergeEnv(os.Environ(), append(append([]string(nil), a.configEnv...), a.sessionEnv...)),
		startOwned: a.startOwned, startDirect: a.startDirect, leakRegistry: a.leakRegistry,
		closeGrace: a.closeGrace, closeKillWait: a.closeKillWait, closeReadWait: a.closeReadWait,
	}
}

func (a *Agent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	if sessionID == agentruntime.ContinueSession {
		return nil, errors.New("pi: continue requires a verified native session ID")
	}
	if err := a.checkRuntime(ctx); err != nil {
		return nil, err
	}
	return startSession(ctx, a.snapshot(), strings.TrimSpace(sessionID), false)
}

func (a *Agent) StartToollessSession(ctx context.Context) (agentruntime.AgentSession, error) {
	if err := a.checkRuntime(ctx); err != nil {
		return nil, err
	}
	return startSession(ctx, a.snapshot(), "", true)
}

func (a *Agent) checkRuntime(ctx context.Context) error {
	a.runtimeMu.Lock()
	defer a.runtimeMu.Unlock()
	if a.runtimeChecked {
		return nil
	}
	cfg := a.snapshot()
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, cfg.command, "--version")
	cmd.Env = cfg.env
	output, err := cmd.Output()
	if err != nil {
		return errors.New("pi: CLI runtime compatibility check failed")
	}
	if strings.TrimSpace(string(output)) != requiredRuntimeVersion {
		return errors.New("pi: unsupported CLI runtime; use Pi " + requiredRuntimeVersion + " with post-ack failure responses")
	}
	a.runtimeChecked = true
	return nil
}

func (a *Agent) ListSessions(context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return nil, agentruntime.ErrNotSupported
}

func (a *Agent) Stop() error { return nil }

func (a *Agent) ValidateSessionID(_ context.Context, sessionID string) bool {
	cfg := a.snapshot()
	canonical, partition, err := cfg.identity()
	if err != nil || strings.TrimSpace(sessionID) == "" {
		return false
	}
	_, err = locateTranscript(partition, canonical, sessionID)
	return err == nil
}

func (a *Agent) PermissionModes() []agentruntime.PermissionModeInfo {
	return []agentruntime.PermissionModeInfo{
		{Key: "auto", Name: "Auto", NameZh: "自动", Desc: "Bypass Pi tool permissions", DescZh: "跳过 Pi 工具权限"},
		{Key: "yolo", Name: "YOLO", NameZh: "YOLO 模式", Desc: "Bypass Pi tool permissions", DescZh: "跳过 Pi 工具权限"},
	}
}

func Definition() agentruntime.Definition {
	return agentruntime.Definition{Type: "pi", DisplayName: "Pi", New: New,
		Prompt: agentruntime.PromptDelivery{SystemPrompt: true}}
}

func randomID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", errors.New("pi: cannot allocate native session ID")
	}
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(value[:])
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32], nil
}

func partitionFor(root, canonical string) string {
	digest := sha256.Sum256([]byte(canonical))
	return filepath.Join(root, hex.EncodeToString(digest[:16]))
}

var (
	_ agentruntime.Agent                  = (*Agent)(nil)
	_ agentruntime.SessionEnvInjector     = (*Agent)(nil)
	_ agentruntime.StartBoundSessionEnv   = (*Agent)(nil)
	_ agentruntime.SessionIDValidator     = (*Agent)(nil)
	_ agentruntime.ToollessSessionStarter = (*Agent)(nil)
)
