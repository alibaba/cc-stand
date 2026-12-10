package deepseek

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
)

func TestRegisteredFactoryResolvesNativeExecutable(t *testing.T) {
	definition, ok := agentruntime.DefaultRegistry.Lookup("deepseek")
	if !ok {
		t.Fatal("DeepSeek adapter is not registered")
	}
	if definition.DisplayName != "DeepSeek Harness" || definition.Prompt != (agentruntime.PromptDelivery{
		SystemPrompt: true, Contract: "deepseek/acp-bridge-prompt/v1",
	}) {
		t.Fatalf("adapter prompt delivery = %#v", definition)
	}
	root := t.TempDir()
	binary := acptest.Binary(t, root, "dsh")
	t.Setenv("PATH", root)
	t.Setenv("HOME", root)
	for _, configured := range []string{"", "dsh", "~/dsh", binary} {
		t.Run(configured, func(t *testing.T) {
			a, err := agentruntime.DefaultRegistry.Create("deepseek", map[string]any{"dsh_bin": configured})
			if err != nil {
				t.Fatal(err)
			}
			info := a.(agentruntime.AgentDoctorInfo)
			if a.Name() != "deepseek" || info.CLIBinaryName() != "dsh" || info.CLIDisplayName() != "DeepSeek Harness" {
				t.Fatalf("doctor identity = %s/%s/%s", a.Name(), info.CLIBinaryName(), info.CLIDisplayName())
			}
			record := filepath.Join(t.TempDir(), "requests.jsonl")
			a.(agentruntime.SessionEnvInjector).SetSessionEnv([]string{"CC_STAND_ACP_RECORD=" + record, "DEEPSEEK_API_KEY"})
			session := startSession(t, a, "")
			turn(t, session, "default cwd")
			cwd, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			cwd, err = filepath.EvalSymlinks(cwd)
			if err != nil {
				t.Fatal(err)
			}
			for _, request := range acptest.Read(t, record) {
				if request.Method == "session/new" && request.Params["cwd"] != cwd {
					t.Fatalf("default session cwd = %v, want %s", request.Params["cwd"], cwd)
				}
			}
		})
	}
}

func TestRelativeExecutableSurvivesSessionAndDiscoveryCwd(t *testing.T) {
	launchDir := t.TempDir()
	acptest.Binary(t, launchDir, "dsh")
	t.Chdir(launchDir)
	for _, surface := range []string{"session", "models", "sessions"} {
		t.Run(surface, func(t *testing.T) {
			workspace := t.TempDir()
			canonical, err := filepath.EvalSymlinks(workspace)
			if err != nil {
				t.Fatal(err)
			}
			a, record := testAgent(t, map[string]any{"dsh_bin": "./dsh", "work_dir": workspace})
			responses := script(t, map[string]any{
				"session/new": []any{modelReply("relative-session", "default", "opaque")},
				"session/list": []any{map[string]any{"sessions": []any{
					map[string]any{"sessionId": "relative-session", "cwd": canonical},
				}}},
			})
			a.(agentruntime.SessionEnvInjector).SetSessionEnv([]string{"CC_STAND_ACP_RECORD=" + record, "ACP_TEST_RESPONSES_FILE=" + responses, "DEEPSEEK_API_KEY"})
			switch surface {
			case "session":
				turn(t, startSession(t, a, ""), "relative executable")
			case "models":
				models := a.(agentruntime.ModelSwitcher).AvailableModels(t.Context())
				if len(models) != 2 || models[1].Name != "opaque" {
					t.Fatalf("model discovery = %#v", models)
				}
			case "sessions":
				sessions, err := a.ListSessions(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if len(sessions) != 1 || sessions[0].ID != "relative-session" {
					t.Fatalf("session discovery = %#v", sessions)
				}
			}
		})
	}
}

func TestMissingExecutableGivesActionableHintWithoutShellParsing(t *testing.T) {
	root := t.TempDir()
	binary := acptest.Binary(t, root, "dsh")
	t.Setenv("PATH", t.TempDir())
	for _, configured := range []string{"", filepath.Join(root, "missing"), binary + " --profile acp"} {
		a, err := agentruntime.DefaultRegistry.Create("deepseek", map[string]any{"dsh_bin": configured})
		if err == nil || a != nil {
			t.Fatalf("configured executable %q was accepted", configured)
		}
		if !strings.Contains(err.Error(), "dsh_bin") || !strings.Contains(strings.ToLower(err.Error()), "install") {
			t.Fatalf("missing executable lacks install/dsh_bin guidance: %v", err)
		}
	}
}

func TestAvailableModelsUsesCatalogWithoutFallbackOrUnsafeDiagnostic(t *testing.T) {
	const opaque = `["deepseek-official","deepseek-v4-flash"]`
	t.Run("grouped catalog", func(t *testing.T) {
		a, record := testAgent(t, nil)
		responses := script(t, map[string]any{"session/new": []any{modelReply("probe", "default", opaque)}})
		a.(agentruntime.SessionEnvInjector).SetSessionEnv([]string{"CC_STAND_ACP_RECORD=" + record, "ACP_TEST_RESPONSES_FILE=" + responses, "DEEPSEEK_API_KEY"})
		models := a.(agentruntime.ModelSwitcher).AvailableModels(t.Context())
		want := []agentruntime.ModelOption{{Name: "default", Desc: "Native default"}, {Name: opaque, Desc: "DeepSeek opaque"}}
		if !reflect.DeepEqual(models, want) {
			t.Fatalf("model catalog = %#v, want %#v", models, want)
		}
		for _, request := range acptest.Read(t, record) {
			if request.Method == "session/prompt" || request.Method == "session/set_model" || request.Method == "session/set_config_option" {
				t.Fatalf("read-only model discovery invoked %s", request.Method)
			}
		}
	})
	t.Run("safe failure", func(t *testing.T) {
		a, record := testAgent(t, nil)
		a.(agentruntime.SessionEnvInjector).SetSessionEnv([]string{"CC_STAND_ACP_RECORD=" + record, "ACP_TEST_ERROR_METHOD=session/new", "DEEPSEEK_API_KEY"})
		var logs bytes.Buffer
		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		defer slog.SetDefault(previous)
		if models := a.(agentruntime.ModelSwitcher).AvailableModels(t.Context()); len(models) != 0 {
			t.Fatalf("failed probe fabricated models: %#v", models)
		}
		if logs.Len() == 0 {
			t.Fatal("failed probe produced no diagnostic")
		}
		if !strings.Contains(logs.String(), "ACP code -32603") {
			t.Fatalf("probe diagnostic omitted the safe root cause: %s", logs.String())
		}
		for _, private := range []string{"synthetic-private", record, "token", "payload"} {
			if strings.Contains(logs.String(), private) {
				t.Fatalf("probe diagnostic contains private fact %q", private)
			}
		}
	})
	t.Run("unsafe failure", func(t *testing.T) {
		a, record := testAgent(t, map[string]any{"work_dir": filepath.Join(t.TempDir(), "missing-workspace")})
		var logs bytes.Buffer
		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		defer slog.SetDefault(previous)
		if models := a.(agentruntime.ModelSwitcher).AvailableModels(t.Context()); len(models) != 0 {
			t.Fatalf("failed probe fabricated models: %#v", models)
		}
		if !strings.Contains(logs.String(), "check agent configuration and diagnostics") {
			t.Fatalf("probe diagnostic lacks actionable fallback: %s", logs.String())
		}
		for _, private := range []string{"missing-workspace", record, "token", "payload"} {
			if strings.Contains(logs.String(), private) {
				t.Fatalf("probe diagnostic contains private fact %q", private)
			}
		}
	})
}

func TestMutableOptionsAreRaceSafeDuringSessionSnapshots(t *testing.T) {
	a, _ := testAgent(t, nil)
	workdir := a.(interface {
		SetWorkDir(string)
		GetWorkDir() string
	})
	models := a.(agentruntime.ModelSwitcher)
	env := a.(agentruntime.SessionEnvInjector)
	root := t.TempDir()
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			workdir.SetWorkDir(root)
			models.SetModel("opaque raw model")
			env.SetSessionEnv([]string{"CC_STAND_SUBSCRIPTION_ID=synthetic"})
		}()
		go func() {
			defer wg.Done()
			_ = workdir.GetWorkDir()
			_ = models.GetModel()
			session, err := a.StartSession(context.Background(), "")
			if err != nil {
				t.Errorf("snapshot: %v", err)
				return
			}
			if err := session.Close(); err != nil {
				t.Errorf("close snapshot: %v", err)
			}
		}()
	}
	wg.Wait()
}
