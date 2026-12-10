package bridge

import (
	"context"
	"sync"

	"golang.org/x/sync/semaphore"
)

// contextRWMutex uses the standard weighted semaphore's cancellation and
// writer fairness. Readers acquire one share; a writer acquires all shares.
// No helper goroutine can acquire ownership after its caller has canceled.
type contextRWMutex struct {
	once sync.Once
	sem  *semaphore.Weighted
}

const lifecycleReaderShares int64 = 1 << 30

func (m *contextRWMutex) init() {
	m.once.Do(func() { m.sem = semaphore.NewWeighted(lifecycleReaderShares) })
}
func (m *contextRWMutex) RLockContext(ctx context.Context) error {
	m.init()
	return m.sem.Acquire(ctx, 1)
}
func (m *contextRWMutex) RLock()         { _ = m.RLockContext(context.Background()) }
func (m *contextRWMutex) RUnlock()       { m.sem.Release(1) }
func (m *contextRWMutex) TryRLock() bool { m.init(); return m.sem.TryAcquire(1) }
func (m *contextRWMutex) Lock() {
	m.init()
	_ = m.sem.Acquire(context.Background(), lifecycleReaderShares)
}
func (m *contextRWMutex) TryLock() bool {
	m.init()
	return m.sem.TryAcquire(lifecycleReaderShares)
}
func (m *contextRWMutex) Unlock() { m.sem.Release(lifecycleReaderShares) }
