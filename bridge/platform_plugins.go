package bridge

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func buildPlatforms(cfg, old *dingconfig.Config, current map[string]platformapi.Transport, registry *platformapi.Registry) (map[string]platformapi.Transport, error) {
	if registry == nil {
		registry = platformapi.DefaultRegistry
	}
	configs := make(map[string]dingconfig.PlatformConfig, len(cfg.Platforms))
	for name, c := range cfg.Clone().Platforms {
		configs[name] = c
	}
	if len(configs) == 0 {
		configs["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws"}
	}
	next := make(map[string]platformapi.Transport, len(configs))
	for name, c := range configs {
		if strings.TrimSpace(name) == "" || strings.TrimSpace(name) != name {
			return nil, fmt.Errorf("invalid platform instance %q", name)
		}
		typ := strings.TrimSpace(c.Type)
		if typ == "" {
			typ = "dingtalkdws"
		}
		// The historical default owns unscoped identity and subscription data.
		// A different protocol must use a new instance namespace.
		if name == "dingtalkdws" && typ != "dingtalkdws" {
			return nil, fmt.Errorf("platform instance %q is reserved for the DWS type", name)
		}
		if old != nil {
			if previous, exists := old.Platforms[name]; exists && firstNonEmpty(previous.Type, "dingtalkdws") != typ {
				return nil, fmt.Errorf("platform instance %q cannot change type; configure a new instance name", name)
			}
		}
		options := c.Options
		if typ == "dingtalkdws" {
			options = withDeliveryRetryOptions(cfg, options)
		}
		if old != nil && current[name] != nil {
			prev, ok := old.Platforms[name]
			if !ok && len(old.Platforms) == 0 && name == "dingtalkdws" {
				prev = dingconfig.PlatformConfig{Type: "dingtalkdws"}
				ok = true
			}
			oldOptions := prev.Options
			if prev.Type == "dingtalkdws" || prev.Type == "" {
				oldOptions = withDeliveryRetryOptions(old, oldOptions)
			}
			if ok && firstNonEmpty(prev.Type, "dingtalkdws") == typ && platformOptionsEqual(oldOptions, options) {
				next[name] = current[name]
				continue
			}
		}
		adapter, err := registry.Create(typ, options)
		if err != nil {
			return nil, fmt.Errorf("platform instance %q: %w", name, err)
		}
		next[name] = adapter
	}
	for _, sub := range cfg.Subscriptions {
		name := sub.Platform
		if name == "" {
			name = "dingtalkdws"
		}
		if next[name] == nil {
			return nil, fmt.Errorf("subscription %q: platform instance %q is not configured", sub.ID, name)
		}
		typ := firstNonEmpty(configs[name].Type, "dingtalkdws")
		definition, _ := registry.Lookup(typ)
		if definition.ValidateSource != nil {
			if err := definition.ValidateSource(sub.Source); err != nil {
				return nil, fmt.Errorf("subscription %q: %w", sub.ID, err)
			}
		}
	}
	return next, nil
}
func (e *Engine) bindPlatformIdentity(name string, transport platformapi.Transport) {
	if adapter, ok := transport.(*dingtalkdws.Adapter); ok {
		// Never mutate an already published adapter when a config commit reuses it.
		if adapter.CachedSelf == nil {
			adapter.CachedSelf = func(profile string) *platformapi.SelfInfo { return e.selfInfoForPlatform(name, profile) }
		}
	}
}
func readPlatformHistory(ctx context.Context, adapter platformapi.Transport, source platformapi.Source, start, end time.Time, consume func([]platformapi.Message, time.Time) error) (bool, error) {
	result, err := adapter.Read(ctx, platformapi.ReadRequest{Source: source, From: start, Through: end}, func(page platformapi.ReadPage) error {
		if !page.CoveredThrough.IsZero() && (page.CoveredThrough.Before(start) || page.CoveredThrough.After(end)) {
			return fmt.Errorf("platform returned coverage outside requested window")
		}
		return consume(page.Messages, page.CoveredThrough)
	})
	return result.Complete, err
}
func platformHistory(ctx context.Context, adapter platformapi.Transport, source platformapi.Source, start, end time.Time, limit int) ([]platformapi.Message, error) {
	var messages []platformapi.Message
	_, err := readPlatformHistory(ctx, adapter, source, start, end, func(page []platformapi.Message, _ time.Time) error { messages = append(messages, page...); return nil })
	if limit > 0 && len(messages) > limit {
		messages = messages[len(messages)-limit:]
	}
	return messages, err
}
func (e *Engine) pollPlatformSubscriptions(ctx context.Context, cycle *pollCycle, now time.Time, opts downloadOpts) (int, int, error) {
	count, success := 0, 0
	var failures []error
	for index, sub := range cycle.cfg.Subscriptions {
		if !sub.IsEnabled() {
			continue
		}
		adapter := e.platformFor(sub.Platform)
		if adapter == nil {
			failures = append(failures, fmt.Errorf("platform %q unavailable", sub.Platform))
			continue
		}
		if _, optimized := adapter.(*dingtalkdws.Adapter); optimized {
			continue
		}
		e.ensurePlatformIdentity(ctx, sub.Platform, sub.Source.Profile, adapter)
		n, _, err := e.reconcileConversationScan(ctx, cycle, index, adapter, now, conversationScanBoundary{}, opts, nil)
		count += n
		if err != nil {
			failures = append(failures, err)
		} else {
			success++
		}
	}
	return count, success, errors.Join(failures...)
}

// RecentReader is an optional lightweight history read used by the owner reply
// guard. DWS preserves its bounded Poll operation; other adapters reuse Read.
type recentReader interface {
	Poll(context.Context, platformapi.Source, time.Time, time.Time, int) ([]platformapi.Message, error)
}

func pollPlatformRecent(ctx context.Context, adapter platformapi.Transport, source platformapi.Source, start, end time.Time, limit int) ([]platformapi.Message, error) {
	if reader, ok := adapter.(recentReader); ok {
		return reader.Poll(ctx, source, start, end, limit)
	}
	return platformHistory(ctx, adapter, source, start, end, limit)
}

type PlatformInstanceInfo struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	DisplayName string `json:"display_name"`
	Directory   bool   `json:"directory"`
}

func (e *Engine) platformInstances(cfg *dingconfig.Config) []PlatformInstanceInfo {
	result := []PlatformInstanceInfo{}
	e.platformsMu.RLock()
	defer e.platformsMu.RUnlock()
	for name, adapter := range e.platforms {
		typ := firstNonEmpty(cfg.Platforms[name].Type, "dingtalkdws")
		def, _ := e.platformCatalog().Lookup(typ)
		_, directory := adapter.(platformapi.Directory)
		result = append(result, PlatformInstanceInfo{Name: name, Type: typ, DisplayName: firstNonEmpty(def.DisplayName, typ), Directory: directory})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}
