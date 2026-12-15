package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/alibaba/cc-stand/bridge"
)

// os.Exit and log.Fatal skip deferred Store.Close. Preserve those existing exit
// paths; give only the optional collector a bounded chance to save pending usage.
func drainUsageBeforeExit(store *bridge.Store) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := store.StopUsageCollection(ctx); err != nil {
		slog.Warn("用量队列未在退出等待期限内排空，继续退出", "component", "usage", "event", "exit_drain_timeout")
	}
}
