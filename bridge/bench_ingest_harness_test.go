//go:build bench_ingest

package bridge

// Deterministic ingestion benchmark harness.
//
// Run:
//
//	go test -tags bench_ingest -run 'TestBenchIngest' -v -count=1 ./bridge/
//	go test -tags bench_ingest -run 'TestBenchIngest' -v -count=1 -cpuprofile cpu.out ./bridge/
//
// Scenario: ~2,000 inbox items, 128 terminal sessions, 20 subscriptions,
// mixed terminal and non-terminal states, fake DWS binary, stub agent.
// Fixed seed; no real external side effects.

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

type benchTier struct {
	name         string
	inboxCount   int
	sessionCount int
	subCount     int
	newMessages  int
}

var benchTiers = []benchTier{
	{name: "2k/128/20", inboxCount: 2000, sessionCount: 128, subCount: 20, newMessages: 5},
	{name: "6k/384/60", inboxCount: 6000, sessionCount: 384, subCount: 60, newMessages: 5},
}

func benchRNG() *rand.Rand {
	return rand.New(rand.NewPCG(42, 7))
}

func benchSubscriptions(count int) []dingconfig.SubscriptionConfig {
	subs := make([]dingconfig.SubscriptionConfig, count)
	for i := range subs {
		subs[i] = dingconfig.SubscriptionConfig{
			ID:           fmt.Sprintf("sub-%03d", i),
			Name:         fmt.Sprintf("bench-sub-%03d", i),
			Platform:     "dingtalkdws",
			Source:       dingconfig.SourceConfig{Type: "group", Target: fmt.Sprintf("cid-%03d", i), Profile: "bench-profile", ConversationID: fmt.Sprintf("conv-%03d", i)},
			Mode:         "translate",
			SendPolicy:   dingconfig.SendPolicyApproval,
			TriggerScope: "all",
			ProxyAgent:   "subscription_proxy",
		}
	}
	return subs
}

func benchMessage(rng *rand.Rand, subIdx, seq int, ts int64) platformapi.Message {
	words := []string{"项目", "进度", "确认", "评审", "部署", "测试", "发布", "排期", "方案", "讨论"}
	var sb strings.Builder
	for w := 0; w < 20; w++ {
		sb.WriteString(words[rng.IntN(len(words))])
		sb.WriteString(" ")
	}
	return platformapi.Message{
		ID:                  fmt.Sprintf("msg-%03d-%05d", subIdx, seq),
		ConversationID:      fmt.Sprintf("conv-%03d", subIdx),
		Sender:              fmt.Sprintf("用户%d", rng.IntN(100)),
		SenderUserID:        fmt.Sprintf("sender-%03d", rng.IntN(50)),
		Content:             sb.String(),
		CreateTimeUnixMilli: ts,
		CreateTime:          time.UnixMilli(ts).Format("2006-01-02 15:04:05"),
	}
}

func benchInboxItem(rng *rand.Rand, idx int, subCount int) *InboxItem {
	subIdx := rng.IntN(subCount)
	base := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(idx) * time.Minute)
	statuses := []InboxStatus{
		StatusSent, StatusSent, StatusSent, StatusSent, StatusSent, StatusSent,
		StatusIgnored, StatusIgnored,
		StatusDraft,
		StatusProcessing,
		StatusFailed,
		StatusPendingReply,
	}
	status := statuses[rng.IntN(len(statuses))]
	msgCount := 1 + rng.IntN(3)
	msgs := make([]platformapi.Message, msgCount)
	for m := range msgs {
		msgs[m] = benchMessage(rng, subIdx, idx*10+m, base.UnixMilli())
	}
	eventCount := 2 + rng.IntN(4)
	events := make([]EventRecord, eventCount)
	for ev := range events {
		events[ev] = EventRecord{
			At:         base.Add(time.Duration(ev) * time.Second),
			Role:       "assistant",
			Type:       agentruntime.EventToolUse,
			Content:    strings.Repeat("x", 200+rng.IntN(300)),
			ToolName:   "bash",
			ToolInput:  strings.Repeat("y", 500+rng.IntN(1500)),
			ToolResult: strings.Repeat("z", 1000+rng.IntN(3000)),
			Done:       true,
		}
	}
	item := &InboxItem{
		ID:             fmt.Sprintf("round-%05d", idx),
		SubscriptionID: fmt.Sprintf("sub-%03d", subIdx),
		Subscription:   fmt.Sprintf("bench-sub-%03d", subIdx),
		Status:         status,
		CreatedAt:      base,
		UpdatedAt:      base.Add(30 * time.Second),
		Message:        msgs[0],
		Messages:       msgs,
		Source:         dingconfig.SourceConfig{Type: "group", Target: fmt.Sprintf("cid-%03d", subIdx), Profile: "bench-profile", ConversationID: fmt.Sprintf("conv-%03d", subIdx)},
		Mode:           "translate",
		SendPolicy:     string(dingconfig.SendPolicyApproval),
		Decision:       &Decision{Action: "reply", Reasoning: strings.Repeat("r", 300), ReplyDraft: strings.Repeat("d", 500)},
		Events:         events,
		Revision:       int64(1 + rng.IntN(5)),
	}
	if status == StatusSent {
		sentAt := base.Add(time.Minute)
		item.SentAt = &sentAt
		item.ReplyDraft = strings.Repeat("reply-content ", 30)
	}
	if rng.IntN(10) == 0 {
		planID := fmt.Sprintf("plan-%05d", idx)
		actionID := planID + "-a0"
		item.ActionPlan = &ActionPlan{
			ItemID:   item.ID,
			PlanID:   planID,
			PlanHash: "hash-" + planID,
			Revision: item.Revision,
			Actions: []Action{{
				ActionID: actionID,
				ActionRequest: ActionRequest{
					Type:    ActionTypeReply,
					Content: strings.Repeat("plan-reply ", 40),
				},
			}},
		}
		item.ActionAttempts = []ActionAttempt{{
			PlanID:   planID,
			ActionID: actionID,
			Type:     ActionTypeReply,
			Status:   ActionDeliverySent,
		}}
	}
	if rng.IntN(12) == 0 {
		startedAt := base.Add(10 * time.Second)
		sentAt := base.Add(20 * time.Second)
		item.ActionPlan = &ActionPlan{
			ItemID:   item.ID,
			Revision: item.Revision,
			PlanID:   fmt.Sprintf("aplan-%05d", idx),
			Actions:  []Action{{ActionID: "a0", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: strings.Repeat("ap ", 50)}}},
		}
		item.ActionAttempts = []ActionAttempt{{
			PlanID:    fmt.Sprintf("aplan-%05d", idx),
			ActionID:  "a0",
			Type:      ActionTypeReply,
			Status:    "sent",
			StartedAt: &startedAt,
			SentAt:    &sentAt,
		}}
	}
	if rng.IntN(15) == 0 {
		item.TriggerReactions = []TriggerReaction{{
			MessageID:      msgs[0].ID,
			OpenMessageID:  "open-" + msgs[0].ID,
			ConversationID: fmt.Sprintf("conv-%03d", subIdx),
			Emoji:          "收到",
			AddedAt:        base,
		}}
	}
	return item
}

// generateBenchState writes a synthetic state.json into dataDir.
func generateBenchState(t testing.TB, dataDir string, tier benchTier) {
	t.Helper()
	rng := benchRNG()
	st := &State{
		Sessions:             map[string]string{},
		SessionAgents:        map[string]string{},
		PromptHashes:         map[string]string{},
		SessionConfigHashes:  map[string]string{},
		Cursors:              map[string][]string{},
		VerifiedMentions:     map[string][]string{},
		PollCursors:          map[string]PollCursor{},
		ProfileIngestCursors: map[string]int64{},
		Inbox:                map[string]*InboxItem{},
	}
	for i := 0; i < tier.sessionCount; i++ {
		subIdx := i % tier.subCount
		key := fmt.Sprintf("subscription:sub-%03d:proxy", subIdx)
		if i%2 == 1 {
			key = fmt.Sprintf("execution:/workspace/bench-%03d", i)
		}
		st.Sessions[key] = fmt.Sprintf("session-%04d", i)
		st.SessionAgents[key] = "claudecode"
		st.PromptHashes[key] = fmt.Sprintf("hash-%04d", i)
		st.SessionConfigHashes[key] = fmt.Sprintf("config-%04d", i)
	}
	for i := 0; i < tier.subCount; i++ {
		subID := fmt.Sprintf("sub-%03d", i)
		ids := make([]string, 50)
		for j := range ids {
			ids[j] = fmt.Sprintf("seen-%03d-%04d", i, j)
		}
		st.Cursors[subID] = ids
		ts := time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC).UnixMilli() + int64(i)*1000
		st.PollCursors[subID] = PollCursor{TimestampUnixMilli: ts, MessageID: fmt.Sprintf("cursor-msg-%03d", i)}
		st.ProfileIngestCursors["bench-profile"] = ts
	}
	for i := 0; i < tier.inboxCount; i++ {
		item := benchInboxItem(rng, i, tier.subCount)
		st.Inbox[item.ID] = item
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "state.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("tier %s: state.json = %.1f MB (%d inbox items)", tier.name, float64(len(data))/1e6, tier.inboxCount)
}

func benchFakeDWS(t testing.TB, dir string, tier benchTier) string {
	t.Helper()
	bin := filepath.Join(dir, "dws")
	nowMs := time.Date(2025, 6, 20, 10, 0, 0, 0, time.UTC).UnixMilli()
	var msgs []string
	for i := 0; i < tier.newMessages; i++ {
		msgs = append(msgs, fmt.Sprintf(
			`{"openMessageId":"new-msg-%d","openConversationId":"cid-000","senderUserId":"sender-new","sender":"新用户","content":"新的消息内容 %d 请处理","createAt":%d}`,
			i, i, nowMs+int64(i)*1000))
	}
	msgList := strings.Join(msgs, ",")
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"profile list"*)
    echo '{"success":true,"primaryProfile":"bench-profile","currentProfile":"bench-profile","profiles":[{"corpId":"bench-profile","corpName":"Bench Org","status":"active"}]}'
    ;;
  *"contact user get-self"*)
    echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Bench Self","userId":"bench-self","openId":"bench-open-self"}}]}'
    ;;
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-000","title":"bench group","type":"group","unreadCount":%d,"lastMsgCreateAt":%d}]}}'
    ;;
  *"chat message list"*)
    echo '{"success":true,"result":{"messages":[%s]}}'
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`, tier.newMessages, nowMs+int64(tier.newMessages-1)*1000, msgList)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

type benchPhaseResult struct {
	tier           string
	stateSizeMB    float64
	fetchMs        float64
	storeMs        float64
	dispatchMs     float64
	firstProcessMs float64
	completedMs    float64
	ingestToProcMs float64
	fetchToComplMs float64
}

// runBenchPhases measures each pipeline phase with monotonic timestamps.
// Phases:
//  1. fetch: fake DWS conversation message retrieval
//  2. store: PersistMessages + MarkSeen×N + SetPollCursor (ingest persistence)
//  3. dispatch: inbox item creation (UpsertItem, what dispatchRound persists)
//  4. first processing: MutateItem → status=processing
//  5. completed: MutateItem → status=sent (terminal)
func runBenchPhases(t testing.TB, tier benchTier) benchPhaseResult {
	t.Helper()
	dataDir := t.TempDir()
	generateBenchState(t, dataDir, tier)

	stateData, _ := os.ReadFile(filepath.Join(dataDir, "state.json"))
	stateMB := float64(len(stateData)) / 1e6

	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx := context.Background()
	rng := benchRNG()
	nowMs := time.Date(2025, 6, 20, 10, 0, 0, 0, time.UTC).UnixMilli()

	// Phase 1: fetch (fake DWS adapter call)
	dwsBin := benchFakeDWS(t, dataDir, tier)
	adapter := dingtalkdws.New(map[string]any{"dws_bin": dwsBin, "profiles": []any{"bench-profile"}})
	source := dingconfig.SourceConfig{Type: "group", Target: "cid-000", Profile: "bench-profile"}
	tFetch := time.Now()
	newMsgs, err := adapter.Poll(ctx, source, time.Time{}, time.Now(), 50)
	fetchMs := float64(time.Since(tFetch).Nanoseconds()) / 1e6
	if err != nil {
		t.Fatalf("fake DWS fetch: %v", err)
	}
	if len(newMsgs) == 0 {
		t.Fatal("fake DWS returned no messages")
	}

	// Phase 2: store persistence (persist + mark seen + cursor)
	tStore := time.Now()
	if _, err := store.PersistMessages("sub-000", newMsgs, nowMs); err != nil {
		t.Fatalf("PersistMessages: %v", err)
	}
	for _, msg := range newMsgs {
		if err := store.MarkSeen("sub-000", msg.ID); err != nil {
			t.Fatalf("MarkSeen: %v", err)
		}
	}
	if err := store.SetPollCursor("sub-000", PollCursor{TimestampUnixMilli: nowMs, MessageID: newMsgs[len(newMsgs)-1].ID}); err != nil {
		t.Fatalf("SetPollCursor: %v", err)
	}
	storeMs := float64(time.Since(tStore).Nanoseconds()) / 1e6

	// Phase 3: dispatch / inbox creation
	newItem := &InboxItem{
		ID:             "round-new-001",
		SubscriptionID: "sub-000",
		Subscription:   "bench-sub-000",
		Status:         StatusQueued,
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
		Message:        newMsgs[0],
		Messages:       newMsgs,
		Source:         dingconfig.SourceConfig{Type: "group", Target: "cid-000", Profile: "bench-profile", ConversationID: "conv-000"},
		Mode:           "translate",
		SendPolicy:     string(dingconfig.SendPolicyApproval),
		Revision:       1,
	}
	tDispatch := time.Now()
	if err := store.UpsertItem(newItem); err != nil {
		t.Fatalf("UpsertItem: %v", err)
	}
	dispatchMs := float64(time.Since(tDispatch).Nanoseconds()) / 1e6

	// Phase 4: first processing visible
	tProc := time.Now()
	if _, err := store.MutateItem("round-new-001", func(item *InboxItem) {
		item.Status = StatusProcessing
		item.UpdatedAt = time.Now()
	}); err != nil {
		t.Fatalf("MutateItem processing: %v", err)
	}
	firstProcessMs := float64(time.Since(tProc).Nanoseconds()) / 1e6

	// Phase 5: terminal completion
	sentAt := time.Now()
	tCompl := time.Now()
	if _, err := store.MutateItem("round-new-001", func(item *InboxItem) {
		item.Status = StatusSent
		item.SentAt = &sentAt
		item.ReplyDraft = " bench reply"
		item.UpdatedAt = time.Now()
	}); err != nil {
		t.Fatalf("MutateItem sent: %v", err)
	}
	completedMs := float64(time.Since(tCompl).Nanoseconds()) / 1e6

	_ = rng
	return benchPhaseResult{
		tier:           tier.name,
		stateSizeMB:    stateMB,
		fetchMs:        fetchMs,
		storeMs:        storeMs,
		dispatchMs:     dispatchMs,
		firstProcessMs: firstProcessMs,
		completedMs:    completedMs,
		ingestToProcMs: storeMs + dispatchMs + firstProcessMs,
		fetchToComplMs: fetchMs + storeMs + dispatchMs + firstProcessMs + completedMs,
	}
}

func TestBenchIngestPhases(t *testing.T) {
	for _, tier := range benchTiers {
		tier := tier
		t.Run(tier.name, func(t *testing.T) {
			for sample := 1; sample <= 3; sample++ {
				r := runBenchPhases(t, tier)
				t.Logf("SAMPLE %d tier=%s state=%.1fMB fetch=%.1fms store=%.1fms dispatch=%.1fms first_processing=%.1fms completed=%.1fms ingest_to_processing=%.1fms fetch_to_completed=%.1fms",
					sample, r.tier, r.stateSizeMB, r.fetchMs, r.storeMs, r.dispatchMs, r.firstProcessMs, r.completedMs, r.ingestToProcMs, r.fetchToComplMs)
			}
		})
	}
}

// TestBenchIngestEndToEnd runs the full engine pipeline: PollOnce → batch
// window → dispatch → processing → terminal, with monotonic timestamps at
// each boundary. Uses stub agent and fake DWS; no real side effects.
func TestBenchIngestEndToEnd(t *testing.T) {
	tier := benchTiers[0]
	dataDir := t.TempDir()
	generateBenchState(t, dataDir, tier)
	dwsBin := benchFakeDWS(t, dataDir, tier)

	agentType := fmt.Sprintf("bench-stub-%d", os.Getpid())
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
		return "NO_REPLY"
	}}}}
	registerTestAgent(t, agentType, func(opts map[string]any) (agentruntime.Agent, error) {
		return agent, nil
	})

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dataDir
	cfg.Runtime.ListenInterval = 2 * time.Second
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": dwsBin, "profiles": []any{"bench-profile"}}}
	cfg.Agents = map[string]dingconfig.AgentConfig{
		"subscription_proxy": {Type: agentType},
		"execution":          {Type: agentType},
	}
	cfg.Subscriptions = benchSubscriptions(tier.subCount)
	cfg.ApplyDefaults()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false

	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetBatchWindow(50 * time.Millisecond)
	defer drainEngine(engine)

	tPoll := time.Now()
	n, err := engine.PollOnce(context.Background())
	pollMs := float64(time.Since(tPoll).Nanoseconds()) / 1e6
	if err != nil {
		t.Fatalf("PollOnce: %v", err)
	}
	t.Logf("E2E tier=%s poll_once=%.1fms ingested=%d", tier.name, pollMs, n)

	// Wait for a new round containing the injected message.
	findNewRound := func() *InboxItem {
		for _, it := range store.ListInbox() {
			for _, m := range it.AllMessages() {
				if m.ID == "new-msg-0" {
					return it
				}
			}
		}
		return nil
	}
	tWaitProc := time.Now()
	var procMs float64
	var roundID string
	deadline := time.After(30 * time.Second)
	for {
		if item := findNewRound(); item != nil {
			procMs = float64(time.Since(tWaitProc).Nanoseconds()) / 1e6
			roundID = item.ID
			break
		}
		select {
		case <-deadline:
			t.Fatal("timed out waiting for new round dispatch")
		case <-time.After(5 * time.Millisecond):
		}
	}
	t.Logf("E2E tier=%s poll_to_first_dispatch=%.1fms round=%s", tier.name, procMs, roundID)

	// Wait for terminal state on that round.
	tWaitTerm := time.Now()
	deadline = time.After(30 * time.Second)
	var finalStatus InboxStatus
	for {
		if item := store.Item(roundID); item != nil {
			switch item.Status {
			case StatusSent, StatusIgnored, StatusDraft, StatusFailed, StatusPendingReply:
				finalStatus = item.Status
			}
		}
		if finalStatus != "" {
			break
		}
		select {
		case <-deadline:
			t.Fatal("timed out waiting for terminal state")
		case <-time.After(5 * time.Millisecond):
		}
	}
	termMs := float64(time.Since(tWaitTerm).Nanoseconds()) / 1e6
	totalMs := float64(time.Since(tPoll).Nanoseconds()) / 1e6
	t.Logf("E2E tier=%s dispatch_to_terminal=%.1fms poll_to_terminal=%.1fms final_status=%s", tier.name, termMs, totalMs, finalStatus)
}

// TestBenchStoreLoadTime measures state.json load time at each tier.
func TestBenchStoreLoadTime(t *testing.T) {
	for _, tier := range benchTiers {
		tier := tier
		t.Run(tier.name, func(t *testing.T) {
			dataDir := t.TempDir()
			generateBenchState(t, dataDir, tier)
			for sample := 1; sample <= 3; sample++ {
				start := time.Now()
				store, err := NewStore(dataDir)
				elapsed := float64(time.Since(start).Nanoseconds()) / 1e6
				if err != nil {
					t.Fatal(err)
				}
				store.Close()
				t.Logf("SAMPLE %d tier=%s load=%.1fms", sample, tier.name, elapsed)
			}
		})
	}
}
