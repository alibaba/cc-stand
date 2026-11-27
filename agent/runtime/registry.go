package agentruntime

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
)

// AgentFactory constructs a local adapter. External I/O belongs to its
// context-bound session operations, never registration or catalog reads.
type AgentFactory func(opts map[string]any) (Agent, error)

type PromptDelivery struct {
	ContextFile       bool   `json:"context_file,omitempty"`
	SystemPrompt      bool   `json:"system_prompt"`
	Contract          string `json:"contract,omitempty"`
	ExecutionContract string `json:"execution_contract,omitempty"`
}

type Definition struct {
	Type        string         `json:"type"`
	DisplayName string         `json:"display_name"`
	Prompt      PromptDelivery `json:"prompt"`
	New         AgentFactory   `json:"-"`
}

// Registry stores definitions, not running agents. Each engine/test may use
// an independent registry. Factories run after releasing the catalog lock.
type Registry struct {
	mu          sync.RWMutex
	definitions map[string]Definition
}

func NewRegistry() *Registry { return &Registry{definitions: make(map[string]Definition)} }
func (r *Registry) Register(d Definition) error {
	if d.Type == "" || strings.TrimSpace(d.Type) != d.Type || strings.ContainsAny(d.Type, " \t\n") || d.New == nil {
		return fmt.Errorf("invalid agent definition %q", d.Type)
	}
	if d.DisplayName == "" {
		d.DisplayName = d.Type
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.definitions == nil {
		r.definitions = make(map[string]Definition)
	}
	if _, exists := r.definitions[d.Type]; exists {
		return fmt.Errorf("agent %q already registered", d.Type)
	}
	r.definitions[d.Type] = d
	return nil
}
func (r *Registry) MustRegister(d Definition) {
	if err := r.Register(d); err != nil {
		panic(err)
	}
}
func (r *Registry) Lookup(name string) (Definition, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.definitions[name]
	return d, ok
}
func (r *Registry) List() []Definition {
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := make([]Definition, 0, len(r.definitions))
	for _, d := range r.definitions {
		result = append(result, d)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Type < result[j].Type })
	return result
}
func (r *Registry) Names() []string {
	defs := r.List()
	result := make([]string, len(defs))
	for i, d := range defs {
		result[i] = d.Type
	}
	return result
}
func (r *Registry) Create(name string, opts map[string]any) (Agent, error) {
	d, ok := r.Lookup(name)
	if !ok {
		return nil, fmt.Errorf("unknown agent %q, available: %v", name, r.Names())
	}
	a, err := d.New(opts)
	if err != nil {
		return nil, fmt.Errorf("create agent %q: %w", name, err)
	}
	if a == nil || nilPluginValue(a) {
		return nil, fmt.Errorf("agent %q factory returned nil", name)
	}
	return a, nil
}

// Clone snapshots the catalog for independent engine/test composition.
func (r *Registry) Clone() *Registry {
	out := NewRegistry()
	for _, d := range r.List() {
		out.MustRegister(d)
	}
	return out
}

var DefaultRegistry = NewRegistry()

func RegisterAgent(name string, factory AgentFactory) {
	DefaultRegistry.MustRegister(Definition{Type: name, New: factory})
}
func ListRegisteredAgents() []string { return DefaultRegistry.Names() }
func CreateAgent(name string, opts map[string]any) (Agent, error) {
	return DefaultRegistry.Create(name, opts)
}

// Unregister removes a definition from this composition; existing instances are
// unaffected. Tests use it to release scoped registrations between repeated runs.
func (r *Registry) Unregister(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.definitions, name)
}

func nilPluginValue(value any) bool {
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	}
	return false
}
