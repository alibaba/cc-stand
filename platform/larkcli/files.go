package larkcli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

const mediaTimeout = 30 * time.Minute

func (*Adapter) Attachments([]string) p.Attachments {
	return p.Attachments{
		Send: true, MaxBytes: 100 << 20,
		Image: p.MediaNative, ImageMaxBytes: 10 << 20,
		Video: p.MediaNative, VideoTypes: []string{"mp4", "m4v", "mov"}, VideoPoster: true,
	}
}

// Lark binds the upload type to the message type: a file uploaded as "mp4"
// cannot be sent as a file message (230055), and the send shortcut picks the
// type from the extension alone.
func uploadType(o p.Outbound) string {
	if o.MediaType == "video" {
		return "mp4"
	}
	switch strings.ToLower(filepath.Ext(o.FilePath)) {
	case ".pdf":
		return "pdf"
	case ".doc", ".docx":
		return "doc"
	case ".xls", ".xlsx", ".csv":
		return "xls"
	case ".ppt", ".pptx":
		return "ppt"
	}
	return "stream"
}

type uploadResult struct {
	File  string `json:"file_key"`
	Image string `json:"image_key"`
}

var mediaScope = owner.Say("lark.media_scope", "Reauthorize media uploads (im:resource) in Connections → Lark → Details → Review permissions.")
var resourcePermission = mediaScope.Text

var errUploadPermission = errors.New(resourcePermission)
var needsUpload = owner.Say("lark.file_reauthorize", "Reauthorize media uploads (im:resource) in Connections → Lark → Details → Review permissions. Nothing was sent.")

// uploadMedia stores the bytes first and returns the message content that
// refers to them. Nothing is visible in the chat yet, so any failure here is
// known to be unsent and can be cancelled.
func (a *Adapter) uploadMedia(ctx context.Context, o p.Outbound) (kind string, content object, err error) {
	put := func(field, path string, fields object) (string, error) {
		var reply uploadResult
		// Resolve staged paths from their own directory. Explicit multipart
		// fields keep '=' in a filename from being parsed as the separator.
		err := a.callFor(ctx, mediaTimeout, o.Source.Profile, filepath.Dir(path), &reply, "im", field+"s", "create", "--as", "user",
			"--data", cli.JSON(fields), "--file", field+"=./"+filepath.Base(path))
		if err != nil {
			return "", err
		}
		key, prefix := reply.File, "file_"
		if field == "image" {
			key, prefix = reply.Image, "img_"
		}
		if !strings.HasPrefix(key, prefix) || len(key) == len(prefix) {
			return "", cli.Unknown()
		}
		return key, nil
	}
	if o.MediaType == "image" {
		key, err := put("image", o.FilePath, object{"image_type": "message"})
		return "image", object{"image_key": key}, err
	}
	fields := object{"file_type": uploadType(o), "file_name": filepath.Base(o.FilePath)}
	if o.MediaType != "video" {
		key, err := put("file", o.FilePath, fields)
		return "file", object{"file_key": key}, err
	}
	cover, err := put("image", o.PosterPath, object{"image_type": "message"})
	if err != nil {
		return "", nil, err
	}
	if o.DurationMS > 0 {
		fields["duration"] = strconv.FormatInt(o.DurationMS, 10)
	}
	key, err := put("file", o.FilePath, fields)
	return "media", object{"file_key": key, "image_key": cover}, err
}

func uploadFailure(err error) owner.Said {
	failed := owner.Say("lark.upload_failed", "The upload to Lark failed. Nothing was sent.")
	if errors.Is(err, errUploadPermission) {
		return needsUpload
	}
	var failure cli.Failure
	if errors.As(err, &failure) {
		switch failure.Code {
		case 234006:
			return owner.Say("lark.file_size", "Lark does not accept files of this size.")
		case 0:
		default:
			return failed.With(fmt.Sprintf("code %d", failure.Code))
		}
	}
	return failed
}

// The CLI's thread shortcut replaces the message body with a tag such as
// <video key="file_x" name="clip.mp4" duration="3s" cover_image_key="img_x"/>.
var mediaTag = regexp.MustCompile(`^\s*<(video|file|audio) ((?:[a-z_]+="[^"]*"\s*)+)/>\s*$`)
var tagField = regexp.MustCompile(`([a-z_]+)="([^"]*)"`)
var unescapeTag = strings.NewReplacer("&quot;", `"`, "&lt;", "<", "&gt;", ">", "&#39;", "'", "&apos;", "'", "&amp;", "&")

func parseMediaTag(content string) (string, []p.Attachment, bool) {
	m := mediaTag.FindStringSubmatch(content)
	if m == nil {
		return "", nil, false
	}
	fields := map[string]string{}
	for _, f := range tagField.FindAllStringSubmatch(m[2], -1) {
		fields[f[1]] = unescapeTag.Replace(f[2])
	}
	if fields["key"] == "" {
		return "", nil, false
	}
	name := fields["name"]
	if name == fields["key"] {
		name = ""
	}
	seconds, _ := strconv.ParseInt(strings.TrimSuffix(fields["duration"], "s"), 10, 64)
	return mediaMessage(m[1], fields["key"], name, fields["cover_image_key"], seconds*1000)
}

func mediaMessage(kind, key, name, cover string, duration int64) (string, []p.Attachment, bool) {
	label := map[string]string{"video": "[视频]", "audio": "[语音]", "file": "[文件] " + name}[kind]
	return label, []p.Attachment{{Kind: kind, Type: kind, ResourceID: key, FileName: name, PosterID: cover, DurationMS: duration}}, true
}

func number(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case string:
		i, _ := strconv.ParseInt(n, 10, 64)
		return i
	}
	return 0
}

// postMedia finds images and videos placed inside a rich text message.
func postMedia(body map[string]any) []p.Attachment {
	var found []p.Attachment
	rows, _ := body["content"].([]any)
	for _, row := range rows {
		cells, _ := row.([]any)
		for _, cell := range cells {
			seg, _ := cell.(map[string]any)
			image, _ := seg["image_key"].(string)
			switch seg["tag"] {
			case "img":
				found = addMedia(found, p.Attachment{Kind: "image", Type: "image", ResourceID: image})
			case "media":
				key, _ := seg["file_key"].(string)
				found = addMedia(found, p.Attachment{Kind: "video", Type: "media", ResourceID: key, PosterID: image})
			}
		}
	}
	return found
}

func addMedia(files []p.Attachment, file p.Attachment) []p.Attachment {
	if file.ResourceID == "" || slices.ContainsFunc(files, func(f p.Attachment) bool { return f.ResourceID == file.ResourceID }) {
		return files
	}
	return append(files, file)
}

func mediaLabel(files []p.Attachment) string {
	if len(files) == 0 {
		return ""
	}
	return map[string]string{"image": "[图片]", "video": "[视频]"}[files[0].Kind]
}

// The CLI's thread shortcut writes a rich text message as Markdown, with
// ![Image](img_x) and [Media: file_x] in place of the media.
var postToken = regexp.MustCompile(`!\[Image\]\(([^)\s]+)\)|\[Media: ([^\]\s]+)\]`)

func parsePostTokens(content string) (string, []p.Attachment) {
	var files []p.Attachment
	for _, m := range postToken.FindAllStringSubmatch(content, -1) {
		if m[1] != "" {
			files = addMedia(files, p.Attachment{Kind: "image", Type: "image", ResourceID: m[1]})
		} else {
			files = addMedia(files, p.Attachment{Kind: "video", Type: "media", ResourceID: m[2]})
		}
	}
	if len(files) == 0 {
		return content, nil
	}
	return firstNonEmpty(strings.TrimSpace(postToken.ReplaceAllString(content, "")), mediaLabel(files)), files
}
