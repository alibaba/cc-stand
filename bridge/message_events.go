package bridge

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

const (
	messageEventFallbackInterval = 5 * time.Second
	messageEventHintLimit        = 256
	messageEventScanBudget       = 16
)

type messageEventTarget struct {
	platform, profile string
	adapter           *dingtalkdws.Adapter
}

func (t messageEventTarget) key() string { return profileCollectorKey(t.platform, t.profile, "events") }

type pendingMessageEvent struct {
	event    dingtalkdws.MessageEvent
	revision uint64
}

type messageEventConsumer struct {
	target   messageEventTarget
	cancel   context.CancelFunc
	wanted   bool
	ready    bool
	revision uint64
	resync   uint64
	pending  map[string]pendingMessageEvent
}

// All callbacks only write bounded hints under mu. PollOnce remains the sole
// owner of history, cursors, failure backoff, configuration and dispatch.
type messageEventLifecycle struct {
	mu       sync.Mutex
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	stopped  bool
	entries  map[string]*messageEventConsumer
	stopOnce sync.Once
	dataDir  string
}

func (e *Engine) startMessageEvents(parent context.Context, dataDir string) *messageEventLifecycle {
	ctx, cancel := context.WithCancel(parent)
	l := &messageEventLifecycle{ctx: ctx, cancel: cancel, entries: map[string]*messageEventConsumer{}, dataDir: dataDir}
	if previous := e.messageEvents.Swap(l); previous != nil {
		previous.stop()
	}
	return l
}

func (e *Engine) stopMessageEvents(l *messageEventLifecycle) {
	l.stop()
	e.messageEvents.CompareAndSwap(l, nil)
}

func (l *messageEventLifecycle) stop() {
	l.stopOnce.Do(func() {
		l.mu.Lock()
		l.stopped = true
		l.cancel()
		l.mu.Unlock()
		l.wg.Wait()
	})
}

func (l *messageEventLifecycle) syncTargets(targets []messageEventTarget) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped || l.ctx.Err() != nil {
		return
	}
	wanted := map[string]string{}
	for _, target := range targets {
		if !target.adapter.MessageEvents {
			continue
		}
		key := target.key()
		wanted[key] = target.adapter.DWSBin
		if _, exists := l.entries[key]; exists {
			continue
		}
		ctx, cancel := context.WithCancel(l.ctx)
		entry := &messageEventConsumer{target: target, cancel: cancel, wanted: true, pending: map[string]pendingMessageEvent{}}
		l.entries[key] = entry
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			selector, err := target.adapter.MessageEventProfile(ctx, target.profile)
			if err != nil {
				slog.Warn("message event profile unresolved; polling fallback active", "platform", target.platform, "profile", target.profile)
				return
			}
			release, err := l.claimStartup(selector)
			if err != nil {
				slog.Warn("message event startup held; polling fallback active", "platform", target.platform, "profile", target.profile)
				return
			}
			err = target.adapter.ListenMessageEvents(ctx, selector, func() {
				if err := release(); err != nil {
					slog.Warn("message event startup hold could not be cleared", "platform", target.platform, "profile", target.profile)
				}
				l.mu.Lock()
				defer l.mu.Unlock()
				if ctx.Err() == nil && entry.wanted && !l.stopped {
					entry.ready = true
					entry.revision++
					entry.resync = entry.revision // close the startup connection gap.
					slog.Info("message event consumer ready", "platform", target.platform, "profile", target.profile)
				}
			}, func(event dingtalkdws.MessageEvent) {
				l.mu.Lock()
				defer l.mu.Unlock()
				if ctx.Err() != nil || !entry.wanted || l.stopped {
					return
				}
				entry.revision++
				if _, exists := entry.pending[event.ConversationID]; !exists && len(entry.pending) >= messageEventHintLimit {
					entry.resync = entry.revision // bounded memory; history repairs overflow.
					return
				}
				entry.pending[event.ConversationID] = pendingMessageEvent{event: event, revision: entry.revision}
			})
			l.mu.Lock()
			entry.ready = false
			l.mu.Unlock()
			if ctx.Err() == nil {
				// One create attempt per logical profile per daemon generation.
				// Keeping terminal entries prevents config edits from resetting the
				// subscription retry budget. DWS owns ready-stage reconnects.
				slog.Warn("message event consumer stopped; polling fallback active", "platform", target.platform, "profile", target.profile, "error", err)
			}
		}()
	}
	for key, entry := range l.entries {
		binary, wanted := wanted[key]
		if !wanted || entry.target.adapter.DWSBin != binary {
			entry.wanted = false
			entry.ready = false
			entry.pending = map[string]pendingMessageEvent{}
			entry.resync = 0
			entry.cancel()
		}
	}
}

// A pre-ready failure or crash must not regain a subscription-creation budget
// just because the supervisor restarts the daemon. Persist a conservative hold
// before attempting; clear it only on authoritative ready. No payload or token
// is stored. An operator can inspect DWS status and explicitly reset the hold
// after resolving the failure. Automatic polling remains available meanwhile.
func (l *messageEventLifecycle) claimStartup(selector string) (func() error, error) {
	if l.dataDir == "" {
		return nil, fmt.Errorf("event startup requires a data directory")
	}
	dir := filepath.Join(l.dataDir, "message-event-holds")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("%x", sha256.Sum256([]byte(selector)))
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil {
		return nil, syncErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return func() error { return os.Remove(path) }, nil
}

func (l *messageEventLifecycle) snapshot(target messageEventTarget) (bool, []pendingMessageEvent, uint64) {
	if l == nil {
		return false, nil, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	entry := l.entries[target.key()]
	if l.stopped || entry == nil || !entry.wanted {
		return false, nil, 0
	}
	hints := make([]pendingMessageEvent, 0, len(entry.pending))
	for _, hint := range entry.pending {
		hints = append(hints, hint)
	}
	sort.Slice(hints, func(i, j int) bool { return hints[i].revision < hints[j].revision })
	return entry.ready, hints, entry.resync
}

func (l *messageEventLifecycle) acknowledge(target messageEventTarget, hint pendingMessageEvent, resync uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry := l.entries[target.key()]
	if entry == nil {
		return
	}
	if current := entry.pending[hint.event.ConversationID]; current.revision == hint.revision {
		delete(entry.pending, hint.event.ConversationID)
	}
	if resync != 0 && entry.resync == resync {
		entry.resync = 0
	}
}

func (e *Engine) messageEventUnreadDue(l *messageEventLifecycle, target messageEventTarget, now time.Time) bool {
	if l == nil || !target.adapter.MessageEvents {
		return true
	}
	ready, _, _ := l.snapshot(target)
	interval := messageEventFallbackInterval
	if ready {
		interval = profileReconcileInterval
	}
	last := e.profileCollectorLastRun[profileCollectorKey(target.platform, target.profile, profileCollectorUnread)]
	return last.IsZero() || now.Sub(last) >= interval
}

func (e *Engine) ingestMessageEventHints(ctx context.Context, cycle *pollCycle, l *messageEventLifecycle, target messageEventTarget, now time.Time, opts downloadOpts) (int, error) {
	_, hints, resync := l.snapshot(target)
	if resync != 0 {
		e.profileCollectorLastRun[profileCollectorKey(target.platform, target.profile, profileCollectorCatchup)] = time.Time{}
	}
	count := 0
	scans := 0
	for _, hint := range hints {
		if scans >= messageEventScanBudget {
			break
		}
		if !e.profileRateLimitReady(target.platform, target.profile, now) {
			// This cooldown covers the entire profile, not just this hint.
			// Leave all remaining revisions pending for the next eligible poll;
			// the fallback unread interval does not gate hint ingestion.
			break
		}
		event := hint.event
		index := e.subscriptionIndexForConversation(ctx, cycle, target.platform, target.profile, target.adapter, platformapi.ConversationMessages{
			ConversationID: event.ConversationID, SingleChat: event.SingleChat,
		})
		if index < 0 {
			// Unknown conversations need authoritative discovery for default
			// subscriptions/peer identity; event content never becomes a message.
			e.profileCollectorLastRun[profileCollectorKey(target.platform, target.profile, profileCollectorCatchup)] = time.Time{}
			l.acknowledge(target, hint, 0)
			continue
		}
		sub := cycle.cfg.Subscriptions[index]
		key := subscriptionConversationCollectorKey(target.platform, target.profile, sub.ID)
		if !e.profileCollectorReady(key, now) || e.crossOrgIngestQuarantined(sub.ID, now) {
			continue
		}
		created := event.CreatedAt
		if created.IsZero() || created.After(now) {
			created = now
		}
		boundary := conversationScanBoundary{MessageID: event.MessageID, TimestampUnixMilli: created.UnixMilli()}
		if event.MessageID == "" {
			boundary.TimestampUnixMilli = 0
		}
		// Conversation backoff/quarantine must not spend the scan budget and
		// starve eligible conversations behind a cooling prefix of hints.
		scans++
		n, caughtUp, err := e.reconcileConversationScan(ctx, cycle, index, target.adapter, now, boundary, opts, nil)
		count += n
		e.profileCollectorLastRun[key] = now
		if err != nil {
			e.recordProfilePollFailure(key, now, err)
			e.noteCrossOrgIngestQuarantine(target.platform, target.profile, sub, err, now)
			if isDWSRateLimitError(err) {
				e.recordProfileRateLimit(target.platform, target.profile, now)
			}
			return count, err // the hint remains pending until durable reconciliation.
		}
		if caughtUp {
			delete(e.profilePollBackoffs, key)
			l.acknowledge(target, hint, 0)
		}
	}
	return count, nil
}
