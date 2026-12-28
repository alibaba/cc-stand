package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

func TestUICommandDispatch(t *testing.T) {
	if arg := os.Getenv("CC_STAND_TEST_UI_COMMAND"); arg != "" {
		os.Args = []string{"cc-stand", "ui"}
		if arg != "terminal" {
			os.Args = append(os.Args, arg)
		}
		main()
		return
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "terminal preflight", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	t.Setenv(serverAddrEnv, server.Listener.Addr().String())
	for arg, want := range map[string]string{"--help": "ui <操作>", "catalog": "createSurface", "terminal": "terminal preflight"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestUICommandDispatch$")
		cmd.Env = append(os.Environ(), "CC_STAND_TEST_UI_COMMAND="+arg)
		output, err := cmd.CombinedOutput()
		if (err != nil) != (arg == "terminal") || !strings.Contains(string(output), want) {
			t.Errorf("ui %s: %v, %s", arg, err, output)
		}
	}
}

func TestUIReadOwnerCredential(t *testing.T) {
	resetMissionTestCapability(t)
	token := strings.Repeat("a", 32)
	t.Setenv(bridge.OwnerControlTokenEnv, token)
	t.Setenv(bridge.ExecIDEnv, "")
	t.Setenv(bridge.ProxySubscriptionEnv, "")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ui/surfaces" {
			t.Errorf("不应跟随跳转到 %s", r.URL.Path)
			return
		}
		want := token
		if r.Header.Get(bridge.ProxyTurnCapabilityHeader) != "" {
			want = ""
		}
		if r.Header.Get(bridge.OwnerControlTokenHeader) != want {
			t.Error("界面读取未按调用者区分本人凭据")
		}
		if r.URL.Query().Get("instance_id") == "redirect" {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		_, _ = fmt.Fprintln(w, `{"surfaces":[]}`)
	}))
	defer server.Close()
	t.Setenv(serverAddrEnv, server.URL)
	var out bytes.Buffer
	for _, args := range [][]string{{"list", "--stand-id", "owner"}, {"get", "--instance-id", "s1"}} {
		if err := runUI(args, nil, &out); err != nil {
			t.Fatal(err)
		}
	}
	if err := runUI([]string{"get", "--instance-id", "redirect"}, nil, &out); apiRequestStatus(err) != http.StatusFound {
		t.Fatalf("跳转应被拒绝，实际 %v", err)
	}
	t.Setenv(bridge.ProxySubscriptionEnv, "sub")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "turn")
	if err := runUI([]string{"list"}, nil, &out); err != nil {
		t.Fatal(err)
	}
}

func TestUIFormCLI(t *testing.T) {
	resetMissionTestCapability(t)
	t.Setenv(bridge.ExecIDEnv, "")
	t.Setenv(bridge.ProxySubscriptionEnv, "")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "")
	calls := make(chan bridge.UIEmitRequest, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req bridge.UIEmitRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		calls <- req
		_, _ = fmt.Fprintln(w, `{"accepted":true,"instance_id":"S1","version":1}`)
	}))
	defer server.Close()
	t.Setenv(serverAddrEnv, server.URL)
	var out bytes.Buffer
	create := `{"version":"1.0","createSurface":{"surfaceId":"signup","sendDataModel":true}}`
	update := `{"version":"1.0","updateDataModel":{"surfaceId":"signup","value":{}}}`
	err := runUI([]string{"emit", "--stand-id", "test", "--summary", "登记", "--submit-actions", "submit, decline", "--stdin"},
		strings.NewReader(create+"\n"+update), &out)
	if err != nil {
		t.Fatal(err)
	}
	first, second := <-calls, <-calls
	if first.OperationID == "" || second.OperationID == "" || first.OperationID == second.OperationID ||
		first.StandID != "test" || second.StandID != "" || second.InstanceID != "S1" || second.Version != 1 {
		t.Fatalf("未按创建回执更新同一实例：%+v -> %+v", first, second)
	}
	if !slices.Equal(first.SubmitActions, []string{"submit", "decline"}) || second.SubmitActions != nil ||
		string(first.Message) != create || string(second.Message) != update {
		t.Fatal("结束动作应仅在创建请求中声明，保留原始协议消息")
	}
}

func TestUIEmitStreamCLI(t *testing.T) {
	resetMissionTestCapability(t)
	t.Setenv(bridge.ExecIDEnv, "")
	t.Setenv(bridge.ProxySubscriptionEnv, "group~cc:review")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "test-capability")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(bridge.ProxyTurnCapabilityHeader) != "test-capability" || r.Header.Get(bridge.ProxySubscriptionHeader) != "group~cc:review" {
			t.Error("missing turn credential")
		}
		if r.URL.Path == "/api/ui/surfaces" {
			if r.Method != http.MethodGet || r.URL.Query().Get("instance_id") != "scope" {
				t.Error("incorrect surface query")
			}
			_, _ = fmt.Fprintln(w, `{"surfaces":[]}`)
			return
		}
		if r.URL.Path != "/api/ui/emit" || r.Method != http.MethodPost {
			t.Error("unexpected endpoint", r.URL.Path)
		}
		var req bridge.UIEmitRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.StandID != "" || req.SubscriptionID != "" || req.Summary != "测试" || !json.Valid(req.Message) {
			t.Errorf("unexpected request %+v", req)
		}
		if req.OperationID == "batch/3" {
			if req.InstanceID != "scope" || req.Version != 4 {
				t.Errorf("未使用上一条回执中的版本：%+v", req)
			}
			http.Error(w, `{"error":"bad component"}`, http.StatusBadRequest)
			return
		}
		_, _ = fmt.Fprintf(w, `{"accepted":true,"key":%q,"instance_id":"scope","version":4}`, req.OperationID)
	}))
	defer server.Close()
	t.Setenv(serverAddrEnv, server.URL)
	var out bytes.Buffer
	err := runUI([]string{"emit", "--instance-id", "scope", "--version", "2", "--operation-id", "batch", "--summary", "测试", "--stdin"},
		strings.NewReader(`[{"updateDataModel":{}}, {"updateComponents":{}}]{"deleteSurface":{}}`), &out)
	if err == nil || !strings.Contains(err.Error(), "已提交 2 条") || !strings.Contains(err.Error(), "bad component") {
		t.Fatalf("unreported partial success: %v", err)
	}
	if strings.Count(out.String(), "accepted") != 2 || !strings.Contains(out.String(), "batch/2") || strings.Contains(out.String(), "test-capability") {
		t.Fatalf("bad receipts: %s", out.String())
	}
	if err := runUI([]string{"get", "--instance-id", "scope"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	t.Setenv(bridge.ExecIDEnv, "execution")
	if err := runUI([]string{"emit", "--stdin"}, strings.NewReader("{}"), &out); err == nil {
		t.Fatal("execution command unexpectedly accepted")
	}
}

func TestUICLIRejectsOutOfScopeRequests(t *testing.T) {
	resetMissionTestCapability(t)
	t.Setenv(bridge.ExecIDEnv, "")
	t.Setenv(bridge.ProxySubscriptionEnv, "group~cc:review")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "test-capability")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("不应请求 %s", r.URL.Path)
		_, _ = fmt.Fprintln(w, `{"accepted":true}`)
	}))
	defer server.Close()
	t.Setenv(serverAddrEnv, server.URL)
	for _, args := range [][]string{
		{"action", "--stdin"},
		{"list", "--stand-id", "other"},
		{"emit", "--subscription-id", "other", "--stdin"},
		{"emit", "--instance-id", "old", "--stdin"},
	} {
		var out bytes.Buffer
		if err := runUI(args, strings.NewReader("{}"), &out); err == nil {
			t.Errorf("意外允许 %v", args)
		}
	}
}

func TestUIOwnerActionCLI(t *testing.T) {
	resetMissionTestCapability(t)
	t.Setenv(bridge.ExecIDEnv, "")
	t.Setenv(bridge.ProxySubscriptionEnv, "")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "")
	t.Setenv(bridge.OwnerControlTokenEnv, strings.Repeat("a", 32))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var action bridge.UIActionRequest
		if r.Method != http.MethodPost || r.URL.Path != "/api/ui/action" || r.Header.Get(bridge.OwnerControlTokenHeader) == "" ||
			json.NewDecoder(r.Body).Decode(&action) != nil || action.OperationID != "answer" || action.Version != 1 ||
			action.InstanceID != "S1" || string(action.DataModel) != `{"name":"例"}` || !strings.Contains(string(action.Message), "submit") {
			t.Error("本人操作缺少身份、实例或答卷")
		}
		_, _ = fmt.Fprintln(w, `{"accepted":true}`)
	}))
	defer server.Close()
	t.Setenv(serverAddrEnv, server.URL)
	var out bytes.Buffer
	input := `{"operation_id":"answer","instance_id":"S1","version":1,"message":{"version":"1.0","action":{"name":"submit","sourceComponentId":"go"}},"data_model":{"name":"例"}}`
	if err := runUI([]string{"action", "--stdin"}, strings.NewReader(input), &out); err != nil || !strings.Contains(out.String(), "accepted") {
		t.Fatalf("本人提交失败 %v %s", err, &out)
	}
}

func TestUIShareCLIRequiresPreviewConfirmation(t *testing.T) {
	resetMissionTestCapability(t)
	token := strings.Repeat("a", 32)
	t.Setenv(bridge.OwnerControlTokenEnv, token)
	t.Setenv(bridge.ExecIDEnv, "")
	t.Setenv(bridge.ProxySubscriptionEnv, "")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "")
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ui/share" || r.URL.Query().Get("instance_id") != "S1" {
			t.Error("未定位原卡片")
		}
		if r.Header.Get(bridge.OwnerControlTokenHeader) != token {
			t.Errorf("%s 未携带本人凭据", r.Method)
		}
		calls = append(calls, r.Method)
		if r.Method == http.MethodPost {
			var confirmation struct {
				Version int
				Paths   []string `json:"public_paths"`
			}
			if json.NewDecoder(r.Body).Decode(&confirmation) != nil || confirmation.Version != 2 || !slices.Equal(confirmation.Paths, []string{"/days"}) {
				t.Error("缺少预览版本和路径")
			}
		}
		_, _ = fmt.Fprintln(w, `{"enabled":true,"version":2,"public_paths":["/days"]}`)
	}))
	defer server.Close()
	t.Setenv(serverAddrEnv, server.URL)
	for _, args := range [][]string{
		{"share", "--instance-id", "S1"},
		{"share", "--instance-id", "S1", "--version", "2", "--public-paths", `["/days"]`},
		{"unshare", "--instance-id", "S1"},
	} {
		var out bytes.Buffer
		if err := runUI(args, nil, &out); err != nil || !json.Valid(out.Bytes()) {
			t.Fatalf("%s: %v %s", args[0], err, &out)
		}
	}
	for _, extra := range [][]string{{"--version", "2"}, {"--public-paths", "[]"}, {"--version", "2", "--public-paths", "null"}} {
		if runUI(append([]string{"share", "--instance-id", "S1"}, extra...), nil, &bytes.Buffer{}) == nil {
			t.Errorf("不应允许 %q", extra)
		}
	}
	t.Setenv(bridge.ProxySubscriptionEnv, "group")
	for _, op := range []string{"share", "unshare"} {
		if runUI([]string{op, "--instance-id", "S1"}, nil, &bytes.Buffer{}) == nil {
			t.Errorf("本轮不应允许 %s", op)
		}
	}
	if !slices.Equal(calls, []string{"GET", "POST", "DELETE"}) {
		t.Fatalf("意外请求 %q", calls)
	}
}
