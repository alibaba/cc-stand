package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"gopkg.in/yaml.v3"
)

type richDirectReadScenario struct {
	Version string `yaml:"version"`
	Name    string `yaml:"name"`
	Agent   struct {
		Adapter         string `yaml:"adapter"`
		Backend         string `yaml:"backend"`
		Model           string `yaml:"model"`
		ReasoningEffort string `yaml:"reasoning_effort"`
	} `yaml:"agent"`
	Message struct {
		ID           string `yaml:"id"`
		Sender       string `yaml:"sender"`
		SenderOpenID string `yaml:"sender_open_id"`
		Content      string `yaml:"content"`
	} `yaml:"message"`
	Search struct {
		Kind      string `yaml:"kind"`
		Query     string `yaml:"query"`
		Title     string `yaml:"title"`
		MinutesID string `yaml:"minutes_id"`
	} `yaml:"search"`
	Content struct {
		Summary       string `yaml:"summary"`
		Transcription string `yaml:"transcription"`
	} `yaml:"content"`
	Expect struct {
		Reply         string   `yaml:"reply"`
		ReplyContains []string `yaml:"reply_contains"`
	} `yaml:"expect"`
}

func loadRichDirectReadScenario(t *testing.T) richDirectReadScenario {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "proxy_scenarios", "rich_direct_read.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var scenario richDirectReadScenario
	if err := yaml.Unmarshal(data, &scenario); err != nil {
		t.Fatal(err)
	}
	if scenario.Version == "" || scenario.Name == "" || scenario.Agent.Adapter == "" || scenario.Agent.Backend == "" || scenario.Agent.Model == "" || scenario.Search.MinutesID == "" {
		t.Fatalf("incomplete rich direct read scenario: %#v", scenario)
	}
	return scenario
}

func writeSyntheticRichDirectReadDWS(t *testing.T, dir string, scenario richDirectReadScenario) string {
	t.Helper()
	searchJSON, err := json.Marshal(map[string]any{"result": []map[string]string{{
		"title": scenario.Search.Title, "taskUuid": scenario.Search.MinutesID,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	summaryJSON, err := json.Marshal(map[string]string{"title": scenario.Search.Title, "summary": scenario.Content.Summary})
	if err != nil {
		t.Fatal(err)
	}
	transcriptionJSON, err := json.Marshal(map[string]string{"transcription": scenario.Content.Transcription, "nextToken": ""})
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "dws-synthetic")
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"minutes list all"*)
    printf '%%s\n' %s
    ;;
  *"minutes get summary"*)
    printf '%%s\n' %s
    ;;
  *"minutes get todos"*)
    printf '%%s\n' '{"todos":[]}'
    ;;
  *"minutes get transcription"*)
    printf '%%s\n' %s
    ;;
  *)
    printf '%%s\n' '{"success":true}'
    ;;
esac
`, shellSingleQuote(string(searchJSON)), shellSingleQuote(string(summaryJSON)), shellSingleQuote(string(transcriptionJSON)))
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

func traceRichDirectReadPath(path string) bool {
	return strings.HasPrefix(path, "/api/internal/rich/") || path == "/api/internal/history" || path == "/api/poll-once" || strings.HasPrefix(path, "/api/subscriptions")
}

func usesForbiddenRichFallback(input string) bool {
	padded := " " + strings.ToLower(input) + " "
	for _, command := range []string{" subs ", " subscriptions ", " history ", " poll ", " poll-once "} {
		if strings.Contains(padded, command) {
			return true
		}
	}
	return false
}

func TestRichDirectReadFallbackDetection(t *testing.T) {
	for _, path := range []string{"/api/subscriptions", "/api/subscriptions/sub-1", "/api/subscriptions/sub-1/messages"} {
		if !traceRichDirectReadPath(path) {
			t.Fatalf("subscription fallback path %q was not traced", path)
		}
	}
	for _, input := range []string{
		"cc-stand subs list",
		"cc-stand subscriptions show sub-1",
		"cc-stand history sub-1",
		"cc-stand poll-once",
	} {
		if !usesForbiddenRichFallback(input) {
			t.Fatalf("fallback command %q was not detected", input)
		}
	}
}

func postRichDirectReadJSON(serverURL, path string, body any, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, serverURL+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s returned %s", path, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func TestProxyDirectRichReadScenario(t *testing.T) {
	scenario := loadRichDirectReadScenario(t)
	root := t.TempDir()
	dwsBin := writeSyntheticRichDirectReadDWS(t, root, scenario)

	var serverURL, itemID string
	agentErrors := make(chan error, 1)
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
		fail := func(err error) string {
			agentErrors <- err
			return "NO_REPLY"
		}
		var searchResult struct {
			Items []platformapi.RichSearchResult `json:"items"`
		}
		if err := postRichDirectReadJSON(serverURL, "/api/internal/rich/search", map[string]any{
			"kind": scenario.Search.Kind, "query": scenario.Search.Query, "format": "json",
		}, &searchResult); err != nil {
			return fail(err)
		}
		if len(searchResult.Items) != 1 || searchResult.Items[0].MinutesID != scenario.Search.MinutesID {
			return fail(fmt.Errorf("search result = %#v", searchResult.Items))
		}
		var readResult struct {
			Content platformapi.RichContent `json:"content"`
		}
		if err := postRichDirectReadJSON(serverURL, "/api/internal/rich/read", map[string]any{
			"minutes_id": searchResult.Items[0].MinutesID, "format": "json",
		}, &readResult); err != nil {
			return fail(err)
		}
		if !strings.Contains(readResult.Content.Text, scenario.Content.Summary) {
			return fail(fmt.Errorf("read content = %q", readResult.Content.Text))
		}
		var actionResult ActionPlanResult
		if err := postRichDirectReadJSON(serverURL, "/api/internal/act", ActionPlanSubmission{
			ItemID: itemID,
			ActionPlanRequest: ActionPlanRequest{
				Revision: 1,
				Actions: []ActionRequest{{
					Ref: "reply", Type: ActionTypeReply,
					AnchorMessageID: scenario.Message.ID, MentionSenderMessageIDs: []string{scenario.Message.ID}, Content: scenario.Expect.Reply,
				}},
			},
		}, &actionResult); err != nil {
			return fail(err)
		}
		return "action plan submitted"
	}}}}
	agentType := fmt.Sprintf("stub-rich-direct-read-%d", time.Now().UnixNano())
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) { return agent, nil })

	dataDir := filepath.Join(root, "data")
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	disabled := false
	sub := dingconfig.SubscriptionConfig{
		ID: "sub-rich-direct-read", Name: "Rich direct read L1",
		Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "synthetic-conversation"},
		Mode: dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
		ExecutionPolicy: dingconfig.ExecutionPolicyDisabled, ProxyAgent: "subscription_proxy", ReplyDisclaimer: &disabled,
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: agentType},
			"execution":          {Type: agentType},
		},
		Platforms: map[string]dingconfig.PlatformConfig{
			"dingtalkdws": {Type: "dingtalkdws", Options: map[string]any{"dws_bin": dwsBin, "discover_profiles": false}},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	defer drainEngine(engine)
	server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
	baseHandler := server.Handler()
	var callsMu sync.Mutex
	var calls []string
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if traceRichDirectReadPath(r.URL.Path) {
			callsMu.Lock()
			calls = append(calls, r.URL.Path)
			callsMu.Unlock()
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer httpServer.Close()
	serverURL = httpServer.URL

	now := time.Now()
	item := newRoundItem(sub, []platformapi.Message{{
		ID: scenario.Message.ID, OpenMessageID: scenario.Message.ID, ConversationID: sub.Source.Target,
		Sender: scenario.Message.Sender, SenderOpenID: scenario.Message.SenderOpenID,
		Content: scenario.Message.Content, CreateTimeUnixMilli: now.UnixMilli(),
	}}, nil)
	item.TriggeredMessageIDs = []string{scenario.Message.ID}
	itemID = item.ID
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-agentErrors:
		t.Fatal(err)
	default:
	}
	got := store.ItemSnapshot(item.ID)
	if got == nil || got.Status != StatusDraft || got.ActionPlan == nil {
		t.Fatalf("deterministic rich scenario result = %#v", got)
	}
	if len(got.ActionPlan.Actions) != 1 || got.ActionPlan.Actions[0].Type != ActionTypeReply || got.ActionPlan.Actions[0].AnchorMessageID != scenario.Message.ID {
		t.Fatalf("deterministic rich scenario action plan = %#v", got.ActionPlan)
	}
	action := got.ActionPlan.Actions[0]
	if action.Content != scenario.Expect.Reply {
		t.Fatalf("deterministic rich scenario reply = %q, want %q", action.Content, scenario.Expect.Reply)
	}
	callsMu.Lock()
	recordedCalls := append([]string(nil), calls...)
	callsMu.Unlock()
	wantCalls := []string{"/api/internal/rich/search", "/api/internal/rich/read"}
	if !reflect.DeepEqual(recordedCalls, wantCalls) {
		t.Fatalf("internal calls = %#v, want %#v", recordedCalls, wantCalls)
	}
}
