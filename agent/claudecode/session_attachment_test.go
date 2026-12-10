package claudecode

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/agent/runtime"
)

type attachmentTestWriteCloser struct {
	bytes.Buffer
}

func (*attachmentTestWriteCloser) Close() error { return nil }

func TestClaudeSessionStagesImagesInWorkspaceImageDir(t *testing.T) {
	workDir := t.TempDir()
	stdin := &attachmentTestWriteCloser{}
	cs := &claudeSession{workDir: workDir, stdin: stdin}
	cs.alive.Store(true)

	if err := cs.Send("inspect", []agentruntime.ImageAttachment{{
		MimeType: "image/png",
		Data:     []byte("image-bytes"),
	}}, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}

	imageDir := agentruntime.WorkspaceImageDir(workDir)
	entries, err := os.ReadDir(imageDir)
	if err != nil {
		t.Fatalf("read image directory: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("staged image count = %d, want 1", len(entries))
	}
	stagedPath := filepath.Join(imageDir, entries[0].Name())
	data, err := os.ReadFile(stagedPath)
	if err != nil {
		t.Fatalf("read staged image: %v", err)
	}
	if string(data) != "image-bytes" {
		t.Fatalf("staged image = %q, want image-bytes", data)
	}
	if !strings.Contains(stdin.String(), stagedPath) {
		t.Fatalf("Claude payload does not reference staged image path %q: %s", stagedPath, stdin.String())
	}
	if _, err := os.Stat(agentruntime.WorkspaceAttachmentDir(workDir)); !os.IsNotExist(err) {
		t.Fatalf("image was also staged through the attachment directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workDir, ".cc-connect")); !os.IsNotExist(err) {
		t.Fatalf("legacy .cc-connect staging directory exists or stat failed: %v", err)
	}
}

func TestClaudeSessionDoesNotStageImagesThroughSymlinkedArtifactRoot(t *testing.T) {
	workDir := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(workDir, ".cc-stand")); err != nil {
		t.Skipf("create symlink: %v", err)
	}
	stdin := &attachmentTestWriteCloser{}
	cs := &claudeSession{workDir: workDir, stdin: stdin}
	cs.alive.Store(true)

	if err := cs.Send("inspect", []agentruntime.ImageAttachment{{
		MimeType: "image/png",
		Data:     []byte("image-bytes"),
	}}, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "images")); !os.IsNotExist(err) {
		t.Fatalf("outside image directory stat error = %v, want not-exist", err)
	}
}
