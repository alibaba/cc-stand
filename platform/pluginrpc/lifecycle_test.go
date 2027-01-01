package pluginrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Control exactly when bytes leave the writer, without relying on scheduler
// luck or slowing down a real plugin. These pipes have no background server.
func controlledHost(t *testing.T) (*Host, *bufio.Reader, *io.PipeWriter) {
	t.Helper()
	h := newHost(options())
	r, in := io.Pipe()
	out, w := io.Pipe()
	h.in, h.out, h.info = in, out, manifest()
	close(h.exited)
	go h.writeLoop()
	go h.readLoop()
	t.Cleanup(func() { _ = h.Close(); _ = r.Close(); _ = w.Close() })
	return h, bufio.NewReader(r), w
}

func nextFrame(t *testing.T, r *bufio.Reader) rpcRequest {
	t.Helper()
	b, err := readFrame(r, false)
	var q rpcRequest
	if err != nil || decode(b, &q) != nil {
		t.Fatal("missing frame", err)
	}
	return q
}

func TestCancelReadPreservesInflightDeliver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, r, w := controlledHost(t)
		delivered := make(chan Result, 1)
		go func() {
			res, err := h.Call(t.Context(), delivery("confirmed"), nil)
			if err != nil {
				t.Error(err)
			}
			delivered <- res
		}()
		first := nextFrame(t, r)
		if first.Method != Deliver {
			t.Fatal(first.Method)
		}

		// Stop reading stdin. One read is now in Write and the other
		// requests queue behind it. Neither cancellation may kill the host.
		cancelCall := func(q Request) {
			t.Helper()
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { _, err := h.Call(ctx, q, nil); done <- err }()
			synctest.Wait()
			cancel()
			if err := <-done; err != context.Canceled {
				t.Fatalf("cancel %s: %v", q.Method(), err)
			}
		}
		cancelCall(&ReadRequest{Source: source()})
		cancelCall(&ReadRequest{Source: source()})
		cancelCall(delivery("never-dispatched"))
		if len(h.writes) != 2 {
			t.Fatal("requests were not queued")
		}
		read := nextFrame(t, r)
		notification := nextFrame(t, r)
		var p cancellation
		if read.Method != Read || notification.Method != cancelRequest || decode(notification.Params, &p) != nil || p.ID != *read.ID {
			t.Fatal("cancel not ordered after completed write")
		}
		synctest.Wait()
		if len(h.writes) != 0 {
			t.Fatal("cancelled requests still queued")
		}
		result, _ := json.Marshal(Result{Mutation: &Mutation{Outcome: Confirmed}})
		frame, _ := marshalFrame(rpcResponse{JSONRPC: rpcVersion, ID: first.ID, Result: result})
		if _, err := w.Write(frame); err != nil {
			t.Fatal(err)
		}
		if got := <-delivered; got.Mutation == nil || got.Mutation.Outcome != Confirmed {
			t.Fatal("delivery lost")
		}
	})
}

func TestBlockedPipeWriteTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _, _ := controlledHost(t)
		// No stream deadline and nobody draining the request pipe.
		_, err := h.Call(t.Context(), &StreamRequest{Source: source()}, func(Event) error { return nil })
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		select {
		case <-h.done:
		default:
			t.Fatal("wedged writer not disconnected")
		}
	})
}

func TestStreamUsesCallerLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := local(t, newFixture(), manifest())
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		started := make(chan struct{})
		go func() {
			_, err := h.Call(ctx, &StreamRequest{Source: Source{Profile: "team"}, Cursor: "block"}, func(Event) error { close(started); return nil })
			done <- err
		}()
		<-started
		time.Sleep(2 * h.timeout)
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatal("ordinary timeout cut off stream", err)
		default:
		}
		call(t, h, &ReadRequest{Source: source()})
		cancel()
		if err := <-done; err != context.Canceled {
			t.Fatal(err)
		}
		call(t, h, &RosterRequest{Query: "wait-cancel"})
	})
}

type drainingConnector struct {
	active  atomic.Int32
	started chan struct{}
}

func (d *drainingConnector) Call(ctx context.Context, q Request, emit Emit) (Result, error) {
	d.active.Add(1)
	defer d.active.Add(-1)
	close(d.started)
	if emit != nil {
		if err := emit(accountEvents()[0]); err != nil {
			return Result{}, err
		}
	}
	<-ctx.Done()
	time.Sleep(20 * time.Millisecond) // a connector still owns resources during cleanup
	return Result{}, ctx.Err()
}

func TestServeDrainsOnEveryExit(t *testing.T) {
	for _, mode := range []string{"eof", "cancel", "read-error"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r, w := io.Pipe()
			defer func() { _ = w.Close() }()
			out, writer := io.Pipe()
			defer func() { _ = out.Close() }()
			d := &drainingConnector{started: make(chan struct{})}
			done := make(chan error, 1)
			go func() { done <- Serve(ctx, r, writer, manifest(), d) }()
			if _, err := io.WriteString(w, `{"jsonrpc":"2.0","id":"1","method":"plugin.hello","params":{"protocol":1,"connector_id":"test","api_versions":[1]}}`+"\n"); err != nil {
				t.Fatal(err)
			}
			if _, err := readFrame(bufio.NewReader(out), false); err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(w, `{"jsonrpc":"2.0","id":"2","method":"connector.roster","params":{}}`+"\n"); err != nil {
				t.Fatal(err)
			}
			select {
			case <-d.started:
			case <-time.After(5 * time.Second):
				t.Fatal("call never started")
			}
			var want error
			switch mode {
			case "eof":
				_ = w.Close()
			case "cancel":
				want = context.Canceled
				cancel()
			case "read-error":
				want = io.ErrUnexpectedEOF
				w.CloseWithError(want)
			}
			select {
			case err := <-done:
				if err != want || d.active.Load() != 0 {
					t.Fatal("Serve returned before cleanup", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Serve blocked")
			}
		})
	}
}

func TestCloseWaitsForConnector(t *testing.T) {
	for _, mode := range []string{"inproc", "stdio"} {
		t.Run(mode, func(t *testing.T) {
			var h *Host
			d := &drainingConnector{started: make(chan struct{})}
			if mode == "stdio" {
				h = startChild(t)
			} else {
				h = local(t, d, manifest())
			}
			started := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				_, err := h.Call(t.Context(), &StreamRequest{Source: source(), Cursor: "block"}, func(Event) error { close(started); return nil })
				done <- err
			}()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("no live handler")
			}
			if err := h.Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-h.exited: // closed after cmd.Wait or Serve returns
			default:
				t.Fatal("plugin still running")
			}
			if mode == "inproc" && d.active.Load() != 0 {
				t.Fatal("handler still running")
			}
			if err := <-done; err != ErrClosed && err != context.Canceled {
				t.Fatal(err)
			}
		})
	}
}

type stalledReader struct{ active atomic.Int32 }

func (r *stalledReader) Call(ctx context.Context, q Request, _ Emit) (Result, error) {
	if q.Method() == Shutdown {
		return Result{}, nil
	}
	r.active.Add(1)
	defer r.active.Add(-1)
	<-ctx.Done()
	return Result{}, ctx.Err()
}

func TestReadCapacityAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := new(stalledReader)
		h := local(t, c, pagedManifest())
		const slots = 16
		done := make(chan error, slots)
		for range slots {
			go func() {
				_, err := h.Read(t.Context(), ReadRequest{Source: source()}, func(ReadPage) error { return nil })
				done <- err
			}()
		}
		synctest.Wait()
		if n := c.active.Load(); n != slots {
			t.Fatalf("got %d concurrent reads, want %d", n, slots)
		}
		if _, err := h.Call(t.Context(), &ReadRequest{Source: source()}, nil); err != ErrBusy {
			t.Fatal("overflow", err)
		}
		// Shutdown has its own slot, even when every read is stalled.
		if err := h.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		for range slots {
			if err := <-done; err != context.Canceled {
				t.Fatal("shutdown", err)
			}
		}
		if c.active.Load() != 0 {
			t.Fatal("read outlived shutdown")
		}
	})
}
