package bridge

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"
)

const (
	pluginTriggerCheckInterval = time.Minute
	// pluginTriggerCheckTimeout 是一次检查的总时限，每个检查各算各的。
	pluginTriggerCheckTimeout = 40 * time.Second
	// maxConcurrentPluginChecks 限制同时执行的检查数量。
	maxConcurrentPluginChecks = 4
)

// pluginTriggerRunner 按固定间隔检查插件触发器，和收消息的循环互不等待。
//
//   - 每个检查在自己的协程里执行：一个卡住，不影响下一次心跳、其他插件和收消息。
//   - 同一个检查上一次没结束时，这一次跳过，不排队。
//   - 每次心跳现查生效中的 Watch：CC 暂停、插件停用或撤销授权后不再检查。
//
// 按插件声明间隔、连续失败降频和登记契约见 issue #93，这里不做。
type pluginTriggerRunner struct {
	resolve func() ([]PluginWatch, error)
	check   func(ctx context.Context, watches []PluginWatch, now time.Time)

	slots chan struct{}
	wg    sync.WaitGroup

	mu      sync.Mutex
	running map[string]bool
}

func newPluginTriggerRunner(
	resolve func() ([]PluginWatch, error),
	check func(ctx context.Context, watches []PluginWatch, now time.Time),
) *pluginTriggerRunner {
	return &pluginTriggerRunner{
		resolve: resolve, check: check,
		slots: make(chan struct{}, maxConcurrentPluginChecks), running: map[string]bool{},
	}
}

// pluginCheckKey 决定哪些 Watch 合成一次检查。官方日历和待办按插件合并，共用一次平台查询；
// 脚本触发器每条 CC 各跑一次。
func pluginCheckKey(w PluginWatch) string {
	if len(w.trigger.Command) == 0 {
		return w.PluginID
	}
	return strings.Join([]string{w.PluginID, w.TriggerID, w.CCID}, ":")
}

// run 立即检查一次，之后每个间隔一次；ctx 结束后等在途的检查退出再返回。
func (r *pluginTriggerRunner) run(ctx context.Context, interval time.Duration) {
	defer r.wg.Wait()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		r.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *pluginTriggerRunner) tick(ctx context.Context) {
	watches, err := r.resolve()
	if err != nil {
		slog.Warn("resolve plugin watches failed", "error", err)
		return
	}
	groups := map[string][]PluginWatch{}
	for _, w := range watches {
		key := pluginCheckKey(w)
		groups[key] = append(groups[key], w)
	}
	for key, group := range groups {
		if !r.begin(key) {
			slog.Warn("plugin trigger check skipped: previous run has not finished", "check", key)
			continue
		}
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			defer r.end(key)
			select {
			case r.slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-r.slots }()
			checkCtx, cancel := context.WithTimeout(ctx, pluginTriggerCheckTimeout)
			defer cancel()
			r.check(checkCtx, group, time.Now())
		}()
	}
}

func (r *pluginTriggerRunner) begin(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running[key] {
		return false
	}
	r.running[key] = true
	return true
}

func (r *pluginTriggerRunner) end(key string) {
	r.mu.Lock()
	delete(r.running, key)
	r.mu.Unlock()
}
