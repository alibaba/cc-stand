package bridge

import "time"

const defaultAgentTurnIdleTimeout = 15 * time.Minute

type agentTurnIdleTimer interface {
	C() <-chan time.Time
	Reset(time.Duration)
	Stop()
}

type realAgentTurnIdleTimer struct {
	timer *time.Timer
}

func newAgentTurnIdleTimer(timeout time.Duration) agentTurnIdleTimer {
	return &realAgentTurnIdleTimer{timer: time.NewTimer(timeout)}
}

func (t *realAgentTurnIdleTimer) C() <-chan time.Time {
	return t.timer.C
}

func (t *realAgentTurnIdleTimer) Reset(timeout time.Duration) {
	if !t.timer.Stop() {
		select {
		case <-t.timer.C:
		default:
		}
	}
	t.timer.Reset(timeout)
}

func (t *realAgentTurnIdleTimer) Stop() {
	t.timer.Stop()
}
