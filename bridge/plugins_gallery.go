package bridge

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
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

const (
	// DefaultPluginGalleryURL 是 GitHub Pages 托管的社区插件静态索引默认地址。
	// 可通过 CC_STAND_PLUGIN_GALLERY_URL 覆盖，或设为 off/none 关闭远程索引。
	DefaultPluginGalleryURL  = "https://alibaba.github.io/cc-stand/plugin-gallery/index.json"
	gallerySuccessCacheTTL   = 10 * time.Minute
	galleryFailureBackoffTTL = 2 * time.Minute
)

func resolvePluginGalleryURL(envVal string, inTest bool) string {
	v := strings.TrimSpace(envVal)
	switch strings.ToLower(v) {
	case "off", "none", "false", "disabled", "0":
		return ""
	}
	if v != "" {
		return v
	}
	if inTest {
		return ""
	}
	return DefaultPluginGalleryURL
}

// refreshGallery 拉取远程索引并更新缓存。网络请求期间不持有 m.mu：
// 插件列表和动作鉴权共用这把锁，索引访问不了时不能让它们一起等。
func (m *PluginManager) refreshGallery(url string) {
	fetched, ok := fetchGalleryIndex(url)
	m.mu.Lock()
	m.galleryRefreshing = false
	if m.galleryURL != url {
		// 拉取期间换了索引源：丢弃结果，下次读取时按新地址再拉。
		m.mu.Unlock()
		return
	}
	changed := false
	m.galleryAt = time.Now()
	if ok {
		changed = !reflect.DeepEqual(m.galleryCache, fetched)
		m.galleryCache = fetched
		m.galleryTTL = gallerySuccessCacheTTL
		m.writeGalleryDiskCacheBestEffort(fetched)
	} else {
		if m.galleryCache == nil {
			m.galleryCache = []GalleryEntry{}
		}
		m.galleryTTL = galleryFailureBackoffTTL
	}
	notify := m.onGalleryChanged
	m.mu.Unlock()
	if changed && notify != nil {
		notify()
	}
}

// loadGalleryLocked 立即返回手上的索引（内存或落盘缓存）；过期时在后台刷新，不等网络。
func (m *PluginManager) loadGalleryLocked() []GalleryEntry {
	ttl := m.galleryTTL
	if ttl <= 0 {
		ttl = gallerySuccessCacheTTL
	}
	if m.galleryCache != nil && time.Since(m.galleryAt) < ttl {
		return m.galleryCache
	}
	if m.galleryURL != "" {
		if m.galleryCache == nil {
			m.galleryCache = m.readGalleryDiskCache()
		}
		if !m.galleryRefreshing {
			m.galleryRefreshing = true
			go m.refreshGallery(m.galleryURL)
		}
		return m.galleryCache
	}
	if cached := m.readGalleryDiskCache(); len(cached) > 0 {
		m.galleryCache = cached
		m.galleryAt = time.Now()
		m.galleryTTL = gallerySuccessCacheTTL
		return m.galleryCache
	}
	// 离线/未配置远程索引时，回退空列表（不影响本地已装插件与官方内置待办/日历）
	return nil
}

func (m *PluginManager) readGalleryDiskCache() []GalleryEntry {
	if strings.TrimSpace(m.rootDir) == "" {
		return nil
	}
	cachePath := filepath.Join(m.rootDir, ".gallery-index.json")
	raw, err := os.ReadFile(cachePath)
	if err != nil {
		return nil
	}
	var payload GalleryIndexPayload
	if json.Unmarshal(raw, &payload) != nil || len(payload.Plugins) == 0 {
		return nil
	}
	return payload.Plugins
}

func (m *PluginManager) writeGalleryDiskCacheBestEffort(entries []GalleryEntry) {
	if strings.TrimSpace(m.rootDir) == "" || len(entries) == 0 {
		return
	}
	if err := os.MkdirAll(m.rootDir, 0o755); err != nil {
		return
	}
	payload := GalleryIndexPayload{
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Topic:       "cc-stand-plugin",
		Plugins:     entries,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(m.rootDir, ".gallery-index.json"), raw, 0o600)
}

func fetchGalleryIndex(rawURL string) ([]GalleryEntry, bool) {
	client := &http.Client{Timeout: 4 * time.Second}
	resp, err := client.Get(rawURL)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil, false
	}
	var payload GalleryIndexPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, false
	}
	valid := make([]GalleryEntry, 0, len(payload.Plugins))
	for _, item := range payload.Plugins {
		if pluginIDPattern.MatchString(strings.TrimSpace(item.ID)) && strings.TrimSpace(item.Name) != "" {
			valid = append(valid, item)
		}
	}
	return valid, true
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
