package bridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

func TestUsageAgentInstanceFilteringAndHistoricalAttribution(t *testing.T) {
	s := usageStore(t)
	now := time.Now()
	for i, name := range []string{"work", "personal", "", "retired", "quote' OR 1=1 --"} {
		id := name
		if id == "" {
			id = "legacy"
		}
		u := &agentruntime.TokenUsageSnapshot{Source: "codex_app_server", SessionID: "session", TurnID: id, Status: "completed", Total: usageCounts(int64(i+1), 1, 0), Last: usageCounts(int64(i+1), 1, 0)}
		if _, err := s.recordTokenUsage(context.Background(), id, "sub", "合成订阅", "proxy", name, u, now); err != nil {
			t.Fatal(err)
		}
		// Repeated events under changed configuration cannot reassign the original row.
		if _, err := s.recordTokenUsage(context.Background(), id, "sub", "合成订阅", "proxy", "renamed", u, now); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"work", "personal", "", "retired", "quote' OR 1=1 --"} {
		result, err := s.TokenUsage(context.Background(), 1, "", now, UsageFilter{AgentType: "codex", AgentName: &name})
		if err != nil || result.Totals.Turns != 1 || result.Recent[0].Records[0].AgentName != name {
			t.Fatalf("filter %q: %+v %v", name, result, err)
		}
	}
	all, err := s.TokenUsage(context.Background(), 1, "", now, UsageFilter{AgentType: "codex"})
	if err != nil || all.Totals.Turns != 5 {
		t.Fatalf("all %+v %v", all, err)
	}
	cfg := &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{UsageRetentionDays: 180}, Agents: map[string]dingconfig.AgentConfig{"work": {Type: "codex"}, "personal": {Type: "codex"}, "writer": {Type: "claudecode"}}}
	catalog := usageAgentCatalog(cfg, []string{"codex", "claudecode", "cursor"}, all.AgentTypes)
	if len(catalog) != 3 || catalog[0].Type != "codex" || !catalog[0].Supported {
		t.Fatalf("catalog %+v", catalog)
	}
	instances := map[string]bool{}
	for _, instance := range catalog[0].Instances {
		instances[instance.Name] = instance.Historical
	}
	if instances["work"] || instances["personal"] || !instances["retired"] || !instances[""] {
		t.Fatalf("instances %+v", instances)
	}
	for _, typ := range catalog[1:] {
		if typ.Supported || typ.Reason == "" {
			t.Fatalf("unsupported type %+v", typ)
		}
	}
	srv := &Server{engine: &Engine{store: s, cfg: cfg}}
	for _, tc := range []struct {
		url   string
		code  int
		turns int64
	}{{"/api/usage?agent_type=claudecode", 400, 0}, {"/api/usage?agent_type=unknown", 400, 0}, {"/api/usage?agent_type=codex&agent_name=", 200, 1}, {"/api/usage?agent_type=codex&agent_name=work", 200, 1}, {"/api/usage", 200, 5}} {
		w := httptest.NewRecorder()
		srv.json(srv.handleUsage)(w, httptest.NewRequest(http.MethodGet, tc.url, nil))
		if w.Code != tc.code {
			t.Fatalf("%s: %d %s", tc.url, w.Code, w.Body.String())
		}
		if tc.code == 200 {
			var out UsageResponse
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out.Totals.Turns != tc.turns || out.RetentionDays != 180 {
				t.Fatalf("API %+v", out)
			}
		}
	}
}

func TestUsageAgentNameUsesTypeLocalConfiguration(t *testing.T) {
	cfg := &dingconfig.Config{DefaultProxyAgent: "primary", DefaultExecutionAgent: "worker", Agents: map[string]dingconfig.AgentConfig{"primary": {Type: "codex"}, "worker": {Type: "codex"}}}
	sub := dingconfig.SubscriptionConfig{ID: "sub"}
	if usageAgentName(cfg, sub, "proxy") != "primary" || usageAgentName(cfg, sub, "execution") != "worker" {
		t.Fatal("default instance attribution")
	}
	sub.ProxyAgent = "alternate"
	if usageAgentName(cfg, sub, "proxy") != "alternate" {
		t.Fatal("named instance attribution")
	}
	sub.Proxy = dingconfig.AgentConfig{Type: "codex"}
	if usageAgentName(cfg, sub, "proxy") != "subscription:sub:proxy" {
		t.Fatal("inline override attribution")
	}
}

func TestUsageExternalInstanceUsesRegistryNotCurrentSubscription(t *testing.T) {
	e, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	workspace := t.TempDir()
	item := e.store.Item(itemID)
	e.registerExternalExecuteLease(&ExternalExecuteStart{ItemID: itemID, ExecID: "exec-original", Workspace: workspace, SessionID: "s", SubscriptionID: item.SubscriptionID, usageAgentName: "original-instance", usageSubName: item.Subscription})
	opts := ExternalExecuteCompleteOptions{Workspace: workspace, SessionID: "s", ExecID: "exec-original"}
	// Holding the file registry lock cannot stall optional metering.
	e.executionRegistryMu.Lock()
	defer e.executionRegistryMu.Unlock()
	if name, _, _ := e.externalUsageContext(itemID, []ExternalExecuteCompleteOptions{opts}); name != "original-instance" {
		t.Fatal(name)
	}
	u := &agentruntime.TokenUsageSnapshot{Source: "codex_app_server", SessionID: "s", TurnID: "turn", Status: "completed", Total: usageCounts(10, 1, 0), Last: usageCounts(10, 1, 0)}
	if err := e.RecordExternalExecuteEvent(itemID, agentruntime.Event{Type: agentruntime.EventUsage, Usage: u}, opts); err != nil {
		t.Fatal(err)
	}
	waitUsageIdle(t, e.store)
	result, err := e.store.TokenUsage(context.Background(), 1, "", time.Now())
	if err != nil || result.Recent[0].Records[0].AgentName != "original-instance" {
		t.Fatalf("external %+v %v", result, err)
	}
	opts.ExecID = "unrelated"
	if name, _, _ := e.externalUsageContext(itemID, []ExternalExecuteCompleteOptions{opts}); name != "" {
		t.Fatal("unrelated run inherited instance", name)
	}
}
