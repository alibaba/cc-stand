package platform

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
)

type registryTransport struct{}

func (*registryTransport) Read(context.Context, ReadRequest, func(ReadPage) error) (ReadResult, error) {
	return ReadResult{}, nil
}
func (*registryTransport) Prepare(_ context.Context, o Outbound) (Outbound, error) { return o, nil }
func (*registryTransport) Deliver(context.Context, Outbound) (Delivery, error) {
	return Delivery{}, nil
}

func TestRegistryComposition(t *testing.T) {
	r := NewRegistry()
	sentinel := errors.New("factory rejected configuration")
	for _, name := range []string{"z", "a"} {
		name := name
		r.MustRegister(Definition{Type: name, New: func(map[string]any) (Transport, error) {
			// Reentry proves the factory does not hold the catalog lock.
			_ = r.Names()
			if name == "z" {
				return nil, sentinel
			}
			return &registryTransport{}, nil
		}})
	}
	if !reflect.DeepEqual(r.Names(), []string{"a", "z"}) {
		t.Fatal(r.Names())
	}
	if err := r.Register(Definition{Type: "a", New: func(map[string]any) (Transport, error) { return nil, nil }}); err == nil {
		t.Fatal("duplicate silently replaced factory")
	}
	if _, err := r.Create("a", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Create("z", nil); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if _, err := r.Create("unknown", nil); err == nil {
		t.Fatal("unknown accepted")
	}
	if err := r.Register(Definition{Type: "nil"}); err == nil {
		t.Fatal("nil factory accepted")
	}
	r.MustRegister(Definition{Type: "typed-nil", New: func(map[string]any) (Transport, error) { return (*registryTransport)(nil), nil }})
	if _, err := r.Create("typed-nil", nil); err == nil {
		t.Fatal("typed nil instance accepted")
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				if _, err := r.Create("a", nil); err != nil {
					t.Error(err)
				}
				_ = r.List()
			}
		}()
	}
	wg.Wait()
	if len(NewRegistry().List()) != 0 {
		t.Fatal("independent catalogs share state")
	}
}
