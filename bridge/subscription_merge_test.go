package bridge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// SVIP-5 定向测试：同一会话的空 profile + 显式 profile 双订阅必须合并成
// 一个订阅（单答），loser 的游标/历史不丢，且合并幂等。

func mergePairEngine(t *testing.T) (*Engine, *dingconfig.Config, *int, string, string) {
	t.Helper()
	bin := writeRepairFakeDWS(t, t.TempDir(), nil, nil, "")
	blankSource := dingconfig.SourceConfig{Type: "group", Target: "cid-merge-1"}
	explicitSource := dingconfig.SourceConfig{Type: "group", Target: "cid-merge-1", Profile: "corp-primary"}
	engine, cfg, saves := repairTestEngine(t, bin,
		dingconfig.SubscriptionConfig{ID: deriveSubscriptionID(blankSource), Name: "空 profile 群", Platform: "dingtalkdws", Source: blankSource},
		dingconfig.SubscriptionConfig{ID: deriveSubscriptionID(explicitSource), Name: "显式 profile 群", Platform: "dingtalkdws", Source: explicitSource},
	)
	return engine, cfg, saves, deriveSubscriptionID(blankSource), deriveSubscriptionID(explicitSource)
}

func TestMergeCleanupProtectedPairsDoNotBlockOtherCandidates(t *testing.T) {
	for _, sameGroup := range []bool{false, true} {
		name := "next_group"
		if sameGroup {
			name = "same_group"
		}
		t.Run(name, func(t *testing.T) {
			subs := []dingconfig.SubscriptionConfig{
				{ID: "protected", SendPolicy: dingconfig.SendPolicyAlways},
				{ID: "ordinary-a"},
				{ID: "ordinary-b"},
			}
			if !sameGroup {
				subs = append(subs, dingconfig.SubscriptionConfig{ID: "ordinary-c"})
			}
			for i := range subs {
				cid := "synthetic-first-conversation"
				if !sameGroup && i >= 2 {
					cid = "synthetic-second-conversation"
				}
				// A user pair appears in both cid and person groups; exclude it in both.
				subs[i].Source = dingconfig.SourceConfig{Type: "user", Target: cid, ConversationID: cid, Profile: "synthetic-profile"}
			}
			bin := writeRepairFakeDWS(t, t.TempDir(), nil, nil, "")
			engine, cfg, saves := repairTestEngine(t, bin, subs...)
			store := engine.Store()
			for _, sub := range subs {
				if err := store.UpsertItem(&InboxItem{ID: sub.ID + "-item", SubscriptionID: sub.ID, Status: StatusIgnored, CreatedAt: time.Now()}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := store.db.db.Exec("INSERT INTO meta(key,value) VALUES(?,?)", cleanupIdentityBoundPrefix+"protected", "1"); err != nil {
				t.Fatal(err)
			}
			protected := store.Snapshot().Inbox["protected-item"]
			for run := 0; run < 2; run++ {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				merged, err := engine.MergeDuplicateConversationSubscriptions(ctx, "test")
				cancel()
				want := 1 - run
				if err != nil || merged != want || *saves != 1 {
					t.Fatalf("run %d: merged=%d err=%v saves=%d", run, merged, err, *saves)
				}
				if len(cfg.Subscriptions) != len(subs)-1 || cfg.Subscriptions[0].ID != "protected" || !reflect.DeepEqual(protected, store.Snapshot().Inbox["protected-item"]) {
					t.Fatal("protected subscription changed or ordinary pair did not merge")
				}
				loserID, keeperID := "ordinary-b", "ordinary-a"
				if !sameGroup {
					loserID, keeperID = "ordinary-c", "ordinary-b"
				}
				if item := store.Item(loserID + "-item"); item == nil || item.SubscriptionID != keeperID {
					t.Fatalf("ordinary pair state not merged: %+v", item)
				}
				if value, exists, err := store.db.metaGet(cleanupIdentityBoundPrefix + "protected"); err != nil || !exists || value != "1" {
					t.Fatalf("protected metadata changed: value=%q exists=%v err=%v", value, exists, err)
				}
			}
		})
	}
}

func TestMergeCleanupStorageErrorsAreNotSkipped(t *testing.T) {
	for _, failure := range []string{"closed", "metadata_read", "persist"} {
		t.Run(failure, func(t *testing.T) {
			bin := writeRepairFakeDWS(t, t.TempDir(), nil, nil, "")
			source := dingconfig.SourceConfig{Type: "group", Target: "synthetic-conversation", ConversationID: "synthetic-conversation"}
			engine, cfg, saves := repairTestEngine(t, bin,
				dingconfig.SubscriptionConfig{ID: "keeper", Source: source, SendPolicy: dingconfig.SendPolicyAlways},
				dingconfig.SubscriptionConfig{ID: "loser", Source: source},
			)
			store := engine.Store()
			// A resource-only merge must reject closed storage even without a state write.
			if failure != "closed" {
				if err := store.UpsertItem(&InboxItem{ID: "item", SubscriptionID: "loser", Status: StatusIgnored, CreatedAt: time.Now()}); err != nil {
					t.Fatal(err)
				}
			}
			before := store.Snapshot()
			injected := errors.New("synthetic persist failure")
			switch failure {
			case "closed":
				if err := store.Close(); err != nil {
					t.Fatal(err)
				}
			case "metadata_read":
				if _, err := store.db.db.Exec("ALTER TABLE meta RENAME TO unavailable_meta"); err != nil {
					t.Fatal(err)
				}
			case "persist":
				store.faultPersist = func() error { return injected }
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			merged, err := engine.MergeDuplicateConversationSubscriptions(ctx, "test")
			if err == nil || merged != 0 || *saves != 0 || len(cfg.Subscriptions) != 2 {
				t.Fatalf("storage error skipped: merged=%d err=%v saves=%d", merged, err, *saves)
			}
			if failure == "persist" && !errors.Is(err, injected) {
				t.Fatalf("persist error not propagated: %v", err)
			}
			if !reflect.DeepEqual(before, store.Snapshot()) {
				t.Fatal("failed merge published state")
			}
		})
	}
}

func TestMergeBlankAndExplicitDuplicateGroupSubscriptions(t *testing.T) {
	engine, cfg, saves, blankID, explicitID := mergePairEngine(t)

	merged, err := engine.MergeDuplicateConversationSubscriptions(context.Background(), "startup")
	if err != nil {
		t.Fatalf("MergeDuplicateConversationSubscriptions() error = %v", err)
	}
	if merged != 1 {
		t.Fatalf("merged = %d, want 1", merged)
	}
	// 同一会话只剩一个订阅 → 同一请求只会被答一遍。
	if len(cfg.Subscriptions) != 1 {
		t.Fatalf("subscriptions = %+v, want exactly one after merge", cfg.Subscriptions)
	}
	sub := cfg.Subscriptions[0]
	if sub.ID != explicitID {
		t.Fatalf("kept subscription = %q, want explicit %q (同分时显式 profile 优先)", sub.ID, explicitID)
	}
	if sub.Source.Profile != "corp-primary" {
		t.Fatalf("profile = %q, want corp-primary", sub.Source.Profile)
	}
	if *saves != 1 {
		t.Fatalf("config saves = %d, want 1", *saves)
	}

	// 幂等：重复运行无操作、不落盘。
	again, err := engine.MergeDuplicateConversationSubscriptions(context.Background(), "startup")
	if err != nil {
		t.Fatalf("second merge error = %v", err)
	}
	if again != 0 || *saves != 1 {
		t.Fatalf("second merge = %d, saves = %d, want 0 merges and no new save", again, *saves)
	}
	_ = blankID
}

func TestMergeKeepsSubscriptionWithHistoryAndPreservesCursor(t *testing.T) {
	engine, cfg, saves, blankID, explicitID := mergePairEngine(t)
	store := engine.Store()

	// loser（空 profile 一方）带全部历史：poll cursor、seen 游标、消息文件。
	if err := store.SetPollCursor(blankID, PollCursor{TimestampUnixMilli: 1785830400000, MessageID: "m-cursor"}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSeen(blankID, "m-seen"); err != nil {
		t.Fatal(err)
	}
	if n := store.AppendMessages(blankID, []platformapi.Message{{ID: "m-1", ConversationID: "cid-merge-1", CreateTimeUnixMilli: 1785830400000}}); n != 1 {
		t.Fatalf("AppendMessages = %d, want 1", n)
	}

	merged, err := engine.MergeDuplicateConversationSubscriptions(context.Background(), "startup")
	if err != nil {
		t.Fatalf("MergeDuplicateConversationSubscriptions() error = %v", err)
	}
	if merged != 1 {
		t.Fatalf("merged = %d, want 1", merged)
	}
	if len(cfg.Subscriptions) != 1 || cfg.Subscriptions[0].ID != blankID {
		t.Fatalf("subscriptions = %+v, want keeper %q (带历史一方优先)", cfg.Subscriptions, blankID)
	}
	// keeper 仍为空 profile 来源时借合并证据显式化（只走空→非空）。
	if got := cfg.Subscriptions[0].Source.Profile; got != "corp-primary" {
		t.Fatalf("keeper profile = %q, want corp-primary", got)
	}
	// 游标和历史不丢：poll cursor、seen、消息文件都并入 keeper。
	if cursor := store.PollCursor(blankID); cursor.TimestampUnixMilli != 1785830400000 || cursor.MessageID != "m-cursor" {
		t.Fatalf("keeper poll cursor = %+v, want loser cursor preserved", cursor)
	}
	if !store.Seen(blankID, "m-seen") {
		t.Fatal("keeper lost loser's seen cursor")
	}
	msgs := store.LoadMessages(blankID, 0, 0, 10)
	if len(msgs) != 1 || msgs[0].ID != "m-1" {
		t.Fatalf("keeper messages = %+v, want loser's m-1 merged", msgs)
	}
	dir := filepath.Dir(store.path)
	if _, err := os.Stat(filepath.Join(dir, "messages", explicitID+".json")); !os.IsNotExist(err) {
		t.Fatalf("loser message file still present, err = %v", err)
	}
	if *saves != 1 {
		t.Fatalf("config saves = %d, want 1", *saves)
	}
}

func TestMergeSkippedWhenProfileDiscoveryUnavailable(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	// profile list 直接失败：模拟 DWS profile 发现不可用。
	script := `#!/bin/sh
echo 'dws unavailable' >&2
exit 1
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	blankSource := dingconfig.SourceConfig{Type: "group", Target: "cid-merge-1"}
	explicitSource := dingconfig.SourceConfig{Type: "group", Target: "cid-merge-1", Profile: "corp-primary"}
	engine, cfg, saves := repairTestEngine(t, bin,
		dingconfig.SubscriptionConfig{ID: deriveSubscriptionID(blankSource), Name: "空 profile 群", Platform: "dingtalkdws", Source: blankSource},
		dingconfig.SubscriptionConfig{ID: deriveSubscriptionID(explicitSource), Name: "显式 profile 群", Platform: "dingtalkdws", Source: explicitSource},
	)

	// profile 发现不可用时 fail-closed 不合并（与 D1 修复引擎语义一致）。
	merged, err := engine.MergeDuplicateConversationSubscriptions(context.Background(), "startup")
	if err != nil {
		t.Fatalf("MergeDuplicateConversationSubscriptions() error = %v", err)
	}
	if merged != 0 {
		t.Fatalf("merged = %d, want 0 when discovery unavailable", merged)
	}
	if len(cfg.Subscriptions) != 2 || *saves != 0 {
		t.Fatalf("subscriptions = %d, saves = %d, want both subs untouched", len(cfg.Subscriptions), *saves)
	}
}

func TestMergeUserPairAndConversationIDIdentity(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), nil, nil, "")
	blankSource := dingconfig.SourceConfig{Type: "user", Target: "88001", TargetOpenID: "open-1", ConversationID: "cid-user"}
	explicitSource := dingconfig.SourceConfig{Type: "user", Target: "88001", TargetOpenID: "open-1", ConversationID: "cid-user", Profile: "corp-primary"}
	engine, cfg, saves := repairTestEngine(t, bin,
		dingconfig.SubscriptionConfig{ID: deriveSubscriptionID(blankSource), Name: "空 profile 单聊", Platform: "dingtalkdws", Source: blankSource},
		dingconfig.SubscriptionConfig{ID: deriveSubscriptionID(explicitSource), Name: "显式 profile 单聊", Platform: "dingtalkdws", Source: explicitSource},
	)

	merged, err := engine.MergeDuplicateConversationSubscriptions(context.Background(), "startup")
	if err != nil {
		t.Fatalf("MergeDuplicateConversationSubscriptions() error = %v", err)
	}
	if merged != 1 || len(cfg.Subscriptions) != 1 || *saves != 1 {
		t.Fatalf("merged = %d, subs = %d, saves = %d, want one merge to one subscription", merged, len(cfg.Subscriptions), *saves)
	}
	if cfg.Subscriptions[0].Source.Profile != "corp-primary" {
		t.Fatalf("profile = %q, want corp-primary", cfg.Subscriptions[0].Source.Profile)
	}
}

// TestMergeSameConversationIDDifferentTargetFormats 复现 SVIP-5 实锤场景：
// 同一 conversation_id，target 是同一人的两种 ID 格式（staffId vs userId），
// profile 一空一显。旧判定用全量身份（target+profile）视为可并存 → 双答。
// conversation_id 相同即同一订阅，无需 profile 发现也要合并。
func TestMergeSameConversationIDDifferentTargetFormats(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	// profile 发现不可用也必须合并：conversation_id 是权威会话身份。
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'dws unavailable' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	blankSource := dingconfig.SourceConfig{Type: "user", Target: "0001A9100000000064GX", ConversationID: "cid-user-1"}
	explicitSource := dingconfig.SourceConfig{Type: "user", Target: "228720", ConversationID: "cid-user-1", Profile: "corp-primary"}
	engine, cfg, saves := repairTestEngine(t, bin,
		dingconfig.SubscriptionConfig{ID: deriveSubscriptionID(blankSource), Name: "空 profile 单聊", Platform: "dingtalkdws", Source: blankSource},
		dingconfig.SubscriptionConfig{ID: deriveSubscriptionID(explicitSource), Name: "显式 profile 单聊", Platform: "dingtalkdws", Source: explicitSource},
	)

	merged, err := engine.MergeDuplicateConversationSubscriptions(context.Background(), "startup")
	if err != nil {
		t.Fatalf("MergeDuplicateConversationSubscriptions() error = %v", err)
	}
	if merged != 1 || len(cfg.Subscriptions) != 1 {
		t.Fatalf("merged = %d, subs = %d, want same-conversation pair merged to one", merged, len(cfg.Subscriptions))
	}
	sub := cfg.Subscriptions[0]
	if sub.Source.Profile != "corp-primary" {
		t.Fatalf("profile = %q, want keeper promoted to explicit corp-primary", sub.Source.Profile)
	}
	if *saves != 1 {
		t.Fatalf("config saves = %d, want 1", *saves)
	}
}

// TestMergeKeeperPrefersStrongerSendPolicy：合并后不降级用户已放开的发送
// 策略——send policy 更强的一方优先保留。
func TestMergeKeeperPrefersStrongerSendPolicy(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), nil, nil, "")
	blankSource := dingconfig.SourceConfig{Type: "user", Target: "0001A9100000000064GX", ConversationID: "cid-user-2"}
	explicitSource := dingconfig.SourceConfig{Type: "user", Target: "228720", ConversationID: "cid-user-2", Profile: "corp-primary"}
	engine, cfg, _ := repairTestEngine(t, bin,
		dingconfig.SubscriptionConfig{ID: deriveSubscriptionID(blankSource), Name: "auto 空 profile", Platform: "dingtalkdws", Source: blankSource, SendPolicy: dingconfig.SendPolicyAuto},
		dingconfig.SubscriptionConfig{ID: deriveSubscriptionID(explicitSource), Name: "approval 显式 profile", Platform: "dingtalkdws", Source: explicitSource, SendPolicy: dingconfig.SendPolicyApproval},
	)

	merged, err := engine.MergeDuplicateConversationSubscriptions(context.Background(), "startup")
	if err != nil {
		t.Fatalf("MergeDuplicateConversationSubscriptions() error = %v", err)
	}
	if merged != 1 || len(cfg.Subscriptions) != 1 {
		t.Fatalf("merged = %d, subs = %d, want one merged subscription", merged, len(cfg.Subscriptions))
	}
	sub := cfg.Subscriptions[0]
	if sub.ID != deriveSubscriptionID(blankSource) {
		t.Fatalf("kept %q, want auto-policy subscription kept over approval-policy", sub.ID)
	}
	if sub.SendPolicy != dingconfig.SendPolicyAuto {
		t.Fatalf("send policy = %q, want auto preserved", sub.SendPolicy)
	}
	if sub.Source.Profile != "corp-primary" {
		t.Fatalf("profile = %q, want promoted to explicit", sub.Source.Profile)
	}
}

// TestMergeCIDMismatchedUserTwins 复现并验证 v2.5.4 修复：legacy 空白单聊
// （无 conversation_id，按 target+open_id 归组）与它「已学到 cid、已绑定 primary」
// 的显式孪生（按 cid 归组）——两者派生不同 ID、落进不同 merge 组，v2.5.3 的
// 合并永远看不见这对；而 applyProfileRepairs 的 conflict 守卫只比 target+profile，
// 又永远挡住给空白改绑 → 一键修复永久 skip（刘新顺 84 条空白不收敛的死角）。
// 修复后：带 cid 的单聊额外登记到 person 键，空白孪生与显式孪生相遇，经 profile
// 证据判定（孪生显式 profile == 空白方隐式 primary = selectors[0]）合并成一条。
func TestMergeCIDMismatchedUserTwins(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), nil, nil, "")
	blankSource := dingconfig.SourceConfig{Type: "user", Target: "228720", TargetOpenID: "open-1"}
	boundSource := dingconfig.SourceConfig{Type: "user", Target: "228720", TargetOpenID: "open-1", Profile: "corp-primary", ConversationID: "cid-user-1"}
	blankID := deriveSubscriptionID(blankSource)
	boundID := deriveSubscriptionID(boundSource)
	if blankID == boundID {
		t.Fatalf("twin IDs collide: %q", blankID)
	}
	engine, cfg, saves := repairTestEngine(t, bin,
		dingconfig.SubscriptionConfig{ID: blankID, Name: "空白同事", Platform: "dingtalkdws", Source: blankSource},
		dingconfig.SubscriptionConfig{ID: boundID, Name: "已绑定孪生", Platform: "dingtalkdws", Source: boundSource},
	)

	merged, err := engine.MergeDuplicateConversationSubscriptions(context.Background(), "startup")
	if err != nil {
		t.Fatalf("MergeDuplicateConversationSubscriptions() error = %v", err)
	}
	if merged != 1 {
		t.Fatalf("merged = %d, want 1 (cid-mismatched twin pair must be folded)", merged)
	}
	if len(cfg.Subscriptions) != 1 {
		t.Fatalf("subs = %d, want exactly one after merge", len(cfg.Subscriptions))
	}
	kept := cfg.Subscriptions[0]
	if kept.ID != boundID {
		t.Fatalf("kept %q, want bound twin %q (explicit profile wins the tie)", kept.ID, boundID)
	}
	if kept.Source.Profile != "corp-primary" {
		t.Fatalf("profile = %q, want corp-primary", kept.Source.Profile)
	}
	// 空白单聊已被折叠 → 一键修复不再有可 skip 的空白。
	for _, sub := range cfg.Subscriptions {
		if sub.Source.Profile == "" {
			t.Fatalf("blank profile survives merge: %#v", sub)
		}
	}
	if *saves != 1 {
		t.Fatalf("config saves = %d, want 1", *saves)
	}
}

// TestMergeCIDMismatchedUserTwinsFailClosedOnSecondary 是安全护栏：孪生绑到
// 非主组织（corp-secondary）时不得合并。空 profile 语义是「跟随当前 primary」，
// 而 selectors[0]=corp-primary ≠ corp-secondary → profile 证据不成立 → fail-closed，
// 两条订阅原样保留、零落盘。证明 person 键归组不会把空白误并进跨组织的孪生。
func TestMergeCIDMismatchedUserTwinsFailClosedOnSecondary(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), nil, nil, "")
	blankSource := dingconfig.SourceConfig{Type: "user", Target: "228720", TargetOpenID: "open-1"}
	boundSource := dingconfig.SourceConfig{Type: "user", Target: "228720", TargetOpenID: "open-1", Profile: "corp-secondary", ConversationID: "cid-user-1"}
	engine, cfg, saves := repairTestEngine(t, bin,
		dingconfig.SubscriptionConfig{ID: deriveSubscriptionID(blankSource), Name: "空白同事", Platform: "dingtalkdws", Source: blankSource},
		dingconfig.SubscriptionConfig{ID: deriveSubscriptionID(boundSource), Name: "跨组织孪生", Platform: "dingtalkdws", Source: boundSource},
	)

	merged, err := engine.MergeDuplicateConversationSubscriptions(context.Background(), "startup")
	if err != nil {
		t.Fatalf("MergeDuplicateConversationSubscriptions() error = %v", err)
	}
	if merged != 0 {
		t.Fatalf("merged = %d, want 0 (cross-org twin must fail closed, not over-merge)", merged)
	}
	if len(cfg.Subscriptions) != 2 {
		t.Fatalf("subs = %d, want both twins untouched", len(cfg.Subscriptions))
	}
	if *saves != 0 {
		t.Fatalf("config saves = %d, want 0", *saves)
	}
}
