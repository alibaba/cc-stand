package pi

import (
	"sync"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

const (
	maxQueuedEvents      = 256
	maxQueuedDisplay     = 128
	maxQueuedDisplayByte = 256 * 1024
)

// eventQueue decouples the RPC reader from the consumer. Adjacent display deltas
// coalesce without reordering; tool, error and terminal records never coalesce.
// A fixed terminal reserve lets overflow become an explicit business failure.
type eventQueue struct {
	mu           sync.Mutex
	cond         *sync.Cond
	items        []agentruntime.Event
	display      int
	displayBytes int
	closed       bool
	out          chan agentruntime.Event
	done         chan struct{}
	stop         chan struct{}
	closeOnce    sync.Once
	abandonOnce  sync.Once
}

func newEventQueue() *eventQueue {
	q := &eventQueue{out: make(chan agentruntime.Event), done: make(chan struct{}), stop: make(chan struct{})}
	q.cond = sync.NewCond(&q.mu)
	go q.pump()
	return q
}

func (q *eventQueue) publish(event agentruntime.Event, terminal bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return false
	}
	display := event.Type == agentruntime.EventText || event.Type == agentruntime.EventThinking
	if display && !terminal {
		if len(q.items) > 0 {
			last := &q.items[len(q.items)-1]
			if last.Type == event.Type && last.Metadata == nil && event.Metadata == nil {
				if len(last.Content) > maxQueuedDisplayByte || len(event.Content) > maxQueuedDisplayByte-len(last.Content) ||
					q.displayBytes > maxQueuedDisplayByte || len(event.Content) > maxQueuedDisplayByte-q.displayBytes {
					return false
				}
				q.displayBytes += len(event.Content)
				last.Content += event.Content
				q.cond.Signal()
				return true
			}
		}
		if q.display >= maxQueuedDisplay || len(q.items) >= maxQueuedEvents-1 {
			return false
		}
		if len(event.Content) > maxQueuedDisplayByte {
			// A complete legal RPC frame is indivisible. Permit one oversized display
			// record on its own rather than truncating it or blocking the reader.
			if q.display != 0 {
				return false
			}
		} else if q.displayBytes > maxQueuedDisplayByte || len(event.Content) > maxQueuedDisplayByte-q.displayBytes {
			return false
		}
		q.display++
		q.displayBytes += len(event.Content)
	} else if !terminal && len(q.items) >= maxQueuedEvents-1 {
		return false
	}
	// terminal=true uses the final reserved slot, even after an overflow was
	// detected while trying to preserve a control event.
	q.items = append(q.items, event)
	q.cond.Signal()
	return true
}

func (q *eventQueue) pump() {
	defer close(q.out)
	defer close(q.done)
	for {
		q.mu.Lock()
		for len(q.items) == 0 && !q.closed {
			q.cond.Wait()
		}
		if len(q.items) == 0 && q.closed {
			q.mu.Unlock()
			return
		}
		event := q.items[0]
		q.items = q.items[1:]
		if event.Type == agentruntime.EventText || event.Type == agentruntime.EventThinking {
			q.display--
			q.displayBytes -= len(event.Content)
			if q.displayBytes < 0 {
				q.displayBytes = 0
			}
		}
		q.mu.Unlock()
		select {
		case q.out <- event:
		case <-q.stop:
			return
		}
	}
}

// close stops new records and closes out after every accepted record has been
// delivered. In particular, failure cleanup cannot erase a queued terminal.
func (q *eventQueue) close() {
	q.closeOnce.Do(func() {
		q.mu.Lock()
		q.closed = true
		q.cond.Broadcast()
		q.mu.Unlock()
	})
}

func (q *eventQueue) abandon() {
	q.abandonOnce.Do(func() { close(q.stop) })
}
