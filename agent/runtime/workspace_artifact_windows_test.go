//go:build windows

package agentruntime

import (
	"os"
	"syscall"
	"testing"
	"time"
)

type workspaceArtifactWindowsFileInfo struct {
	attributes uint32
}

func (workspaceArtifactWindowsFileInfo) Name() string       { return ".cc-stand" }
func (workspaceArtifactWindowsFileInfo) Size() int64        { return 0 }
func (workspaceArtifactWindowsFileInfo) Mode() os.FileMode  { return os.ModeDir | 0o755 }
func (workspaceArtifactWindowsFileInfo) ModTime() time.Time { return time.Time{} }
func (workspaceArtifactWindowsFileInfo) IsDir() bool        { return true }
func (info workspaceArtifactWindowsFileInfo) Sys() any {
	return &syscall.Win32FileAttributeData{FileAttributes: info.attributes}
}

func TestIsWorkspaceArtifactLinkRejectsWindowsReparsePoint(t *testing.T) {
	regular := workspaceArtifactWindowsFileInfo{attributes: syscall.FILE_ATTRIBUTE_DIRECTORY}
	if isWorkspaceArtifactLink(regular) {
		t.Fatal("regular directory detected as a reparse point")
	}

	reparse := workspaceArtifactWindowsFileInfo{
		attributes: syscall.FILE_ATTRIBUTE_DIRECTORY | syscall.FILE_ATTRIBUTE_REPARSE_POINT,
	}
	if !isWorkspaceArtifactLink(reparse) {
		t.Fatal("directory reparse point was not rejected")
	}
}
