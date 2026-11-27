package bridge

import (
	"context"
	"sync"
)

// contextMutex has mutex ownership semantics with cancellable admission.
// Never start a goroutine just to wait for a lock: cancellation would orphan it.
// beforeUnlock, when set before publication, runs while the owner still holds
// the lock. Store uses it only to publish a small immutable health projection.
type contextMutex struct {
	once         sync.Once
	token        chan struct{}
	beforeUnlock func()
}

func (m *contextMutex) init() { m.once.Do(func() { m.token = make(chan struct{}, 1) }) }
func (m *contextMutex) Lock() { _ = m.LockContext(context.Background()) }
func (m *contextMutex) LockContext(ctx context.Context) error {
	m.init()
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case m.token <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-m.token
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (m *contextMutex) TryLock() bool {
	m.init()
	select {
	case m.token <- struct{}{}:
		return true
	default:
		return false
	}
}
func (m *contextMutex) Unlock() {
	if m.beforeUnlock != nil {
		m.beforeUnlock()
	}
	<-m.token
}
