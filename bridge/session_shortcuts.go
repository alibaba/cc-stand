package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

type sessionShortcut struct {
	Key           string `json:"key"`
	Name          string `json:"name"`
	Role          string `json:"role"`
	Source        string `json:"source"`
	AgentType     string `json:"agent_type"`
	SessionID     string `json:"session_id"`
	WorkDir       string `json:"work_dir"`
	StateDir      string `json:"state_dir"`
	Status        string `json:"status"`
	BlockedReason string `json:"blocked_reason"`
	ResumeCommand string `json:"resume_command,omitempty"`
	updatedAt     string
	config        dingconfig.AgentConfig
	dataDir       string
	launcher      string
	nativeBin     string
}

func (s *Server) sessionShortcuts() []sessionShortcut {
	rows := []sessionShortcut{}
	seen := map[string]bool{}
	cfg := s.configSnapshot()
	names := map[string]string{}
	for _, sub := range cfg.Subscriptions {
		names[sub.ID] = sub.Name
	}
	for _, session := range s.engine.ListExecutionSessions() {
		row := sessionShortcut{Key: session.Key, Name: session.Name, Role: "execution", AgentType: session.AgentType, SessionID: session.AgentSessionID, WorkDir: session.AgentWorkDir, StateDir: session.WorkDir, Status: session.Status, updatedAt: session.LastEventAt}
		sources := []string{}
		for _, id := range session.Subscriptions {
			if names[id] != "" {
				sources = append(sources, names[id])
			}
		}
		row.Source = strings.Join(sources, "、")
		for _, sub := range cfg.Subscriptions {
			for _, id := range session.Subscriptions {
				if sub.ID == id {
					row.config, _ = s.engine.agentConfig(sub, "execution")
					break
				}
			}
			if row.config.Type != "" {
				break
			}
		}
		if row.Name == "" {
			row.Name = session.SessionID
		}
		rows = append(rows, row)
		seen[row.Key] = true
		// Old workspace-only pointers must not appear again as a second session.
		if session.Workspace != "" && s.engine.Store().Session(executionSessionKey(session.Workspace)) == row.SessionID {
			seen[executionSessionKey(session.Workspace)] = true
		}
	}
	snapshot := s.engine.Store().Snapshot()
	for key, id := range snapshot.Sessions {
		if seen[key] {
			continue
		}
		row := sessionShortcut{Key: key, Name: "未关联会话", SessionID: id, Status: "unknown"}
		for _, sub := range cfg.Subscriptions {
			if key != sessionKey(sub.ID, "proxy") {
				continue
			}
			row.Name = sub.Name
			row.Source = sub.Name
			row.Role = "proxy"
			row.AgentType = s.engine.Store().SessionAgent(key)
			row.WorkDir = s.proxyRuntimeWorkDir(sub.ID)
			row.StateDir = ProxyWorkDir(cfg.Runtime.DataDir, sub.ID)
			row.config, _ = s.engine.agentConfig(sub, "proxy")
			row.Status = "idle"
			for _, item := range snapshot.Inbox {
				if item.SubscriptionID != sub.ID {
					continue
				}
				if updated := item.UpdatedAt.UTC().Format(time.RFC3339Nano); updated > row.updatedAt {
					row.updatedAt = updated
				}
				if item.Status == StatusProcessing {
					row.Status = "running"
				}
			}
		}
		rows = append(rows, row)
	}
	for i := range rows {
		row := &rows[i]
		row.dataDir, row.launcher = cfg.Runtime.DataDir, pilotBinaryPath()
		command, err := shortcutCommand(*row)
		if err == nil && row.AgentType == "qwenwork" {
			// Resolve the same provider factory as a task, without starting a
			// session or reading credentials. Freeze its binary for Terminal's PATH.
			opts := row.config.ToOptions(cfg.Runtime.DataDir)
			opts["work_dir"] = row.WorkDir
			agent, createErr := s.engine.agents().Create(row.AgentType, opts)
			if createErr != nil {
				err = fmt.Errorf("千问办公 CLI 配置不可用，请检查 Agent 配置")
			} else {
				if info, ok := agent.(agentruntime.AgentDoctorInfo); ok {
					row.nativeBin = info.CLIBinaryName()
				}
				_ = agent.Stop()
				if row.nativeBin == "" {
					err = fmt.Errorf("千问办公原生 CLI 路径未确认")
				} else {
					command, err = shortcutCommand(*row)
				}
			}
		}
		if err != nil {
			row.BlockedReason = err.Error()
		} else {
			row.ResumeCommand = command
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].updatedAt != rows[j].updatedAt {
			return rows[i].updatedAt > rows[j].updatedAt
		}
		if rows[i].Name == rows[j].Name {
			return rows[i].Key < rows[j].Key
		}
		return rows[i].Name < rows[j].Name
	})
	return rows
}

func shortcutCommand(row sessionShortcut) (string, error) {
	if row.Status == "running" {
		return "", fmt.Errorf("会话正在执行，请结束后再继续")
	}
	if row.Status != "idle" && row.Status != "failed" {
		return "", fmt.Errorf("会话状态未确认")
	}
	if row.SessionID == "" || row.WorkDir == "" || !filepath.IsAbs(row.WorkDir) {
		return "", fmt.Errorf("缺少原生会话 ID 或真实工作目录")
	}
	if row.config.Type != row.AgentType {
		return "", fmt.Errorf("Agent 配置已变更或已删除")
	}
	for _, key := range []string{"env", "run_as_user", "run_as_env", "router_url", "router_api_key", "codex_home"} {
		value := row.config.Options[key]
		if key == "env" {
			switch env := value.(type) {
			case map[string]string:
				if len(env) == 0 {
					continue
				}
			case map[string]any:
				if len(env) == 0 {
					continue
				}
			}
		}
		if key == "run_as_env" {
			switch env := value.(type) {
			case []string:
				if len(env) == 0 {
					continue
				}
			case []any:
				if len(env) == 0 {
					continue
				}
			}
		}
		if text, isString := value.(string); value != nil && (!isString || text != "") {
			return "", fmt.Errorf("自定义环境会话请在原环境的终端恢复")
		}
	}
	if value, _ := row.config.Options["app_server_url"].(string); value != "" && value != "stdio://" {
		return "", fmt.Errorf("远程 Agent 请在原环境的终端恢复")
	}
	var bin, option string
	var args []string
	switch row.AgentType {
	case "codex":
		bin, option, args = "codex", "cli_path", []string{"resume", row.SessionID}
	case "claudecode":
		bin, option, args = "claude", "cli_path", []string{"--resume", row.SessionID}
	case "qoder":
		bin, option, args = "qodercli", "qoder_bin", []string{"-r", row.SessionID}
	case "qoderclicn":
		bin, option, args = "qoderclicn", "qoderclicn_bin", []string{"-r", row.SessionID}
	case "kimi":
		bin, option, args = "kimi", "kimi_bin", []string{"--session", row.SessionID}
	case "qwen":
		bin, option, args = "qwen", "qwen_bin", []string{"--resume", row.SessionID}
	case "qwenwork":
		var err error
		bin, args, err = qwenWorkShortcutArgs(row)
		if err != nil {
			return "", err
		}
	case "pi":
		var err error
		bin, args, err = piShortcutArgs(row)
		if err != nil {
			return "", err
		}
	case "opencode":
		bin, option, args = "opencode", "cmd", []string{"--session", row.SessionID}
	case "hermes":
		bin, option, args = "hermes", "hermes_bin", []string{"--tui", "--resume", row.SessionID}
	case "cursor":
		bin, option, args = "cursor-agent", "cursor_bin", []string{"--resume", row.SessionID}
	case "openclaw":
		if !strings.HasPrefix(row.SessionID, "agent:") {
			return "", fmt.Errorf("缺少完整 Gateway 会话键")
		}
		bin, option, args = "openclaw", "openclaw_bin", []string{"tui", "--session", row.SessionID}
	default:
		return "", fmt.Errorf("此 Agent 暂不支持 TUI 恢复")
	}
	if option != "" {
		if custom, ok := row.config.Options[option].(string); ok && custom != "" {
			bin = dingconfig.ExpandPath(custom)
		}
	}
	if strings.HasPrefix(row.SessionID, "-") {
		return "", fmt.Errorf("无效的原生会话 ID")
	}
	parts := append([]string{bin}, args...)
	for _, value := range append(parts, row.WorkDir) {
		if strings.ContainsAny(value, "\x00\r\n") {
			return "", fmt.Errorf("恢复参数包含无效字符")
		}
	}
	for i := range parts {
		parts[i] = quoteTerminalArg(parts[i])
	}
	return "cd " + quoteTerminalArg(row.WorkDir) + " && " + strings.Join(parts, " "), nil
}

func piShortcutArgs(row sessionShortcut) (string, []string, error) {
	opts := row.config.ToOptions(row.dataDir)
	sessionRoot, _ := opts["session_root"].(string)
	if sessionRoot == "" {
		return "", nil, fmt.Errorf("Pi 会话存储目录未确认")
	}
	sessionRoot = dingconfig.ExpandPath(sessionRoot)
	if !filepath.IsAbs(sessionRoot) {
		return "", nil, fmt.Errorf("Pi 会话存储目录必须是绝对路径")
	}
	launcher := row.launcher
	if launcher == "" {
		launcher = "cc-stand"
	}
	args := []string{"pi", "resume", "--session", row.SessionID, "--cwd", row.WorkDir, "--session-root", sessionRoot}
	if cliPath, _ := opts["cli_path"].(string); cliPath != "" {
		args = append(args, "--cli-path", dingconfig.ExpandPath(cliPath))
	}
	if model, _ := opts["model"].(string); model != "" {
		args = append(args, "--model", model)
	}
	if thinking, _ := opts["thinking"].(string); thinking != "" {
		args = append(args, "--thinking", thinking)
	}
	if cliArgs := opts["cli_args"]; cliArgs != nil {
		encoded, err := json.Marshal(cliArgs)
		if err != nil {
			return "", nil, fmt.Errorf("Pi 启动参数无法序列化")
		}
		args = append(args, "--cli-args", string(encoded))
	}
	return launcher, args, nil
}

func qwenWorkShortcutArgs(row sessionShortcut) (string, []string, error) {
	opts := row.config.ToOptions(row.dataDir)
	authDir, _ := opts["auth_dir"].(string)
	if authDir == "" {
		return "", nil, fmt.Errorf("千问办公认证目录未确认")
	}
	authDir = dingconfig.ExpandPath(authDir)
	if !filepath.IsAbs(authDir) {
		return "", nil, fmt.Errorf("千问办公认证目录必须是绝对路径")
	}
	configDir, _ := opts["config_dir"].(string)
	if configDir == "" {
		configDir = filepath.Join(authDir, "cli")
	}
	configDir = dingconfig.ExpandPath(configDir)
	if !filepath.IsAbs(configDir) {
		return "", nil, fmt.Errorf("千问办公 CLI 配置目录必须是绝对路径")
	}
	launcher := row.launcher
	if launcher == "" {
		launcher = "cc-stand"
	}
	args := []string{"qwenwork", "resume", "--session", row.SessionID, "--cwd", row.WorkDir,
		"--auth-dir", authDir, "--config-dir", configDir}
	bin := row.nativeBin
	if bin == "" {
		bin, _ = opts["qoderclicn_bin"].(string)
	}
	if bin != "" {
		args = append(args, "--qoderclicn-bin", dingconfig.ExpandPath(bin))
	}
	for _, flag := range []struct{ key, name string }{{"model", "--model"}, {"mode", "--permission-mode"}} {
		if value, _ := opts[flag.key].(string); value != "" {
			args = append(args, flag.name, value)
		}
	}
	return launcher, args, nil
}

func quoteTerminalArg(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func localTerminalRequest(r *http.Request) bool {
	requestURL, err := url.Parse("http://" + r.Host)
	if err != nil {
		return false
	}
	hostname := requestURL.Hostname()
	hostIP := net.ParseIP(hostname)
	if hostname != "localhost" && (hostIP == nil || !hostIP.IsLoopback()) {
		return false
	}

	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host != r.Host || (u.Scheme != "http" && u.Scheme != "https") {
			return false
		}
	}
	return r.Header.Get("Sec-Fetch-Site") != "cross-site"
}
func (s *Server) handleSessionShortcuts(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	rows := s.sessionShortcuts()
	for i := range rows {
		if rows[i].BlockedReason == "" && (runtime.GOOS != "darwin" || !localTerminalRequest(r)) {
			rows[i].BlockedReason = "请在运行 Agent 的 Mac 本机打开此页面"
		}
	}
	return rows, nil
}
func (s *Server) handleSessionTerminalOpen(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	if !localTerminalRequest(r) {
		return nil, httpError{status: http.StatusForbidden, msg: "仅允许本机页面打开终端"}
	}
	var body struct {
		Key       string `json:"key"`
		SessionID string `json:"session_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: 400, msg: "请求格式无效"}
	}
	for _, row := range s.sessionShortcuts() {
		if row.Key != body.Key {
			continue
		}
		if body.SessionID == "" || row.SessionID != body.SessionID {
			return nil, httpError{status: 409, msg: "会话已变更，请刷新后重试"}
		}
		if row.BlockedReason != "" {
			return nil, httpError{status: 409, msg: row.BlockedReason}
		}
		command, err := shortcutCommand(row)
		if err != nil {
			return nil, httpError{status: 409, msg: err.Error()}
		}
		info, err := os.Stat(row.WorkDir)
		if err != nil || !info.IsDir() {
			return nil, httpError{status: 409, msg: "工作目录不存在"}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		if err := s.openSessionTerminal(ctx, command); err != nil {
			return nil, err
		}
		return map[string]string{"status": "launched"}, nil
	}
	return nil, httpError{status: 404, msg: "会话不存在，请刷新后重试"}
}
func launchSessionTerminal(ctx context.Context, command string) error {
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("当前系统暂不支持自动打开终端")
	}
	return launchTerminalCommandFile(ctx, command, func(ctx context.Context, path string) error {
		return exec.CommandContext(ctx, "open", "-a", "Terminal", path).Run()
	})
}

// launchTerminalCommandFile isolates the OS opener so file lifecycle and failures
// can be verified on CI without opening a real terminal or provider session.
func launchTerminalCommandFile(ctx context.Context, command string, open func(context.Context, string) error) error {
	// A private executable command file avoids Apple Events automation permission.
	// The script deletes itself before running; never place credentials here.
	file, err := os.CreateTemp("", "cc-stand-resume-*.command")
	if err != nil {
		return fmt.Errorf("创建终端启动文件失败：%w", err)
	}
	path := file.Name()
	cleanup := func() { _ = file.Close(); _ = os.Remove(path) }
	if err := file.Chmod(0700); err != nil {
		cleanup()
		return err
	}
	if _, err := file.WriteString("#!/bin/sh\n/bin/rm -- \"$0\"\n" + command + "\n"); err != nil {
		cleanup()
		return err
	}
	if err := file.Close(); err != nil {
		cleanup()
		return err
	}
	if err := open(ctx, path); err != nil {
		cleanup()
		return fmt.Errorf("打开终端失败：%w", err)
	}
	return nil
}
