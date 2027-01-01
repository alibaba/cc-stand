package bridge

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/alibaba/cc-stand/plugins/runtime"
)

// 给插件的每个触发器找到它的来源：内置插件的来源在 plugins/ 下，脚本来源在 plugins_script.go。
// 什么时候检查、去重、入箱和重试由框架负责，见 trigger_scheduler.go 和 docs/plugin-heartbeat-design.md。

const (
	defaultPluginCheckInterval = time.Minute
	builtinTriggerCheckTimeout = 30 * time.Second
)

// newPluginTriggerBinder 返回插件触发器的检查方式：内置插件里用同一个来源的触发器合成一次检查，
// 其余声明了 command 的按脚本处理，每条 CC 各查各的。
func newPluginTriggerBinder(e *Engine, pm *PluginManager) BindTrigger {
	builtin := map[string]map[string]TriggerSource{}
	envFn := func(ctx context.Context) pluginruntime.Env {
		return e.pluginEnv(ctx, "", "")
	}
	for _, def := range pluginruntime.DefaultRegistry.List() {
		if def.Triggers != nil {
			builtin[def.ID()] = def.Triggers(envFn)
		}
	}
	return func(manifest PluginManifest, trigger PluginTrigger) (TriggerBinding, bool) {
		binding := TriggerBinding{Interval: defaultPluginCheckInterval, Timeout: builtinTriggerCheckTimeout}
		if sec := manifest.Runtime.IntervalSec; sec > 0 {
			binding.Interval = time.Duration(sec) * time.Second
		}
		if source, ok := builtin[manifest.ID][trigger.ID]; ok {
			binding.Source = source
			return binding, true
		}
		if len(trigger.Command) == 0 {
			return TriggerBinding{}, false
		}
		binding.Source = &scriptTriggerSource{plugins: pm, command: trigger.Command}
		binding.PerCC, binding.Group = true, triggerGroupScript
		binding.Timeout = pluginScriptTimeout(trigger.TimeoutSec, manifest.Runtime.TimeoutSec)
		return binding, true
	}
}

// validatePluginWhenParams 按触发器声明的 when_schema 校验 CC 的 plugin_params。
func validatePluginWhenParams(schema map[string]PluginWhenField, params map[string]any) error {
	if len(params) == 0 {
		return nil
	}
	for k, v := range params {
		if len(schema) == 0 {
			continue
		}
		field, ok := schema[k]
		if !ok {
			return fmt.Errorf("plugin_params has unknown key %q", k)
		}
		switch field.Type {
		case "integer":
			var n int
			switch raw := v.(type) {
			case int:
				n = raw
			case int64:
				n = int(raw)
			case float64:
				n = int(raw)
			default:
				return fmt.Errorf("plugin_params.%s must be integer", k)
			}
			if field.Min != nil && n < *field.Min {
				return fmt.Errorf("plugin_params.%s must be >= %d", k, *field.Min)
			}
			if field.Max != nil && n > *field.Max {
				return fmt.Errorf("plugin_params.%s must be <= %d", k, *field.Max)
			}
		case "string":
			if _, ok := v.(string); !ok {
				return fmt.Errorf("plugin_params.%s must be string", k)
			}
		case "boolean":
			if _, ok := v.(bool); !ok {
				return fmt.Errorf("plugin_params.%s must be boolean", k)
			}
		case "string_list":
			switch v.(type) {
			case []string, []any, string:
			default:
				return fmt.Errorf("plugin_params.%s must be string list", k)
			}
		}
	}
	return nil
}

// ───────────────────────────── daemon 接入 ─────────────────────────────

// startPluginTriggers 开始按时检查插件触发器，返回的函数等它退出。
// 要在 startHeartbeat 之后、持有 daemonMu 时调用，取到的才是这一次运行的内核。
func (s *Server) startPluginTriggers(ctx context.Context) (wait func()) {
	pm := s.pluginManager()
	t := newTriggerScheduler(s.engine, pm, newPluginTriggerBinder(s.engine, pm))
	s.triggers.Store(t)
	done := make(chan struct{})
	go func() { defer close(done); t.Run(ctx) }()
	return func() {
		<-done // 它自己有时限
		s.triggers.CompareAndSwap(t, nil)
	}
}

// refreshPluginTriggers 在 CC 或插件变化后通知重新核对要检查的条目；daemon 没在跑时什么也不做。
func (s *Server) refreshPluginTriggers() {
	if t := s.triggers.Load(); t != nil {
		t.Refresh()
	}
}

// pluginChanged 在插件安装、改动或卸载后调用。
func (s *Server) pluginChanged(id string) {
	s.refreshPluginTriggers()
	s.Broadcast("plugins_changed", map[string]any{"id": id})
}

// handlePluginWatches 返回每条有效的插件 CC 的检查状态；daemon 没在跑时为空。
func (s *Server) handlePluginWatches(r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	watches := []TriggerStatus{}
	if t := s.triggers.Load(); t != nil {
		watches = t.Status()
	}
	return map[string]any{"watches": watches}, nil
}
