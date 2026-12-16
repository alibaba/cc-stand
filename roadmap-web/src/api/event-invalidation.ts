import type { QueryClient, QueryKey } from "@tanstack/react-query"

export const STREAM_REFRESH_INTERVAL_MS = 1_000

type PendingRefresh = { dirty: boolean; urgent: boolean; wake?: () => void }

/** SSE invalidates server snapshots; it never assembles Agent deltas in the UI. */
export function createEventInvalidator(client: QueryClient) {
  const pending = new Map<string, PendingRefresh>()
  // Query objects are garbage collected with their cache entries.
  const lastStarted = new WeakMap<object, number>()
  let stopped = false

  function invalidate(filters?: { queryKey: QueryKey }, throttled = false) {
    if (stopped) return
    for (const query of client.getQueryCache().findAll(filters)) {
      const current = pending.get(query.queryHash)
      if (current) {
        current.dirty = true
        current.urgent ||= !throttled
        if (current.urgent) current.wake?.()
        continue
      }
      const state: PendingRefresh = { dirty: true, urgent: !throttled }
      pending.set(query.queryHash, state)
      const refresh = async () => {
        try {
          while (state.dirty && !stopped) {
            const started = lastStarted.get(query)
            const delay = started === undefined ? 0 : STREAM_REFRESH_INTERVAL_MS - (Date.now() - started)
            if (!state.urgent && query.isActive() && delay > 0) {
              await new Promise<void>((resolve) => {
                const timer = setTimeout(wake, delay)
                function wake() {
                  clearTimeout(timer)
                  state.wake = undefined
                  resolve()
                }
                state.wake = wake
              })
            }
            if (stopped) break
            // A mount, poll or focus read may predate the event. Join it without
            // cancellation, then read once more even if no later event arrives.
            const joinedExistingRead = query.isActive() && query.state.fetchStatus === "fetching"
            const urgent = state.urgent
            state.dirty = false
            state.urgent = false
            if (query.isActive()) lastStarted.set(query, Date.now())
            await client.invalidateQueries(
              { queryKey: query.queryKey, exact: true },
              { cancelRefetch: false },
            )
            state.dirty ||= joinedExistingRead
            state.urgent ||= joinedExistingRead && urgent
          }
        } finally {
          pending.delete(query.queryHash)
        }
      }
      // Each query advances independently; a slow sidebar cannot hold up the
      // visible conversation. Terminal events wake a scheduled trailing read.
      void refresh().catch(() => {
        // Query owns its error state; a later event can request a fresh read.
      })
    }
  }

  return {
    invalidate,
    stop: () => {
      stopped = true
      for (const state of pending.values()) state.wake?.()
    },
  }
}
