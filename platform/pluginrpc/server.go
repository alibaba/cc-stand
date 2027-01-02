package pluginrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
)

type activeCall struct {
	cancel context.CancelFunc
	ack    chan struct{}
}

type server struct {
	stop      context.CancelFunc
	out       io.Writer
	writeMu   sync.Mutex
	mu        sync.Mutex
	active    map[string]activeCall
	wg        sync.WaitGroup
	media     mediaTransfers
	connector Connector
}

// Serve owns both pipes. A binary normally passes os.Stdin and os.Stdout.
// Handshake and shutdown are barriers; only normal calls run concurrently.
func Serve(ctx context.Context, in io.ReadCloser, out io.WriteCloser, info Hello, c Connector) error {
	closePipes := sync.OnceFunc(func() { _ = in.Close(); _ = out.Close() })
	defer closePipes()
	if !info.valid() || c == nil {
		return ErrProtocol
	}
	ctx, stop := context.WithCancel(ctx)
	context.AfterFunc(ctx, closePipes)
	s := server{stop: stop, out: out, connector: c, active: make(map[string]activeCall)}
	defer func() {
		stop()
		closePipes() // release handlers blocked on a reply or event
		s.wg.Wait()
		s.media.close()
	}()
	reader := bufio.NewReader(in)
	ready := false
	for {
		b, err := readFrame(reader, true)
		if errors.Is(err, ErrOversize) {
			s.fail(nil, -32001, "frame too large")
			continue
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err == io.EOF {
				return nil
			}
			return err
		}
		var r rpcRequest
		if err = checkFrame(b); err == errParse {
			s.fail(nil, -32700, "parse error")
			continue
		}
		if err != nil || decode(b, &r) != nil || r.JSONRPC != rpcVersion || r.Method == "" ||
			len(r.Params) == 0 || r.Params[0] != '{' ||
			(r.ID != nil && !validID.MatchString(*r.ID)) {
			s.fail(nil, -32600, "invalid request")
			continue
		}
		if r.ID == nil {
			// Notifications, including malformed cancels, never get replies.
			var p cancellation
			if ready && (r.Method == cancelRequest || r.Method == readAck) && decode(r.Params, &p) == nil && validID.MatchString(p.ID) {
				s.mu.Lock()
				call := s.active[p.ID]
				if r.Method == cancelRequest && call.cancel != nil {
					call.cancel()
				} else if r.Method == readAck && call.ack != nil {
					select {
					case call.ack <- struct{}{}:
					default:
					}
				}
				s.mu.Unlock()
			}
			continue
		}
		if r.Method == hello {
			var offer Offer
			if ready || decode(r.Params, &offer) != nil || !info.accepts(offer) {
				s.fail(r.ID, -32602, "invalid handshake")
				continue
			}
			ready = true
			s.reply(r.ID, info)
			continue
		}
		if !ready {
			s.fail(r.ID, -32002, "handshake required")
			continue
		}
		q := newRequest(r.Method)
		if q == nil || !info.Supports(r.Method) {
			s.fail(r.ID, -32601, "unsupported method")
			continue
		}
		if decode(r.Params, q) != nil || !q.valid() {
			s.fail(r.ID, -32602, "invalid params")
			continue
		}
		if !info.allows(q) {
			s.fail(r.ID, -32601, "unsupported extension")
			continue
		}
		s.mu.Lock()
		if _, exists := s.active[*r.ID]; exists {
			s.mu.Unlock()
			s.fail(nil, -32600, "duplicate id")
			continue
		}
		if r.Method == Shutdown {
			for _, call := range s.active {
				call.cancel()
			}
			s.mu.Unlock()
			s.wg.Wait()
			s.run(ctx, r.ID, q, nil)
			return nil
		}
		if len(s.active) >= maxCalls {
			s.mu.Unlock()
			s.fail(r.ID, -32003, "busy")
			continue
		}
		callCtx, cancel := context.WithCancel(ctx)
		call := activeCall{cancel: cancel}
		if read, ok := q.(*ReadRequest); ok && info.PageAck && read.PushPages {
			call.ack = make(chan struct{}, 1)
		}
		s.active[*r.ID] = call
		s.mu.Unlock()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer cancel()
			defer func() {
				s.mu.Lock()
				delete(s.active, *r.ID)
				s.mu.Unlock()
			}()
			s.run(callCtx, r.ID, q, call.ack)
		}()
	}
}

func (s *server) write(b []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if n, err := s.out.Write(b); err != nil || n != len(b) {
		s.stop()
		return ErrClosed
	}
	return nil
}

func (s *server) fail(id *string, code int, reason string) {
	b, _ := marshalFrame(rpcResponse{JSONRPC: rpcVersion, ID: id, Error: &rpcError{Code: code, Message: reason}})
	_ = s.write(b)
}

func (s *server) reply(id *string, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		s.fail(id, -32603, "invalid result")
		return
	}
	b, err := marshalFrame(rpcResponse{JSONRPC: rpcVersion, ID: id, Result: data})
	if err != nil {
		s.fail(id, -32001, "frame too large")
		return
	}
	_ = s.write(b)
}

func (s *server) run(ctx context.Context, id *string, q Request, ack <-chan struct{}) {
	defer func() {
		if recover() != nil {
			s.fail(id, -32603, "connector failed")
		}
	}()
	if r, ok := q.(*ReadRequest); ok && r.PushPages {
		r.onPage = func(page *Page) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !(Result{Page: page}).valid(r) {
				return ErrProtocol
			}
			params, err := json.Marshal(pageNotification{RequestID: *id, Page: page})
			if err != nil {
				return ErrProtocol
			}
			b, err := marshalFrame(rpcRequest{JSONRPC: rpcVersion, Method: readPage, Params: params})
			if err != nil {
				return err
			}
			if err := s.write(b); err != nil || ack == nil {
				return err
			}
			// Wait outside writeMu. Only this read pauses while the host
			// commits its pages. Realtime streams and other calls keep flowing.
			select {
			case <-ack:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	if r, ok := q.(*MediaRequest); ok {
		r.transfers = &s.media
	}
	var emit Emit
	if q.Method() == Stream {
		emit = func(e Event) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !e.valid() || !e.inScope(q.(*StreamRequest).Source) {
				return ErrProtocol
			}
			params, err := json.Marshal(streamNotification{RequestID: *id, Event: e})
			if err != nil {
				return ErrProtocol
			}
			b, err := marshalFrame(rpcRequest{JSONRPC: rpcVersion, Method: streamEvent, Params: params})
			if err != nil {
				return err
			}
			return s.write(b)
		}
	}
	result, err := s.connector.Call(ctx, q, emit)
	switch {
	case ctx.Err() != nil:
		s.fail(id, -32800, "cancelled")
	case errors.Is(err, ErrUnsupported):
		s.fail(id, -32601, "unsupported method")
	case q.Method() == History && errors.Is(err, ErrCursor):
		s.fail(id, -32005, "cursor expired")
	case errors.Is(err, ErrOversize):
		s.fail(id, -32001, "frame too large")
	case err != nil || !result.valid(q):
		s.fail(id, -32603, "connector failed")
	default:
		s.reply(id, result)
	}
}
