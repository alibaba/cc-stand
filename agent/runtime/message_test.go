package agentruntime

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestSanitizeAttachmentFileName covers the basename-stripping rules used by
// SaveFilesToDisk to reject path-traversal in user-supplied filenames.
func TestSanitizeAttachmentFileName(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"image.png", "image.png"},
		{"subdir/file.txt", "file.txt"},
		{"../../escape.txt", "escape.txt"},
		{"/etc/passwd", "passwd"},
		// Windows-style separators get normalized so Linux strips them too.
		{`..\..\windows-escape.txt`, "windows-escape.txt"},
		{`C:\Users\foo\bar.exe`, "bar.exe"},
		// Anything that would still join to a parent / current directory is
		// returned as "" so the caller falls back to a generated name.
		{"..", ""},
		{".", ""},
		{"", ""},
		{"../", ""},
		{`..\`, ""},
		{"./../foo", "foo"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got := sanitizeAttachmentFileName(tt.in)
			if got != tt.want {
				t.Errorf("sanitizeAttachmentFileName(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestMergeEnvOverridesAndRemoves(t *testing.T) {
	got := MergeEnv(
		[]string{"PATH=/usr/bin", "KEEP=value", "REMOVE=proxy", "DROP=base"},
		[]string{"PATH=/old/bin", "REMOVE", "REMOVE=reintroduced", "PATH=/custom/bin", "DROP=value", "DROP"},
	)
	want := []string{"KEEP=value", "REMOVE=reintroduced", "PATH=/custom/bin"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MergeEnv() = %v, want %v", got, want)
	}
}

// TestSaveFilesToDisk_RejectsPathTraversal is a regression test for a real
// path-traversal vulnerability in SaveFilesToDisk: the attachment FileName
// (which comes from user-controlled IM/HTTP upload metadata) was passed
// directly to filepath.Join, so an attacker uploading a file named
// "../../escape.txt" wrote outside the intended attachments directory into
// the agent's workDir / above. The fix sanitizes FileName to a basename;
// this test asserts every file lands inside attachDir, with no escapees.
func TestSaveFilesToDisk_RejectsPathTraversal(t *testing.T) {
	workDir := t.TempDir()
	attachDir := WorkspaceAttachmentDir(workDir)

	files := []FileAttachment{
		// The original repro: walks two levels up out of attachments and
		// out of .cc-stand/, landing directly in workDir.
		{FileName: "../../escape.txt", Data: []byte("payload")},
		// Three levels up — would land in workDir's parent without the fix.
		{FileName: "../../../way-up.txt", Data: []byte("payload")},
		// Windows-style separators must also be stripped on Linux so a
		// cross-platform attacker can't bypass the basename guard.
		{FileName: `..\..\winescape.txt`, Data: []byte("payload")},
		// Subdirectory in the name — file should land in attachDir, not in
		// a created subdir, since we strip directory components.
		{FileName: "subdir/inner.txt", Data: []byte("payload")},
		// Plain name should still work normally.
		{FileName: "ok.txt", Data: []byte("payload")},
		// A name that sanitizes to empty should fall back to a generated
		// name in attachDir, not crash and not escape.
		{FileName: "..", Data: []byte("payload")},
	}

	paths := SaveFilesToDisk(workDir, files)

	// Every returned path must live inside attachDir.
	for _, p := range paths {
		if !strings.HasPrefix(p, attachDir+string(filepath.Separator)) {
			t.Errorf("SaveFilesToDisk wrote outside attachments dir: %q (attachDir=%q)", p, attachDir)
		}
	}

	// Walk the workDir tree and confirm no file landed above attachDir.
	if err := filepath.Walk(workDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if !strings.HasPrefix(path, attachDir+string(filepath.Separator)) {
			t.Errorf("found stray attachment outside attachments dir: %q", path)
		}
		return nil
	}); err != nil {
		t.Fatalf("walk: %v", err)
	}

	// Sanity: at minimum the legitimate "ok.txt" must have been written.
	okPath := filepath.Join(attachDir, "ok.txt")
	if _, err := os.Stat(okPath); err != nil {
		t.Errorf("legitimate ok.txt not saved: %v", err)
	}
}

func TestSaveFilesToDiskRejectsSymlinkedArtifactRoot(t *testing.T) {
	workDir := t.TempDir()
	outside := t.TempDir()
	artifactRoot := filepath.Join(workDir, workspaceArtifactRoot)
	if err := os.Symlink(outside, artifactRoot); err != nil {
		t.Skipf("create symlink: %v", err)
	}

	paths := SaveFilesToDisk(workDir, []FileAttachment{{
		FileName: "escape.txt",
		Data:     []byte("must stay in workspace"),
	}})
	if len(paths) != 0 {
		t.Fatalf("SaveFilesToDisk() paths = %v, want no staged files", paths)
	}
	if _, err := os.Stat(filepath.Join(outside, "attachments", "escape.txt")); !os.IsNotExist(err) {
		t.Fatalf("outside file stat error = %v, want not-exist", err)
	}
}

func TestWriteWorkspaceImageRejectsSymlinkedStagingDir(t *testing.T) {
	workDir := t.TempDir()
	outside := t.TempDir()
	artifactRoot := filepath.Join(workDir, workspaceArtifactRoot)
	if err := os.Mkdir(artifactRoot, 0o755); err != nil {
		t.Fatalf("create artifact root: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(artifactRoot, workspaceImageSubdir)); err != nil {
		t.Skipf("create symlink: %v", err)
	}

	if path, err := WriteWorkspaceImage(workDir, "escape.png", []byte("must stay in workspace")); err == nil {
		t.Fatalf("WriteWorkspaceImage() = %q, nil; want link rejection", path)
	}
	if _, err := os.Stat(filepath.Join(outside, "escape.png")); !os.IsNotExist(err) {
		t.Fatalf("outside file stat error = %v, want not-exist", err)
	}
}

func TestWorkspaceArtifactDirsUseCCStandNamespace(t *testing.T) {
	workDir := t.TempDir()
	wantRoot := filepath.Join(workDir, ".cc-stand")
	for name, got := range map[string]string{
		"attachments": WorkspaceAttachmentDir(workDir),
		"images":      WorkspaceImageDir(workDir),
	} {
		if !strings.HasPrefix(got, wantRoot+string(filepath.Separator)) {
			t.Fatalf("%s dir = %q, want under %q", name, got, wantRoot)
		}
		if strings.Contains(got, ".cc-connect") {
			t.Fatalf("%s dir retains legacy namespace: %q", name, got)
		}
	}
}

func TestIsNoiseEvent(t *testing.T) {
	exitCode := 1
	success := false
	tests := []struct {
		name  string
		evt   Event
		noise bool
	}{
		{"empty text", Event{Type: EventText}, true},
		{"whitespace text", Event{Type: EventText, Content: "  \n "}, true},
		{"non-empty text", Event{Type: EventText, Content: "hello"}, false},
		{"empty thinking", Event{Type: EventThinking}, true},
		{"whitespace thinking", Event{Type: EventThinking, Content: "\t"}, true},
		{"non-empty thinking", Event{Type: EventThinking, Content: "planning"}, false},
		{"empty tool_result", Event{Type: EventToolResult, ToolName: "Bash"}, true},
		{"tool_result with result", Event{Type: EventToolResult, ToolName: "Bash", ToolResult: "ok"}, false},
		{"tool_result with content", Event{Type: EventToolResult, ToolName: "Bash", Content: "output"}, false},
		{"tool_result with status", Event{Type: EventToolResult, ToolName: "Bash", ToolStatus: "failed"}, false},
		{"tool_result with exit code", Event{Type: EventToolResult, ToolName: "Bash", ToolExitCode: &exitCode}, false},
		{"tool_result with success flag", Event{Type: EventToolResult, ToolName: "Bash", ToolSuccess: &success}, false},
		{"tool_result with error", Event{Type: EventToolResult, ToolName: "Bash", Error: errors.New("failed")}, false},
		{"tool_use", Event{Type: EventToolUse, ToolName: "Read"}, false},
		{"result", Event{Type: EventResult, Content: "done"}, false},
		{"empty result", Event{Type: EventResult}, false},
		{"error", Event{Type: EventError, Content: "fail"}, false},
		{"permission_request", Event{Type: EventPermissionRequest}, false},
		{"session-id-only text", Event{Type: EventText, SessionID: "abc"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsNoiseEvent(tt.evt)
			if got != tt.noise {
				t.Errorf("IsNoiseEvent(%+v) = %v, want %v", tt.evt, got, tt.noise)
			}
		})
	}
}
