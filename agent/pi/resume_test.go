//go:build unix

package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestResumeReplacesLauncherWithVerifiedNativeSession(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(work)
	if err != nil {
		t.Fatal(err)
	}
	sessionRoot := filepath.Join(root, "private sessions")
	partition := partitionFor(sessionRoot, canonical)
	if err := os.MkdirAll(partition, 0o700); err != nil {
		t.Fatal(err)
	}
	const sessionID = "11111111-1111-4111-8111-111111111111"
	transcript := filepath.Join(partition, sessionID+".jsonl")
	header, _ := json.Marshal(map[string]any{"type": "session", "id": sessionID, "cwd": canonical})
	if err := os.WriteFile(transcript, append(header, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	nativeBin := filepath.Join(root, "original pi")
	script := "#!/bin/sh\n" +
		"if [ \"${1-}\" = \"--version\" ]; then printf '1.5.0-cc-stand.1\\n'; exit 0; fi\n" +
		"{\n" +
		"printf '%s\\n' \"$$\"\n" +
		"/bin/pwd -P\n" +
		"for arg do printf '%s\\n' \"$arg\"; done\n" +
		"} > \"$CC_STAND_PI_RESUME_RECORD\"\n" +
		"cat\n"
	if err := os.WriteFile(nativeBin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(root, "resume.jsonl")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPiResumeLauncherHelper$")
	cmd.Env = append(os.Environ(),
		"CC_STAND_PI_RESUME_HELPER=1",
		"CC_STAND_PI_RESUME_WORK="+work,
		"CC_STAND_PI_RESUME_ROOT="+sessionRoot,
		"CC_STAND_PI_RESUME_BIN="+nativeBin,
		"CC_STAND_PI_RESUME_SESSION="+sessionID,
		"CC_STAND_PI_RESUME_RECORD="+record,
	)
	cmd.Stdin = strings.NewReader("synthetic manual terminal input")
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("native resume failed: %v", err)
	}
	if string(output) != "synthetic manual terminal input" {
		t.Fatalf("terminal stdin/stdout was not preserved: %q", output)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 2 {
		t.Fatalf("resume record = %q", data)
	}
	pid, err := strconv.Atoi(lines[0])
	if err != nil || pid != cmd.Process.Pid {
		t.Fatalf("native PID = %q, launcher PID = %d", lines[0], cmd.Process.Pid)
	}
	if lines[1] != canonical {
		t.Fatalf("native cwd = %q, want %q", lines[1], canonical)
	}
	wantArgs := []string{
		"--session-dir", partition,
		"--session", transcript,
		"--model", "direct-glm/glm-5.3-flash",
		"--thinking", "low",
	}
	if got := lines[2:]; fmt.Sprint(got) != fmt.Sprint(wantArgs) {
		t.Fatalf("native args = %v, want %v", got, wantArgs)
	}
}

func TestDefaultCLIIsResolvedForTerminalExec(t *testing.T) {
	root := t.TempDir()
	cli := filepath.Join(root, "pi")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	raw, err := New(map[string]any{"work_dir": root, "session_root": filepath.Join(root, "sessions")})
	if err != nil {
		t.Fatal(err)
	}
	if got := raw.(*Agent).snapshot().command; got != cli {
		t.Fatalf("default CLI command = %q, want resolved path %q", got, cli)
	}
}

func TestResumeRejectsMissingTranscriptBeforeLaunch(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	err := Resume(context.Background(), map[string]any{
		"work_dir": work, "session_root": filepath.Join(root, "sessions"), "cli_path": os.Args[0],
	}, "22222222-2222-4222-8222-222222222222")
	if err == nil || !strings.Contains(err.Error(), "transcript") {
		t.Fatalf("missing transcript error = %v", err)
	}
}

func TestPiResumeLauncherHelper(t *testing.T) {
	if os.Getenv("CC_STAND_PI_RESUME_HELPER") != "1" {
		return
	}
	err := Resume(context.Background(), map[string]any{
		"work_dir":     os.Getenv("CC_STAND_PI_RESUME_WORK"),
		"session_root": os.Getenv("CC_STAND_PI_RESUME_ROOT"),
		"cli_path":     os.Getenv("CC_STAND_PI_RESUME_BIN"),
		"model":        "direct-glm/glm-5.3-flash",
		"thinking":     "low",
	}, os.Getenv("CC_STAND_PI_RESUME_SESSION"))
	if err != nil {
		t.Fatal(err)
	}
}
