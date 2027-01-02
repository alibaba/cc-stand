package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

const (
	defaultPluginGalleryURL = "https://alibaba.github.io/cc-stand/plugin-gallery/index.json"
	galleryRefreshInterval  = 10 * time.Minute
	galleryRetryBackoff     = 1 * time.Minute
)

func resolvePluginGalleryURL() string {
	raw, ok := os.LookupEnv("CC_STAND_PLUGIN_GALLERY_URL")
	if ok {
		trimmed := strings.TrimSpace(raw)
		switch strings.ToLower(trimmed) {
		case "", "off", "none", "disabled":
			return ""
		default:
			return trimmed
		}
	}
	if testing.Testing() {
		return ""
	}
	return defaultPluginGalleryURL
}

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

func sanitizeGalleryURL(raw string, allowedPrefixes ...string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return ""
	}
	for _, prefix := range allowedPrefixes {
		if strings.HasPrefix(trimmed, prefix) {
			return trimmed
		}
	}
	return ""
}

func (g GalleryEntry) sanitized() GalleryEntry {
	g.ID = strings.TrimSpace(g.ID)
	g.Name = strings.TrimSpace(g.Name)
	g.RepoURL = sanitizeGalleryURL(g.RepoURL, "https://github.com/")
	g.RecipeURL = sanitizeGalleryURL(g.RecipeURL, "https://github.com/")
	g.PreviewURL = sanitizeGalleryURL(g.PreviewURL, "https://raw.githubusercontent.com/", "https://github.com/")
	g.AuthorAvatar = sanitizeGalleryURL(g.AuthorAvatar, "https://github.com/", "https://avatars.githubusercontent.com/")
	return g
}

func (g GalleryEntry) toEntry() PluginEntry {
	g = g.sanitized()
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

// SetGalleryURL 配置远程社区索引地址（传空字符串可关闭远程拉取）。
func (m *PluginManager) SetGalleryURL(rawURL string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.galleryURL = strings.TrimSpace(rawURL)
	m.galleryNextTry = time.Time{}
}

// RefreshGallery 在锁外同步拉取远程索引并更新内存及本地缓存文件。
func (m *PluginManager) RefreshGallery(ctx context.Context) error {
	m.mu.Lock()
	rawURL := m.galleryURL
	client := m.galleryClient
	m.mu.Unlock()
	if rawURL == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	fetched, payload, err := fetchGalleryIndex(ctx, client, rawURL, m.reservedOfficialIDs())
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		m.galleryNextTry = time.Now().Add(galleryRetryBackoff)
		return err
	}
	now := time.Now()
	m.galleryCache = fetched
	m.galleryAt = now
	m.galleryNextTry = now.Add(galleryRefreshInterval)
	m.persistGalleryCacheLocked(payload)
	return nil
}

func (m *PluginManager) reservedOfficialIDs() map[string]struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	reserved := make(map[string]struct{}, len(m.catalog))
	for id := range m.catalog {
		reserved[id] = struct{}{}
	}
	return reserved
}

// loadGalleryLocked 仅读取内存或本地磁盘缓存，绝不在持锁状态下发起网络 I/O；
// 若需要更新远程索引，则在锁外启动后台 goroutine 异步刷新。
func (m *PluginManager) loadGalleryLocked() []GalleryEntry {
	if m.galleryCache == nil && strings.TrimSpace(m.rootDir) != "" {
		cachePath := filepath.Join(m.rootDir, ".gallery-index.json")
		if raw, err := os.ReadFile(cachePath); err == nil {
			var payload GalleryIndexPayload
			if json.Unmarshal(raw, &payload) == nil {
				m.galleryCache = sanitizeGalleryEntries(payload.Plugins, m.catalog)
				m.galleryAt = time.Time{}
			}
		}
	}
	now := time.Now()
	stale := m.galleryCache == nil || m.galleryAt.IsZero() || now.Sub(m.galleryAt) >= galleryRefreshInterval
	if m.galleryURL != "" && !m.galleryFetching && stale && !now.Before(m.galleryNextTry) {
		rawURL := m.galleryURL
		client := m.galleryClient
		reserved := make(map[string]struct{}, len(m.catalog))
		for id := range m.catalog {
			reserved[id] = struct{}{}
		}
		m.galleryFetching = true
		m.galleryWG.Add(1)
		go func() {
			defer m.galleryWG.Done()
			m.refreshGalleryAsync(rawURL, client, reserved)
		}()
	}
	if len(m.galleryCache) == 0 {
		return nil
	}
	out := make([]GalleryEntry, len(m.galleryCache))
	copy(out, m.galleryCache)
	return out
}

func (m *PluginManager) refreshGalleryAsync(rawURL string, client *http.Client, reserved map[string]struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	fetched, payload, err := fetchGalleryIndex(ctx, client, rawURL, reserved)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.galleryFetching = false
	now := time.Now()
	if err != nil {
		m.galleryNextTry = now.Add(galleryRetryBackoff)
		return
	}
	m.galleryCache = fetched
	m.galleryAt = now
	m.galleryNextTry = now.Add(galleryRefreshInterval)
	m.persistGalleryCacheLocked(payload)
}

func (m *PluginManager) persistGalleryCacheLocked(payload GalleryIndexPayload) {
	if strings.TrimSpace(m.rootDir) == "" {
		return
	}
	if err := os.MkdirAll(m.rootDir, 0o755); err != nil {
		return
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return
	}
	data = append(data, '\n')
	cachePath := filepath.Join(m.rootDir, ".gallery-index.json")
	tmpPath := cachePath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmpPath, cachePath)
}

func sanitizeGalleryEntries[V any](entries []GalleryEntry, reserved map[string]V) []GalleryEntry {
	seen := make(map[string]struct{}, len(entries))
	valid := make([]GalleryEntry, 0, len(entries))
	for _, raw := range entries {
		item := raw.sanitized()
		if !pluginIDPattern.MatchString(item.ID) || item.Name == "" {
			continue
		}
		if _, isOfficial := reserved[item.ID]; isOfficial {
			continue
		}
		if _, dup := seen[item.ID]; dup {
			continue
		}
		seen[item.ID] = struct{}{}
		valid = append(valid, item)
	}
	return valid
}

func fetchGalleryIndex(ctx context.Context, client *http.Client, rawURL string, reserved map[string]struct{}) ([]GalleryEntry, GalleryIndexPayload, error) {
	if client == nil {
		client = &http.Client{Timeout: 4 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, GalleryIndexPayload{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, GalleryIndexPayload{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, GalleryIndexPayload{}, fmt.Errorf("gallery index returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil, GalleryIndexPayload{}, err
	}
	var payload GalleryIndexPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, GalleryIndexPayload{}, err
	}
	valid := sanitizeGalleryEntries(payload.Plugins, reserved)
	payload.Plugins = valid
	return valid, payload, nil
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
