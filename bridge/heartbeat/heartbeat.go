// Package heartbeat 是调度内核：到时间就执行登记的函数。
//
// 规则：
//   - 它只认识时间和函数，不知道 CC、插件和事件；新的来源不用改这个包。
//   - 登记是声明式的：Sync 提交一个 owner 现在应有的全部条目，由这里比较增减。
//   - 每个条目在自己的协程里执行，上一次没结束就不会再开始；一个卡住不影响其他条目。
//   - 下次到期从上一次结束时算起；错过多次只执行一次。
//   - 状态只在内存里。Run 结束后不能再次启动，重启时新建一个。
package heartbeat

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"time"
)

const (
	// maxSleep 是计时循环单次最多睡多久。系统休眠时 Go 的计时器会暂停，
	// 所以不一次睡到到期点，而是醒来后按系统时间重新判断。
	maxSleep = 30 * time.Second
	// stopTimeout 是停止时最多等在途的执行多久；不响应取消的执行不能卡住退出。
	stopTimeout = 5 * time.Second
)

// Schedule 决定一个条目什么时候到期。
type Schedule interface {
	// Next 返回 after 之后的下一个到期时刻；零值表示不再到期。
	Next(after time.Time) time.Time
	// String 是规则的规范写法，两条规则相同当且仅当它相同。
	String() string
}

// Every 是固定间隔。
type Every time.Duration

func (d Every) Next(after time.Time) time.Time { return after.Add(time.Duration(d)) }
func (d Every) String() string                 { return "every:" + time.Duration(d).String() }

// Entry 是一个登记的条目。
type Entry struct {
	// Key 在同一个 owner 内唯一。
	Key string
	// Rev 是内容指纹：变化说明用户改过配置，正在降频的条目会立即重试。
	Rev      string
	Schedule Schedule
	// RunAtStart：新条目立即执行一次，否则等到首次到期。
	RunAtStart bool
	// MaxBackoff 是连续失败后最多间隔几个周期；0 表示不降频。
	MaxBackoff int
	// Group 是限流分组，空表示不限。
	Group string
	// Run 执行一次，拿到名额后才调用；due 是计划时刻，不是实际执行时刻。返回错误表示这次执行失败。
	// ctx 只在条目被撤销或调度停止时取消。执行时限由 Run 自己加：时限放在这里的话，
	// 超时之后再撤销，Run 就分不清了。
	Run func(ctx context.Context, due time.Time) error
}

// Status 是一个条目此刻的状态。
type Status struct {
	Owner, Key string
	// StartedAt 是正在进行的这次执行的开始时间；零值表示没有在执行。
	StartedAt time.Time
	// NextDue 是下次到期时刻；执行期间为零值，等待名额时是已经过去的计划时刻。
	NextDue     time.Time
	LastSuccess time.Time
	// LastError 是最近一次失败的原因，成功后清空。
	LastError string
	Failures  int
	// BackingOff：间隔因为连续失败被拉长了。
	BackingOff bool
}

type entryID struct{ owner, key string }

type item struct {
	entry Entry
	due   time.Time
	// busy：已经派发，还没结束（包括在等名额）。
	busy      bool
	startedAt time.Time
	cancel    context.CancelFunc
	// again：执行期间又被要求执行一次。
	again bool
	// removed：执行期间被撤销，等它结束再删；没结束之前同名条目不能重新开始。
	removed bool

	failures    int
	lastSuccess time.Time
	lastError   string
}

// interval 是下一次要间隔几个周期。
func (it *item) interval() int {
	if it.failures == 0 || it.entry.MaxBackoff <= 0 {
		return 1
	}
	return min(1<<min(it.failures-1, 30), it.entry.MaxBackoff)
}

func (it *item) backingOff() bool { return it.interval() > 1 }

func (it *item) nextDue(now time.Time) time.Time {
	due := now
	for range it.interval() {
		if due = it.entry.Schedule.Next(due); due.IsZero() {
			break
		}
	}
	return due
}

// Scheduler 按登记的条目计时和执行。零值不可用，用 New 创建。
type Scheduler struct {
	clock  func() time.Time
	groups map[string]chan struct{}
	// changed 唤醒计时循环重新计算最近的到期点。
	changed chan struct{}
	wg      sync.WaitGroup

	mu       sync.Mutex
	items    map[entryID]*item
	lastTick time.Time
}

// New 创建调度器；groupLimits 是各限流分组同时执行的上限。
func New(groupLimits map[string]int) *Scheduler {
	s := &Scheduler{
		clock:   time.Now,
		groups:  make(map[string]chan struct{}, len(groupLimits)),
		changed: make(chan struct{}, 1),
		items:   map[entryID]*item{},
	}
	for group, limit := range groupLimits {
		s.groups[group] = make(chan struct{}, max(limit, 1))
	}
	return s
}

// now 去掉单调时钟读数：休眠期间单调时钟会停，到期判断只看系统时间。
func (s *Scheduler) now() time.Time { return s.clock().Round(0) }

func (s *Scheduler) notify() {
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

// Sync 提交一个 owner 现在应有的全部条目：新出现的登记，消失的撤销并取消在途的执行。
// 其他 owner 的条目不受影响。
func (s *Scheduler) Sync(owner string, entries []Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	wanted := make(map[string]bool, len(entries))
	for _, entry := range entries {
		wanted[entry.Key] = true
		id := entryID{owner, entry.Key}
		it := s.items[id]
		if it == nil {
			it = &item{entry: entry, due: now}
			if !entry.RunAtStart {
				it.due = entry.Schedule.Next(now)
			}
			s.items[id] = it
			continue
		}
		old := it.entry
		it.entry = entry
		switch {
		case it.removed:
			// 撤销后又登记，而旧的执行还没退出：当作新条目，等它退出再开始。
			it.removed, it.again = false, entry.RunAtStart
			it.failures, it.lastError, it.lastSuccess = 0, "", time.Time{}
		case old.Schedule.String() != entry.Schedule.String():
			it.failures = 0
			it.due = entry.Schedule.Next(now)
			if it.busy && it.startedAt.IsZero() {
				// 还在等名额：旧计划的这一次作废，退出后按新计划算。
				it.cancel()
			}
		case old.Rev != entry.Rev && it.failures > 0:
			it.failures = 0
			it.due = now
		}
	}
	for id, it := range s.items {
		if id.owner != owner || wanted[id.key] {
			continue
		}
		if !it.busy {
			delete(s.items, id)
			continue
		}
		it.removed = true
		it.cancel()
	}
	s.notify()
}

// CheckNow 是本人显式要求检查。允许提前结束退避，但不清零失败次数，
// 也不在已派发的检查后追加一次。由原计时循环派发，复用取消、并发和改期逻辑。
func (s *Scheduler) CheckNow(owner, key, rev string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	it := s.items[entryID{owner, key}]
	if it == nil || it.removed || it.entry.Rev != rev || it.busy {
		return false
	}
	it.due = s.now()
	s.notify()
	return true
}

// Wake 让一个条目提前执行一次。正在执行时，结束后再执行一次；还在等名额时，等到的那次就算；降频期间忽略。
// 它说的是「外部有变化」，之后改了计划也仍然有效。
func (s *Scheduler) Wake(owner, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it := s.items[entryID{owner, key}]
	if it == nil || it.removed || it.backingOff() {
		return
	}
	if it.busy {
		it.again = true
		return
	}
	it.due = s.now()
	s.notify()
}

func (it *item) status(id entryID) Status {
	st := Status{
		Owner: id.owner, Key: id.key, StartedAt: it.startedAt, NextDue: it.due,
		LastSuccess: it.lastSuccess, LastError: it.lastError, Failures: it.failures, BackingOff: it.backingOff(),
	}
	if !it.startedAt.IsZero() {
		st.NextDue = time.Time{}
	}
	return st
}

// StatusFor 只读取指定条目，避免展示一条 CC 时遍历并排序全部调度项。
func (s *Scheduler) StatusFor(owner, key string) Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := entryID{owner, key}
	if it := s.items[id]; it != nil && !it.removed {
		return it.status(id)
	}
	return Status{}
}

// Status 返回全部条目的状态，按 owner 和 key 排序。
func (s *Scheduler) Status() []Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Status, 0, len(s.items))
	for id, it := range s.items {
		if it.removed {
			continue
		}
		out = append(out, it.status(id))
	}
	slices.SortFunc(out, func(a, b Status) int {
		return cmp.Or(cmp.Compare(a.Owner, b.Owner), cmp.Compare(a.Key, b.Key))
	})
	return out
}

// Run 开始计时，阻塞到 ctx 结束；返回前取消在途的执行并等它们退出，最多等 stopTimeout。
func (s *Scheduler) Run(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			s.waitRunning()
			return
		case <-s.changed:
		case <-timer.C:
		}
		if ctx.Err() == nil {
			timer.Reset(s.tick(ctx))
		}
	}
}

func (s *Scheduler) waitRunning() {
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	timer := time.NewTimer(stopTimeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		slog.Warn("heartbeat: stopped while some runs have not returned")
	}
}

// tick 派发到期的条目，返回最多可以睡多久。它不执行任何登记的函数。
func (s *Scheduler) tick(ctx context.Context) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	// 系统时间被往回调：原来的到期时刻变得很远，按现在的时间重新算。
	clockMovedBack := now.Before(s.lastTick)
	s.lastTick = now
	wait := maxSleep
	for id, it := range s.items {
		if it.busy || it.due.IsZero() {
			continue
		}
		if clockMovedBack && it.due.After(now) {
			if it.due = it.nextDue(now); it.due.IsZero() {
				continue
			}
		}
		if left := it.due.Sub(now); left > 0 {
			wait = min(wait, left)
			continue
		}
		s.start(ctx, id, it)
	}
	return wait
}

// start 在新的协程里执行一次；调用方持有 mu。
func (s *Scheduler) start(parent context.Context, id entryID, it *item) {
	ctx, cancel := context.WithCancel(parent)
	it.busy, it.cancel = true, cancel
	due := it.due
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		entry, release, err := s.begin(ctx, it)
		if err == nil {
			err = run(ctx, id, entry, due)
			release()
		}
		s.finish(id, it, entry, ctx.Err() != nil, err)
	}()
}

// begin 等到名额后标记开始，返回此刻的条目内容：等待期间可能已经被 Sync 换过。
func (s *Scheduler) begin(ctx context.Context, it *item) (Entry, func(), error) {
	s.mu.Lock()
	group := it.entry.Group
	s.mu.Unlock()
	for {
		release, err := s.Acquire(ctx, group)
		s.mu.Lock()
		if err == nil {
			// 和 Sync 用同一把锁：要么这里看到取消，要么 Sync 看到已经开始。
			err = ctx.Err()
		}
		entry := it.entry
		if err == nil && entry.Group == group {
			it.startedAt = s.now()
			it.again = false // 开始之前收到的提示，这一次就能看到
			s.mu.Unlock()
			return entry, release, nil
		}
		s.mu.Unlock()
		release()
		if err != nil {
			return entry, nil, err
		}
		group = entry.Group // 等待期间换了分组：重新等新分组的名额
	}
}

// Acquire 让手动检查和调度检查共用分组名额。成功后调用方负责释放。
func (s *Scheduler) Acquire(ctx context.Context, group string) (release func(), err error) {
	if group == "" {
		return func() {}, nil
	}
	slots, ok := s.groups[group]
	if !ok {
		return func() {}, fmt.Errorf("heartbeat: unknown group %q", group)
	}
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	case <-ctx.Done():
		return func() {}, ctx.Err()
	}
}

func run(ctx context.Context, id entryID, entry Entry, due time.Time) (err error) {
	defer func() {
		if r := recover(); r != nil {
			// panic 的内容可能带着外部数据，只记类型；位置看堆栈。
			slog.Error("heartbeat: run panicked", "owner", id.owner, "key", id.key, "type", fmt.Sprintf("%T", r), "stack", string(debug.Stack()))
			err = errors.New("heartbeat: run panicked")
		}
	}()
	return entry.Run(ctx, due)
}

// finish 记下结果并算出下次到期；entry 是这次执行用的那一份，可能已经被 Sync 换掉。
func (s *Scheduler) finish(id entryID, it *item, entry Entry, canceled bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.notify()
	it.busy, it.startedAt, it.cancel = false, time.Time{}, nil
	if it.removed {
		delete(s.items, id)
		return
	}
	now := s.now()
	again := it.again
	it.again = false
	switch {
	case canceled:
		// 被撤销后又登记、等名额时换了计划，或者调度器在停止：不算成功也不算失败。
	case err == nil:
		it.failures, it.lastError, it.lastSuccess = 0, "", now
	case entry.Rev != it.entry.Rev:
		// 执行期间用户改过配置：旧配置的失败不计入降频，用新配置马上再试。
		it.lastError, again = err.Error(), true
	default:
		it.failures++
		it.lastError = err.Error()
		again = again && !it.backingOff()
	}
	if again {
		it.due = now
		return
	}
	it.due = it.nextDue(now)
}
