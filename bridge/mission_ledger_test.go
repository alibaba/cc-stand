package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/alibaba/cc-stand/bridge/mission"
)

// 早期开发版建的几张表，形状照抄那时的代码；它停在 schema 13，没有升版本号。
const earlyMissionTables = `CREATE TABLE mission_ledger (
 mission_id TEXT NOT NULL, seq INTEGER NOT NULL CHECK(seq>0), kind TEXT NOT NULL,
 handoff_id TEXT NOT NULL DEFAULT '', event_id TEXT NOT NULL DEFAULT '', body_digest TEXT NOT NULL DEFAULT '',
 data TEXT NOT NULL, round_item_id TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL,
 PRIMARY KEY(mission_id,seq)
) WITHOUT ROWID;
CREATE UNIQUE INDEX mission_ledger_event ON mission_ledger(handoff_id,event_id) WHERE event_id<>'';
CREATE TABLE mission_handoffs (
 handoff_id TEXT PRIMARY KEY, mission_id TEXT NOT NULL, ordinal INTEGER NOT NULL, open INTEGER NOT NULL,
 code_digest TEXT NOT NULL DEFAULT '', data TEXT NOT NULL, UNIQUE(mission_id,ordinal)
);
CREATE TABLE execution_grants (cc_id TEXT PRIMARY KEY, data TEXT NOT NULL);
INSERT INTO mission_ledger VALUES('mission_kept',1,'followup','','note:1','d1','{"by":"stand","by_round":"r1","text":"查过网关日志"}','','2026-12-23T09:00:00.5Z');
INSERT INTO mission_ledger VALUES('mission_kept',2,'question','h1','e1','d2','{"by":"executor","text":"用哪个环境","expects":"answer"}','round-7','2026-12-23T10:00:00Z');`

func TestMissionLedgerSchemaUpgrade(t *testing.T) {
	const drop = "DROP TABLE mission_ledger; UPDATE meta SET value='14' WHERE key='schema_version'"
	for _, tc := range []struct {
		name, prepare string
		kept          int
	}{
		{"全新的库", "", 0},
		{"没有新表的旧库", drop, 0},
		{"更早一版的旧库", "DROP TABLE cc_routes; " + drop + "; UPDATE meta SET value='13' WHERE key='schema_version'", 0},
		{"早期开发版建过表的库", "DROP TABLE mission_ledger; DROP TABLE cc_routes; UPDATE meta SET value='13' WHERE key='schema_version'; " + earlyMissionTables, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, ctx := t.TempDir(), context.Background()
			s, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			// 早期开发版写过的字段，现在的程序不认识也要读得出来。
			const old = `{"id":"mission_kept","origin_subscription_id":"g1","participants":["g1"],"goal":"旧目标","progress":"旧进展",
"created_at":"2026-12-22T09:00:00Z","updated_at":"2026-12-23T09:00:00Z","endpoints":{"g1":"ref"},"watch":{"on":true},
"requester":{"user_id":"u1","name":"甲","source_message_id":"m1","source":{"id":"m1","content":"看下登录"}}}`
			if _, err := s.db.db.Exec("INSERT INTO mission_records(id,data) VALUES('mission_kept',?)", old); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.db.Exec(tc.prepare); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if s, err = NewStore(dir); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			if v, _, err := s.db.metaGet(metaSchemaVersion); err != nil || v != sqliteSchemaVersion {
				t.Fatalf("version %q, %v", v, err)
			}
			entries, _, err := s.missionLedgerTail(ctx, "mission_kept", 10)
			if err != nil || len(entries) != tc.kept || tc.kept > 0 && (entries[0].Text != "查过网关日志" || entries[1].Seq != 2) {
				t.Fatalf("history %+v, %v", entries, err)
			}

			// 升完之后读、写、归档、重开都能用，序号接着往下走。
			record, err := s.MissionRecord(ctx, "mission_kept")
			if err != nil || record.Progress != "旧进展" || record.Requester == nil || record.Requester.Name != "甲" {
				t.Fatalf("record %+v, %v", record, err)
			}
			next := "新进展"
			owner := missionWriter{owner: true}
			if _, err := s.mutateMission(ctx, owner, record.ID, func(c *missionChange) error {
				return c.update(MissionRecordRequest{Progress: &next})
			}); err != nil {
				t.Fatal(err)
			}
			for _, archived := range []bool{true, false} {
				got, err := s.mutateMission(ctx, owner, record.ID, func(c *missionChange) error { return c.setArchived(archived, MissionRecordRequest{}) })
				if err != nil || (got.ArchivedAt != nil) != archived {
					t.Fatalf("archived=%v: %+v %v", archived, got, err)
				}
			}
			entries, _, err = s.missionLedgerTail(ctx, record.ID, 10)
			if err != nil || len(entries) != tc.kept+4 {
				t.Fatalf("history %+v, %v", entries, err)
			}
			for i, entry := range entries {
				if entry.Seq != int64(i+1) {
					t.Fatalf("seq %d at %d", entry.Seq, i)
				}
			}
			var leftovers int
			if err := s.db.db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='mission_ledger_old'").Scan(&leftovers); err != nil || leftovers != 0 {
				t.Fatalf("leftover table: %d %v", leftovers, err)
			}
			if err := s.db.migrateSQLiteV14ToV15(); err == nil {
				t.Fatal("migration bypassed the version fence")
			}
		})
	}
}

// 升级半途失败时停在 14，新表不留下，早期开发版的表原样还在。
func TestMissionLedgerUpgradeFailureKeepsV14(t *testing.T) {
	for name, tables := range map[string]string{"没有新表": "", "早期开发版": earlyMissionTables} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.db.Exec("DROP TABLE mission_ledger;" + tables + `UPDATE meta SET value='14' WHERE key='schema_version';
CREATE TRIGGER reject_ledger_upgrade BEFORE UPDATE ON meta WHEN NEW.value='15' BEGIN SELECT RAISE(ABORT,'reject ledger upgrade'); END;`); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if next, err := NewStore(dir); err == nil {
				_ = next.Close()
				t.Fatal("version change unexpectedly succeeded")
			}
			db, err := openSQLiteBackend(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.close() }()
			if v, _, err := db.metaGet(metaSchemaVersion); err != nil || v != sqliteV14SchemaVersion {
				t.Fatalf("version %q, %v", v, err)
			}
			rows := 0
			err = db.db.QueryRow("SELECT count(*) FROM mission_ledger").Scan(&rows)
			if tables == "" && err == nil || tables != "" && (err != nil || rows != 2) {
				t.Fatalf("partial upgrade: %d rows, %v", rows, err)
			}
		})
	}
}

// 版本号相同却没有这张表的库不打开。
func TestMissionLedgerMissingTableRefused(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.db.Exec("DROP TABLE mission_ledger"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if next, err := NewStore(dir); err == nil {
		_ = next.Close()
		t.Fatal("opened a database without its ledger")
	}
}

func TestMissionLedgerReplayAndConflict(t *testing.T) {
	w := newMissionWorld(t)
	turn := w.round(w.origin, "round-1", missionMessage("m1", "u-jia", "甲", "看下登录报错"))
	record := turn.start("登录报错", "")
	write := func(id, text string) error {
		_, err := turn.do("update", MissionRecordRequest{ID: record.ID, Progress: &text, RequestID: id})
		return err
	}
	// 同一个请求并发来十二次，只记一次。
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range 12 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- write("r1", "第一版") }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := len(w.ledger(record.ID)); n != 1 {
		t.Fatalf("%d entries after replays", n)
	}
	if err := write("r2", "第二版"); err != nil {
		t.Fatal(err)
	}
	// 迟到的重试不把进展倒回去；同一个标识换了内容被拒。
	if err := write("r1", "第一版"); err != nil {
		t.Fatal(err)
	}
	if err := write("r1", "换了内容"); !errors.Is(err, mission.ErrRequestConflict) {
		t.Fatalf("conflict: %v", err)
	}
	if got := turn.show(record.ID); got.Record.Progress != "第二版" || len(got.Ledger) != 2 {
		t.Fatalf("after replay: %+v", got)
	}

	// 各写各的并发：一条不丢，序号连续。
	for i := range 12 {
		wg.Add(1)
		go func() { defer wg.Done(); _ = write(fmt.Sprintf("p%d", i), fmt.Sprintf("并发 %d", i)) }()
	}
	wg.Wait()
	entries := w.ledger(record.ID)
	if len(entries) != 14 {
		t.Fatalf("%d entries", len(entries))
	}
	for i, entry := range entries {
		if entry.Seq != int64(i+1) {
			t.Fatalf("seq %d at %d", entry.Seq, i)
		}
	}
	if last := entries[13].Text; turn.show(record.ID).Record.Progress != last {
		t.Fatalf("record and ledger disagree: %q", last)
	}
	// 每一版都在，包括被盖掉的。
	if entries[0].Text != "第一版" || entries[1].Text != "第二版" {
		t.Fatalf("overwritten versions are gone: %+v", entries[:2])
	}
	// 结束、重开重复点不多记。
	for _, op := range []string{"archive", "archive", "reopen", "reopen"} {
		if _, err := turn.do(op, MissionRecordRequest{ID: record.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if entries = w.ledger(record.ID); len(entries) != 16 || entries[14].State != mission.StateArchived || entries[15].State != mission.StateReopened {
		t.Fatalf("state changes: %+v", entries[14:])
	}
	if _, err := turn.do("archive", MissionRecordRequest{ID: record.ID, Reason: "随便写"}); err == nil {
		t.Fatal("free-text archive reason accepted")
	}
}

// 台账写不进去，事项也不能变；内存和库都一样。
func TestMissionChangeAndLedgerCommitTogether(t *testing.T) {
	w := newMissionWorld(t)
	turn := w.round(w.origin, "round-1", missionMessage("m1", "u-jia", "甲", "看下登录报错"))
	record := turn.start("登录报错", "")
	if err := turn.progress(record.ID, "第一版"); err != nil {
		t.Fatal(err)
	}
	w.reassign(w.other.ID)
	w.reassign(w.origin.StandID)
	db := w.e.store.db.db
	if _, err := db.Exec("CREATE TRIGGER reject_ledger BEFORE INSERT ON mission_ledger BEGIN SELECT RAISE(ABORT,'full'); END"); err != nil {
		t.Fatal(err)
	}
	if err := turn.progress(record.ID, "写不进去"); err == nil {
		t.Fatal("expected a ledger failure")
	}
	if _, err := turn.do("archive", MissionRecordRequest{ID: record.ID}); err == nil {
		t.Fatal("expected a ledger failure")
	}
	if _, err := db.Exec("DROP TRIGGER reject_ledger; CREATE TRIGGER reject_record BEFORE UPDATE ON mission_records BEGIN SELECT RAISE(ABORT,'full'); END"); err != nil {
		t.Fatal(err)
	}
	if err := turn.progress(record.ID, "也写不进去"); err == nil {
		t.Fatal("expected a record failure")
	}
	stored, err := w.e.store.MissionRecord(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []*MissionRecord{stored, w.e.store.state.MissionRecords[record.ID]} {
		if r.Progress != "第一版" || r.ArchivedAt != nil {
			t.Fatalf("half committed: %+v", r)
		}
	}
	if entries := w.ledger(record.ID); len(entries) != 1 {
		t.Fatalf("half committed ledger: %+v", entries)
	}
}

// 每次提交之后进程就没了：把那一刻的数据目录拷走再打开，事项、归属和台账要和提交时一样，还能接着写。
func TestMissionSurvivesCrashAfterEachCommit(t *testing.T) {
	w := newMissionWorld(t)
	ctx := context.Background()
	turn := w.round(w.origin, "round-1", missionMessage("m1", "u-jia", "甲", "看下登录报错"))
	var record MissionRecordView
	next := w.origin
	for _, step := range []struct {
		name string
		do   func() error
	}{
		{"建事项", func() error { record = turn.start("登录报错", ""); return nil }},
		{"更新", func() error { return turn.progress(record.ID, "已定位到网关") }},
		{"覆盖", func() error { return turn.progress(record.ID, "已修复") }},
		{"结束", func() error { _, err := turn.do("archive", MissionRecordRequest{ID: record.ID}); return err }},
		{"重开", func() error { _, err := turn.do("reopen", MissionRecordRequest{ID: record.ID}); return err }},
		{"改派", func() error { next = w.reassign(w.other.ID); return nil }},
		{"确认", func() error { _, err := w.confirm(record.ID, w.other.ID); return err }},
		{"新 Stand 接着写", func() error {
			return w.round(next, "round-2", missionMessage("m2", "u-jia", "甲", "进展")).progress(record.ID, "接着跟")
		}},
	} {
		if err := step.do(); err != nil {
			t.Fatal(step.name, err)
		}
		want, wantOwner := w.ledger(record.ID), w.owner(record.ID)
		crashed, err := NewStore(copyDataDir(t, w.e.store.dataDir))
		if err != nil {
			t.Fatal(step.name, err)
		}
		got, _, err := crashed.missionLedgerTail(ctx, record.ID, 500)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: ledger %+v, want %+v (%v)", step.name, got, want, err)
		}
		before, _ := json.Marshal(w.e.store.state.MissionRecords[record.ID])
		after, _ := json.Marshal(crashed.state.MissionRecords[record.ID])
		if string(before) != string(after) {
			t.Fatalf("%s: record\n%s\n%s", step.name, before, after)
		}
		restored := crashed.state.MissionRecords[record.ID]
		if owner, err := crashed.missionOwner(ctx, restored); err != nil || owner != wantOwner {
			t.Fatalf("%s: owner %+v, want %+v (%v)", step.name, owner, wantOwner, err)
		}
		text := "重启之后"
		if _, err := crashed.mutateMission(ctx, missionWriter{owner: true}, record.ID, func(c *missionChange) error {
			return c.update(MissionRecordRequest{Context: &text})
		}); err != nil {
			t.Fatal(step.name, err)
		}
		if got, _, err = crashed.missionLedgerTail(ctx, record.ID, 500); err != nil || len(got) != len(want)+1 || got[len(got)-1].Seq != int64(len(got)) {
			t.Fatalf("%s: continued ledger %+v (%v)", step.name, got, err)
		}
		if err := crashed.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func (w *missionWorld) owner(id string) mission.Owner {
	w.t.Helper()
	owner, err := w.e.store.missionOwner(context.Background(), w.e.store.state.MissionRecords[id])
	if err != nil {
		w.t.Fatal(err)
	}
	return owner
}

func copyDataDir(t *testing.T, from string) string {
	t.Helper()
	to := t.TempDir()
	entries, err := os.ReadDir(from)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(from, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(to, entry.Name()), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return to
}

func seedCleanupMissions(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	for _, sid := range []string{"target", "target-other"} {
		r := &MissionRecord{ID: "mission_" + sid, OriginSubscriptionID: sid, Participants: []string{sid}, Endpoints: map[string]string{}, Goal: "跟进"}
		if _, err := s.createMissionRecord(ctx, r, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := s.mutateMission(ctx, missionWriter{owner: true}, r.ID, func(c *missionChange) error {
			for _, entry := range []mission.Entry{
				{Kind: mission.KindFollowup, Data: mission.Data{By: mission.ByStand, Text: sid + "-私聊原文"}},
				{Kind: mission.KindStandConfirmed, Data: mission.Data{By: mission.ByOwner, StandID: "stand-b"}},
				{Kind: mission.KindFollowup, Data: mission.Data{By: mission.ByStand, Text: sid + "-另一句原文"}},
				{Kind: mission.KindQuestion, Data: mission.Data{By: mission.ByStand, Expects: mission.ExpectsCondition, Text: "等样例"}},
				{Kind: mission.KindPending, Data: mission.Data{By: mission.ByStand, Purpose: mission.PurposeEnd}},
				{Kind: mission.KindDismissed, Data: mission.Data{By: mission.ByOwner, Ref: 5}},
				{Kind: mission.KindFollowChanged, Data: mission.Data{By: mission.ByOwner, State: mission.StateOn}},
				{Kind: mission.KindMembersChanged, Data: mission.Data{By: mission.ByOwner, Message: &mission.Quote{Text: sid + "-原来那位的话"}}},
			} {
				if _, err := c.append(entry); err != nil {
					return err
				}
			}
			c.record.Follow = &mission.Follow{ReminderDays: 7}
			c.record.Members = []mission.Person{{UserID: "u-yi", Name: "乙"}}
			c.record.Brief = &mission.Brief{Next: "等样例", LedgerSeq: 8}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func checkCleanedMissions(t *testing.T, db *sql.DB) {
	t.Helper()
	read := func(id string) (out string) {
		rows, err := db.Query("SELECT seq,kind,data FROM mission_ledger WHERE mission_id=? ORDER BY seq", id)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var seq int
			var kind, data string
			if err := rows.Scan(&seq, &kind, &data); err != nil {
				t.Fatal(err)
			}
			out += fmt.Sprintf("%d %s %s\n", seq, kind, data)
		}
		return out
	}
	if got, want := read("mission_target"), "2 stand_confirmed {\"by\":\"owner\",\"stand_id\":\"stand-b\"}\n9 cleared {\"by\":\"owner\"}\n"; got != want {
		t.Fatalf("cleaned ledger:\n%s\nwant\n%s", got, want)
	}
	if got := read("mission_target-other"); strings.Count(got, "\n") != 8 || !strings.Contains(got, "target-other-私聊原文") {
		t.Fatalf("another conversation lost its ledger:\n%s", got)
	}
}

// 清理一个对话的处理记录：它名下事项的经过一起清，事项和确认过的 Stand 留下，别的对话不动。
func TestSubscriptionCleanupClearsMissionLedger(t *testing.T) {
	f := newCleanupFixture(t)
	seedCleanupMissions(t, f.store)
	f.queue(SubscriptionCleanupProcessing)
	f.reopen(true)
	if got := f.result(); got.Status != "completed" {
		t.Fatalf("%+v", got)
	}
	checkCleanedMissions(t, f.store.db.db)
	ctx := context.Background()
	kept := f.store.state.MissionRecords["mission_target"]
	if len(f.store.state.MissionRecords) != 2 || kept.Follow == nil || len(kept.Members) != 1 || kept.Brief == nil || kept.Brief.Next != "等样例" {
		t.Fatalf("the shared record itself must stay: %+v", kept)
	}
	if _, work, err := f.store.missionWork(ctx, kept); err != nil || work.Status != mission.StatusFollowing || work.Waiting != nil || work.Stopped != nil || work.Behind != nil {
		t.Fatalf("cleaned mission: %+v %v", work, err)
	}
	other, _, err := f.store.missionLedgerTail(ctx, "mission_target-other", 10)
	if err != nil || len(other) != 8 {
		t.Fatalf("other conversation: %+v %v", other, err)
	}
	// 中断后重做不多记；之后接着写，序号不回头。
	tx, err := f.store.db.beginTx()
	if err != nil {
		t.Fatal(err)
	}
	if err := cleanupMissionLedgerTx(tx, "target", f.result().Cutoff); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	checkCleanedMissions(t, f.store.db.db)
	text := "清理之后"
	if _, err := f.store.mutateMission(ctx, missionWriter{owner: true}, "mission_target", func(c *missionChange) error {
		return c.update(MissionRecordRequest{Progress: &text})
	}); err != nil {
		t.Fatal(err)
	}
	entries, _, err := f.store.missionLedgerTail(ctx, "mission_target", 10)
	if err != nil || entries[len(entries)-1].Seq != 10 {
		t.Fatalf("sequence went back: %+v %v", entries, err)
	}
}

func TestSubscriptionCleanupMissionLedgerInBackups(t *testing.T) {
	for _, tc := range []struct{ name, prepare string }{
		{"现在的备份", ""},
		{"上一版的备份没有这张表", "DROP TABLE mission_ledger; UPDATE meta SET value='14' WHERE key='schema_version'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, backup := newCleanupFixture(t), newCleanupFixture(t)
			if err := backup.store.bindArchiveSources(backup.cfg); err != nil {
				t.Fatal(err)
			}
			seedCleanupMissions(t, backup.store)
			if _, err := backup.store.db.db.Exec(tc.prepare); err != nil {
				t.Fatal(err)
			}
			if err := backup.store.Close(); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(backup.dir, "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			f.write("state.db.snapshot.bak", data)
			f.queue(SubscriptionCleanupBackups)
			f.reopen(true)
			db, err := sql.Open("sqlite", filepath.Join(f.dir, "state.db.snapshot.bak"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			var left int
			if err := db.QueryRow("SELECT count(*) FROM inbox WHERE json_extract(data,'$.subscription_id')='target'").Scan(&left); err != nil || left != 0 {
				t.Fatalf("backup not cleaned: %d %v (%+v)", left, err, f.result())
			}
			if tc.prepare == "" {
				checkCleanedMissions(t, db)
			}
		})
	}
}

// 整份状态重写不能碰到台账，也不能丢掉归属。
func TestMissionOwnershipSurvivesFullSave(t *testing.T) {
	w := newMissionWorld(t)
	record := w.round(w.origin, "round-1", missionMessage("m1", "u-jia", "甲", "看下登录报错")).start("登录报错", "")
	if err := w.running("round-1").progress(record.ID, "已定位"); err != nil {
		t.Fatal(err)
	}
	next := "等样例"
	w.ownerDo("follow", record.ID, MissionOwnerRequest{On: boolPointer(true)})
	w.ownerDo("members", record.ID, MissionOwnerRequest{Change: "add", UserID: "u-yi", Name: "乙"})
	w.ownerDo("update", record.ID, MissionRecordRequest{Brief: &MissionBriefRequest{Next: &next}})
	want := *cloneMissionRecord(w.e.store.state.MissionRecords[record.ID])
	if err := w.e.store.Save(); err != nil {
		t.Fatal(err)
	}
	dir := copyDataDir(t, w.e.store.dataDir)
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	got := s.state.MissionRecords[record.ID]
	if got.OriginCCID != want.OriginCCID || got.OriginStandID != want.OriginStandID || !reflect.DeepEqual(got.Requester, want.Requester) ||
		!reflect.DeepEqual([]any{got.Follow, got.Members, got.Brief}, []any{want.Follow, want.Members, want.Brief}) {
		t.Fatalf("full save lost ownership: %+v", got)
	}
	if entries, _, err := s.missionLedgerTail(context.Background(), record.ID, 10); err != nil || len(entries) != 4 {
		t.Fatalf("full save touched the ledger: %+v %v", entries, err)
	}
	copied := cloneMissionRecord(got)
	copied.Requester.Source.Sender, copied.Follow.ReminderDays, copied.Members[0].Name, copied.Brief.Next = "改了副本", 99, "改了副本", "改了副本"
	if got.Requester.Source.Sender == "改了副本" || got.Follow.ReminderDays == 99 || got.Members[0].Name == "改了副本" || got.Brief.Next == "改了副本" {
		t.Fatal("clone shares its parts")
	}
}
