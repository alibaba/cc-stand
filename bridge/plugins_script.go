package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/internal/procgroup"
)

// 脚本触发器：叫一次跑一次，JSON 从 stdin 进、stdout 出，协议见 docs/plugin-heartbeat-design.md。

const (
	defaultPluginScriptTimeout = 10 * time.Second
	maxPluginScriptTimeoutSec  = 30
	maxPluginScriptOutput      = 64 * 1024
	// pluginScriptWaitDelay 是脚本结束或被取消后，最多再等输出管道关闭多久。
	pluginScriptWaitDelay = 2 * time.Second
)

// scriptTriggerSource 为一条 CC 运行一次插件脚本。
type scriptTriggerSource struct {
	plugins *PluginManager
	command []string
}

type scriptTriggerInput struct {
	PluginID    string         `json:"plugin_id"`
	TriggerID   string         `json:"trigger_id"`
	CCID        string         `json:"cc_id"`
	CCCreatedAt string         `json:"cc_created_at"`
	Now         string         `json:"now"`
	Params      map[string]any `json:"params"`
}

type scriptTriggerEvent struct {
	EntityID       string `json:"entity_id"`
	OccurrenceTime string `json:"occurrence_time"`
	Title          string `json:"title"`
	Context        string `json:"context"`
}

func (s *scriptTriggerSource) Check(ctx context.Context, now time.Time, watches []TriggerWatch) ([]TriggerHit, error) {
	var hits []TriggerHit
	for _, w := range watches {
		params := w.Params
		if params == nil {
			params = map[string]any{}
		}
		out, err := runPluginScript(ctx, s.plugins, w.PluginID, s.command, scriptTriggerInput{
			PluginID: w.PluginID, TriggerID: w.TriggerID, CCID: w.CCID,
			CCCreatedAt: w.CreatedAt.Format(time.RFC3339), Now: now.Format(time.RFC3339), Params: params,
		})
		if err != nil {
			return hits, err
		}
		// 指针区分「没有命中」（空数组）和「字段名写错了」（没有这个字段）。
		var resp struct {
			Events *[]scriptTriggerEvent `json:"events"`
		}
		if err := json.Unmarshal(out, &resp); err != nil {
			return hits, &TriggerError{Message: "脚本输出的不是约定的 JSON 格式", Err: err}
		}
		if resp.Events == nil {
			return hits, &TriggerError{Message: "脚本输出缺少 events 字段"}
		}
		for _, ev := range *resp.Events {
			hits = append(hits, TriggerHit{CCID: w.CCID, EntityID: ev.EntityID, Occurrence: ev.OccurrenceTime, Title: ev.Title, Context: ev.Context})
		}
	}
	return hits, nil
}

// pluginScriptTimeout 取触发器声明的时限，没有时取插件的，都没有时用缺省值。
func pluginScriptTimeout(triggerSec, runtimeSec int) time.Duration {
	sec := triggerSec
	if sec <= 0 {
		sec = runtimeSec
	}
	if sec <= 0 {
		return defaultPluginScriptTimeout
	}
	return time.Duration(min(sec, maxPluginScriptTimeoutSec)) * time.Second
}

// runPluginScript 在插件目录里运行一次命令，返回它的 stdout。时限由 ctx 给；超时后结束它启动的所有进程。
// 返回的错误会显示给用户，不带脚本的原始输出。
func runPluginScript(ctx context.Context, pm *PluginManager, pluginID string, command []string, input any) ([]byte, error) {
	pluginDir, dataDir := filepath.Join(pm.rootDir, pluginID), pm.PluginDataDir(pluginID)
	bin, err := resolvePluginCommand(pluginDir, command)
	if err != nil {
		return nil, &TriggerError{Message: "脚本命令不可用", Err: err}
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, &TriggerError{Message: "无法创建插件数据目录", Err: err}
	}
	stdin, err := json.Marshal(input)
	if err != nil {
		return nil, fmt.Errorf("encode plugin script input: %w", err)
	}

	cmd := exec.CommandContext(ctx, bin, command[1:]...)
	cmd.Dir = pluginDir
	cmd.Env = pluginScriptEnv(pluginID, pluginDir, dataDir)
	cmd.Stdin = bytes.NewReader(stdin)
	return runScriptProcess(ctx, cmd)
}

var errScriptOutputLimit = &TriggerError{Message: "脚本输出过长，超过 64 KiB"}

// runScriptProcess 统一管理插件脚本和临时检查的进程组、取消与输出上限。调用方传入受限环境和已设置时限的 CommandContext。
func runScriptProcess(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	stdout := &cappedBuffer{limit: maxPluginScriptOutput}
	cmd.Stdout = stdout
	// WaitDelay 保证有子进程占着输出管道时也会返回。
	procgroup.Prepare(cmd)
	cmd.Cancel = func() error { return procgroup.ForceKill(cmd) }
	cmd.WaitDelay = pluginScriptWaitDelay

	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		// 脚本已经正常退出，只是留下了占着管道的子进程：输出有效，子进程一并结束，不允许常驻。
		if killErr := procgroup.ForceKill(cmd); killErr != nil {
			slog.Warn("script left child processes behind", "error", killErr)
		}
		err = nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return nil, &TriggerError{Message: fmt.Sprintf("脚本执行失败（%s）", exit.ProcessState), Err: err}
	case err != nil:
		return nil, &TriggerError{Message: "脚本无法启动", Err: err}
	case stdout.overflow:
		return nil, errScriptOutputLimit
	}
	return stdout.buf.Bytes(), nil
}

// resolvePluginCommand 返回要执行的程序：插件目录里的相对路径，或者 PATH 里的命令名。
func resolvePluginCommand(pluginDir string, command []string) (string, error) {
	if len(command) == 0 || strings.TrimSpace(command[0]) == "" {
		return "", errors.New("command 不能为空")
	}
	bin := strings.TrimSpace(command[0])
	if filepath.IsAbs(bin) || strings.HasPrefix(bin, "/") {
		return "", errors.New("command 不能用绝对路径，请用插件目录里的相对路径或 PATH 里的命令名")
	}
	if !strings.ContainsAny(bin, `/\`) {
		return bin, nil
	}
	if pluginDir == "" {
		return bin, validateRelativePluginPath(bin)
	}
	return resolveSafeSubpath(pluginDir, bin)
}

// scriptBaseEnv 只传递脚本运行所需的基础环境。
func scriptBaseEnv() []string {
	var env []string
	for _, key := range []string{
		"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "TZ",
		// Windows 上 node、python 等运行所需的系统目录
		"SYSTEMROOT", "WINDIR", "COMSPEC", "PATHEXT", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "TEMP", "TMP",
	} {
		if v := os.Getenv(key); v != "" {
			env = append(env, key+"="+v)
		}
	}
	return env
}

func pluginScriptEnv(pluginID, pluginDir, dataDir string) []string {
	return append(scriptBaseEnv(),
		"CC_STAND_PLUGIN_ID="+pluginID,
		"CC_STAND_PLUGIN_DIR="+pluginDir,
		"CC_STAND_PLUGIN_DATA_DIR="+dataDir,
	)
}

// cappedBuffer 最多留 limit 字节，超出的丢弃并记下来：截断后的内容不能再拿去解析。
type cappedBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if remain := b.limit - b.buf.Len(); len(p) > remain {
		b.overflow = true
		b.buf.Write(p[:remain])
	} else {
		b.buf.Write(p)
	}
	return len(p), nil
}
