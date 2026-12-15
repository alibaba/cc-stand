package openclaw

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/agent/acpsession"
	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
)

func TestInitializeRetryDoesNotRepeatGatewayPreparation(t *testing.T) {
	a, record := fakeAgent(t)
	path := filepath.Join(t.TempDir(), "faults.json")
	data, err := json.Marshal(map[string][]acptest.Fault{"initialize": {{Code: -32603, Bare: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	a.env = append(a.env, "ACP_TEST_FAULTS_FILE="+path)
	s, err := a.StartSession(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, ok := s.(agentruntime.SessionProgressSender); !ok {
		t.Fatal("provider does not expose shared startup progress")
	}
	if err := s.Send("synthetic", nil, nil); err != nil {
		t.Fatal(err)
	}
	acptest.Turn(t, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, request := range acptest.Read(t, record) {
		counts[request.Method]++
	}
	if counts["initialize"] != 2 || counts["gateway/sessions.create"] != 1 || counts["gateway/system-presence"] != 1 || counts["session/new"] != 1 || counts["session/prompt"] != 1 {
		t.Fatalf("requests=%v", counts)
	}
}

func TestOpenClawConfigAndListContract(t *testing.T) {
	root := t.TempDir()
	bin := acptest.Binary(t, root, "openclaw")
	t.Setenv("HOME", root)
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, binOpt := range []string{"", "~/openclaw"} {
		a, err := New(map[string]any{"openclaw_bin": binOpt, "env": map[string]any{"ACP_TEST_ENV": "configured"}, "mode": "auto"})
		if err != nil {
			t.Fatal(err)
		}
		agent := a.(*Agent)
		if agent.GetWorkDir() != "." || agent.GetMode() != "yolo" {
			t.Fatal("configuration defaults changed")
		}
		agent.SetModel("provider/next")
		agent.SetMode("default")
		if agent.GetModel() != "provider/next" || agent.GetMode() != "default" || len(agent.PermissionModes()) != 2 {
			t.Fatal("runtime configuration not applied")
		}
	}
	for _, opts := range []map[string]any{{"openclaw_bin": filepath.Join(root, "missing")}, {"openclaw_bin": bin, "env": map[string]any{"INVALID": 123}}} {
		if _, err := New(opts); err == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
	a, record := fakeAgent(t)
	a.agentID = "synthetic-agent"
	s, err := a.StartSession(t.Context(), agentruntime.ContinueSession)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	rows, err := a.ListSessions(t.Context())
	if err != nil || len(rows) != 1 || !strings.HasPrefix(rows[0].ID, "agent:main:") || !rows[0].Resumable {
		t.Fatalf("listing = %#v, %v", rows, err)
	}
	for _, m := range acptest.Read(t, record) {
		if m.Method == "gateway/sessions.create" && m.Params["agentId"] != "synthetic-agent" {
			t.Fatal("agent identity lost")
		}
	}
	a.SetSessionEnv([]string{"ACP_TEST_CLI_VERSION=2026.9.1"})
	if _, err := a.ListSessions(t.Context()); err == nil {
		t.Fatal("old CLI passed discovery gate")
	}
}

func TestOpenClawCanonicalizesNewDirectoryUnderSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires symlink privileges")
	}
	a, record := fakeAgent(t)
	root := t.TempDir()
	real := filepath.Join(root, "real")
	link := filepath.Join(root, "link")
	if err := os.Mkdir(real, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	a.SetWorkDir(filepath.Join(link, "new-child"))
	s, err := a.StartSession(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	want, err := acpsession.CanonicalWorkDir(filepath.Join(real, "new-child"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range acptest.Read(t, record) {
		if m.Method == "gateway/sessions.create" && m.Params["cwd"] != want {
			t.Fatalf("noncanonical cwd: %#v", m.Params)
		}
	}
}

func TestGatewayDirectoryValidation(t *testing.T) {
	root, err := acpsession.CanonicalWorkDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := (gatewaySession{Workspace: root}).checkCWD(root); err != nil {
		t.Fatal(err)
	}
	for _, row := range []gatewaySession{{}, {CWD: filepath.Dir(root)}} {
		if err := row.checkCWD(root); err == nil {
			t.Fatal("unverified cwd accepted")
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	deleted := t.TempDir()
	t.Chdir(deleted)
	if err := os.Remove(deleted); err != nil {
		t.Fatal(err)
	}
	// Some kernels retain the deleted cwd's name; only assert resolution failure
	// when the host actually reports it (Linux CI exercises this branch).
	if _, err := os.Getwd(); err == nil {
		return
	}
	if err := (gatewaySession{CWD: "relative"}).checkCWD(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cwd failure lost cause: %v", err)
	}
}

func TestGatewayCommandErrorsDoNotExposeOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process fixtures")
	}
	root := t.TempDir()
	bin := filepath.Join(root, "gateway-failure")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho synthetic-private-token >&2\nexit 7\n"), 0700); err != nil {
		t.Fatal(err)
	}
	g := gateway{bin: bin}
	if _, err := g.command(t.Context(), "--version"); err == nil || strings.Contains(err.Error(), "synthetic-private") {
		t.Fatalf("CLI error = %v", err)
	}
	if err := g.checkVersion(t.Context()); err == nil {
		t.Fatal("failed version command accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := g.command(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
	var response any
	if err := g.call(t.Context(), "sessions.list", map[string]any{}, &response); err == nil || !strings.Contains(err.Error(), "sessions.list") {
		t.Fatalf("RPC context missing: %v", err)
	}
	g.bin = "/bin/echo"
	if err := g.call(t.Context(), "sessions.list", map[string]any{}, &response); err == nil || !strings.Contains(err.Error(), "JSON") {
		t.Fatalf("invalid JSON = %v", err)
	}
	if err := g.call(t.Context(), "sessions.list", make(chan int), &response); err == nil {
		t.Fatal("unsupported params accepted")
	}
}

func TestOpenClawRejectsUnpreparedGatewaySession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command fixture")
	}
	for _, scenario := range []string{"not ok", "empty key", "already running", "missing cwd"} {
		t.Run(scenario, func(t *testing.T) {
			a, _ := fakeAgent(t)
			root := t.TempDir()
			marker := filepath.Join(root, "acp-started")
			script := `#!/bin/sh
case "$1" in
 --version) printf '2026.9.2\n' ;;
 gateway)
  case "$3" in
   system-presence) printf '[{"mode":"gateway","reason":"self","version":"2026.9.2"}]\n' ;;
   sessions.create) printf '%s\n' "$ACP_TEST_REPLY" ;;
   *) exit 4 ;;
  esac ;;
 *) touch "$ACP_TEST_MARKER"; exit 5 ;;
esac
`
			bin := filepath.Join(root, "openclaw")
			if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			cwd, err := acpsession.CanonicalWorkDir(a.workDir)
			if err != nil {
				t.Fatal(err)
			}
			reply := map[string]any{"ok": true, "key": "synthetic", "entry": map[string]any{"spawnedCwd": cwd}}
			switch scenario {
			case "not ok":
				reply["ok"] = false
			case "empty key":
				reply["key"] = ""
			case "already running":
				reply["runStarted"] = true
			case "missing cwd":
				reply["entry"] = map[string]any{}
			}
			data, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			a.bin = bin
			a.SetSessionEnv([]string{"ACP_TEST_REPLY=" + string(data), "ACP_TEST_MARKER=" + marker})
			if s, err := a.StartSession(t.Context(), ""); err == nil {
				s.Close()
				t.Fatal("unprepared Gateway session accepted")
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("invalid preparation started ACP")
			}
		})
	}
}
