package pluginruntime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync"

	"gopkg.in/yaml.v3"
)

// Registry 保存编译进程序的插件。装没装、启没启用归 bridge 管，不在这里。
type Registry struct {
	mu          sync.RWMutex
	definitions map[string]Definition
}

// Register 登记一个插件。清单里的触发器和动作必须都有实现，实现了的也必须在清单里。
func (r *Registry) Register(d Definition) error {
	var manifest struct {
		ID       string
		Triggers []struct{ ID string }
		Actions  []struct{ ID string }
	}
	if err := yaml.Unmarshal(d.Manifest, &manifest); err != nil {
		return fmt.Errorf("plugin manifest: %w", err)
	}
	if manifest.ID == "" {
		return errors.New("plugin manifest has no id")
	}
	var triggers, actions []string
	for _, t := range manifest.Triggers {
		triggers = append(triggers, t.ID)
	}
	for _, a := range manifest.Actions {
		actions = append(actions, a.ID)
	}
	implemented := map[string]TriggerSource{}
	if d.Triggers != nil {
		implemented = d.Triggers(func(context.Context) Env { return Env{} })
	}
	if err := sameIDs("trigger", triggers, slices.Collect(maps.Keys(implemented))); err != nil {
		return fmt.Errorf("plugin %q: %w", manifest.ID, err)
	}
	if err := sameIDs("action", actions, slices.Collect(maps.Keys(d.Actions))); err != nil {
		return fmt.Errorf("plugin %q: %w", manifest.ID, err)
	}
	for id, source := range implemented {
		if source == nil {
			return fmt.Errorf("plugin %q: trigger %q is incomplete", manifest.ID, id)
		}
	}
	for id, a := range d.Actions {
		if a.Prepare == nil || a.Execute == nil {
			return fmt.Errorf("plugin %q: action %q is incomplete", manifest.ID, id)
		}
	}
	for id, query := range d.Queries {
		if query == nil {
			return fmt.Errorf("plugin %q: query %q is incomplete", manifest.ID, id)
		}
	}
	d.id = manifest.ID

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.definitions[d.id]; exists {
		return fmt.Errorf("plugin %q already registered", d.id)
	}
	if r.definitions == nil {
		r.definitions = map[string]Definition{}
	}
	r.definitions[d.id] = d
	return nil
}

// Lookup 返回指定 id 的插件。
func (r *Registry) Lookup(id string) (Definition, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.definitions[id]
	return d, ok
}

// List 按 Order 返回全部插件。
func (r *Registry) List() []Definition {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := slices.Collect(maps.Values(r.definitions))
	sort.Slice(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].id < out[j].id
	})
	return out
}

// DefaultRegistry 是程序用的那一份，插件包在 init 里登记。
var DefaultRegistry = &Registry{}

// MustRegister 登记到 DefaultRegistry，插件写错时直接 panic。
func MustRegister(d Definition) {
	if err := DefaultRegistry.Register(d); err != nil {
		panic(err)
	}
}

func sameIDs(kind string, declared, implemented []string) error {
	slices.Sort(declared)
	slices.Sort(implemented)
	if !slices.Equal(declared, implemented) {
		return fmt.Errorf("manifest declares %ss %v but the code implements %v", kind, declared, implemented)
	}
	return nil
}
