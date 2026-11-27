//go:build unix

package claudecode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPrepareCmdForKill_SetsSetpgid(t *testing.T) {
	cmd := exec.Command("/bin/true")
	prepareCmdForKill(cmd)
	if cmd.SysProcAttr == nil {
		t.Fatal("SysProcAttr is nil after prepareCmdForKill")
	}
	if !cmd.SysProcAttr.Setpgid {
		t.Fatal("Setpgid not set after prepareCmdForKill")
	}
}

func TestPrepareCmdForKill_PreservesExistingSysProcAttr(t *testing.T) {
	cmd := exec.Command("/bin/true")
	cmd.SysProcAttr = &syscall.SysProcAttr{Foreground: false}
	prepareCmdForKill(cmd)
	if !cmd.SysProcAttr.Setpgid {
		t.Fatal("Setpgid not set when SysProcAttr was pre-populated")
	}
}

func TestPrepareCmdForKill_NilCmd(t *testing.T) {
	// Must not panic on a nil *exec.Cmd.
	prepareCmdForKill(nil)
}

func TestForceKillCmd_NoProcess(t *testing.T) {
	cmd := exec.Command("/bin/true")
	// cmd has not been Start()ed, so cmd.Process is nil.
	if err := forceKillCmd(cmd); err != nil {
		t.Errorf("expected no error on un-started cmd, got %v", err)
	}
}

func TestForceKillCmd_NilCmd(t *testing.T) {
	if err := forceKillCmd(nil); err != nil {
		t.Errorf("expected no error on nil cmd, got %v", err)
	}
}

func TestForceKillAndConfirmCmdEPERMThenGroupGoneSucceeds(t *testing.T) {
	probes := 0
	waits := 0
	err := forceKillAndConfirmCmdWith(
		nil,
		func(*exec.Cmd) error { return syscall.EPERM },
		func(*exec.Cmd) (bool, error) {
			probes++
			if probes == 1 {
				return false, syscall.EPERM
			}
			return false, nil
		},
		3,
		func() { waits++ },
	)
	if err != nil {
		t.Fatalf("confirmed gone process group returned cleanup error: %v", err)
	}
	if probes != 2 || waits != 1 {
		t.Fatalf("probes/waits = %d/%d, want 2/1", probes, waits)
	}
}

func TestForceKillAndConfirmCmdEPERMWithLiveGroupFails(t *testing.T) {
	probes := 0
	waits := 0
	err := forceKillAndConfirmCmdWith(
		nil,
		func(*exec.Cmd) error { return syscall.EPERM },
		func(*exec.Cmd) (bool, error) {
			probes++
			return true, nil
		},
		3,
		func() { waits++ },
	)
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("live process group error = %v, want EPERM", err)
	}
	if !strings.Contains(err.Error(), "remains alive") {
		t.Fatalf("live process group error = %q, want actionable state", err)
	}
	if probes != 3 || waits != 2 {
		t.Fatalf("probes/waits = %d/%d, want 3/2", probes, waits)
	}
}

func TestForceKillAndConfirmCmdEPERMWithUnconfirmedGroupFails(t *testing.T) {
	probes := 0
	err := forceKillAndConfirmCmdWith(
		nil,
		func(*exec.Cmd) error { return syscall.EPERM },
		func(*exec.Cmd) (bool, error) {
			probes++
			return false, syscall.EPERM
		},
		3,
		func() {},
	)
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("unconfirmed process group error = %v, want EPERM", err)
	}
	if !strings.Contains(err.Error(), "disappearance unconfirmed") {
		t.Fatalf("unconfirmed process group error = %q, want actionable state", err)
	}
	if probes != 3 {
		t.Fatalf("probes = %d, want 3", probes)
	}
}

// TestForceKillCmd_KillsGrandchild is the regression test for the original
// bug: spawning a shell that backgrounds a long-running grandchild, then
// proving that forceKillCmd terminates the grandchild along with the direct
// child via process-group kill. Without prepareCmdForKill setting up the
// process group, the grandchild would survive and spin.
func TestForceKillCmd_KillsGrandchild(t *testing.T) {
	// /bin/sh -c 'sleep 60 & echo $! ; wait'
	// The grandchild PID is printed on stdout so we can verify it terminates.
	cmd := exec.Command("/bin/sh", "-c", "sleep 60 & echo $! ; wait")
	prepareCmdForKill(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	cleanupNeeded := true
	t.Cleanup(func() {
		if cleanupNeeded {
			_ = forceKillCmd(cmd)
			_ = cmd.Wait()
		}
	})

	// Read the grandchild PID.
	buf := make([]byte, 32)
	deadline := time.Now().Add(2 * time.Second)
	var grandchildPidStr string
	for time.Now().Before(deadline) {
		n, _ := stdout.Read(buf)
		if n > 0 {
			grandchildPidStr = string(buf[:n])
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if grandchildPidStr == "" {
		t.Fatal("did not receive grandchild PID")
	}

	grandchildPID, err := strconv.Atoi(strings.TrimSpace(grandchildPidStr))
	if err != nil {
		t.Fatalf("parse grandchild PID %q: %v", grandchildPidStr, err)
	}
	grandchildPGID, err := syscall.Getpgid(grandchildPID)
	if err != nil {
		t.Fatalf("get grandchild process group: %v", err)
	}
	if grandchildPGID != cmd.Process.Pid {
		t.Fatalf("grandchild process group = %d, want %d", grandchildPGID, cmd.Process.Pid)
	}

	if err := forceKillCmd(cmd); err != nil {
		t.Fatalf("forceKillCmd: %v", err)
	}
	_ = cmd.Wait()

	// Verify the actual grandchild has terminated. Re-signaling the old process-group
	// ID is not a reliable oracle after Wait: Darwin may return EPERM for the
	// reaped group, and a successful second SIGKILL would not prove the first
	// call killed the descendant. Linux may retain the killed process as a zombie
	// until the container's PID 1 reaps it, so kill(pid, 0) alone is also too strict.
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		running, err := processStillRunning(grandchildPID)
		if err != nil {
			t.Fatalf("check grandchild PID %d: %v", grandchildPID, err)
		}
		if !running {
			cleanupNeeded = false
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("grandchild PID %d is still running after process-group kill", grandchildPID)
}

func TestSignalProcessGroup_NoProcess(t *testing.T) {
	cmd := exec.Command("/bin/true")
	if err := signalProcessGroup(cmd, syscall.SIGTERM); err != nil {
		t.Errorf("expected no error on un-started cmd, got %v", err)
	}
}

func TestSignalProcessGroup_NilCmd(t *testing.T) {
	if err := signalProcessGroup(nil, syscall.SIGTERM); err != nil {
		t.Errorf("expected no error on nil cmd, got %v", err)
	}
}

func TestCloseEphemeralKillsDescendantsAfterWrapperExit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	pidPath := filepath.Join(t.TempDir(), "child.pid")
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "nohup sleep 60 >/dev/null 2>&1 & echo $! > \"$1\"", "sh", pidPath)
	prepareCmdForKill(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("wrapper did not exit")
	}
	data, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	childPID, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	running, err := processStillRunning(childPID)
	if err != nil {
		t.Fatalf("probe test descendant before cleanup: %v", err)
	}
	if !running {
		t.Fatal("test descendant was not running before cleanup")
	}

	cs := &claudeSession{cmd: cmd, stdin: stdin, ctx: ctx, cancel: cancel, done: done}
	if err := cs.CloseEphemeral(); err != nil {
		t.Fatalf("CloseEphemeral: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	var probeErr error
	for time.Now().Before(deadline) {
		running, probeErr = processStillRunning(childPID)
		if probeErr == nil && !running {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	if probeErr != nil {
		t.Fatalf("ephemeral descendant %d state unconfirmed after process-group cleanup: %v", childPID, probeErr)
	}
	t.Fatalf("ephemeral descendant %d survived process-group cleanup", childPID)
}

func TestCloseKillsDescendantsAfterWrapperExit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	pidPath := filepath.Join(t.TempDir(), "child.pid")
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "nohup sleep 60 >/dev/null 2>&1 & echo $! > \"$1\"", "sh", pidPath)
	prepareCmdForKill(cmd)
	t.Cleanup(cancel)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = forceKillCmd(cmd) })
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("wrapper did not exit")
	}
	data, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	childPID, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	running, err := processStillRunning(childPID)
	if err != nil {
		t.Fatalf("probe test descendant before cleanup: %v", err)
	}
	if !running {
		t.Fatal("test descendant was not running before cleanup")
	}

	cs := &claudeSession{cmd: cmd, stdin: stdin, ctx: ctx, cancel: cancel, done: done}
	if err := cs.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	var probeErr error
	for time.Now().Before(deadline) {
		running, probeErr = processStillRunning(childPID)
		if probeErr == nil && !running {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	if probeErr != nil {
		t.Fatalf("session descendant %d state unconfirmed after process-group cleanup: %v", childPID, probeErr)
	}
	t.Fatalf("session descendant %d survived process-group cleanup", childPID)
}

func processStillRunning(pid int) (bool, error) {
	err := syscall.Kill(pid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if runtime.GOOS != "linux" {
		return true, nil
	}

	// An orphaned descendant can remain as a zombie when a Linux container's
	// PID 1 does not reap children. Signal 0 still succeeds for that PID even
	// though the process can no longer run or retain Dream resources.
	statusPath := filepath.Join("/proc", strconv.Itoa(pid), "status")
	data, err := os.ReadFile(statusPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", statusPath, err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "State:" {
			continue
		}
		if len(fields) < 2 {
			return false, fmt.Errorf("read %s: malformed State line", statusPath)
		}
		return fields[1] != "Z" && fields[1] != "X" && fields[1] != "x", nil
	}
	return false, fmt.Errorf("read %s: missing State line", statusPath)
}
