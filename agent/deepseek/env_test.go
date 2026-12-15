package deepseek

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
)

func TestStartSnapshotSeparatesSubscriptionIdentityAndMutableOptions(t *testing.T) {
	const opaque = ` ["deepseek-official", "opaque/model"] `
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DSH_HOME", "synthetic-native-home")
	t.Setenv("ACP_SNAPSHOT_BASE", "before-first")
	t.Setenv("ACP_REMOVE_ME", "inherited")
	firstDir, secondDir := t.TempDir(), t.TempDir()
	a, firstRecord := testAgent(t, map[string]any{
		"work_dir": firstDir, "dsh_home": "~/state/../isolated", "model": opaque,
	})
	selectedHome := filepath.Join(home, "isolated")
	if _, err := os.Stat(selectedHome); !os.IsNotExist(err) {
		t.Fatal("constructor created dsh_home")
	}
	responses := script(t, map[string]any{
		"session/new":               []any{modelReply("acp-test-session", "default", opaque)},
		"session/set_config_option": []any{modelReply("acp-test-session", opaque, opaque)},
	})
	env := []string{
		"CC_STAND_ACP_RECORD=" + firstRecord, "CC_STAND_SUBSCRIPTION_ID=first",
		"ACP_TEST_ENV=stale", "ACP_TEST_ENV=first", "ACP_REMOVE_ME", "ACP_EMPTY=",
		"DSH_HOME=synthetic-session-home", "DSH_HOME", "ACP_TEST_CAPTURE_ENV=1",
		"ACP_TEST_RESPONSES_FILE=" + responses, "DEEPSEEK_API_KEY",
	}
	injector := a.(agentruntime.SessionEnvInjector)
	injector.SetSessionEnv(env)
	env[1] = "CC_STAND_SUBSCRIPTION_ID=mutated-caller-slice"
	first := startSession(t, a, "")
	a.(interface{ SetWorkDir(string) }).SetWorkDir(secondDir)
	a.(agentruntime.ModelSwitcher).SetModel("")
	t.Setenv("ACP_SNAPSHOT_BASE", "before-second")
	secondRecord := filepath.Join(t.TempDir(), "requests.jsonl")
	injector.SetSessionEnv([]string{
		"CC_STAND_ACP_RECORD=" + secondRecord, "CC_STAND_SUBSCRIPTION_ID=second",
		"ACP_TEST_ENV=second", "ACP_REMOVE_ME=second-value", "ACP_TEST_CAPTURE_ENV=1", "DEEPSEEK_API_KEY",
	})
	second := startSession(t, a, "")
	injector.SetSessionEnv([]string{"CC_STAND_SUBSCRIPTION_ID=later-mutation"})
	a.(agentruntime.ModelSwitcher).SetModel("not-advertised")
	a.(interface{ SetWorkDir(string) }).SetWorkDir(t.TempDir())
	t.Setenv("ACP_SNAPSHOT_BASE", "changed-before-lazy-send")
	t.Setenv("DSH_HOME", "changed-before-lazy-send")
	turn(t, first, "first subscription")
	turn(t, second, "second subscription")
	firstSnapshot := requestsFor(t, firstRecord, "snapshot")
	secondSnapshot := requestsFor(t, secondRecord, "snapshot")
	wantFirst := map[string]any{
		"CC_STAND_SUBSCRIPTION_ID": "first", "ACP_TEST_ENV": "first", "ACP_EMPTY": "", "ACP_SNAPSHOT_BASE": "before-first",
	}
	wantSecond := map[string]any{
		"CC_STAND_SUBSCRIPTION_ID": "second", "ACP_TEST_ENV": "second", "DSH_HOME": selectedHome,
		"ACP_REMOVE_ME": "second-value", "ACP_SNAPSHOT_BASE": "before-second",
	}
	if len(firstSnapshot) != 1 || !reflect.DeepEqual(firstSnapshot[0].Params, wantFirst) {
		t.Fatalf("first child snapshot = %#v, want %#v", firstSnapshot, wantFirst)
	}
	if len(secondSnapshot) != 1 || !reflect.DeepEqual(secondSnapshot[0].Params, wantSecond) {
		t.Fatalf("second child snapshot = %#v, want %#v", secondSnapshot, wantSecond)
	}
	for _, fixture := range []struct{ record, cwd string }{{firstRecord, firstDir}, {secondRecord, secondDir}} {
		canonical, err := filepath.EvalSymlinks(fixture.cwd)
		if err != nil {
			t.Fatal(err)
		}
		for _, method := range []string{"launch", "session/new"} {
			requests := requestsFor(t, fixture.record, method)
			if len(requests) != 1 || requests[0].Params["cwd"] != canonical {
				t.Fatalf("%s cwd escaped start snapshot: %#v", method, requests)
			}
		}
	}
	models := requestsFor(t, firstRecord, "session/set_config_option")
	if len(models) != 1 || models[0].Params["value"] != opaque || len(requestsFor(t, secondRecord, "session/set_config_option")) != 0 {
		t.Fatal("model changed retroactively or blank model overwrote native default")
	}
	if _, err := os.Stat(selectedHome); !os.IsNotExist(err) {
		t.Fatal("session created dsh_home")
	}
}

func TestNoHomeOptionPreservesNativeEnvironmentAtStart(t *testing.T) {
	for _, native := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent", true: "inherited"}[native], func(t *testing.T) {
			t.Setenv("DSH_HOME", "synthetic-native-home")
			if !native {
				if err := os.Unsetenv("DSH_HOME"); err != nil {
					t.Fatal(err)
				}
			}
			a, record := testAgent(t, nil)
			a.(agentruntime.SessionEnvInjector).SetSessionEnv([]string{"CC_STAND_ACP_RECORD=" + record, "ACP_TEST_CAPTURE_ENV=1", "DEEPSEEK_API_KEY"})
			session := startSession(t, a, "")
			t.Setenv("DSH_HOME", "changed-after-start")
			turn(t, session, "native default")
			snapshot := requestsFor(t, record, "snapshot")
			if len(snapshot) != 1 {
				t.Fatal("missing environment snapshot")
			}
			value, present := snapshot[0].Params["DSH_HOME"]
			if present != native || (native && value != "synthetic-native-home") {
				t.Fatalf("native DSH_HOME overwritten: %#v", snapshot[0].Params)
			}
			if len(requestsFor(t, record, "session/set_model")) != 0 || len(requestsFor(t, record, "session/set_config_option")) != 0 {
				t.Fatal("blank model changed native model")
			}
		})
	}
}

func TestRelativeHomeIsCanonicalAndSessionOverrideWins(t *testing.T) {
	for _, override := range []string{"", "synthetic-session-home"} {
		t.Run(override, func(t *testing.T) {
			const relative = "synthetic-state/../synthetic-isolated-home"
			a, record := testAgent(t, map[string]any{"dsh_home": relative})
			env := []string{"CC_STAND_ACP_RECORD=" + record, "ACP_TEST_CAPTURE_ENV=1", "DEEPSEEK_API_KEY"}
			want, err := filepath.Abs("synthetic-isolated-home")
			if err != nil {
				t.Fatal(err)
			}
			if override != "" {
				env = append(env, "DSH_HOME="+override)
				want = override
			}
			a.(agentruntime.SessionEnvInjector).SetSessionEnv(env)
			turn(t, startSession(t, a, ""), "selected home")
			for _, request := range acptest.Read(t, record) {
				if request.Method == "snapshot" && request.Params["DSH_HOME"] != want {
					t.Fatalf("selected home = %v, want %s", request.Params["DSH_HOME"], want)
				}
			}
		})
	}
}
