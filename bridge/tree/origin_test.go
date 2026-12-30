package tree

import (
	"os"
	"testing"
)

func TestOriginAndRecentChanges(t *testing.T) {
	f := newVersionsFixture(t)
	origin := func(path string) (created, updated Version) {
		t.Helper()
		c, u, err := f.versions.Origin(path)
		if err != nil || c == nil || u == nil {
			t.Fatalf("origin of %s = %v %v %v", path, c, u, err)
		}
		return *c, *u
	}
	f.save("资料/本人.md", tenLines)
	if created, updated := origin("资料/本人.md"); created.Author != ActorOwner || created.Proposal != nil || updated.Commit != created.Commit {
		t.Errorf("owner document = %#v %#v", created, updated)
	}

	// Stand 新建的：哪个 Stand、哪个对话、为什么。
	p := f.propose(ProposalInput{Path: "资料/值班.md", Content: "小王\n", Reason: "群里定的", StandID: "s1", StandName: "客服", Conversation: "产品群", SubscriptionID: "sub-1", ItemID: "i1"})
	if _, _, err := f.approve(p.ID); err != nil {
		t.Fatal(err)
	}
	created, _ := origin("资料/值班.md")
	if created.Author != ActorStand || created.Proposal == nil || created.Proposal.StandName != "客服" || created.Proposal.Conversation != "产品群" || created.Proposal.Reason != "群里定的" {
		t.Errorf("stand document = %#v", created)
	}

	// 改名、移动之后出处还在，也不算改了内容。
	f.rename("资料/值班.md", "排班.md")
	if created, updated := origin("资料/排班.md"); created.Proposal == nil || updated.Commit != created.Commit {
		t.Errorf("after rename = %#v %#v", created, updated)
	}
	f.save("资料/排班.md", "小李\n")
	if created, updated := origin("资料/排班.md"); created.Author != ActorStand || updated.Author != ActorOwner {
		t.Errorf("after an edit = %#v %#v", created, updated)
	}

	// 原来的名字被另一份文档占用，两份不混。
	f.save("资料/值班.md", "另一份\n")
	base := f.read("资料/本人.md")
	p = f.propose(ProposalInput{Path: "资料/本人.md", Content: tenLines + "十一\n", Base: base.Commit, Reason: "补一行", StandName: "评审"})
	if _, _, err := f.approve(p.ID); err != nil {
		t.Fatal(err)
	}
	f.disk("外部.md", "没记过版本")
	f.rename("资料", "文档")
	changes, err := f.versions.RecentChanges()
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]Actor{"文档/排班.md": ActorOwner, "文档/值班.md": ActorOwner, "文档/本人.md": ActorStand} {
		if changes[path].Author != want {
			t.Errorf("latest change of %s = %#v", path, changes[path])
		}
	}
	if len(changes) != 3 || changes["文档/本人.md"].Proposal == nil || changes["文档/本人.md"].Proposal.Reason != "补一行" {
		t.Errorf("changes = %#v", changes)
	}
	for _, path := range []string{"外部.md", "AGENTS.md"} {
		if created, updated, err := f.versions.Origin(path); created != nil || updated != nil || err != nil {
			t.Errorf("origin of %s = %v %v %v", path, created, updated, err)
		}
	}
}

// 只是打开页面看一眼，不建版本库；没装 Git 时也不报错。
func TestLookingDoesNotCreateTheRepository(t *testing.T) {
	f := newVersionsFixture(t)
	f.disk("资料/a.md", "x")
	t.Setenv("PATH", t.TempDir())
	if created, updated, err := f.versions.Origin("资料/a.md"); created != nil || updated != nil || err != nil {
		t.Errorf("origin = %v %v %v", created, updated, err)
	}
	if changes, err := f.versions.RecentChanges(); len(changes) != 0 || err != nil {
		t.Errorf("changes = %v, %v", changes, err)
	}
	if proposals, err := f.versions.Proposals(""); len(proposals) != 0 || err != nil {
		t.Errorf("proposals = %v, %v", proposals, err)
	}
	if _, err := os.Stat(f.versions.gitDir); !os.IsNotExist(err) {
		t.Errorf("the repository was created: %v", err)
	}
}

func TestRecentChangesExcludesDeletedAfterRename(t *testing.T) {
	f := newVersionsFixture(t)
	remove := func(path string) {
		t.Helper()
		_, err := f.versions.Track(path, "删除", ActorOwner, func() (string, error) {
			_, err := f.ws.Remove(path)
			return path, err
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// 1. 编辑 a.md -> 改名 b.md -> 删除 b.md：RecentChanges 不得泄漏已删的 b.md。
	f.save("资料/a.md", "内容 A\n")
	f.rename("资料/a.md", "b.md")
	remove("资料/b.md")

	// 2. 连续改名再删除：x.md -> y.md -> z.md -> 删除 z.md。
	f.save("资料/x.md", "内容 X\n")
	f.rename("资料/x.md", "y.md")
	f.rename("资料/y.md", "z.md")
	remove("资料/z.md")

	// 3. 改名后旧名被新文档复用，再删改名后的文档：只保留新文档 c.md，不泄漏已删的 d.md。
	f.save("资料/c.md", "旧 C\n")
	f.rename("资料/c.md", "d.md")
	f.save("资料/c.md", "新 C\n")
	remove("资料/d.md")

	changes, err := f.versions.RecentChanges()
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{"资料/a.md", "资料/b.md", "资料/x.md", "资料/y.md", "资料/z.md", "资料/d.md"} {
		if _, exists := changes[leaked]; exists {
			t.Errorf("RecentChanges leaked deleted path %s: %#v", leaked, changes)
		}
	}
	if len(changes) != 1 || changes["资料/c.md"].Commit == "" {
		t.Errorf("expected only recreated 资料/c.md in RecentChanges, got %#v", changes)
	}
}

func TestRecentChangesResolvesRestoredFromAnchor(t *testing.T) {
	f := newVersionsFixture(t)
	f.save("资料/文档.md", "原始正文\n")
	wantCommit := f.history("资料/文档.md")[0].Commit

	var trashID string
	rec, err := f.versions.Track("资料/文档.md", "删除", ActorOwner, func() (string, error) {
		var err error
		trashID, err = f.ws.Remove("资料/文档.md")
		return "资料/文档.md", err
	})
	if err != nil || rec == nil || rec.Before == "" {
		t.Fatalf("remove = %#v, %v", rec, err)
	}
	if err := f.ws.SetTrashAnchor(trashID, rec.Before); err != nil {
		t.Fatal(err)
	}
	// 同路径出现另一份文档并删除，确保 RecentChanges 沿 Restored-From 锚点回溯而不混入中间文档。
	f.save("资料/文档.md", "中间无关文档\n")
	if _, err := f.versions.Track("资料/文档.md", "删除", ActorOwner, func() (string, error) {
		_, err := f.ws.Remove("资料/文档.md")
		return "资料/文档.md", err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.versions.TrackUnremove(ActorOwner, func() (string, string, error) {
		entry, anchor, err := f.ws.Unremove(trashID)
		return entry.Path, anchor, err
	}); err != nil {
		t.Fatal(err)
	}

	changes, err := f.versions.RecentChanges()
	if err != nil {
		t.Fatal(err)
	}
	got, ok := changes["资料/文档.md"]
	if !ok {
		t.Fatalf("missing restored doc in RecentChanges: %#v", changes)
	}
	if got.Commit != wantCommit || got.Summary == "撤销删除" {
		t.Fatalf("RecentChanges[资料/文档.md] = %#v, want pre-delete commit %s", got, wantCommit)
	}
}
