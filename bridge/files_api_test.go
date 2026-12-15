package bridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

func newFileAPIServer(t *testing.T) *httptest.Server {
	t.Helper()
	agentType := fmt.Sprintf("stub-files-%d", time.Now().UnixNano())
	registerTestAgent(t, agentType, func(opts map[string]any) (agentruntime.Agent, error) {
		return &stubAgent{}, nil
	})

	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: agentType},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID:         "sub_files",
			Name:       "文件API测试",
			Platform:   "dingtalkdws",
			Source:     dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"},
			SendPolicy: dingconfig.SendPolicyApproval,
			ProxyAgent: "subscription_proxy",
		}},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, "", cfg, engine)
	return httptest.NewServer(server.Handler())
}

// ── AGENTS.md ──

func TestAgentsMdGetEmptyReturnsEmpty(t *testing.T) {
	ts := newFileAPIServer(t)
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/subscriptions/sub_files/agents-md")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var body struct{ Content string }
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Content != "" {
		t.Fatalf("expected empty content, got %q", body.Content)
	}
}

func TestAgentsMdPutThenGet(t *testing.T) {
	ts := newFileAPIServer(t)
	defer ts.Close()

	content := "# 角色\n你是一个友善的助手。\n"
	payload, _ := json.Marshal(map[string]string{"content": content})
	req, _ := http.NewRequest(http.MethodPut,
		ts.URL+"/api/subscriptions/sub_files/agents-md",
		bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	putResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	putResp.Body.Close()
	if putResp.StatusCode != 200 {
		t.Fatalf("PUT expected 200, got %d", putResp.StatusCode)
	}

	getResp, err := http.Get(ts.URL + "/api/subscriptions/sub_files/agents-md")
	if err != nil {
		t.Fatal(err)
	}
	defer getResp.Body.Close()
	var body struct{ Content string }
	if err := json.NewDecoder(getResp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Content != content {
		t.Fatalf("GET content mismatch: %q vs %q", body.Content, content)
	}
}

// ── memory/ ──

func TestMemoryListEmptyReturnsEmptyArray(t *testing.T) {
	ts := newFileAPIServer(t)
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/subscriptions/sub_files/memory")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var files []any
	if err := json.NewDecoder(resp.Body).Decode(&files); err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Fatalf("expected empty list, got %d files", len(files))
	}
}

func TestMemoryPutListGetDelete(t *testing.T) {
	ts := newFileAPIServer(t)
	defer ts.Close()

	// PUT: 创建 profile.md
	content := "# 用户画像\n张三，后端工程师\n"
	payload, _ := json.Marshal(map[string]string{"content": content})
	req, _ := http.NewRequest(http.MethodPut,
		ts.URL+"/api/subscriptions/sub_files/memory/profile.md",
		bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	putResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	putResp.Body.Close()
	if putResp.StatusCode != 200 {
		t.Fatalf("PUT expected 200, got %d", putResp.StatusCode)
	}

	// LIST: 应有 1 个文件
	listResp, err := http.Get(ts.URL + "/api/subscriptions/sub_files/memory")
	if err != nil {
		t.Fatal(err)
	}
	defer listResp.Body.Close()
	var files []map[string]any
	if err := json.NewDecoder(listResp.Body).Decode(&files); err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("expected 1 file, got %d", len(files))
	}
	if files[0]["name"] != "profile.md" {
		t.Fatalf("expected filename 'profile.md', got %v", files[0]["name"])
	}

	// GET: 读取内容
	getResp, err := http.Get(ts.URL + "/api/subscriptions/sub_files/memory/profile.md")
	if err != nil {
		t.Fatal(err)
	}
	defer getResp.Body.Close()
	var fileBody struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(getResp.Body).Decode(&fileBody); err != nil {
		t.Fatal(err)
	}
	if fileBody.Content != content {
		t.Fatalf("GET content mismatch: %q vs %q", fileBody.Content, content)
	}

	// DELETE: 删除文件
	delReq, _ := http.NewRequest(http.MethodDelete,
		ts.URL+"/api/subscriptions/sub_files/memory/profile.md", nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != 200 {
		t.Fatalf("DELETE expected 200, got %d", delResp.StatusCode)
	}

	// LIST: 应为空
	listResp2, err := http.Get(ts.URL + "/api/subscriptions/sub_files/memory")
	if err != nil {
		t.Fatal(err)
	}
	defer listResp2.Body.Close()
	var files2 []any
	if err := json.NewDecoder(listResp2.Body).Decode(&files2); err != nil {
		t.Fatal(err)
	}
	if len(files2) != 0 {
		t.Fatalf("expected 0 files after delete, got %d", len(files2))
	}
}

func TestMemoryPathTraversalRejected(t *testing.T) {
	ts := newFileAPIServer(t)
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/subscriptions/sub_files/memory/..%2F..%2Fetc%2Fpasswd")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("expected 400 for path traversal, got %d", resp.StatusCode)
	}
}

func TestMemoryGetNotFoundReturns404(t *testing.T) {
	ts := newFileAPIServer(t)
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/subscriptions/sub_files/memory/nonexistent.md")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("expected 404, got %d", resp.StatusCode)
	}
}
