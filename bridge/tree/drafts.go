package tree

import (
	"os"
	"path/filepath"
	"sync"
	"time"
)

// 自动保存：边写边存时每次都记一版，历史就没法看了。所以只写文件，停下来一会儿再合成一版；
// 一直不停也隔一段时间记一次。别的改动、看历史、恢复和退出之前都会先记下。

const (
	draftIdle    = time.Minute
	draftMost    = 10 * time.Minute
	draftSummary = "编辑"
)

type drafts struct {
	mu         sync.Mutex
	idle, most time.Duration
	byPath     map[string]*draft
}

type draft struct {
	etag  string // 最后一次自动保存的内容；磁盘上的不是它，说明之后被别处改过
	since time.Time
	timer *time.Timer
}

func (d *drafts) has(rel, etag string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	item := d.byPath[rel]
	return item != nil && item.etag == etag
}

// put 记下一次自动保存，并重新计时；到点调用 flush。
func (d *drafts) put(rel, etag string, flush func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.byPath == nil {
		d.byPath = map[string]*draft{}
	}
	item := d.byPath[rel]
	if item == nil {
		item = &draft{since: time.Now()}
		d.byPath[rel] = item
	} else {
		item.timer.Stop()
	}
	item.etag = etag
	item.timer = time.AfterFunc(max(0, min(d.idle, d.most-time.Since(item.since))), flush)
}

// take 取走一份文档的记录；返回磁盘上的内容是不是它最后一次自动保存的。
func (d *drafts) take(rel, etag string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	item := d.byPath[rel]
	if item == nil {
		return false
	}
	item.timer.Stop()
	delete(d.byPath, rel)
	return item.etag == etag
}

func (d *drafts) paths() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, 0, len(d.byPath))
	for rel := range d.byPath {
		out = append(out, rel)
	}
	return out
}

// TrackDraft 执行一次自动保存。编辑开始时先记下原来的内容，之后只写文件，停下来再记一版。
func (v *Versions) TrackDraft(path string, change func() (string, error)) (*Record, error) {
	if v == nil {
		_, err := change()
		return nil, err
	}
	rel := v.realPath(path)
	var record *Record
	if docs := v.docs(rel); len(docs) > 0 && !v.drafts.has(rel, v.etag(rel)) {
		s := &gitSession{v: v}
		s.snapshot(docs)
		record = s.record("")
		s.close()
	}
	if _, err := change(); err != nil {
		return nil, err
	}
	rel = v.realPath(path) // 刚建出来的，这时才认得出真实位置
	if len(v.docs(rel)) == 0 {
		return nil, nil
	}
	v.drafts.put(rel, v.etag(rel), func() { v.flush(rel) })
	return record, nil
}

// flush 把一份自动保存过的文档记成一版。
func (v *Versions) flush(rel string) {
	if !v.drafts.take(rel, v.etag(rel)) {
		return // 之后被别处改过：等下次改动时按「不知道是谁改的」记
	}
	s := &gitSession{v: v}
	defer s.close()
	s.record(s.commit(ActorOwner, draftSummary, []string{rel}))
}

// Close 在退出前记下还没记的自动保存。
func (v *Versions) Close() {
	if v == nil {
		return
	}
	for _, rel := range v.drafts.paths() {
		v.flush(rel)
	}
}

// etag 是磁盘上一份文档现在的内容指纹；读不到时为空。
func (v *Versions) etag(rel string) string {
	data, err := os.ReadFile(filepath.Join(v.root, rel))
	if err != nil {
		return ""
	}
	return contentETag(data)
}
