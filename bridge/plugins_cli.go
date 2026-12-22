package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/internal/procgroup"
)

const (
	defaultCLIPluginActionTimeout  = 15 * time.Second
	defaultCLIPluginTriggerTimeout = 10 * time.Second
	maxCLIPluginTimeout            = 30 * time.Second
	maxCLIPluginOutputBytes        = 64 * 1024
	// cliPluginWaitDelay 是脚本结束或被取消后，最多再等输出管道关闭多久。
	cliPluginWaitDelay = 2 * time.Second
)

type cliPluginActionRequest struct {
	PluginID string         `json:"plugin_id"`
	ActionID string         `json:"action_id"`
	StandID  string         `json:"stand_id,omitempty"`
	CCID     string         `json:"cc_id,omitempty"`
	DataDir  string         `json:"data_dir"`
	Params   map[string]any `json:"params"`
}

type cliPluginTriggerRequest struct {
	PluginID  string         `json:"plugin_id"`
	TriggerID string         `json:"trigger_id"`
	StandID   string         `json:"stand_id"`
	CCID      string         `json:"cc_id"`
	DataDir   string         `json:"data_dir"`
	Params    map[string]any `json:"params,omitempty"`
	Now       string         `json:"now"`
}

type cliPluginTriggerEvent struct {
	EntityID       string `json:"entity_id"`
	Title          string `json:"title,omitempty"`
	OccurrenceTime string `json:"occurrence_time,omitempty"`
	Context        string `json:"context,omitempty"`
}

type cliPluginTriggerResponse struct {
	Events []cliPluginTriggerEvent `json:"events"`
}

func resolveCLIPluginCommand(pluginDir string, command []string) (string, []string, error) {
	if len(command) == 0 || strings.TrimSpace(command[0]) == "" {
		return "", nil, fmt.Errorf("%w: plugin command is empty", ErrPluginInvalid)
	}
	bin := strings.TrimSpace(command[0])
	args := append([]string(nil), command[1:]...)
	if err := validatePluginCommandPath(pluginDir, bin); err != nil {
		return "", nil, fmt.Errorf("%w: %v", ErrPluginInvalid, err)
	}
	if strings.ContainsAny(bin, `/\`) || strings.HasPrefix(bin, ".") {
		resolved, err := resolveSafeSubpath(pluginDir, bin)
		if err != nil {
			return "", nil, fmt.Errorf("%w: resolve command %q: %v", ErrPluginInvalid, bin, err)
		}
		bin = resolved
	}
	return bin, args, nil
}

// buildCLIPluginEnv 只向插件子进程暴露跨平台最小基础环境与显式数据目录，不继承宿主凭据或无关密钥。
func buildCLIPluginEnv(pluginID, pluginDir, pluginDataDir, standID, ccID, subID string) []string {
	var env []string
	baseKeys := []string{
		"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "TZ",
		// Windows 子进程（node/python/dws）正常运行所需的基础系统目录，不含凭据
		"SYSTEMROOT", "WINDIR", "COMSPEC", "PATHEXT", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "TEMP", "TMP",
	}
	for _, key := range baseKeys {
		if v := os.Getenv(key); v != "" {
			env = append(env, key+"="+v)
		}
	}
	env = append(env,
		"CC_STAND_PLUGIN_ID="+pluginID,
		"CC_STAND_PLUGIN_DIR="+pluginDir,
		"CC_STAND_PLUGIN_DATA_DIR="+pluginDataDir,
	)
	if standID != "" {
		env = append(env, "CC_STAND_STAND_ID="+standID)
	}
	if ccID != "" {
		env = append(env, "CC_STAND_CC_ID="+ccID)
	}
	if subID != "" {
		env = append(env, "CC_STAND_PLUGIN_SUB_ID="+subID)
	}
	return env
}

func boundedCLIPluginTimeout(declaredSec, runtimeSec int, fallback time.Duration) time.Duration {
	sec := declaredSec
	if sec <= 0 {
		sec = runtimeSec
	}
	if sec <= 0 {
		return fallback
	}
	d := time.Duration(sec) * time.Second
	if d > maxCLIPluginTimeout {
		return maxCLIPluginTimeout
	}
	return d
}

func runCLIPluginSubprocess(
	ctx context.Context,
	pm *PluginManager,
	pluginID string,
	command []string,
	timeout time.Duration,
	standID, ccID, subID string,
	stdinPayload any,
) ([]byte, error) {
	pluginDir := filepath.Join(pm.rootDir, pluginID)
	bin, args, err := resolveCLIPluginCommand(pluginDir, command)
	if err != nil {
		return nil, err
	}
	dataDir := pm.PluginDataDir(pluginID)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("prepare plugin data dir: %w", err)
	}

	rawIn, err := json.Marshal(stdinPayload)
	if err != nil {
		return nil, fmt.Errorf("encode plugin stdin: %w", err)
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Dir = pluginDir
	cmd.Env = buildCLIPluginEnv(pluginID, pluginDir, dataDir, standID, ccID, subID)
	cmd.Stdin = bytes.NewReader(rawIn)
	// 超时或取消时结束脚本启动的整个进程组；WaitDelay 保证有子进程占着输出管道时 Run 也会返回。
	procgroup.Prepare(cmd)
	cmd.Cancel = func() error { return procgroup.ForceKill(cmd) }
	cmd.WaitDelay = cliPluginWaitDelay

	var stdoutBuf, stderrBuf limitedBuffer
	stdoutBuf.limit = maxCLIPluginOutputBytes
	stderrBuf.limit = maxCLIPluginOutputBytes
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	err = cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		// 脚本自己已经正常退出，只是留下了占着管道的子进程：输出有效；插件不允许常驻进程，一并结束。
		if killErr := procgroup.ForceKill(cmd); killErr != nil {
			slog.Warn("cli plugin left child processes behind", "plugin", pluginID, "error", killErr)
		}
		err = nil
	}
	if err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("plugin %q command timed out after %s: %w", pluginID, timeout, context.DeadlineExceeded)
		}
		errMsg := strings.TrimSpace(stderrBuf.String())
		if errMsg != "" {
			err = fmt.Errorf("plugin %q command failed: %w (%s)", pluginID, err, errMsg)
		} else {
			err = fmt.Errorf("plugin %q command failed: %w", pluginID, err)
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && !exitErr.Exited() {
			// 被信号结束：脚本没来得及报告结果。
			return nil, pluginOutcomeUnknownError(err)
		}
		return nil, err
	}
	return bytes.TrimSpace(stdoutBuf.Bytes()), nil
}

// executeCLIPluginAction 以受限子进程执行 runtime.kind == "cli" 插件的动作。
func executeCLIPluginAction(
	ctx context.Context,
	pm *PluginManager,
	manifest PluginManifest,
	action PluginAction,
	standID, ccID string,
	params map[string]any,
) (any, error) {
	timeout := boundedCLIPluginTimeout(action.TimeoutSec, manifest.Runtime.TimeoutSec, defaultCLIPluginActionTimeout)
	req := cliPluginActionRequest{
		PluginID: manifest.ID,
		ActionID: action.ID,
		StandID:  standID,
		CCID:     ccID,
		DataDir:  pm.PluginDataDir(manifest.ID),
		Params:   params,
	}
	out, err := runCLIPluginSubprocess(ctx, pm, manifest.ID, action.Command, timeout, standID, ccID, action.ID, req)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return map[string]any{"ok": true, "action": manifest.ID + ":" + action.ID}, nil
	}
	var parsed any
	if err := json.Unmarshal(out, &parsed); err == nil {
		return map[string]any{
			"ok":     true,
			"action": manifest.ID + ":" + action.ID,
			"result": parsed,
		}, nil
	}
	return map[string]any{
		"ok":     true,
		"action": manifest.ID + ":" + action.ID,
		"output": string(out),
	}, nil
}

// runCLIPluginTriggerProbe 执行脚本探测型触发器命令，返回本轮新命中的候选事件。
func runCLIPluginTriggerProbe(
	ctx context.Context,
	pm *PluginManager,
	manifest PluginManifest,
	trigger PluginTrigger,
	rule CCRule,
	now time.Time,
) ([]cliPluginTriggerEvent, error) {
	if len(trigger.Command) == 0 {
		return nil, nil
	}
	timeout := boundedCLIPluginTimeout(trigger.TimeoutSec, manifest.Runtime.TimeoutSec, defaultCLIPluginTriggerTimeout)
	req := cliPluginTriggerRequest{
		PluginID:  manifest.ID,
		TriggerID: trigger.ID,
		StandID:   rule.StandID,
		CCID:      rule.ID,
		DataDir:   pm.PluginDataDir(manifest.ID),
		Params:    rule.When.PluginParams,
		Now:       now.Format(time.RFC3339),
	}
	out, err := runCLIPluginSubprocess(ctx, pm, manifest.ID, trigger.Command, timeout, rule.StandID, rule.ID, trigger.ID, req)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	var resp cliPluginTriggerResponse
	if err := json.Unmarshal(out, &resp); err == nil && len(resp.Events) > 0 {
		return resp.Events, nil
	}
	var list []cliPluginTriggerEvent
	if err := json.Unmarshal(out, &list); err == nil {
		return list, nil
	}
	return nil, fmt.Errorf("plugin %q trigger %q returned non-JSON output", manifest.ID, trigger.ID)
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return len(p), nil
	}
	remain := b.limit - b.buf.Len()
	if remain > 0 {
		if len(p) <= remain {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:remain])
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *limitedBuffer) String() string { return b.buf.String() }

var _ io.Writer = (*limitedBuffer)(nil)
