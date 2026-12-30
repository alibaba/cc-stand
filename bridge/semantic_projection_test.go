package bridge

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func (e *Engine) routeInput(r routeRecord) (platformapi.Message, MatchEvent, bool) {
	input := e.readRouteInput(r)
	return input.message, input.event, input.problem == ""
}

func TestSemanticHistoryPlatformGap(t *testing.T) {
	for _, scenario := range []string{"match", "miss", "platform", "profile", "conversation", "content"} {
		t.Run(scenario, func(t *testing.T) {
			e, sub, side := routeFixture(t)
			now := time.Now().UnixMilli()
			current := platformapi.Message{ID: "trigger", Platform: sub.Platform, ConversationID: sub.Source.Target,
				Content: "please check", IsSelf: true, CreateTimeUnixMilli: now}
			stored := current
			stored.Platform, stored.IsSelf = "", false
			history := platformapi.Message{ID: "h", ConversationID: current.ConversationID, Content: "context", CreateTimeUnixMilli: now - 2}
			quote := platformapi.Message{ID: "q", ConversationID: current.ConversationID, Content: "quoted", CreateTimeUnixMilli: now - 1}
			current.QuotedMessage = &platformapi.QuotedMessage{ID: quote.ID, Content: quote.Content}
			stored.QuotedMessage = current.QuotedMessage
			switch scenario {
			case "platform":
				stored.Platform = "other"
			case "profile":
				stored.Profile = "other"
			case "conversation":
				stored.ConversationID = "other"
			case "content":
				stored.Content += " edited"
			}
			e.store.AppendMessages(sub.ID, []platformapi.Message{history, quote, stored})
			var calls atomic.Int32
			e.semantic.matcher = routeMatcherFunc(func(_ context.Context, event MatchEvent, cs []MatchCondition) (MatchResult, error) {
				calls.Add(1)
				if event.Quote != "quoted" || len(event.Context) != 1 || event.Context[0].Text != "context" {
					t.Error("same-conversation quote or context lost")
				}
				if scenario == "match" {
					return MatchResult{Matches: []MatchHit{{Ref: cs[0].Ref, ContextRefs: []string{"h1"}}}}, nil
				}
				return MatchResult{}, nil
			})
			if err := e.submitMessage(context.Background(), sub, current, false); err != nil {
				t.Fatal(err)
			}
			e.semantic.wg.Wait()
			rows := e.routeSnapshot([]ccChoice{e.consoleCCChoice(side)})[side.ID]
			if len(rows) != 1 {
				t.Fatalf("got %d records", len(rows))
			}
			d := rows[0]
			pending := routePending(routedWorker(e, sub, side))
			switch scenario {
			case "match":
				if calls.Load() != 1 || d.Status != "matched" || len(pending) != 1 || pending[0] != current.ID {
					t.Fatalf("expected one hit, calls=%d status=%s error=%s", calls.Load(), d.Status, d.ErrorKind)
				}
			case "miss":
				if calls.Load() != 1 || d.Status != "unmatched" || d.ErrorKind != "" || d.Retryable || len(pending) != 0 {
					t.Fatalf("expected normal miss, calls=%d status=%s error=%s", calls.Load(), d.Status, d.ErrorKind)
				}
			default:
				if calls.Load() != 0 || d.Retryable || len(pending) != 0 || e.retryRoute(side.ID, d.ID) == nil {
					t.Fatal("conflicting input accepted")
				}
			}
			if e.store.StoredMessages(sub.ID, []string{current.ID})[current.ID].Platform != stored.Platform {
				t.Fatal("changed history on disk")
			}
		})
	}
}

func TestSemanticRetryAfterHistoryPlatformRepair(t *testing.T) {
	e, sub, side := routeFixture(t)
	now := time.Now().UnixMilli()
	msg := platformapi.Message{ID: "m", Platform: sub.Platform, ConversationID: sub.Source.Target, Content: "question", CreateTimeUnixMilli: now}
	_, profile := e.routeProfile()
	r := routeRecord{ID: "prior", Group: "g", SubID: sub.ID, Source: subscriptionRoutingIdentity(sub), MessageID: msg.ID, Profile: profile,
		Rule: semanticRule{side.ID, ccVersion(side)}, Created: now, MessageAt: now, Started: now, Finished: now + 5, Attempt: 1, Stage: "failed", Error: "stale"}
	if err := e.freezeContext(&r, msg, sub); err != nil {
		t.Fatal(err)
	}
	stored := msg
	stored.Platform = ""
	e.store.AppendMessages(sub.ID, []platformapi.Message{stored})
	if _, err := e.store.registerRoutes([]routeRecord{r}, false); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	e.semantic.matcher = routeMatcherFunc(func(context.Context, MatchEvent, []MatchCondition) (MatchResult, error) {
		calls.Add(1)
		return MatchResult{}, nil
	})
	choices := []ccChoice{e.consoleCCChoice(side)}
	rows := e.routeSnapshot(choices)[side.ID]
	if len(rows) != 1 || !rows[0].Retryable || rows[0].ErrorKind != "platform_missing" || calls.Load() != 0 {
		t.Fatalf("unexpected repair preview: %+v", rows)
	}
	for _, change := range []func(*routeRecord){
		func(x *routeRecord) { x.Profile = "other" },
		func(x *routeRecord) { x.Rule.Version = "other" },
		func(x *routeRecord) { x.Source = "other" },
		func(x *routeRecord) { x.Calls = 1 },
		func(x *routeRecord) { x.Created = time.Now().Add(-eventReplayWindow - time.Second).UnixMilli() },
		func(x *routeRecord) { x.RoundID = "opened" },
	} {
		other := r
		change(&other)
		if e.routeDecision(other, time.Now()).Retryable {
			t.Fatal("stale record became retryable")
		}
	}
	stored.Profile = "other"
	if err := e.store.UpdateMessages(sub.ID, []platformapi.Message{stored}); err != nil {
		t.Fatal(err)
	}
	if e.retryRoute(side.ID, r.ID) == nil || calls.Load() != 0 {
		t.Fatal("retry crossed account boundary")
	}
	stored.Profile = ""
	if err := e.store.UpdateMessages(sub.ID, []platformapi.Message{stored}); err != nil {
		t.Fatal(err)
	}
	if err := e.retryRoute(side.ID, r.ID); err != nil {
		t.Fatal(err)
	}
	e.semantic.wg.Wait()
	rows = e.routeSnapshot(choices)[side.ID]
	if len(rows) != 1 || rows[0].Status != "unmatched" || rows[0].Retryable || calls.Load() != 1 || e.retryRoute(side.ID, r.ID) == nil {
		t.Fatalf("retry not independent: %+v", rows)
	}
}

func TestRouteRetryIsolatesChangedCandidate(t *testing.T) {
	for _, scenario := range []string{"paused", "verified_mention"} {
		t.Run(scenario, func(t *testing.T) {
			e, sub, side := routeFixture(t)
			main := mustTakeoverCC(t, e.store, sub.ID)
			main.When = CCWhen{TriggerScope: "all", Semantic: &dingconfig.SemanticTrigger{Description: "   active   "}}
			main = mustPutCCRule(t, e.store, main)
			side.When.TriggerKeywords = []string{"{me}"}
			side = mustPutCCRule(t, e.store, side)
			e.reloadCCs()

			var calls atomic.Int32
			started, release := make(chan struct{}), make(chan struct{})
			e.semantic.matcher = routeMatcherFunc(func(ctx context.Context, _ MatchEvent, cs []MatchCondition) (MatchResult, error) {
				if calls.Add(1) == 1 {
					if len(cs) != 2 {
						t.Errorf("initial candidates = %v", cs)
					}
					close(started)
					select {
					case <-ctx.Done():
						return MatchResult{}, ctx.Err()
					case <-release:
						return MatchResult{}, &matchFailure{kind: "service"}
					}
				}
				if len(cs) != 1 || cs[0].Description != "active" {
					t.Errorf("unexpected retry candidates = %v", cs)
					return MatchResult{}, errMatchRejected
				}
				return MatchResult{Matches: []MatchHit{{Ref: cs[0].Ref}}}, nil
			})
			msg := platformapi.Message{ID: "question", Content: "check", CreateTimeUnixMilli: time.Now().UnixMilli()}
			if err := e.submitMessage(context.Background(), sub, msg, false); err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("no model request")
			}
			if scenario == "paused" {
				side.State = CCStatePaused
				mustPutCCRule(t, e.store, side)
				e.reloadCCs()
			} else if err := e.submitMessage(context.Background(), sub, msg, true); err != nil {
				t.Fatal(err)
			}
			close(release)
			e.semantic.wg.Wait()
			if calls.Load() != 2 || len(routePending(routedWorker(e, sub, main))) != 1 {
				t.Fatal("change to one candidate blocked its sibling")
			}
			rows, err := e.store.routes("cc_id=?", side.ID)
			if err != nil || len(rows) != 1 {
				t.Fatalf("missing side decision: %+v %v", rows, err)
			}
			if scenario == "paused" {
				if rows[0].Error != "stale" || rows[0].Calls != 1 {
					t.Fatalf("paused candidate spent a retry: %+v", rows[0])
				}
			} else if !rows[0].ByRule || rows[0].Calls != 0 || len(routePending(routedWorker(e, sub, side))) != 1 {
				t.Fatalf("late mention was lost: %+v", rows[0])
			}
		})
	}
}

func TestRouteQuoteIsScopedAndFrozen(t *testing.T) {
	for _, scenario := range []string{"excerpt", "budget", "missing", "different_profile", "different_conversation", "different_platform", "mismatch", "newer", "cleared"} {
		t.Run(scenario, func(t *testing.T) {
			e, sub, _ := routeFixture(t)
			at := time.Now().UnixMilli()
			original := platformapi.Message{ID: "origin", Content: "before quoted after", CreateTimeUnixMilli: at - 301000}
			current := platformapi.Message{ID: "current", Content: "question", CreateTimeUnixMilli: at,
				QuotedMessage: &platformapi.QuotedMessage{ID: original.ID, Content: "quoted"}}
			want := ""
			switch scenario {
			case "excerpt", "cleared":
				want = "quoted"
			case "budget":
				current.Content = strings.Repeat("字", routeTextLimit-3)
				want = "qu…"
			case "different_profile":
				original.Profile = "other"
			case "different_conversation":
				original.ConversationID = "other"
			case "different_platform":
				original.Platform = "other"
			case "mismatch":
				original.Content = "different"
			}
			switch scenario {
			case "missing":
				e.store.AppendMessages(sub.ID, []platformapi.Message{current})
			case "newer":
				e.store.AppendMessages(sub.ID, []platformapi.Message{current, original})
			default:
				e.store.AppendMessages(sub.ID, []platformapi.Message{original, current})
			}
			r := routeRecord{SubID: sub.ID, MessageID: current.ID, Stage: "evaluating"}
			if err := e.freezeContext(&r, current, sub); err != nil {
				t.Fatal(err)
			}
			msg, event, ok := e.routeInput(r)
			if !ok || event.Quote != want || len(event.Context) != 0 || len([]rune(event.Text+event.Quote)) > routeTextLimit {
				t.Fatalf("invalid quote projection: ok=%v quote=%q context=%v", ok, event.Quote, event.Context)
			}
			if want == "" && msg.QuotedMessage != nil || want != "" && (msg.QuotedMessage == nil || msg.QuotedMessage.Content != want) {
				t.Fatalf("stacked delivery quote=%v want %q", msg.QuotedMessage, want)
			}
			r.Main = true
			main, _, ok := e.routeInput(r)
			if !ok || main.QuotedMessage == nil || main.QuotedMessage.Content != "quoted" {
				t.Fatal("router changed the takeover conversation")
			}
			if scenario == "cleared" {
				e.store.mu.Lock()
				e.store.cleanupCutoffs[sub.ID] = time.UnixMilli(at - 1)
				e.store.mu.Unlock()
				if _, _, ok = e.routeInput(r); ok {
					t.Fatal("cleared quote was still available to a retry")
				}
			}
			if scenario == "excerpt" {
				original.Content += " altered"
				if err := e.store.UpdateMessages(sub.ID, []platformapi.Message{original}); err != nil {
					t.Fatal(err)
				}
				if _, _, ok = e.routeInput(r); ok {
					t.Fatal("changed quote passed revalidation")
				}
			}
		})
	}
}
