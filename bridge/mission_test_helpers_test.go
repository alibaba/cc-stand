package bridge

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func newMissionFlowTestEngine(t *testing.T) (*Engine, dingconfig.SubscriptionConfig, dingconfig.SubscriptionConfig, dingconfig.SubscriptionConfig, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	enabled := true
	makeSub := func(id, name, userID, openID string) dingconfig.SubscriptionConfig {
		return dingconfig.SubscriptionConfig{
			ID: id, Name: name, Platform: "dingtalkdws", AgentRole: dingconfig.AgentRoleStandard,
			Source: dingconfig.SourceConfig{Type: "user", Target: userID, TargetOpenID: openID, Profile: "corp-test"},
			Mode:   dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyAuto,
			AllowCrossSubscriptionCoordination: &enabled,
		}
	}
	source := makeSub("mission-source", "原请求人单聊", "requester-user", "requester-open")
	targetA := makeSub("mission-a", "A 单聊", "a-user", "a-open")
	targetB := makeSub("mission-b", "B 单聊", "b-user", "b-open")
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{source, targetA, targetB}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	engine.skipProactiveProcessingForTest = true
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeMissionSearchDWS(t), "discover_profiles": false,
	})
	origin := newRoundItem(source, []platformapi.Message{{
		ID: "request-message", Sender: "原请求人", SenderUserID: "requester-user", Content: "查完后帮我跟 A、B 确认口径",
	}}, nil)
	origin.ExecResults = []ExecResultEvent{{ExecID: "query-1", Result: "两个看板口径不一致"}}
	if err := store.UpsertItem(origin); err != nil {
		t.Fatal(err)
	}
	return engine, source, targetA, targetB, origin.ID
}

func fakeMissionSearchDWS(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	script := `#!/bin/sh
keyword=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--keyword" ]; then
    shift
    keyword="$1"
    break
  fi
  shift
done
case "$keyword" in
  A) echo '{"result":[{"title":"A","userId":"a-user","openDingTalkId":"a-open","meta":{"name":"A"}}]}' ;;
  B) echo '{"result":[{"title":"B","userId":"b-user","openDingTalkId":"b-open","meta":{"name":"B"}}]}' ;;
  *) echo '{"result":[]}' ;;
esac
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func installMissionTestTurn(t *testing.T, engine *Engine, subID, itemID string) string {
	t.Helper()
	sub, ok := engine.subscription(subID)
	if !ok {
		t.Fatalf("subscription %q not found", subID)
	}
	worker := engine.workerFor(sub)
	worker.mu.Lock()
	previousActive, previousRevision := worker.activeProxy, worker.activeRevision
	worker.activeProxy = itemID
	if item := engine.store.ItemSnapshot(itemID); item != nil {
		worker.activeRevision = item.CurrentRevision()
	}
	worker.mu.Unlock()
	runtime := &agentRuntime{subID: subID, role: "proxy"}
	_, cancel := runtime.beginTurn(context.Background(), itemID)
	runtime.turnMu.Lock()
	runtime.turnGlobalAuthority = sub.IsGlobalAgent()
	runtime.turnMu.Unlock()
	key := testProxyRuntimeKey(t, engine, subID, itemID)
	engine.mu.Lock()
	previous := engine.runtimes[key]
	engine.runtimes[key] = runtime
	engine.mu.Unlock()
	t.Cleanup(func() {
		runtime.endTurn(cancel)
		worker.mu.Lock()
		worker.activeProxy, worker.activeRevision = previousActive, previousRevision
		worker.mu.Unlock()
		engine.mu.Lock()
		if previous == nil {
			delete(engine.runtimes, key)
		} else {
			engine.runtimes[key] = previous
		}
		engine.mu.Unlock()
	})
	runtime.turnMu.Lock()
	capability := runtime.turnCapability
	runtime.turnMu.Unlock()
	return capability
}

// testProxyRuntimeKey 给手工摆出来的「正在跑的 Proxy 轮次」算 runtime 的 key，并像轮次开始时那样记归属：
// 对话有接管 CC（接着 Stand 树的 server 启动时会补）时，轮次记到它名下，用它的会话 key；
// 没有时是对话原来的 key。
func testProxyRuntimeKey(t *testing.T, engine *Engine, subID, itemID string) string {
	t.Helper()
	takeover, ok := engine.activeCCTakeover(subID)
	if !ok {
		return sessionKey(subID, "proxy")
	}
	if engine.store.ItemSnapshot(itemID) != nil {
		if _, err := engine.store.MutateItem(itemID, func(item *InboxItem) {
			item.CCID, item.StandID = takeover.rule.ID, takeover.rule.StandID
		}); err != nil {
			t.Fatal(err)
		}
	}
	return ccSessionKey(takeover.rule.ID)
}

func missionStoreFixture(id string, workStatus MissionWorkStatus) *MissionAggregate {
	now := time.Date(2026, 8, 3, 10, 0, 0, 0, time.UTC)
	requested := int64(0)
	if workStatus == MissionWorkPending {
		requested = 1
	}
	return &MissionAggregate{
		Mission: Mission{
			ID: id, Ref: "ref-" + id, Topic: "确认口径",
			OriginSubscriptionID: "source-sub",
			OriginEndpointRef: missionEndpointRef(dingconfig.SubscriptionConfig{
				ID: "source-sub", Platform: "dingtalkdws", AgentRole: dingconfig.AgentRoleStandard,
				Source: dingconfig.SourceConfig{Type: "user", Target: "requester", Profile: "corp-test"},
			}),
			OriginItemID: "source-round", OriginRevision: 2,
			OriginMessageIDs: []string{"source-message"}, RequesterDisplayName: "请求人",
			Brief: MissionBrief{
				Goal: "确认口径并形成结论", Deliverable: "结论回复",
				CompletionCriteria:    []string{"A 口径已确认"},
				KnownResponsibilities: []MissionKnownResponsibility{{PersonQuery: "A", Responsibility: "确认口径", ExpectedEvidence: "A 的回复"}},
				RelevantContext:       "已有查询结果",
			},
			SourceEvidenceRefs: []string{"execution:query-1"},
			BeginIntentKey:     "source-sub:source-round:intent", BeginPayloadHash: "hash-1",
			Status: MissionStatusActive, Revision: 1, CreatedAt: now, UpdatedAt: now,
		},
		Work: MissionCoordinatorWork{Status: workStatus, RequestedRevision: requested, UpdatedAt: now},
	}
}

func newReplayHTTPServer(t *testing.T, server *Server) *httptest.Server {
	t.Helper()
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)
	return httpServer
}
