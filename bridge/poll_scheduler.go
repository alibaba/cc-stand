package bridge

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// Callers execute their own work. There is no detached goroutine waiting for
// admission: canceling the final waiter removes a pending cycle altogether.
// During an active cycle, all requests share one trailing cycle. Its first
// live caller owns execution/cancellation; the others observe the same result.
type pollScheduler struct {
	mu              sync.Mutex
	active, pending *pollRequest
}
type pollRequest struct {
	ready, done chan struct{}
	started     bool
	waiters     int
	count       int
	err         error
}

func newPollRequest() *pollRequest {
	return &pollRequest{ready: make(chan struct{}), done: make(chan struct{})}
}
func (s *pollScheduler) promoteLocked() {
	s.active, s.pending = s.pending, nil
	if s.active != nil {
		close(s.active.ready)
	}
}
func (s *pollScheduler) run(ctx context.Context, run func(context.Context) (int, error)) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	var r *pollRequest
	if s.active == nil {
		r = newPollRequest()
		s.active = r
		close(r.ready)
	} else {
		if s.pending == nil {
			s.pending = newPollRequest()
		}
		r = s.pending
	}
	r.waiters++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		r.waiters--
		if r.waiters == 0 && !r.started {
			if s.pending == r {
				s.pending = nil
			}
			if s.active == r {
				s.promoteLocked()
			}
		}
	}()
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-r.ready:
	}
	s.mu.Lock()
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return 0, err
	}
	leader := !r.started
	r.started = true
	s.mu.Unlock()
	if leader {
		// Always release the scheduler, including when the outer owner recovers a
		// panic. Followers receive a failure rather than waiting indefinitely.
		defer func() {
			s.mu.Lock()
			close(r.done)
			s.promoteLocked()
			s.mu.Unlock()
		}()
		r.err = fmt.Errorf("poll cycle did not complete")
		r.count, r.err = run(ctx)
		return r.count, r.err
	}
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-r.done:
		return r.count, r.err
	}
}

func (e *Engine) PollOnce(ctx context.Context) (int, error) {
	var bootstraps []subscriptionCommandBootstrap
	count, err := e.pollScheduler.run(ctx, func(ctx context.Context) (int, error) { return e.pollOnce(ctx, &bootstraps) })
	// Bootstrap may run a tool-capable Proxy that calls PollOnce itself. Release
	// both scheduler and cycle admission first, preserving the original boundary.
	for _, bootstrap := range bootstraps {
		bootstrapCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
		bootstrapErr := e.bootstrapSubscriptionCommand(bootstrapCtx, bootstrap)
		cancel()
		if bootstrapErr != nil {
			slog.Error("bootstrap group subscription command failed", "subscription", bootstrap.subscription.ID, "error", bootstrapErr)
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	return count, err
}

type PollProgress struct {
	PhaseDurationMS map[string]int64 `json:"phase_duration_ms"`
	StartedAt       time.Time        `json:"started_at"`
	FinishedAt      time.Time        `json:"finished_at"`
	SucceededAt     time.Time        `json:"succeeded_at"`
	Phase           string           `json:"phase"`
	PhaseStartedAt  time.Time        `json:"phase_started_at"`
	DurationMS      int64            `json:"duration_ms"`
	Failed          bool             `json:"failed"`
}

func (e *Engine) PollProgress() PollProgress {
	if p := e.pollProgress.Load(); p != nil {
		out := *p
		out.PhaseDurationMS = make(map[string]int64, len(p.PhaseDurationMS))
		for k, v := range p.PhaseDurationMS {
			out.PhaseDurationMS[k] = v
		}
		return out
	}
	return PollProgress{}
}
func (e *Engine) setPollPhase(phase string) {
	p := e.PollProgress()
	now := time.Now()
	if p.PhaseDurationMS == nil {
		p.PhaseDurationMS = map[string]int64{}
	}
	if p.Phase != "" && p.Phase != "idle" && !p.PhaseStartedAt.IsZero() {
		p.PhaseDurationMS[p.Phase] += now.Sub(p.PhaseStartedAt).Milliseconds()
	}
	p.Phase = phase
	p.PhaseStartedAt = now
	e.pollProgress.Store(&p)
}
