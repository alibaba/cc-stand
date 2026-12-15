//go:build windows

package agentruntime

import (
	"os"
	"syscall"
)

func isWorkspaceArtifactLink(info os.FileInfo) bool {
	attributes, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		return true
	}
	return info.Mode()&os.ModeSymlink != 0 || attributes.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}
