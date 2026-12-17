package bridge

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// errConfigIncrementUnchanged is returned by a commit mutate closure when the
// live config already contains every requested increment. The commit then
// skips persistence and broadcast entirely: quiet cycles stay quiet.
var errConfigIncrementUnchanged = errors.New("bridge: config increment unchanged")

// pollCycle is one PollOnce cycle's private view of the subscription config.
// The cycle routes and matches against this snapshot; it never holds the
// config authority lock across DWS, attachment or message reads. Narrow
// discoveries (learned conversation IDs, legacy profile repairs, default
// auto-subscriptions) are committed back through commitConfigIncrement, which
// persists before publishing so a failed save leaves zero runtime divergence.
type pollCycle struct {
	cfg *dingconfig.Config
}

// beginPollCycle snapshots the live config under a short config read lease.
func (e *Engine) beginPollCycle() *pollCycle {
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	return &pollCycle{cfg: e.cfg.Clone()}
}

// refreshFromLive replaces the cycle snapshot with the latest committed
// config. Narrow increment commits call it after publishing so the rest of the
// cycle routes on fresh state, including discoveries committed by other
// writers between snapshot and commit.
func (e *Engine) refreshCycleFromLive(cycle *pollCycle) {
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	cycle.cfg = e.cfg.Clone()
}

// cycleSubscriptionByID finds a subscription in the cycle snapshot.
func cycleSubscriptionByID(cfg *dingconfig.Config, id string) (dingconfig.SubscriptionConfig, bool) {
	for _, sub := range cfg.Subscriptions {
		if sub.ID == id {
			return sub, true
		}
	}
	return dingconfig.SubscriptionConfig{}, false
}

// cycleSubscriptionIndexByID returns the index of id in the cycle snapshot, or -1.
func cycleSubscriptionIndexByID(cfg *dingconfig.Config, id string) int {
	for i, sub := range cfg.Subscriptions {
		if sub.ID == id {
			return i
		}
	}
	return -1
}

// dispatchAuthorized re-reads the live subscription right before enqueue,
// proactive round or reaction side effects. The cycle routed on its snapshot;
// a concurrent config save may have deleted, disabled or re-routed the
// subscription in the meantime. Fenced messages stay persisted and seen with
// the cursor already converged, so the next cycle does not replay them.
func (e *Engine) dispatchAuthorized(cycle *pollCycle, subID string) bool {
	if snapshot, ok := cycleSubscriptionByID(cycle.cfg, subID); ok && e.talkOwnsSource(snapshot) {
		return false
	}
	e.pollMu.RLock()
	live, ok := e.subscriptionWithConfigLockHeld(subID)
	e.pollMu.RUnlock()
	if !ok || !live.IsEnabled() {
		return false
	}
	snap, ok := cycleSubscriptionByID(cycle.cfg, subID)
	if !ok {
		// Created and committed within this cycle (default discovery or group
		// command); the live read above is authoritative.
		return true
	}
	if snap.Platform != live.Platform ||
		snap.Source.Type != live.Source.Type ||
		snap.Source.Target != live.Source.Target ||
		snap.Source.TargetOpenID != live.Source.TargetOpenID ||
		snap.Source.Profile != live.Source.Profile {
		return false
	}
	return true
}

// commitConfigIncrement applies one narrow, additive config mutation: clone
// live, mutate, validate, persist, then publish to memory and broadcast.
// Persistence happens before publication, so a failed save leaves the runtime
// exactly where it was and the caller can abort without advancing cursors.
//
// mutate must only add or fill state (never overwrite user values), must not
// retain the clone, and must not perform DWS or other external calls. The
// broadcast is emitted after the write lock is released.
func (e *Engine) commitConfigIncrement(mutate func(next *dingconfig.Config) error) error {
	return e.commitConfigIncrementPersisted(mutate, nil)
}

// commitConfigIncrementPersisted is commitConfigIncrement with an explicit
// persistence hook. persist is nil when the caller wants the engine's
// configured saver; HTTP fork passes the server's injected saver so failure
// harnesses stay authoritative for both entry points.
func (e *Engine) commitConfigIncrementPersisted(mutate func(next *dingconfig.Config) error, persist func(*dingconfig.Config) error) error {
	e.pollMu.Lock()
	next := e.cfg.Clone()
	if err := mutate(next); err != nil {
		e.pollMu.Unlock()
		if errors.Is(err, errConfigIncrementUnchanged) {
			return nil
		}
		return err
	}
	next.ApplyDefaults()
	if err := next.Validate(); err != nil {
		e.pollMu.Unlock()
		return fmt.Errorf("validate config increment: %w", err)
	}
	candidates, err := buildPlatforms(next, e.cfg, e.platforms, e.platformRegistry)
	if err != nil {
		e.pollMu.Unlock()
		return err
	}
	if persist == nil {
		persist = e.saveConfig
	}
	if persist != nil {
		if err := persist(next); err != nil {
			e.pollMu.Unlock()
			return err
		}
	}
	*e.cfg = *next
	e.publishPlatforms(candidates)
	snapshot := e.cfg.Clone()
	e.subscriptionSourcesDirty = false
	e.pollMu.Unlock()
	if fn := e.broadcastFunc(); fn != nil {
		fn("subscriptions_changed", snapshot.Subscriptions)
		fn("config_changed", snapshot)
	}
	return nil
}

// commitLearnedConversationIDs fills only subscriptions whose live
// conversation ID is still empty; a value the user saved concurrently always
// wins. A learned ID already bound to any other subscription is rejected:
// conversation-ID matching is the highest-priority single-chat route, so a
// duplicate binding would let a config-order-earlier subscription permanently
// steal another subscription's chat
// (docs/bug-self-subscription-conversation-steal.md). It returns true when
// anything was committed.
func (e *Engine) commitLearnedConversationIDs(learned map[string]string) (bool, error) {
	if len(learned) == 0 {
		return false, nil
	}
	changed := false
	err := e.commitConfigIncrement(func(next *dingconfig.Config) error {
		changed = false
		owned := map[string]struct{}{}
		for i := range next.Subscriptions {
			src := next.Subscriptions[i].Source
			if src.ConversationID != "" {
				owned[platformapi.AccountKey(platformapi.AccountKey(next.Subscriptions[i].Platform, src.Profile), src.ConversationID)] = struct{}{}
			}
			if src.Type == "group" && src.Target != "" {
				owned[platformapi.AccountKey(platformapi.AccountKey(next.Subscriptions[i].Platform, src.Profile), src.Target)] = struct{}{}
			}
		}
		for i := range next.Subscriptions {
			sub := &next.Subscriptions[i]
			id, ok := learned[sub.ID]
			if !ok || id == "" {
				continue
			}
			if sub.Source.Type != "user" || sub.Source.ConversationID != "" {
				continue
			}
			if _, taken := owned[platformapi.AccountKey(platformapi.AccountKey(sub.Platform, sub.Source.Profile), id)]; taken {
				slog.Warn("reject learned conversation ID already bound to another subscription", "subscription_id", sub.ID)
				continue
			}
			sub.Source.ConversationID = id
			owned[platformapi.AccountKey(platformapi.AccountKey(sub.Platform, sub.Source.Profile), id)] = struct{}{}
			changed = true
		}
		if !changed {
			return errConfigIncrementUnchanged
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// commitAddedDefaultSubscriptions commits default auto-subscriptions
// discovered by a poll cycle as a narrow increment. Every candidate is
// re-judged against the LIVE config under the config write lock: a candidate
// is only accepted when its discovery rule is still enabled, its ID is still
// absent and its stable conversation identity is still unowned. Candidates
// that a concurrent save disabled, deleted or pre-empted are dropped without
// side effects.
//
// Workspace directories are prepared inside the commit critical section, only
// for accepted candidates; when persistence fails they are removed again, so
// a failed save publishes nothing to memory and leaves no residual workspace.
// Each committed subscription gets its own Stand and takeover CC before this
// returns, i.e. before the cycle can enqueue its first message.
// It returns the subscriptions that were actually committed.
func (e *Engine) commitAddedDefaultSubscriptions(candidates []dingconfig.SubscriptionConfig) ([]dingconfig.SubscriptionConfig, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	dataDir := e.runtimeConfigSnapshot().DataDir
	var committed []dingconfig.SubscriptionConfig
	var preparedDirs []string
	rollback := func() {
		for _, dir := range preparedDirs {
			if removeErr := os.RemoveAll(dir); removeErr != nil {
				slog.Warn("rollback auto subscription workspace after failed commit", "path", dir, "error", removeErr)
			}
		}
	}
	err := e.commitConfigIncrement(func(next *dingconfig.Config) error {
		committed = nil
		for _, dir := range preparedDirs {
			_ = os.RemoveAll(dir)
		}
		preparedDirs = nil
		existingIDs := make(map[string]struct{}, len(next.Subscriptions))
		existingConversations := make(map[string]struct{}, len(next.Subscriptions))
		for _, sub := range next.Subscriptions {
			existingIDs[sub.ID] = struct{}{}
			if identity := defaultSubscriptionConversationIdentity(sub.Source); identity != "" {
				existingConversations[identity] = struct{}{}
			}
		}
		for _, sub := range candidates {
			if _, exists := existingIDs[sub.ID]; exists {
				continue
			}
			if identity := defaultSubscriptionConversationIdentity(sub.Source); identity != "" {
				if _, exists := existingConversations[identity]; exists {
					continue
				}
			}
			// Live rule gate: a concurrent save may have disabled the discovery
			// rule after the cycle snapshot was taken. The cycle must not add
			// subscriptions the current config no longer authorizes.
			rule, _, allowed := defaultSubscriptionRuleForConfig(next, sub.Source)
			if !allowed {
				continue
			}
			// Resolve defaults from the live commit snapshot, not the discovery cycle.
			sub.ProxyAgent = next.DefaultAgentName("proxy")
			sub.ExecutionAgent = next.DefaultAgentName("execution")
			applyDefaultRuleToSubscription(&sub, rule)
			if _, err := writeInitialMemoryWorkspace(ProxyWorkDir(dataDir, sub.ID), sub, nil, time.Now(), time.Now()); err != nil {
				return fmt.Errorf("initialize auto subscription memory for %q: %w", sub.ID, err)
			}
			preparedDirs = append(preparedDirs, ProxyWorkDir(dataDir, sub.ID))
			if identity := defaultSubscriptionConversationIdentity(sub.Source); identity != "" {
				existingConversations[identity] = struct{}{}
			}
			existingIDs[sub.ID] = struct{}{}
			next.Subscriptions = append(next.Subscriptions, sub)
			committed = append(committed, sub)
		}
		if len(committed) == 0 {
			return errConfigIncrementUnchanged
		}
		return nil
	})
	if err != nil {
		rollback()
		return nil, err
	}
	// 对话一建立就交给它的 Stand：先建好接管 CC，这一轮才把它的第一条消息送进去。
	for _, sub := range committed {
		if _, err := e.ensureConversationCC(sub, ccSeedDefaultRule); err != nil && !errors.Is(err, errCCWorkspaceUnavailable) {
			slog.Warn("cc: ensure takeover for new conversation", "subscription", sub.ID, "error", err)
		}
	}
	return committed, nil
}

// defaultSubscriptionRuleForConfig evaluates the default subscription rules of
// an arbitrary config snapshot for one source. It is the live-config gate used
// by commitAddedDefaultSubscriptions; the cycle-local routing keeps using the
// cycle snapshot variant.
func defaultSubscriptionRuleForConfig(cfg *dingconfig.Config, source dingconfig.SourceConfig) (dingconfig.DefaultSubscriptionRule, string, bool) {
	switch source.Type {
	case "user":
		rule := cfg.Runtime.DefaultSubscriptions.Direct
		return rule, dingconfig.DefaultSubscriptionKindDirect, rule.Enabled
	case "group":
		rule := cfg.Runtime.DefaultSubscriptions.GroupMentions
		return rule, dingconfig.DefaultSubscriptionKindGroupMentions, rule.Enabled
	default:
		return dingconfig.DefaultSubscriptionRule{}, "", false
	}
}

// pollCycleMuOwnership documents the lock model:
//
//	pollCycleMu (sync.Mutex) serializes PollOnce cycles and every in-cycle
//	  subscription creation (group commands), and guards the poll state maps
//	  (profilePollBackoffs, profileCollectorLastRun, unreadConversationState).
//	pollMu (sync.RWMutex) remains the short config authority lock: snapshots,
//	  narrow increments and server config writes. Action plan commit/claim keeps
//	  re-reading the subscription under pollMu.RLock.
//
// Lock order is pollCycleMu -> pollMu; the reverse is forbidden. commitConfigIncrement
// takes pollMu itself and must not be called while holding it.
