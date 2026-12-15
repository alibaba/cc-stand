package platform

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
)

// Factory constructs a local adapter. External I/O belongs to its
// context-bound session operations, never registration or catalog reads.
type Factory func(opts map[string]any) (Transport, error)

type Definition struct {
	Type           string             `json:"type"`
	DisplayName    string             `json:"display_name"`
	New            Factory            `json:"-"`
	ValidateSource func(Source) error `json:"-"`
}

// Registry stores definitions, not running platforms. Each engine/test may use
// an independent registry. Factories run after releasing the catalog lock.
type Registry struct {
	mu          sync.RWMutex
	definitions map[string]Definition
}

func NewRegistry() *Registry { return &Registry{definitions: make(map[string]Definition)} }
func (r *Registry) Register(d Definition) error {
	if d.Type == "" || strings.TrimSpace(d.Type) != d.Type || strings.ContainsAny(d.Type, " /\\\t\n") || d.New == nil {
		return fmt.Errorf("invalid platform definition %q", d.Type)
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
		return fmt.Errorf("platform %q already registered", d.Type)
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
func (r *Registry) Create(name string, opts map[string]any) (Transport, error) {
	d, ok := r.Lookup(name)
	if !ok {
		return nil, fmt.Errorf("unknown platform %q, available: %v", name, r.Names())
	}
	a, err := d.New(opts)
	if err != nil {
		return nil, fmt.Errorf("create platform %q: %w", name, err)
	}
	if a == nil || nilPluginValue(a) {
		return nil, fmt.Errorf("platform %q factory returned nil", name)
	}
	return a, nil
}

var DefaultRegistry = NewRegistry()

func nilPluginValue(value any) bool {
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	}
	return false
}
