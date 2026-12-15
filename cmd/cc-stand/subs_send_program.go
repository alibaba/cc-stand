package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

// 程序通知调用面（`cc-stand subs send <id> --source ... --request-id ... --stdin --json`）。
//
// 形状与退出码由 docs/peer-handoff-epic.md 的「交接契约·通知面」固定：stdout 只写
// 信封 JSON（键序 request_id, delivery_id, status, error_code），诊断只写
// stderr，exit 0 仅覆盖 accepted / pending_approval / sent。没有这些新 flag
// 的 `subs send <id> <text…>` 完全走原本人控制路径，行为与升级前一致。

// programNotifyFlagName 返回选项名（去掉前导横线，截断 `=value`）。
func programNotifyFlagName(arg string) string {
	if len(arg) < 2 || arg[0] != '-' {
		return ""
	}
	name := strings.TrimLeft(arg, "-")
	if index := strings.IndexByte(name, '='); index >= 0 {
		name = name[:index]
	}
	return name
}

// programNotifyInvocation 判定是否进入程序通知模式：只要出现本批新增的专用
// flag 就按契约解析。旧用法不含这些 flag，因此判定不会改变既有行为。
func programNotifyInvocation(args []string) bool {
	for _, arg := range args {
		switch programNotifyFlagName(arg) {
		case "source", "request-id", "stdin", "json":
			return true
		}
	}
	return false
}

type programSendArgs struct {
	configPath string
	subID      string
	// source 与 requestID 在解析处就裁剪过：服务端裁剪后才校验、回显并把它们
	// 算进去重键（bridge/program_notify.go 的 SubmitProgramNotification、
	// bridge/store_program_notify.go 的 programNotificationDedupKey）。CLI 若不
	// 同源裁剪，本地 invalid 路径回显的 request_id 就会和去重键里的值不是同一个串。
	source    string
	requestID string
	stdin     bool
	// jsonOff 记录 --json=false / --json=0 这类显式关闭。程序模式的 stdout 恒为
	// 信封 JSON，显式关闭是自相矛盾的调用，按 invalid_request 拒绝（见
	// runSubsSendProgram 的校验分支），不静默当成 true。
	jsonOff  bool
	parseErr string
}

// parseProgramSendArgs 手写解析而不复用 flag 包：契约要求 flag 可出现在订阅
// ID 之前或之后、正文只从 stdin 读取、未知选项与缺参一律回报 invalid_request
// 而不是让 CLI 自身以用法错误退出（那样调用方拿不到机器结果）。
func parseProgramSendArgs(args []string) programSendArgs {
	parsed := programSendArgs{configPath: dingconfig.DefaultPath()}
	setValue := func(name, value string) {
		switch name {
		case "config":
			parsed.configPath = value
		case "source":
			parsed.source = strings.TrimSpace(value)
		case "request-id":
			parsed.requestID = strings.TrimSpace(value)
		}
	}
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			for _, rest := range args[index+1:] {
				if parsed.subID == "" {
					parsed.subID = rest
					continue
				}
				parsed.parseErr = fmt.Sprintf("意外的位置参数 %q：程序通知的正文只从 stdin 读取", rest)
			}
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			if parsed.subID == "" {
				parsed.subID = arg
				continue
			}
			parsed.parseErr = fmt.Sprintf("意外的位置参数 %q：程序通知的正文只从 stdin 读取", arg)
			continue
		}
		name := programNotifyFlagName(arg)
		value, hasValue := "", false
		if index := strings.IndexByte(arg, '='); index >= 0 {
			value, hasValue = arg[index+1:], true
		}
		switch name {
		case "config", "source", "request-id":
			if !hasValue {
				if index+1 >= len(args) {
					parsed.parseErr = fmt.Sprintf("选项缺少取值：%s", arg)
					return parsed
				}
				index++
				value = args[index]
			}
			setValue(name, value)
		case "stdin", "json":
			// 程序模式的 stdout 恒为 JSON 信封（交接契约·通知面的信封键序），--json 只是
			// 显式确认，不是可关闭的开关：--json 与 --json=true 等价，--json=false
			// 记为 jsonOff 交给 runSubsSendProgram 拒绝，口径与 --stdin=false 一致。
			// 非布尔字面量（--json=xx）仍是「选项取值非法」。
			flagValue := true
			if hasValue {
				parsedValue, err := strconv.ParseBool(value)
				if err != nil {
					parsed.parseErr = fmt.Sprintf("选项取值非法：%s", arg)
					return parsed
				}
				flagValue = parsedValue
			}
			if name == "stdin" {
				parsed.stdin = flagValue
			} else {
				parsed.jsonOff = !flagValue
			}
		default:
			parsed.parseErr = fmt.Sprintf("未知选项：%s", arg)
			return parsed
		}
	}
	return parsed
}

// runSubsSendProgram 执行一次程序通知调用，返回进程退出码。
func runSubsSendProgram(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	parsed := parseProgramSendArgs(args)
	invalid := func(reason string) int {
		return emitProgramNotify(stdout, stderr, bridge.ProgramNotifyEnvelope{
			RequestID: programNotifyOptionalString(parsed.requestID),
			ErrorCode: programNotifyString(bridge.ProgramNotifyCodeInvalidRequest),
		}, reason)
	}
	switch {
	case parsed.parseErr != "":
		return invalid(parsed.parseErr)
	case parsed.subID == "":
		return invalid("缺少目标订阅 ID")
	case parsed.source == "":
		return invalid("缺少 --source")
	case parsed.requestID == "":
		// 值已在解析处裁剪，所以 --request-id "   " 也落在这里：按「缺少参数」
		// 拒绝，而不是回显一个带空白的 request_id。
		return invalid("缺少 --request-id")
	case !parsed.stdin:
		return invalid("程序通知的正文只从 stdin 读取：请加 --stdin")
	case parsed.jsonOff:
		return invalid("程序通知的 stdout 恒为 JSON 信封：--json 只能省略或写 --json=true，不接受显式关闭")
	}
	// Agent 执行路径收口：Execution 环境内的调用一律按 not_authorized 拒绝。
	// 判据复用 handoff_id.go 与 context_file.go 已经在用的那一条——detach 派发
	// 注入的 CC_STAND_EXEC_ID（bridge/engine.go 的 ExecIDEnv 常量，
	// cmd/cc-stand/action.go 拼装）。放在参数校验之后、读 stdin 与任何网络调用
	// 之前，所以拒绝时既零外发，也不依赖服务端是否可达。
	//
	// 界限必须写清：这不是防任意本机代码的安全边界。本机任何普通进程仍可调用
	// 这个入口，Execution 里的进程也能清掉这个环境变量再调；服务端只按回环
	// 判据放行（bridge/program_notify_api.go）。这条分支只关掉 Agent 执行路径
	// 这条最容易误触的通道——AGENTS.md 规定 execution agent 只能返回结果，而
	// 对 send_policy=auto/always 的订阅这个入口会真实外发。
	if strings.TrimSpace(os.Getenv(bridge.ExecIDEnv)) != "" {
		return emitProgramNotify(stdout, stderr, bridge.ProgramNotifyEnvelope{
			RequestID: programNotifyOptionalString(parsed.requestID),
			ErrorCode: programNotifyString(bridge.ProgramNotifyCodeNotAuthorized),
		}, "在 Execution 环境内，程序通知只接受本机普通进程")
	}
	body, err := readNormalizedStdin(io.LimitReader(stdin, bridge.ProgramNotifyMaxBodyBytes+1))
	if err != nil {
		return invalid("读取 stdin 失败：" + err.Error())
	}
	if len(body) > bridge.ProgramNotifyMaxBodyBytes || strings.TrimSpace(string(body)) == "" {
		return invalid(fmt.Sprintf("正文必须包含 1 到 %d 字节", bridge.ProgramNotifyMaxBodyBytes))
	}

	response, err := programNotifyPost(parsed.configPath, "/api/internal/program-notify", bridge.ProgramNotifyRequest{
		Source:         parsed.source,
		SubscriptionID: parsed.subID,
		RequestID:      parsed.requestID,
		Body:           string(body),
	})
	if err != nil {
		// 内部异常：stdout 为空、退出非 0、stderr 说明原因（交接契约·通知面的
		// internal_error 形状）。
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if response.Status < 200 || response.Status >= 300 {
		fmt.Fprintln(stderr, "error:", response.apiError())
		return 1
	}
	var reply struct {
		bridge.ProgramNotifyEnvelope
		Diagnostics string `json:"diagnostics,omitempty"`
	}
	if err := json.Unmarshal(response.Body, &reply); err != nil {
		fmt.Fprintln(stderr, "error: 无法解析服务端结果：", err)
		return 1
	}
	return emitProgramNotify(stdout, stderr, reply.ProgramNotifyEnvelope, reply.Diagnostics)
}

// programNotifyPost uses the trusted local notification API without borrowing
// owner-control or Proxy capabilities. Subscription rules still apply.
func programNotifyPost(configPath, path string, body any) (apiResponse, error) {
	addr := serverBaseAddr(configPath)
	data, err := json.Marshal(body)
	if err != nil {
		return apiResponse{}, fmt.Errorf("marshal request body: %w", err)
	}
	req, err := http.NewRequest(http.MethodPost, internalURL(addr, path), bytes.NewReader(data))
	if err != nil {
		return apiResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := apiHTTPClient.Do(req)
	if err != nil {
		return apiResponse{}, fmt.Errorf("cannot reach cc-stand server at %s: %w\nstart it headless with: cc-stand server --no-browser", addr, err)
	}
	defer resp.Body.Close()
	responseBody, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return apiResponse{}, fmt.Errorf("read response body: %w", readErr)
	}
	return apiResponse{Status: resp.StatusCode, Header: resp.Header, Body: responseBody}, nil
}

// emitProgramNotify 写机器结果与诊断，返回退出码。成功态只有三种：其余
// （failed / unknown / 未受理）一律非 0，且 stdout 里仍是完整信封。
func emitProgramNotify(stdout, stderr io.Writer, envelope bridge.ProgramNotifyEnvelope, diagnostics string) int {
	return emitProgramNotifyWith(stdout, stderr, envelope, diagnostics, json.Marshal)
}

// emitProgramNotifyWith 是 emitProgramNotify 的可注入形态。编码器作为参数传入
// 而不是包级变量：包级可变状态一旦被测试改写，同包其它用例并行时就是 data race。
//
// 信封编码失败时按「交接契约·通知面」的 internal_error 形状收尾——stdout 保持
// 为空、退出非 0、stderr 说明原因，不新造错误码。绝不允许「空 stdout + exit 0」：调用方把
// 退出码 0 读成一次已受理的通知，却连机器结果都没拿到，比明确失败更糟。两条路径
// 都保持原有顺序：先机器结果、后诊断（两个流合到同一日志时读起来仍是信封在前）。
func emitProgramNotifyWith(stdout, stderr io.Writer, envelope bridge.ProgramNotifyEnvelope, diagnostics string, marshal func(any) ([]byte, error)) int {
	writeDiagnostics := func() {
		if strings.TrimSpace(diagnostics) != "" {
			fmt.Fprintln(stderr, diagnostics)
		}
	}
	data, err := marshal(envelope)
	if err != nil {
		writeDiagnostics()
		fmt.Fprintln(stderr, "error: 无法编码通知结果信封：", err)
		return 1
	}
	fmt.Fprintln(stdout, string(data))
	writeDiagnostics()
	if envelope.Status != nil {
		switch *envelope.Status {
		case bridge.ProgramNotifyStatusAccepted, bridge.ProgramNotifyStatusPendingApprove, bridge.ProgramNotifyStatusSent:
			return 0
		}
	}
	return 1
}

func programNotifyString(value string) *string {
	v := value
	return &v
}

// programNotifyOptionalString 只在有值时回显 request_id；invalid_request 允许为 null。
// 入参来自 parseProgramSendArgs，已按服务端口径裁剪，因此回显值与去重键里的
// request_id 是同一个串；这里只负责把空值映射成 null。
func programNotifyOptionalString(value string) *string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return programNotifyString(value)
}
