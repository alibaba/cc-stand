package bridge

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

type routeWorkerMatcher func(MatchEvent, MatchCondition) MatchResult

func (m routeWorkerMatcher) Match(_ context.Context, event MatchEvent, candidates []MatchCondition) (MatchResult, error) {
	if len(candidates) != 1 {
		return MatchResult{}, fmt.Errorf("got %d candidates, want one", len(candidates))
	}
	return m(event, candidates[0]), nil
}

// Advance the installed timer only after all input has arrived. No sleeps
// between messages or assumptions about the model/SQLite completion time.
func routeWorkerTick(t *testing.T, w *subWorker, want ...string) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.hasTrigger || w.timer == nil || len(w.pendingMsgs) != len(want) || !slices.Equal(w.pendingTriggerIDs, want) {
		t.Fatalf("pending %d messages, triggers=%v timer=%v, want %v", len(w.pendingMsgs), w.pendingTriggerIDs, w.timer != nil, want)
	}
	w.timer.Reset(0)
}

func TestRouteWorkerAggregationAndContinuation(t *testing.T) {
	for _, steer := range []bool{true, false} {
		t.Run(fmt.Sprintf("steer=%v", steer), func(t *testing.T) {
			agent := &stubAgent{steerable: steer, behaviors: []stubBehavior{
				{hang: true}, {respond: func(string) string { return "已确认" }},
			}}
			e, sub, rule, w := routeWorkerFixture(t, agent)
			const (
				venue        = "一号会议室"
				chat         = "午餐我自己订"
				first        = "请确认明天的安排"
				follow       = "改期到周五"
				irrelevant   = "咖啡已送到"
				updatedVenue = "换到二号会议室"
				correction   = "刚才说错了，是周四"
			)
			var calls []string
			e.semantic.matcher = routeWorkerMatcher(func(ev MatchEvent, c MatchCondition) MatchResult {
				calls = append(calls, ev.Text)
				hit := MatchHit{Ref: c.Ref, ContextRefs: []string{}}
				switch ev.Text {
				case first:
					for _, h := range ev.Context {
						if h.Text == venue {
							hit.ContextRefs = append(hit.ContextRefs, h.Ref)
						}
					}
					if len(ev.Context) != 2 || len(hit.ContextRefs) != 1 {
						t.Errorf("missing recent context: %+v", ev.Context)
					}
				case correction:
					// Both the first trigger and latest related input are now
					// outside the ordinary five-minute context window.
					var active []string
					for _, h := range ev.Context {
						if h.Text == updatedVenue || h.Text == first || h.Text == follow {
							hit.ContextRefs = append(hit.ContextRefs, h.Ref)
						}
						if slices.Contains(c.ActiveRefs, h.Ref) {
							active = append(active, h.Text)
						}
					}
					if !slices.Equal(active, []string{first, follow}) {
						t.Errorf("active=%v", active)
					}
				case irrelevant:
					return MatchResult{Matches: []MatchHit{}}
				default:
					t.Errorf("unexpected model call for %q", ev.Text)
				}
				return MatchResult{Matches: []MatchHit{hit}}
			})
			at := time.Now().UnixMilli() + 10
			msg := func(id, text string, offset int64) platformapi.Message {
				m := testMessage(id, text)
				m.CreateTimeUnixMilli = at + offset
				return m
			}
			e.store.AppendMessages(sub.ID, []platformapi.Message{msg("h1", venue, -2), msg("h2", chat, -1)})
			push := func(m platformapi.Message) {
				t.Helper()
				if err := e.submitMessage(context.Background(), sub, m, false); err != nil {
					t.Fatal(err)
				}
				e.semantic.wg.Wait()
			}
			push(msg("one", first, 0))
			push(msg("two", follow, 1))
			if agent.promptCount() != 0 || !slices.Equal(calls, []string{first}) {
				t.Fatal("rule bypassed aggregation or invoked the model")
			}
			routeWorkerTick(t, w, "one", "two")
			waitFor(t, roundTestTimeout, func() bool { return agent.promptCount() == 1 }, "aggregated routed task")
			choice := e.consoleCCChoice(rule)
			if choice.ActiveTask == nil {
				t.Fatal("routed task not active")
			}
			id := choice.ActiveTask.ID
			before := e.store.ItemSnapshot(id)
			if !routedConversation(before) || len(before.RouteIDs) != 2 || !slices.Equal(before.routeBackgroundTexts(before.AllMessages()), []string{venue}) {
				t.Fatalf("incorrect initial routed round: %+v", before)
			}
			agent.mu.Lock()
			prompt := agent.prompts[0]
			agent.mu.Unlock()
			in, err := parseProxyTurnInput(prompt)
			if err != nil || !slices.Equal(in.RoutedContext, []string{venue}) || strings.Contains(prompt, chat) || len(in.ConversationMessages.Messages) != 2 {
				t.Fatalf("selected background must be isolated from trigger messages: %v", err)
			}

			push(msg("three", irrelevant, 2))
			w.mu.Lock()
			pending := len(w.pendingMsgs) > 0 || w.hasTrigger || w.timer != nil
			w.mu.Unlock()
			if pending || e.store.ItemSnapshot(id).CurrentRevision() != before.CurrentRevision() || agent.steerCount() != 0 || agent.promptCount() != 1 {
				t.Fatal("unmatched message changed the active round")
			}

			later := (6 * time.Minute).Milliseconds()
			e.store.AppendMessages(sub.ID, []platformapi.Message{msg("h3", updatedVenue, later-1)})
			last := msg("four", correction, later)
			push(last)
			routeWorkerTick(t, w, "four")
			waitFor(t, roundTestTimeout, func() bool { return e.store.ItemSnapshot(id).Status == StatusPendingReply }, "same routed round to finish")
			after := e.store.ItemSnapshot(id)
			if len(e.store.ListInbox()) != 1 || len(after.RouteIDs) != 3 || after.DeliveredMsgCount != 3 ||
				!slices.Equal(after.routeBackgroundTexts(after.AllMessages()), []string{venue, updatedVenue}) ||
				!slices.Equal(after.routeBackgroundTexts(after.AllMessages()[2:]), []string{updatedVenue}) ||
				!slices.Equal(after.TriggeredMessageIDs, []string{"one", "two", "four"}) || len(after.AllMessages()) != 3 {
				t.Fatalf("continuation lost inputs or opened another round: %+v", after)
			}
			var delta string
			if steer {
				if agent.steerCount() != 1 || agent.promptCount() != 1 {
					t.Fatal("expected same-turn steer")
				}
				delta = agent.steerPrompts()[0]
			} else {
				if agent.steerCount() != 0 || agent.promptCount() != 2 {
					t.Fatal("expected interrupt and re-entry")
				}
				agent.mu.Lock()
				delta = agent.prompts[1]
				agent.mu.Unlock()
			}
			if !strings.Contains(delta, correction) || !strings.Contains(delta, updatedVenue) || strings.Contains(delta, irrelevant) || strings.Contains(delta, chat) {
				t.Fatal("incorrect continuation context")
			}
			push(last)
			if !slices.Equal(calls, []string{first, irrelevant, correction}) {
				t.Fatalf("matcher calls=%v", calls)
			}
			for _, triggerID := range after.TriggeredMessageIDs {
				if e.store.MessageInInbox(sub.ID, triggerID) {
					t.Fatal("extra CC consumed the main channel's message")
				}
			}
			rows, err := e.store.routes("cc_id=? ORDER BY seq", rule.ID)
			if err != nil || len(rows) != 4 {
				t.Fatalf("receipts=%d, err=%v", len(rows), err)
			}
			for i, r := range rows {
				wantStage := []string{"opened", "opened", "closed", "resumed"}[i]
				if r.Stage != wantStage || (i != 2 && r.RoundID != id) || (i == 2 && r.RoundID != "") {
					t.Errorf("receipt %s = %s %s, want %s", r.MessageID, r.Stage, r.RoundID, wantStage)
				}
			}
		})
	}
}

func routeWorkerFixture(t *testing.T, agent *stubAgent) (*Engine, dingconfig.SubscriptionConfig, CCRule, *subWorker) {
	t.Helper()
	const agentType = "synthetic-routed-worker"
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) { return agent, nil })
	s, store, _ := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, _ tree.Workspace, _ *Store) {
		cfg.Agents = map[string]dingconfig.AgentConfig{"subscription_proxy": {Type: agentType}, "execution": {Type: agentType}}
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{ccTestSubscription("g1", "Group", "group")}
		cfg.Runtime.AllowCrossSubscriptionCoordination = false
	})
	e := s.engine
	e.SetBatchWindow(time.Hour)
	sub, _ := e.rawSubscription("g1")
	main := mustTakeoverCC(t, store, sub.ID)
	main.When = CCWhen{TriggerScope: dingconfig.TriggerScopeNone}
	mustPutCCRule(t, store, main)
	side := mustPutCCRule(t, store, CCRule{ID: "cc_side", StandID: main.StandID, Folder: "日程", Source: main.Source,
		When: CCWhen{TriggerScope: dingconfig.TriggerScopeAll, TriggerKeywords: []string{"改期"}, Semantic: &dingconfig.SemanticTrigger{Description: "需要确认时间或地点"}}})
	e.reloadCCs()
	lane := sub
	lane.Lane = dispatch.CCLane(side.ID)
	w := e.workerFor(lane)
	t.Cleanup(func() {
		e.semantic.wg.Wait()
		w.mu.Lock()
		id := w.activeProxy
		if w.timer != nil {
			w.timer.Stop()
		}
		w.mu.Unlock()
		if id != "" {
			e.interruptTurnForItem(sub.ID, "proxy", id)
		}
		drainEngine(e)
	})
	return e, sub, side, w
}
