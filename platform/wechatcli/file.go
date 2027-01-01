package wechatcli

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	p "github.com/alibaba/cc-stand/platform"
)

const MaxFileSize int64 = 50 << 20

// FileDownloadError represents a definite (non-unknown) WeChat file retrieval failure.
type FileDownloadError string

func (e FileDownloadError) Error() string        { return string(e) }
func (e FileDownloadError) OutcomeUnknown() bool { return false }

const (
	ErrFileUnavailable = FileDownloadError("wechat_file_unavailable: WeChat file attachment is unavailable for direct download")
	ErrFileTooLarge    = FileDownloadError("wechat_file_too_large: WeChat file attachment exceeds 50 MiB limit")
)

// ErrManualFileLinkRequired aliases ErrFileUnavailable for M1 callers handling
// legacy blue file cards or expired WeChat file handles.
var ErrManualFileLinkRequired error = ErrFileUnavailable

func parseWxFileID(resourceID string) (string, bool) {
	msgID, ok := strings.CutPrefix(resourceID, "wxfile:")
	if !ok || msgID == "" {
		return "", false
	}
	n, err := strconv.ParseUint(msgID, 10, 64)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != msgID {
		return "", false
	}
	return msgID, true
}

func validChatRoute(id string) bool {
	if id == "" {
		return true
	}
	if len(id) > 128 {
		return false
	}
	for _, r := range id {
		switch {
		case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9', r == '_', r == '-', r == '@', r == '.':
		default:
			return false
		}
	}
	return true
}

func (a *Adapter) downloadFile(ctx context.Context, msg p.Message, resourceID, outPath string, mimeOut *string) error {
	msgID, ok := parseWxFileID(resourceID)
	if !ok || msg.Profile == "" || outPath == "" || !validChatRoute(msg.ConversationID) {
		return cli.Reject()
	}
	if msg.OpenMessageID != "" && msg.OpenMessageID != msgID {
		return cli.Reject()
	}
	if len(msg.Attachments) > 0 {
		hasAnyResource := false
		matched := false
		for _, att := range msg.Attachments {
			if att.ResourceID != "" {
				hasAnyResource = true
			}
			if att.ResourceID == resourceID {
				matched = true
				if mimeOut != nil && *mimeOut == "" && att.MimeType != "" {
					*mimeOut = att.MimeType
				}
			}
		}
		if hasAnyResource && !matched {
			return cli.Reject()
		}
		if !hasAnyResource && msg.OpenMessageID != msgID {
			return cli.Reject()
		}
	}

	args := []string{"media", "download", "--id", resourceID, "--out", outPath}
	if msg.ConversationID != "" {
		args = append(args, "--chat-id", msg.ConversationID)
	}
	var res struct {
		Saved bool   `json:"saved"`
		Mime  string `json:"mime"`
	}
	if err := a.call(ctx, msg.Profile, &res, args...); err != nil {
		return err
	}
	st, err := os.Lstat(outPath)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 {
		_ = os.Remove(outPath)
		return ErrFileUnavailable
	}
	if st.Size() > MaxFileSize {
		_ = os.Remove(outPath)
		return ErrFileTooLarge
	}
	if mimeOut != nil && res.Mime != "" {
		*mimeOut = res.Mime
	}
	return nil
}

// DownloadFileMedia downloads a wxfile:<msgId> attachment into memory (<= 50 MiB)
// and returns its verified bytes and MIME type.
func (a *Adapter) DownloadFileMedia(ctx context.Context, msg p.Message, resourceID string) ([]byte, string, error) {
	dir, err := os.MkdirTemp("", "cc-stand-wechat-file-")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	outPath := filepath.Join(dir, "file.bin")
	var mimeType string
	if err := a.downloadFile(ctx, msg, resourceID, outPath, &mimeType); err != nil {
		return nil, "", err
	}
	data, err := os.ReadFile(outPath)
	if err != nil || len(data) == 0 {
		return nil, "", ErrFileUnavailable
	}
	if int64(len(data)) > MaxFileSize {
		return nil, "", ErrFileTooLarge
	}
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	return data, mimeType, nil
}
