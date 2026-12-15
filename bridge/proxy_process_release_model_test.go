package bridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/codex"
	"github.com/alibaba/cc-stand/agent/qoder"
	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

type releaseReplayAgent struct {
	agentruntime.Agent
	mu       sync.Mutex
	ids      []string
	sessions []*releaseReplaySession
}

func (*releaseReplayAgent) SessionEnvIsStartBound() {}
func (a *releaseReplayAgent) SetSessionEnv(env []string) {
	a.Agent.(agentruntime.SessionEnvInjector).SetSessionEnv(env)
}
func (a *releaseReplayAgent) StartSession(ctx context.Context, id string) (agentruntime.AgentSession, error) {
	inner, err := a.Agent.StartSession(ctx, id)
	if err != nil {
		return nil, err
	}
	s := &releaseReplaySession{AgentSession: inner, events: make(chan agentruntime.Event, 128), done: make(chan struct{})}
	a.mu.Lock()
	a.ids = append(a.ids, id)
	a.sessions = append(a.sessions, s)
	a.mu.Unlock()
	go func() {
		defer close(s.done)
		defer close(s.events)
		for evt := range inner.Events() {
			s.mu.Lock()
			s.records = append(s.records, evt)
			s.mu.Unlock()
			s.events <- evt
		}
	}()
	return s, nil
}

type releaseReplaySession struct {
	agentruntime.AgentSession
	mu      sync.Mutex
	records []agentruntime.Event
	events  chan agentruntime.Event
	done    chan struct{}
}

func (s *releaseReplaySession) Events() <-chan agentruntime.Event { return s.events }
func (s *releaseReplaySession) Close() error                      { err := s.AgentSession.Close(); <-s.done; return err }
func (s *releaseReplaySession) PID() int {
	if p, ok := s.AgentSession.(interface{ PID() int }); ok {
		return p.PID()
	}
	return 0
}

func TestProxyProcessReleaseModelReplay(t *testing.T) {
	if os.Getenv("CC_STAND_PROCESS_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_PROCESS_MODEL_REPLAY=1 for isolated real models")
	}
	out := os.Getenv("CC_STAND_PROCESS_MODEL_REPLAY_OUT")
	if out == "" {
		t.Fatal("a persistent replay output directory is required")
	}
	if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"codex", "qoder"} {
		t.Run(provider, func(t *testing.T) {
			work := t.TempDir()
			opts := map[string]any{"work_dir": work, "mode": "suggest", "system_prompt": "Synthetic lifecycle test. Follow only the test_task directive for exact text output. Never call tools, read files, send messages, or access external services.", "expose_in_codex_app": false, "env": map[string]string{agentruntime.OwnedProcessRegistryEnv: filepath.Join(work, "owned")}}
			var raw agentruntime.Agent
			var err error
			model := "gpt-6-astra"
			if provider == "codex" {
				opts["model"] = model
				raw, err = codex.New(opts)
			} else {
				model = "Qwen3.8-Flash"
				opts["model"] = model
				raw, err = qoder.New(opts)
			}
			if err != nil {
				t.Fatal(err)
			}
			agent := &releaseReplayAgent{Agent: raw}
			engine, sub := newRoundTestEngine(t, agent)
			seedTurnOutputItem(t, engine, "synthetic-release")
			defer func() { engine.ResetRuntimes(); _ = engine.store.Close() }()
			nonceBytes := make([]byte, 12)
			if _, err := rand.Read(nonceBytes); err != nil {
				t.Fatal(err)
			}
			nonce := hex.EncodeToString(nonceBytes)
			tasks := []string{"Remember this random token in our conversation: " + nonce + ". Do not use tools. Reply exactly READY.", "What random token did I ask you to remember? Reply only with the token. Do not use tools."}
			wants := []string{"READY", nonce}
			records := []map[string]any{}
			defer func() {
				data, _ := json.MarshalIndent(map[string]any{"provider": provider, "model": model, "system_prompt": opts["system_prompt"], "turns": records}, "", "  ")
				_ = os.WriteFile(filepath.Join(out, provider+"-proxy-release.json"), data, 0600)
			}()
			id := ""
			for i, task := range tasks {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
				prompt := buildDirectiveOnlyProxyTurnInput(sub, "test_task", task)
				response, err := engine.runAgentTurn(ctx, sub, "synthetic-release", "proxy", prompt, nil)
				cancel()
				record := map[string]any{"input": task, "expected": wants[i], "response": response, "error": ""}
				if err != nil {
					record["error"] = err.Error()
				}
				records = append(records, record)
				if err != nil {
					t.Fatal(err)
				}
				if strings.TrimSpace(response) != wants[i] {
					t.Fatalf("response=%q", response)
				}
				rt, _, err := engine.runtimeFor(sub, "proxy")
				if err != nil {
					t.Fatal(err)
				}
				rt.mu.Lock()
				retained := rt.session != nil
				rt.mu.Unlock()
				record["released"] = !retained
				if retained {
					t.Fatal("proxy retained process")
				}
				sid := engine.store.Session(engine.runtimeKey(sub, "proxy"))
				if i == 0 {
					id = sid
				}
				record["same_id"] = sid == id && id != ""
				if sid != id || id == "" {
					t.Fatal("session identity lost")
				}
				agent.mu.Lock()
				sess := agent.sessions[i]
				resumeID := agent.ids[i]
				agent.mu.Unlock()
				if i == 1 && resumeID != id {
					t.Fatal("second turn did not resume")
				}
				sess.mu.Lock()
				tools := 0
				for _, evt := range sess.records {
					if evt.Type == agentruntime.EventToolUse {
						tools++
					}
				}
				sess.mu.Unlock()
				record["tool_calls"] = tools
				if tools != 0 {
					t.Fatal("unexpected tool calls")
				}
				if sess.Alive() {
					t.Fatal("session alive after turn")
				}
			}
		})
	}
}
