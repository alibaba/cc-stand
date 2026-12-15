package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// TestDoctorReportsBuildPairingAndConfigWarnings covers the two diagnostics that
// were missing from `doctor` in the field report:
//
//   - CLI↔server build pairing. doctor proved the server was alive, DWS worked
//     and agents constructed, but never that the CLI and the running server came
//     from the same build. That is exactly the blind spot behind a `config edit`
//     failing with 428: the older CLI never learned to send If-Match, and nothing
//     in the report could say so.
//   - Soft configuration warnings. An unknown trigger_scope silently falls back
//     to "others" and cannot be a hard validation error (Load validates, so a
//     rejected on-disk config would stop the server from booting), which means
//     doctor is the place it has to surface.
func TestDoctorReportsBuildPairingAndConfigWarnings(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"app":         "cc-stand",
				"pid":         4242,
				"version":     "v9.9.9",
				"commit":      "servercommit0001",
				"build_time":  "2026-09-15T10:00:00Z",
				"server_addr": "127.0.0.1:1",
				"config_path": "/tmp/none",
				"data_dir":    "/tmp/none",
			})
		default:
			// Everything else doctor probes is optional; answer 404 so the
			// report keeps only the sections under test.
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfg := dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{
			DataDir:        filepath.Join(dir, "data"),
			ListenInterval: time.Second,
			ServerAddr:     srv.URL,
		},
		Agents: map[string]dingconfig.AgentConfig{},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID:              "sub_doc_bug",
			Name:            "照文档配置的订阅",
			Platform:        "dingtalkdws",
			Source:          dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"},
			TriggerScope:    "keywords", // the value the old documentation recommended
			TriggerKeywords: []string{"帮忙"},
		}},
	}
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(cfgPath, &cfg); err != nil {
		t.Fatal(err)
	}

	// Force a CLI stamp that differs from the server's so the pairing verdict is
	// decided rather than unknown.
	restore := setBuildVarsForTest(t, "v1.0.0", "clicommit00001", "2026-09-14T10:00:00Z")
	defer restore()

	out := captureStdout(t, func() {
		runDoctor([]string{"-config", cfgPath, "-json"})
	})

	var report map[string]any
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("doctor --json output is not JSON: %v\n%s", err, out)
	}
	if report["server_ok"] != true {
		t.Fatalf("server_ok = %v, want true (server_error=%v)", report["server_ok"], report["server_error"])
	}
	if report["build_ok"] != false {
		t.Errorf("build_ok = %v, want false for a mismatched pair", report["build_ok"])
	}
	pairing, ok := report["build_pairing"].(map[string]any)
	if !ok {
		t.Fatalf("build_pairing = %#v, want an object", report["build_pairing"])
	}
	if pairing["result"] != buildPairingMismatch {
		t.Errorf("build_pairing.result = %v, want %q", pairing["result"], buildPairingMismatch)
	}
	warnings, ok := report["config_warnings"].([]any)
	if !ok || len(warnings) != 1 {
		t.Fatalf("config_warnings = %#v, want exactly one trigger_scope warning", report["config_warnings"])
	}
	warning, _ := warnings[0].(map[string]any)
	if got, _ := warning["path"].(string); got != "subscriptions[sub_doc_bug].trigger_scope" {
		t.Errorf("warning path = %q, want the offending subscription field", got)
	}
	if got, _ := warning["message"].(string); !strings.Contains(got, "keywords") {
		t.Errorf("warning message = %q, want it to name the rejected value", got)
	}

	// The human-readable form must carry the same two facts.
	text := captureStdout(t, func() {
		runDoctor([]string{"-config", cfgPath})
	})
	if !strings.Contains(text, "build: MISMATCH") {
		t.Errorf("doctor text output missing the build verdict:\n%s", text)
	}
	if !strings.Contains(text, "config warning: subscriptions[sub_doc_bug].trigger_scope") {
		t.Errorf("doctor text output missing the config warning:\n%s", text)
	}
}

// TestDoctorBuildPairingUnknownForUnstampedBinary pins the degraded case from the
// report: an integration build with no ldflags injection cannot self-certify, so
// doctor must say "unknown" instead of silently implying the pair matches.
func TestDoctorBuildPairingUnknownForUnstampedBinary(t *testing.T) {
	restore := setBuildVarsForTest(t, unstampedVersion, unstampedCommit, unstampedBuildTime)
	defer restore()

	got := compareBuildStamps(
		buildStamp{Version: version, Commit: commit, BuildTime: buildTime},
		buildStamp{Version: "v2.5.3", Commit: "2e2f43484"},
		true,
	)
	if got.Result != buildPairingUnknown {
		t.Fatalf("result = %q, want %q", got.Result, buildPairingUnknown)
	}
	if got.ok() {
		t.Fatal("an unstamped CLI must not report a healthy pairing")
	}
	if line := got.summaryLine(); !strings.Contains(line, "unknown-build") {
		t.Fatalf("summaryLine = %q, want it to name the missing stamp", line)
	}
}

func setBuildVarsForTest(t *testing.T, v, c, b string) func() {
	t.Helper()
	oldV, oldC, oldB := version, commit, buildTime
	version, commit, buildTime = v, c, b
	return func() { version, commit, buildTime = oldV, oldC, oldB }
}
