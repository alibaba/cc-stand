package tree

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (f *versionsFixture) propose(in ProposalInput) Proposal {
	f.Helper()
	p, err := f.versions.Propose(in)
	if err != nil {
		f.Fatalf("propose %s: %v", in.Path, err)
	}
	return p
}

func (f *versionsFixture) approve(id string) (Proposal, *Record, error) {
	f.Helper()
	return f.versions.Approve(id, func(path string, data []byte, ifMatch string) error {
		_, err := f.ws.WriteFile(path, data, ifMatch)
		return err
	})
}

func (f *versionsFixture) read(path string) Reading {
	f.Helper()
	reading, err := f.versions.Read(path)
	if err != nil {
		f.Fatal(err)
	}
	return reading
}

func (f *versionsFixture) wantFile(path, want string) {
	f.Helper()
	if got, _, err := f.ws.ReadFile(path); err != nil || string(got) != want {
		f.Errorf("%s = %q, %v, want %q", path, got, err, want)
	}
}

const tenLines = "一\n二\n三\n四\n五\n六\n七\n八\n九\n十\n"

func TestApproveMergesWithLaterEdits(t *testing.T) {
	f := newVersionsFixture(t)
	f.disk("资料/a.md", tenLines)
	f.disk("资料/b.md", "别的文档\n")
	base := f.read("资料/a.md")
	p := f.propose(ProposalInput{Path: "资料/a.md", Content: strings.Replace(tenLines, "十", "十 改", 1), Base: base.Commit, Reason: "补充\n说明", StandID: "root", ItemID: "i1"})

	// 提建议不影响正文、历史和正式的索引。
	f.wantFile("资料/a.md", tenLines)
	f.wantContents("资料/a.md", tenLines)
	pending, err := f.versions.Proposals("")
	if err != nil || len(pending) != 1 || pending[0].ID != p.ID || pending[0].Reason != "补充\n说明" || pending[0].StandID != "root" {
		t.Fatalf("pending = %#v, %v", pending, err)
	}
	if _, content, diff, err := f.versions.Proposal(p.ID); err != nil || !strings.HasSuffix(content, "十 改\n") || !strings.Contains(diff, "+十 改") {
		t.Errorf("proposal detail = %q %q %v", content, diff, err)
	}

	// 本人在这期间改了别的地方（还是在外部编辑器里改的）：两边都留下。
	f.disk("资料/a.md", strings.Replace(tenLines, "一", "一 本人改", 1))
	f.disk("资料/b.md", "别的文档也改了\n")
	got, record, err := f.approve(p.ID)
	merged := strings.Replace(strings.Replace(tenLines, "一", "一 本人改", 1), "十", "十 改", 1)
	if err != nil || got.Status != ProposalApplied || record.Err != nil || record.Commit == "" {
		t.Fatalf("approve = %#v %#v %v", got, record, err)
	}
	f.wantFile("资料/a.md", merged)
	f.wantFile("资料/b.md", "别的文档也改了\n")
	f.wantContents("资料/a.md", merged, strings.Replace(tenLines, "一", "一 本人改", 1), tenLines)
	if latest := f.history("资料/a.md")[0]; latest.Author != ActorStand || latest.Summary != "采纳建议：补充 说明" {
		t.Errorf("latest = %#v", latest)
	}

	// 重复批准、批准后再拒绝，都返回原来的结果，不再改正文。
	f.disk("资料/a.md", "之后又改了\n")
	if again, _, err := f.approve(p.ID); err != nil || again.Status != ProposalApplied {
		t.Errorf("second approve = %#v, %v", again, err)
	}
	if rejected, err := f.versions.Reject(p.ID); err != nil || rejected.Status != ProposalApplied {
		t.Errorf("reject after approve = %#v, %v", rejected, err)
	}
	f.wantFile("资料/a.md", "之后又改了\n")
	if pending, _ := f.versions.Proposals(""); len(pending) != 0 {
		t.Errorf("still pending: %#v", pending)
	}
	if mine, _ := f.versions.Proposals("i1"); len(mine) != 1 || mine[0].Status != ProposalApplied {
		t.Errorf("proposals of the round = %#v", mine)
	}
}

func TestApproveConflictsLeaveTheDocumentAlone(t *testing.T) {
	f := newVersionsFixture(t)
	f.disk("a.md", tenLines)
	base := f.read("a.md")
	propose := func() Proposal {
		return f.propose(ProposalInput{Path: "a.md", Content: strings.Replace(tenLines, "五", "五 建议", 1), Base: base.Commit})
	}
	conflict := func(name, id string) {
		t.Helper()
		if p, _, err := f.approve(id); !errors.Is(err, ErrProposalConflict) || p.Status != ProposalPending {
			t.Errorf("%s: approve = %#v, %v", name, p, err)
		}
	}
	p := propose()
	mine := strings.Replace(tenLines, "五", "五 本人", 1)
	f.disk("a.md", mine)
	conflict("same line", p.ID)
	f.wantFile("a.md", mine)
	if rejected, err := f.versions.Reject(p.ID); err != nil || rejected.Status != ProposalRejected {
		t.Errorf("reject = %#v, %v", rejected, err)
	}
	f.wantFile("a.md", mine)

	p = propose()
	f.rename("a.md", "b.md")
	conflict("renamed", p.ID)
	f.wantFile("b.md", mine)

	created := f.propose(ProposalInput{Path: "新.md", Content: "建议的\n"})
	f.disk("新.md", "本人先建了\n")
	conflict("already there", created.ID)
	f.wantFile("新.md", "本人先建了\n")
	if _, err := f.versions.Propose(ProposalInput{Path: "新.md", Content: "x"}); !errors.Is(err, ErrExists) {
		t.Errorf("create over an existing document: %v", err)
	}
}

func TestProposeNewDocumentAndReplace(t *testing.T) {
	f := newVersionsFixture(t)
	f.disk("已有.md", "旧\n")
	old := f.propose(ProposalInput{Path: "经验/回滚.md", Content: "第一稿\n", ItemID: "i1"})
	p := f.propose(ProposalInput{Path: "经验/回滚.md", Content: "第二稿\n", ItemID: "i1", Reason: "记下来"})
	other := f.propose(ProposalInput{Path: "经验/回滚.md", Content: "别的轮次\n", ItemID: "i2"})
	pending, _ := f.versions.Proposals("")
	if len(pending) != 2 || pending[0].ID == old.ID || pending[1].ID == old.ID {
		t.Errorf("the replaced proposal is still pending: %#v", pending)
	}
	if _, _, err := f.approve(p.ID); err != nil {
		t.Fatal(err)
	}
	f.wantFile("经验/回滚.md", "第二稿\n")
	f.wantFile("已有.md", "旧\n")
	if _, _, err := f.approve(other.ID); !errors.Is(err, ErrProposalConflict) {
		t.Errorf("second create = %v", err)
	}
	base := f.read("已有.md")
	for name, in := range map[string]ProposalInput{
		"unchanged": {Path: "已有.md", Content: "旧\n", Base: base.Commit}, "empty": {Path: "已有.md", Content: " \n", Base: base.Commit},
		"runtime file": {Path: "AGENTS.md", Content: "x"}, "memory": {Path: "memory/a.md", Content: "x"},
		"escape": {Path: "../a.md", Content: "x"}, "not markdown": {Path: "a.txt", Content: "x"}, "base": {Path: "已有.md", Content: "x", Base: "HEAD"},
	} {
		if _, err := f.versions.Propose(in); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, err := f.approve("../../heads/main"); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("bad id: %v", err)
	}
	if left, _ := os.ReadDir(f.versions.gitDir); len(left) > 0 {
		for _, entry := range left {
			if strings.HasPrefix(entry.Name(), "proposal-") {
				t.Errorf("leftover %s", entry.Name())
			}
		}
	}
}

// 正文写进去了、状态没换成就退出：再批准一次只补状态，不重复写。
func TestApproveAfterAnInterruptedApproval(t *testing.T) {
	f := newVersionsFixture(t)
	f.disk("a.md", tenLines)
	base := f.read("a.md")
	proposed := strings.Replace(tenLines, "三", "三 改", 1)
	p := f.propose(ProposalInput{Path: "a.md", Content: proposed, Base: base.Commit})
	f.disk("a.md", proposed)
	got, _, err := f.versions.Approve(p.ID, func(string, []byte, string) error {
		t.Error("wrote the document again")
		return nil
	})
	if err != nil || got.Status != ProposalApplied {
		t.Errorf("approve = %#v, %v", got, err)
	}
	// 写盘失败：建议还在，可以再试。
	p = f.propose(ProposalInput{Path: "a.md", Content: tenLines, Base: f.read("a.md").Commit})
	if _, _, err := f.versions.Approve(p.ID, func(string, []byte, string) error { return ErrConflict }); !errors.Is(err, ErrConflict) {
		t.Errorf("write failure = %v", err)
	}
	if _, _, err := f.approve(p.ID); err != nil {
		t.Errorf("retry = %v", err)
	}
	f.wantFile("a.md", tenLines)
}

func TestApproveUpdateRefIntegrity(t *testing.T) {
	f := newVersionsFixture(t)
	f.disk("a.md", tenLines)
	base := f.read("a.md")
	proposed := strings.Replace(tenLines, "二", "二 改", 1)
	p := f.propose(ProposalInput{Path: "a.md", Content: proposed, Base: base.Commit, Reason: "测试状态一致性"})

	// 1. update-ref 失败时，不得把 p.Status 错标为 applied，且必须返回错误。
	appliedLock := filepath.Join(f.versions.gitDir, "refs", "cc-stand", "proposals", "applied", p.ID+".lock")
	got, _, err := f.versions.Approve(p.ID, func(path string, data []byte, ifMatch string) error {
		if _, err := f.ws.WriteFile(path, data, ifMatch); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(appliedLock), 0o755); err != nil {
			return err
		}
		return os.WriteFile(appliedLock, nil, 0o600)
	})
	if !errors.Is(err, ErrVersions) || got.Status != ProposalPending {
		t.Fatalf("Approve with update-ref failure = (%+v, %v), want pending + ErrVersions", got, err)
	}
	if pending, _ := f.versions.Proposals(""); len(pending) != 1 || pending[0].ID != p.ID {
		t.Fatalf("expected proposal still pending after update-ref failure, got %#v", pending)
	}
	// 清掉锁后重试：正文已一致不再重盘，只补上状态。
	if err := os.Remove(appliedLock); err != nil {
		t.Fatal(err)
	}
	got, _, err = f.versions.Approve(p.ID, func(string, []byte, string) error {
		t.Error("unexpected rewrite on retry")
		return nil
	})
	if err != nil || got.Status != ProposalApplied {
		t.Fatalf("retry Approve = (%+v, %v), want applied", got, err)
	}

	// 2. s.commit 失败时，update-ref 仍应独立执行并成功将状态置为 applied，同时 record.Err 保留提交失败告警。
	base2 := f.read("a.md")
	proposed2 := strings.Replace(proposed, "四", "四 改", 1)
	p2 := f.propose(ProposalInput{Path: "a.md", Content: proposed2, Base: base2.Commit, Reason: "提交失败时仍更新引用"})
	mainLock := filepath.Join(f.versions.gitDir, "refs", "heads", "main.lock")
	got2, rec2, err := f.versions.Approve(p2.ID, func(path string, data []byte, ifMatch string) error {
		if _, err := f.ws.WriteFile(path, data, ifMatch); err != nil {
			return err
		}
		return os.WriteFile(mainLock, nil, 0o600)
	})
	_ = os.Remove(mainLock)
	if err != nil || got2.Status != ProposalApplied {
		t.Fatalf("Approve when commit failed = (%+v, %+v, %v), want applied + nil err", got2, rec2, err)
	}
	if rec2 == nil || rec2.Err == nil {
		t.Fatalf("expected record.Err when commit failed, got %+v", rec2)
	}
	if pending, _ := f.versions.Proposals(""); len(pending) != 0 {
		t.Fatalf("expected no pending proposals after independent update-ref, got %#v", pending)
	}
}

func TestProposalReasonStripsControlChars(t *testing.T) {
	f := newVersionsFixture(t)
	f.disk("资料/安全.md", "旧正文\n")
	base := f.read("资料/安全.md")
	rawReason := "更新\x1e注入\x1f分隔\x00空字节"
	p := f.propose(ProposalInput{
		Path:    "资料/安全.md",
		Content: "新正文\n",
		Base:    base.Commit,
		Reason:  rawReason,
		StandID: RootID,
		ItemID:  "round-ctrl",
	})
	for _, ch := range []string{"\x1e", "\x1f", "\x00"} {
		if strings.Contains(p.Reason, ch) {
			t.Fatalf("Proposal.Reason still contains control char %q: %q", ch, p.Reason)
		}
	}
	got, rec, err := f.approve(p.ID)
	if err != nil || got.Status != ProposalApplied || rec == nil || rec.Err != nil || rec.Commit == "" {
		t.Fatalf("approve = %+v %+v %v", got, rec, err)
	}
	versions, versioned, err := f.versions.History("资料/安全.md", 10)
	if err != nil || !versioned || len(versions) == 0 {
		t.Fatalf("History broken after control chars in reason: %v, %v, %v", versions, versioned, err)
	}
	if _, _, _, err := f.versions.Show("资料/安全.md", versions[0].Commit); err != nil {
		t.Fatalf("Show failed: %v", err)
	}
	if _, _, err := f.versions.Origin("资料/安全.md"); err != nil {
		t.Fatalf("Origin failed: %v", err)
	}
	changes, err := f.versions.RecentChanges()
	if err != nil || changes["资料/安全.md"].Commit != versions[0].Commit {
		t.Fatalf("RecentChanges failed: %#v, %v", changes, err)
	}
	if rev, err := f.versions.DocContentRevision("资料/安全.md", time.Now().Add(time.Minute), 0); err != nil || rev.Commit != versions[0].Commit {
		t.Fatalf("DocContentRevision failed: %#v, %v", rev, err)
	}
}
