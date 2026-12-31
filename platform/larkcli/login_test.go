package larkcli

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConsolePermissionFilters(t *testing.T) {
	const base = "https://open.feishu.cn/app/cli_1/auth"
	for _, tc := range []struct{ query, scopes, tokenType string }{
		{"q=im%3Amessage.send_as_user,im%3Achat%3Aread&token_type=user&other=extra#fragment", "im:message.send_as_user,im:chat:read", "user"},
		{"q=approval:task:write&token_type=tenant", "approval:task:write", "tenant"},
		{"q=im%26injected%3Dvalue&token_type=user", "", "user"},
		{"q=im:chat:read&token_type=admin", "im:chat:read", ""},
		{"q=valid&q=invalid%2Fpath&token_type=user&token_type=tenant", "", ""},
		{"q=im%0Achat&token_type=tenant%20", "", ""},
	} {
		body, _ := json.Marshal(map[string]any{"error": map[string]string{"console_url": base + "?" + tc.query}})
		detail := loginError(body, nil, noLink).(*LoginError)
		u, err := url.Parse(detail.ConsoleURL)
		if err != nil || u.Query().Get("q") != tc.scopes || u.Query().Get("token_type") != tc.tokenType ||
			u.Query().Has("other") || u.Fragment != "" || !strings.HasPrefix(detail.ConsoleURL, base) {
			t.Errorf("query %q produced %q", tc.query, detail.ConsoleURL)
		}
	}
}

func TestLoginDeviceFlow(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-lark")
	const script = `#!/bin/sh
[ "$*" = "auth login --profile team --scope ` + coreScopes + ` --no-wait --json" ] || exit 1
[ "$LARKSUITE_CLI_CONFIG_DIR" = "$EXPECTED_DIR" ] || exit 2
[ -z "$LARK_CLI_CONFIG_DIR$LARKSUITE_CLI_PROFILE$LARKSUITE_CLI_USER_ACCESS_TOKEN" ] || exit 4
[ "$LARKSUITE_CLI_NO_UPDATE_NOTIFIER:$LARKSUITE_CLI_NO_SKILLS_NOTIFIER" = "1:1" ] || exit 5
[ -z "$CC_STAND_TOKEN" ] || exit 3
printf '{"device_code":"internal","expires_in":240,"verification_uri_complete":"%s"}\n' "$TEST_URL"
printf '{"event":"done"}\n'
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_LARK_CLI_BIN", bin)
	t.Setenv("CC_STAND_TOKEN", "private")
	t.Setenv("LARK_CLI_CONFIG_DIR", "legacy")
	t.Setenv("LARKSUITE_CLI_CONFIG_DIR", "unrelated")
	t.Setenv("LARKSUITE_CLI_PROFILE", "other")
	t.Setenv("LARKSUITE_CLI_USER_ACCESS_TOKEN", "discard")
	t.Setenv("EXPECTED_DIR", dir)
	a := NewInstance("team", dir, "")
	for _, tc := range []struct {
		url   string
		valid bool
	}{
		{"https://accounts.feishu.cn/device?user_code=fixture", true},
		{"https://accounts.larksuite.com/device", true},
		{"https://accounts.feishu.cn.invalid/device", false},
		{"http://accounts.feishu.cn/device", false},
		{"https://other@accounts.feishu.cn/device", false},
		{"file:///tmp/test", false},
	} {
		t.Setenv("TEST_URL", tc.url)
		d, err := a.StartLogin(t.Context(), LoginScopes(false, false))
		if (err == nil) != tc.valid || (d.URL == tc.url) != tc.valid {
			t.Fatalf("%s: %v", tc.url, err)
		}

	}
}

func TestParentReadScopes(t *testing.T) {
	for _, tc := range []struct{ required, parent string }{
		{"im:message:readonly", "im:message"},
		{"im:chat:read", "im:chat:readonly"},
		{"im:chat:read", "im:chat"},
		{"contact:user.base:readonly", "contact:contact:readonly"},
		{"contact:user.base:readonly", "contact:contact"},
	} {
		if !hasScope([]string{tc.parent}, tc.required) || hasScope([]string{tc.required}, tc.parent) {
			t.Errorf("expected %s to cover %s in one direction only", tc.parent, tc.required)
		}
	}
	granted := []string{"im:message", "im:chat", "contact:contact"}
	for _, scope := range []string{"im:message.send_as_user", "im:resource", "im:message.group_msg:get_as_user", "im:message.p2p_msg:get_as_user", "im:chat.members:read", "contact:user:search"} {
		if hasScope(granted, scope) {
			t.Errorf("unexpected grant for %s", scope)
		}
	}
}

func loginFixture(t *testing.T, grant string, app json.RawMessage) (*Adapter, string) {
	t.Helper()
	dir := t.TempDir()
	bin, err := filepath.Abs("testdata/lark.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_FIXTURE", dir)
	profiles, err := json.Marshal([]map[string]any{{
		"name": "sample", "appId": "cli_fixture", "scope": grant, "appScopes": app,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "profiles.json"), profiles, 0600); err != nil {
		t.Fatal(err)
	}
	return NewInstance("sample", dir, bin), dir
}

func TestSampleIdentity(t *testing.T) {
	const scopes = "im:message im:chat:read im:message.group_msg:get_as_user im:message.p2p_msg:get_as_user"
	if missing := missingReadScopes(strings.Fields(scopes)); len(missing) != 0 {
		t.Fatal(missing)
	}
	a, _ := loginFixture(t, scopes, nil)
	self, err := a.Identity(t.Context(), "sample")
	if err != nil || self == nil || self.OpenID != "ou_self" || self.Workspace != "sample" {
		t.Fatal(self, err)
	}
	missing, err := a.VerifyLogin(t.Context(), readScopes+" im:message.send_as_user", "cli_fixture", "ou_self")
	if err != nil || len(missing) != 1 || missing[0] != "im:message.send_as_user" {
		t.Fatal(missing, err)
	}
}

func TestStartLoginScopeSelection(t *testing.T) {
	requested := LoginScopes(true, true)
	parent := strings.Replace(requested, "im:message:readonly", "im:message", 1)
	for _, tc := range []struct{ name, app, grant, want string }{
		{"enabled parents", `{"tokenType":"user","userScopes":["im:message","im:message.send_as_user","im:chat","im:chat:readonly","contact:contact"]}`, "",
			strings.NewReplacer("im:chat:read", "im:chat:readonly", "contact:user.base:readonly", "contact:contact").Replace(parent)},
		{"read only app", `{"tokenType":"user","userScopes":["im:message"]}`, "", strings.Replace(parent, " im:message.send_as_user", "", 1)},
		{"exact read", `{"userScopes":["im:message:readonly","im:message","im:message.send_as_user"]}`, "im:message", requested + " im:message"},
		{"review media without dropping existing grants", `{"tokenType":"user","userScopes":["im:message","im:message.send_as_user"]}`, "im:message im:message.send_as_user other:kept", parent + " other:kept"},
		{"legacy catalog", `{"scopes":["im:message"]}`, "", parent},
		{"empty catalog with stored grant", `{"userScopes":[]}`, "im:message", parent},
		{"stored grant", "null", "im:message", parent},
		{"no evidence", "null", "", requested},
		{"tenant only", `{"tokenType":"tenant","scopes":["im:message"]}`, "", requested},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, dir := loginFixture(t, tc.grant, json.RawMessage(tc.app))
			if _, err := a.StartLogin(t.Context(), requested); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(dir, "lark.log"))
			want := "auth login --profile sample --scope " + tc.want + " --no-wait --json\n"
			if err != nil || !strings.HasSuffix(string(got), want) {
				t.Fatalf("got %s, want %s: %v", got, want, err)
			}
		})
	}
}

func TestMediaGrantRequiresUserConsent(t *testing.T) {
	grant := readScopes + " im:message.send_as_user other:kept"
	a, dir := loginFixture(t, grant, json.RawMessage(`{"tokenType":"user","userScopes":["im:message.send_as_user","im:resource"]}`))
	device, err := a.StartSendLogin(t.Context(), "cli_fixture")
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(filepath.Join(dir, "lark.log"))
	if err != nil || !strings.Contains(string(log), "--scope im:message.send_as_user im:resource "+readScopes+" other:kept --no-wait") {
		t.Fatal(string(log), err)
	}
	// The fixture's pinned status still lacks media even after a successful
	// device flow. The app catalog and the login receipt cannot establish it.
	missing, err := a.FinishLogin(t.Context(), device, DeliveryScopes, "cli_fixture")
	if err != nil || len(missing) != 1 || missing[0] != "im:resource" {
		t.Fatal(missing, err)
	}
}
