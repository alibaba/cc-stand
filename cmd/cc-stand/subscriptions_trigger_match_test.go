package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

// CLI coverage for --trigger-match / --clear-trigger-match (work order C2).
//
// The flag takes a JSON object and REPLACES the whole condition tree — the same
// "providing it replaces everything" trap the neighbouring --trigger-keyword has,
// so the replace and clear paths are pinned here rather than left to the flag
// help text.

func TestParseTriggerMatchFlag(t *testing.T) {
	cases := []struct {
		name     string
		value    string
		wantErr  string
		wantAll  int
		wantWarn int
	}{
		{
			name:    "target conjunction",
			value:   `{"all":[{"contains":"新建CR"},{"contains":"仓库：example-org/payments-service"},{"contains":"评审人：{me}"}]}`,
			wantAll: 3,
			// The compound {me} is honored as written, but it never gets the
			// platform's mention verdict, so the operator is told at the moment
			// of the change rather than after a week of silent non-triggers.
			wantWarn: 1,
		},
		{name: "bare token needs no warning", value: `{"contains":"{me}"}`, wantAll: 0, wantWarn: 0},
		{name: "single condition", value: `{"matches":"^CR-\\d+ "}`, wantAll: 0},
		{name: "unknown key is rejected", value: `{"conteins":"新建CR"}`, wantErr: "unknown key"},
		{name: "uncompilable regex is rejected", value: `{"matches":"([unclosed"}`, wantErr: "invalid regular expression"},
		{name: "empty object is rejected", value: `{}`, wantErr: "exactly one of"},
		{name: "blank value is rejected", value: `{"contains":"   "}`, wantErr: "value must not be blank"},
		{name: "empty argument is rejected", value: ``, wantErr: "--trigger-match"},
		{name: "both group keys are rejected", value: `{"all":[{"contains":"a"}],"any":[{"contains":"b"}]}`, wantErr: "cannot be combined"},
		{name: "{me} on a non-content field is rejected", value: `{"field":"sender","contains":"{me}"}`, wantErr: "only supported on the content field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			match, warnings, err := parseTriggerMatchFlag(tc.value)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("parseTriggerMatchFlag(%q) = %+v, want error", tc.value, match)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %q, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseTriggerMatchFlag(%q) failed: %v", tc.value, err)
			}
			if len(match.All) != tc.wantAll {
				t.Fatalf("parsed tree = %+v, want %d children in all", match, tc.wantAll)
			}
			if len(warnings) != tc.wantWarn {
				t.Fatalf("warnings = %+v, want %d", warnings, tc.wantWarn)
			}
			for _, warning := range warnings {
				if warning.Path == "" || !strings.Contains(warning.Message, "{me}") {
					t.Fatalf("warning is not actionable: %+v", warning)
				}
			}
		})
	}
}

// TestRunSubsTriggerMatchAddEditClear drives the flags through the real command
// path against a stub server, and asserts on the raw JSON body so the wire shape
// is pinned too: a cleared condition must leave no trigger_match key behind.
func TestRunSubsTriggerMatchAddEditClear(t *testing.T) {
	var created dingconfig.SubscriptionConfig
	var updates []dingconfig.SubscriptionConfig
	var updateBodies []string
	current := dingconfig.SubscriptionConfig{
		ID:       "sub-1",
		Name:     "群订阅",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "group", Target: "cid-1"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/subscriptions":
			if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
				t.Errorf("decode create: %v", err)
			}
			created.ID = "sub-created"
			_ = json.NewEncoder(w).Encode(created)
		case r.Method == http.MethodGet && r.URL.Path == "/api/subscriptions/sub-1":
			_ = json.NewEncoder(w).Encode(current)
		case r.Method == http.MethodPut && r.URL.Path == "/api/subscriptions/sub-1":
			raw, _ := io.ReadAll(r.Body)
			var body dingconfig.SubscriptionConfig
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Errorf("decode update: %v", err)
			}
			updateBodies = append(updateBodies, string(raw))
			updates = append(updates, body)
			current = body
			_ = json.NewEncoder(w).Encode(body)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	addMatch := `{"all":[{"contains":"新建CR"},{"contains":"评审人：{me}"}]}`
	_ = captureStdout(t, func() {
		runSubs([]string{"add", "--config", cfgPath, "--type", "group", "--target", "cid-1", "--name", "群订阅", "--trigger-match", addMatch})
	})
	if created.TriggerMatch == nil || len(created.TriggerMatch.All) != 2 {
		t.Fatalf("created trigger_match = %+v", created.TriggerMatch)
	}
	if created.TriggerMatch.All[1].Contains != "评审人：{me}" {
		t.Fatalf("created trigger_match = %+v", created.TriggerMatch)
	}
	if len(created.TriggerKeywords) != 0 {
		t.Fatalf("--trigger-match must not invent keywords: %#v", created.TriggerKeywords)
	}

	// Replace semantics: the second tree fully supersedes the first, and the
	// untouched fields of the subscription survive the GET -> edit -> PUT cycle.
	replacement := `{"any":[{"field":"sender_user_id","in":["peer-uid"]},{"matches":"(?i)^cr-\\d+ "}]}`
	_ = captureStdout(t, func() {
		runSubs([]string{"edit", "sub-1", "--config", cfgPath, "--trigger-match", replacement})
	})
	if len(updates) != 1 {
		t.Fatalf("update count = %d, want 1", len(updates))
	}
	want := dingconfig.TriggerMatch{
		Any: []dingconfig.TriggerMatch{
			{Field: "sender_user_id", In: []string{"peer-uid"}},
			{Matches: `(?i)^cr-\d+ `},
		},
	}
	if !reflect.DeepEqual(*updates[0].TriggerMatch, want) {
		t.Fatalf("replaced trigger_match = %+v, want %+v", updates[0].TriggerMatch, want)
	}
	if updates[0].Name != "群订阅" || updates[0].Source.Type != "group" {
		t.Fatalf("edit dropped unrelated fields: %+v", updates[0])
	}

	_ = captureStdout(t, func() {
		runSubs([]string{"edit", "sub-1", "--config", cfgPath, "--clear-trigger-match"})
	})
	if len(updates) != 2 {
		t.Fatalf("update count = %d, want 2", len(updates))
	}
	if updates[1].TriggerMatch != nil {
		t.Fatalf("cleared trigger_match = %+v, want nil", updates[1].TriggerMatch)
	}
	if strings.Contains(updateBodies[1], "trigger_match") {
		t.Fatalf("cleared condition must not be serialized: %s", updateBodies[1])
	}
}

// TestSubsEditTriggerMatchConflictsWithClear pins the fail-closed handling of a
// contradictory command: it exits non-zero without reading or writing anything,
// instead of guessing which of the two edits the operator meant.
func TestSubsEditTriggerMatchConflictsWithClear(t *testing.T) {
	if mode := os.Getenv("CC_STAND_TRIGGER_MATCH_HELPER"); mode != "" {
		runSubs([]string{
			"edit", "sub-1",
			"--config", os.Getenv("CC_STAND_TRIGGER_MATCH_CONFIG"),
			"--trigger-match", `{"contains":"新建CR"}`,
			"--clear-trigger-match",
		})
		return
	}

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	cmd := exec.Command(os.Args[0], "-test.run=^TestSubsEditTriggerMatchConflictsWithClear$")
	cmd.Env = append(os.Environ(),
		"CC_STAND_TRIGGER_MATCH_HELPER=1",
		"CC_STAND_TRIGGER_MATCH_CONFIG="+cfgPath,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 1 {
		t.Fatalf("exit = %v, want 1; stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "cannot be used together") {
		t.Fatalf("stderr = %q, want the conflict explanation", stderr.String())
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("the contradiction must be rejected before any request, got %d", got)
	}
}

// TestSubsEditRejectsInvalidTriggerMatchLocally pins that an author error is
// caught before the edit reaches the server: the message names the offending
// node path, and nothing is written.
func TestSubsEditRejectsInvalidTriggerMatchLocally(t *testing.T) {
	if os.Getenv("CC_STAND_TRIGGER_MATCH_HELPER") == "invalid" {
		runSubs([]string{
			"edit", "sub-1",
			"--config", os.Getenv("CC_STAND_TRIGGER_MATCH_CONFIG"),
			"--trigger-match", `{"all":[{"contains":"新建CR"},{"matches":"([unclosed"}]}`,
		})
		return
	}

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	cmd := exec.Command(os.Args[0], "-test.run=^TestSubsEditRejectsInvalidTriggerMatchLocally$")
	cmd.Env = append(os.Environ(),
		"CC_STAND_TRIGGER_MATCH_HELPER=invalid",
		"CC_STAND_TRIGGER_MATCH_CONFIG="+cfgPath,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 1 {
		t.Fatalf("exit = %v, want 1; stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	out := stderr.String()
	if !strings.Contains(out, "trigger_match.all[1].matches") || !strings.Contains(out, "invalid regular expression") {
		t.Fatalf("stderr = %q, want the failing node path and reason", out)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("an invalid tree must not be sent, got %d requests", got)
	}
}
