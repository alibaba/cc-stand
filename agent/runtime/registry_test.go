package agentruntime

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type registryTestAgent struct{ name string }

func (a *registryTestAgent) Name() string { return a.name }
func (*registryTestAgent) StartSession(context.Context, string) (AgentSession, error) {
	return nil, ErrNotSupported
}
func (*registryTestAgent) ListSessions(context.Context) ([]AgentSessionInfo, error) {
	return nil, nil
}
func (*registryTestAgent) Stop() error { return nil }

func TestRegisterAndCreateAgent(t *testing.T) {
	const name = "runtime-registry-test"
	r := NewRegistry()
	r.MustRegister(Definition{Type: name, New: func(opts map[string]any) (Agent, error) {
		return &registryTestAgent{name: opts["name"].(string)}, nil
	}})
	a, err := r.Create(name, map[string]any{"name": "configured-agent"})
	if err != nil || a.Name() != "configured-agent" {
		t.Fatalf("factory result = %v, %v", a, err)
	}
	if !slices.Contains(r.Names(), name) {
		t.Fatal("registered agent missing from catalog")
	}
	want := errors.New("invalid agent configuration")
	r = NewRegistry()
	r.MustRegister(Definition{Type: name, New: func(map[string]any) (Agent, error) { return nil, want }})
	if _, err := r.Create(name, nil); !errors.Is(err, want) {
		t.Fatalf("factory error = %v, want %v", err, want)
	}
}

func TestCreateAgentUnknown(t *testing.T) {
	if _, err := CreateAgent("nonexistent-xyz", nil); err == nil {
		t.Fatal("expected error for unknown agent")
	}
}

func TestRegistryFactoryReentryAndDuplicates(t *testing.T) {
	r := NewRegistry()
	r.MustRegister(Definition{Type: "custom", Prompt: PromptDelivery{ContextFile: true, SystemPrompt: true, Contract: "custom/v1"}, New: func(map[string]any) (Agent, error) { _ = r.List(); return &registryTestAgent{name: "custom"}, nil }})
	if err := r.Register(Definition{Type: "custom", New: func(map[string]any) (Agent, error) { return nil, nil }}); err == nil {
		t.Fatal("duplicate replaced active definition")
	}
	if _, err := r.Create("custom", nil); err != nil {
		t.Fatal(err)
	}
	clone := r.Clone()
	r.Unregister("custom")
	if _, exists := r.Lookup("custom"); exists {
		t.Fatal("unregister failed")
	}
	if d, exists := clone.Lookup("custom"); !exists || d.Prompt.Contract != "custom/v1" {
		t.Fatal("clone lost metadata")
	}
	clone.MustRegister(Definition{Type: "typed-nil", New: func(map[string]any) (Agent, error) { return (*registryTestAgent)(nil), nil }})
	if _, err := clone.Create("typed-nil", nil); err == nil {
		t.Fatal("typed nil instance accepted")
	}
}
