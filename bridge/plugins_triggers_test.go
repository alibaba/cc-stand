package bridge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestPluginTriggerBinding(t *testing.T) {
	bind := newPluginTriggerBinder(nil, nil)
	get := func(id string, runtime PluginRuntime, trigger PluginTrigger) TriggerBinding {
		t.Helper()
		b, ok := bind(PluginManifest{ID: id, Runtime: runtime}, trigger)
		if !ok || b.problem() != "" {
			t.Fatalf("%s:%s has no usable binding: %+v", id, trigger.ID, b)
		}
		return b
	}
	before, after := get("calendar", PluginRuntime{}, PluginTrigger{ID: "before_event"}), get("calendar", PluginRuntime{}, PluginTrigger{ID: "after_event"})
	if before.PerCC || !before.sameAs(after) || before.Interval != time.Minute || before.Group != "" {
		t.Fatalf("calendar triggers must share one check: %+v %+v", before, after)
	}
	if due, late := get("todos", PluginRuntime{}, PluginTrigger{ID: "due_soon"}), get("todos", PluginRuntime{}, PluginTrigger{ID: "overdue"}); !due.sameAs(late) {
		t.Fatalf("todo triggers must share one check: %+v %+v", due, late)
	}
	command := []string{"./check.sh"}
	script := get("ci", PluginRuntime{IntervalSec: 120}, PluginTrigger{ID: "failed", Command: command})
	if !script.PerCC || script.Group != triggerGroupScript || script.Interval != 2*time.Minute || script.Timeout != defaultPluginScriptTimeout {
		t.Fatalf("script binding = %+v", script)
	}
	if b := get("ci", PluginRuntime{TimeoutSec: 90}, PluginTrigger{ID: "failed", Command: command}); b.Timeout != 30*time.Second {
		t.Fatalf("script timeout = %s, want the 30s cap", b.Timeout)
	}
	if _, ok := bind(PluginManifest{ID: "ci"}, PluginTrigger{ID: "failed"}); ok {
		t.Fatal("a trigger without a command has no way to be checked")
	}
}

func TestTriggerManifestRules(t *testing.T) {
	check := func(runtime, trigger string) []string {
		return CheckPluginYAML("ci", fmt.Sprintf("id: ci\nname: CI\nruntime: {kind: cli%s}\ntriggers:\n  - {id: failed, name: 失败%s}\n", runtime, trigger)).Errors
	}
	for _, ok := range [][2]string{{"", ""}, {", interval_sec: 10", ", timeout_sec: 30"}, {", interval_sec: 3600", ", command: [node, ./check.mjs]"}, {"", ", command: [./bin/check]"}} {
		if errs := check(ok[0], ok[1]); len(errs) != 0 {
			t.Errorf("%v rejected: %v", ok, errs)
		}
	}
	for _, bad := range [][2]string{{", interval_sec: 9", ""}, {", interval_sec: 3601", ""}, {"", ", timeout_sec: 31"}, {"", ", command: [/bin/sh]"}, {"", ", command: [../evil.sh]"}, {"", `, command: [""]`}} {
		if errs := check(bad[0], bad[1]); len(errs) == 0 {
			t.Errorf("%v accepted", bad)
		}
	}
}

// writeScriptPlugin 装一个 probe 插件，它的 check 触发器运行给定的 sh 脚本。
func writeScriptPlugin(t *testing.T, pm *PluginManager, script string) {
	t.Helper()
	dir := filepath.Join(pm.RootDir(), "probe")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		pluginManifestFile: "id: probe\nname: 探测\nruntime: {kind: cli}\ntriggers:\n  - {id: check, name: 检查, command: [./check.sh]}\n",
		"check.sh":         "#!/bin/sh\n" + script + "\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pm.Install("probe", nil, ""); err != nil {
		t.Fatal(err)
	}
}

func TestScriptSource(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	t.Setenv("CC_STAND_TEST_SECRET", "do-not-leak")
	pm := NewPluginManager(t.TempDir(), nil)
	created := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	run := func(script string, timeout time.Duration) ([]TriggerHit, string) {
		t.Helper()
		writeScriptPlugin(t, pm, script)
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		source := &scriptTriggerSource{plugins: pm, command: []string{"./check.sh"}}
		hits, err := source.Check(ctx, time.Now(), []TriggerWatch{{
			CCID: "cc-1", CreatedAt: created, PluginID: "probe", TriggerID: "check", Params: map[string]any{"repo": "a/b"},
		}})
		if err != nil {
			return hits, publicTriggerError(err)
		}
		return hits, ""
	}

	hits, problem := run(`cat > "$CC_STAND_PLUGIN_DATA_DIR/in.json"; env > "$CC_STAND_PLUGIN_DATA_DIR/env"; echo '{"events":[{"entity_id":"e1","occurrence_time":"v2","title":"失败","context":"第 2 次"}]}'`, 10*time.Second)
	if want := (TriggerHit{CCID: "cc-1", EntityID: "e1", Occurrence: "v2", Title: "失败", Context: "第 2 次"}); problem != "" || len(hits) != 1 || hits[0] != want {
		t.Fatalf("hits = %+v, problem %q", hits, problem)
	}
	input, _ := os.ReadFile(filepath.Join(pm.PluginDataDir("probe"), "in.json"))
	for _, want := range []string{`"cc_created_at":"2026-12-01T09:00:00Z"`, `"trigger_id":"check"`, `"repo":"a/b"`} {
		if !strings.Contains(string(input), want) {
			t.Fatalf("script input %s misses %s", input, want)
		}
	}
	env, _ := os.ReadFile(filepath.Join(pm.PluginDataDir("probe"), "env"))
	if strings.Contains(string(input), "stand_id") || strings.Contains(string(env), "do-not-leak") || strings.Contains(string(env), "STAND_ID") {
		t.Fatalf("script got more than it should: %s\n%s", input, env)
	}

	for script, want := range map[string]string{
		`echo '{"events":[]}'`:          "",
		`echo '{}'`:                     "脚本输出缺少 events 字段",
		`echo '[]'`:                     "脚本输出的不是约定的 JSON 格式",
		`echo token=secret >&2; exit 3`: "脚本执行失败（exit status 3）",
		`head -c 70000 /dev/zero | tr '\0' ' '; echo '{"events":[]}'`: "脚本输出过长，超过 64 KiB",
	} {
		if hits, problem := run(script, 10*time.Second); problem != want || len(hits) != 0 {
			t.Errorf("%s: hits %+v, problem %q, want %q", script, hits, problem, want)
		}
	}
}

// 超时或正常退出后，脚本留下的子进程都要结束，也不能拖住检查。
func TestScriptSourceEndsLeftOverChildren(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	pm := NewPluginManager(t.TempDir(), nil)
	marker := filepath.Join(t.TempDir(), "child-survived")
	child := fmt.Sprintf("(sleep 5; touch %q) &\n", marker)
	for name, tc := range map[string]struct {
		script  string
		timeout time.Duration
		want    error
	}{
		"timeout": {child + "sleep 30", time.Second, context.DeadlineExceeded},
		"exited":  {child + `echo '{"events":[]}'`, 20 * time.Second, nil},
	} {
		writeScriptPlugin(t, pm, tc.script)
		ctx, cancel := context.WithTimeout(context.Background(), tc.timeout)
		started := time.Now()
		_, err := (&scriptTriggerSource{plugins: pm, command: []string{"./check.sh"}}).Check(ctx, started, []TriggerWatch{{CCID: "cc-1", PluginID: "probe"}})
		cancel()
		if took := time.Since(started); !errors.Is(err, tc.want) || took > 4500*time.Millisecond {
			t.Errorf("%s: err %v after %s", name, err, took)
		}
	}
	time.Sleep(6 * time.Second)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("a child outlived the script: %v", err)
	}
}
