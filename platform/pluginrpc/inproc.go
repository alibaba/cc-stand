package pluginrpc

import (
	"context"
	"io"
	"slices"
	"sync"
)

// Factory constructs a fresh, local connector. Do not log in or acquire
// external resources until the first context-bound operation.
type Factory func() (Connector, error)
type definition struct {
	info Hello
	new  Factory
}

// Registry is a zero-value-ready catalog. Factories may consult the registry.
type Registry struct {
	mu      sync.RWMutex
	entries map[string]definition
}

func (r *Registry) Register(info Hello, f Factory) error {
	if !info.valid() || f == nil {
		return ErrProtocol
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries == nil {
		r.entries = make(map[string]definition)
	}
	if _, ok := r.entries[info.ConnectorID]; ok {
		return ErrProtocol
	}
	info.Capabilities = slices.Clone(info.Capabilities)
	r.entries[info.ConnectorID] = definition{info, f}
	return nil
}

func (r *Registry) Lookup(id string) (Hello, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.entries[id]
	d.info.Capabilities = slices.Clone(d.info.Capabilities)
	return d.info, ok
}

// Open uses an in-memory pipe so in-process Go adapters share the exact wire
// validation, cancellation and backpressure behavior of a plugin binary.
func (r *Registry) Open(ctx context.Context, opts Options) (*Host, error) {
	r.mu.RLock()
	d, ok := r.entries[opts.Offer.ConnectorID]
	r.mu.RUnlock()
	if !ok {
		return nil, ErrUnsupported
	}
	if !d.info.accepts(opts.Offer) || (!opts.HostAuth && d.info.AuthModel == "host") {
		return nil, ErrProtocol
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	c, err := d.new()
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, ErrProtocol
	}
	h := newHost(opts)
	reader, stdin := io.Pipe()
	stdout, writer := io.Pipe()
	h.in, h.out = stdin, stdout
	life, stop := context.WithCancel(context.Background())
	h.kill = stop
	go func() {
		defer close(h.exited)
		defer stop()
		_ = Serve(life, reader, writer, d.info, c)
	}()
	return h.negotiate(ctx, opts.Offer)
}
