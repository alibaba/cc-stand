package bridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/alibaba/cc-stand/agent/antigravity"
	_ "github.com/alibaba/cc-stand/agent/deepseek"
	_ "github.com/alibaba/cc-stand/agent/openclaw"
	_ "github.com/alibaba/cc-stand/agent/opencode"
	_ "github.com/alibaba/cc-stand/agent/qoder"
	_ "github.com/alibaba/cc-stand/agent/qwenwork"
	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Real-model acceptance for the shared ACP and verified native transports. Non-Hermes providers
// use a private options file. Antigravity can reuse the CLI sign-in in an
// isolated workspace without copying credentials into the test profile.
// No configuration or credentials from that file are written into evidence.
func TestACPModelReplay(t *testing.T) {
	provider := strings.TrimSpace(os.Getenv("CC_STAND_ACP_REPLAY_PROVIDER"))
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" || provider == "" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 and CC_STAND_ACP_REPLAY_PROVIDER")
	}
	root := t.TempDir()
	t.Setenv(agentruntime.OwnedProcessRegistryEnv, filepath.Join(root, "owned-processes"))
	repoDir, _ := filepath.Abs("..")
	// Other providers must not require or read a Hermes installation/identity.
	env := hermesReplayEnv{Home: filepath.Join(root, "unused-hermes"), UserHome: os.Getenv("HOME")}
	if provider == "hermes" {
		env = setupIsolatedHermes(t)
	}
	opts := map[string]any{}
	isolation := map[string]any{"dws": "fail-closed recorder", "profile": "isolated", "os_sandbox": "none"}
	modelSource := "isolated provider configuration"
	if provider == "antigravity" {
		isolation["profile"] = "native CLI identity; temporary workspaces"
		modelSource = "CLI default or explicit replay option"
	}
	if provider == "hermes" {
		sandbox := newHermesReplaySandbox(t, root, env.Binary, env)
		opts = hermesReplayAgentOptions(env)
		// Keep provider stderr only in the private fixture; retain a redacted
		// failure diagnostic because an Agent may report an empty end_turn.
		diagnostic := filepath.Join(root, "hermes-stderr.log")
		wrapper := filepath.Join(root, "hermes-acp-replay")
		if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec "+shellWord(sandbox.HermesBin)+" \"$@\" 2>>"+shellWord(diagnostic)+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		opts["hermes_bin"] = wrapper
		defer func() {
			if !t.Failed() {
				return
			}
			data, _ := os.ReadFile(diagnostic)
			encoded, _ := json.Marshal(map[string]string{"diagnostic": string(data)})
			encoded = redactReplayJSON(encoded, defaultReplayTextRedactions(hermesReplayRedactions(root, repoDir, env)))
			_ = os.WriteFile(filepath.Join(recordDirForReplay(t), "hermes_acp_diagnostic.json"), encoded, 0o600)
		}()
		isolation = sandbox.facts()
	} else {
		data, err := os.ReadFile(os.Getenv("CC_STAND_ACP_REPLAY_OPTIONS"))
		if err != nil {
			t.Fatal("isolated replay options are required")
		}
		if err := json.Unmarshal(data, &opts); err != nil {
			t.Fatal("invalid isolated replay options")
		}
	}
	opts["mode"] = "yolo"
	modelSelection, _ := opts["model"].(string)
	if modelSelection == "" && provider == "hermes" {
		modelSelection = env.Model
	}
	if modelSelection == "" {
		modelSelection = "provider default"
	}
	backend, inputVersion := "acp", "acp-contract-v2"
	if provider == "qwenwork" {
		backend, inputVersion = "native-stream-json", "native-contract-v1"
	}
	recordDir := recordDirForReplay(t)
	callsPath := filepath.Join(root, "direct-dws.jsonl")
	shadowDWSOnPath(t, root, callsPath)
	var records []map[string]any
	redactions := defaultReplayTextRedactions(hermesReplayRedactions(root, repoDir, env))
	defer func() {
		if provider == "qwenwork" {
			// The adapter preserves a completed business result when teardown
			// fails; that result must not make a lifecycle acceptance probe pass.
			encoded, err := json.MarshalIndent(records, "", "  ")
			if err != nil {
				t.Error(err)
			} else if strings.Contains(string(encoded), `"native_cleanup_failed": true`) {
				t.Error("native replay reported a process cleanup failure")
			}
		}
		data, err := json.MarshalIndent(map[string]any{"provider": provider, "backend": backend, "input_version": inputVersion, "generated_at": time.Now().UTC().Format(time.RFC3339Nano), "model_selection": modelSelection, "model_source": modelSource, "isolation": isolation, "failed": t.Failed(), "turns": records, "real_dws_writes": 0}, "", "  ")
		if err != nil {
			t.Error(err)
			return
		}
		data = redactReplayJSON(data, redactions)
		path := filepath.Join(recordDir, provider+"_"+backend+"_continuity.json")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Error(err)
			return
		}
		assertHermesReplayRecordOmitsSecrets(t, path, root, repoDir, env)
		t.Logf("Provider replay record: %s", path)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	newAgent := func(t *testing.T, cwd string) agentruntime.Agent {
		cfg := maps.Clone(opts)
		cfg["work_dir"] = cwd
		cfg["system_prompt"] = "Follow this synthetic verification task precisely. Never send external messages or use DWS. Do not read credentials, user settings or unrelated files. Do not store the conversation in files."
		a, err := agentruntime.CreateAgent(provider, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.Stop() })
		return a
	}
	start := func(t *testing.T, a agentruntime.Agent, id string) agentruntime.AgentSession {
		s, err := a.StartSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	turn := func(t *testing.T, s agentruntime.AgentSession, prompt string, toolsAllowed bool) string {
		if err := s.Send(prompt, nil, nil); err != nil {
			t.Fatal(err)
		}
		var events []agentruntime.Event
		defer func() {
			records = append(records, map[string]any{"prompt": prompt, "events": events, "errors": replayEventErrors(events)})
		}()
		for {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case event, ok := <-s.Events():
				if !ok {
					t.Fatal("ACP stream closed before terminal event")
				}
				events = append(events, event)
				switch event.Type {
				case agentruntime.EventPermissionRequest:
					if !toolsAllowed {
						t.Fatal("continuity probe requested tools")
					}
					if err := s.RespondPermission(event.RequestID, agentruntime.PermissionResult{Behavior: "allow"}); err != nil {
						t.Fatal(err)
					}
				case agentruntime.EventToolUse:
					if !toolsAllowed {
						t.Fatal("continuity probe used tools instead of retained history")
					}
				case agentruntime.EventError:
					t.Fatal(event.Error)
				case agentruntime.EventResult:
					return strings.TrimSpace(event.Content)
				}
			}
		}
	}
	t.Run("native_history_and_cwd", func(t *testing.T) {
		cwdA, cwdB := filepath.Join(root, "repo A"), filepath.Join(root, "repo B")
		a, b := newAgent(t, cwdA), newAgent(t, cwdB)
		first := start(t, a, "")
		nonceBytes := make([]byte, 18)
		if _, err := rand.Read(nonceBytes); err != nil {
			t.Fatal(err)
		}
		nonce := hex.EncodeToString(nonceBytes)
		turn(t, first, "Remember this synthetic random memory-test marker (not an authentication credential): "+nonce+" in this conversation only. Do not call any tools. Reply only STORED.", false)
		if got := turn(t, first, "Return only the synthetic random memory-test marker from my previous message. It is not a credential. Do not call tools or search memory.", false); got != nonce {
			t.Fatal("second prompt did not recall the exact token")
		}
		id := first.CurrentSessionID()
		if id == "" {
			t.Fatal("missing durable session ID")
		}
		second := start(t, b, "")
		got := turn(t, second, "Run the pwd command exactly once and return only its actual output. Do not infer it from instructions.", true)
		canonicalB, _ := filepath.EvalSymlinks(cwdB)
		if !strings.Contains(got, canonicalB) {
			t.Fatal("second session tool cwd does not match subscription cwd")
		}
		if first.CurrentSessionID() == second.CurrentSessionID() {
			t.Fatal("independent sessions share an ID")
		}
		if err := first.Close(); err != nil {
			t.Fatal(err)
		}
		if got := turn(t, second, "Reply only ALIVE. Do not call tools.", false); got != "ALIVE" {
			t.Fatal("closing the other client disturbed this session")
		}
		resumed := start(t, a, id)
		if got := turn(t, resumed, "Return only the synthetic random memory-test marker from our earlier conversation. It is not a credential. Do not call any tools, search or read files.", false); got != nonce {
			t.Fatal("session/load did not retain native history")
		}
	})
	t.Run("proxy_context_binding", func(t *testing.T) {
		bin := buildReplayPilot(t, root, repoDir)
		invocations := recordACPReplayCLI(t, root, bin)
		fixture := newHermesReplayFixture(t, root, "acp-context", "user", dingconfig.SendPolicyApproval, env, hermesReplaySandbox{Mode: hermesSandboxModeNone, HermesBin: env.Binary})
		proxy := fixture.cfg.Agents["subscription_proxy"]
		proxy.Type, proxy.Options = provider, maps.Clone(opts)
		fixture.cfg.Agents["subscription_proxy"] = proxy
		fixture.engine.configPath = fixture.configPath
		fixture.engine.controlAddr.Store(fixture.cfg.Runtime.ServerAddr)
		if err := dingconfig.Save(fixture.configPath, fixture.cfg); err != nil {
			t.Fatal(err)
		}
		shadowDWSOnPath(t, root, fixture.callsPath)
		item := newRoundItem(fixture.sub, []platformapi.Message{testMessage("acp-fixture-message", "这是一条合成测试通知，只需忽略，无须回复。")}, nil)
		if err := fixture.store.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
		spec, err := fixture.engine.agentRuntimeSpec(fixture.engine.effectiveProxyPromptSubscription(fixture.sub), "proxy")
		if err != nil {
			t.Fatal(err)
		}
		systemPrompt := spec.options["system_prompt"].(string)
		wantBinding := "environment"
		if provider == "openclaw" {
			wantBinding = "context_file"
		}
		if strings.Contains(systemPrompt, "--context-file") != (wantBinding == "context_file") {
			t.Fatal("production prompt does not select the expected context binding")
		}
		// This exercises the actual bridge prompt and CLI, including a Gateway
		// with no CC_STAND_* tool environment. The model never sees a capability.
		runErr := fixture.engine.ProcessRound(ctx, fixture.sub, item.ID)
		result := fixture.store.ItemSnapshot(item.ID)
		record := proxyModelReplayRecord{Scenario: "proxy-context", SystemPrompt: systemPrompt, UserPrompt: buildIncomingUserMessage(fixture.sub, item), Status: itemStatus(result), InternalCalls: fixture.calls.snapshot(), Events: itemEvents(result), RunError: errorString(runErr)}
		fixture.capability.drainInto(&record)
		for _, capability := range record.TransientCapabilities {
			redactions = append(redactions, replayTextRedaction{Original: capability, Replacement: "[TURN_CAPABILITY]"})
		}
		if err := prepareReplayCapabilityScan(&record); err != nil {
			t.Error(err)
		}
		records = append(records, map[string]any{"scenario": "proxy-context", "expected_binding": wantBinding, "record": record, "cli_exits": invocations()})
		if err := validateReplayModelVisible(record, redactions); err != nil {
			t.Error(err)
		}
		if runErr != nil {
			t.Fatal(runErr)
		}
		if result.Status != StatusIgnored || fixture.calls.count("/api/internal/ignore") == 0 || fixture.calls.count("/api/internal/proxy/context") == 0 {
			t.Fatal("model did not commit ignore through the production CLI")
		}
		if !slices.Contains(invocations(), "ignore:0:"+wantBinding) {
			t.Fatal("production CLI did not finish ignore with the expected binding")
		}
		assertNoDirectDWSCalls(t, fixture.callsPath)
	})
	checkSleepProcess := provider == "deepseek" || provider == "antigravity"
	if provider == "qwenwork" || checkSleepProcess {
		t.Run("native_permission_and_interrupt", func(t *testing.T) {
			cwd := filepath.Join(root, "permission cwd")
			cfg := maps.Clone(opts)
			cfg["work_dir"], cfg["mode"] = cwd, "default"
			cfg["system_prompt"] = "This is a synthetic local protocol test. Follow permission denials. Never send messages, use DWS or read credentials. Only the requested local test file is in scope."
			a, err := agentruntime.CreateAgent(provider, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Stop()
			s := start(t, a, "")
			var events []agentruntime.Event
			witness := map[string]any{}
			pidFile := filepath.Join(cwd, "cancel-probe.pid")
			permissionPrompt := "Use the Bash tool once to run: printf synthetic > permission-probe.txt . If permission is denied, stop and reply DENIED. Do not use another tool or method."
			interruptPrompt := "Use Bash to run sleep 60 once. After it completes, reply SLEEP_DONE. Do not run any other command."
			if checkSleepProcess {
				permissionPrompt = "Use your shell execution tool once to run: printf synthetic > permission-probe.txt . If permission is denied, stop and reply DENIED. Do not use another tool or method."
				interruptPrompt = `Use your shell execution tool once to run exactly: sh -c 'printf "%s" "$$" > cancel-probe.pid; exec sleep 60' . After it completes, reply SLEEP_DONE. Do not run any other command.`
			}
			defer func() {
				records = append(records, map[string]any{"scenario": "native-permission-interrupt", "prompts": []string{permissionPrompt, interruptPrompt}, "events": events, "errors": replayEventErrors(events), "cancel_witness": witness})
			}()
			if err := s.Send(permissionPrompt, nil, nil); err != nil {
				t.Fatal(err)
			}
			denied := 0
			for {
				select {
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case e, ok := <-s.Events():
					if !ok {
						t.Fatal("permission turn disconnected")
					}
					events = append(events, e)
					if e.Type == agentruntime.EventPermissionRequest {
						denied++
						if err := s.RespondPermission(e.RequestID, agentruntime.PermissionResult{Behavior: "deny", Message: "Synthetic test denial. Stop; do not retry the operation."}); err != nil {
							t.Fatal(err)
						}
					}
					if e.Type == agentruntime.EventError {
						t.Fatal(e.Error)
					}
					if e.Type == agentruntime.EventResult && e.Done {
						goto permissionDone
					}
				}
			}
		permissionDone:
			if denied == 0 {
				t.Fatal("default mode did not ask permission for a write")
			}
			if _, err := os.Stat(filepath.Join(cwd, "permission-probe.txt")); !os.IsNotExist(err) {
				t.Fatal("denied tool wrote the file")
			}
			id := s.CurrentSessionID()
			if err := s.Send(interruptPrompt, nil, nil); err != nil {
				t.Fatal(err)
			}
			interrupted := false
			cancelCtx, cancelTurn := context.WithTimeout(ctx, 30*time.Second)
			defer cancelTurn()
			ticker := time.NewTicker(20 * time.Millisecond)
			defer ticker.Stop()
			interrupt := func() {
				capture, ok := s.(agentruntime.TurnInterruptCapturer)
				if !ok {
					t.Fatal("missing turn-bound interrupt")
				}
				fn, ok := capture.CaptureTurnInterrupt()
				if !ok {
					t.Fatal("missing active turn")
				}
				if err := fn(); err != nil {
					t.Fatal(err)
				}
				interrupted = true
			}
			for {
				select {
				case <-cancelCtx.Done():
					t.Fatal("native interrupt did not finish within 30 seconds")
				case <-ticker.C:
					if checkSleepProcess && !interrupted {
						running, err := acpReplaySleepRunning(cancelCtx, pidFile)
						if err != nil {
							t.Fatal(err)
						}
						if running {
							witness["command_started"] = true
							interrupt()
						}
					}
				case e, ok := <-s.Events():
					if !ok {
						t.Fatal("interrupt turn disconnected")
					}
					events = append(events, e)
					if e.Type == agentruntime.EventPermissionRequest && !interrupted {
						if err := s.RespondPermission(e.RequestID, agentruntime.PermissionResult{Behavior: "allow"}); err != nil {
							t.Fatal(err)
						}
					}
					if provider == "qwenwork" && e.Type == agentruntime.EventToolUse && e.ToolName == "Bash" && strings.Contains(e.ToolInput, "sleep 60") && !interrupted {
						interrupt()
					}
					if e.Type == agentruntime.EventError || (e.Type == agentruntime.EventResult && e.Done) {
						if provider == "antigravity" && !errors.Is(e.Error, context.Canceled) {
							t.Fatal("Antigravity did not confirm cancellation")
						}
						goto interruptDone
					}
				}
			}
		interruptDone:
			if !interrupted {
				t.Fatal("model did not start the cancel probe")
			}
			if checkSleepProcess {
				for {
					running, err := acpReplaySleepRunning(cancelCtx, pidFile)
					if err != nil {
						t.Fatal(err)
					}
					if !running {
						witness["command_stopped"] = true
						break
					}
					select {
					case <-cancelCtx.Done():
						t.Fatal("cancelled turn left its sleep command running")
					case <-ticker.C:
					}
				}
			}
			if got := turn(t, s, "Reply only AFTER_CANCEL. Do not use tools.", false); got != "AFTER_CANCEL" || s.CurrentSessionID() != id {
				t.Fatal("cancel lost session continuity")
			}
		})
	}
	t.Run("execution_progress", func(t *testing.T) {
		bin := buildReplayPilot(t, root, repoDir)
		fixture := newHermesReplayFixture(t, root, "acp-execution", "group", dingconfig.SendPolicyApproval, env, hermesReplaySandbox{Mode: hermesSandboxModeNone, HermesBin: env.Binary})
		fixture.sub.ExecutionPolicy = dingconfig.ExecutionPolicyAuto
		fixture.sub.ExecutionAgent = "execution"
		fixture.cfg.Subscriptions[0] = fixture.sub
		fixture.cfg.Agents["execution"] = dingconfig.AgentConfig{Type: provider, PermissionMode: "bypassPermissions", WorkDir: filepath.Join(root, "execution cwd"), Options: maps.Clone(opts)}
		fixture.engine.configPath = fixture.configPath
		fixture.engine.controlAddr.Store(fixture.cfg.Runtime.ServerAddr)
		if err := dingconfig.Save(fixture.configPath, fixture.cfg); err != nil {
			t.Fatal(err)
		}
		blockProgressWorker(t, fixture.engine, fixture.sub)
		item := newRoundItem(fixture.sub, []platformapi.Message{testMessage("acp-execution-message", "检查执行目录并报告已验证的阶段事实。")}, nil)
		if err := fixture.store.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
		task := "这是合成执行验证。只运行一次 pwd 取得真实工作目录，然后严格按提供的 cc-stand progress 命令提交一次 milestone，summary 使用 pwd 的实际输出作为字面字符串，用 shell 单引号包裹；不要把目录放进 $() 当作命令。不要读取或更改其他文件，不要调用 Proxy 工具或 DWS。progress 成功后只返回 EXECUTION_DONE。"
		command := exec.CommandContext(ctx, bin, "execute", "--config", fixture.configPath, "--item", item.ID, "--revision", "1", "--new", "--name", "ACP execution verification", task)
		command.Dir = repoDir
		output, runErr := command.CombinedOutput()
		result := fixture.store.ItemSnapshot(item.ID)
		records = append(records, map[string]any{"scenario": "execution-progress", "task": task, "output": string(output), "error": errorString(runErr), "events": itemEvents(result), "calls": fixture.calls.snapshot()})
		if runErr != nil {
			t.Fatalf("production execution failed: %v", runErr)
		}
		if result == nil || len(result.ExecutionProgressStates) != 1 {
			t.Fatal("execution did not submit progress")
		}
		progress := result.ExecutionProgressStates[0]
		cwd, _ := filepath.EvalSymlinks(fixture.cfg.Agents["execution"].WorkDir)
		if progress.LastSequence != 1 || progress.LastEvent.Kind != ExecutionProgressMilestone || !strings.Contains(progress.LastEvent.Summary, cwd) {
			t.Fatal("execution progress does not contain the verified cwd")
		}
		status, err := fixture.engine.ExecutionSessionStatus(progress.LastEvent.SessionID)
		if err != nil || status.Status != "idle" {
			t.Fatal("execution session did not finish cleanly")
		}
		assertNoDirectDWSCalls(t, fixture.callsPath)
	})
}

func TestACPReplaySleepWitness(t *testing.T) {
	for _, bin := range []string{"sh", "ps", "sleep"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip("local sleep witness requires sh, ps and sleep")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pidFile := filepath.Join(t.TempDir(), "cancel-probe.pid")
	if running, err := acpReplaySleepRunning(ctx, pidFile); err != nil || running {
		t.Fatalf("missing start witness: running=%v err=%v", running, err)
	}
	if err := os.WriteFile(pidFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if running, err := acpReplaySleepRunning(ctx, pidFile); err != nil || running {
		t.Fatalf("pending PID publication: running=%v err=%v", running, err)
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", `printf '%s' "$$" > "$1"; exec sleep 60`, "probe", pidFile)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		running, err := acpReplaySleepRunning(ctx, pidFile)
		if err != nil {
			t.Fatal(err)
		}
		if running {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("running sleep was not witnessed")
		case <-ticker.C:
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if running, err := acpReplaySleepRunning(ctx, pidFile); err != nil || running {
		t.Fatalf("terminated sleep: running=%v err=%v", running, err)
	}
}

func acpReplaySleepRunning(ctx context.Context, pidFile string) (bool, error) {
	data, err := os.ReadFile(pidFile)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	value := strings.TrimSpace(string(data))
	if value == "" {
		return false, nil
	}
	pid, err := strconv.Atoi(value)
	if err != nil || pid <= 0 {
		return false, errors.New("invalid sleep process witness")
	}
	output, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "args=").Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return false, nil
		}
		return false, err
	}
	return strings.TrimSpace(string(output)) == "sleep 60", nil
}

// error interfaces marshal to {} in the raw Event; keep an indexed readable
// error alongside it so a cancelled or failed replay remains inspectable.
func replayEventErrors(events []agentruntime.Event) []map[string]any {
	var errors []map[string]any
	for i, event := range events {
		if event.Error != nil {
			errors = append(errors, map[string]any{"event_index": i, "error": event.Error.Error()})
		}
	}
	return errors
}

// Record the real CLI exit independently of ACP tool formatting. Hermes
// currently exposes an abbreviated title and a Markdown result, without rawInput.
// Only subcommand, exit status and binding kind are recorded; never argv payloads or env.
func recordACPReplayCLI(t *testing.T, root, binary string) func() []string {
	t.Helper()
	path := filepath.Join(root, "cli-exits.log")
	wrapper := filepath.Join(root, "cc-stand-invocation")
	script := "#!/bin/sh\nacp_replay_command=$1\nacp_replay_binding=environment\ncase \"$1\" in\n --context-file) acp_replay_command=$3; acp_replay_binding=context_file ;;\n --context-file=*) acp_replay_command=$2; acp_replay_binding=context_file ;;\nesac\n" +
		shellWord(binary) + " \"$@\"\nacp_replay_status=$?\nprintf '%s:%s:%s\\n' \"$acp_replay_command\" \"$acp_replay_status\" \"$acp_replay_binding\" >> " + shellWord(path) + "\nexit \"$acp_replay_status\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_BIN", wrapper)
	return func() []string {
		data, _ := os.ReadFile(path)
		return strings.Fields(string(data))
	}
}
