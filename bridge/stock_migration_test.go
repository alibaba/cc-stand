package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// 双组织 fake dws：主组织 corp-primary（淘宝闪购），次组织 corp-external。
// 单聊探测固定失败（不可判定）：启动期解析保持空 profile 不动，把这些订阅
// 留给本文件测试的存量固化流程。
func writeStockMigrationFakeDWS(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"chat message list-direct"*)
    echo 'probe unavailable' >&2
    exit 1
    ;;
  *)
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","corpName":"淘宝闪购","status":"active"},{"corpId":"corp-external","corpName":"外部公司","status":"active"}]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func newStockMigrationServer(t *testing.T, subs ...dingconfig.SubscriptionConfig) (*Server, *dingconfig.Config) {
	t.Helper()
	dir := t.TempDir()
	bin := writeStockMigrationFakeDWS(t, dir)
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	cfg.Subscriptions = subs
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, engine)
	return server, cfg
}

func blankDirectSubscription(id, name string) dingconfig.SubscriptionConfig {
	return dingconfig.SubscriptionConfig{
		ID:       id,
		Name:     name,
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "user", Target: "user-1", TargetOpenID: "open-1"},
	}
}

// 无摄取证据的存量空 profile 单聊：预览默认钉当前主组织，未确认不落盘；
// 一键确认后走窄增量改绑，保 ID。
func TestStockMigrationDefaultPinsPrimaryAfterConfirm(t *testing.T) {
	sub := blankDirectSubscription("sub-stock-default", "老同事")
	server, cfg := newStockMigrationServer(t, sub)

	liveID := cfg.Subscriptions[0].ID

	summary := server.runUnifiedSubscriptionRepair(context.Background(), nil, false)
	preview := summary.StockMigration
	if preview == nil || len(preview.Entries) != 1 {
		t.Fatalf("preview = %#v, want one default entry", preview)
	}
	entry := preview.Entries[0]
	if entry.Profile != "corp-primary" || entry.Basis != StockMigrationBasisDefault {
		t.Fatalf("entry = %#v, want default pin to corp-primary", entry)
	}
	if entry.Organization != "淘宝闪购" {
		t.Fatalf("organization = %q, want 淘宝闪购", entry.Organization)
	}
	// 未确认：配置保持空 profile。
	if got := cfg.Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("profile before confirm = %q, want blank", got)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/dws/stock-migration/confirm", bytes.NewReader([]byte("{}")))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var response StockMigrationConfirmResponse
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if len(response.Confirmed) != 1 || len(response.Skipped) != 0 {
		t.Fatalf("confirm response = %#v", response)
	}
	if got := cfg.Subscriptions[0]; got.Source.Profile != "corp-primary" || got.ID != liveID {
		t.Fatalf("subscription after confirm = %#v, want explicit profile with unchanged ID", got)
	}
}

// 摄取记录表明次组织供数：预览按证据钉次组织。
func TestStockMigrationEvidencePinsSecondary(t *testing.T) {
	sub := blankDirectSubscription("sub-stock-evidence", "外部同事")
	server, cfg := newStockMigrationServer(t, sub)
	liveID := cfg.Subscriptions[0].ID
	if _, err := server.engine.store.PersistMessages(liveID, []platformapi.Message{
		{ID: "m-1", Profile: "corp-external", CreateTimeUnixMilli: 1},
		{ID: "m-2", Profile: "corp-external", CreateTimeUnixMilli: 2},
		{ID: "m-3", Profile: "", CreateTimeUnixMilli: 3},
	}, 3); err != nil {
		t.Fatal(err)
	}

	summary := server.runUnifiedSubscriptionRepair(context.Background(), nil, false)
	preview := summary.StockMigration
	if preview == nil || len(preview.Entries) != 1 {
		t.Fatalf("preview = %#v, want one evidence entry", preview)
	}
	entry := preview.Entries[0]
	if entry.Profile != "corp-external" || entry.Basis != StockMigrationBasisEvidence {
		t.Fatalf("entry = %#v, want evidence pin to corp-external", entry)
	}
	if !strings.Contains(entry.Evidence, "2 条已摄取消息") {
		t.Fatalf("evidence = %q, want message count summary", entry.Evidence)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/dws/stock-migration/confirm", bytes.NewReader([]byte("{}")))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "corp-external" {
		t.Fatalf("profile after confirm = %q, want corp-external", got)
	}
}

// 证据冲突（多个组织都曾供数）：歧义并入一键——折入默认主组织条目，
// 不再进手动清单；确认/一键落盘后钉主组织。
func TestStockMigrationConflictingEvidenceFoldsIntoDefault(t *testing.T) {
	sub := blankDirectSubscription("sub-stock-conflict", "冲突同事")
	server, cfg := newStockMigrationServer(t, sub)
	liveID := cfg.Subscriptions[0].ID
	if _, err := server.engine.store.PersistMessages(liveID, []platformapi.Message{
		{ID: "m-1", Profile: "corp-primary", CreateTimeUnixMilli: 1},
		{ID: "m-2", Profile: "corp-external", CreateTimeUnixMilli: 2},
	}, 2); err != nil {
		t.Fatal(err)
	}

	summary := server.runUnifiedSubscriptionRepair(context.Background(), nil, false)
	preview := summary.StockMigration
	if preview == nil || len(preview.Entries) != 1 {
		t.Fatalf("entries = %#v, want the conflicting sub folded into a default entry", preview)
	}
	entry := preview.Entries[0]
	if entry.Profile != "corp-primary" || entry.Basis != StockMigrationBasisDefault {
		t.Fatalf("entry = %#v, want default-org fold to corp-primary", entry)
	}
	if !strings.Contains(entry.Evidence, "证据冲突") {
		t.Fatalf("evidence = %q, want the conflict spelled out", entry.Evidence)
	}
	if len(preview.Manual) != 0 || len(summary.ManualRequired) != 0 {
		t.Fatalf("manual = %#v manual_required = %#v, want none once conflict folds into the one-click list", preview.Manual, summary.ManualRequired)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/dws/stock-migration/confirm", bytes.NewReader([]byte("{}")))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := cfg.Subscriptions[0]; got.Source.Profile != "corp-primary" || got.ID != liveID {
		t.Fatalf("subscription after confirm = %#v, want primary pinned with unchanged ID", got)
	}
}

// 未确认不落盘：只生成预览（含暂存）时配置与磁盘均不变。
func TestStockMigrationUnconfirmedDoesNotPersist(t *testing.T) {
	sub := blankDirectSubscription("sub-stock-unconfirmed", "未确认同事")
	server, cfg := newStockMigrationServer(t, sub)

	summary := server.runUnifiedSubscriptionRepair(context.Background(), nil, false)
	if summary.StockMigration == nil || len(summary.StockMigration.Entries) != 1 {
		t.Fatalf("preview = %#v, want one entry", summary.StockMigration)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("runtime profile without confirm = %q, want blank", got)
	}
	configPath := filepath.Join(cfg.Runtime.DataDir, "config.yaml")
	if data, err := os.ReadFile(configPath); err == nil && strings.Contains(string(data), "corp-primary") {
		t.Fatalf("config file should not contain pinned profile before confirm:\n%s", data)
	}
}

// 确认后三角消失：确认固化立即从 /api/dws/status 的 issue 集合移除。
func TestStockMigrationConfirmClearsTriangle(t *testing.T) {
	sub := blankDirectSubscription("sub-stock-triangle", "三角同事")
	server, cfg := newStockMigrationServer(t, sub)
	liveID := cfg.Subscriptions[0].ID

	// 模拟统一修复一轮落下占位 issue（警示三角）。
	report, err := server.engine.RunProfileRepair(context.Background(), ProfileRepairTriggerUnified)
	if err != nil {
		t.Fatal(err)
	}
	server.finishProfileRepair(report, nil)
	server.repairMu.Lock()
	hasTriangle := false
	for _, issue := range server.repairIssues {
		if issue.SubscriptionID == liveID {
			hasTriangle = true
		}
	}
	server.repairMu.Unlock()
	if !hasTriangle {
		t.Fatalf("unified repair should leave a pending issue for the blank direct sub; issues = %#v", server.repairIssues)
	}
	// 未决项经预览覆盖，不应重复进 manual_required。
	summary := server.runUnifiedSubscriptionRepair(context.Background(), nil, false)
	if len(summary.ManualRequired) != 0 {
		t.Fatalf("manual_required = %#v, want deferred sub covered by preview instead", summary.ManualRequired)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/dws/stock-migration/confirm", bytes.NewReader([]byte("{}")))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm status = %d, body = %s", rec.Code, rec.Body.String())
	}
	server.repairMu.Lock()
	for _, issue := range server.repairIssues {
		if issue.SubscriptionID == liveID {
			server.repairMu.Unlock()
			t.Fatalf("triangle should disappear after confirm; issues = %#v", server.repairIssues)
		}
	}
	server.repairMu.Unlock()
	if got := cfg.Subscriptions[0].Source.Profile; got != "corp-primary" {
		t.Fatalf("profile after confirm = %q, want corp-primary", got)
	}
}

// unified 触发器：空 profile 单聊不再静默钉（配置不变、占位未决）；
// 无预览直接确认 400。
func TestStockMigrationUnifiedTriggerDefersDirectSubs(t *testing.T) {
	sub := blankDirectSubscription("sub-stock-defer", "延迟同事")
	server, cfg := newStockMigrationServer(t, sub)

	report, err := server.engine.RunProfileRepair(context.Background(), ProfileRepairTriggerUnified)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Unresolved) != 1 || len(report.Repaired) != 0 {
		t.Fatalf("report = %#v, want the blank direct deferred (unresolved, not repaired)", report)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("unified trigger must not pin silently, profile = %q", got)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/dws/stock-migration/confirm", bytes.NewReader([]byte("{}")))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("confirm without preview = %d, want 400; body = %s", rec.Code, rec.Body.String())
	}
}

// 一键到底：runUnifiedSubscriptionRepair(oneClick=true) 直接把固化预览落盘，
// 不再需要独立的确认步骤；预览被消费后再确认返回 400。
func TestStockMigrationOneClickPersistsDirectly(t *testing.T) {
	sub := blankDirectSubscription("sub-stock-oneclick", "一键同事")
	server, cfg := newStockMigrationServer(t, sub)
	liveID := cfg.Subscriptions[0].ID

	summary := server.runUnifiedSubscriptionRepair(context.Background(), nil, true)
	if summary.OrgBound != 1 {
		t.Fatalf("org_bound = %d, want the one-click persist counted", summary.OrgBound)
	}
	if got := cfg.Subscriptions[0]; got.Source.Profile != "corp-primary" || got.ID != liveID {
		t.Fatalf("subscription after one-click = %#v, want primary pinned with unchanged ID", got)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/dws/stock-migration/confirm", bytes.NewReader([]byte("{}")))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("confirm after one-click = %d, want 400 (preview consumed); body = %s", rec.Code, rec.Body.String())
	}
}

// 修复前态两分类计数：空 profile 订阅按摄取证据拆「可直接确定 / 归入默认
// 组织」（单聊与群都计入），跨组织未开通为隔离中的订阅数；显式订阅不出现。
func TestRepairPreviewCountsTwoCategories(t *testing.T) {
	blankDirect := blankDirectSubscription("sub-preview-blank", "空白同事")
	blankWithEvidence := blankDirectSubscription("sub-preview-evidence", "证据同事")
	blankGroup := dingconfig.SubscriptionConfig{
		ID: "sub-preview-group", Name: "空白群", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-group"},
	}
	explicit := dingconfig.SubscriptionConfig{
		ID: "sub-preview-explicit", Name: "已绑定", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "user", Target: "user-2", Profile: "corp-external"},
	}
	server, cfg := newStockMigrationServer(t, blankDirect, blankWithEvidence, blankGroup, explicit)

	evidenceID := cfg.Subscriptions[1].ID
	if _, err := server.engine.store.PersistMessages(evidenceID, []platformapi.Message{
		{ID: "m-1", Profile: "corp-external", CreateTimeUnixMilli: 1},
	}, 1); err != nil {
		t.Fatal(err)
	}
	explicitID := cfg.Subscriptions[3].ID
	if err := server.engine.store.NoteSubscriptionIngestIssue(explicitID, SubscriptionIngestIssue{
		Kind:        SubscriptionIngestIssueCrossOrgUnauthorized,
		Profile:     "corp-external",
		Message:     "跨组织未授权",
		FirstSeenAt: time.Now().Add(-time.Minute),
		LastSeenAt:  time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	counts := server.repairPreviewCounts()
	want := RepairPreviewCounts{OrgUnclearTotal: 3, OrgUnclearResolvable: 1, OrgUnclearDefault: 2, CrossOrgUnauthorized: 1}
	if counts != want {
		t.Fatalf("counts = %#v, want %#v", counts, want)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/dws/repair-preview", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("repair-preview status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got RepairPreviewCounts
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("endpoint counts = %#v, want %#v", got, want)
	}
	// 只读：计数不落盘任何改动。
	if profile := cfg.Subscriptions[0].Source.Profile; profile != "" {
		t.Fatalf("preview counts must be read-only, profile = %q", profile)
	}
}
