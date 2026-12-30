package tree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func (f *versionsFixture) stand(parent, name string) Stand {
	f.Helper()
	stand, err := f.ws.CreateStand(parent, name, "")
	if err != nil {
		f.Fatal(err)
	}
	return stand
}

func (f *versionsFixture) assign(standID string, paths ...string) {
	f.Helper()
	if _, err := f.ws.SetKnowledge(standID, paths); err != nil {
		f.Fatalf("assign %v: %v", paths, err)
	}
}

func (f *versionsFixture) scope(standID string) DocScope {
	f.Helper()
	stands, err := f.ws.Stands()
	if err != nil {
		f.Fatal(err)
	}
	refs, err := f.ws.Knowledge(standID)
	if err != nil {
		f.Fatal(err)
	}
	shared, err := f.ws.SharedKnowledge()
	if err != nil {
		f.Fatal(err)
	}
	scope, err := f.versions.StandDocs(stands, standID, append(refs, shared...))
	if err != nil {
		f.Fatal(err)
	}
	return scope
}

func (f *versionsFixture) wantDocs(standID string, want ...string) {
	f.Helper()
	if got := f.scope(standID).Docs; !reflect.DeepEqual(got, want) {
		f.Errorf("docs of %s = %q, want %q", standID, got, want)
	}
}

func TestStandDocs(t *testing.T) {
	f := newVersionsFixture(t)
	service := f.stand("", "客服")
	refund := f.stand("客服", "退款")
	for _, path := range []string{
		"资料/发布.md", "资料/深/一层.md", "资料/图.png", "根.md", "AGENTS.md", "memory/a.md", "conversations/群/笔记.md",
		"客服/话术.md", "客服/memory/b.md", "客服/事项/MEMORY.md", "客服/事项/产出.md", "客服/退款/规则.md",
	} {
		f.disk(path, "x")
	}
	// 自己目录底下的，不含别的 Stand 的、运行时文件和工作子目录。
	f.wantDocs(RootID, "根.md", "资料/发布.md", "资料/深/一层.md")
	f.wantDocs(service.ID, "客服/话术.md")
	f.wantDocs(refund.ID, "客服/退款/规则.md")

	// 指定的文件夹动态包含里面的，指定的单篇只有那一篇；同一篇不重复。
	f.assign(refund.ID, "资料/深", "客服/话术.md", "资料/深/一层.md", "资料/深")
	f.wantDocs(refund.ID, "客服/话术.md", "客服/退款/规则.md", "资料/深/一层.md")
	f.disk("资料/深/新的.md", "x")
	f.wantDocs(refund.ID, "客服/话术.md", "客服/退款/规则.md", "资料/深/一层.md", "资料/深/新的.md")
	scope := f.scope(refund.ID)
	for path, want := range map[string]bool{"客服/退款/新.md": true, "资料/深/新.md": true, "资料/新.md": false, "客服/新.md": false} {
		if scope.CanCreate(path) != want {
			t.Errorf("CanCreate(%s) = %v", path, !want)
		}
	}
	if f.scope(RootID).CanCreate("客服/新.md") {
		t.Error("the root stand can create inside another stand")
	}

	// 应用内改名、移动，指定的跟着变；连 Stand 自己改名也一样。
	f.rename("资料", "文档")
	if _, err := f.ws.Move("文档/深", ""); err != nil {
		t.Fatal(err)
	}
	name := "售后"
	if _, err := f.ws.UpdateStand(service.ID, StandPatch{Name: &name}); err != nil {
		t.Fatal(err)
	}
	f.wantDocs(refund.ID, "售后/话术.md", "售后/退款/规则.md", "深/一层.md", "深/新的.md")

	// 在外面移走的算找不到，不影响别的；原样再存一次也不丢。
	if err := os.Rename(filepath.Join(f.dataDir, "workspace", "深"), filepath.Join(f.dataDir, "别处")); err != nil {
		t.Fatal(err)
	}
	if got := f.scope(refund.ID).Missing; !reflect.DeepEqual(got, []string{"深", "深/一层.md"}) {
		t.Errorf("missing = %q", got)
	}
	f.assign(refund.ID, "深", "深/一层.md", "售后/话术.md")
	for _, bad := range []string{"没有.md", "", "../外面", "售后/AGENTS.md", "售后/事项", "conversations"} {
		if _, err := f.ws.SetKnowledge(refund.ID, []string{bad}); err == nil {
			t.Errorf("assigned %q", bad)
		}
	}
}

func TestSearchAndRead(t *testing.T) {
	f := newVersionsFixture(t)
	f.disk("资料/发布计划.md", "# 发布\n\n周五上线，回滚找值班同学。\nRelease 之前先跑测试。\n")
	f.disk("资料/值班.md", "本周值班：小王\n")
	f.disk("资料/其他.md", "无关 a.b 内容\n")
	f.disk("memory/值班.md", "记忆不参与搜索")
	f.disk("资料/导出.md", "表 cf\\_order\\_item，T\\+1 对账，路径 C:\\dir，a^b[0]\n")
	docs := f.scope(RootID).Docs
	search := func(terms ...string) (paths []string) {
		t.Helper()
		hits, err := f.versions.Search(context.Background(), docs, terms, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, hit := range hits {
			paths = append(paths, hit.Path)
		}
		return paths
	}
	for _, test := range []struct{ terms, want []string }{
		{[]string{"值班"}, []string{"资料/值班.md", "资料/发布计划.md"}},         // 标题命中的在前
		{[]string{"值班", "回滚"}, []string{"资料/发布计划.md", "资料/值班.md"}},   // 命中词多的在前
		{[]string{"release"}, []string{"资料/发布计划.md"}},                // 不分大小写
		{[]string{"a.b"}, []string{"资料/其他.md"}},                      // 按字面，不是正则
		{[]string{"-x", "*"}, nil}, {[]string{" "}, nil}, {nil, nil}, // 像参数的词不出错
		// 导出的文档里标点是转义过的，按平常的写法也搜得到
		{[]string{"cf_order_item"}, []string{"资料/导出.md"}}, {[]string{`cf\_order`}, []string{"资料/导出.md"}},
		{[]string{"T+1"}, []string{"资料/导出.md"}}, {[]string{`c:\dir`}, []string{"资料/导出.md"}}, {[]string{"A^b[0]"}, []string{"资料/导出.md"}},
		{[]string{"cf.order"}, nil}, {[]string{"T1"}, nil}, {[]string{"[", "("}, []string{"资料/导出.md"}},
	} {
		if got := search(test.terms...); !reflect.DeepEqual(got, test.want) {
			t.Errorf("Search(%q) = %q, want %q", test.terms, got, test.want)
		}
	}
	hits, _ := f.versions.Search(context.Background(), docs, []string{"回滚"}, 10)
	if len(hits) != 1 || !reflect.DeepEqual(hits[0].Lines, []string{"3: 周五上线，回滚找值班同学。"}) {
		t.Errorf("hits = %#v", hits)
	}

	// 读的就是记下的那一版；读完再改，那一版的内容不变。
	first, err := f.versions.Read("资料/值班.md")
	if err != nil || first.Commit == "" || first.Content != "本周值班：小王\n" || time.Since(first.Time) > time.Hour {
		t.Fatalf("Read = %#v, %v", first, err)
	}
	if again, _ := f.versions.Read("资料/值班.md"); again.Commit != first.Commit {
		t.Errorf("reading twice recorded another version")
	}
	f.disk("资料/值班.md", "本周值班：小李\n")
	second, err := f.versions.Read("资料/值班.md")
	if err != nil || second.Commit == first.Commit || second.Content != "本周值班：小李\n" {
		t.Errorf("Read after an outside change = %#v, %v", second, err)
	}
	f.rename("资料/值班.md", "排班.md")
	if content, err := f.versions.At("资料/值班.md", first.Commit); err != nil || content != first.Content {
		t.Errorf("At = %q, %v", content, err)
	}
	for _, bad := range []string{"AGENTS.md", "../x.md", "memory/值班.md", "资料"} {
		if _, err := f.versions.Read(bad); err == nil {
			t.Errorf("read %s", bad)
		}
		if _, err := f.versions.At(bad, first.Commit); err == nil {
			t.Errorf("At %s", bad)
		}
	}
	if _, err := f.versions.At("资料/值班.md", "HEAD"); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("At HEAD error = %v", err)
	}
	// 版本库用不了时照样能读，只是没有版本。
	if err := os.RemoveAll(f.versions.gitDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.versions.gitDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.versions.ready = false
	if got, err := f.versions.Read("资料/排班.md"); err != nil || got.Commit != "" || got.Content != "本周值班：小李\n" {
		t.Errorf("Read without a repository = %#v, %v", got, err)
	}
}

func TestSearchManyDocuments(t *testing.T) {
	f := newVersionsFixture(t)
	for i := range 400 {
		f.disk("资料/"+strings.Repeat("长", 20)+"/"+strings.Repeat("名", 10)+string(rune('一'+i))+".md", "内容 目标\n")
	}
	docs := f.scope(RootID).Docs
	hits, err := f.versions.Search(context.Background(), docs, []string{"目标"}, 1000)
	if err != nil || len(hits) != 400 {
		t.Errorf("hits = %d, %v", len(hits), err)
	}
}

func TestSharedKnowledge(t *testing.T) {
	f := newVersionsFixture(t)
	named := f.stand("", "客服")
	unnamed, _, err := f.ws.EnsureConversationStand("conv", "项目群")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"公开/a.md", "公开/b.md", "内部/c.md", "手册.md"} {
		f.disk(path, "x")
	}
	share := func(paths ...string) {
		t.Helper()
		if _, err := f.ws.SetSharedKnowledge(paths); err != nil {
			t.Fatal(err)
		}
	}
	wantShared := func(want ...string) {
		t.Helper()
		if got, err := f.ws.SharedKnowledge(); err != nil || strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("shared = %q, %v, want %q", got, err, want)
		}
	}
	f.wantDocs(unnamed.ID)
	share("公开", "手册.md")
	// 没起名的、有名字的、以后新建的都能查；自己另外指定的互不影响。
	f.wantDocs(unnamed.ID, "公开/a.md", "公开/b.md", "手册.md")
	f.assign(named.ID, "内部")
	f.wantDocs(named.ID, "公开/a.md", "公开/b.md", "内部/c.md", "手册.md")
	f.wantDocs(f.stand("", "新来的").ID, "公开/a.md", "公开/b.md", "手册.md")
	if !f.scope(unnamed.ID).CanCreate("公开/新.md") || f.scope(unnamed.ID).CanCreate("内部/新.md") {
		t.Error("new documents may only go into shared folders")
	}
	f.assign(RootID, "客服")
	wantShared("公开", "手册.md") // 根 Stand 自己的名单和公开的名单在一个文件里，互不覆盖

	f.rename("公开", "对外")
	wantShared("对外", "手册.md")

	// 删掉再在原处新建一份，不能自动公开；撤销删除才恢复。
	id, err := f.ws.Remove("手册.md")
	if err != nil {
		t.Fatal(err)
	}
	wantShared("对外")
	f.disk("手册.md", "另一份，不该公开")
	f.wantDocs(unnamed.ID, "对外/a.md", "对外/b.md")
	if err := os.Remove(filepath.Join(f.dataDir, "workspace", "手册.md")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.ws.Unremove(id); err != nil {
		t.Fatal(err)
	}
	wantShared("对外", "手册.md")
	// 删上层文件夹也一样。
	f.disk("上层/里面.md", "x")
	share("上层/里面.md")
	if _, err := f.ws.Remove("上层"); err != nil {
		t.Fatal(err)
	}
	wantShared()
	for _, bad := range []string{"", "AGENTS.md", "memory", "没有.md"} {
		if _, err := f.ws.SetSharedKnowledge([]string{bad}); err == nil {
			t.Errorf("shared %q", bad)
		}
	}
}

func TestSymlinkEscapeAndRuntimeBypassRejected(t *testing.T) {
	f := newVersionsFixture(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.md"), []byte("top secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.disk("memory/notes.md", "private memory\n")
	f.disk("资料/正常.md", "normal doc\n")

	wsRoot := filepath.Join(f.dataDir, "workspace")
	if err := os.Symlink(outside, filepath.Join(wsRoot, "escape")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink(filepath.Join(wsRoot, "memory"), filepath.Join(wsRoot, "linkmem")); err != nil {
		t.Skip(err)
	}
	stand := f.stand("", "评审")

	// 1. SetKnowledge / SetSharedKnowledge 拒绝越界符号链接与指向 memory/ 的符号链接目录及其子文件。
	for _, bad := range []string{"escape", "escape/secret.md", "linkmem", "linkmem/notes.md"} {
		if _, err := f.ws.SetKnowledge(stand.ID, []string{bad}); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("SetKnowledge(%q) = %v, want ErrInvalidPath", bad, err)
		}
		if _, err := f.ws.SetSharedKnowledge([]string{bad}); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("SetSharedKnowledge(%q) = %v, want ErrInvalidPath", bad, err)
		}
	}

	// 2. 即便 knowledge.yaml 被手改直接写入这些路径，StandDocs 也必须把它们排除在 Docs 和 CanCreate 之外。
	stands, err := f.ws.Stands()
	if err != nil {
		t.Fatal(err)
	}
	scope, err := f.versions.StandDocs(stands, stand.ID, []string{"escape", "escape/secret.md", "linkmem", "linkmem/notes.md", "资料/正常.md"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(scope.Docs, []string{"资料/正常.md"}) {
		t.Errorf("StandDocs leaked symlink docs: %q", scope.Docs)
	}
	for _, bad := range []string{"escape/new.md", "linkmem/new.md"} {
		if scope.CanCreate(bad) {
			t.Errorf("StandDocs CanCreate(%q) = true, want false", bad)
		}
	}

	// 3. Read 与 DocContentRevision 均以 ErrInvalidPath 拒绝（绝不回退到 os.ReadFile 读出工作区外文件或 memory/）。
	for _, bad := range []string{"escape/secret.md", "linkmem/notes.md"} {
		if _, err := f.versions.Read(bad); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("Read(%q) = %v, want ErrInvalidPath", bad, err)
		}
		if _, err := f.versions.DocContentRevision(bad, time.Now(), 0); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("DocContentRevision(%q) = %v, want ErrInvalidPath", bad, err)
		}
		if _, err := f.versions.CheckDoc(bad); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("CheckDoc(%q) = %v, want ErrInvalidPath", bad, err)
		}
	}
}
