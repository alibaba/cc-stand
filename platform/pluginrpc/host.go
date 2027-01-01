package pluginrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

type Options struct {
	Offer    Offer
	Timeout  time.Duration // per ordinary RPC and pipe write; defaults to 30s
	HostAuth bool          // a host credential provider is already bound
}

type packet struct {
	page  *Page
	event *Event
	data  json.RawMessage
	err   error
}

type pending struct {
	method  Method
	replies chan packet
	pages   chan *Page
	done    <-chan struct{}
}

const (
	queued uint32 = iota
	writing
	written
	cancelled
)

// The caller and the single writer race to claim a queued frame. Only
// the winner can dispatch it or promise the caller it was never written.
type writeJob struct {
	id    string // empty for control notifications
	ctx   context.Context
	frame []byte
	state atomic.Uint32
}

// Host multiplexes a single negotiated session. There is no reconnect or replay.
type Host struct {
	info     Hello
	hostAuth bool
	timeout  time.Duration
	in       io.WriteCloser
	out      io.ReadCloser
	writes   chan *writeJob
	done     chan struct{}
	exited   chan struct{}
	kill     func()
	stderr   stderrCounter

	next    atomic.Uint64
	mu      sync.Mutex
	calls   map[string]pending
	closing bool
}

// Count only the first 4096 bytes and an overflow sentinel. Even the prefix
// may contain credentials, so stderr is always drained and never retained.
type stderrCounter struct{ size atomic.Int64 }

func (w *stderrCounter) Write(b []byte) (int, error) {
	w.size.Store(min(4097, w.size.Load()+int64(len(b))))
	return len(b), nil
}

func (h *Host) StderrTruncated() bool { return h.stderr.size.Load() > 4096 }

func newHost(opts Options) *Host {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &Host{timeout: timeout, hostAuth: opts.HostAuth, done: make(chan struct{}), exited: make(chan struct{}),
		writes: make(chan *writeJob, maxCalls), calls: make(map[string]pending)}
}

// Start requires an explicitly selected binary. Never use PATH lookup, a shell,
// credentials in argv, or a copy of the owner's environment.
func Start(ctx context.Context, path string, args []string, opts Options) (*Host, error) {
	if !filepath.IsAbs(path) || !opts.Offer.valid() {
		return nil, ErrProtocol
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	h := newHost(opts)
	cmd, err := pluginCommand(path, args)
	if err != nil {
		return nil, err
	}
	cmd.Dir = filepath.Dir(path)
	cmd.Env = []string{"LANG=C"}
	cmd.Stderr = &h.stderr
	cmd.WaitDelay = time.Second
	// Own the read end independently of Wait. A valid final reply must not
	// disappear when a fast plugin exits immediately after writing it.
	out, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = writer
	stdin, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	_ = writer.Close()
	if err != nil {
		_ = out.Close()
		if stdin != nil {
			_ = stdin.Close()
		}
		return nil, err
	}
	h.in, h.out = stdin, out
	h.kill = func() { _ = cmd.Process.Kill() }
	go func() {
		_ = cmd.Wait()
		close(h.exited)
		// A descendant may hold a duplicate of stdout after a crash.
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
			h.disconnect(ErrClosed)
		case <-h.done:
		}
	}()
	return h.negotiate(ctx, opts.Offer)
}

func (h *Host) negotiate(ctx context.Context, o Offer) (*Host, error) {
	go h.writeLoop()
	go h.readLoop()
	b, _, err := h.exchange(ctx, hello, o, nil)
	if err == nil && (decode(b, &h.info) != nil || !h.info.accepts(o) || (!h.hostAuth && h.info.AuthModel == "host")) {
		err = ErrProtocol
	}
	if err != nil {
		_ = h.Close()
		return nil, err
	}
	return h, nil
}

func (h *Host) Hello() Hello {
	info := h.info
	info.Capabilities = slices.Clone(info.Capabilities)
	return info
}

// Close is an idempotent hard stop. Use Shutdown for graceful cancellation.
func (h *Host) Close() error {
	if h.kill != nil {
		h.kill()
	}
	h.disconnect(ErrClosed)
	<-h.exited
	return nil
}

func (h *Host) Shutdown(ctx context.Context) error {
	_, err := h.Call(ctx, &ShutdownRequest{}, nil)
	return err
}

func (h *Host) disconnect(err error) {
	h.mu.Lock()
	if h.calls == nil {
		h.mu.Unlock()
		return
	}
	close(h.done)
	for _, p := range h.calls {
		p.replies <- packet{err: err}
	}
	h.calls = nil
	h.mu.Unlock()
	if err != ErrClosed && h.kill != nil {
		h.kill()
	}
	_ = h.in.Close()
	_ = h.out.Close()
}

func (h *Host) writeLoop() {
	for {
		select {
		case <-h.done:
			return
		case job := <-h.writes:
			if job.ctx.Err() != nil || !job.state.CompareAndSwap(queued, writing) {
				continue
			}
			// Only an actual stalled pipe write can take down the session.
			timer := time.AfterFunc(h.timeout, func() { h.disconnect(context.DeadlineExceeded) })
			n, err := h.in.Write(job.frame)
			if !timer.Stop() {
				return
			}
			if err != nil || n != len(job.frame) {
				h.disconnect(ErrClosed)
				return
			}
			if job.state.Swap(written) == cancelled {
				h.cancel(job.id)
			}
		}
	}
}

func (h *Host) readLoop() {
	r := bufio.NewReader(h.out)
	for {
		b, err := readFrame(r, false)
		if err != nil {
			if err != ErrOversize {
				err = ErrClosed
			}
			h.disconnect(err)
			return
		}
		if checkFrame(b) != nil || !h.route(b) {
			h.disconnect(ErrProtocol)
			return
		}
	}
}

func remoteError(e *rpcError) error {
	// Never echo free-form error text from a child.
	switch e.Code {
	case -32601:
		return ErrUnsupported
	case -32001:
		return ErrOversize
	case -32005:
		return ErrCursor
	case -32003:
		return ErrBusy
	case -32603:
		return ErrRemote
	case -32800:
		return context.Canceled
	default:
		return ErrProtocol
	}
}

func (h *Host) route(b []byte) bool {
	var id string
	var reply packet
	var r rpcResponse
	if decode(b, &r) == nil {
		if r.JSONRPC != rpcVersion || r.ID == nil || !validID.MatchString(*r.ID) ||
			(r.Error == nil) == (r.Result == nil) {
			return false
		}
		id = *r.ID
		reply.data = r.Result
		if r.Error != nil {
			reply.err = remoteError(r.Error)
		}
	} else {
		var n rpcRequest
		if decode(b, &n) != nil || n.JSONRPC != rpcVersion || n.ID != nil {
			return false
		}
		switch n.Method {
		case streamEvent:
			var p streamNotification
			if decode(n.Params, &p) != nil || !validID.MatchString(p.RequestID) || !p.Event.valid() {
				return false
			}
			id, reply.event = p.RequestID, &p.Event
		case readPage:
			var p pageNotification
			if decode(n.Params, &p) != nil || !validID.MatchString(p.RequestID) || !(Result{Page: p.Page}).valid(&ReadRequest{}) {
				return false
			}
			id, reply.page = p.RequestID, p.Page
		default:
			return false
		}
	}
	h.mu.Lock()
	call, ok := h.calls[id]
	if ok && reply.page != nil && call.method == Read {
		h.mu.Unlock()
		// Acknowledged peers have at most one outstanding fragment. For
		// older pushers apply pipe backpressure, never hold the Host lock.
		select {
		case call.pages <- reply.page:
		case <-call.done:
		case <-h.done:
		}
		return true
	}
	defer h.mu.Unlock()
	if !ok {
		return true
	} // late response to a cancelled request
	if reply.page != nil {
		return false // The request was not a Read.
	}
	if reply.event != nil {
		if call.method != Stream {
			return false
		}
		if len(call.replies) < streamBuffer {
			call.replies <- reply
			return true
		}
		// One reserved slot guarantees terminal replies never block the reader.
		reply = packet{err: ErrBusy}
		h.cancel(id)
	}
	delete(h.calls, id)
	call.replies <- reply
	return true
}

func controlFrame(method Method, id string) []byte {
	params, _ := json.Marshal(cancellation{ID: id})
	b, _ := marshalFrame(rpcRequest{JSONRPC: rpcVersion, Method: method, Params: params})
	return b
}

func (h *Host) cancel(id string) {
	select {
	case h.writes <- &writeJob{frame: controlFrame(cancelRequest, id), ctx: context.Background()}:
	default: // best effort; the writer must not stall another caller
	}
}

// Call returns unknown (with no retryable error) once a write could have
// reached the connector. Only a validated reply can prove success or rejection.
func (h *Host) Call(ctx context.Context, q Request, emit Emit) (Result, error) {
	if q == nil {
		return Result{}, ErrProtocol
	}
	m := q.Method()
	if !h.info.Supports(m) {
		return Result{}, ErrUnsupported
	}
	if (m == Stream) != (emit != nil) {
		return Result{}, ErrProtocol
	}
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	if m == Shutdown {
		// A single deadline covers the RPC and the child's final exit.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, h.timeout)
		defer cancel()
		defer func() { _ = h.Close() }()
	}
	b, dispatched, err := h.exchange(ctx, m, q, emit)
	var result Result
	if err == nil && (decode(b, &result) != nil || !result.valid(q)) {
		err = ErrProtocol
	}
	if err != nil {
		if m.mutates() && dispatched {
			return Result{Mutation: &Mutation{Outcome: Unknown}}, nil
		}
		return Result{}, err
	}
	if m == Shutdown {
		// Let the child finish after the shutdown acknowledgement.
		select {
		case <-h.exited:
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
	}
	return result, nil
}

func (h *Host) exchange(ctx context.Context, m Method, params any, emit Emit) (json.RawMessage, bool, error) {
	if m != Stream {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, h.timeout)
		defer stop()
	}
	id := strconv.FormatUint(h.next.Add(1), 10)
	data, err := json.Marshal(params)
	if err != nil || !validID.MatchString(id) {
		return nil, false, ErrProtocol
	}
	b, err := marshalFrame(rpcRequest{JSONRPC: rpcVersion, ID: &id, Method: m, Params: data})
	if err != nil {
		return nil, false, err
	}
	if m != hello {
		q := newRequest(m)
		if q == nil || decode(data, q) != nil || string(data) == "null" || !q.valid() {
			return nil, false, ErrProtocol
		}
		if !h.info.allows(q) {
			return nil, false, ErrUnsupported
		}
	}
	call := pending{method: m, replies: make(chan packet, streamBuffer+1)}
	if m == Read {
		call.pages = make(chan *Page)
		call.done = ctx.Done()
	}
	h.mu.Lock()
	switch {
	case h.calls == nil || h.closing:
		h.mu.Unlock()
		return nil, false, ErrClosed
	case m == Shutdown:
		h.closing = true
	case len(h.calls) >= maxCalls:
		h.mu.Unlock()
		return nil, false, ErrBusy
	}
	h.calls[id] = call
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.calls, id)
		h.mu.Unlock()
	}()
	job := &writeJob{id: id, ctx: ctx, frame: b}
	select {
	case <-ctx.Done():
		return nil, false, ctx.Err()
	case <-h.done:
		return nil, false, ErrClosed
	case h.writes <- job:
	}
	// Dedup in a bounded window only. Durable idempotence belongs to the caller.
	var recent []string
	nextKey := 0
	for {
		select {
		case <-ctx.Done():
			// If already writing, the writer sends cancel only after the
			// entire frame is on the pipe. Never interrupt another request.
			prior := job.state.Swap(cancelled)
			if prior == written {
				h.cancel(id)
			}
			return nil, prior != queued, ctx.Err()
		case page := <-call.pages:
			q, ok := params.(*ReadRequest)
			if !ok || !q.PushPages || q.onPage == nil || !page.inScope(q.Source) {
				h.cancel(id)
				return nil, true, ErrProtocol
			}
			if err := q.onPage(page); err != nil {
				h.cancel(id)
				return nil, true, err
			}
			if h.info.PageAck {
				select {
				case h.writes <- &writeJob{frame: controlFrame(readAck, id), ctx: ctx}:
				case <-ctx.Done():
					h.cancel(id)
					return nil, true, ctx.Err()
				case <-h.done:
					return nil, true, ErrClosed
				}
			}
		case p := <-call.replies:
			if p.err != nil {
				return nil, !job.state.CompareAndSwap(queued, cancelled), p.err
			}
			if p.event == nil {
				return p.data, true, nil
			}
			if !p.event.inScope(params.(*StreamRequest).Source) {
				h.cancel(id)
				return nil, true, ErrProtocol
			}
			if slices.Contains(recent, p.event.DedupKey) {
				continue
			}
			if len(recent) < 256 {
				recent = append(recent, p.event.DedupKey)
			} else {
				recent[nextKey] = p.event.DedupKey
				nextKey = (nextKey + 1) % len(recent)
			}
			if err := emit(*p.event); err != nil {
				h.cancel(id)
				return nil, true, err
			}
		}
	}
}
