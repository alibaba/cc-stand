package bridge

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const pluginDirWatchInterval = 3 * time.Second

// pluginDirFingerprint 仅读取 <data_dir>/plugins/ 下各插件目录及其 plugin.yaml 的元数据，
// 计算轻量指纹，用于在不引入额外系统依赖的情况下感知磁盘热新增、手改清单扩权或删除。
func pluginDirFingerprint(rootDir string) string {
	rootDir = strings.TrimSpace(rootDir)
	if rootDir == "" {
		return ""
	}
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return ""
	}
	parts := make([]string, 0, len(entries))
	for _, de := range entries {
		name := de.Name()
		if !de.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		if !pluginIDPattern.MatchString(name) {
			continue
		}
		mfPath := filepath.Join(rootDir, name, pluginManifestFile)
		info, statErr := os.Stat(mfPath)
		if statErr != nil {
			parts = append(parts, name+":missing")
			continue
		}
		parts = append(parts, fmt.Sprintf("%s:%d:%d", name, info.Size(), info.ModTime().UnixNano()))
	}
	sort.Strings(parts)
	return strings.Join(parts, "|")
}

// runPluginDirWatcher 在 Server 生命周期内周期检测 plugins/ 目录变动，
// 当本地 Stand 写完新插件目录或用户手改 plugin.yaml 时主动推送 SSE plugins_changed，
// 让导航栏、待安装提醒与 pending_reapproval 状态无需手动刷新即可同步。
func (s *Server) runPluginDirWatcher(ctx context.Context) {
	defer close(s.pluginWatchDone)
	if flag.Lookup("test.v") != nil {
		return
	}
	rootDir := s.pluginManager().RootDir()
	last := pluginDirFingerprint(rootDir)
	ticker := time.NewTicker(pluginDirWatchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cur := pluginDirFingerprint(rootDir)
			if cur != last {
				last = cur
				s.Broadcast("plugins_changed", map[string]any{"source": "fs_watch"})
			}
		}
	}
}
