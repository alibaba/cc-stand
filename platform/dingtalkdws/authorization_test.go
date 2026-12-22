package dingtalkdws

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedProfilesExposeExactAccountsWithoutSensitiveFields(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
printf '%s\n' '{"success":true,"primaryProfile":"corp-a:user-a","currentProfile":"corp-b:user-b","profiles":[{"profile":"corp-a:user-a","corpId":"corp-a","corpName":"主组织","userId":"user-a","userName":"甲账号","status":"active","isPrimary":true,"clientId":"must-not-leak","token":"must-not-leak"},{"profile":"corp-b:user-b","corpId":"corp-b","corpName":"协作组织","userId":"user-b","userName":"乙账号","status":"expired","isCurrent":true}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	profiles, err := New(map[string]any{"dws_bin": bin}).ManagedProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 2 || profiles[0].Selector != "corp-a:user-a" || profiles[0].Organization != "主组织" || profiles[0].Account != "甲账号" || !profiles[0].Primary || !profiles[0].Exact || !profiles[0].Deletable {
		t.Fatalf("profiles = %#v", profiles)
	}
	if profiles[1].Status != "expired" || !profiles[1].Current {
		t.Fatalf("secondary profile = %#v", profiles[1])
	}
	encoded, err := json.Marshal(profiles)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"must-not-leak", "clientId", "token"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("managed profiles leaked %q: %s", secret, encoded)
		}
	}
}

func TestManagedProfilesSingleActiveWithoutPrimaryProfileIsPrimary(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
printf '%s\n' '{"success":true,"currentProfile":"corp-a:user-a","profiles":[{"profile":"corp-a:user-a","corpId":"corp-a","corpName":"阿里巴巴","userId":"user-a","userName":"甲账号","status":"active","isPrimary":false,"isCurrent":true,"isOrgCurrent":true}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	profiles, err := New(map[string]any{"dws_bin": bin}).ManagedProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 1 || !profiles[0].Primary || !profiles[0].Exact || !profiles[0].Current {
		t.Fatalf("profiles = %#v", profiles)
	}
}

func TestParseAuthorizationPlanPreservesConfirmationMetadata(t *testing.T) {
	plan, err := parseAuthorizationPlan([]byte(`{
  "success": true,
  "data": {
    "allGranted": false,
    "items": [
      {
        "scope": "chat.message:send",
        "productCode": "chat",
        "productName": "群聊",
        "displayName": "发送群消息",
        "riskLevel": "medium",
        "currentStatus": "not_granted",
        "grantable": true
      },
      {
        "scope": "contact.user:read",
        "productCode": "contact",
        "productName": "通讯录",
        "displayName": "读取联系人",
        "riskLevel": "high",
        "currentStatus": "denied",
        "grantable": false
      }
    ],
    "selectedScopes": ["chat.message:send"],
    "skippedScopes": ["contact.user:read"],
    "pendingScopes": []
  }
}`))
	if err != nil {
		t.Fatal(err)
	}
	if plan.AllGranted || len(plan.Items) != 2 || len(plan.SelectedScopes) != 1 {
		t.Fatalf("plan = %#v", plan)
	}
	item := plan.Items[0]
	if item.Scope != "chat.message:send" || item.ProductName != "群聊" || item.RiskLevel != "medium" ||
		item.PlanStatus != "selected" || item.GrantType != AuthorizationGrantTypePermanent || !item.Grantable {
		t.Fatalf("selected item = %#v", item)
	}
	if plan.Items[1].PlanStatus != "skipped" || plan.Items[1].Grantable {
		t.Fatalf("skipped item = %#v", plan.Items[1])
	}
}

func TestParseAuthorizationPlanRejectsGenericDryRunPreview(t *testing.T) {
	_, err := parseAuthorizationPlan([]byte(`{"dry_run":true,"note":"execution skipped by --dry-run","request":{"params":{"name":"pat.batch_plan"}}}`))
	if !errors.Is(err, ErrAuthorizationPlanUnavailable) {
		t.Fatalf("error = %v, want ErrAuthorizationPlanUnavailable", err)
	}
}

func TestActiveProfilesUseDiscoveredNamesAndExcludeInactiveConfiguredSelectors(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  "profile list --format json") printf '%s\n' '{"success":true,"primaryProfile":"corp-a","currentProfile":"corp-b","profiles":[{"corpId":"corp-a","corpName":"示例集团","status":"active"},{"corpId":"corp-b","corpName":"外部协作组织","status":"active"},{"corpId":"corp-expired","corpName":"已失效组织","status":"expired"}]}' ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	profiles, err := New(map[string]any{
		"dws_bin":  bin,
		"profiles": []any{"corp-configured", "corp-expired"},
	}).ActiveProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 2 {
		t.Fatalf("profiles = %#v", profiles)
	}
	if profiles[0].Selector != "corp-a" || profiles[0].Profile != "" || profiles[0].Organization != "示例集团" || !profiles[0].Primary || profiles[0].Current {
		t.Fatalf("primary profile = %#v", profiles[0])
	}
	if profiles[1].Selector != "corp-b" || profiles[1].Profile != "corp-b" || profiles[1].Organization != "外部协作组织" || profiles[1].Primary || !profiles[1].Current {
		t.Fatalf("secondary profile = %#v", profiles[1])
	}
}

func TestActiveProfilesNormalizeCurrentSelector(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dws")
	script := `#!/bin/sh
printf '%s\n' '{"success":true,"primaryProfile":"corp-a:user-a","currentProfile":"corp-b:user-b","profiles":[{"corpId":"corp-a","corpName":"主组织","status":"active"},{"corpId":"corp-b","corpName":"当前组织","status":"active"}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	profiles, err := New(map[string]any{"dws_bin": bin}).ActiveProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 2 || profiles[0].Current || !profiles[1].Current {
		t.Fatalf("profiles = %#v", profiles)
	}
}

func TestActiveProfilesDoNotPresentCorpIDAsOrganizationName(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dws")
	script := `#!/bin/sh
printf '%s\n' '{"success":true,"primaryProfile":"corp-a","profiles":[{"corpId":"corp-a","status":"active"}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	profiles, err := New(map[string]any{"dws_bin": bin}).ActiveProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 1 || profiles[0].Organization != "组织名称不可用" || profiles[0].Organization == profiles[0].Selector {
		t.Fatalf("profiles = %#v", profiles)
	}
}

func TestBusinessCommandExitFourReturnsSanitizedActionableAuthorizationError(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
printf '%s\n' '{"success":false,"code":"PAT_HIGH_RISK_NO_PERMISSION","data":{"requiredScopes":["chat.message:send"],"productName":"群聊","displayName":"发送群消息","riskLevel":"high","uri":"https://example.test/auth?userCode=SAFE-CODE","clientSecret":"must-not-leak","token":"must-not-leak","cookie":"must-not-leak","privateMessage":"must-not-leak"}}' >&2
exit 4
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	_, err := adapter.SearchPeople(context.Background(), "tester", 1)
	var authErr *AuthorizationError
	if !errors.As(err, &authErr) {
		t.Fatalf("error = %T %v, want AuthorizationError", err, err)
	}
	if authErr.Code != "PAT_HIGH_RISK_NO_PERMISSION" || len(authErr.RequiredScopes) != 1 || authErr.RequiredScopes[0] != "chat.message:send" {
		t.Fatalf("authorization error = %#v", authErr)
	}
	if !strings.Contains(err.Error(), "全局设置「DWS 可用性」") || !strings.Contains(err.Error(), "chat.message:send") {
		t.Fatalf("actionable error = %q", err.Error())
	}
	for _, secret := range []string{"must-not-leak", "SAFE-CODE", "clientSecret", "privateMessage"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaked %q: %s", secret, err)
		}
	}
	if authErr.AuthorizationURL == "" {
		t.Fatal("authorization URL should remain available to the explicit authorization endpoint")
	}
}

func TestGrantAuthorizationUsesConfirmedPermanentScopeList(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(calls) + "\necho '{\"success\":true,\"data\":{\"grantedScopes\":[\"chat.message:send\"]}}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	result, err := adapter.GrantAuthorization(context.Background(), "corp-a", []string{"chat.message:send"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "completed" {
		t.Fatalf("result = %#v", result)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	want := "pat chmod chat.message:send --grant-type permanent --yes --format json --profile corp-a"
	if strings.TrimSpace(string(data)) != want {
		t.Fatalf("call = %q, want %q", strings.TrimSpace(string(data)), want)
	}
}

func TestGrantRecommendedAuthorizationUsesExactProfileWithoutDetection(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(calls) + "\necho '{\"success\":true}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	result, err := New(map[string]any{"dws_bin": bin}).GrantRecommendedAuthorization(context.Background(), "corp-a:user-a")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "completed" {
		t.Fatalf("result = %#v", result)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	want := "pat chmod --recommend --grant-type permanent --yes --format json --profile corp-a:user-a"
	if got := strings.TrimSpace(string(data)); got != want || strings.Contains(got, "--dry-run") {
		t.Fatalf("call = %q, want %q", got, want)
	}
}

func TestDeleteProfileRechecksExactAccountBeforeLogout(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(calls) + `
case "$*" in
  "profile list --format json") echo '{"success":true,"primaryProfile":"corp-a:user-a","profiles":[{"profile":"corp-a:user-a","corpId":"corp-a","corpName":"主组织","userId":"user-a","userName":"甲账号","status":"active","isPrimary":true}]}' ;;
  "auth logout --yes --format json --profile corp-a:user-a") echo '{"success":true}' ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	if err := adapter.DeleteProfile(context.Background(), "corp-a:user-a"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if !strings.Contains(got, "profile list --format json") || !strings.Contains(got, "auth logout --yes --format json --profile corp-a:user-a") {
		t.Fatalf("calls = %s", got)
	}
	if err := adapter.DeleteProfile(context.Background(), "corp-missing:user-x"); err == nil {
		t.Fatal("stale profile deletion succeeded")
	}
}

func TestGrantAuthorizationReturnsPendingURLWithoutSensitiveFields(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
printf '%s\n' '{"success":false,"code":"PAT_BATCH_AUTH_PENDING","data":{"uri":"https://example.test/auth?userCode=SAFE-CODE","flowId":"must-not-leak","clientSecret":"must-not-leak","token":"must-not-leak"}}' >&2
exit 4
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	result, err := adapter.GrantAuthorization(context.Background(), "", []string{"chat.message:send"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "pending" || result.Code != "PAT_BATCH_AUTH_PENDING" || !strings.HasPrefix(result.AuthorizationURL, "https://example.test/") {
		t.Fatalf("result = %#v", result)
	}
	encoded := result.Message + result.Code
	for _, secret := range []string{"must-not-leak", "flowId", "clientSecret", "token"} {
		if strings.Contains(encoded, secret) {
			t.Fatalf("pending result leaked %q: %#v", secret, result)
		}
	}
}

func TestMalformedExitFourNeverFallsBackToRawStderr(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'token=must-not-leak malformed' >&2\nexit 4\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	_, err := adapter.SearchPeople(context.Background(), "tester", 1)
	if err == nil || strings.Contains(err.Error(), "must-not-leak") {
		t.Fatalf("malformed exit=4 error = %v", err)
	}
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
