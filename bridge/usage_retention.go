package bridge

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

const usageCleanupBatch = 100

// PruneTokenUsage deletes only expired terminal ledger rows. It deliberately
// does not call full-state Save, inbox eviction, filesystem cleanup or VACUUM.
// One bounded transaction releases the writer between batches.
func (s *Store) PruneTokenUsage(ctx context.Context, cutoff time.Time) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if !s.mu.TryLock() {
		return 0, errUsageBusy
	}
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, ErrStoreClosed
	}
	result, err := s.db.db.ExecContext(ctx, `DELETE FROM token_usage WHERE rowid IN (
 SELECT rowid FROM token_usage WHERE at < ? AND json_extract(data,'$.status') IN ('completed','failed','interrupted')
 ORDER BY at LIMIT ?)`, cutoff.UnixMilli(), usageCleanupBatch)
	if err != nil {
		return 0, fmt.Errorf("prune token usage: %w", err)
	}
	return result.RowsAffected()
}

func usageRetentionDays(cfg dingconfig.RuntimeConfig) int {
	if cfg.UsageRetentionDays == 0 {
		return dingconfig.DefaultUsageRetentionDays
	}
	return cfg.UsageRetentionDays
}

func (e *Engine) cleanTokenUsage(ctx context.Context, now time.Time) (resultErr error) {
	days := usageRetentionDays(e.runtimeConfigSnapshot())
	// Fail closed if an unvalidated configuration reaches maintenance.
	if days < 30 || days > 36500 {
		return fmt.Errorf("invalid usage retention days: %d", days)
	}
	local := now.In(usageZone)
	cutoff := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, usageZone).AddDate(0, 0, 1-days)
	started := time.Now()
	var deleted int64
	batches := 0
	defer func() {
		result := "completed"
		if resultErr != nil {
			result = usageErrorClass(resultErr)
		}
		slog.Info("usage cleanup finished", "result", result, "component", "usage", "event", "cleanup", "cutoff", cutoff, "deleted", deleted, "batches", batches, "elapsed_ms", time.Since(started).Milliseconds())
	}()
	for {
		batch, cancel := context.WithTimeout(ctx, usageWriteBudget)
		n, err := e.store.PruneTokenUsage(batch, cutoff)
		cancel()
		if err != nil && err != errUsageBusy {
			return err
		}
		if err == nil {
			deleted += n
			batches++
			if n < usageCleanupBatch {
				return nil
			}
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// Server-owned, independent of daemon polling. The owner cancels and joins it
// before closing runtime resources. Each sweep has a bounded cancellation budget.
func (s *Server) runUsageMaintenance(ctx context.Context) {
	defer close(s.usageMaintenanceDone)
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		sweep, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := s.engine.cleanTokenUsage(sweep, time.Now())
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("token usage cleanup incomplete; retry next sweep", "component", "usage", "event", "cleanup_failed", "reason", usageErrorClass(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
