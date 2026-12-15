//go:build !windows

package agentruntime

import "os"

func isWorkspaceArtifactLink(info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink != 0
}
