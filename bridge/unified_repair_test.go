package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// newUnifiedRepairFixTestServer 构造能跑完整 /api/dws/fix 的 server：
// fake dws 满足连接检查（auth/version/get-self/cache refresh），profile list
// 返回两个「精确账号」（带 userId 的 selector），grantCase 决定跨组织授权
// 命令的行为（缺省 exit 1，确保任何计划外调用都会失败）。
//
// 返回 liveProfile 是启动规范化后「第二组织」订阅实际持有的稳定 profile
// 写法（secondary 账号用 corpId；primary 账号会被规范成空标签）。
func newUnifiedRepairFixTestServer(t *testing.T, grantCase, probeCases string, subs ...dingconfig.SubscriptionConfig) (*Server, *Engine, *Store, string) {
	t.Helper()
	profileList := `{"success":true,"primaryProfile":"corp-primary:user-1","currentProfile":"corp-primary:user-1","profiles":[{"profile":"corp-primary:user-1","corpId":"corp-primary","corpName":"主组织","userName":"me","status":"active","isPrimary":true},{"profile":"corp-second:user-2","corpId":"corp-second","corpName":"第二组织","userName":"me2","status":"active"}]}`
	return newUnifiedRepairFixTestServerWithProfileList(t, grantCase, probeCases, profileList, subs...)
}

func newUnifiedRepairFixTestServerWithProfileList(t *testing.T, grantCase, probeCases, profileList string, subs ...dingconfig.SubscriptionConfig) (*Server, *Engine, *Store, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  "auth status --format json") echo '{"authenticated":true}' ;;
  "version --format json") echo '{"version":"1.2.3"}' ;;
  "contact user get-self --format json") echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Tester","nick":"Tester","userId":"u1","openId":"o1"}}]}' ;;
  "cache refresh") echo '{"success":true}' ;;
  "profile list --format json") echo '%s' ;;
%s%s  *) echo "unexpected args: $*" >&2; exit 1 ;;
esac
`, profileList, grantCase, probeCases)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: map[string]any{"dws_bin": bin},
	}
	cfg.Subscriptions = subs
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, engine)
	liveProfile := ""
	for _, sub := range engine.Config().Subscriptions {
		if strings.TrimSpace(sub.Source.Profile) != "" {
			liveProfile = strings.TrimSpace(sub.Source.Profile)
			break
		}
	}
	return server, engine, store, liveProfile
}

func unifiedGrantSuccessCase() string {
	return `  *"chat data-auth cross-org --all --grant-type timed --ttl 24h"*)
    echo '{"success":true,"data":{"expireTime":"2026-08-29T21:00:00+08:00"}}'
    ;;
`
}

func decodeUnifiedRepair(t *testing.T, response map[string]any) UnifiedRepairSummary {
	t.Helper()
	raw, err := json.Marshal(response["unified_repair"])
	if err != nil {
		t.Fatal(err)
	}
	var summary UnifiedRepairSummary
	if err := json.Unmarshal(raw, &summary); err != nil {
		t.Fatalf("unified_repair missing or malformed: %#v (%v)", response["unified_repair"], err)
	}
	return summary
}

// TestDWSFixUnifiedRepairGrantsCrossOrgBatch：一轮统一修复 = 对存在隔离的
// 账号批量下发跨组织授权 + 结构化汇总。同一账号的两个订阅只下发一次
// （账号级全量），授权命令必须按 `--grant-type timed --ttl 24h`（fake dws
// 对其他形态 exit 1）。
func TestDWSFixUnifiedRepairGrantsCrossOrgBatch(t *testing.T) {
	directSource := dingconfig.SourceConfig{Type: "user", Target: "peer-2", Profile: "corp-second"}
	groupSource := dingconfig.SourceConfig{Type: "group", Target: "cid-ext", Profile: "corp-second"}
	server, engine, store, liveProfile := newUnifiedRepairFixTestServer(t, unifiedGrantSuccessCase(), "",
		dingconfig.SubscriptionConfig{
			ID: deriveSubscriptionID(directSource), Name: "外部单聊", Platform: "dingtalkdws", Source: directSource,
		},
		dingconfig.SubscriptionConfig{
			ID: deriveSubscriptionID(groupSource), Name: "第二组织群", Platform: "dingtalkdws", Source: groupSource,
		},
	)
	if liveProfile == "" {
		t.Fatal("secondary account subscription must keep a non-blank profile tag")
	}
	replays := &atomic.Int32{}
	engine.postGrantReplayPoll = func(context.Context) (int, error) {
		replays.Add(1)
		return 0, nil
	}
	directID := deriveSubscriptionID(directSource)
	groupID := deriveSubscriptionID(groupSource)
	noteCrossOrgIssue(t, store, directID, liveProfile)
	noteCrossOrgIssue(t, store, groupID, liveProfile)

	response := decodeFixResponse(t, postDWSFix(t, server))
	summary := decodeUnifiedRepair(t, response)

	if summary.Status != "completed" {
		t.Fatalf("status = %q, want completed", summary.Status)
	}
	if summary.Rebound != 0 || summary.ReboundPending {
		t.Fatalf("rebound = %d (pending=%v), want zero rebinds in this scenario", summary.Rebound, summary.ReboundPending)
	}
	if len(summary.CrossOrgSubmitted) != 1 {
		t.Fatalf("cross_org_submitted = %+v, want one account-level grant covering both subscriptions", summary.CrossOrgSubmitted)
	}
	entry := summary.CrossOrgSubmitted[0]
	if entry.Profile != "corp-second:user-2" || entry.Organization != "第二组织" {
		t.Fatalf("grant entry = %+v, want the exact secondary account", entry)
	}
	if entry.Status != "submitted" || entry.TTL != "24h" {
		t.Fatalf("grant entry = %+v, want submitted with ttl 24h", entry)
	}
	if entry.ExpiresAt == "" {
		t.Fatal("grant entry must carry expires_at for the 24h rollback window")
	}
	if !strings.Contains(entry.Message, "宿主") {
		t.Fatalf("grant entry message = %q, must state 已提交/待宿主确认", entry.Message)
	}
	wantResolved := []string{directID, groupID}
	if fmt.Sprint(entry.ResolvedSubscriptions) != fmt.Sprint(wantResolved) {
		t.Fatalf("resolved = %v, want %v (sorted)", entry.ResolvedSubscriptions, wantResolved)
	}
	if len(summary.CrossOrgFailed) != 0 || len(summary.ManualRequired) != 0 {
		t.Fatalf("failed=%+v manual=%+v, want none", summary.CrossOrgFailed, summary.ManualRequired)
	}
	if summary.Note == "" {
		t.Fatal("note must prompt the user to confirm in the DingTalk client")
	}
	for _, subID := range wantResolved {
		if issue, _ := store.SubscriptionIngestIssue(subID); issue.Active() {
			t.Fatalf("quarantine of %s must be lifted", subID)
		}
	}
	waitFor(t, time.Second, func() bool { return replays.Load() == 1 }, "background replay ran once")
}

// TestDWSFixUnifiedRepairGrantsSingleActiveWithoutPrimaryProfile：DWS 1.0.67
// 的 profile list 可能省略 primaryProfile 且 isPrimary=false；隔离行记录的是
// 主账号空标签，必须回退到唯一 active 账号完成授权并解除隔离。
func TestDWSFixUnifiedRepairGrantsSingleActiveWithoutPrimaryProfile(t *testing.T) {
	profileList := `{"success":true,"currentProfile":"corp-prime:user-1","profiles":[{"profile":"corp-prime:user-1","corpId":"corp-prime","corpName":"主组织","userId":"user-1","userName":"me","status":"active","isPrimary":false,"isCurrent":true,"isOrgCurrent":true}]}`
	source := dingconfig.SourceConfig{Type: "user", Target: "peer-primary"}
	subID := deriveSubscriptionID(source)
	server, engine, store, _ := newUnifiedRepairFixTestServerWithProfileList(t, unifiedGrantSuccessCase(), "", profileList,
		dingconfig.SubscriptionConfig{
			ID: subID, Name: "主账号外部单聊", Platform: "dingtalkdws", Source: source,
		},
	)
	engine.postGrantReplayPoll = func(context.Context) (int, error) { return 0, nil }
	noteCrossOrgIssue(t, store, subID, "")

	response := decodeFixResponse(t, postDWSFix(t, server))
	summary := decodeUnifiedRepair(t, response)
	if len(summary.CrossOrgSubmitted) != 1 {
		t.Fatalf("cross_org_submitted = %+v, want one grant for the single active account", summary.CrossOrgSubmitted)
	}
	if entry := summary.CrossOrgSubmitted[0]; entry.Profile != "corp-prime:user-1" || entry.Status != "submitted" {
		t.Fatalf("grant entry = %+v, want submitted for the exact primary account", entry)
	}
	if len(summary.ManualRequired) != 0 || len(summary.CrossOrgFailed) != 0 {
		t.Fatalf("manual=%+v failed=%+v, want none", summary.ManualRequired, summary.CrossOrgFailed)
	}
	if issue, _ := store.SubscriptionIngestIssue(subID); issue.Active() {
		t.Fatal("quarantine must be lifted after the grant is submitted")
	}
}

// TestDWSFixUnifiedRepairReboundsBlankProfile：统一修复一轮同时覆盖空
// profile 改绑——汇总的 rebound 计数与 profile_repair 一致。
func TestDWSFixUnifiedRepairReboundsBlankProfile(t *testing.T) {
	groupSource := dingconfig.SourceConfig{Type: "group", Target: "cid-group"}
	blankID := deriveSubscriptionID(groupSource)
	probeCases := `  *"chat message list --group cid-group"*"--profile corp-second"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-g1","openConversationId":"cid-group","content":"hello","timestamp":1785830400000}]}}'
    ;;
  *"chat message list --group cid-group"*"--profile corp-primary"*)
    echo 'CrossOrgPermissionDenied' >&2
    exit 1
    ;;
`
	server, engine, _, _ := newUnifiedRepairFixTestServer(t, unifiedGrantSuccessCase(), probeCases,
		dingconfig.SubscriptionConfig{
			ID: blankID, Name: "群订阅", Platform: "dingtalkdws", Source: groupSource,
		},
	)
	engine.postGrantReplayPoll = func(context.Context) (int, error) { return 0, nil }

	response := decodeFixResponse(t, postDWSFix(t, server))
	summary := decodeUnifiedRepair(t, response)
	if summary.Status != "completed" || summary.Rebound != 1 {
		t.Fatalf("summary = %+v, want completed with rebound=1", summary)
	}
	if len(summary.CrossOrgSubmitted) != 0 || len(summary.ManualRequired) != 0 {
		t.Fatalf("cross_org=%+v manual=%+v, want no cross-org work without quarantine", summary.CrossOrgSubmitted, summary.ManualRequired)
	}
}

// TestDWSFixUnifiedRepairDefersBlankDirectToStockMigration：统一修复不再把
// 空 profile 单聊折进手动清单，而是延迟到存量固化预览——无摄取证据时预填
// 默认钉主组织（等待一键确认），未确认前配置不动。
func TestDWSFixUnifiedRepairDefersBlankDirectToStockMigration(t *testing.T) {
	source := dingconfig.SourceConfig{Type: "user", Target: "88001"}
	subID := deriveSubscriptionID(source)
	evidence := `{"result":{"messages":[{"msgId":"m-1","openConversationId":"cid-direct","text":"hello"}]}}`
	probeCases := fmt.Sprintf(`  *"chat message list-direct"*"--profile corp-primary"*)
    echo '%s'
    ;;
  *"chat message list-direct"*"--profile corp-second"*)
    echo '%s'
    ;;
`, evidence, evidence)
	server, engine, _, _ := newUnifiedRepairFixTestServer(t, unifiedGrantSuccessCase(), probeCases,
		dingconfig.SubscriptionConfig{
			ID: subID, Name: "双组织可见", Platform: "dingtalkdws", Source: source,
		},
	)
	engine.postGrantReplayPoll = func(context.Context) (int, error) { return 0, nil }

	response := decodeFixResponse(t, postDWSFix(t, server))
	summary := decodeUnifiedRepair(t, response)
	if summary.Status != "completed" || summary.Rebound != 0 {
		t.Fatalf("summary = %+v, want completed with zero rebinds", summary)
	}
	if len(summary.ManualRequired) != 0 {
		t.Fatalf("manual_required = %+v, want blank directs deferred to the stock-migration preview", summary.ManualRequired)
	}
	preview := summary.StockMigration
	if preview == nil || len(preview.Entries) != 1 {
		t.Fatalf("stock_migration = %+v, want one preview entry for the blank direct", preview)
	}
	entry := preview.Entries[0]
	if entry.SubscriptionID != subID || entry.SubscriptionName != "双组织可见" {
		t.Fatalf("preview entry = %+v, want the ambiguous subscription named", entry)
	}
	if entry.Basis != "default" || entry.Profile != "corp-primary" {
		t.Fatalf("preview entry = %+v, want default basis pinning the canonical primary selector", entry)
	}
	for _, sub := range engine.Config().Subscriptions {
		if sub.ID == subID && strings.TrimSpace(sub.Source.Profile) != "" {
			t.Fatalf("subscription profile = %q before confirm, want unchanged until one-click confirm", sub.Source.Profile)
		}
	}
}

// TestDWSFixUnifiedRepairSkipsWhenNoIssues：无隔离时批量授权完全跳过，
// 不触碰 DWS（fake dws 对 profile list / grant 一律 exit 1）。
func TestDWSFixUnifiedRepairSkipsWhenNoIssues(t *testing.T) {
	source := dingconfig.SourceConfig{Type: "user", Target: "peer-1", Profile: "corp-second"}
	server, _, _, _ := newUnifiedRepairFixTestServer(t, "", "",
		dingconfig.SubscriptionConfig{
			ID: deriveSubscriptionID(source), Name: "已绑定", Platform: "dingtalkdws", Source: source,
		},
	)
	response := decodeFixResponse(t, postDWSFix(t, server))
	summary := decodeUnifiedRepair(t, response)
	if summary.Status != "completed" || summary.Rebound != 0 || summary.ReboundPending {
		t.Fatalf("summary = %+v, want completed with zero work", summary)
	}
	if len(summary.CrossOrgSubmitted) != 0 || len(summary.CrossOrgFailed) != 0 || len(summary.ManualRequired) != 0 {
		t.Fatalf("summary = %+v, want empty cross-org and manual lists", summary)
	}
}

// TestDWSFixUnifiedRepairRecordsGrantFailure：授权命令被拒时汇总如实记录
// failed 账号，隔离保持，订阅进入手动清单（带订阅名与原因），响应仍 200。
func TestDWSFixUnifiedRepairRecordsGrantFailure(t *testing.T) {
	grantCase := `  *"chat data-auth cross-org --all --grant-type timed --ttl 24h"*)
    echo '{"success":false,"message":"denied"}'
    ;;
`
	source := dingconfig.SourceConfig{Type: "user", Target: "peer-1", Profile: "corp-second"}
	subID := deriveSubscriptionID(source)
	server, engine, store, liveProfile := newUnifiedRepairFixTestServer(t, grantCase, "",
		dingconfig.SubscriptionConfig{
			ID: subID, Name: "外部单聊", Platform: "dingtalkdws", Source: source,
		},
	)
	engine.postGrantReplayPoll = func(context.Context) (int, error) { return 0, nil }
	noteCrossOrgIssue(t, store, subID, liveProfile)

	response := decodeFixResponse(t, postDWSFix(t, server))
	summary := decodeUnifiedRepair(t, response)
	if summary.Status != "completed" {
		t.Fatalf("status = %q, want completed even when grants fail", summary.Status)
	}
	if len(summary.CrossOrgSubmitted) != 0 {
		t.Fatalf("cross_org_submitted = %+v, want none", summary.CrossOrgSubmitted)
	}
	if len(summary.CrossOrgFailed) != 1 || summary.CrossOrgFailed[0].Profile != "corp-second:user-2" {
		t.Fatalf("cross_org_failed = %+v, want the denied account", summary.CrossOrgFailed)
	}
	if len(summary.ManualRequired) != 1 {
		t.Fatalf("manual_required = %+v, want the blocked subscription", summary.ManualRequired)
	}
	manual := summary.ManualRequired[0]
	if manual.SubscriptionID != subID || manual.SubscriptionName != "外部单聊" ||
		!strings.Contains(manual.Reason, "跨组织授权提交失败") {
		t.Fatalf("manual entry = %+v, want subscription name and failure reason", manual)
	}
	if issue, _ := store.SubscriptionIngestIssue(subID); !issue.Active() {
		t.Fatal("a failed grant must leave the quarantine in place")
	}
}

// TestDWSFixUnifiedRepairManualWhenAccountMissing：隔离行的 profile 指向已
// 不存在的账号时不下发授权（不猜账号），订阅进入手动清单。
func TestDWSFixUnifiedRepairManualWhenAccountMissing(t *testing.T) {
	source := dingconfig.SourceConfig{Type: "group", Target: "cid-ghost", Profile: "corp-second"}
	subID := deriveSubscriptionID(source)
	server, engine, store, _ := newUnifiedRepairFixTestServer(t, "", "",
		dingconfig.SubscriptionConfig{
			ID: subID, Name: "幽灵组织群", Platform: "dingtalkdws", Source: source,
		},
	)
	engine.postGrantReplayPoll = func(context.Context) (int, error) { return 0, nil }
	// 隔离行用已失效的组织写法落（账号列表里没有 corp-ghost）。
	noteCrossOrgIssue(t, store, subID, "corp-ghost")

	response := decodeFixResponse(t, postDWSFix(t, server))
	summary := decodeUnifiedRepair(t, response)
	if len(summary.CrossOrgSubmitted) != 0 || len(summary.CrossOrgFailed) != 0 {
		t.Fatalf("submitted=%+v failed=%+v, want no grant attempted", summary.CrossOrgSubmitted, summary.CrossOrgFailed)
	}
	if len(summary.ManualRequired) != 1 {
		t.Fatalf("manual_required = %+v, want the unresolvable subscription", summary.ManualRequired)
	}
	if summary.ManualRequired[0].SubscriptionName != "幽灵组织群" ||
		!strings.Contains(summary.ManualRequired[0].Reason, "账号") {
		t.Fatalf("manual entry = %+v, must name the subscription and point at the missing account", summary.ManualRequired[0])
	}
	if issue, _ := store.SubscriptionIngestIssue(subID); !issue.Active() {
		t.Fatal("quarantine must survive when no account can be resolved")
	}
}

// TestDWSFixUnifiedRepairDegradesToBackgroundOnTimeout：超 HTTP 预算时
// unified_repair.status=background，批量在后台续跑并最终解除隔离。
func TestDWSFixUnifiedRepairDegradesToBackgroundOnTimeout(t *testing.T) {
	previous := unifiedRepairHTTPTimeout
	unifiedRepairHTTPTimeout = 150 * time.Millisecond
	t.Cleanup(func() { unifiedRepairHTTPTimeout = previous })

	grantCase := `  *"chat data-auth cross-org --all --grant-type timed --ttl 24h"*)
    sleep 1
    echo '{"success":true}'
    ;;
`
	source := dingconfig.SourceConfig{Type: "user", Target: "peer-1", Profile: "corp-second"}
	subID := deriveSubscriptionID(source)
	server, engine, store, liveProfile := newUnifiedRepairFixTestServer(t, grantCase, "",
		dingconfig.SubscriptionConfig{
			ID: subID, Name: "外部单聊", Platform: "dingtalkdws", Source: source,
		},
	)
	engine.postGrantReplayPoll = func(context.Context) (int, error) { return 0, nil }
	noteCrossOrgIssue(t, store, subID, liveProfile)

	response := decodeFixResponse(t, postDWSFix(t, server))
	summary := decodeUnifiedRepair(t, response)
	if summary.Status != "background" {
		t.Fatalf("status = %q, want background degradation", summary.Status)
	}

	deadline := time.Now().Add(15 * time.Second)
	for {
		issue, _ := store.SubscriptionIngestIssue(subID)
		if !issue.Active() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background cross-org batch did not lift the quarantine")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
