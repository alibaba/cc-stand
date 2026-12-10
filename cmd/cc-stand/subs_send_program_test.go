package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

// 程序通知 CLI 的验收夹具（批次 C ⑨⑩）。期望值取自
// docs/peer-handoff-epic.md 交接契约·通知面：stdout 只写信封 JSON（键序固定），
// 诊断只写 stderr，exit 0 只覆盖 accepted / pending_approval / sent。

// programNotifyStub 是假服务端：记录收到的路径、请求头与请求体，按给定信封作答。
type programNotifyStub struct {
	mu       sync.Mutex
	calls    int
	path     string
	header   http.Header
	request  bridge.ProgramNotifyRequest
	envelope bridge.ProgramNotifyEnvelope
	status   int
}

func startProgramNotifyStub(t *testing.T, envelope bridge.ProgramNotifyEnvelope, status int) (*httptest.Server, *programNotifyStub) {
	t.Helper()
	stub := &programNotifyStub{envelope: envelope, status: status}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		stub.mu.Lock()
		stub.calls++
		stub.path = r.URL.Path
		stub.header = r.Header.Clone()
		_ = json.Unmarshal(raw, &stub.request)
		stub.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if status < 200 || status >= 300 {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"服务端内部故障"}`))
			return
		}
		data, err := json.Marshal(envelope)
		if err != nil {
			t.Errorf("marshal envelope: %v", err)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)
	return server, stub
}

func (s *programNotifyStub) snapshot() (int, string, bridge.ProgramNotifyRequest, http.Header) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls, s.path, s.request, s.header
}

func programNotifyTestEnvelope(status, deliveryID string) bridge.ProgramNotifyEnvelope {
	return bridge.ProgramNotifyEnvelope{
		RequestID:  programNotifyString("req-cli"),
		DeliveryID: programNotifyString(deliveryID),
		Status:     programNotifyString(status),
	}
}

// ⑨ 正文只从 stdin 读取：换行原样保留，正文里的 --source / --json / --request-id
// 都是正文；flag 出现在订阅 ID 之前或之后等价。
func TestProgramNotifyCLIBodyComesOnlyFromStdin(t *testing.T) {
	resetContextFileEnv(t)
	server, stub := startProgramNotifyStub(t, programNotifyTestEnvelope(bridge.ProgramNotifyStatusSent, "notify-cli-1"), http.StatusOK)
	t.Setenv(serverAddrEnv, server.URL)

	const body = "第一行\n--source 别的来源\n--json\n--request-id 别人的请求号\n最后一行\n"

	cases := []struct {
		name string
		args []string
	}{
		{
			name: "flag 在订阅 ID 之后",
			args: []string{"sub-1", "--source", "task-intake", "--request-id", "req-cli", "--stdin", "--json"},
		},
		{
			name: "flag 在订阅 ID 之前",
			args: []string{"--source", "task-intake", "--stdin", "--request-id", "req-cli", "--json", "sub-1"},
		},
		{
			name: "取值用等号形式",
			args: []string{"sub-1", "--source=task-intake", "--request-id=req-cli", "--stdin", "--json"},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runSubsSendProgram(testCase.args, strings.NewReader(body), &stdout, &stderr)
			if code != 0 {
				t.Fatalf("exit = %d, want 0（stderr=%q）", code, stderr.String())
			}
			_, path, request, _ := stub.snapshot()
			if path != "/api/internal/program-notify" {
				t.Fatalf("path = %q", path)
			}
			if request.Body != body {
				t.Fatalf("正文必须原样读自 stdin（含换行与 --xxx 字面量）：\n got %q\nwant %q", request.Body, body)
			}
			if request.Source != "task-intake" || request.RequestID != "req-cli" || request.SubscriptionID != "sub-1" {
				t.Fatalf("请求参数错误：%+v", request)
			}
			if stderr.Len() != 0 {
				t.Fatalf("无诊断时 stderr 必须为空：%q", stderr.String())
			}
		})
	}
}

// 结果契约：stdout 恰好一行机器信封（键序 request_id, delivery_id, status,
// error_code），exit 0 只覆盖前三种状态。
func TestProgramNotifyCLIExitCodesAndStdoutShape(t *testing.T) {
	resetContextFileEnv(t)
	cases := []struct {
		name       string
		envelope   bridge.ProgramNotifyEnvelope
		wantExit   int
		wantStdout string
	}{
		{
			name:       "accepted",
			envelope:   programNotifyTestEnvelope(bridge.ProgramNotifyStatusAccepted, "notify-cli-a"),
			wantExit:   0,
			wantStdout: `{"request_id":"req-cli","delivery_id":"notify-cli-a","status":"accepted"}`,
		},
		{
			name:       "pending_approval",
			envelope:   programNotifyTestEnvelope(bridge.ProgramNotifyStatusPendingApprove, "notify-cli-p"),
			wantExit:   0,
			wantStdout: `{"request_id":"req-cli","delivery_id":"notify-cli-p","status":"pending_approval"}`,
		},
		{
			name:       "sent",
			envelope:   programNotifyTestEnvelope(bridge.ProgramNotifyStatusSent, "notify-cli-s"),
			wantExit:   0,
			wantStdout: `{"request_id":"req-cli","delivery_id":"notify-cli-s","status":"sent"}`,
		},
		{
			name:       "failed",
			envelope:   programNotifyTestEnvelope(bridge.ProgramNotifyStatusFailed, "notify-cli-f"),
			wantExit:   1,
			wantStdout: `{"request_id":"req-cli","delivery_id":"notify-cli-f","status":"failed"}`,
		},
		{
			name: "unknown",
			envelope: bridge.ProgramNotifyEnvelope{
				RequestID:  programNotifyString("req-cli"),
				DeliveryID: programNotifyString("notify-cli-u"),
				Status:     programNotifyString(bridge.ProgramNotifyStatusUnknown),
				ErrorCode:  programNotifyString(bridge.ProgramNotifyCodeUnknownResult),
			},
			wantExit:   1,
			wantStdout: `{"request_id":"req-cli","delivery_id":"notify-cli-u","status":"unknown","error_code":"unknown_result"}`,
		},
		{
			name: "未受理（not_found）",
			envelope: bridge.ProgramNotifyEnvelope{
				RequestID: programNotifyString("req-cli"),
				ErrorCode: programNotifyString(bridge.ProgramNotifyCodeNotFound),
			},
			wantExit:   1,
			wantStdout: `{"request_id":"req-cli","delivery_id":null,"status":null,"error_code":"not_found"}`,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			server, _ := startProgramNotifyStub(t, testCase.envelope, http.StatusOK)
			t.Setenv(serverAddrEnv, server.URL)
			var stdout, stderr bytes.Buffer
			code := runSubsSendProgram([]string{"sub-1", "--source", "task-intake", "--request-id", "req-cli", "--stdin"}, strings.NewReader("正文"), &stdout, &stderr)
			if code != testCase.wantExit {
				t.Fatalf("exit = %d, want %d（stdout=%q stderr=%q）", code, testCase.wantExit, stdout.String(), stderr.String())
			}
			got := strings.TrimRight(stdout.String(), "\n")
			if got != testCase.wantStdout {
				t.Fatalf("stdout =\n %s\nwant\n %s", got, testCase.wantStdout)
			}
			if strings.Count(stdout.String(), "\n") != 1 {
				t.Fatalf("stdout 只允许一行机器结果：%q", stdout.String())
			}
		})
	}
}

// 服务端故障与传输故障都按交接契约·通知面的 internal_error 形状处理：stdout 为
// 空、退出非 0、stderr 说明原因；不得发明枚举之外的第 8 个错误码。
func TestProgramNotifyCLIInternalErrorKeepsStdoutEmpty(t *testing.T) {
	resetContextFileEnv(t)
	t.Run("服务端 5xx", func(t *testing.T) {
		server, _ := startProgramNotifyStub(t, bridge.ProgramNotifyEnvelope{}, http.StatusInternalServerError)
		t.Setenv(serverAddrEnv, server.URL)
		var stdout, stderr bytes.Buffer
		code := runSubsSendProgram([]string{"sub-1", "--source", "task-intake", "--request-id", "req-cli", "--stdin"}, strings.NewReader("正文"), &stdout, &stderr)
		if code == 0 {
			t.Fatal("内部错误必须退出非 0")
		}
		if stdout.Len() != 0 {
			t.Fatalf("内部错误的 stdout 必须为空，got %q", stdout.String())
		}
		if !strings.Contains(stderr.String(), "error:") {
			t.Fatalf("stderr 必须说明原因，got %q", stderr.String())
		}
	})
	t.Run("服务不可达", func(t *testing.T) {
		server, _ := startProgramNotifyStub(t, bridge.ProgramNotifyEnvelope{}, http.StatusOK)
		addr := server.URL
		server.Close()
		t.Setenv(serverAddrEnv, addr)
		var stdout, stderr bytes.Buffer
		code := runSubsSendProgram([]string{"sub-1", "--source", "task-intake", "--request-id", "req-cli", "--stdin"}, strings.NewReader("正文"), &stdout, &stderr)
		if code == 0 || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("不可达时必须 stdout 空、stderr 有说明、退出非 0：code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
	})
}

// 本地校验失败仍是机器可读的 invalid_request 信封（退出非 0），而不是 CLI
// 用法错误；且一次都不应打到服务端。
func TestProgramNotifyCLILocalValidationStaysMachineReadable(t *testing.T) {
	resetContextFileEnv(t)
	server, stub := startProgramNotifyStub(t, programNotifyTestEnvelope(bridge.ProgramNotifyStatusSent, "notify-cli-x"), http.StatusOK)
	t.Setenv(serverAddrEnv, server.URL)

	cases := []struct {
		name  string
		args  []string
		stdin string
	}{
		{name: "缺 --stdin", args: []string{"sub-1", "--source", "task-intake", "--request-id", "req-cli"}, stdin: "正文"},
		{name: "缺 --source", args: []string{"sub-1", "--request-id", "req-cli", "--stdin"}, stdin: "正文"},
		{name: "缺 --request-id", args: []string{"sub-1", "--source", "task-intake", "--stdin"}, stdin: "正文"},
		{name: "缺订阅 ID", args: []string{"--source", "task-intake", "--request-id", "req-cli", "--stdin"}, stdin: "正文"},
		{name: "未知选项", args: []string{"sub-1", "--source", "task-intake", "--request-id", "req-cli", "--stdin", "--bogus"}, stdin: "正文"},
		{name: "选项缺取值", args: []string{"sub-1", "--source"}, stdin: "正文"},
		{name: "正文位置参数", args: []string{"sub-1", "直接写正文", "--source", "task-intake", "--request-id", "req-cli", "--stdin"}, stdin: "正文"},
		{name: "空正文", args: []string{"sub-1", "--source", "task-intake", "--request-id", "req-cli", "--stdin"}, stdin: "  \n "},
		{name: "超长正文", args: []string{"sub-1", "--source", "task-intake", "--request-id", "req-cli", "--stdin"}, stdin: strings.Repeat("x", bridge.ProgramNotifyMaxBodyBytes+1)},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runSubsSendProgram(testCase.args, strings.NewReader(testCase.stdin), &stdout, &stderr)
			if code == 0 {
				t.Fatal("非法调用必须退出非 0")
			}
			var envelope bridge.ProgramNotifyEnvelope
			if err := json.Unmarshal([]byte(strings.TrimSpace(stdout.String())), &envelope); err != nil {
				t.Fatalf("stdout 必须是机器信封：%q（%v）", stdout.String(), err)
			}
			if envelope.ErrorCode == nil || *envelope.ErrorCode != bridge.ProgramNotifyCodeInvalidRequest {
				t.Fatalf("error_code = %v, want invalid_request", envelope.ErrorCode)
			}
			if envelope.DeliveryID != nil || envelope.Status != nil {
				t.Fatalf("未受理结果的 delivery_id/status 必须为 null：%+v", envelope)
			}
			if strings.TrimSpace(stderr.String()) == "" {
				t.Fatal("诊断必须写 stderr")
			}
		})
	}
	if calls, _, _, _ := stub.snapshot(); calls != 0 {
		t.Fatalf("本地就能拒绝的调用不得打服务端，calls = %d", calls)
	}
}

// 程序通知的授权面是 cc-stand 配置：调用不携带环境里的 owner control token，
// 也不携带 Proxy Turn capability（借用它们会把「配置没授权」掩盖成一次成功调用）。
// 对照组证明该环境下普通控制面调用确实会带上 owner 权威。
func TestProgramNotifyCLICarriesNoAmbientAuthority(t *testing.T) {
	resetContextFileEnv(t)
	// 隐式 Turn capability 是包级全局，会跨用例残留；对照组依赖「没有它」才能
	// 走到 owner token 分支，所以先固定住。
	resetMissionTestCapability(t)
	server, stub := startProgramNotifyStub(t, programNotifyTestEnvelope(bridge.ProgramNotifyStatusSent, "notify-cli-auth"), http.StatusOK)
	t.Setenv(serverAddrEnv, server.URL)
	t.Setenv(bridge.OwnerControlTokenEnv, strings.Repeat("a", 64))
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "cap-notify-test")
	t.Setenv(bridge.ProxySubscriptionEnv, "sub-source")
	implicitTurnCapability.Lock()
	implicitTurnCapability.value = "cap-implicit-notify"
	implicitTurnCapability.Unlock()

	var stdout, stderr bytes.Buffer
	code := runSubsSendProgram([]string{"sub-1", "--source", "task-intake", "--request-id", "req-cli", "--stdin"}, strings.NewReader("正文"), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, want 0（stderr=%q）", code, stderr.String())
	}
	_, _, _, header := stub.snapshot()
	if got := header.Get(bridge.OwnerControlTokenHeader); got != "" {
		t.Fatalf("程序通知不得携带 owner control token，got %q", got)
	}
	if got := header.Get(bridge.ProxyTurnCapabilityHeader); got != "" {
		t.Fatalf("程序通知不得携带 Turn capability，got %q", got)
	}

	// 对照：同一环境下普通控制面调用带 owner 权威，证明上面的否定断言不是空的。
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "")
	implicitTurnCapability.Lock()
	implicitTurnCapability.value = ""
	implicitTurnCapability.Unlock()
	if err := apiPost(dingconfigTestPath(t), "/api/subscriptions/sub-1/send", map[string]string{"content": "对照"}, nil); err != nil {
		t.Fatalf("对照调用失败: %v", err)
	}
	_, _, _, contrastHeader := stub.snapshot()
	if got := contrastHeader.Get(bridge.OwnerControlTokenHeader); got != strings.Repeat("a", 64) {
		t.Fatalf("对照调用应携带 owner control token，got %q", got)
	}
}

// ⑩ 不含新 flag 的 `subs send <id> <text…>` 保持原本人控制路径：判定不进入
// 程序通知模式，且请求仍打到 /api/subscriptions/<id>/send。行为与升级前一致。
func TestSubsSendLegacyShapeStaysOnManualControlRoute(t *testing.T) {
	resetContextFileEnv(t)
	for _, legacy := range [][]string{
		{},
		{"sub-1"},
		{"sub-1", "你好"},
		{"sub-1", "你好", "世界"},
		{"--config", "/tmp/cc-stand-legacy.yaml", "sub-1", "你好"},
		{"sub-1", "--json-body"},
		{"sub-1", "--source-name"},
	} {
		if programNotifyInvocation(legacy) {
			t.Fatalf("旧用法不得进入程序通知模式：%v", legacy)
		}
	}
	for _, program := range [][]string{
		{"sub-1", "--source", "task-intake"},
		{"--request-id", "req-cli", "sub-1"},
		{"sub-1", "--stdin"},
		{"sub-1", "--json"},
	} {
		if !programNotifyInvocation(program) {
			t.Fatalf("含新 flag 的调用必须进入程序通知模式：%v", program)
		}
	}

	server, stub := startProgramNotifyStub(t, bridge.ProgramNotifyEnvelope{}, http.StatusOK)
	t.Setenv(serverAddrEnv, server.URL)
	out := captureStdout(t, func() {
		subsText([]string{"sub-1", "你好", "世界"}, "send", "sent")
	})
	if !strings.Contains(out, "sub-1: sent") {
		t.Fatalf("旧路径输出 = %q", out)
	}
	calls, path, request, _ := stub.snapshot()
	if calls != 1 {
		t.Fatalf("旧路径必须打到服务端一次，calls = %d", calls)
	}
	if path != "/api/subscriptions/sub-1/send" {
		t.Fatalf("旧路径必须保持原路由，got %q", path)
	}
	if request.Source != "" || request.RequestID != "" || request.Body != "" {
		t.Fatalf("旧路径不得携带程序通知字段：%+v", request)
	}
}

func dingconfigTestPath(t *testing.T) string {
	t.Helper()
	path := t.TempDir() + "/config.yaml"
	if err := os.WriteFile(path, []byte("runtime:\n  server_addr: \"127.0.0.1:8420\"\n"), 0o600); err != nil {
		t.Fatalf("写临时配置失败: %v", err)
	}
	return path
}

// 信封编码失败必须按交接契约·通知面的 internal_error 形状收尾：stdout 为空、
// 退出非 0、stderr 说明原因，已有的服务端诊断不得被吞掉。
//
// 改前 emitProgramNotify 写成 `if data, err := json.Marshal(envelope); err == nil`，
// 编码错误被整个丢掉，退出码只看 status：status=sent 的信封编码失败时会得到
// 「空 stdout + exit 0」，调用方把它读成一次已受理的通知。编码器用参数注入而不是
// 包级变量，避免为了构造失败分支去改写包级可变状态（那是并行用例的 data race 源）。
func TestProgramNotifyCLIMarshalFailureNeverExitsZeroWithEmptyStdout(t *testing.T) {
	resetContextFileEnv(t)
	failing := func(any) ([]byte, error) { return nil, errors.New("encoder exploded") }
	statuses := []*string{
		programNotifyString(bridge.ProgramNotifyStatusSent),
		programNotifyString(bridge.ProgramNotifyStatusAccepted),
		programNotifyString(bridge.ProgramNotifyStatusPendingApprove),
		programNotifyString(bridge.ProgramNotifyStatusFailed),
		nil,
	}
	for _, status := range statuses {
		name := "status=null"
		if status != nil {
			name = "status=" + *status
		}
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := emitProgramNotifyWith(&stdout, &stderr, bridge.ProgramNotifyEnvelope{
				RequestID:  programNotifyString("req-cli"),
				DeliveryID: programNotifyString("notify-cli-1"),
				Status:     status,
			}, "服务端诊断", failing)
			if code == 0 {
				t.Fatalf("编码失败必须退出非 0，got 0（stderr=%q）", stderr.String())
			}
			if stdout.Len() != 0 {
				t.Fatalf("编码失败时 stdout 必须为空，got %q", stdout.String())
			}
			if !strings.Contains(stderr.String(), "error:") || !strings.Contains(stderr.String(), "encoder exploded") {
				t.Fatalf("stderr 必须说明编码失败原因，got %q", stderr.String())
			}
			if !strings.Contains(stderr.String(), "服务端诊断") {
				t.Fatalf("编码失败不得吞掉已有诊断，got %q", stderr.String())
			}
		})
	}

	// 非空转自证：同一个注入点在编码器正常时必须把信封写进 stdout，否则上面的
	// 否定断言只是因为「什么都不写」而空转。
	t.Run("编码器正常时仍写完整信封", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := emitProgramNotifyWith(&stdout, &stderr,
			programNotifyTestEnvelope(bridge.ProgramNotifyStatusSent, "notify-cli-ok"), "", json.Marshal)
		if code != 0 {
			t.Fatalf("sent 必须 exit 0，got %d（stderr=%q）", code, stderr.String())
		}
		want := `{"request_id":"req-cli","delivery_id":"notify-cli-ok","status":"sent"}`
		if got := strings.TrimRight(stdout.String(), "\n"); got != want {
			t.Fatalf("stdout =\n %s\nwant\n %s", got, want)
		}
	})
}

// 程序模式的 stdout 恒为 JSON 信封，--json 只是显式确认而不是可关闭的开关：
// --json / --json=true / --json=1 接受，--json=false / --json=0 与 --stdin=false
// 同口径按 invalid_request 拒绝，--json=xx 仍是「选项取值非法」。
//
// 改前 --json=false 被解析后直接丢弃（静默当成 true），而 --stdin=false 会被拒绝，
// 同一类自相矛盾的调用得到两种结果。
func TestProgramNotifyCLIJSONFlagIsConfirmationNotSwitch(t *testing.T) {
	resetContextFileEnv(t)
	base := []string{"sub-1", "--source", "task-intake", "--request-id", "req-cli", "--stdin"}
	wantSent := `{"request_id":"req-cli","delivery_id":"notify-cli-json","status":"sent"}`
	cases := []struct {
		name       string
		args       []string
		wantExit   int
		wantCalls  int
		wantStdout string
		wantStderr string
	}{
		{name: "--json", args: append(append([]string{}, base...), "--json"), wantExit: 0, wantCalls: 1, wantStdout: wantSent},
		{name: "--json=true", args: append(append([]string{}, base...), "--json=true"), wantExit: 0, wantCalls: 1, wantStdout: wantSent},
		{name: "--json=1", args: append(append([]string{}, base...), "--json=1"), wantExit: 0, wantCalls: 1, wantStdout: wantSent},
		{name: "--json=false", args: append(append([]string{}, base...), "--json=false"), wantExit: 1, wantCalls: 0, wantStderr: "恒为 JSON 信封"},
		{name: "--json=0", args: append(append([]string{}, base...), "--json=0"), wantExit: 1, wantCalls: 0, wantStderr: "恒为 JSON 信封"},
		{name: "--json=xx", args: append(append([]string{}, base...), "--json=xx"), wantExit: 1, wantCalls: 0, wantStderr: "选项取值非法"},
		// 对照：显式关闭 --stdin 走同一条 invalid_request 口径。
		{name: "--stdin=false 对照", args: []string{"sub-1", "--source", "task-intake", "--request-id", "req-cli", "--stdin=false", "--json"}, wantExit: 1, wantCalls: 0, wantStderr: "只从 stdin 读取"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			server, stub := startProgramNotifyStub(t, programNotifyTestEnvelope(bridge.ProgramNotifyStatusSent, "notify-cli-json"), http.StatusOK)
			t.Setenv(serverAddrEnv, server.URL)
			var stdout, stderr bytes.Buffer
			code := runSubsSendProgram(testCase.args, strings.NewReader("正文"), &stdout, &stderr)
			if code != testCase.wantExit {
				t.Fatalf("exit = %d, want %d（stdout=%q stderr=%q）", code, testCase.wantExit, stdout.String(), stderr.String())
			}
			var envelope bridge.ProgramNotifyEnvelope
			if err := json.Unmarshal([]byte(strings.TrimSpace(stdout.String())), &envelope); err != nil {
				t.Fatalf("stdout 必须是机器信封（程序模式恒为 JSON）：%q（%v）", stdout.String(), err)
			}
			if testCase.wantExit == 0 {
				if got := strings.TrimRight(stdout.String(), "\n"); got != testCase.wantStdout {
					t.Fatalf("stdout =\n %s\nwant\n %s", got, testCase.wantStdout)
				}
			} else {
				if envelope.ErrorCode == nil || *envelope.ErrorCode != bridge.ProgramNotifyCodeInvalidRequest {
					t.Fatalf("error_code = %v, want invalid_request", envelope.ErrorCode)
				}
				if envelope.Status != nil || envelope.DeliveryID != nil {
					t.Fatalf("未受理结果的 status/delivery_id 必须为 null：%+v", envelope)
				}
				if !strings.Contains(stderr.String(), testCase.wantStderr) {
					t.Fatalf("stderr = %q, want 含 %q", stderr.String(), testCase.wantStderr)
				}
			}
			if calls, _, _, _ := stub.snapshot(); calls != testCase.wantCalls {
				t.Fatalf("服务端调用次数 = %d, want %d", calls, testCase.wantCalls)
			}
		})
	}
}

// programNotifyEchoStub 把收到的 request_id 原样放回信封，用来对比「CLI 本地回显」
// 与「服务端裁剪后回显」是否同一个串。
type programNotifyEchoStub struct {
	mu      sync.Mutex
	calls   int
	request bridge.ProgramNotifyRequest
}

func startProgramNotifyEchoStub(t *testing.T) (*httptest.Server, *programNotifyEchoStub) {
	t.Helper()
	stub := &programNotifyEchoStub{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var request bridge.ProgramNotifyRequest
		_ = json.Unmarshal(raw, &request)
		stub.mu.Lock()
		stub.calls++
		stub.request = request
		stub.mu.Unlock()
		data, err := json.Marshal(bridge.ProgramNotifyEnvelope{
			RequestID:  programNotifyString(request.RequestID),
			DeliveryID: programNotifyString("notify-trim"),
			Status:     programNotifyString(bridge.ProgramNotifyStatusSent),
		})
		if err != nil {
			t.Errorf("marshal envelope: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)
	return server, stub
}

func (s *programNotifyEchoStub) snapshot() (int, bridge.ProgramNotifyRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls, s.request
}

// CLI 回显的 request_id 必须与服务端裁剪后参与去重键的值一致；纯空白的
// --request-id / --source 按「缺少参数」走 invalid_request，而不是回显带空白的原值。
//
// 改前 programNotifyOptionalString 只用 TrimSpace 判空、返回未裁剪的原值，本地
// invalid 路径回显 "  req-pad  "，而服务端（bridge/program_notify.go 的
// SubmitProgramNotification）与去重键（bridge/store_program_notify.go 的
// programNotificationDedupKey）用的是 "req-pad"：同一个请求 ID 在两侧是两个串，
// 对端拿 stdout 做本地对账就会错。去重键算法本身没有改。
func TestProgramNotifyCLIRequestIDEchoMatchesServerTrim(t *testing.T) {
	resetContextFileEnv(t)
	server, stub := startProgramNotifyEchoStub(t)
	t.Setenv(serverAddrEnv, server.URL)
	decode := func(t *testing.T, stdout string) bridge.ProgramNotifyEnvelope {
		t.Helper()
		var envelope bridge.ProgramNotifyEnvelope
		if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &envelope); err != nil {
			t.Fatalf("stdout 必须是机器信封：%q（%v）", stdout, err)
		}
		return envelope
	}
	requestID := func(envelope bridge.ProgramNotifyEnvelope) string {
		if envelope.RequestID == nil {
			return "<null>"
		}
		return *envelope.RequestID
	}

	// 本地 invalid 路径：--stdin=false 在打服务端之前就被拒绝。
	var localOut, localErr bytes.Buffer
	localCode := runSubsSendProgram(
		[]string{"sub-1", "--source", "  task-intake  ", "--request-id", "  req-pad  ", "--stdin=false"},
		strings.NewReader("正文"), &localOut, &localErr)
	if localCode == 0 {
		t.Fatalf("--stdin=false 必须退出非 0（stdout=%q）", localOut.String())
	}
	local := decode(t, localOut.String())
	if local.ErrorCode == nil || *local.ErrorCode != bridge.ProgramNotifyCodeInvalidRequest {
		t.Fatalf("error_code = %v, want invalid_request", local.ErrorCode)
	}
	if got := requestID(local); got != "req-pad" {
		t.Fatalf("本地回显 request_id = %q, want 裁剪后的 %q", got, "req-pad")
	}
	if calls, _ := stub.snapshot(); calls != 0 {
		t.Fatalf("本地拒绝不得打服务端，calls = %d", calls)
	}

	// 服务端路径：请求体与信封回显用的都是同一个裁剪值。
	var remoteOut, remoteErr bytes.Buffer
	remoteCode := runSubsSendProgram(
		[]string{"sub-1", "--source", "  task-intake  ", "--request-id", "  req-pad  ", "--stdin"},
		strings.NewReader("正文"), &remoteOut, &remoteErr)
	if remoteCode != 0 {
		t.Fatalf("exit = %d, want 0（stderr=%q）", remoteCode, remoteErr.String())
	}
	remote := decode(t, remoteOut.String())
	if got := requestID(remote); got != "req-pad" {
		t.Fatalf("服务端回显 request_id = %q, want %q", got, "req-pad")
	}
	if requestID(local) != requestID(remote) {
		t.Fatalf("两侧回显必须一致：local=%q remote=%q", requestID(local), requestID(remote))
	}
	calls, request := stub.snapshot()
	if calls != 1 {
		t.Fatalf("服务端调用次数 = %d, want 1", calls)
	}
	if request.RequestID != "req-pad" || request.Source != "task-intake" || request.SubscriptionID != "sub-1" {
		t.Fatalf("上行请求必须携带裁剪后的值：%+v", request)
	}

	// 纯空白：按「缺少参数」拒绝，不回显带空白的原值。
	blankCases := []struct {
		name          string
		args          []string
		wantStderr    string
		wantRequestID string
	}{
		{
			name:          "--request-id 纯空白",
			args:          []string{"sub-1", "--source", "task-intake", "--request-id", "   ", "--stdin"},
			wantStderr:    "缺少 --request-id",
			wantRequestID: "<null>",
		},
		{
			name:          "--source 纯空白",
			args:          []string{"sub-1", "--source", " \t ", "--request-id", "  req-pad  ", "--stdin"},
			wantStderr:    "缺少 --source",
			wantRequestID: "req-pad",
		},
	}
	for _, testCase := range blankCases {
		t.Run(testCase.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runSubsSendProgram(testCase.args, strings.NewReader("正文"), &stdout, &stderr)
			if code == 0 {
				t.Fatalf("纯空白参数必须退出非 0（stdout=%q）", stdout.String())
			}
			envelope := decode(t, stdout.String())
			if envelope.ErrorCode == nil || *envelope.ErrorCode != bridge.ProgramNotifyCodeInvalidRequest {
				t.Fatalf("error_code = %v, want invalid_request", envelope.ErrorCode)
			}
			if got := requestID(envelope); got != testCase.wantRequestID {
				t.Fatalf("request_id = %q, want %q", got, testCase.wantRequestID)
			}
			if !strings.Contains(stderr.String(), testCase.wantStderr) {
				t.Fatalf("stderr = %q, want 含 %q", stderr.String(), testCase.wantStderr)
			}
		})
	}
	if calls, _ := stub.snapshot(); calls != 1 {
		t.Fatalf("纯空白参数必须在本地拒绝，calls = %d, want 1", calls)
	}
}

// Execution 环境（detach 派发注入的 CC_STAND_EXEC_ID）内的程序通知按
// not_authorized 拒绝：AGENTS.md 规定 execution agent 只能返回结果，而这个入口
// 对 send_policy=auto/always 的订阅会真实外发。拒绝发生在读 stdin 与任何网络
// 调用之前，所以服务端零命中。
//
// 这不是安全边界断言——本机普通进程仍可调用，进程也能清掉该变量再调。用例只
// 固定「Agent 执行路径这条通道关掉」这一条行为，以及未注入时原路径不变。
func TestProgramNotifyCLIRejectsExecutionOriginatedCalls(t *testing.T) {
	resetContextFileEnv(t)
	args := []string{"sub-1", "--source", "task-intake", "--request-id", "  req-exec  ", "--stdin", "--json"}

	t.Run("Execution 环境内 not_authorized 且服务端零命中", func(t *testing.T) {
		server, stub := startProgramNotifyStub(t, programNotifyTestEnvelope(bridge.ProgramNotifyStatusSent, "notify-cli-exec"), http.StatusOK)
		t.Setenv(serverAddrEnv, server.URL)
		t.Setenv(bridge.ExecIDEnv, "exec-1")

		var stdout, stderr bytes.Buffer
		code := runSubsSendProgram(args, strings.NewReader("正文"), &stdout, &stderr)
		if code == 0 {
			t.Fatalf("Execution 环境内必须退出非 0（stdout=%q stderr=%q）", stdout.String(), stderr.String())
		}
		want := `{"request_id":"req-exec","delivery_id":null,"status":null,"error_code":"not_authorized"}`
		if got := strings.TrimRight(stdout.String(), "\n"); got != want {
			t.Fatalf("stdout =\n %s\nwant\n %s", got, want)
		}
		if strings.Count(stdout.String(), "\n") != 1 {
			t.Fatalf("stdout 只允许一行机器结果：%q", stdout.String())
		}
		var envelope bridge.ProgramNotifyEnvelope
		if err := json.Unmarshal([]byte(strings.TrimSpace(stdout.String())), &envelope); err != nil {
			t.Fatalf("stdout 必须是机器信封：%q（%v）", stdout.String(), err)
		}
		if envelope.ErrorCode == nil || *envelope.ErrorCode != bridge.ProgramNotifyCodeNotAuthorized {
			t.Fatalf("error_code = %v, want not_authorized", envelope.ErrorCode)
		}
		if envelope.RequestID == nil || *envelope.RequestID != "req-exec" {
			t.Fatalf("request_id 必须按裁剪口径回显 %q，got %v", "req-exec", envelope.RequestID)
		}
		if envelope.Status != nil || envelope.DeliveryID != nil {
			t.Fatalf("未受理结果的 status/delivery_id 必须为 null：%+v", envelope)
		}
		if !strings.Contains(stderr.String(), "在 Execution 环境内，程序通知只接受本机普通进程") {
			t.Fatalf("stderr = %q, want 含 Execution 诊断", stderr.String())
		}
		if calls, path, _, _ := stub.snapshot(); calls != 0 {
			t.Fatalf("拒绝必须在任何网络调用之前，服务端命中 = %d（path=%q）", calls, path)
		}
	})

	t.Run("未注入该变量时仍走原路径", func(t *testing.T) {
		server, stub := startProgramNotifyStub(t, programNotifyTestEnvelope(bridge.ProgramNotifyStatusSent, "notify-cli-plain"), http.StatusOK)
		t.Setenv(serverAddrEnv, server.URL)
		t.Setenv(bridge.ExecIDEnv, "")

		var stdout, stderr bytes.Buffer
		code := runSubsSendProgram(args, strings.NewReader("正文"), &stdout, &stderr)
		if code != 0 {
			t.Fatalf("exit = %d, want 0（stderr=%q）", code, stderr.String())
		}
		want := `{"request_id":"req-cli","delivery_id":"notify-cli-plain","status":"sent"}`
		if got := strings.TrimRight(stdout.String(), "\n"); got != want {
			t.Fatalf("stdout =\n %s\nwant\n %s", got, want)
		}
		if stderr.Len() != 0 {
			t.Fatalf("无诊断时 stderr 必须为空：%q", stderr.String())
		}
		calls, path, request, _ := stub.snapshot()
		if calls != 1 || path != "/api/internal/program-notify" {
			t.Fatalf("原路径必须打到程序通知入口一次：calls=%d path=%q", calls, path)
		}
		if request.RequestID != "req-exec" || request.Source != "task-intake" || request.SubscriptionID != "sub-1" {
			t.Fatalf("上行请求参数错误：%+v", request)
		}
	})

	// 参数形状错误仍按 invalid_request 回报，不被这条分支改写成 not_authorized：
	// 调用方需要区分「参数写错」和「所在环境不允许」。
	t.Run("Execution 环境内的参数错误仍是 invalid_request", func(t *testing.T) {
		server, stub := startProgramNotifyStub(t, programNotifyTestEnvelope(bridge.ProgramNotifyStatusSent, "notify-cli-exec"), http.StatusOK)
		t.Setenv(serverAddrEnv, server.URL)
		t.Setenv(bridge.ExecIDEnv, "exec-1")

		var stdout, stderr bytes.Buffer
		code := runSubsSendProgram([]string{"sub-1", "--source", "task-intake", "--request-id", "req-exec"}, strings.NewReader("正文"), &stdout, &stderr)
		if code == 0 {
			t.Fatalf("缺 --stdin 必须退出非 0（stdout=%q）", stdout.String())
		}
		var envelope bridge.ProgramNotifyEnvelope
		if err := json.Unmarshal([]byte(strings.TrimSpace(stdout.String())), &envelope); err != nil {
			t.Fatalf("stdout 必须是机器信封：%q（%v）", stdout.String(), err)
		}
		if envelope.ErrorCode == nil || *envelope.ErrorCode != bridge.ProgramNotifyCodeInvalidRequest {
			t.Fatalf("error_code = %v, want invalid_request", envelope.ErrorCode)
		}
		if calls, _, _, _ := stub.snapshot(); calls != 0 {
			t.Fatalf("本地拒绝不得打服务端，calls = %d", calls)
		}
	})
}
