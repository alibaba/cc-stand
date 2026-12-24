//go:build unix

package handoffwatch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fakeBridge 按次序回答；没写的调用按「没事」回答。
type fakeBridge struct {
	mu    sync.Mutex
	calls []string
	reqs  []Request
	reply func(n int, op string, req Request) (*Response, error)
}

func (b *fakeBridge) Call(ctx context.Context, op string, req Request) (*Response, error) {
	b.mu.Lock()
	n := 0
	for _, c := range b.calls {
		if c == op {
			n++
		}
	}
	b.calls, b.reqs = append(b.calls, op), append(b.reqs, req)
	b.mu.Unlock()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if response, err := b.reply(n, op, req); response != nil || err != nil {
		return response, err
	}
	switch op {
	case "lease":
		return &Response{Status: "accepted", Lease: "lease_1", HandoffID: "handoff_1", Prompt: "读交接包\n"}, nil
	case "run-start":
		return &Response{Status: "accepted", RunID: "run_" + strconv.Itoa(n+1)}, nil
	case "renew":
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
		return &Response{Status: "timeout"}, nil
	}
	return &Response{Status: "accepted"}, nil
}

func (b *fakeBridge) ops(op string) []Request {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Request
	for i, c := range b.calls {
		if c == op {
			out = append(out, b.reqs[i])
		}
	}
	return out
}

func newWatcher(t *testing.T, b *fakeBridge, script string) (*Watcher, *bytes.Buffer) {
	t.Helper()
	log := &bytes.Buffer{}
	return &Watcher{Bridge: b, Handoff: "handoff_1", Dir: t.TempDir(), Command: []string{"/bin/sh", "-c", script}, Grace: 100 * time.Millisecond, Connect: 100 * time.Millisecond, Log: log}, log
}

func stopResponse(reason string) *Response {
	return &Response{Status: "accepted", Control: "stop", Reason: reason}
}

// runs：bridge 说起几个就起几个，之后让值守停下。
func runs(n int) func(int, string, Request) (*Response, error) {
	started := 0
	return func(_ int, op string, req Request) (*Response, error) {
		switch {
		case op == "run-start":
			started++
		case op == "renew" && req.RunID == "" && started < n:
			return &Response{Status: "accepted", Run: true}, nil
		case op == "renew" && req.RunID == "":
			return stopResponse("owner_closed"), nil
		}
		return nil, nil
	}
}

func TestWatchRunsOneFreshProcessPerRun(t *testing.T) {
	b := &fakeBridge{reply: runs(3)}
	w, _ := newWatcher(t, b, `cat >"$OUT/$RUN.prompt"; echo "$$ $PWD" >"$OUT/$RUN.pid"`)
	out := t.TempDir()
	w.Env = func(handoff, run string) []string { return []string{"OUT=" + out, "RUN=" + run, "PATH=/usr/bin:/bin"} }
	err := w.Run(context.Background())
	var stop *Stopped
	if !errors.As(err, &stop) || stop.Reason != "owner_closed" || stop.Failed() {
		t.Fatalf("err = %v", err)
	}
	pids := map[string]bool{}
	for i := 1; i <= 3; i++ {
		prompt, _ := os.ReadFile(filepath.Join(out, fmt.Sprintf("run_%d.prompt", i)))
		pid, _ := os.ReadFile(filepath.Join(out, fmt.Sprintf("run_%d.pid", i)))
		if string(prompt) != "读交接包\n" || len(pid) == 0 {
			t.Fatalf("run %d: prompt %q pid %q", i, prompt, pid)
		}
		pids[strings.Fields(string(pid))[0]] = true
	}
	if len(pids) != 3 {
		t.Fatalf("processes = %v, want three different ones", pids)
	}
	ends := b.ops("run-end")
	if len(ends) != 3 {
		t.Fatalf("run-end = %d", len(ends))
	}
	for i, end := range ends {
		if end.RunID != fmt.Sprintf("run_%d", i+1) || end.Outcome != OutcomeExit || end.ExitCode == nil || *end.ExitCode != 0 || end.Lease != "lease_1" {
			t.Fatalf("run-end %d = %+v", i, end)
		}
	}
	if len(b.ops("lease-release")) != 1 {
		t.Fatal("the lease was not released on exit")
	}
}

func TestWatchReportsCommandsThatCannotStart(t *testing.T) {
	b := &fakeBridge{reply: func(n int, op string, req Request) (*Response, error) {
		switch {
		case op == "renew" && req.RunID == "":
			return &Response{Status: "accepted", Run: true}, nil
		case op == "run-end" && n == 1:
			return stopResponse("empty_runs"), nil
		}
		return nil, nil
	}}
	w, log := newWatcher(t, b, "")
	w.Command = []string{filepath.Join(t.TempDir(), "missing")}
	var stop *Stopped
	if err := w.Run(context.Background()); !errors.As(err, &stop) || stop.Reason != "empty_runs" || !stop.Failed() {
		t.Fatalf("err = %v", err)
	}
	ends := b.ops("run-end")
	if len(ends) != 2 || *ends[0].ExitCode != exitNotStarted || ends[0].Outcome != OutcomeExit {
		t.Fatalf("run-end = %+v", ends)
	}
	if !strings.Contains(log.String(), "命令起不来") {
		t.Fatalf("log = %s", log)
	}
}

// TestWatchEndsOnlyItsOwnProcessGroup：时限、停止指示、Ctrl-C 都要连孙进程一起结束；不理会 SIGTERM 的强行结束。
func TestWatchEndsOnlyItsOwnProcessGroup(t *testing.T) {
	for _, tc := range []struct {
		name, outcome string
		timeout       time.Duration
		stop, cancel  bool
	}{
		{name: "timeout", outcome: OutcomeTimeout, timeout: 300 * time.Millisecond},
		{name: "stop", outcome: OutcomeAborted, stop: true},
		{name: "ctrl_c", outcome: OutcomeAborted, cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ready := filepath.Join(t.TempDir(), "ready")
			up := func() bool { _, err := os.Stat(ready); return err == nil }
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			started := false
			b := &fakeBridge{}
			b.reply = func(_ int, op string, req Request) (*Response, error) {
				switch {
				case op == "run-start":
					started = true
				case op == "renew" && req.RunID == "" && !started:
					return &Response{Status: "accepted", Run: true}, nil
				case op == "renew" && req.RunID == "":
					return stopResponse("owner_closed"), nil
				case op == "renew" && up() && tc.stop:
					return stopResponse("owner_closed"), nil
				case op == "renew" && up() && tc.cancel:
					cancel()
				}
				return nil, nil
			}
			w, _ := newWatcher(t, b, `trap '' TERM; /bin/sh -c 'trap "" TERM; echo $$ >"$0.tmp"; mv "$0.tmp" "$0"; while :; do sleep 0.05; done' "$READY" & wait; while :; do sleep 0.05; done`)
			w.RunTimeout = tc.timeout
			w.Env = func(string, string) []string { return []string{"READY=" + ready, "PATH=/usr/bin:/bin"} }
			err := w.Run(ctx)
			if tc.cancel && err != nil || !tc.cancel && err == nil {
				t.Fatalf("err = %v", err)
			}
			ends := b.ops("run-end")
			if len(ends) != 1 || ends[0].Outcome != tc.outcome {
				t.Fatalf("run-end = %+v", ends)
			}
			data, err := os.ReadFile(ready)
			if err != nil {
				t.Fatal(err)
			}
			pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
			for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("grandchild %d is still running", pid)
				}
			}
		})
	}
}

// TestWatchKilledLeavesTheRunWriting：值守进程被 kill -9 时来不及停它起的回合，那个回合照样在写仓库。
// 这是现状，不是想要的结果：之后再起一个回合，就可能是两个进程同时写一个目录。
func TestWatchKilledLeavesTheRunWriting(t *testing.T) {
	const helper = "HANDOFFWATCH_TEST_OUT"
	if out := os.Getenv(helper); out != "" { // 被杀的那个值守进程
		w, _ := newWatcher(t, &fakeBridge{reply: runs(1)}, `echo $$ >"$OUT.pid"; while [ ! -e "$OUT.stop" ]; do echo x >>"$OUT"; sleep 0.02; done`)
		w.Env = func(string, string) []string { return []string{"OUT=" + out, "PATH=/usr/bin:/bin"} }
		_ = w.Run(context.Background())
		return
	}
	out := filepath.Join(t.TempDir(), "written")
	written := func() int { data, _ := os.ReadFile(out); return len(data) / 2 }
	grows := func(from int) bool {
		for deadline := time.Now().Add(5 * time.Second); written() <= from; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				return false
			}
		}
		return true
	}
	watcher := exec.Command(os.Args[0], "-test.run", "^"+t.Name()+"$")
	watcher.Env = append(os.Environ(), helper+"="+out)
	if err := watcher.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { // 不按进程名杀，让它自己停
		_ = os.WriteFile(out+".stop", nil, 0o600)
		data, _ := os.ReadFile(out + ".pid")
		pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		for deadline := time.Now().Add(5 * time.Second); pid != 0 && syscall.Kill(pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Errorf("run %d is still there", pid)
				return
			}
		}
	}()
	if !grows(0) {
		t.Fatal("the run never started")
	}
	if err := watcher.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = watcher.Wait()
	if before := written(); !grows(before + 10) {
		t.Fatalf("the run stopped with its watcher: %d lines, then %d", before, written())
	}
}

// TestWatchReconnects：cc-stand 重启期间用同一个事件 ID 重试，不多起回合。
func TestWatchReconnects(t *testing.T) {
	started := false
	b := &fakeBridge{reply: func(n int, op string, req Request) (*Response, error) {
		switch {
		case op == "run-start" && n == 0, op == "run-end" && n == 0:
			return nil, fmt.Errorf("%w: refused", ErrUnavailable)
		case op == "run-start":
			started = true
			return &Response{Status: "duplicate", RunID: "run_1"}, nil
		case op == "renew" && req.RunID == "" && !started:
			return &Response{Status: "accepted", Run: true}, nil
		case op == "renew" && req.RunID == "":
			return stopResponse("owner_closed"), nil
		}
		return nil, nil
	}}
	w, log := newWatcher(t, b, `echo x >>"$OUT"`)
	out := filepath.Join(t.TempDir(), "count")
	w.Env = func(string, string) []string { return []string{"OUT=" + out} }
	_ = w.Run(context.Background())
	starts, ends := b.ops("run-start"), b.ops("run-end")
	if len(starts) != 2 || starts[0].Event == "" || starts[0].Event != starts[1].Event {
		t.Fatalf("run-start = %+v", starts)
	}
	if len(ends) != 2 || ends[0].RunID != "run_1" || ends[1].RunID != "run_1" {
		t.Fatalf("run-end = %+v", ends)
	}
	if data, _ := os.ReadFile(out); string(data) != "x\n" {
		t.Fatalf("runs = %q", data)
	}
	if !strings.Contains(log.String(), "重新连上了") {
		t.Fatalf("log = %s", log)
	}
}

func TestWatchExitsWithoutALease(t *testing.T) {
	for _, reason := range []string{"watcher_active", "code_used", "outside_grant", "watch_off", "watch_paused"} {
		b := &fakeBridge{reply: func(_ int, op string, _ Request) (*Response, error) {
			return &Response{Status: "refused", Reason: reason, Message: "说明"}, nil
		}}
		w, _ := newWatcher(t, b, "exit 0")
		var stop *Stopped
		if err := w.Run(context.Background()); !errors.As(err, &stop) || stop.Reason != reason || !stop.Failed() {
			t.Fatalf("%s: err = %v", reason, err)
		}
		if !slices.Equal(b.calls, []string{"lease"}) {
			t.Fatalf("%s: calls = %v", reason, b.calls)
		}
	}
	unreachable := &fakeBridge{reply: func(int, string, Request) (*Response, error) { return nil, ErrUnavailable }}
	w, _ := newWatcher(t, unreachable, "exit 0")
	if err := w.Run(context.Background()); !errors.Is(err, ErrUnavailable) || len(unreachable.calls) != 1 {
		t.Fatalf("first connection: err %v, calls %v", err, unreachable.calls)
	}

	// 第一次取租约正碰上重启：用同一个 Holder 再来，接手码不会被当成用过了。
	var holders []string
	restarting := &fakeBridge{reply: func(n int, op string, req Request) (*Response, error) {
		holders = append(holders, req.Holder+"/"+req.Code)
		if n == 0 {
			return nil, ErrUnavailable
		}
		return &Response{Status: "refused", Reason: "watch_off"}, nil
	}}
	w, _ = newWatcher(t, restarting, "exit 0")
	w.Handoff, w.Code, w.Connect = "", "code-1", 10*time.Second
	var stop *Stopped
	if err := w.Run(context.Background()); !errors.As(err, &stop) || len(holders) != 2 || holders[0] != holders[1] {
		t.Fatalf("retry of the first lease: err %v, holders %v", err, holders)
	}
}

// TestWatchRestsBetweenRuns：最短间隔里照常续租，但不问「该不该起」。
func TestWatchRestsBetweenRuns(t *testing.T) {
	b := &fakeBridge{reply: runs(2)}
	w, _ := newWatcher(t, b, "exit 0")
	w.MinInterval = 200 * time.Millisecond
	started := time.Now()
	_ = w.Run(context.Background())
	if took := time.Since(started); took < 400*time.Millisecond {
		t.Fatalf("took %s", took)
	}
	resting := 0
	for i, op := range b.calls {
		if op == "renew" && b.reqs[i].RunID != "" {
			resting++
		}
	}
	if resting < 4 {
		t.Fatalf("renewals while resting = %d", resting)
	}
}
