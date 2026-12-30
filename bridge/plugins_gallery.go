package bridge

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// GalleryEntry 对应官网静态 Gallery 索引（index.json）中的一条社区插件记录，
// 由 GitHub Actions 扫描 topic:cc-stand-plugin 自动生成，携带原仓库 Star 与作者 credit。
type GalleryEntry struct {
	ID           string             `json:"id"`
	Name         string             `json:"name"`
	Version      string             `json:"version,omitempty"`
	Category     string             `json:"category,omitempty"`
	Summary      string             `json:"summary,omitempty"`
	Author       string             `json:"author,omitempty"`
	AuthorAvatar string             `json:"author_avatar,omitempty"`
	Source       string             `json:"source,omitempty"`
	RepoURL      string             `json:"repo_url,omitempty"`
	RecipeURL    string             `json:"recipe_url,omitempty"`
	PreviewURL   string             `json:"preview_url,omitempty"`
	Stars        int                `json:"stars,omitempty"`
	UpdatedAt    string             `json:"updated_at,omitempty"`
	Tags         []string           `json:"tags,omitempty"`
	Permissions  []PluginPermission `json:"permissions,omitempty"`
	Triggers     []PluginTrigger    `json:"triggers,omitempty"`
	Actions      []PluginAction     `json:"actions,omitempty"`
	Artifacts    []PluginArtifact   `json:"artifacts,omitempty"`
	Page         string             `json:"page,omitempty"`
}

type GalleryIndexPayload struct {
	GeneratedAt string         `json:"generated_at"`
	Topic       string         `json:"topic"`
	Plugins     []GalleryEntry `json:"plugins"`
}

func (g GalleryEntry) toEntry() PluginEntry {
	prompt := ""
	if g.RepoURL != "" {
		prompt = fmt.Sprintf("请先阅读 plugins/AGENTS.md，审计并协助准备安装这个社区插件：%s", g.RepoURL)
	}
	return PluginEntry{
		ID:            g.ID,
		Name:          firstNonEmpty(g.Name, g.ID),
		Version:       g.Version,
		Category:      g.Category,
		Summary:       g.Summary,
		Author:        g.Author,
		AuthorAvatar:  g.AuthorAvatar,
		Source:        g.Source,
		Homepage:      g.RepoURL,
		RepoURL:       g.RepoURL,
		RecipeURL:     g.RecipeURL,
		PreviewURL:    g.PreviewURL,
		InstallPrompt: prompt,
		Tags:          append([]string(nil), g.Tags...),
		Official:      false,
		BuiltIn:       false,
		Stars:         g.Stars,
		UpdatedAt:     g.UpdatedAt,
		Page:          g.Page,
		Installed:     false,
		Enabled:       false,
		Status:        "available",
		Permissions:   g.Permissions,
		Triggers:      g.Triggers,
		Actions:       g.Actions,
		Artifacts:     g.Artifacts,
	}
}

func (m *PluginManager) loadGalleryLocked() []GalleryEntry {
	// 1. 优先读取本地缓存文件（<data_dir>/plugins/.gallery-index.json），避免网络阻塞
	if m.galleryCache != nil && time.Since(m.galleryAt) < 10*time.Minute {
		return m.galleryCache
	}
	if m.galleryURL != "" {
		if fetched := fetchGalleryIndex(m.galleryURL); len(fetched) > 0 {
			m.galleryCache = fetched
			m.galleryAt = time.Now()
			return m.galleryCache
		}
	}
	if strings.TrimSpace(m.rootDir) != "" {
		cachePath := filepath.Join(m.rootDir, ".gallery-index.json")
		if raw, err := os.ReadFile(cachePath); err == nil {
			var payload GalleryIndexPayload
			if json.Unmarshal(raw, &payload) == nil && len(payload.Plugins) > 0 {
				m.galleryCache = payload.Plugins
				m.galleryAt = time.Now()
				return m.galleryCache
			}
		}
	}
	// 离线/未配置远程索引时，回退空列表（不影响本地已装插件与官方内置待办/日历）
	return nil
}

func fetchGalleryIndex(rawURL string) []GalleryEntry {
	client := &http.Client{Timeout: 4 * time.Second}
	resp, err := client.Get(rawURL)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil
	}
	var payload GalleryIndexPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	var valid []GalleryEntry
	for _, item := range payload.Plugins {
		if pluginIDPattern.MatchString(strings.TrimSpace(item.ID)) && strings.TrimSpace(item.Name) != "" {
			valid = append(valid, item)
		}
	}
	return valid
}

func sortCommunityEntries(items []PluginEntry, sortBy string) {
	switch strings.ToLower(strings.TrimSpace(sortBy)) {
	case "updated", "new":
		sort.SliceStable(items, func(i, j int) bool {
			if items[i].UpdatedAt != items[j].UpdatedAt {
				return items[i].UpdatedAt > items[j].UpdatedAt
			}
			if items[i].Stars != items[j].Stars {
				return items[i].Stars > items[j].Stars
			}
			return items[i].ID < items[j].ID
		})
	default: // "stars" | "popular" | ""
		sort.SliceStable(items, func(i, j int) bool {
			if items[i].Stars != items[j].Stars {
				return items[i].Stars > items[j].Stars
			}
			if items[i].UpdatedAt != items[j].UpdatedAt {
				return items[i].UpdatedAt > items[j].UpdatedAt
			}
			return items[i].ID < items[j].ID
		})
	}
}
