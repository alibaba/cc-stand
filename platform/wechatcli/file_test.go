package wechatcli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	p "github.com/alibaba/cc-stand/platform"
)

func TestDownloadMediaWxFileAndUnavailableSentinel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "wechat-cli")
	payloadFile := filepath.Join(dir, "fixture.html")
	reportBytes := []byte("<!DOCTYPE html><html><body>" + strings.Repeat("测试附件内容", 3080) + "</body></html>")
	if err := os.WriteFile(payloadFile, reportBytes, 0600); err != nil {
		t.Fatal(err)
	}

	script := `#!/bin/sh
id=""
out=""
chat=""
acct=""
while [ $# -gt 0 ]; do
  case "$1" in
    --id) id="$2"; shift 2;;
    --out) out="$2"; shift 2;;
    --chat-id) chat="$2"; shift 2;;
    --account) acct="$2"; shift 2;;
    *) shift;;
  esac
done
if [ "$acct" != "acct-1" ]; then
  echo '{"ok":false,"error":{"type":"auth","message":"wechat-cli: auth"}}'
  exit 1
fi
case "$id" in
  "wxfile:1001")
    if [ "$chat" != "wxid_fixture" ]; then
      echo '{"ok":false,"error":{"type":"auth","message":"wechat-cli: auth"}}'
      exit 1
    fi
    cp "` + payloadFile + `" "$out"
    chmod 600 "$out"
    echo '{"ok":true,"data":{"saved":true,"mime":"text/html"}}'
    ;;
  "wxfile:1002")
    echo '{"ok":false,"error":{"type":"wechat_file_unavailable","message":"wechat-cli: wechat_file_unavailable"}}'
    exit 1
    ;;
  "wxfile:1003")
    echo '{"ok":false,"error":{"type":"file_too_large","message":"wechat-cli: file_too_large"}}'
    exit 1
    ;;
  *)
    echo '{"ok":false,"error":{"type":"validation","message":"wechat-cli: validation"}}'
    exit 1
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_WECHAT_CLI_BIN", bin)

	a := New("default")
	ctx := t.Context()

	// 1. Happy path: MediaReader.DownloadMedia & Adapter.DownloadFileMedia.
	msg := p.Message{
		Profile:        "acct-1",
		ConversationID: "wxid_fixture",
		OpenMessageID:  "1001",
		Attachments: []p.Attachment{{
			Kind:       "file",
			FileName:   "哈萨克斯坦政治经济与中资企业进入研判_2026年12月(2).html",
			MimeType:   "text/html",
			Size:       int64(len(reportBytes)),
			ResourceID: "wxfile:1001",
		}},
	}
	outPath := filepath.Join(dir, "out.html")
	if err := a.DownloadMedia(ctx, msg, "wxfile:1001", outPath); err != nil {
		t.Fatalf("DownloadMedia failed: %v", err)
	}
	got, err := os.ReadFile(outPath)
	if err != nil || !bytes.Equal(got, reportBytes) {
		t.Fatalf("unexpected downloaded file bytes: err=%v", err)
	}

	memBytes, mimeType, err := a.DownloadFileMedia(ctx, msg, "wxfile:1001")
	if err != nil || mimeType != "text/html" || !bytes.Equal(memBytes, reportBytes) {
		t.Fatalf("DownloadFileMedia failed: mime=%q len=%d err=%v", mimeType, len(memBytes), err)
	}

	// 2. Legacy blue card (no private media credentials) -> ErrFileUnavailable / ErrManualFileLinkRequired / "wechat_file_unavailable".
	legacyMsg := p.Message{
		Profile:        "acct-1",
		ConversationID: "wxid_fixture",
		OpenMessageID:  "1002",
	}
	err = a.DownloadMedia(ctx, legacyMsg, "wxfile:1002", filepath.Join(dir, "legacy.html"))
	if !errors.Is(err, ErrFileUnavailable) || !errors.Is(err, ErrManualFileLinkRequired) || !strings.Contains(err.Error(), "wechat_file_unavailable") || p.IsUnknownMutation(err) {
		t.Fatalf("expected definite ErrFileUnavailable containing wechat_file_unavailable, got %v", err)
	}

	// 3. Oversize (> 50 MiB) -> ErrFileTooLarge.
	hugeMsg := p.Message{
		Profile:        "acct-1",
		ConversationID: "wxid_fixture",
		OpenMessageID:  "1003",
	}
	err = a.DownloadMedia(ctx, hugeMsg, "wxfile:1003", filepath.Join(dir, "huge.bin"))
	if !errors.Is(err, ErrFileTooLarge) || p.IsUnknownMutation(err) {
		t.Fatalf("expected definite ErrFileTooLarge, got %v", err)
	}

	// 4. Unauthorized cross-account, cross-message, cross-chat, and malformed handle rejections.
	crossAcct := msg
	crossAcct.Profile = "acct-other"
	if err := a.DownloadMedia(ctx, crossAcct, "wxfile:1001", filepath.Join(dir, "bad1")); err == nil || errors.Is(err, ErrFileUnavailable) {
		t.Fatalf("cross-account should be rejected as auth error, got %v", err)
	}

	crossMsg := msg
	crossMsg.OpenMessageID = "9999"
	if err := a.DownloadMedia(ctx, crossMsg, "wxfile:1001", filepath.Join(dir, "bad2")); err == nil || errors.Is(err, ErrFileUnavailable) {
		t.Fatalf("cross-message handle spoofing must be rejected, got %v", err)
	}

	crossChat := msg
	crossChat.ConversationID = "wxid_other"
	if err := a.DownloadMedia(ctx, crossChat, "wxfile:1001", filepath.Join(dir, "bad3")); err == nil || errors.Is(err, ErrFileUnavailable) {
		t.Fatalf("cross-chat handle spoofing must be rejected, got %v", err)
	}

	for _, badHandle := range []string{"wxfile:", "wxfile:0", "wxfile:../1001", "wxfile:1001/../../etc/passwd"} {
		if err := a.DownloadMedia(ctx, p.Message{Profile: "acct-1"}, badHandle, filepath.Join(dir, "bad4")); err == nil || errors.Is(err, ErrFileUnavailable) {
			t.Fatalf("invalid handle %q must be rejected, got %v", badHandle, err)
		}
	}
}
