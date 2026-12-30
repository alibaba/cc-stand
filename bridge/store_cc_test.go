package bridge

import (
	"errors"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

func testCC(id, ref string) CCRule {
	return CCRule{ID: id, StandID: "stand_review", Folder: "评审请求", Source: CCSource{Kind: CCSourceConversation, Ref: ref}}
}

func mustNormalize(t *testing.T, c CCRule) CCRule {
	t.Helper()
	if err := normalizeCC(&c); err != nil {
		t.Fatalf("normalize %s: %v", c.ID, err)
	}
	return c
}

func TestCCSchemaOnFreshAndMigratedStore(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutCC(mustNormalize(t, testCC("cc_1", "sub_a")), time.Now()); err != nil {
		t.Fatalf("fresh store should have cc table: %v", err)
	}
	// 退回第 7 版：去掉 CC 表，版本号改回 7，重开后应自动升到第 8 版。
	removeV12ArchiveForLegacyFixture(t, s)
	if _, err := s.db.db.Exec("DROP TABLE cc; DROP TABLE cc_sessions; UPDATE meta SET value='7' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s, err = NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	v, _, err := s.db.metaGet(metaSchemaVersion)
	if err != nil || v != sqliteSchemaVersion {
		t.Fatalf("schema version = %q, %v", v, err)
	}
	rules, err := s.ListCC(CCFilter{})
	if err != nil || len(rules) != 0 {
		t.Fatalf("migrated cc table = %v, %v", rules, err)
	}
}

func TestCCPutListDelete(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	t0 := time.UnixMilli(1000)
	a, err := s.PutCC(mustNormalize(t, testCC("cc_a", "sub_a")), t0)
	if err != nil {
		t.Fatal(err)
	}
	if a.State != CCStateActive || a.CreatedBy != CCCreatedByUser || a.CreatedAt != 1000 {
		t.Fatalf("defaults not applied: %+v", a)
	}
	b := testCC("cc_b", "sub_b")
	b.StandID = "stand_weekly"
	if _, err := s.PutCC(mustNormalize(t, b), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	bySource, _ := s.ListCC(CCFilter{SourceKind: CCSourceConversation, SourceRef: "sub_a"})
	if len(bySource) != 1 || bySource[0].ID != "cc_a" {
		t.Fatalf("filter by source = %+v", bySource)
	}
	byStand, _ := s.ListCC(CCFilter{StandID: "stand_weekly"})
	if len(byStand) != 1 || byStand[0].ID != "cc_b" {
		t.Fatalf("filter by stand = %+v", byStand)
	}

	// 替换保留创建时间
	a.Prompt = "先判断是不是评审相关的"
	updated, err := s.PutCC(a, t0.Add(time.Hour))
	if err != nil || updated.CreatedAt != 1000 || updated.UpdatedAt != t0.Add(time.Hour).UnixMilli() {
		t.Fatalf("replace = %+v, %v", updated, err)
	}
	got, ok, _ := s.GetCC("cc_a")
	if !ok || got.Prompt != a.Prompt {
		t.Fatalf("get = %+v %v", got, ok)
	}

	if err := s.DeleteCC("cc_a"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCC("cc_a"); !errors.Is(err, ErrCCNotFound) {
		t.Fatalf("second delete = %v", err)
	}
	if n, err := s.DeleteCCBySource(CCSourceConversation, "sub_b"); err != nil || n != 1 {
		t.Fatalf("delete by source = %d, %v", n, err)
	}
}

func TestCCOneTakeoverPerConversation(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	first := testCC("cc_1", "sub_a")
	first.Takeover = true
	if _, err := s.PutCC(mustNormalize(t, first), time.Now()); err != nil {
		t.Fatal(err)
	}
	second := testCC("cc_2", "sub_a")
	second.Takeover = true
	if _, err := s.PutCC(mustNormalize(t, second), time.Now()); !errors.Is(err, ErrCCTakeoverExists) {
		t.Fatalf("second takeover = %v", err)
	}
	// 非接管的 CC 可以叠加
	second.Takeover = false
	if _, err := s.PutCC(mustNormalize(t, second), time.Now()); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.TakeoverCC("sub_a")
	if err != nil || !ok || got.ID != "cc_1" {
		t.Fatalf("takeover = %+v %v %v", got, ok, err)
	}
	if _, ok, _ := s.TakeoverCC("sub_none"); ok {
		t.Fatal("conversation without takeover cc should use the old pipeline")
	}
}

func TestCCSessionDroppedWhenStandChanges(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	rule, err := s.PutCC(mustNormalize(t, testCC("cc_1", "sub_a")), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutCCSession(CCSession{CCID: "cc_1", Agent: "codex", SessionID: "sess-1", LastActiveAt: 1}); err != nil {
		t.Fatal(err)
	}
	// 只改提示词：缓存会话保留
	rule.Prompt = "x"
	if _, err := s.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.GetCCSession("cc_1"); !ok {
		t.Fatal("session should survive a prompt edit")
	}
	// 换 Stand：缓存会话丢掉，不继承
	rule.StandID = "stand_other"
	if _, err := s.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.GetCCSession("cc_1"); ok {
		t.Fatal("session should be dropped when the stand changes")
	}
}

func TestNormalizeCC(t *testing.T) {
	bad := map[string]func(*CCRule){
		"missing stand":    func(c *CCRule) { c.StandID = "" },
		"missing folder":   func(c *CCRule) { c.Folder = "" },
		"folder escapes":   func(c *CCRule) { c.Folder = "../x" },
		"folder absolute":  func(c *CCRule) { c.Folder = "/etc" },
		"folder marker":    func(c *CCRule) { c.Folder = "a/.stand" },
		"unknown kind":     func(c *CCRule) { c.Source.Kind = "webhook" },
		"missing ref":      func(c *CCRule) { c.Source.Ref = "" },
		"bad scope":        func(c *CCRule) { c.When.TriggerScope = "nobody" },
		"bad send policy":  func(c *CCRule) { c.Boundary = &CCBoundary{SendPolicy: "yolo"} },
		"unknown action":   func(c *CCRule) { c.Boundary = &CCBoundary{AllowedActions: []string{"delete_group"}} },
		"bad state":        func(c *CCRule) { c.State = "done" },
		"bad trigger tree": func(c *CCRule) { c.When.TriggerMatch = &dingconfig.TriggerMatch{} },
	}
	for name, mutate := range bad {
		c := testCC("cc_x", "sub_a")
		mutate(&c)
		if err := normalizeCC(&c); !errors.Is(err, ErrCCInvalid) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	c := mustNormalize(t, testCC("cc_x", "sub_a"))
	if c.EffectiveSendPolicy() != dingconfig.SendPolicyApproval {
		t.Fatalf("missing send policy should default to approval, got %q", c.EffectiveSendPolicy())
	}
}

func TestRenameCCSource(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	takeover := testCC("cc_1", "sub-old")
	takeover.Takeover = true
	for _, c := range []CCRule{takeover, testCC("cc_2", "sub-old"), testCC("cc_3", "sub-other")} {
		if _, err := s.PutCC(mustNormalize(t, c), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.RenameCCSource(CCSourceConversation, "sub-old", "sub_new"); err != nil || n != 2 {
		t.Fatalf("rename = %d, %v", n, err)
	}
	if left, _ := s.ListCC(CCFilter{SourceRef: "sub-old"}); len(left) != 0 {
		t.Fatalf("old ref left = %+v", left)
	}
	got, ok, err := s.TakeoverCC("sub_new")
	if err != nil || !ok || got.ID != "cc_1" || got.Source.Ref != "sub_new" {
		t.Fatalf("takeover after rename = %+v %v %v", got, ok, err)
	}
}

// 允许动作的空列表（只整理信息）和不写（全部允许）存库后要分得开。
func TestCCEmptyAllowedActionsSurvivesStore(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	quiet := testCC("cc_quiet", "sub_a")
	quiet.Boundary = &CCBoundary{AllowedActions: []string{}}
	open := testCC("cc_open", "sub_a")
	open.Boundary = &CCBoundary{SendPolicy: "auto"}
	for _, c := range []CCRule{quiet, open} {
		if _, err := s.PutCC(mustNormalize(t, c), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	got, _, _ := s.GetCC("cc_quiet")
	if got.Boundary == nil || got.Boundary.AllowedActions == nil || len(got.Boundary.AllowedActions) != 0 || got.allows(ActionTypeReply) {
		t.Fatalf("empty allowed_actions lost: %+v", got.Boundary)
	}
	got, _, _ = s.GetCC("cc_open")
	if got.Boundary == nil || got.Boundary.AllowedActions != nil || !got.allows(ActionTypeReply) {
		t.Fatalf("omitted allowed_actions should allow all: %+v", got.Boundary)
	}
}
