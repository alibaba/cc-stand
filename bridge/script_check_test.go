package bridge

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

func TestScriptCheckInterpreters(t *testing.T) {
	t.Setenv("TEST_CC_SECRET", "must-not-be-passed")
	t.Setenv("CC_STAND_PLUGIN_ID", "other-plugin")
	t.Setenv("CC_STAND_BASELINE", "ignored")
	shell := `[ -z "$TEST_CC_SECRET$CC_STAND_PLUGIN_ID" ] || exit 3
case "$CC_STAND_BASELINE" in
  "") echo '{"status":"waiting","baseline":"abc123"}' ;;
  abc123) echo '{"status":"succeeded"}' ;;
  *) if (exit 19); then exit 4; else echo '{"status":"auth_required"}'; fi ;;
esac
`
	python := `import os, sys
assert sys.flags.isolated and "TEST_CC_SECRET" not in os.environ and "CC_STAND_PLUGIN_ID" not in os.environ
value = os.environ["CC_STAND_BASELINE"]
if not value:
    print('{"status":"waiting","baseline":"abc123"}')
elif value == "abc123":
    print('{"status":"succeeded"}')
else:
    print('{"status":"auth_required"}')
`
	for lang, code := range map[string]string{"sh": shell, "bash": shell, "python3": python} {
		t.Run(lang, func(t *testing.T) {
			if _, err := exec.LookPath(lang); err != nil {
				t.Skipf("%s unavailable", lang)
			}
			for baseline, want := range map[string]scriptCheckResult{
				"":        {Status: "waiting", Baseline: "abc123"},
				"abc123":  {Status: "succeeded"},
				"expired": {Status: "auth_required"},
			} {
				got, err := runScriptCheck(t.Context(), dingconfig.CCScript{Language: lang, Code: code}, baseline)
				if err != nil || got != want {
					t.Errorf("baseline %q: got %+v (%v), want %+v", baseline, got, err, want)
				}
			}
		})
	}
}

func TestScriptCheckOutput(t *testing.T) {
	for _, tc := range []struct {
		raw, baseline string
		want          scriptCheckResult
	}{
		{`{"status":"waiting"}`, "old", scriptCheckResult{Status: "waiting"}},
		{`{"status":"waiting","baseline":"old"}`, "old", scriptCheckResult{Status: "waiting"}},
		{`{"status":"failed"}`, "", scriptCheckResult{Status: "failed"}},
		{`{"status":"succeeded","message":" 文件已被替换 "}`, "", scriptCheckResult{Status: "succeeded", Message: "文件已被替换"}},
		{`{"status":"failed","message":"单测未通过"}`, "", scriptCheckResult{Status: "failed", Message: "单测未通过"}},
		{fmt.Sprintf(`{"status":"failed","message":"%s"}`, strings.Repeat("错", 257)), "", scriptCheckResult{Status: "failed", Message: strings.Repeat("错", 255) + "…"}},
		{`{"status":"succeeded","message":{}}`, "", blockedCheck("invalid_output")},
		{`{"status":"waiting","baseline":"abc","message":"ignored"}`, "", scriptCheckResult{Status: "waiting", Baseline: "abc"}},
		{`{"status":"auth_required","message":"登录已过期"}`, "", scriptCheckResult{Status: "auth_required", Diagnostic: "登录已过期"}},
		{`{"status":"blocked","reason":"not_found","message":"未找到分支"}`, "", scriptCheckResult{Status: "blocked", Reason: "not_found", Diagnostic: "未找到分支"}},
		{`{"status":"blocked","reason":"permission_denied"}`, "", blockedCheck("permission_denied")},
		{`{"status":"blocked","reason":"unavailable"}`, "", blockedCheck("unavailable")},
		{`{"status":"blocked","reason":"timeout"}`, "", blockedCheck("timeout")},
		{`{"status":"blocked","reason":"private"}`, "", blockedCheck("unrecognized")},
		{`{"status":"auth_required","reason":"private"}`, "", scriptCheckResult{Status: "auth_required"}},
		{`{"status":"waiting","baseline":"new"}`, "old", blockedCheck("invalid_output")},
		{`{"status":"waiting","baseline":"not a hash"}`, "", blockedCheck("invalid_output")},
		{fmt.Sprintf(`{"status":"waiting","baseline":"%s"}`, strings.Repeat("a", 257)), "", blockedCheck("invalid_output")},
		{`{"status":"succeeded","baseline":"new","message":"changed"}`, "old", scriptCheckResult{Status: "succeeded", Baseline: "new", Message: "changed"}},
		{`{"status":"failed","baseline":"event:2"}`, "", scriptCheckResult{Status: "failed", Baseline: "event:2"}},
		{`{"status":"failed","baseline":"not valid"}`, "old", blockedCheck("invalid_output")},
		{`{"status":"succeeded","baseline":"not valid"}`, "old", blockedCheck("invalid_output")},
		{`{"status":"auth_required","baseline":"new"}`, "old", scriptCheckResult{Status: "auth_required"}},
		{`{"status":"blocked","reason":"unavailable","baseline":"new"}`, "old", blockedCheck("unavailable")},
		{`{"status":"unknown"}`, "", blockedCheck("invalid_output")},
		{`{"status":"succeeded","payload":"private"}`, "", blockedCheck("invalid_output")},
		{`{"status":"succeeded"}{}`, "", blockedCheck("invalid_output")},
		{`{}`, "", blockedCheck("invalid_output")},
		{"", "", blockedCheck("invalid_output")},
	} {
		if got := parseScriptCheck([]byte(tc.raw), tc.baseline); got != tc.want {
			t.Errorf("%q: got %+v, want %+v", tc.raw, got, tc.want)
		}
	}
}

func TestScriptCheckExecutionFailure(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh unavailable")
	}
	for code, reason := range map[string]string{
		`echo "line 12: failed" >&2; echo "Authorization: Bearer private" >&2; echo '{"status":"succeeded"}'; exit 9`: "execution_failed",
		`echo '{"status":"succeeded"}'; printf '%70000s' ''`:                                                          "output_limit",
		`echo private`: "invalid_output",
	} {
		got, err := runScriptCheck(t.Context(), dingconfig.CCScript{Language: "sh", Code: code}, "")
		if err != nil || got.Status != "blocked" || got.Reason != reason || got.Message != "" || strings.Contains(got.Diagnostic, "private") {
			t.Errorf("got %+v (%v), want %s", got, err, reason)
		}
		if reason == "execution_failed" && (!strings.Contains(got.Diagnostic, "line 12") || !strings.Contains(got.Diagnostic, "9")) {
			t.Errorf("missing exit or diagnostic: %+v", got)
		}
	}
	// 父上下文到期时即使已有合规输出，也不接收旧结果。
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	got, err := runScriptCheck(ctx, dingconfig.CCScript{Language: "sh", Code: `echo '{"status":"succeeded"}'; sleep 20`}, "")
	if !errors.Is(err, context.DeadlineExceeded) || got != (scriptCheckResult{}) {
		t.Fatalf("timed out: %+v (%v)", got, err)
	}
}

func TestScriptCheckMissingInterpreter(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	got, err := runScriptCheck(t.Context(), dingconfig.CCScript{Language: "python3", Code: "pass"}, "")
	if err != nil || got != blockedCheck("missing_interpreter") {
		t.Fatalf("missing interpreter: %+v (%v)", got, err)
	}
}
