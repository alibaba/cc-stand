//go:build darwin || linux

package acpsession

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
)

func TestGuardianRegistryFailurePreservesDirectSessionContract(t *testing.T) {
	cfg, record := testConfig(t)
	blocked := filepath.Join(t.TempDir(), "registry")
	if err := os.WriteFile(blocked, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Env = agentruntime.MergeEnv(cfg.Env, []string{agentruntime.OwnedProcessRegistryEnv + "=" + blocked, "ACP_TEST_ENV=synthetic-fallback"})
	s, err := NewSession(t.Context(), cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var progress []agentruntime.SessionStartupProgress
	if err := s.SendWithProgress(t.Context(), "synthetic task", nil, nil, func(p agentruntime.SessionStartupProgress) { progress = append(progress, p) }); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, s)
	if last := events[len(events)-1]; last.Type != agentruntime.EventResult || last.Content != "answer:synthetic task" {
		t.Fatalf("events=%+v", events)
	}
	if len(progress) != 1 || progress[0].Phase != "process_fallback" || progress[0].Attempt != 2 {
		t.Fatalf("progress=%+v", progress)
	}
	counts := startupRequestCounts(t, record)
	for _, method := range []string{"launch", "initialize", "session/new", "session/prompt"} {
		if counts[method] != 1 {
			t.Fatalf("requests=%v", counts)
		}
	}
	for _, m := range acptest.Read(t, record) {
		if m.Method == "launch" {
			var args []string
			for _, arg := range m.Params["args"].([]any) {
				args = append(args, arg.(string))
			}
			if m.Params["cwd"] != s.cfg.WorkDir || m.Params["testEnv"] != "synthetic-fallback" || !slices.Equal(args, append([]string{cfg.Command}, cfg.Args(cfg.WorkDir, "")...)) {
				t.Fatalf("direct launch changed contract: %+v", m.Params)
			}
		}
		if m.Method == "session/new" && m.Params["cwd"] != s.cfg.WorkDir {
			t.Fatalf("session cwd=%v", m.Params["cwd"])
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(blocked)
	if err != nil || string(data) != "preserve" {
		t.Fatal("fallback modified the unavailable registry")
	}
}

// A synthetic ACP provider leaves a real tool running in its process group.
func TestDirectACPToolHelper(t *testing.T) {
	marker := os.Getenv("CC_STAND_ACP_TOOL_MARKER")
	if marker == "" {
		return
	}
	child := exec.Command("sleep", "60")
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	if err := child.Start(); err != nil {
		os.Exit(2)
	}
	if err := os.WriteFile(marker, []byte(strconv.Itoa(child.Process.Pid)), 0600); err != nil {
		os.Exit(3)
	}
	acptest.Run()
}

func TestDirectACPReapsToolProcessGroup(t *testing.T) {
	for _, how := range []string{"close", "parent-cancel", "leader-exit"} {
		t.Run(how, func(t *testing.T) {
			cfg, _ := testConfig(t)
			marker := filepath.Join(t.TempDir(), "tool.pid")
			blocked := filepath.Join(t.TempDir(), "registry")
			if err := os.WriteFile(blocked, nil, 0600); err != nil {
				t.Fatal(err)
			}
			cfg.Args = func(_, _ string) []string {
				return []string{"-test.run=^TestDirectACPToolHelper$", "--", acptest.Marker}
			}
			cfg.Env = agentruntime.MergeEnv(cfg.Env, []string{agentruntime.OwnedProcessRegistryEnv + "=" + blocked, "CC_STAND_ACP_TOOL_MARKER=" + marker})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s, err := NewSession(ctx, cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.Send("synthetic task", nil, nil); err != nil {
				t.Fatal(err)
			}
			acptest.Turn(t, s)
			data, err := os.ReadFile(marker)
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(string(data))
			if err != nil {
				t.Fatal(err)
			}
			defer syscall.Kill(pid, syscall.SIGKILL)
			switch how {
			case "close":
				if err := s.Close(); err != nil {
					t.Fatalf("close: %v (leader=%d state=%v tool=%d alive=%v)", err, s.process.cmd.Process.Pid, s.process.cmd.ProcessState, pid, syscall.Kill(pid, 0))
				}
			case "parent-cancel":
				cancel()
			case "leader-exit":
				if err := s.Send("DISCONNECT", nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-s.process.done:
			case <-time.After(6 * time.Second):
				t.Fatal("direct agent was not reaped")
			}
			until := time.Now().Add(3 * time.Second)
			for !directToolExitedForTest(pid) {
				if time.Now().After(until) {
					t.Fatalf("tool %d survived direct agent %s", pid, how)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

func directToolExitedForTest(pid int) bool {
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	if runtime.GOOS != "linux" {
		return false
	}
	// A container's PID 1 can retain an exited orphan as a zombie.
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

func TestGuardianFallbackRebuildsPipesAfterFailedGuardianWasReaped(t *testing.T) {
	cfg, record := testConfig(t)
	cfg.Env = agentruntime.MergeEnv(cfg.Env, []string{agentruntime.OwnedProcessRegistryEnv + "=" + t.TempDir()})
	var guardian *exec.Cmd
	policy := startPolicy{
		initializeTimeout: 3 * time.Second,
		startOwned: func(ctx context.Context, cmd *exec.Cmd) (func(), error) {
			guardian = cmd
			// Let a real guardian reject its setup and close its inherited pipes.
			// The direct attempt must rebuild Setpgid and all descriptors.
			cmd.SysProcAttr = nil
			return agentruntime.StartOwnedCommandContext(ctx, cmd)
		},
	}
	p, err := startProcessWithPolicy(t.Context(), cfg, newClient(t.Context(), cfg.WorkDir, "default", cfg.Env, nil), policy)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if guardian == nil || guardian.ProcessState == nil || guardian.Process == nil || !errors.Is(syscall.Kill(guardian.Process.Pid, 0), syscall.ESRCH) {
		t.Fatal("failed guardian was not reaped before fallback")
	}
	if guardian == p.cmd || p.cmd.SysProcAttr == nil || !p.cmd.SysProcAttr.Setpgid {
		t.Fatal("direct attempt reused the failed command")
	}
	if counts := startupRequestCounts(t, record); counts["launch"] != 1 || counts["initialize"] != 1 {
		t.Fatalf("requests=%v", counts)
	}
}
