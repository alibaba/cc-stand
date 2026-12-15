//go:build darwin || linux

package agentruntime

import (
	"encoding/json"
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

func TestOwnedProcessHelper(t *testing.T) {
	mode := os.Getenv("CC_STAND_OWNED_TEST")
	if mode == "" {
		return
	}
	root := os.Getenv("CC_STAND_OWNED_TEST_ROOT")
	if mode == "worker" {
		child := exec.Command("sleep", "60")
		if child.Start() != nil {
			os.Exit(10)
		}
		writeOwnedTestMarker(root, "worker", strconv.Itoa(os.Getpid())+" "+strconv.Itoa(child.Process.Pid))
		_ = child.Wait()
		os.Exit(0)
	}
	self, _ := os.Executable()
	cmd := exec.Command(self, "-test.run=^TestOwnedProcessHelper$")
	cmd.Env = append(os.Environ(), "CC_STAND_OWNED_TEST=worker")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	release, err := StartOwnedCommand(cmd)
	if err != nil {
		os.Exit(11)
	}
	writeOwnedTestMarker(root, "guardian", strconv.Itoa(cmd.Process.Pid))
	_ = cmd.Wait()
	release()
	os.Exit(0)
}

func TestOwnedProcessParentDeathAndReconcile(t *testing.T) {
	for _, mode := range []string{"parent-killed", "live-owner", "identity-mismatch", "orphan-reconcile"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "registry")
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			owner := exec.Command(self, "-test.run=^TestOwnedProcessHelper$")
			owner.Env = append(os.Environ(), "CC_STAND_OWNED_TEST=owner", "CC_STAND_OWNED_TEST_ROOT="+root, OwnedProcessRegistryEnv+"="+dir)
			if err := owner.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = owner.Process.Kill(); _ = owner.Wait() }()
			read := func(name string) string {
				until := time.Now().Add(8 * time.Second)
				for {
					data, e := os.ReadFile(filepath.Join(root, name))
					if e == nil {
						return string(data)
					}
					if time.Now().After(until) {
						t.Fatalf("missing %s", name)
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			guardian, _ := strconv.Atoi(read("guardian"))
			var worker, tool int
			if _, err := fmt.Sscanf(read("worker"), "%d %d", &worker, &tool); err != nil {
				t.Fatal(err)
			}
			defer syscall.Kill(-guardian, syscall.SIGKILL)
			recordPath := filepath.Join(dir, strconv.Itoa(guardian)+".json")
			data, err := os.ReadFile(recordPath)
			if err != nil {
				t.Fatal(err)
			}
			var r ownedProcessRecord
			if json.Unmarshal(data, &r) != nil {
				t.Fatal("invalid record")
			}
			switch mode {
			case "live-owner":
				if err := ReapOwnedProcesses(dir); err != nil {
					t.Fatal(err)
				}
				if syscall.Kill(guardian, 0) != nil {
					t.Fatal("live owner's child killed")
				}
				_ = owner.Process.Kill()
			case "identity-mismatch":
				r.Identity += "-wrong"
				r.OwnerIdentity += "-wrong"
				data, _ = json.Marshal(r)
				_ = os.WriteFile(recordPath, data, 0600)
				if err := ReapOwnedProcesses(dir); err != nil {
					t.Fatal(err)
				}
				if syscall.Kill(guardian, 0) != nil {
					t.Fatal("mismatched identity killed")
				}
				_ = owner.Process.Kill()
			case "orphan-reconcile":
				// A changed owner birth identity models a recycled owner PID. The real
				// guardian is still alive, proving that reconciliation actually kills it.
				r.OwnerIdentity += "-previous-instance"
				data, _ = json.Marshal(r)
				_ = os.WriteFile(recordPath, data, 0600)
				if err := ReapOwnedProcesses(dir); err != nil {
					t.Fatal(err)
				}
			default:
				_ = owner.Process.Kill()
			}
			_ = owner.Wait()
			until := time.Now().Add(6 * time.Second)
			for _, pid := range []int{guardian, worker, tool} {
				for !processExitedForTest(pid) {
					if time.Now().After(until) {
						t.Fatalf("PID %d survived %s", pid, mode)
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
		})
	}
}

// Exited accepts a missing PID or a Linux zombie. Container PID 1 may leave a
// killed orphan unreaped: kill(pid, 0) still succeeds, but it cannot execute.
// Read/parse failures fail closed so a live child never passes the assertion.
func processExitedForTest(pid int) bool {
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	if runtime.GOOS != "linux" {
		return false
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	}
	end := strings.LastIndexByte(string(data), ')')
	if end < 0 {
		return false
	}
	fields := strings.Fields(string(data[end+1:]))
	return len(fields) > 0 && fields[0] == "Z"
}

// Publish helper markers atomically so the parent cannot observe a truncated
// PID file between OpenFile and Write while packages run concurrently.
func writeOwnedTestMarker(root, name, value string) {
	tmp := filepath.Join(root, name+".tmp")
	if os.WriteFile(tmp, []byte(value), 0600) != nil {
		os.Exit(12)
	}
	if os.Rename(tmp, filepath.Join(root, name)) != nil {
		os.Exit(13)
	}
}
