package bridge

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

const semanticMatchTimeout = 30 * time.Second

type semanticRule struct{ ID, Version string }

type routeRecord struct {
	ID, Stage, RoundID                                          string `json:"-"`
	SubID, MessageID, Source, Group, Profile, Hash              string
	Rule                                                        semanticRule
	Created, MessageAt, Started, Deadline, Finished, RetryAfter int64
	Main, Verified, Hit, ByRule, Skip                           bool
	Attempt, RetryCount, Calls                                  int
	DeliveryFailed                                              bool
	Error                                                       string
	QuoteID                                                     string
	Material                                                    []materialRef
	Active, Selected                                            []string
}

type semanticState struct {
	once     sync.Once
	slots    chan struct{}
	matcher  SemanticMatcher
	mu       sync.Mutex // protects scheduling only; never held during model inference
	parent   context.Context
	running  map[string]bool
	unsaved  map[string]routeWrite
	wg       sync.WaitGroup
	delivery sync.Mutex // serializes short, ordered worker handoffs
}

func (r *routeRecord) fail(kind string) {
	r.Stage = "ready"
	r.Error = kind
	r.Hit = false
	r.Finished = time.Now().UnixMilli()
}

func (e *Engine) liveCandidate(ref semanticRule, subID string) (ccBinding, bool) {
	e.ccs.mu.RLock()
	b, ok := e.ccs.byCC[ref.ID]
	e.ccs.mu.RUnlock()
	return b, ok && b.broken == "" && b.rule.Source.Kind == CCSourceConversation && b.rule.Source.Ref == subID && b.rule.State == CCStateActive && ccVersion(b.rule) == ref.Version
}

func (e *Engine) routeProfile() (dingconfig.AgentConfig, string) {
	cfg := e.Config()
	name := cfg.DefaultAgentName("router")
	profile := cfg.Agents[name]
	return profile, routingFingerprint([]any{name, profile, string(profile.APIKey)})
}

func (e *Engine) checkRoute(r routeRecord) (dingconfig.SubscriptionConfig, ccBinding, bool) {
	raw, ok := e.rawSubscription(r.SubID)
	if !ok || !raw.IsEnabled() || subscriptionRoutingIdentity(raw) != r.Source || e.cleanupPending.Load() || e.talkOwnsSource(raw) {
		return raw, ccBinding{}, false
	}
	b, ok := e.liveCandidate(r.Rule, r.SubID)
	if !ok || b.rule.When.Semantic == nil {
		return raw, b, false
	}
	cfg := deriveCCSub(raw, b)
	if !r.Main {
		cfg.Lane = dispatch.CCLane(b.rule.ID)
	}
	return cfg, b, true
}

// Semantic-only rules must never fall through to "all messages". Sender,
// authority and structured conditions remain hard gates for both paths.
func (e *Engine) classifyRoute(cfg dingconfig.SubscriptionConfig, m platformapi.Message, verified bool, identityErr error) (hit, skip bool) {
	scope := cfg.EffectiveTriggerScope()
	if scope == "none" || !e.allowedTriggerSender(cfg, m, verified, m.IsSelf, identityErr) {
		return false, true
	}
	if cfg.TriggerMatch != nil {
		ok, reason := e.evaluateTriggerNode(*cfg.TriggerMatch, m, verified)
		if !ok || reason != "" {
			return false, true
		}
	}
	hit = cfg.HasTriggerKeywords() && (verified && subscriptionHasMeKeyword(cfg) || e.matchesTriggerKeyword(cfg, m))
	return hit, !hit && identityErr != nil && scope != "all"
}

func (e *Engine) hasSemanticCC(subID string) bool {
	e.ccs.mu.RLock()
	defer e.ccs.mu.RUnlock()
	return len(e.ccs.semantic[subID]) != 0
}

// registerMessageRoutes runs on the IM event path. The return value reserves
// the default channel only when its own CC uses semantic matching.
func (e *Engine) registerMessageRoutes(base dingconfig.SubscriptionConfig, m platformapi.Message, verified bool, identityErr error, upgradeOnly bool) (bool, error) {
	e.ccs.mu.RLock()
	ids := slices.Clone(e.ccs.semantic[base.ID])
	e.ccs.mu.RUnlock()
	if len(ids) == 0 {
		return false, nil
	}
	raw, ok := e.rawSubscription(base.ID)
	if !ok || !raw.IsEnabled() {
		return true, nil
	}
	if m.ID != "" {
		// Persist first, even for direct engine submissions (outside polling).
		msgs, err := e.store.storedMessages(context.Background(), base.ID, []string{m.ID}, false)
		if err != nil {
			return false, err
		}
		if _, stored := msgs[m.ID]; !stored {
			if _, err := e.store.AppendMessagesPersisted(base.ID, []platformapi.Message{m}); err != nil {
				return false, err
			}
		}
	}
	now := time.Now()
	_, profile := e.routeProfile()
	seed := routeRecord{
		SubID: base.ID, Source: subscriptionRoutingIdentity(raw), MessageID: m.ID, Group: rand.Text(), Profile: profile,
		Created: now.UnixMilli(), Started: now.UnixMilli(), Deadline: now.Add(semanticMatchTimeout).UnixMilli(),
		MessageAt: m.CreateTimeUnixMilli, Verified: verified, Attempt: 1,
	}
	var input []routeRecord
	main := false
	for _, id := range ids {
		e.ccs.mu.RLock()
		b, found := e.ccs.byCC[id]
		e.ccs.mu.RUnlock()
		if !found || b.broken != "" || b.rule.When.Semantic == nil || b.rule.State != CCStateActive {
			continue
		}
		cfg := deriveCCSub(raw, b)
		r := seed
		r.Main = b.rule.Takeover
		if upgradeOnly && r.Main {
			continue
		}
		if !r.Main {
			if m.CreateTimeUnixMilli > 0 && m.CreateTimeUnixMilli < b.rule.CreatedAt {
				continue
			}
			cfg.Lane = dispatch.CCLane(id)
		}
		if cfg.EffectiveTriggerScope() == "none" {
			continue
		}
		main = main || r.Main
		if m.ID == "" {
			continue
		}
		r.ID = rand.Text()
		r.Rule = semanticRule{id, ccVersion(b.rule)}
		r.Hit, r.Skip = e.classifyRoute(cfg, m, verified, identityErr)
		if r.Skip && !r.Main || upgradeOnly && r.Hit && !subscriptionHasMeKeyword(cfg) {
			continue
		}
		r.ByRule = r.Hit
		r.Stage = "evaluating"
		if r.Hit || r.Skip {
			r.Stage = "ready"
			r.Finished = r.Started
		}
		if err := e.freezeContext(&r, m, cfg); err != nil {
			return false, err
		}
		input = append(input, r)
	}
	if len(input) == 0 {
		return main, nil
	}
	todo, err := e.store.registerRoutes(input, upgradeOnly)
	if err != nil {
		return main, err
	}
	e.routeChanged(base.ID)
	e.startRoutes(todo)
	if err = e.drainRoutes(base.ID); err != nil {
		return main, err
	}
	// A held IM event may represent a context-only message. Replay it even if
	// classification already finished, without spending a second model call.
	if main && !e.store.MessageInInbox(base.ID, m.ID) {
		prior, err := e.store.routes("sub_id=? AND msg_id=? AND stage IN ('closed','failed','aggregating') AND json_extract(data,'$.Main')=1", base.ID, m.ID)
		if err != nil {
			return main, err
		}
		for _, r := range prior {
			if r.Group == seed.Group || r.Error == "stale" || r.Error == "input_unavailable" || r.Error == "input_changed" {
				continue
			}
			sub, _, ok := e.checkRoute(r)
			if !ok {
				continue
			}
			if e.ccPolicy.decide(r.candidate(), r.Hit) == ccContextOnly {
				e.queueConversationMessage(sub, m, verified, false, nil)
			}
		}
	}
	return main, nil
}

func (e *Engine) routeChanged(id string) {
	e.emit("cc_routing", map[string]string{"subscription_id": id})
}

// One short-lived job per message. Unrelated CCs never wait for another
// message's model call. The matcher separately bounds actual model concurrency.
func (e *Engine) startRoutes(rows []routeRecord) {
	if len(rows) == 0 {
		return
	}
	s := &e.semantic
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx := s.parent
	if ctx == nil {
		ctx = context.Background()
	}
	key := rows[0].Group
	if ctx.Err() != nil || s.running[key] {
		return
	}
	if s.running == nil {
		s.running = map[string]bool{}
	}
	s.running[key] = true
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() { s.mu.Lock(); delete(s.running, key); s.mu.Unlock() }()
		for len(rows) > 0 && ctx.Err() == nil {
			n := 1
			// Snapshot eligibility includes the exact ordered projection of visible
			// materials. Never broaden one candidate's visibility for batching.
			for n < len(rows) && n < 16 && sameRouteBatch(rows[0], rows[n]) {
				n++
			}
			if err := e.evaluateRoutes(ctx, rows[:n]); err != nil {
				slog.Warn("cc: route processing deferred", "subscription", rows[0].SubID)
			}
			rows = rows[n:]
		}
	}()
}

func sameRouteBatch(a, b routeRecord) bool {
	return a.Calls == b.Calls && a.Stage == b.Stage && a.RetryAfter == b.RetryAfter &&
		a.Hash == b.Hash && a.Verified == b.Verified && a.QuoteID == b.QuoteID &&
		slices.Equal(a.Material, b.Material)
}

func (e *Engine) evaluateRoutes(parent context.Context, rows []routeRecord) error {
	first := rows[0]
	ctx, cancel := context.WithDeadline(parent, time.UnixMilli(first.Deadline))
	defer cancel()
	if first.Stage == "retry_wait" {
		timer := time.NewTimer(time.Until(time.UnixMilli(first.RetryAfter)))
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
	}
	profile, version := e.routeProfile()
	input := e.readRouteInput(first)
	event := input.event
	conditions := make([]MatchCondition, 0, len(rows))
	indexes := map[string]int{}
	for i, r := range rows {
		_, b, live := e.checkRoute(r)
		if !live || version != r.Profile || r.Hash != first.Hash || r.Verified != first.Verified || r.Source != first.Source || r.MessageID != first.MessageID || r.SubID != first.SubID {
			rows[i].fail("stale")
			continue
		}
		if input.problem != "" {
			rows[i].fail(input.problem)
			continue
		}
		ref := fmt.Sprintf("r%d", i+1)
		indexes[ref] = i
		conditions = append(conditions, MatchCondition{Ref: ref, Description: strings.TrimSpace(b.rule.When.Semantic.Description), ActiveRefs: r.Active})
	}
	from := first.Stage
	var beforeRetry func(time.Time) bool
	if first.RetryCount == 0 && first.Calls == 0 {
		beforeRetry = func(next time.Time) bool {
			waiting := slices.Clone(rows)
			for i := range waiting {
				if waiting[i].Error != "" {
					continue
				}
				waiting[i].Stage = "retry_wait"
				waiting[i].RetryCount = 1
				waiting[i].RetryAfter = next.UnixMilli()
			}
			if retryRouteStorage(ctx, func() error { return e.store.updateRoutes(waiting, from) }) != nil {
				return false
			}
			from = "retry_wait"
			e.routeChanged(first.SubID)
			return true
		}
	}
	canCall := func(cs []MatchCondition) []MatchCondition {
		_, ver := e.routeProfile()
		if ver != version {
			return nil
		}
		if checked := e.readRouteInput(first); checked.problem != "" {
			for _, c := range cs {
				rows[indexes[c.Ref]].fail(checked.problem)
			}
			return nil
		}
		// Check each candidate again after queueing/backoff. A changed CC must
		// neither appear in the request nor veto its still-eligible siblings.
		batch := make([]routeRecord, 0, len(cs))
		for _, c := range cs {
			r := &rows[indexes[c.Ref]]
			if _, _, ok := e.checkRoute(*r); !ok || r.Error != "" || r.Calls >= 2 {
				r.fail("stale")
				continue
			}
			batch = append(batch, *r)
		}
		if len(batch) == 0 || ctx.Err() != nil {
			return nil
		}
		// Durably reserve before I/O. Another delivery may have upgraded a
		// particular row to a rule hit while we were waiting for the slot.
		var reserved map[string]bool
		if err := retryRouteStorage(ctx, func() error {
			var err error
			reserved, err = e.store.reserveRouteCalls(batch, from)
			return err
		}); err != nil {
			return nil
		}
		allowed := make([]MatchCondition, 0, len(batch))
		for _, c := range cs {
			r := &rows[indexes[c.Ref]]
			if !reserved[r.ID] {
				r.fail("stale")
				continue
			}
			r.Calls++
			r.RetryCount = r.Calls - 1
			allowed = append(allowed, c)
		}
		return allowed
	}
	var result MatchResult
	var kind string
	if ctx.Err() != nil {
		kind = "timeout"
	} else if first.Calls >= 2 {
		kind = "network"
	} else {
		result, kind = e.matchBatch(ctx, event, conditions, beforeRetry, profile, canCall)
	}
	if parent.Err() != nil {
		return nil
	}
	_, current := e.routeProfile()
	if current != version {
		kind = "stale"
	}
	for i := range rows {
		r := &rows[i]
		if r.Error != "" {
			continue
		}
		r.Stage = "ready"
		r.Finished = time.Now().UnixMilli()
		r.RetryAfter = 0
		if !result.RetryAfter.IsZero() {
			r.RetryAfter = result.RetryAfter.UnixMilli()
		}
		if kind != "" {
			r.fail(kind)
		}
	}
	if kind == "" {
		for _, hit := range result.Matches {
			if i, ok := indexes[hit.Ref]; ok {
				rows[i].Hit = true
				rows[i].Selected = hit.ContextRefs
			}
		}
	}
	if err := retryRouteStorage(parent, func() error { return e.store.updateRoutes(rows, from) }); err != nil {
		e.deferRouteWrites(rows, from)
		return err
	}
	e.routeChanged(first.SubID)
	return e.resumeDelivery(parent, first, first.ID)
}

// A resume is only a wake-up. Never trust caller-supplied decisions, actions,
// identities or message contents. The ordered rows are the authority.
func (e *Engine) resumeDelivery(ctx context.Context, r routeRecord, wakeID string) error {
	delivery := 0
	err := retryRouteStorage(ctx, func() error {
		delivery++
		out, err := e.eventDispatcher().Submit(ctx, eventinbox.Event{
			Source: eventSourceSystem, Kind: eventKindCCResume, Scope: r.SubID, Actor: "bridge",
			SourceKey: fmt.Sprintf("cc_resume/v1/%s/%d/%d", wakeID, r.Attempt, delivery),
		}, eventinbox.PutOnce)
		if err == nil && (!out.Duplicate || out.Status == eventinbox.StatusDone) {
			return nil
		}
		return fmt.Errorf("cc: resume delivery failed")
	})
	if err != nil && ctx.Err() == nil {
		// A ready receipt is still recoverable. Never turn a failed handoff
		// into a new model request, or invalidate an already opened round.
		if saveErr := e.store.noteDeliveryFailure(r.SubID, r.ID); saveErr == nil {
			e.routeChanged(r.SubID)
		}
	}
	return err
}

func (e *Engine) drainRoutes(subID string) error {
	e.semantic.delivery.Lock()
	defer e.semantic.delivery.Unlock()
	rows, err := e.store.routes("sub_id=? AND stage IN ('evaluating','retry_wait','ready') ORDER BY seq", subID)
	if err != nil {
		return err
	}
	blocked := map[string]bool{}
	for _, r := range rows {
		if blocked[r.Rule.ID] || r.Stage != "ready" {
			blocked[r.Rule.ID] = true
			continue
		}
		if err = e.handoffRoute(r); err != nil {
			return err
		}
	}
	return nil
}

func (r routeRecord) candidate() ccCandidate {
	return ccCandidate{subID: r.SubID, messageID: r.MessageID, ccID: r.Rule.ID, takeover: r.Main}
}

func (e *Engine) handoffRoute(r routeRecord) error {
	r.DeliveryFailed = false
	sub, b, ok := e.checkRoute(r)
	input := e.readRouteInput(r)
	if input.err != nil {
		return input.err // 暂时读不到归档：结果留着，下次交付再试
	}
	if !ok || r.Created < time.Now().Add(-eventReplayWindow).UnixMilli() {
		r.fail("stale")
		r.Stage = "failed"
	} else if input.problem != "" {
		r.fail(input.problem)
		r.Stage = "failed"
	} else {
		action := e.ccPolicy.decide(r.candidate(), r.Hit)
		r.Stage = "closed"
		if action != ccIgnore {
			m := input.message
			m.IsSelf, _ = e.classifySelfMessage(m)
			var guard *routeBinding
			if action == ccTrigger {
				guard = r.triggerBinding(b, input.event)
			}
			held := e.queueConversationMessage(sub, m, r.Verified, action == ccTrigger, guard)
			if held && action == ccTrigger {
				r.Stage = "aggregating"
			}
		}
		if r.Error != "" {
			r.Stage = "failed"
		}
	}
	if err := e.store.updateRoutes([]routeRecord{r}, "ready"); err != nil {
		return err
	}
	e.routeChanged(r.SubID)
	return nil
}

func (r routeRecord) triggerBinding(b ccBinding, event MatchEvent) *routeBinding {
	guard := &routeBinding{ID: r.ID, CCID: b.rule.ID, Version: r.Rule.Version, StandID: b.rule.StandID, At: time.UnixMilli(r.Created)}
	if !r.Main {
		for i, h := range event.Context {
			if slices.Contains(r.Selected, h.Ref) {
				guard.Context = append(guard.Context, routeBackground{MessageID: r.Material[i].ID, TriggerID: r.MessageID, Text: h.Text})
			}
		}
	}
	return guard
}
