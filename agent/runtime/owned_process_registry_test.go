//go:build darwin || linux

package agentruntime

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestOwnedRecordAtomicPublication(t *testing.T) {
	dir := t.TempDir()
	record := ownedProcessRecord{1, 123, "birth", 456, "owner-birth", "/synthetic/provider"}
	path := filepath.Join(dir, "123.json")
	for _, identity := range []string{"first", "replacement"} {
		record.Identity = identity
		if err := writeOwnedProcessRecord(dir, record); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var got ownedProcessRecord
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, record) {
			t.Fatalf("record = %+v, want %+v", got, record)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("record permissions = %v", info.Mode())
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Fatalf("temporary files leaked: %v", entries)
		}
	}
	if err := writeOwnedProcessRecord(filepath.Join(dir, "missing"), record); err == nil {
		t.Fatal("missing directory accepted")
	}
	// A conflicting directory prevents atomic publication. Preserve it, including
	// its contents, while removing the failed publication's private temp file.
	blocked := filepath.Join(dir, "789.json")
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(blocked, "sentinel")
	if err := os.WriteFile(sentinel, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	record.PID = 789
	if err := writeOwnedProcessRecord(dir, record); err == nil {
		t.Fatal("conflicting directory accepted")
	}
	raw, err := os.ReadFile(sentinel)
	if err != nil || string(raw) != "keep" {
		t.Fatal("publication damaged existing destination")
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".starting-") {
			t.Fatal("failed publication leaked temp file")
		}
	}
}

func TestOwnedStartRejectsUnsafeSetup(t *testing.T) {
	for _, mode := range []string{"extra-fd", "directory-file", "directory-symlink", "bad-cwd", "missing-provider"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "registry")
			marker := filepath.Join(root, "provider-started")
			cmd := exec.Command("/bin/sh", "-c", `printf started > "$1"`, "sh", marker)
			cmd.Env = append(os.Environ(), OwnedProcessRegistryEnv+"="+dir)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			switch mode {
			case "extra-fd":
				f, err := os.Open(os.DevNull)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				cmd.ExtraFiles = []*os.File{f}
			case "directory-file":
				if err := os.WriteFile(dir, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			case "directory-symlink":
				if err := os.Symlink(t.TempDir(), dir); err != nil {
					t.Fatal(err)
				}
			case "bad-cwd":
				cmd.Dir = filepath.Join(root, "missing")
			case "missing-provider":
				cmd.Path = filepath.Join(root, "missing-provider")
			}
			release, err := StartOwnedCommand(cmd)
			if err == nil {
				if cmd.Process != nil {
					_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
					_ = cmd.Wait()
				}
				if release != nil {
					release()
				}
				t.Fatal("unsafe setup accepted")
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("provider ran despite startup failure")
			}
			if cmd.Process != nil && !processExitedForTest(cmd.Process.Pid) {
				t.Fatal("failed guardian left alive")
			}
		})
	}
}

func TestOwnedRegistryDefaultsAndFailures(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(OwnedProcessRegistryEnv, dir)
	got, err := ownedRegistryDir(nil)
	if err != nil || got != dir {
		t.Fatalf("inherited registry = %q, %v", got, err)
	}
	if err := ReapOwnedProcesses(""); err != nil {
		t.Fatal(err)
	}
	if err := ReapOwnedProcesses(filepath.Join(dir, "absent")); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ReapOwnedProcesses(file); err == nil {
		t.Fatal("non-directory registry accepted")
	}
	if runtime.GOOS == "linux" {
		t.Setenv(OwnedProcessRegistryEnv, "")
		t.Setenv("HOME", "")
		t.Setenv("XDG_CACHE_HOME", "")
		if _, err := ownedRegistryDir(nil); err == nil {
			t.Fatal("missing cache root accepted")
		}
		if err := ReapOwnedProcesses(""); err == nil {
			t.Fatal("reaper ignored missing cache root")
		}
		if _, err := StartOwnedCommand(exec.Command("/bin/true")); err == nil {
			t.Fatal("started without registry root")
		}
	}
}

func TestOwnedReleaseTerminatesProvider(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command("/bin/sleep", "60")
	cmd.Env = append(os.Environ(), OwnedProcessRegistryEnv+"="+dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	release, err := StartOwnedCommand(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }()
	recordPath := filepath.Join(dir, strconv.Itoa(cmd.Process.Pid)+".json")
	if _, err := os.Stat(recordPath); err != nil {
		t.Fatal("provider started without durable ownership record")
	}
	// Closing the owner's lease must end the guardian even while its provider is busy.
	release()
	release()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("lease release did not stop guardian")
	}
	if err := ReapOwnedProcesses(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(recordPath); !os.IsNotExist(err) {
		t.Fatal("dead guardian record not removed")
	}
}
