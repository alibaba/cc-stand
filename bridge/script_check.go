package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/alibaba/cc-stand/dingconfig"
)

// 只有业务命中时才接收简短的外部说明。等待和检查异常不转发脚本正文。
type scriptCheckResult struct {
	Status     string `json:"status"`
	Baseline   string `json:"baseline,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Message    string `json:"message,omitempty"`
	Diagnostic string `json:"-"` // 只供本人排查，不进入事件和模型输入。
}

var sensitiveDiagnostic = regexp.MustCompile(`(?i)authorization|cookie|password|passwd|secret|token|api[-_ ]?key|credential|bearer|private key|gh[pousr]_|github_pat_|sk-[a-z0-9]|xox[baprs]-|://[^ ]*[@?]|[a-z0-9_+/=-]{32,}`)

func scriptErrorDetail(text string) string {
	lines := strings.Split(strings.TrimSpace(sanitizePromptString(text)), "\n")
	for i, line := range lines {
		if sensitiveDiagnostic.MatchString(line) {
			lines[i] = "[敏感信息已隐藏]"
		}
	}
	return truncatePromptRunes(strings.Join(lines, "\n"), 1024)
}

var scriptBaselinePattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,256}$`)

func scriptBlockDetail(reason string) string {
	switch reason {
	case "missing_tool":
		return "缺少检查所需的工具"
	case "permission_denied":
		return "无权访问检查目标"
	case "not_found":
		return "找不到检查目标"
	case "missing_interpreter":
		return "后台进程无法使用所选脚本解释器"
	case "unavailable":
		return "网络或查询服务暂时不可用"
	case "timeout":
		return "单次检查执行超时"
	case "execution_failed":
		return "检查脚本运行失败"
	case "output_limit":
		return "检查脚本输出超过 64 KiB"
	case "invalid_output":
		return "检查脚本未按约定返回结果"
	default:
		return "无法识别查询结果"
	}
}

func blockedCheck(reason string) scriptCheckResult {
	return scriptCheckResult{Status: "blocked", Reason: reason}
}

// 等到共享脚本槽再计时。固定解释器和参数，独立临时目录不提供权限沙箱。
func runScriptCheck(parent context.Context, script dingconfig.CCScript, baseline string) (scriptCheckResult, error) {
	ctx, cancel := context.WithTimeout(parent, defaultPluginScriptTimeout)
	defer cancel()
	if strings.TrimSpace(script.Code) == "" {
		return blockedCheck("execution_failed"), nil
	}
	var cmd *exec.Cmd
	switch script.Language {
	case "sh":
		cmd = exec.CommandContext(ctx, "sh", "-s")
	case "bash":
		cmd = exec.CommandContext(ctx, "bash", "--noprofile", "--norc", "-s")
	case "python3":
		cmd = exec.CommandContext(ctx, "python3", "-I", "-")
	default:
		return blockedCheck("missing_interpreter"), nil
	}
	dir, err := os.MkdirTemp("", "cc-script-")
	if err != nil {
		return blockedCheck("execution_failed"), nil
	}
	defer func() { _ = os.RemoveAll(dir) }()
	cmd.Dir = dir
	cmd.Env = append(scriptBaseEnv(), "CC_STAND_BASELINE="+baseline)
	cmd.Stdin = strings.NewReader(script.Code)
	stderr := &cappedBuffer{limit: 4096}
	cmd.Stderr = stderr
	out, err := runScriptProcess(ctx, cmd)
	var result scriptCheckResult
	switch {
	case parent.Err() != nil:
		return scriptCheckResult{}, parent.Err()
	case ctx.Err() != nil:
		result = blockedCheck("timeout")
	case err == nil:
		result = parseScriptCheck(out, baseline)
	case err == errScriptOutputLimit:
		result = blockedCheck("output_limit")
	case cmd.Process == nil:
		return blockedCheck("missing_interpreter"), nil
	default:
		result = blockedCheck("execution_failed")
		if cmd.ProcessState != nil {
			result.Diagnostic = cmd.ProcessState.String()
		}
	}
	if stderr.buf.Len() > 0 && (result.Status == "blocked" || result.Status == "auth_required") {
		result.Diagnostic = scriptErrorDetail(result.Diagnostic + "\n" + stderr.buf.String())
	}
	return result, nil
}

func parseScriptCheck(out []byte, baseline string) scriptCheckResult {
	var r scriptCheckResult
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.DisallowUnknownFields()
	if dec.Decode(&r) != nil || dec.Decode(new(any)) != io.EOF {
		return blockedCheck("invalid_output")
	}
	if r.Baseline != "" && !scriptBaselinePattern.MatchString(r.Baseline) {
		return blockedCheck("invalid_output")
	}
	switch r.Status {
	case "waiting":
		if baseline != "" && r.Baseline != "" && baseline != r.Baseline {
			return blockedCheck("invalid_output")
		}
		if baseline != "" {
			return scriptCheckResult{Status: r.Status}
		}
		return scriptCheckResult{Status: r.Status, Baseline: r.Baseline}
	case "succeeded", "failed":
		message := truncatePromptRunes(strings.TrimSpace(sanitizePromptString(r.Message)), 256)
		return scriptCheckResult{Status: r.Status, Baseline: r.Baseline, Message: message}
	case "auth_required":
		return scriptCheckResult{Status: r.Status, Diagnostic: scriptErrorDetail(r.Message)}
	case "blocked":
		switch r.Reason {
		case "missing_tool", "permission_denied", "not_found", "unavailable", "timeout":
		default:
			r.Reason = "unrecognized"
		}
		return scriptCheckResult{Status: r.Status, Reason: r.Reason, Diagnostic: scriptErrorDetail(r.Message)}
	default:
		return blockedCheck("invalid_output")
	}
}
