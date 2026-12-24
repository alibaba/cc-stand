// Package dispatch 是派发器：把收件箱里的事件交给处理链，并持有全局并发闸。
//
// 规则：
//   - 只有派发器把事件交给处理方（Handler）；事件源提交事件后不自己启动处理。
//   - 提交 = 先落收件箱，再交付。交付在提交方的协程里同步完成：事件源拿到的返回值就是
//     这次交付的结果（例如建出的轮次），不需要另外等待或轮询。
//   - 同一行事件在一个进程里只交付一次；进程退出时没结束的事件，下次启动由 Recover 重新交付，
//     所以 Handler 对同一事件必须可以重放。
//   - 同一处理键上的串行由处理方保证（每个处理键一条队列）；这个包只提供处理键的拼法和
//     全局并发闸。
//   - 这个包不认识任何具体的事件源、对话或 Agent。
package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
)

// Outcome 是一次交付的结果。
type Outcome struct {
	// Status 是事件交付后的状态：空等同 done；held 表示处理方已接住但还没落到轮次上。
	Status eventinbox.Status
	// Ref 记到事件行上（例如建出的轮次 id）。
	Ref string
	// Value 是只在进程内返回给提交方的结果，不落库。
	Value any
	// Duplicate：这次提交命中了已有的事件，没有再次交付；Status 和 Ref 是已有那一行的。
	Duplicate bool
}

// Handler 处理一类事件。除 ErrDeferred 外，返回错误时事件记为 failed。
type Handler func(ctx context.Context, ev eventinbox.Event) (Outcome, error)

// ErrDeferred 只用于可幂等重放的暂时性故障。保留原行和内容，不能当成业务失败清掉正文。
var ErrDeferred = errors.New("dispatch: deferred")

// ErrNoHandler：这类事件没有登记处理方。
var ErrNoHandler = errors.New("dispatch: no handler for event")

// Dispatcher 把事件从收件箱交给登记的处理方。零值不可用，用 New 创建。
type Dispatcher struct {
	inbox *eventinbox.Inbox

	mu       sync.Mutex
	handlers map[string]Handler
	// claimed 是这个进程里正在交付的事件行：同一行不会被 Submit 和 Recover 同时交付。
	claimed map[int64]struct{}
}

// New 创建派发器。inbox 为 nil 时事件不落库、直接交付（没有状态库的场合，例如只起引擎的测试）。
func New(inbox *eventinbox.Inbox) *Dispatcher {
	return &Dispatcher{inbox: inbox, handlers: map[string]Handler{}, claimed: map[int64]struct{}{}}
}

// Inbox 返回派发器消费的收件箱；没有时为 nil。
func (d *Dispatcher) Inbox() *eventinbox.Inbox { return d.inbox }

func handlerKey(source, kind string) string { return source + "\x00" + kind }

// Handle 登记一类事件的处理方；重复登记以后一次为准。
func (d *Dispatcher) Handle(source, kind string, h Handler) {
	d.mu.Lock()
	d.handlers[handlerKey(source, kind)] = h
	d.mu.Unlock()
}

func (d *Dispatcher) handler(source, kind string) Handler {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.handlers[handlerKey(source, kind)]
}

func (d *Dispatcher) claim(id int64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, taken := d.claimed[id]; taken {
		return false
	}
	d.claimed[id] = struct{}{}
	return true
}

func (d *Dispatcher) release(id int64) {
	d.mu.Lock()
	delete(d.claimed, id)
	d.mu.Unlock()
}

// Submit 提交一个事件：落收件箱后立即交付，返回交付结果。
// PutOnce 命中已有事件时不再交付，返回已有那一行的状态（Duplicate=true）。
func (d *Dispatcher) Submit(ctx context.Context, ev eventinbox.Event, mode eventinbox.PutMode) (Outcome, error) {
	if d.handler(ev.Source, ev.Kind) == nil {
		return Outcome{}, fmt.Errorf("%w: %s/%s", ErrNoHandler, ev.Source, ev.Kind)
	}
	if d.inbox == nil {
		if ev.NotBeforeMS > 0 {
			return Outcome{}, eventinbox.ErrInvalid
		}
		return d.deliver(ctx, ev)
	}
	stored, created, err := d.inbox.Put(ev, mode)
	if err != nil {
		return Outcome{}, fmt.Errorf("dispatch: accept %s/%s event: %w", ev.Source, ev.Kind, err)
	}
	if !created || stored.Status == eventinbox.StatusScheduled {
		return Outcome{Status: stored.Status, Ref: stored.Outcome, Duplicate: !created}, nil
	}
	return d.dispatch(ctx, stored)
}

// DispatchStored delivers an event committed in a source transaction. Fetch the
// durable row again, so a rolled-back receipt or already settled row cannot
// be delivered through this entry point.
func (d *Dispatcher) DispatchStored(ctx context.Context, id int64) (Outcome, error) {
	return d.dispatchStored(ctx, id, false, nil)
}

// DispatchUpdated 占住一行已落库的事件，先执行 update 更新它，再重读并交付。占住期间别处（启动重放、
// 另一次提交）不会交付这一行，所以不会出现「旧内容正在处理，行却已经换成新内容」。
// 别处正在交付时不执行 update，返回 Duplicate 且 Status 为空；update 返回错误时不交付，错误原样返回。
func (d *Dispatcher) DispatchUpdated(ctx context.Context, id int64, update func() error) (Outcome, error) {
	return d.dispatchStored(ctx, id, false, update)
}

func (d *Dispatcher) dispatchStored(ctx context.Context, id int64, replay bool, update func() error) (Outcome, error) {
	if d.inbox == nil || id <= 0 {
		return Outcome{}, errors.New("dispatch: missing committed event")
	}
	// Claim before fetching. Recovery or another delivery may have settled
	// the row since the caller obtained its ID.
	if !d.claim(id) {
		return Outcome{Duplicate: true}, nil
	}
	defer d.release(id)
	if update != nil {
		if err := update(); err != nil {
			return Outcome{}, err
		}
	}
	ev, found, err := d.inbox.Get(id)
	if err != nil {
		return Outcome{}, err
	}
	if !found {
		return Outcome{}, errors.New("dispatch: committed event not found")
	}
	if ev.Status == eventinbox.StatusPending || (replay && ev.Status == eventinbox.StatusHeld) {
		return d.dispatchClaimed(ctx, ev)
	}
	return Outcome{Status: ev.Status, Ref: ev.Outcome, Duplicate: true}, nil
}

// dispatch 交付一行已落库的事件并记下结果。
func (d *Dispatcher) dispatch(ctx context.Context, ev eventinbox.Event) (Outcome, error) {
	if !d.claim(ev.ID) {
		return Outcome{Status: ev.Status, Ref: ev.Outcome, Duplicate: true}, nil
	}
	defer d.release(ev.ID)
	return d.dispatchClaimed(ctx, ev)
}

func (d *Dispatcher) dispatchClaimed(ctx context.Context, ev eventinbox.Event) (Outcome, error) {
	outcome, err := d.deliver(ctx, ev)
	if errors.Is(err, ErrDeferred) {
		return Outcome{Status: ev.Status}, err
	}
	if err != nil {
		if _, markErr := d.inbox.Mark(ev.ID, eventinbox.StatusFailed, "", err.Error()); markErr != nil {
			slog.Warn("dispatch: record failed event", "event", ev.ID, "source", ev.Source, "kind", ev.Kind, "error", markErr)
		}
		return outcome, err
	}
	if outcome.Status == "" {
		outcome.Status = eventinbox.StatusDone
	}
	if _, markErr := d.inbox.Mark(ev.ID, outcome.Status, outcome.Ref, ""); markErr != nil {
		// 处理方已经接住了；状态没记上只会让下次启动多重放一次，处理方按可重放处理。
		slog.Warn("dispatch: record delivered event", "event", ev.ID, "source", ev.Source, "kind", ev.Kind, "error", markErr)
	}
	return outcome, nil
}

func (d *Dispatcher) deliver(ctx context.Context, ev eventinbox.Event) (Outcome, error) {
	h := d.handler(ev.Source, ev.Kind)
	if h == nil {
		return Outcome{}, fmt.Errorf("%w: %s/%s", ErrNoHandler, ev.Source, ev.Kind)
	}
	return h(ctx, ev)
}

// Recover 重新交付上一个进程留下的、还没结束的事件，按接收顺序；早于 notBefore 接收的事件
// 不再交付，直接记为过期。返回重新交付的条数。启动时在接收新事件之前调用一次。
func (d *Dispatcher) Recover(ctx context.Context, notBefore time.Time) (int, error) {
	if d.inbox == nil {
		return 0, nil
	}
	if _, _, err := d.inbox.Prune(time.Time{}, notBefore); err != nil {
		return 0, fmt.Errorf("dispatch: expire stale events: %w", err)
	}
	events, err := d.inbox.Unfinished()
	if err != nil {
		return 0, fmt.Errorf("dispatch: list unfinished events: %w", err)
	}
	delivered := 0
	for _, ev := range events {
		if err := ctx.Err(); err != nil {
			return delivered, err
		}
		outcome, err := d.dispatchStored(ctx, ev.ID, true, nil)
		if err != nil {
			slog.Warn("dispatch: redeliver event failed", "event", ev.ID, "source", ev.Source, "kind", ev.Kind, "error", err)
			continue
		}
		if !outcome.Duplicate {
			delivered++
		}
	}
	return delivered, nil
}
