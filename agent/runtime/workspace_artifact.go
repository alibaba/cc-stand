package agentruntime

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	workspaceAttachmentSubdir = "attachments"
	workspaceImageSubdir      = "images"
)

// WriteWorkspaceAttachment writes one file to the cc-stand-owned attachment
// staging directory without allowing workspace-controlled links in the path.
func WriteWorkspaceAttachment(workDir, fileName string, data []byte) (string, error) {
	return writeWorkspaceArtifact(workDir, workspaceAttachmentSubdir, fileName, data)
}

// WriteWorkspaceImage writes one file to the cc-stand-owned image staging
// directory without allowing workspace-controlled links in the path.
func WriteWorkspaceImage(workDir, fileName string, data []byte) (string, error) {
	return writeWorkspaceArtifact(workDir, workspaceImageSubdir, fileName, data)
}

func writeWorkspaceArtifact(workDir, subdir, fileName string, data []byte) (string, error) {
	if fileName == "" || fileName == "." || fileName == ".." || filepath.IsAbs(fileName) || strings.ContainsAny(fileName, `/\`) {
		return "", fmt.Errorf("workspace artifact: invalid file name %q", fileName)
	}

	rootPath := workDir
	if rootPath == "" {
		rootPath = "."
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return "", fmt.Errorf("workspace artifact: open workspace: %w", err)
	}
	defer func() { _ = root.Close() }()

	stagingDir := filepath.Join(workspaceArtifactRoot, subdir)
	if err := prepareWorkspaceArtifactDir(root, stagingDir); err != nil {
		return "", err
	}

	relPath := filepath.Join(stagingDir, fileName)
	if info, err := root.Lstat(relPath); err == nil {
		if isWorkspaceArtifactLink(info) {
			return "", fmt.Errorf("workspace artifact: refuse link or reparse point %q", relPath)
		}
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("workspace artifact: inspect %q: %w", relPath, err)
	}
	if err := root.WriteFile(relPath, data, 0o644); err != nil {
		return "", fmt.Errorf("workspace artifact: write %q: %w", relPath, err)
	}
	return filepath.Join(workDir, relPath), nil
}

func prepareWorkspaceArtifactDir(root *os.Root, stagingDir string) error {
	current := ""
	for _, component := range []string{workspaceArtifactRoot, filepath.Base(stagingDir)} {
		current = filepath.Join(current, component)
		info, err := root.Lstat(current)
		if os.IsNotExist(err) {
			if err := root.Mkdir(current, 0o755); err != nil && !os.IsExist(err) {
				return fmt.Errorf("workspace artifact: create %q: %w", current, err)
			}
			info, err = root.Lstat(current)
		}
		if err != nil {
			return fmt.Errorf("workspace artifact: inspect %q: %w", current, err)
		}
		if isWorkspaceArtifactLink(info) {
			return fmt.Errorf("workspace artifact: refuse link or reparse point %q", current)
		}
		if !info.IsDir() {
			return fmt.Errorf("workspace artifact: %q is not a directory", current)
		}
	}
	return nil
}
