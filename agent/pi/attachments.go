package pi

import (
	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func stageAttachments(cwd string, epoch uint64, files []agentruntime.FileAttachment) ([]string, error) {
	if len(files) == 0 {
		return nil, nil
	}
	root, err := os.OpenRoot(cwd)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	for _, dir := range []string{".cc-stand", filepath.Join(".cc-stand", "pi-attachments")} {
		info, err := root.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			if err := root.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				return nil, err
			}
			info, err = root.Lstat(dir)
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("unsafe attachment directory")
		}
	}
	random, err := randomID()
	if err != nil {
		return nil, err
	}
	base := fmt.Sprintf("turn-%d-%s", epoch, random)
	staging := filepath.Join(".cc-stand", "pi-attachments", ".staging-"+base)
	final := filepath.Join(".cc-stand", "pi-attachments", base)
	if err := root.Mkdir(staging, 0o700); err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = root.RemoveAll(staging)
		}
	}()
	names := make([]string, len(files))
	for i, file := range files {
		name := safeAttachmentName(file.FileName, i)
		if err := root.WriteFile(filepath.Join(staging, name), file.Data, 0o600); err != nil {
			return nil, err
		}
		names[i] = name
	}
	// Publishing the fully populated directory is the sole visibility point.
	// No prompt is constructed or written before every attachment succeeds.
	if err := root.Rename(staging, final); err != nil {
		return nil, err
	}
	ok = true
	paths := make([]string, len(files))
	for i, name := range names {
		paths[i] = filepath.Join(cwd, final, name)
	}
	return paths, nil
}

func safeAttachmentName(name string, index int) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '\x00') {
		return fmt.Sprintf("attachment-%d", index+1)
	}
	return fmt.Sprintf("%03d-%s", index+1, name)
}
