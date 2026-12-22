package bridge

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const pluginDirWatchInterval = 3 * time.Second

// pluginDirFingerprint 汇总 <data_dir>/plugins/ 下各插件目录的文件元数据，
// 用于在不引入额外系统依赖的情况下感知磁盘上的新增、修改和删除。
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
		if !de.IsDir() || !pluginIDPattern.MatchString(name) {
			continue
		}
		stamp, err := pluginFilesStamp(filepath.Join(rootDir, name))
		if err != nil {
			stamp = "unreadable"
		}
		parts = append(parts, name+":"+stamp)
	}
	return strings.Join(parts, "|")
}

// runPluginDirWatcher 在 Server 生命周期内周期检测 plugins/ 目录变动，
// 当本地 Stand 写完新插件目录、改了插件文件或用户手改 plugin.yaml 时主动推送 SSE plugins_changed，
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
