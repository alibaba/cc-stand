package bridge

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

const (
	// maxMediaDownloadsPerCycle caps how many images one PollOnce cycle will
	// fetch across all subscriptions. An image-heavy chat would otherwise spawn
	// dozens of sequential `dws download-media` subprocesses that saturate dws,
	// burn the shared poll deadline, and stall sync_cursor — re-pulling the same
	// backlog every cycle forever. Beyond the budget, media is left best-effort
	// ("图片未下载"); the message text and the cursor still progress.
	maxMediaDownloadsPerCycle = 6
	// mediaDownloadPerFileTimeout bounds each download on its OWN context
	// (derived from Background, not the poll ctx) so one slow file can neither
	// be killed by the poll deadline nor consume the budget for other work.
	mediaDownloadPerFileTimeout = 12 * time.Second
)

// downloadOpts bounds media fetching during polling. The zero value means
// unlimited downloads on the caller's ctx (used by on-demand history views).
type downloadOpts struct {
	budget  *int          // shared remaining-download counter for a poll cycle; nil = unlimited
	perFile time.Duration // per-file timeout decoupled from the poll deadline; 0 = use ctx as-is
	dataDir string        // caller-owned config snapshot; avoids reading live config during downloads
}

func (e *Engine) downloadCtx(ctx context.Context, opts downloadOpts) (context.Context, context.CancelFunc) {
	if opts.perFile > 0 {
		return context.WithTimeout(context.Background(), opts.perFile)
	}
	return ctx, func() {}
}

func (e *Engine) prepareMessageAttachments(ctx context.Context, sub dingconfig.SubscriptionConfig, adapter platformapi.Transport, msg *platformapi.Message) {
	e.prepareMessageAttachmentsOpts(ctx, sub, adapter, msg, downloadOpts{dataDir: e.runtimeConfigSnapshot().DataDir})
}

func (e *Engine) prepareMessageAttachmentsOpts(ctx context.Context, sub dingconfig.SubscriptionConfig, adapter platformapi.Transport, msg *platformapi.Message, opts downloadOpts) {
	if msg == nil || len(msg.Attachments) == 0 {
		return
	}
	if opts.dataDir == "" {
		opts.dataDir = e.runtimeConfigSnapshot().DataDir
	}
	for i := range msg.Attachments {
		att := &msg.Attachments[i]
		if att.Kind != "image" || att.ResourceID == "" {
			continue
		}
		if att.LocalPath != "" {
			// A recorded path only counts when it still resolves to bytes the agent
			// hand-off will actually accept. Anything else is treated as absent so
			// it gets re-fetched instead of being advertised as a usable image.
			if mime, err := verifiedImageMime(att.LocalPath); err == nil {
				att.Error = ""
				if att.MimeType == "" {
					att.MimeType = mime
				}
				if att.FileName == "" {
					att.FileName = filepath.Base(att.LocalPath)
				}
				continue
			}
			att.LocalPath = ""
		}
		// Respect the per-cycle media budget. Once exhausted, skip the download:
		// the message still flows and the cursor still advances; the image is
		// simply marked not-downloaded and may be retried by an on-demand view.
		if opts.budget != nil {
			if *opts.budget <= 0 {
				att.Error = "media budget exhausted this cycle"
				continue
			}
			*opts.budget--
		}
		out := attachmentPath(opts.dataDir, sub.ID, *msg, i)
		dctx, cancel := e.downloadCtx(ctx, opts)
		reader, supported := adapter.(platformapi.MediaReader)
		var err error
		if !supported {
			err = platformapi.ErrUnsupported
		} else {
			err = reader.DownloadMedia(dctx, *msg, att.ResourceID, out)
		}
		cancel()
		mime := ""
		if err == nil {
			mime, err = verifyDownloadedMedia(out)
		}
		if err != nil {
			att.Error = err.Error()
			slog.Warn("dingtalk media download failed", "subscription", sub.ID, "message_id", msg.ID, "media_id", att.ResourceID, "error", err)
			continue
		}
		att.Error = ""
		att.LocalPath = out
		att.MimeType = mime
		if att.FileName == "" {
			att.FileName = filepath.Base(out)
		}
	}
}

// verifyDownloadedMedia rejects a download that reported success without
// materializing bytes the agent can actually be handed. `dws download-media`
// can exit 0 while writing nothing, an empty file, or a non-image body such as
// an HTML error page. Without this check the attachment keeps a LocalPath,
// formatMessageForPrompt claims "图片N已附加给 agent", and
// imageAttachmentsFromMessages then silently drops it for failing the image
// mime test — the hardest possible failure to diagnose. Failing here degrades
// it to the visible "图片N下载失败" path instead.
func verifyDownloadedMedia(path string) (string, error) {
	mime, err := verifiedImageMime(path)
	if err != nil {
		// Keep no half-written artifact behind: a retained bad file would be
		// re-validated (and re-rejected) on every later pass.
		if rmErr := os.Remove(path); rmErr != nil {
			slog.Debug("failed to remove invalid media file", "path", path, "error", rmErr)
		}
		return "", err
	}
	return mime, nil
}

// verifiedImageMime is the single predicate for "will the agent actually see
// this picture?". prepareMessageAttachmentsOpts is the only writer of
// Attachment.LocalPath and applies it to both fresh downloads and previously
// recorded paths, which is what lets formatMessageForPrompt treat a non-empty
// LocalPath as a truthful "已附加" claim: it is exactly the condition
// imageAttachmentsFromMessages re-checks before handing bytes to the agent.
// Keep the two in sync — a divergence reintroduces the silent-failure class.
func verifiedImageMime(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("media file is missing: %w", err)
	}
	if info.Size() == 0 {
		return "", fmt.Errorf("media file is empty")
	}
	mime := detectFileMime(path)
	if !strings.HasPrefix(mime, "image/") {
		return "", fmt.Errorf("media file is not an image (detected %q)", mime)
	}
	return mime, nil
}

// mergeAttachmentDownloads carries already-resolved download metadata from prev
// onto next, matching attachments by their media resource ID.
//
// Re-ingest and refresh paths (notably the verified-mention pass, which re-reads
// a message that an earlier poll already downloaded) hand back the RAW DWS
// message carrying only a mediaId. Overwriting the prepared copy with it drops
// LocalPath, so imageAttachmentsFromMessages finds nothing and the prompt
// degrades to "图片未下载" even though the file sits on disk. Merging keeps the
// earlier download.
func mergeAttachmentDownloads(next, prev platformapi.Message) platformapi.Message {
	if len(next.Attachments) == 0 || len(prev.Attachments) == 0 {
		return next
	}
	resolved := make(map[string]platformapi.Attachment, len(prev.Attachments))
	for _, att := range prev.Attachments {
		if att.ResourceID == "" || att.LocalPath == "" {
			continue
		}
		if _, ok := resolved[att.ResourceID]; !ok {
			resolved[att.ResourceID] = att
		}
	}
	if len(resolved) == 0 {
		return next
	}
	// Copy before mutating: next.Attachments may share its backing array with
	// the queued/persisted copy the caller is replacing.
	merged := make([]platformapi.Attachment, len(next.Attachments))
	copy(merged, next.Attachments)
	changed := false
	for i := range merged {
		if merged[i].LocalPath != "" {
			continue
		}
		previous, ok := resolved[merged[i].ResourceID]
		if !ok {
			continue
		}
		merged[i].LocalPath = previous.LocalPath
		merged[i].Error = ""
		if merged[i].MimeType == "" {
			merged[i].MimeType = previous.MimeType
		}
		if merged[i].FileName == "" {
			merged[i].FileName = previous.FileName
		}
		changed = true
	}
	if !changed {
		return next
	}
	next.Attachments = merged
	return next
}

func (e *Engine) prepareMessagesAttachments(ctx context.Context, sub dingconfig.SubscriptionConfig, adapter platformapi.Transport, msgs []platformapi.Message) {
	e.prepareMessagesAttachmentsOpts(ctx, sub, adapter, msgs, downloadOpts{dataDir: e.runtimeConfigSnapshot().DataDir})
}

func (e *Engine) prepareMessagesAttachmentsOpts(ctx context.Context, sub dingconfig.SubscriptionConfig, adapter platformapi.Transport, msgs []platformapi.Message, opts downloadOpts) {
	for i := range msgs {
		e.prepareMessageAttachmentsOpts(ctx, sub, adapter, &msgs[i], opts)
	}
}

func attachmentPath(dataDir, subID string, msg platformapi.Message, index int) string {
	msgID := sanitizeAttachmentPathPart(msg.ID)
	if msgID == "" {
		msgID = "message"
	}
	instance := msg.Platform
	if instance == "" {
		instance = "dingtalkdws"
	}
	return filepath.Join(dataDir, "attachments", sanitizeAttachmentPathPart(instance), sanitizeAttachmentPathPart(subID), msgID, fmt.Sprintf("image_%d.jpg", index+1))
}

func imageAttachmentsFromMessages(msgs []platformapi.Message) []agentruntime.ImageAttachment {
	var images []agentruntime.ImageAttachment
	for _, msg := range msgs {
		for _, att := range msg.Attachments {
			if att.Kind != "image" || att.LocalPath == "" {
				continue
			}
			data, err := os.ReadFile(att.LocalPath)
			if err != nil {
				slog.Warn("read dingtalk image attachment failed", "path", att.LocalPath, "error", err)
				continue
			}
			// Gate on the actual bytes, mirroring verifiedImageMime: a recorded
			// MimeType can be a platform-declared image type while the file holds an
			// empty body or an error page, and trusting it would hand the agent a
			// phantom picture the prompt already announced.
			sniffed := http.DetectContentType(data)
			if len(data) == 0 || !strings.HasPrefix(sniffed, "image/") {
				slog.Warn("skip dingtalk attachment whose bytes are not an image", "path", att.LocalPath, "bytes", len(data), "sniffed", sniffed, "recorded", att.MimeType)
				continue
			}
			mimeType := strings.TrimSpace(att.MimeType)
			if !strings.HasPrefix(mimeType, "image/") {
				mimeType = sniffed
			}
			fileName := att.FileName
			if fileName == "" {
				fileName = filepath.Base(att.LocalPath)
			}
			images = append(images, agentruntime.ImageAttachment{
				MimeType: mimeType,
				Data:     data,
				FileName: fileName,
			})
		}
	}
	return images
}

func imageAttachmentsFromInstructions(instructions []UserInstruction) []agentruntime.ImageAttachment {
	var messages []platformapi.Message
	for _, instruction := range instructions {
		if len(instruction.Attachments) > 0 {
			messages = append(messages, platformapi.Message{Attachments: instruction.Attachments})
		}
	}
	return imageAttachmentsFromMessages(messages)
}

func formatInstructionForPrompt(instruction UserInstruction) string {
	content := instruction.Content
	for index, attachment := range instruction.Attachments {
		if _, err := verifiedImageMime(attachment.LocalPath); err != nil {
			content += fmt.Sprintf(" [图片%d不可用，请告知操作者重新上传]", index+1)
			continue
		}
		content += fmt.Sprintf(" [图片%d已附加给 agent: %s]", index+1, filepath.Base(attachment.LocalPath))
	}
	return content
}

func formatMessageForPrompt(msg platformapi.Message) string {
	content := msg.Content
	for i, att := range msg.Attachments {
		label := fmt.Sprintf("图片%d", i+1)
		if att.LocalPath != "" {
			content += fmt.Sprintf(" [%s已附加给 agent: %s]", label, filepath.Base(att.LocalPath))
		} else if att.Error != "" {
			content += fmt.Sprintf(" [%s下载失败: %s]", label, att.ResourceID)
		} else {
			content += fmt.Sprintf(" [%s未下载: %s]", label, att.ResourceID)
		}
	}
	for _, line := range formatRichRefsForPrompt(msg, "") {
		if strings.TrimSpace(content) != "" {
			content += "\n  "
		}
		content += line
	}
	return content
}

func formatRichRefsForPrompt(msg platformapi.Message, readPrefix string) []string {
	if len(msg.RichRefs) == 0 {
		return nil
	}
	lines := make([]string, 0, len(msg.RichRefs))
	for _, ref := range msg.RichRefs {
		var b strings.Builder
		b.WriteString("[富媒体 ref=")
		b.WriteString(ref.ID)
		b.WriteString(" kind=")
		b.WriteString(ref.Kind)
		if ref.Title != "" {
			b.WriteString(" title=")
			b.WriteString(strconv.Quote(ref.Title))
		}
		if ref.URL != "" {
			b.WriteString(" url=")
			b.WriteString(ref.URL)
		}
		if readPrefix != "" {
			b.WriteString(" 可用: ")
			b.WriteString(readPrefix)
			b.WriteString(" ")
			b.WriteString(ref.ID)
		}
		b.WriteString("]")
		lines = append(lines, b.String())
	}
	return lines
}

func detectFileMime(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, _ := f.Read(buf)
	return http.DetectContentType(buf[:n])
}

var attachmentPathPartPattern = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func sanitizeAttachmentPathPart(s string) string {
	s = strings.TrimSpace(s)
	s = attachmentPathPartPattern.ReplaceAllString(s, "_")
	return strings.Trim(s, "._-")
}
