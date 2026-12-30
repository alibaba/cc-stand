package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

func TestKnowledgeCommand(t *testing.T) {
	var path string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/internal/proxy/context" {
			_ = json.NewEncoder(w).Encode(map[string]any{"item_id": "i1", "revision": 1, "turn_capability": "cap"})
			return
		}
		if r.Header.Get(bridge.ProxySubscriptionHeader) != "s1" || r.Header.Get(bridge.ProxyTurnCapabilityHeader) != "cap" {
			t.Error("missing turn identity")
		}
		path, body = r.URL.Path, nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		_ = json.NewEncoder(w).Encode(map[string]string{"content": "结果"})
	}))
	defer srv.Close()
	t.Setenv(serverAddrEnv, srv.URL)
	t.Setenv(bridge.ExecIDEnv, "")
	t.Setenv(bridge.ProxySubscriptionEnv, "s1")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "cap")

	t.Cleanup(func() {
		implicitTurnCapability.Lock()
		implicitTurnCapability.value = ""
		implicitTurnCapability.Unlock()
	})

	run := func(stdin string, args ...string) (string, error) {
		path, body = "", nil
		var out bytes.Buffer
		err := runKnowledgeCommand(args, strings.NewReader(stdin), &out)
		return out.String(), err
	}
	for _, tc := range []struct {
		args []string
		op   string
		want map[string]any
	}{
		{[]string{"list"}, "list", map[string]any{}},
		{[]string{"search", "回滚", "命令"}, "search", map[string]any{"query": "回滚 命令"}},
		{[]string{"search", "-rf", "--config"}, "search", map[string]any{"query": "-rf --config"}},
		{[]string{"search", "--config", "x.yaml", "回滚"}, "search", map[string]any{"query": "回滚"}},
		{[]string{"search", "--config=x.yaml", "--", "--help"}, "search", map[string]any{"query": "--help"}},
		{[]string{"read", "a.md", "--line", "30"}, "read", map[string]any{"path": "a.md", "line": 30.0}},
		{[]string{"propose", "a.md", "--reason", "换人", "--stdin"}, "propose", map[string]any{"path": "a.md", "reason": "换人", "content": "全文"}},
	} {
		out, err := run("全文", tc.args...)
		if err != nil || !strings.Contains(out, "结果") || path != "/api/internal/knowledge/"+tc.op || !reflect.DeepEqual(body, tc.want) {
			t.Errorf("%q: path = %s, body = %v, out = %q, err = %v", tc.args, path, body, out, err)
		}
	}
	for _, args := range [][]string{{"--help"}, {"search", "--help"}, {"read", "--help"}} {
		if out, err := run("", args...); err != nil || !strings.Contains(out, "用法") || path != "" {
			t.Errorf("%q: out = %q, err = %v, path = %s", args, out, err, path)
		}
	}
	// 少了 --stdin 时不能提一条空的建议。
	for _, args := range [][]string{nil, {"delete", "a.md"}, {"list", "a"}, {"read"}, {"propose", "a.md", "--reason", "x"}, {"search", "--config"}} {
		if _, err := run("", args...); err == nil || path != "" {
			t.Errorf("%q: err = %v, path = %s", args, err, path)
		}
	}
	// 执行 Agent 和本人的终端都没有轮次。
	t.Setenv(bridge.ExecIDEnv, "e1")
	if _, err := run("", "list"); err == nil || path != "" {
		t.Errorf("execution agent: err = %v, path = %s", err, path)
	}
	t.Setenv(bridge.ExecIDEnv, "")
	t.Setenv(bridge.ProxySubscriptionEnv, "")
	if _, err := run("", "list"); err == nil || path != "" {
		t.Errorf("no turn: err = %v, path = %s", err, path)
	}
}
