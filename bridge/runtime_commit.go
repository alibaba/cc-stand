package bridge

import "context"

// The per-key commit fence orders persistence against reset/rotation. It is
// distinct from the lifecycle lock: a reset may hold lifecycle while waiting
// for a turn to finish, and that turn must still be able to commit its events.
// Lock order: lifecycle/turn (if owned) -> commit -> short Engine.mu sections.
// Never hold Engine.mu while waiting for commit, Store, disk or agent calls.
func (e *Engine) runtimeCommitLock(key string) *contextMutex {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.runtimeCommitLocks == nil {
		e.runtimeCommitLocks = make(map[string]*contextMutex)
	}
	lock := e.runtimeCommitLocks[key]
	if lock == nil {
		lock = &contextMutex{}
		e.runtimeCommitLocks[key] = lock
	}
	return lock
}

// Caller owns the lifecycle barrier. expected, when non-nil, fences a stale
// reset snapshot. A failed clear keeps the runtime installed for safe retry.
func (e *Engine) removeRuntimeSession(key string, expected *agentRuntime, clear bool) (*agentRuntime, error) {
	return e.removeRuntimeSessionContext(context.Background(), key, expected, clear)
}
func (e *Engine) removeRuntimeSessionContext(ctx context.Context, key string, expected *agentRuntime, clear bool) (*agentRuntime, error) {
	fence := e.runtimeCommitLock(key)
	if err := fence.LockContext(ctx); err != nil {
		return nil, err
	}
	defer fence.Unlock()
	e.mu.Lock()
	rt := e.runtimes[key]
	e.mu.Unlock()
	if expected != nil && rt != expected {
		return nil, nil
	}
	if clear {
		if err := e.store.clearSessionContext(ctx, key); err != nil {
			return nil, err
		}
	}
	e.mu.Lock()
	delete(e.runtimes, key)
	e.mu.Unlock()
	return rt, nil
}

func (e *Engine) storeRuntimeSessionContext(ctx context.Context, key string, rt *agentRuntime, sessionID string) (bool, error) {
	if sessionID == "" {
		return false, nil
	}
	fence := e.runtimeCommitLock(key)
	if err := fence.LockContext(ctx); err != nil {
		return false, err
	}
	defer fence.Unlock()
	if !e.runtimeIsCurrent(key, rt) {
		return false, nil
	}
	if err := e.store.setSessionWithRuntimeMetadataContext(ctx, key, sessionID, rt.promptHash, rt.agentType, rt.configHash); err != nil {
		return false, err
	}
	return true, nil
}
