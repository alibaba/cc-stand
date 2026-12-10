package bridge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// fakeGIFBytes is the smallest payload http.DetectContentType sniffs as
// image/gif. Fake downloads must emit real image magic because
// prepareMessageAttachments now rejects a body that is not an image, and the
// header is plain ASCII so a POSIX sh script can printf it.
const fakeGIFBytes = "GIF89a-fake-image-bytes"

// countingDWSBin writes a fake dws that records every download-media call to
// counterPath and otherwise succeeds. It materializes the --output file because
// prepareMessageAttachments now treats a missing/empty/non-image file as a
// failed download.
func countingDWSBin(t *testing.T, counterPath string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	script := "#!/bin/sh\nout=''\nprev=''\nfor a in \"$@\"; do\n" +
		"  if [ \"$prev\" = --output ]; then out=\"$a\"; fi\n" +
		"  if [ \"$a\" = download-media ]; then echo x >> '" + counterPath + "'; fi\n" +
		"  prev=\"$a\"\ndone\n" +
		"if [ -n \"$out\" ]; then printf '" + fakeGIFBytes + "' > \"$out\"; fi\n" +
		"echo '{\"result\":{}}'\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// nonImageDWSBin writes a fake dws that exits 0 and materializes a NON-empty
// --output file holding an HTML error page. This is the second half of the
// "exit 0 but nothing usable" family: a size check alone accepts it, and the
// prompt would then claim the picture was attached while the agent hand-off
// silently drops it.
func nonImageDWSBin(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	script := "#!/bin/sh\nout=''\nprev=''\nfor a in \"$@\"; do\n" +
		"  if [ \"$prev\" = --output ]; then out=\"$a\"; fi\n" +
		"  prev=\"$a\"\ndone\n" +
		"if [ -n \"$out\" ]; then printf '<html><body>403 forbidden</body></html>' > \"$out\"; fi\n" +
		"echo '{\"result\":{}}'\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// silentDWSBin writes a fake dws that exits 0 for download-media without
// materializing the --output file, reproducing the "reported success but wrote
// nothing" behaviour observed from the real binary.
func silentDWSBin(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	script := "#!/bin/sh\necho '{\"result\":{}}'\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func downloadCount(t *testing.T, counterPath string) int {
	t.Helper()
	b, err := os.ReadFile(counterPath)
	if err != nil {
		return 0
	}
	return strings.Count(string(b), "x")
}

// TestMediaBudgetCapsDownloads verifies that one poll cycle never downloads
// more than the media budget, and skipped images are marked (not fetched) so
// the message text and cursor can still progress.
func TestMediaBudgetCapsDownloads(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second}}
	e := NewEngine(cfg, store)

	counter := filepath.Join(dir, "calls.txt")
	adapter := dingtalkdws.New(singleProfileTestOptions(countingDWSBin(t, counter)))
	sub := dingconfig.SubscriptionConfig{ID: "sub1", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "user", Target: "u1"}}

	msg := platformapi.Message{ID: "m1", OpenMessageID: "m1", ConversationID: "c1"}
	for i := 0; i < 5; i++ {
		msg.Attachments = append(msg.Attachments, platformapi.Attachment{Kind: "image", ResourceID: "r"})
	}
	msgs := []platformapi.Message{msg}

	budget := 2
	e.prepareMessagesAttachmentsOpts(context.Background(), sub, adapter, msgs, downloadOpts{budget: &budget, perFile: 5 * time.Second})

	if got := downloadCount(t, counter); got != 2 {
		t.Errorf("download attempts = %d, want 2 (budget cap)", got)
	}
	if budget != 0 {
		t.Errorf("budget = %d, want 0 (fully consumed)", budget)
	}
	skipped := 0
	for _, att := range msgs[0].Attachments {
		if att.Error == "media budget exhausted this cycle" {
			skipped++
		}
	}
	if skipped != 3 {
		t.Errorf("skipped attachments = %d, want 3", skipped)
	}
}

// TestMediaUnlimitedWhenNoBudget verifies on-demand callers (zero downloadOpts)
// are not capped.
func TestMediaUnlimitedWhenNoBudget(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second}}
	e := NewEngine(cfg, store)

	counter := filepath.Join(dir, "calls.txt")
	adapter := dingtalkdws.New(singleProfileTestOptions(countingDWSBin(t, counter)))
	sub := dingconfig.SubscriptionConfig{ID: "sub1", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "user", Target: "u1"}}

	msg := platformapi.Message{ID: "m1", OpenMessageID: "m1", ConversationID: "c1"}
	for i := 0; i < 4; i++ {
		msg.Attachments = append(msg.Attachments, platformapi.Attachment{Kind: "image", ResourceID: "r"})
	}
	e.prepareMessagesAttachments(context.Background(), sub, adapter, []platformapi.Message{msg})

	if got := downloadCount(t, counter); got != 4 {
		t.Errorf("download attempts = %d, want 4 (unlimited)", got)
	}
}

func newBudgetTestEngine(t *testing.T) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second}}
	return NewEngine(cfg, store), dir
}

func imageMsg(id string, n int) platformapi.Message {
	m := platformapi.Message{ID: id, OpenMessageID: id, ConversationID: "c1"}
	for i := 0; i < n; i++ {
		m.Attachments = append(m.Attachments, platformapi.Attachment{Kind: "image", ResourceID: "r"})
	}
	return m
}

// TestDownloadCtxDecoupledFromPollCtx verifies a per-file download context is
// derived from context.Background (alive) when perFile>0, so a blown poll
// deadline can neither kill it nor leak into it; with perFile==0 it inherits
// the caller's (poll) context as-is.
func TestDownloadCtxDecoupledFromPollCtx(t *testing.T) {
	e, _ := newBudgetTestEngine(t)
	pollCtx, cancel := context.WithCancel(context.Background())
	cancel() // poll deadline already blown

	dctx, dcancel := e.downloadCtx(pollCtx, downloadOpts{perFile: time.Second})
	defer dcancel()
	if dctx.Err() != nil {
		t.Errorf("perFile>0: download ctx should be live, got err=%v", dctx.Err())
	}

	dctx2, dcancel2 := e.downloadCtx(pollCtx, downloadOpts{})
	defer dcancel2()
	if dctx2.Err() == nil {
		t.Error("perFile==0: download ctx should inherit the canceled poll ctx")
	}
}

// TestMediaBudgetSurvivesCanceledPollCtx verifies a budgeted download still runs
// (and succeeds) even when the shared poll ctx is already canceled, because the
// per-file timeout decouples it from the poll deadline.
func TestMediaBudgetSurvivesCanceledPollCtx(t *testing.T) {
	e, dir := newBudgetTestEngine(t)
	counter := filepath.Join(dir, "calls.txt")
	adapter := dingtalkdws.New(singleProfileTestOptions(countingDWSBin(t, counter)))
	sub := dingconfig.SubscriptionConfig{ID: "sub1", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "user", Target: "u1"}}
	msg := imageMsg("m1", 1)

	pollCtx, cancel := context.WithCancel(context.Background())
	cancel()

	budget := 5
	e.prepareMessageAttachmentsOpts(pollCtx, sub, adapter, &msg, downloadOpts{budget: &budget, perFile: 5 * time.Second})

	if got := downloadCount(t, counter); got != 1 {
		t.Errorf("download attempts = %d, want 1 despite canceled poll ctx", got)
	}
	if msg.Attachments[0].Error != "" {
		t.Errorf("download should succeed on its own ctx, got error %q", msg.Attachments[0].Error)
	}
}

// TestMediaBudgetSharedAcrossMessages verifies the per-cycle budget is shared
// across all messages in the cycle (not reset per message).
func TestMediaBudgetSharedAcrossMessages(t *testing.T) {
	e, dir := newBudgetTestEngine(t)
	counter := filepath.Join(dir, "calls.txt")
	adapter := dingtalkdws.New(singleProfileTestOptions(countingDWSBin(t, counter)))
	sub := dingconfig.SubscriptionConfig{ID: "sub1", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "user", Target: "u1"}}
	msgs := []platformapi.Message{imageMsg("m1", 2), imageMsg("m2", 2)} // 4 images total

	budget := 3
	e.prepareMessagesAttachmentsOpts(context.Background(), sub, adapter, msgs, downloadOpts{budget: &budget, perFile: 5 * time.Second})

	if got := downloadCount(t, counter); got != 3 {
		t.Errorf("download attempts = %d, want 3 (budget shared across messages)", got)
	}
	if budget != 0 {
		t.Errorf("budget = %d, want 0 (fully consumed)", budget)
	}
}

// TestMediaDownloadSuccessRequiresFile verifies a download that exits 0 without
// writing the output file is reported as a failure instead of leaving a
// LocalPath the agent can never read (which rendered as "图片已附加给 agent"
// while the agent received nothing).
func TestMediaDownloadSuccessRequiresFile(t *testing.T) {
	e, _ := newBudgetTestEngine(t)
	adapter := dingtalkdws.New(singleProfileTestOptions(silentDWSBin(t)))
	sub := dingconfig.SubscriptionConfig{ID: "sub1", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "user", Target: "u1"}}
	msg := imageMsg("m1", 1)

	e.prepareMessagesAttachments(context.Background(), sub, adapter, []platformapi.Message{msg})

	att := msg.Attachments[0]
	if att.LocalPath != "" {
		t.Errorf("LocalPath = %q, want empty when no file was written", att.LocalPath)
	}
	if att.Error == "" {
		t.Error("Error is empty, want a visible download failure")
	}
	if got := formatMessageForPrompt(msg); !strings.Contains(got, "图片1下载失败") {
		t.Errorf("prompt = %q, want it to report the failure", got)
	}
}

// TestMediaEmptyFileTreatedAsMissing verifies a zero-byte leftover is re-fetched
// rather than trusted as an already-downloaded image.
func TestMediaEmptyFileTreatedAsMissing(t *testing.T) {
	e, dir := newBudgetTestEngine(t)
	counter := filepath.Join(dir, "calls.txt")
	adapter := dingtalkdws.New(singleProfileTestOptions(countingDWSBin(t, counter)))
	sub := dingconfig.SubscriptionConfig{ID: "sub1", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "user", Target: "u1"}}

	empty := filepath.Join(dir, "empty.jpg")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	msg := imageMsg("m1", 1)
	msg.Attachments[0].LocalPath = empty

	e.prepareMessagesAttachments(context.Background(), sub, adapter, []platformapi.Message{msg})

	if got := downloadCount(t, counter); got != 1 {
		t.Errorf("download attempts = %d, want 1 (empty file re-fetched)", got)
	}
	if msg.Attachments[0].LocalPath == empty {
		t.Error("LocalPath still points at the empty leftover file")
	}
}

// TestMediaNonImageBodyTreatedAsFailure pins the other half of the "exit 0 but
// nothing usable" family: a non-empty body that is not an image must degrade to
// the visible failure path, because the prompt claim and the agent hand-off have
// to agree. Trusting size alone let the prompt announce 已附加 while
// imageAttachmentsFromMessages silently dropped the file.
func TestMediaNonImageBodyTreatedAsFailure(t *testing.T) {
	e, _ := newBudgetTestEngine(t)
	adapter := dingtalkdws.New(singleProfileTestOptions(nonImageDWSBin(t)))
	sub := dingconfig.SubscriptionConfig{ID: "sub1", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "user", Target: "u1"}}
	msg := imageMsg("m1", 1)

	e.prepareMessagesAttachments(context.Background(), sub, adapter, []platformapi.Message{msg})

	att := msg.Attachments[0]
	if att.LocalPath != "" {
		t.Errorf("LocalPath = %q, want empty when the body is not an image", att.LocalPath)
	}
	if att.Error == "" {
		t.Error("Error is empty, want a visible download failure")
	}
	if got := formatMessageForPrompt(msg); !strings.Contains(got, "图片1下载失败") {
		t.Errorf("prompt = %q, want it to report the failure instead of claiming 已附加", got)
	}
	if imgs := imageAttachmentsFromMessages([]platformapi.Message{msg}); len(imgs) != 0 {
		t.Errorf("handed %d images to the agent, want 0", len(imgs))
	}
}

// TestImageAttachmentsRejectNonImageBytesDespiteRecordedMime covers stock
// records written before the byte check existed: a platform-declared image mime
// must not smuggle a non-image file into the agent hand-off.
func TestImageAttachmentsRejectNonImageBytesDespiteRecordedMime(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "image_1.jpg")
	if err := os.WriteFile(bad, []byte("<html>403</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(dir, "image_2.gif")
	if err := os.WriteFile(good, []byte(fakeGIFBytes), 0o644); err != nil {
		t.Fatal(err)
	}
	msg := platformapi.Message{ID: "m1", Attachments: []platformapi.Attachment{
		{Kind: "image", ResourceID: "r1", LocalPath: bad, MimeType: "image/jpeg"},
		{Kind: "image", ResourceID: "r2", LocalPath: good, MimeType: "image/gif"},
	}}

	imgs := imageAttachmentsFromMessages([]platformapi.Message{msg})

	if len(imgs) != 1 {
		t.Fatalf("handed %d images to the agent, want only the real one", len(imgs))
	}
	if imgs[0].MimeType != "image/gif" {
		t.Errorf("delivered MimeType = %q, want image/gif", imgs[0].MimeType)
	}
}

// TestMergeAttachmentDownloadsKeepsResolvedPaths covers the merge seam directly:
// a raw payload without LocalPath must inherit the resolved download, matched by
// resource ID, without mutating the incoming slice of the previous copy.
func TestMergeAttachmentDownloadsKeepsResolvedPaths(t *testing.T) {
	prev := platformapi.Message{ID: "m1", Attachments: []platformapi.Attachment{
		{Kind: "image", ResourceID: "r1", LocalPath: "/tmp/a.jpg", MimeType: "image/png", FileName: "image_1.jpg"},
		{Kind: "image", ResourceID: "r2"},
	}}
	raw := platformapi.Message{ID: "m1", Attachments: []platformapi.Attachment{
		{Kind: "image", ResourceID: "r1", FileName: "image_1.jpg"},
		{Kind: "image", ResourceID: "r2", FileName: "image_2.jpg"},
	}}
	rawFirst := raw.Attachments[0]

	merged := mergeAttachmentDownloads(raw, prev)

	if got := merged.Attachments[0].LocalPath; got != "/tmp/a.jpg" {
		t.Errorf("merged LocalPath = %q, want the previously resolved path", got)
	}
	if got := merged.Attachments[0].MimeType; got != "image/png" {
		t.Errorf("merged MimeType = %q, want image/png", got)
	}
	if got := merged.Attachments[1].LocalPath; got != "" {
		t.Errorf("unresolved attachment gained LocalPath %q", got)
	}
	if raw.Attachments[0] != rawFirst {
		t.Error("merge mutated the incoming message's attachment slice in place")
	}
}
