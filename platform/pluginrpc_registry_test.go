package platform_test

import (
	"context"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/platform"
	rpc "github.com/alibaba/cc-stand/platform/pluginrpc"
)

// Exercise the registry boundary without introducing a production import.
const largeID = "18446744073709551615"

type nativeSource struct{}

func (nativeSource) Read(_ context.Context, r platform.ReadRequest, yield func(platform.ReadPage) error) (platform.ReadResult, error) {
	m := platform.Message{ID: largeID, ConversationID: r.Source.ConversationID, AgentSent: platform.AgentSentYes}
	err := yield(platform.ReadPage{Messages: []platform.Message{m}, CoveredThrough: r.Through})
	return platform.ReadResult{Complete: err == nil}, err
}
func (nativeSource) Prepare(context.Context, platform.Outbound) (platform.Outbound, error) {
	return platform.Outbound{}, platform.ErrUnsupported
}
func (nativeSource) Deliver(context.Context, platform.Outbound) (platform.Delivery, error) {
	return platform.Delivery{}, platform.ErrUnsupported
}

type readAdapter struct{ native platform.Transport }

func (a readAdapter) Call(ctx context.Context, q rpc.Request, _ rpc.Emit) (rpc.Result, error) {
	if q.Method() == rpc.Shutdown {
		return rpc.Result{}, nil
	}
	r, ok := q.(*rpc.ReadRequest)
	if !ok || r.Cursor != "" || r.Options != nil {
		return rpc.Result{}, rpc.ErrUnsupported
	}
	var in platform.ReadRequest
	in.Source = platform.Source(r.Source)
	if r.From != "" {
		in.From, _ = time.Parse(time.RFC3339Nano, r.From)
	}
	if r.Through != "" {
		in.Through, _ = time.Parse(time.RFC3339Nano, r.Through)
	}
	return r.ReadPages(ctx, func(yield func(rpc.ReadPage) error) (rpc.ReadResult, error) {
		res, err := a.native.Read(ctx, in, func(p platform.ReadPage) error {
			page := rpc.ReadPage{CoveredThrough: p.CoveredThrough}
			for _, m := range p.Messages {
				page.Messages = append(page.Messages, rpc.Message{
					ID: m.ID, ConversationID: m.ConversationID,
					AgentSent: rpc.AgentSentState(m.AgentSent), Provenance: rpc.UntrustedExternal,
				})
			}
			return yield(page)
		})
		return rpc.ReadResult{Complete: res.Complete}, err
	})
}

func TestPlatformRegistry(t *testing.T) {
	native := platform.NewRegistry()
	native.MustRegister(platform.Definition{Type: "test", New: func(map[string]any) (platform.Transport, error) { return nativeSource{}, nil }})
	var registry rpc.Registry
	info := rpc.Hello{Protocol: 1, ConnectorID: "test", APIVersion: 1, AuthModel: "none",
		Transport: true, PageAck: true, Capabilities: []rpc.Method{rpc.Read}}
	err := registry.Register(info, func() (rpc.Connector, error) {
		tr, err := native.Create(info.ConnectorID, nil)
		return readAdapter{tr}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	h, err := registry.Open(t.Context(), rpc.Options{Offer: rpc.Offer{
		Protocol: 1, ConnectorID: "test", APIVersions: []int{1},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	q := rpc.ReadRequest{Source: rpc.Source{Type: "group", ConversationID: "sample"}, Through: "2026-01-01T00:00:00Z"}
	var pages []rpc.ReadPage
	result, err := h.Read(t.Context(), q, func(p rpc.ReadPage) error {
		pages = append(pages, p)
		return nil
	})
	if err != nil || !result.Complete || len(pages) != 1 || len(pages[0].Messages) != 1 {
		t.Fatal("read", err)
	}
	m := pages[0].Messages[0]
	if pages[0].CoveredThrough.Format(time.RFC3339Nano) != q.Through || m.AgentSent != rpc.AgentSentYes || m.ID != largeID {
		t.Fatal("missing evidence")
	}
}
