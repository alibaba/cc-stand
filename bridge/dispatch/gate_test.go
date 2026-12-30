package dispatch

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestGateGrantsFIFOOrder(t *testing.T) {
	gate := NewGate(1)
	if err := gate.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	order := make(chan int, 3)
	var started sync.WaitGroup
	for i := 1; i <= 3; i++ {
		started.Add(1)
		go func(n int) {
			started.Done()
			if err := gate.Acquire(context.Background()); err != nil {
				t.Error(err)
				return
			}
			order <- n
			gate.Release()
		}(i)
		// 保证入队顺序确定：等待上一个 waiter 已挂起。
		time.Sleep(10 * time.Millisecond)
	}
	started.Wait()
	gate.Release()
	for want := 1; want <= 3; want++ {
		select {
		case got := <-order:
			if got != want {
				t.Fatalf("grant order got %d, want %d (FIFO)", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("waiter %d never granted", want)
		}
	}
}

func TestGateCancelWhileQueued(t *testing.T) {
	gate := NewGate(1)
	if err := gate.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancelled := make(chan error, 1)
	go func() { cancelled <- gate.Acquire(ctx) }()
	time.Sleep(10 * time.Millisecond)
	cancel()
	select {
	case err := <-cancelled:
		if err == nil {
			t.Fatal("cancelled acquire returned nil")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled acquire did not return")
	}
	// 取消不能吞掉槽位：下一个 waiter 仍能拿到授权。
	done := make(chan struct{})
	go func() {
		if err := gate.Acquire(context.Background()); err != nil {
			t.Error(err)
		}
		close(done)
	}()
	time.Sleep(10 * time.Millisecond)
	gate.Release()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("slot lost to cancelled waiter")
	}
}
