//go:build unix

package acpsession

import (
	"bufio"
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestProcessCloseEscalatesAndRecordsAbandonedWait(t *testing.T) {
	for _, abandoned := range []bool{false, true} {
		t.Run(map[bool]string{false: "force-kill", true: "abandon"}[abandoned], func(t *testing.T) {
			before := len(agentruntime.DefaultLeakRegistry().Snapshot())
			cmd := exec.Command("sh", "-c", "trap '' TERM; echo ready; while :; do sleep 60; done")
			prepareCmdForKill(cmd)
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			p := &process{cmd: cmd, stdin: stdin, done: make(chan struct{}), client: newClient(context.Background(), t.TempDir(), "default", nil, newEventSink(2))}
			if _, err := bufio.NewReader(stdout).ReadString('\n'); err != nil {
				t.Fatal(err)
			}
			waited := make(chan struct{})
			go func() {
				_ = cmd.Wait()
				close(waited)
				if !abandoned {
					close(p.done)
				}
			}()
			t.Cleanup(func() { _ = forceKillCmd(cmd); <-waited })
			start := time.Now()
			err = p.Close()
			if (err != nil) != abandoned {
				t.Fatalf("Close = %v, abandoned=%t", err, abandoned)
			}
			if elapsed := time.Since(start); elapsed < closeTimeout || elapsed > closeTimeout+4*time.Second {
				t.Fatalf("Close budget = %s", elapsed)
			}
			leaks := agentruntime.DefaultLeakRegistry().Snapshot()
			want := before
			if abandoned {
				want++
			}
			if len(leaks) != want {
				t.Fatalf("leak records = %d, want %d", len(leaks), want)
			}
			if abandoned && (leaks[0].PID != cmd.Process.Pid || leaks[0].Owner != "acp") {
				t.Fatalf("wrong process leak: %#v", leaks[0])
			}
			_ = p.Close()
		})
	}
}

func TestProcessClosePreservesDirectGroupCleanupFailure(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	prepareCmdForKill(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = forceKillCmd(cmd); _ = cmd.Wait() }()
	failure := errors.New("synthetic direct group cleanup failure")
	p := &process{cmd: cmd, stdin: stdin, done: make(chan struct{}), cleanupErr: failure,
		client: newClient(t.Context(), t.TempDir(), "default", nil, newEventSink(2))}
	close(p.done)
	before := len(agentruntime.DefaultLeakRegistry().Snapshot())
	for i := 0; i < 2; i++ {
		if err := p.Close(); !errors.Is(err, failure) {
			t.Fatalf("cleanup failure lost: %v", err)
		}
	}
	records := agentruntime.DefaultLeakRegistry().Snapshot()
	if len(records) != before+1 || records[0].PID != cmd.Process.Pid || records[0].Owner != "acp" {
		t.Fatalf("missing or duplicate cleanup failure: %+v", records)
	}
}
