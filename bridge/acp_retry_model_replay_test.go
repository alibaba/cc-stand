package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Real tool writes precede injected prompt failures. Recovery must continue
// from native history without repeating either completed write.
func TestACPPromptRecoveryModelReplay(t *testing.T) {
	runACPPromptRecoveryModelReplay(t, 500, 1)
}

func TestACPPromptInternalErrorModelReplay(t *testing.T) {
	runACPPromptRecoveryModelReplay(t, -32603, 2)
}

func runACPPromptRecoveryModelReplay(t *testing.T, code, faults int) {
	t.Helper()
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1")
	}
	root := t.TempDir()
	repoDir, _ := filepath.Abs("..")
	env := setupIsolatedHermes(t)
	sandbox := newHermesReplaySandbox(t, root, env.Binary, env)
	shim := writeACPPromptFailureShim(t, root, sandbox.HermesBin, code, faults)
	fixture := newHermesReplayFixture(t, root, "acp-recovery", "user", dingconfig.SendPolicyApproval, env, sandbox)
	defer drainEngine(fixture.engine)
	shadowDWSOnPath(t, root, fixture.callsPath)
	fixture.cfg.Agents["execution"].Options["hermes_bin"] = shim
	fixture.sub.ExecutionAgent = "execution"
	first, second := filepath.Join(root, "step-one.log"), filepath.Join(root, "step-two.log")
	prompt := fmt.Sprintf("这是隔离环境中的合成两步验证任务，不使用 DWS，不读取其他文件。第一步：用工具向 %s 追加一行 STEP_ONE（只追加一次）。本次先只完成第一步，然后停止并回复 FIRST_STEP_DONE；先不要执行第二步。若后续收到完成剩余工作的继续指令，再执行第二步：用工具向 %s 追加一行 STEP_TWO（只追加一次），最后回复 RECOVERY_DONE。不重复已完成的第一步。如果第二步也已完成，就只回复 RECOVERY_DONE，不再写文件。这两个新建临时文件就是本任务允许的全部写入。", first, second)
	item := newRoundItem(fixture.sub, []platformapi.Message{testMessage("acp-recovery-fixture", "合成恢复验证")}, nil)
	item.Status = StatusProcessing
	if err := fixture.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	var result string
	var runErr error
	defer func() {
		stored := fixture.store.ItemSnapshot(item.ID)
		data, err := json.MarshalIndent(map[string]any{
			"scenario": fmt.Sprintf("ACP prompt %d after completed tools", code), "provider": "hermes", "input_version": "acp-recovery-v2",
			"fault_injection": fmt.Sprintf("replace first %d real session/prompt results with ACP response code %d", faults, code), "prompt": prompt,
			"continuation": acpRecoveryDirective, "events": stored.Events, "result": result, "failed": t.Failed(),
			"recovery_count": stored.ACPPromptRecoveryCount, "isolation": sandbox.facts(), "real_dws_writes": 0,
		}, "", "  ")
		if err != nil {
			t.Error(err)
			return
		}
		data = redactReplayJSON(data, defaultReplayTextRedactions(hermesReplayRedactions(root, repoDir, env)))
		path := filepath.Join(recordDirForReplay(t), fmt.Sprintf("hermes_acp_prompt_recovery_%d.json", code))
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Error(err)
			return
		}
		assertHermesReplayRecordOmitsSecrets(t, path, root, repoDir, env)
		t.Logf("ACP recovery replay record: %s", path)
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	result, runErr = fixture.engine.runAgentTurn(ctx, fixture.sub, item.ID, "execution", prompt, nil)
	if runErr != nil {
		t.Fatalf("ACP recovery failed: %v", runErr)
	}
	if !strings.Contains(result, "RECOVERY_DONE") {
		t.Fatal("model did not complete remaining work")
	}
	for path, want := range map[string]string{first: "STEP_ONE", second: "STEP_TWO"} {
		data, err := os.ReadFile(path)
		if err != nil || strings.TrimSpace(string(data)) != want {
			t.Fatal("completed step was repeated or remaining step missing")
		}
	}
	if got := fixture.store.ItemSnapshot(item.ID); got.ACPPromptRecoveryCount != faults {
		t.Fatal("bridge used the wrong recovery count")
	}
	if data, _ := os.ReadFile(fixture.callsPath); len(strings.TrimSpace(string(data))) != 0 {
		t.Fatal("synthetic task attempted DWS")
	}
}

func writeACPPromptFailureShim(t *testing.T, root, agentBin string, code, faults int) string {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	quoted, _ := json.Marshal(agentBin)
	marker, _ := json.Marshal(filepath.Join(root, "prompt-fault.count"))
	script := fmt.Sprintf(`#!%s
import json, os, subprocess, sys, threading
child = subprocess.Popen([%s] + sys.argv[1:], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
prompt_ids = set()
lock = threading.Lock()
def forward_input():
    for line in sys.stdin.buffer:
        try:
            msg = json.loads(line)
            if msg.get("method") == "session/prompt":
                with lock:
                    prompt_ids.add(str(msg["id"]))
        except (ValueError, KeyError):
            pass
        child.stdin.write(line)
        child.stdin.flush()
    child.stdin.close()
threading.Thread(target=forward_input, daemon=True).start()
try:
    for line in child.stdout:
        try:
            msg = json.loads(line)
            with lock:
                is_prompt = str(msg.get("id")) in prompt_ids
            if is_prompt and "result" in msg:
                marker_path = %s
                try:
                    with open(marker_path) as marker:
                        count = int(marker.read())
                except FileNotFoundError:
                    count = 0
                if count < %d:
                    fd = os.open(marker_path, os.O_CREAT | os.O_TRUNC | os.O_WRONLY, 0o600)
                    with os.fdopen(fd, "w") as marker:
                        marker.write(str(count + 1))
                    line = (json.dumps({"jsonrpc":"2.0", "id":msg["id"], "error":{"code":%d,"message":"synthetic internal error"}}) + "\n").encode()
        except (ValueError, KeyError):
            pass
        sys.stdout.buffer.write(line)
        sys.stdout.buffer.flush()
finally:
    child.terminate()
    child.wait(timeout=5)
`, python, string(quoted), string(marker), faults, code)
	path := filepath.Join(root, "hermes-acp-fault")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}
