package bridge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

func writeCategoryTestDWS(t *testing.T, dir, categoryListScript string) string {
	t.Helper()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> '%s'
case "$*" in
  "profile list --format json") echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","corpName":"主组织","status":"active"}]}' ;;
  "chat category list --format json --profile corp-primary") %s ;;
  "chat category list-conversations --category-id 11 --format json --profile corp-primary") echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-1"}]}}' ;;
  "chat category list-conversations --category-id 22 --format json --profile corp-primary") echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-1"}]}}' ;;
  "chat category list-conversations --category-id 33 --format json --profile corp-primary") echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-2"}]}}' ;;
  "chat category list-conversations --category-id 44 --format json --profile corp-primary") echo '{"success":true,"result":{"conversations":[]}}' ;;
  "chat list-top-conversations --limit 1000 --format json --profile corp-primary") echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-pin"}]}}' ;;
  *) echo "unexpected args: $*" >&2; exit 1 ;;
esac
`, calls, categoryListScript)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func newCategoryTestServer(t *testing.T, bin string) (*Server, *dingconfig.Config, map[string]string) {
	t.Helper()
	dir := filepath.Dir(bin)
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: map[string]any{"dws_bin": bin},
	}
	groupSource := dingconfig.SourceConfig{Type: "group", Target: "cid-1", Profile: "corp-primary"}
	directSource := dingconfig.SourceConfig{Type: "user", Target: "peer-2", ConversationID: "cid-2", Profile: "corp-primary"}
	missingSource := dingconfig.SourceConfig{Type: "group", Target: "cid-missing", Profile: "corp-primary"}
	pinnedSource := dingconfig.SourceConfig{Type: "group", Target: "cid-pin", Profile: "corp-primary"}
	directDefaultSource := dingconfig.SourceConfig{Type: "user", Target: "peer-9", ConversationID: "cid-9", Profile: "corp-primary"}
	ids := map[string]string{
		"group":          deriveSubscriptionID(groupSource),
		"direct":         deriveSubscriptionID(directSource),
		"missing":        deriveSubscriptionID(missingSource),
		"pinned":         deriveSubscriptionID(pinnedSource),
		"direct_default": deriveSubscriptionID(directDefaultSource),
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{ID: ids["group"], Name: "群一", Platform: "dingtalkdws", Source: groupSource},
		{ID: ids["direct"], Name: "单聊一", Platform: "dingtalkdws", Source: directSource},
		{ID: ids["missing"], Name: "默认群聊", Platform: "dingtalkdws", Source: missingSource},
		{ID: ids["pinned"], Name: "置顶群", Platform: "dingtalkdws", Source: pinnedSource},
		{ID: ids["direct_default"], Name: "默认单聊", Platform: "dingtalkdws", Source: directDefaultSource},
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	return server, cfg, ids
}

func getSubscriptionCategories(t *testing.T, server *Server, query string) (*httptest.ResponseRecorder, SubscriptionCategoriesResponse) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/dws/subscription-categories"+query, nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	var response SubscriptionCategoriesResponse
	if rec.Code == http.StatusOK {
		if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
			t.Fatalf("decode response: %v (%s)", err, rec.Body.String())
		}
	}
	return rec, response
}

func TestSubscriptionCategoriesEndpointMapsSubscriptionsToDingtalkGroups(t *testing.T) {
	dir := t.TempDir()
	bin := writeCategoryTestDWS(t, dir, `echo '{"success":true,"result":{"categories":[{"categoryId":11,"title":"运维"},{"categoryId":22,"title":"运维"},{"categoryId":33,"title":"团队"},{"categoryId":44,"title":"空分组"}]}}'`)
	server, _, ids := newCategoryTestServer(t, bin)

	rec, response := getSubscriptionCategories(t, server, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(response.Groups) != 7 {
		t.Fatalf("groups = %+v, want built-ins plus all custom DingTalk groups", response.Groups)
	}
	wantOrder := []string{
		"corp-primary:__pinned__",
		"corp-primary:11",
		"corp-primary:22",
		"corp-primary:33",
		"corp-primary:44",
		"corp-primary:__direct__",
		"corp-primary:__group__",
	}
	gotOrder := make([]string, 0, len(response.Groups))
	for _, group := range response.Groups {
		gotOrder = append(gotOrder, group.ID)
	}
	if fmt.Sprint(gotOrder) != fmt.Sprint(wantOrder) {
		t.Fatalf("group order = %v, want %v (置顶 → 自定义 → 单聊 → 群聊)", gotOrder, wantOrder)
	}
	byID := map[string]SubscriptionCategoryGroup{}
	for _, group := range response.Groups {
		byID[group.ID] = group
	}
	if group := byID["corp-primary:__pinned__"]; group.Title != "置顶" || group.Kind != categoryKindPinned || fmt.Sprint(group.SubscriptionIDs) != fmt.Sprintf("[%s]", ids["pinned"]) {
		t.Fatalf("pinned group = %+v, want pinned subscription %s", group, ids["pinned"])
	}
	// 重名分组必须按 categoryId 区分：cid-1 同时命中两个「运维」。
	for _, id := range []string{"corp-primary:11", "corp-primary:22"} {
		group, ok := byID[id]
		if !ok || group.Title != "运维" || group.Kind != categoryKindCustom || group.Organization != "主组织" {
			t.Fatalf("group %q = %+v", id, group)
		}
		if fmt.Sprint(group.SubscriptionIDs) != fmt.Sprintf("[%s]", ids["group"]) {
			t.Fatalf("group %q subscriptions = %v, want [%s]", id, group.SubscriptionIDs, ids["group"])
		}
	}
	if group := byID["corp-primary:33"]; fmt.Sprint(group.SubscriptionIDs) != fmt.Sprintf("[%s]", ids["direct"]) {
		t.Fatalf("team group subscriptions = %v, want [%s]", group.SubscriptionIDs, ids["direct"])
	}
	if group := byID["corp-primary:44"]; len(group.SubscriptionIDs) != 0 || group.Title != "空分组" {
		t.Fatalf("empty custom group = %+v, want empty group kept for display", group)
	}
	if group := byID["corp-primary:__direct__"]; group.Title != "单聊" || group.Kind != categoryKindDirect || fmt.Sprint(group.SubscriptionIDs) != fmt.Sprintf("[%s]", ids["direct_default"]) {
		t.Fatalf("direct group = %+v, want default single chat %s", group, ids["direct_default"])
	}
	if group := byID["corp-primary:__group__"]; group.Title != "群聊" || group.Kind != categoryKindGroup || fmt.Sprint(group.SubscriptionIDs) != fmt.Sprintf("[%s]", ids["missing"]) {
		t.Fatalf("group group = %+v, want default group chat %s", group, ids["missing"])
	}
	if len(response.UngroupedSubscriptionIDs) != 0 {
		t.Fatalf("ungrouped = %v, want empty once built-in groups cover DWS subscriptions", response.UngroupedSubscriptionIDs)
	}
	if response.Stale || response.Warning != "" || response.SyncedAt.IsZero() {
		t.Fatalf("response metadata = %+v", response)
	}
}

func TestSubscriptionCategoriesCacheRefreshAndStaleFallback(t *testing.T) {
	dir := t.TempDir()
	bin := writeCategoryTestDWS(t, dir, `echo '{"success":true,"result":{"categories":[{"categoryId":11,"title":"运维"}]}}'`)
	server, _, _ := newCategoryTestServer(t, bin)
	calls := filepath.Join(dir, "calls")

	rec, first := getSubscriptionCategories(t, server, "")
	if rec.Code != http.StatusOK || first.Stale {
		t.Fatalf("first response status=%d body=%s", rec.Code, rec.Body.String())
	}
	// 缓存命中不访问 DWS。
	before, _ := os.ReadFile(calls)
	rec, second := getSubscriptionCategories(t, server, "")
	if rec.Code != http.StatusOK || len(second.Groups) != 4 || second.Stale {
		t.Fatalf("cached response = %+v", second)
	}
	after, _ := os.ReadFile(calls)
	if string(before) != string(after) {
		t.Fatalf("cache hit issued extra DWS calls:\n%s", string(after))
	}

	// 刷新请求重新读取 DWS：categories list 失败时返回上次结果并标记 stale。
	writeCategoryTestDWS(t, dir, `echo '{"success":false,"errorMsg":"denied"}'`)
	rec, refreshed := getSubscriptionCategories(t, server, "?refresh=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("stale refresh status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !refreshed.Stale || refreshed.Warning == "" || len(refreshed.Groups) != 4 {
		t.Fatalf("stale response = %+v, want previous groups with warning", refreshed)
	}
	foundCustom := false
	for _, group := range refreshed.Groups {
		if group.Kind == categoryKindCustom && group.Title == "运维" {
			foundCustom = true
		}
	}
	if !foundCustom {
		t.Fatalf("stale groups = %+v, want previous custom group", refreshed.Groups)
	}
}

func TestSubscriptionCategoriesEndpointFailsWithoutCache(t *testing.T) {
	dir := t.TempDir()
	bin := writeCategoryTestDWS(t, dir, `echo '{"success":false,"errorMsg":"denied"}'`)
	server, _, _ := newCategoryTestServer(t, bin)

	rec, _ := getSubscriptionCategories(t, server, "")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "读取钉钉会话分组失败") {
		t.Fatalf("body = %s, want actionable error", rec.Body.String())
	}
}
