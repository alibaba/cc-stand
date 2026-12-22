package bridge

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/dingconfig"
	"gopkg.in/yaml.v3"
)

const (
	pluginAPIVersion   = "cc-stand.plugin/v1"
	pluginManifestFile = "plugin.yaml"
	pluginGuideFile    = "AGENTS.md"
	legacyStateFile    = ".state.json"
)

var (
	pluginIDPattern           = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	pluginSubIDPattern        = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)
	ErrPluginNotFound         = errors.New("plugin not found")
	ErrPluginInvalid          = errors.New("invalid plugin")
	ErrPluginDisabled         = errors.New("plugin is not active")
	ErrPluginActionNotFound   = errors.New("plugin action not found")
	ErrPluginPermissionDenied = errors.New("plugin permission denied")
	ErrPluginStandDenied      = errors.New("stand is not allowed to use this plugin")
)

type PluginPermission struct {
	ID    string `yaml:"id" json:"id"`
	Label string `yaml:"label" json:"label"`
	// Risk 收敛为三档面向用户的风险分级：read | local_write | external_write
	Risk string `yaml:"risk,omitempty" json:"risk,omitempty"`
}

type PluginWhenField struct {
	Type    string `yaml:"type" json:"type"` // integer | string | string_list | boolean
	Default any    `yaml:"default,omitempty" json:"default,omitempty"`
	Min     *int   `yaml:"min,omitempty" json:"min,omitempty"`
	Max     *int   `yaml:"max,omitempty" json:"max,omitempty"`
}

type PluginTrigger struct {
	ID                 string                     `yaml:"id" json:"id"`
	Name               string                     `yaml:"name" json:"name"`
	Description        string                     `yaml:"description,omitempty" json:"description,omitempty"`
	RequiresPermission string                     `yaml:"requires_permission,omitempty" json:"requires_permission,omitempty"`
	WhenSchema         map[string]PluginWhenField `yaml:"when_schema,omitempty" json:"when_schema,omitempty"`
	// Command 可选：脚本探测型触发器命令（相对插件目录脚本或可执行程序），由对账周期调用，JSON stdin/stdout。
	Command    []string `yaml:"command,omitempty" json:"command,omitempty"`
	TimeoutSec int      `yaml:"timeout_sec,omitempty" json:"timeout_sec,omitempty"`
}

type PluginActionParam struct {
	Name        string `yaml:"name" json:"name"`
	Label       string `yaml:"label,omitempty" json:"label,omitempty"`
	Type        string `yaml:"type,omitempty" json:"type,omitempty"`
	Required    bool   `yaml:"required,omitempty" json:"required,omitempty"`
	Default     string `yaml:"default,omitempty" json:"default,omitempty"`
	Placeholder string `yaml:"placeholder,omitempty" json:"placeholder,omitempty"`
}

type PluginAction struct {
	ID                 string              `yaml:"id" json:"id"`
	Name               string              `yaml:"name" json:"name"`
	Description        string              `yaml:"description,omitempty" json:"description,omitempty"`
	RequiresPermission string              `yaml:"requires_permission,omitempty" json:"requires_permission,omitempty"`
	Visibility         []string            `yaml:"visibility,omitempty" json:"visibility,omitempty"`   // model | app
	SideEffect         string              `yaml:"side_effect,omitempty" json:"side_effect,omitempty"` // read | local_write | external_write
	Params             []PluginActionParam `yaml:"params,omitempty" json:"params,omitempty"`
	// Command 可选：runtime.kind == "cli" 时的动作执行命令，JSON stdin/stdout，超时上限 30s。
	Command []string `yaml:"command,omitempty" json:"command,omitempty"`
	// Endpoint / Method 可选：runtime.kind == "http" 时的请求目标与方法（默认 POST）。
	Endpoint   string `yaml:"endpoint,omitempty" json:"endpoint,omitempty"`
	Method     string `yaml:"method,omitempty" json:"method,omitempty"`
	TimeoutSec int    `yaml:"timeout_sec,omitempty" json:"timeout_sec,omitempty"`
}

type PluginArtifact struct {
	ID   string `yaml:"id" json:"id"`
	Name string `yaml:"name" json:"name"`
}

type PluginPage struct {
	Kind     string `yaml:"kind" json:"kind"` // builtin | html
	Route    string `yaml:"route,omitempty" json:"route,omitempty"`
	Entry    string `yaml:"entry,omitempty" json:"entry,omitempty"`
	NavLabel string `yaml:"nav_label,omitempty" json:"nav_label,omitempty"`
	NavIcon  string `yaml:"nav_icon,omitempty" json:"nav_icon,omitempty"`
}

type PluginRuntime struct {
	Kind       string `yaml:"kind" json:"kind"` // builtin | cli | http | mcp
	Capability string `yaml:"capability,omitempty" json:"capability,omitempty"`
	Endpoint   string `yaml:"endpoint,omitempty" json:"endpoint,omitempty"`
	TimeoutSec int    `yaml:"timeout_sec,omitempty" json:"timeout_sec,omitempty"`
}

type PluginManifest struct {
	APIVersion  string             `yaml:"api_version" json:"api_version"`
	ID          string             `yaml:"id" json:"id"`
	Name        string             `yaml:"name" json:"name"`
	Version     string             `yaml:"version,omitempty" json:"version,omitempty"`
	Category    string             `yaml:"category,omitempty" json:"category,omitempty"`
	Summary     string             `yaml:"summary,omitempty" json:"summary,omitempty"`
	Author      string             `yaml:"author,omitempty" json:"author,omitempty"`
	Source      string             `yaml:"source,omitempty" json:"source,omitempty"`
	Homepage    string             `yaml:"homepage,omitempty" json:"homepage,omitempty"`
	Tags        []string           `yaml:"tags,omitempty" json:"tags,omitempty"`
	Runtime     PluginRuntime      `yaml:"runtime,omitempty" json:"runtime,omitempty"`
	Permissions []PluginPermission `yaml:"permissions,omitempty" json:"permissions,omitempty"`
	Skills      []string           `yaml:"skills,omitempty" json:"skills,omitempty"`
	Triggers    []PluginTrigger    `yaml:"triggers,omitempty" json:"triggers,omitempty"`
	Actions     []PluginAction     `yaml:"actions,omitempty" json:"actions,omitempty"`
	Artifacts   []PluginArtifact   `yaml:"artifacts,omitempty" json:"artifacts,omitempty"`
	Page        *PluginPage        `yaml:"page,omitempty" json:"page,omitempty"`
}

type PluginEntry struct {
	ID                 string             `json:"id"`
	Name               string             `json:"name"`
	Version            string             `json:"version,omitempty"`
	Category           string             `json:"category,omitempty"`
	Summary            string             `json:"summary,omitempty"`
	Author             string             `json:"author,omitempty"`
	AuthorAvatar       string             `json:"author_avatar,omitempty"`
	Source             string             `json:"source,omitempty"`
	Homepage           string             `json:"homepage,omitempty"`
	RepoURL            string             `json:"repo_url,omitempty"`
	RecipeURL          string             `json:"recipe_url,omitempty"`
	PreviewURL         string             `json:"preview_url,omitempty"`
	InstallPrompt      string             `json:"install_prompt,omitempty"`
	Tags               []string           `json:"tags,omitempty"`
	Official           bool               `json:"official"`
	BuiltIn            bool               `json:"builtin"`
	Stars              int                `json:"stars,omitempty"`
	UpdatedAt          string             `json:"updated_at,omitempty"`
	RuntimeKind        string             `json:"runtime_kind,omitempty"`
	RunCommands        []string           `json:"run_commands,omitempty"` // 会在本机执行的命令
	RequestURLs        []string           `json:"request_urls,omitempty"` // 会发请求过去的地址
	Page               string             `json:"page,omitempty"`
	PageKind           string             `json:"page_kind,omitempty"`
	NavIcon            string             `json:"nav_icon,omitempty"`
	Installed          bool               `json:"installed"`
	Enabled            bool               `json:"enabled"`
	Status             string             `json:"status"` // available | active | disabled | error | pending_reapproval
	Error              string             `json:"error,omitempty"`
	Permissions        []PluginPermission `json:"permissions,omitempty"`
	GrantedPermissions []string           `json:"granted_permissions,omitempty"`
	Triggers           []PluginTrigger    `json:"triggers,omitempty"`
	Actions            []PluginAction     `json:"actions,omitempty"`
	Artifacts          []PluginArtifact   `json:"artifacts,omitempty"`
	StandIDs           *[]string          `json:"stand_ids,omitempty"`
	ManifestPath       string             `json:"manifest_path,omitempty"`
	DataDir            string             `json:"data_dir,omitempty"`
}

type PluginPatch struct {
	Enabled            *bool     `json:"enabled,omitempty"`
	StandIDs           *[]string `json:"stand_ids,omitempty"`
	ResetStandIDs      bool      `json:"reset_stand_ids,omitempty"`
	GrantedPermissions *[]string `json:"granted_permissions,omitempty"`
}

type PluginCheckReport struct {
	OK       bool            `json:"ok"`
	Path     string          `json:"path,omitempty"`
	ID       string          `json:"id,omitempty"`
	Errors   []string        `json:"errors,omitempty"`
	Warnings []string        `json:"warnings,omitempty"`
	Manifest *PluginManifest `json:"manifest,omitempty"`
}

type PluginSkillRef struct {
	PluginID   string
	PluginName string
	Path       string
	Content    string
}

type PluginManager struct {
	mu                   sync.Mutex
	dataDir              string
	rootDir              string
	pluginData           string
	store                *Store
	catalog              map[string]PluginManifest
	order                []string
	galleryURL           string
	galleryCache         []GalleryEntry
	galleryAt            time.Time
	galleryTTL           time.Duration
	galleryRefreshing    bool
	onGalleryChanged     func() // 后台刷新拿到新索引后调用；创建后、使用前设置
	githubArchiveBaseURL string
	recipeCache          map[string]string
	digests              map[string]pluginDigest
	memStates            map[string]PluginStateRecord // 仅当 store==nil（轻量单测）时使用
}

func NewPluginManager(dataDir string, store *Store) *PluginManager {
	defs := officialPluginCatalog()
	catalog := make(map[string]PluginManifest, len(defs))
	order := make([]string, 0, len(defs))
	for _, def := range defs {
		catalog[def.ID] = def
		order = append(order, def.ID)
	}
	cleanData := strings.TrimSpace(dataDir)
	pm := &PluginManager{
		dataDir:     cleanData,
		rootDir:     filepath.Join(cleanData, "plugins"),
		pluginData:  filepath.Join(cleanData, "plugin-data"),
		store:       store,
		catalog:     catalog,
		order:       order,
		galleryURL:  resolvePluginGalleryURL(os.Getenv("CC_STAND_PLUGIN_GALLERY_URL"), flag.Lookup("test.v") != nil),
		recipeCache: map[string]string{},
		digests:     map[string]pluginDigest{},
		memStates:   map[string]PluginStateRecord{},
	}
	if custom, ok := pm.readGallerySourceFileLocked(); ok {
		if custom.Disabled {
			pm.galleryURL = ""
		} else if strings.TrimSpace(custom.URL) != "" {
			pm.galleryURL = strings.TrimSpace(custom.URL)
		}
	}
	_ = pm.migrateLegacyStateFileIfNeeded()
	return pm
}

func (m *PluginManager) RootDir() string {
	return m.rootDir
}

func (m *PluginManager) PluginDataDir(id string) string {
	return filepath.Join(m.pluginData, id)
}

func intPtr(v int) *int { return &v }

func officialPluginCatalog() []PluginManifest {
	return []PluginManifest{
		{
			APIVersion: pluginAPIVersion,
			ID:         "todos",
			Name:       "待办",
			Version:    "1.0.0",
			Category:   "办公协同",
			Summary:    "让 Stand 替你建待办、跟进到期的事。",
			Author:     "cc-stand 官方",
			Source:     "钉钉 / 飞书",
			Homepage:   "https://github.com/alibaba/cc-stand/issues/44",
			Tags:       []string{"待办", "钉钉", "官方"},
			Runtime:    PluginRuntime{Kind: "builtin", Capability: "tasks"},
			Permissions: []PluginPermission{
				{ID: "todo.read", Label: "读取你的待办列表与详情", Risk: "read"},
				{ID: "todo.write", Label: "创建待办并标记完成状态", Risk: "external_write"},
			},
			Triggers: []PluginTrigger{
				{
					ID:                 "due_soon",
					Name:               "待办快到期时",
					Description:        "在待办临近截止时间前触发 Stand 跟进",
					RequiresPermission: "todo.read",
					WhenSchema: map[string]PluginWhenField{
						"lead_minutes": {Type: "integer", Default: 60, Min: intPtr(5), Max: intPtr(1440)},
					},
				},
				{
					ID:                 "overdue",
					Name:               "待办已逾期时",
					Description:        "待办超过截止时间仍未完成时触发 Stand 提醒跟进",
					RequiresPermission: "todo.read",
					WhenSchema: map[string]PluginWhenField{
						"grace_minutes": {Type: "integer", Default: 0, Min: intPtr(0), Max: intPtr(1440)},
					},
				},
			},
			Actions: []PluginAction{
				{
					ID: "todo_list", Name: "查看待办", Description: "读取当前未完成或全部待办列表",
					RequiresPermission: "todo.read", Visibility: []string{"model", "app"}, SideEffect: "read",
					Params: []PluginActionParam{
						{Name: "done", Label: "状态过滤", Type: "string", Placeholder: "false | true | all"},
					},
				},
				{
					ID: "todo_create", Name: "创建待办", Description: "在平台创建一条分配给自己的待办",
					RequiresPermission: "todo.write", Visibility: []string{"model", "app"}, SideEffect: "external_write",
					Params: []PluginActionParam{
						{Name: "title", Label: "待办标题", Type: "string", Required: true},
						{Name: "due_at", Label: "截止时间", Type: "string"},
					},
				},
				{
					ID: "todo_update", Name: "修改待办", Description: "更新已有待办的标题、截止时间或备注",
					RequiresPermission: "todo.write", Visibility: []string{"model", "app"}, SideEffect: "external_write",
					Params: []PluginActionParam{
						{Name: "id", Label: "待办 ID", Type: "string", Required: true},
						{Name: "title", Label: "新标题", Type: "string"},
						{Name: "due_at", Label: "新截止时间", Type: "string"},
					},
				},
				{
					ID: "todo_done", Name: "完成待办", Description: "将指定待办标记为已完成",
					RequiresPermission: "todo.write", Visibility: []string{"model", "app"}, SideEffect: "external_write",
					Params: []PluginActionParam{
						{Name: "id", Label: "待办 ID", Type: "string", Required: true},
					},
				},
			},
			Artifacts: []PluginArtifact{{ID: "todo", Name: "待办"}},
			Page:      &PluginPage{Kind: "builtin", Route: "/plugins/todos", NavLabel: "待办", NavIcon: "todos"},
		},
		{
			APIVersion: pluginAPIVersion,
			ID:         "calendar",
			Name:       "日历",
			Version:    "1.0.0",
			Category:   "办公协同",
			Summary:    "按日程触发 Stand，也让它替你约会议。",
			Author:     "cc-stand 官方",
			Source:     "钉钉 / 飞书",
			Homepage:   "https://github.com/alibaba/cc-stand/issues/45",
			Tags:       []string{"日历", "日程", "官方"},
			Runtime:    PluginRuntime{Kind: "builtin", Capability: "calendar"},
			Permissions: []PluginPermission{
				{ID: "calendar.read", Label: "读取你的日程列表与详情", Risk: "read"},
				{ID: "calendar.write", Label: "创建、修改或取消你的日程", Risk: "external_write"},
			},
			Triggers: []PluginTrigger{
				{
					ID:                 "before_event",
					Name:               "日程开始前",
					Description:        "在日程开始前指定分钟数触发 Stand 准备材料；日程改期时触发随之重算",
					RequiresPermission: "calendar.read",
					WhenSchema: map[string]PluginWhenField{
						"lead_minutes":   {Type: "integer", Default: 30, Min: intPtr(5), Max: intPtr(1440)},
						"title_keywords": {Type: "string_list"},
					},
				},
				{
					ID:                 "after_event",
					Name:               "日程结束后",
					Description:        "在日程结束后触发 Stand 整理会议纪要、提炼待办并沉淀到知识库；日程改期时随之重算",
					RequiresPermission: "calendar.read",
					WhenSchema: map[string]PluginWhenField{
						"delay_minutes":  {Type: "integer", Default: 5, Min: intPtr(0), Max: intPtr(240)},
						"title_keywords": {Type: "string_list"},
					},
				},
			},
			Actions: []PluginAction{
				{
					ID: "event_list", Name: "查看日程", Description: "读取指定时间窗口内的主日历日程",
					RequiresPermission: "calendar.read", Visibility: []string{"model", "app"}, SideEffect: "read",
					Params: []PluginActionParam{
						{Name: "start", Label: "开始时间", Type: "string"},
						{Name: "end", Label: "结束时间", Type: "string"},
					},
				},
				{
					ID: "event_create", Name: "建日程", Description: "在平台日历创建一条日程或会议",
					RequiresPermission: "calendar.write", Visibility: []string{"model", "app"}, SideEffect: "external_write",
					Params: []PluginActionParam{
						{Name: "title", Label: "日程主题", Type: "string", Required: true},
						{Name: "start", Label: "开始时间", Type: "string", Required: true},
						{Name: "end", Label: "结束时间", Type: "string", Required: true},
					},
				},
				{
					ID: "event_update", Name: "改时间", Description: "调整已有日程的开始和结束时间",
					RequiresPermission: "calendar.write", Visibility: []string{"model", "app"}, SideEffect: "external_write",
					Params: []PluginActionParam{
						{Name: "id", Label: "日程 ID", Type: "string", Required: true},
						{Name: "start", Label: "新开始时间", Type: "string", Required: true},
						{Name: "end", Label: "新结束时间", Type: "string", Required: true},
					},
				},
				{
					ID: "event_delete", Name: "取消日程", Description: "取消一条日程",
					RequiresPermission: "calendar.write", Visibility: []string{"model", "app"}, SideEffect: "external_write",
					Params: []PluginActionParam{
						{Name: "id", Label: "日程 ID", Type: "string", Required: true},
					},
				},
			},
			Artifacts: []PluginArtifact{{ID: "calendar_event", Name: "日程"}},
			Page:      &PluginPage{Kind: "builtin", Route: "/plugins/calendar", NavLabel: "日历", NavIcon: "calendar"},
		},
	}
}

// EnsurePluginsGuide 在 <data_dir>/plugins/AGENTS.md 写入面向全局 Stand 的白盒插件规范指南（每次启动刷新），
// 同时为本地已安装的官方内置插件补齐缺失的 RECIPE.md（不覆盖用户手工修改过的版本）。
func (m *PluginManager) EnsurePluginsGuide() error {
	if strings.TrimSpace(m.rootDir) == "" {
		return nil
	}
	if err := os.MkdirAll(m.rootDir, 0o755); err != nil {
		return err
	}
	if err := dingconfig.WriteFileAtomic(filepath.Join(m.rootDir, pluginGuideFile), []byte(pluginsAgentsGuide), 0o644); err != nil {
		return err
	}
	for id := range m.catalog {
		recipe := officialPluginRecipe(id)
		if recipe == "" {
			continue
		}
		dir := filepath.Join(m.rootDir, id)
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			recipePath := filepath.Join(dir, "RECIPE.md")
			if _, statErr := os.Stat(recipePath); errors.Is(statErr, os.ErrNotExist) {
				_ = dingconfig.WriteFileAtomic(recipePath, []byte(recipe), 0o644)
			}
		}
	}
	return nil
}

// ReadRecipe 读取插件的 RECIPE.md；若磁盘未落盘但属于官方内置目录，则返回官方模板内容。
func (m *PluginManager) ReadRecipe(id string) (string, error) {
	if !pluginIDPattern.MatchString(id) {
		return "", fmt.Errorf("%w: invalid plugin id %q", ErrPluginInvalid, id)
	}
	for _, name := range []string{"RECIPE.md", "README.md"} {
		if p, err := m.resolvePluginFile(id, name); err == nil {
			if raw, readErr := os.ReadFile(p); readErr == nil && strings.TrimSpace(string(raw)) != "" {
				return string(raw), nil
			}
		}
	}
	if recipe := officialPluginRecipe(id); recipe != "" {
		return recipe, nil
	}
	// 社区插件：优先查内存缓存，再按 recipe_url 代理拉取 raw GitHub Markdown，供详情弹窗骨架屏后直出渲染
	m.mu.Lock()
	if cached, ok := m.recipeCache[id]; ok {
		m.mu.Unlock()
		return cached, nil
	}
	var remoteURL string
	for _, item := range m.loadGalleryLocked() {
		if item.ID == id {
			remoteURL = item.RecipeURL
			break
		}
	}
	m.mu.Unlock()
	if remoteURL != "" {
		if text, ok := fetchRemoteRecipeDoc(remoteURL); ok {
			m.mu.Lock()
			if m.recipeCache == nil {
				m.recipeCache = map[string]string{}
			}
			m.recipeCache[id] = text
			m.mu.Unlock()
			return text, nil
		}
	}
	return "", fmt.Errorf("%w: recipe for %q", ErrPluginNotFound, id)
}

type StandPluginActionSummary struct {
	PluginID   string
	PluginName string
	Action     PluginAction
	CommandRef string // "<plugin_id>:<action_id>"
}

// AllowedActionsForCC 返回指定 Stand 在当前 CC 边界下实际可调用的插件动作清单（四层闸门交集）。
func (m *PluginManager) AllowedActionsForCC(standID string, boundary *CCBoundary) []StandPluginActionSummary {
	m.mu.Lock()
	defer m.mu.Unlock()
	entries, err := m.listLocked("")
	if err != nil {
		return nil
	}
	var out []StandPluginActionSummary
	for _, entry := range entries {
		if !entry.Installed || !entry.Enabled || entry.Status != "active" {
			continue
		}
		if standID != "" && entry.StandIDs != nil && !slices.Contains(*entry.StandIDs, standID) {
			continue
		}
		for _, act := range entry.Actions {
			if !pluginActionFor(act, "model") {
				continue
			}
			if act.RequiresPermission != "" && !slices.Contains(entry.GrantedPermissions, act.RequiresPermission) {
				continue
			}
			if !pluginActionAllowedByCCBoundary(entry.ID, act.ID, boundary) {
				continue
			}
			out = append(out, StandPluginActionSummary{
				PluginID:   entry.ID,
				PluginName: entry.Name,
				Action:     act,
				CommandRef: entry.ID + ":" + act.ID,
			})
		}
	}
	return out
}

// pluginActionFor 判断一个动作给不给某一方用：model 是 Stand，app 是插件自己的页面。没写 visibility 时两边都给。
func pluginActionFor(action PluginAction, audience string) bool {
	return len(action.Visibility) == 0 || slices.Contains(action.Visibility, audience)
}

func pluginActionAllowedByCCBoundary(pluginID, actionID string, boundary *CCBoundary) bool {
	if boundary == nil {
		return true
	}
	fullRef := "plugin:" + pluginID + ":" + actionID
	if checkpoint.ActionAllowed(boundary.AllowedActions, fullRef) {
		return true
	}
	// 兼容旧 CC 的 "todo" 动作名映射到官方 todos 插件
	return pluginID == "todos" && checkpoint.ActionAllowed(boundary.AllowedActions, "todo")
}

func officialPluginRecipe(id string) string {
	switch id {
	case "todos":
		return `# 待办（cc-stand 官方插件）

## 概览
连接你的钉钉待办，在控制台提供独立的「待办」页面，同时为 Stand 提供到期触发器与建待办、标记完成动作。

## 你会看到什么
- 导航栏出现「待办」入口（路由 /plugins/todos），实时同步钉钉待办并支持按「待完成 / 已完成 / 全部」筛选。
- 支持在页面直接新建待办、勾选完成状态（带回读确认）。

## 触发器与动作（CC 联动）
- 触发器 todos:due_soon：待办临近截止时间前（默认提前 60 分钟，可按 lead_minutes 调整）触发目标 Stand 跟进。
- 触发器 todos:overdue：待办超过截止时间仍未完成时（可设 grace_minutes 宽限分钟）触发 Stand 提醒跟进。
- 动作 todos:todo_list（只读）/ todos:todo_create / todos:todo_update / todos:todo_done：Stand 在 CC 边界与发送策略允许的前提下，可通过 cc-stand plugin act 或标准动作计划受控查看、创建、修改或完成待办。

## 权限与数据边界
- todo.read（只读）：读取你的待办列表与详情。
- todo.write（对外写入）：创建待办或修改完成状态。
- 持久化目录：plugin-data/todos/，不读写主库 state.db，不接触平台登录凭据。

## 验收清单
1. 安装并授权后，导航出现「待办」页签，列表与钉钉待办一致。
2. 新建或勾选完成待办后，状态同步回钉钉。
3. 停用或卸载插件后，导航入口立即移除，对应触发器自动静默跳过。
`
	case "calendar":
		return `# 日历（cc-stand 官方插件）

## 概览
连接你的钉钉主日历，在控制台提供独立的月历与当日日程视图，同时支持日程开始前动态触发 Stand 与受控建会/改期。

## 你会看到什么
- 导航栏出现「日历」入口（路由 /plugins/calendar），按月历展示你的钉钉主日历日程。
- 支持查看当日日程、新建日程（可选自动附带钉钉视频会议）、改时间与取消日程。

## 触发器与动作（CC 联动）
- 触发器 calendar:before_event：在日程开始前指定分钟数（默认 30 分钟，支持 title_keywords 过滤）触发 Stand 准备材料；日程改期后，旧时间点自动失效、新时间窗口重新触发。
- 触发器 calendar:after_event：在日程结束后指定分钟数（默认 5 分钟，支持 title_keywords 过滤）触发 Stand 整理会议纪要、提炼待办并沉淀到知识库；日程改期后随之重算。
- 动作 calendar:event_list（只读）/ calendar:event_create / calendar:event_update / calendar:event_delete：Stand 在 CC 边界与发送策略允许的前提下，可通过 cc-stand plugin act 受控查看、创建、调整时间或取消日程。

## 权限与数据边界
- calendar.read（只读）：读取你的主日历日程列表与详情。
- calendar.write（对外写入）：创建、修改或取消主日历日程。
- 持久化目录：plugin-data/calendar/，不读写主库 state.db，不接触平台登录凭据。

## 验收清单
1. 安装并授权后，导航出现「日历」页签，月历与当日日程实时同步钉钉。
2. 新建日程、改时间或取消日程后，钉钉主日历同步更新。
3. 给日程改期后，calendar:before_event 触发器按新开始时间重新计算，不会重复沿用旧时间。
`
	default:
		return ""
	}
}

const pluginsAgentsGuide = `# cc-stand 插件目录说明（自动维护，勿手动修改）

本目录保存 cc-stand 的用户级插件，每个插件一个独立子目录：plugins/<id>/。

## 安装与审计纪律（全局 Stand 必读）
1. 写任何文件前，先通读目标仓库的 RECIPE.md、plugin.yaml 及全部源码。
2. 向用户明确汇报：该插件声明了哪些权限（只读 / 本地写入 / 对外写入）、是否访问外网、是否执行本地命令或读写插件目录外的文件。
3. 放入 plugins/<id>/ 时不得覆盖已有同名插件；持久化数据归 plugin-data/<id>/，严禁读写 state.db 或平台凭据。
4. 放好文件后必须运行静态校验：cc-stand plugin check <data_dir>/plugins/<id>。
5. Agent 禁止直接调用安装、授权或卸载写接口（后端会返回 403）；校验通过后请引导用户在控制台「插件」页点击「同意并安装」。
6. 已安装的插件改了任何文件都会暂停，等本人在控制台重新确认；一次改完再请用户确认。

## plugin.yaml 最小格式（cc-stand.plugin/v1）
- 必填：api_version (cc-stand.plugin/v1)、id (^[a-z0-9][a-z0-9-]{0,31}$)、name
- 运行时：runtime.kind 支持 builtin | cli | http（cli 插件通过 actions[].command 和 triggers[].command 声明可执行命令或插件内相对脚本；http 插件通过 runtime.endpoint 或 actions[].endpoint 声明请求地址；单次超时上限 30 秒）
- 权限：permissions[].risk 仅支持 read | local_write | external_write
- 触发器与动作：requires_permission 必须引用顶层 permissions 已声明的 ID；外发写动作受 CC send_policy（默认需批准）约束；动作的 visibility 可写 model（给 Stand 用）、app（给插件页面用），不写两边都给
- CLI 子进程契约：宿主自动注入 CC_STAND_PLUGIN_DATA_DIR（独立数据目录 plugin-data/<id>/）和最小环境变量，通过 stdin 传入 JSON 请求，读取 stdout JSON 结果；严禁读写主库 state.db。运行时产生的文件一律写进 CC_STAND_PLUGIN_DATA_DIR，写在插件目录里会被当成改了代码而暂停插件
- 触发器脚本返回的每个事件要带 entity_id；同一对象可能多次触发时必须带 occurrence_time（这次发生的时间），不带则同一对象只触发一次
- 自定义页面沙箱：page.kind 设为 html 并设置 page.entry（相对路径，如 index.html），可选 page.nav_icon（approvals | contacts | database | file | globe | terminal | workflow | bell | sparkles），路由自动挂载在 /plugins/app/<id>；页面运行在 sandbox="allow-scripts" 且禁止直连网络的 iframe 中，加载后向 parent.postMessage({type:"cc-stand:plugin-ready"},"*") 握手（宿主回传 cc-stand:host-init，含 plugin 元数据、theme 与 palette 配色），收到 host-init 后应自动拉取首屏数据并以结构化列表/卡片呈现（避免裸露原始 JSON）；界面使用紧凑 13px 字号并消费 host-init.palette 的主色与边框色（避免硬编码大号标题或未自定义 appearance 的原生下拉框），通过 parent.postMessage({type:"cc-stand:plugin-call",request_id,action,params},"*") 调用已声明动作并监听 cc-stand:plugin-result
`

func (m *PluginManager) List(sortBy string) ([]PluginEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.listLocked(sortBy)
}

func (m *PluginManager) Get(id string) (PluginEntry, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entries, err := m.listLocked("")
	if err != nil {
		return PluginEntry{}, false, err
	}
	for _, entry := range entries {
		if entry.ID == id {
			return entry, true, nil
		}
	}
	return PluginEntry{}, false, nil
}

func (m *PluginManager) GetManifest(id string) (PluginManifest, PluginEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !pluginIDPattern.MatchString(id) {
		return PluginManifest{}, PluginEntry{}, fmt.Errorf("%w: invalid plugin id %q", ErrPluginInvalid, id)
	}
	states, err := m.loadStatesLocked()
	if err != nil {
		return PluginManifest{}, PluginEntry{}, err
	}
	state := states[id]
	manifestPath := m.manifestPath(id)
	if _, err := os.Stat(manifestPath); err == nil {
		manifest, loadErr := readAndValidateManifest(manifestPath, id)
		if loadErr != nil {
			return PluginManifest{}, PluginEntry{}, fmt.Errorf("%w: %v", ErrPluginInvalid, loadErr)
		}
		manifest = m.enrichOfficialBuiltinManifest(id, manifest)
		return manifest, m.buildEntryLocked(id, manifest, true, state), nil
	}
	if def, ok := m.catalog[id]; ok {
		return def, m.buildEntryLocked(id, def, false, state), nil
	}
	return PluginManifest{}, PluginEntry{}, fmt.Errorf("%w: %s", ErrPluginNotFound, id)
}

func (m *PluginManager) IsActive(id string) (bool, PluginEntry, error) {
	entry, ok, err := m.Get(id)
	if err != nil || !ok {
		return false, PluginEntry{}, err
	}
	return entry.Installed && entry.Enabled && entry.Status == "active", entry, nil
}

// AuthorizeAction 执行运行时前三层权限检查（插件激活 ∩ 权限已授 ∩ Stand 白名单）；第四层由 CC 边界与 send_policy 负责。
func (m *PluginManager) AuthorizeAction(pluginID, actionID, standID string) (PluginManifest, PluginEntry, PluginAction, error) {
	manifest, entry, err := m.GetManifest(pluginID)
	if err != nil {
		return PluginManifest{}, PluginEntry{}, PluginAction{}, err
	}
	if !entry.Installed || !entry.Enabled || entry.Status != "active" {
		return manifest, entry, PluginAction{}, pluginInactiveError(entry)
	}
	if standID != "" && !pluginAllowsStand(entry.StandIDs, standID) {
		return manifest, entry, PluginAction{}, fmt.Errorf("%w: stand %q is not allowed for plugin %q", ErrPluginStandDenied, standID, pluginID)
	}
	for _, act := range manifest.Actions {
		if act.ID != actionID {
			continue
		}
		if req := strings.TrimSpace(act.RequiresPermission); req != "" {
			if len(missingPermissions([]string{req}, entry.GrantedPermissions)) > 0 {
				return manifest, entry, act, fmt.Errorf("%w: missing permission %q", ErrPluginPermissionDenied, req)
			}
		}
		return manifest, entry, act, nil
	}
	return manifest, entry, PluginAction{}, fmt.Errorf("%w: %s.%s", ErrPluginActionNotFound, pluginID, actionID)
}

// pluginInactiveError 带上插件停下来的原因，Agent 才能转告本人该做什么。
func pluginInactiveError(entry PluginEntry) error {
	if entry.Error != "" {
		return fmt.Errorf("%w: %s（%s）", ErrPluginDisabled, entry.ID, entry.Error)
	}
	return fmt.Errorf("%w: %s", ErrPluginDisabled, entry.ID)
}

// AuthorizeLegacyAction 校验插件出现之前就有的内置动作（CC 轮次里的 todo_*）。
// 本人从没装过这个插件（没有状态行）时沿用原有行为放行；装过之后（含停用、卸载、待重审）按插件授权判断。
// 读不到状态时返回错误，不当作没装过。
func (m *PluginManager) AuthorizeLegacyAction(pluginID, actionID, standID string) error {
	m.mu.Lock()
	_, everInstalled, err := m.getStateLocked(pluginID)
	m.mu.Unlock()
	if err != nil {
		return fmt.Errorf("load plugin state %q: %w", pluginID, err)
	}
	if !everInstalled {
		return nil
	}
	_, _, _, err = m.AuthorizeAction(pluginID, actionID, standID)
	return err
}

// AuthorizeTrigger 校验指定插件触发器是否对目标 Stand 处于可触发状态。
func (m *PluginManager) AuthorizeTrigger(pluginID, triggerID, standID string) (PluginManifest, PluginEntry, PluginTrigger, error) {
	manifest, entry, err := m.GetManifest(pluginID)
	if err != nil {
		return PluginManifest{}, PluginEntry{}, PluginTrigger{}, err
	}
	if !entry.Installed || !entry.Enabled || entry.Status != "active" {
		return manifest, entry, PluginTrigger{}, pluginInactiveError(entry)
	}
	if standID != "" && !pluginAllowsStand(entry.StandIDs, standID) {
		return manifest, entry, PluginTrigger{}, fmt.Errorf("%w: stand %q is not allowed for plugin %q", ErrPluginStandDenied, standID, pluginID)
	}
	for _, trig := range manifest.Triggers {
		if trig.ID != triggerID {
			continue
		}
		if req := strings.TrimSpace(trig.RequiresPermission); req != "" {
			if len(missingPermissions([]string{req}, entry.GrantedPermissions)) > 0 {
				return manifest, entry, trig, fmt.Errorf("%w: missing permission %q", ErrPluginPermissionDenied, req)
			}
		}
		return manifest, entry, trig, nil
	}
	return manifest, entry, PluginTrigger{}, fmt.Errorf("%w: trigger %s:%s", ErrPluginNotFound, pluginID, triggerID)
}

// TriggerBlockedReason 说明一条开着的插件 CC 现在为什么不会触发，给本人看；能触发时为空。
func (m *PluginManager) TriggerBlockedReason(sourceRef, standID string) string {
	pluginID, triggerID, _ := strings.Cut(sourceRef, ":")
	_, entry, _, err := m.AuthorizeTrigger(pluginID, triggerID, standID)
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrPluginInvalid):
		return "插件清单有误"
	case errors.Is(err, ErrPluginStandDenied):
		return "插件没有给这个 Stand 用"
	case entry.Status == "pending_reapproval":
		return "插件待重新确认"
	case entry.Status == "disabled":
		return "插件已停用"
	case !entry.Installed:
		return "插件已卸载"
	default:
		return "插件已没有这个触发器"
	}
}

// ActiveSkillsForStand 返回对指定 Stand 生效的已启用插件 skills/ 文档（只读且防目录逃逸）。
func (m *PluginManager) ActiveSkillsForStand(standID string) []PluginSkillRef {
	entries, err := m.List("")
	if err != nil {
		return nil
	}
	var out []PluginSkillRef
	for _, entry := range entries {
		if !entry.Installed || !entry.Enabled || entry.Status != "active" {
			continue
		}
		if standID != "" && !pluginAllowsStand(entry.StandIDs, standID) {
			continue
		}
		manifest, _, err := m.GetManifest(entry.ID)
		if err != nil || len(manifest.Skills) == 0 {
			continue
		}
		for _, rel := range manifest.Skills {
			full, err := m.resolvePluginFile(entry.ID, rel)
			if err != nil {
				continue
			}
			raw, err := os.ReadFile(full)
			if err != nil {
				continue
			}
			text := strings.TrimSpace(string(raw))
			if text == "" {
				continue
			}
			out = append(out, PluginSkillRef{
				PluginID:   entry.ID,
				PluginName: entry.Name,
				Path:       filepath.ToSlash(filepath.Join("plugins", entry.ID, filepath.Clean(rel))),
				Content:    text,
			})
		}
	}
	return out
}

func (m *PluginManager) Install(id string, grantedPermissions []string, sourceURL string) (PluginEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !pluginIDPattern.MatchString(id) {
		return PluginEntry{}, fmt.Errorf("%w: invalid plugin id %q", ErrPluginInvalid, id)
	}
	def, inCatalog := m.catalog[id]
	manifestPath := m.manifestPath(id)
	if !inCatalog {
		loaded, err := readAndValidateManifest(manifestPath, id)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return PluginEntry{}, fmt.Errorf("%w: %s", ErrPluginNotFound, id)
			}
			return PluginEntry{}, fmt.Errorf("%w: %v", ErrPluginInvalid, err)
		}
		def = loaded
	} else {
		if err := os.MkdirAll(filepath.Dir(manifestPath), 0o755); err != nil {
			return PluginEntry{}, fmt.Errorf("create plugin dir: %w", err)
		}
		if _, err := os.Stat(manifestPath); errors.Is(err, os.ErrNotExist) {
			raw, err := yaml.Marshal(def)
			if err != nil {
				return PluginEntry{}, fmt.Errorf("encode plugin manifest: %w", err)
			}
			if err := dingconfig.WriteFileAtomic(manifestPath, raw, 0o644); err != nil {
				return PluginEntry{}, fmt.Errorf("write plugin manifest: %w", err)
			}
		} else if err == nil {
			loaded, loadErr := readAndValidateManifest(manifestPath, id)
			if loadErr != nil {
				return PluginEntry{}, fmt.Errorf("%w: %v", ErrPluginInvalid, loadErr)
			}
			def = loaded
		} else {
			return PluginEntry{}, err
		}
		if recipe := officialPluginRecipe(id); recipe != "" {
			recipePath := filepath.Join(filepath.Dir(manifestPath), "RECIPE.md")
			if _, statErr := os.Stat(recipePath); errors.Is(statErr, os.ErrNotExist) {
				_ = dingconfig.WriteFileAtomic(recipePath, []byte(recipe), 0o644)
			}
		}
	}

	required := permissionIDs(def.Permissions)
	granted := normalizeStringList(grantedPermissions)
	if len(granted) == 0 && len(required) > 0 {
		return PluginEntry{}, fmt.Errorf("%w: granted_permissions confirmation is required: %s", ErrPluginInvalid, strings.Join(required, ", "))
	}
	if missing := missingPermissions(required, granted); len(missing) > 0 {
		return PluginEntry{}, fmt.Errorf("%w: missing required permissions: %s", ErrPluginInvalid, strings.Join(missing, ", "))
	}

	prev, _, err := m.getStateLocked(id)
	if err != nil {
		return PluginEntry{}, err
	}
	digest, err := m.contentDigestLocked(id)
	if err != nil {
		return PluginEntry{}, fmt.Errorf("%w: %v", ErrPluginInvalid, err)
	}
	rec := PluginStateRecord{
		ID:                 id,
		Installed:          true,
		Enabled:            true,
		GrantedPermissions: granted,
		ApprovedDigest:     digest,
		StandIDs:           prev.StandIDs,
		SourceURL:          firstNonEmpty(prev.SourceURL, strings.TrimSpace(sourceURL), def.Homepage), // 以导入时记下的来源为准，展示链接不能覆盖它
		UpdatedAt:          time.Now(),
	}
	if err := m.putStateLocked(rec); err != nil {
		return PluginEntry{}, err
	}
	return m.buildEntryLocked(id, def, true, rec), nil
}

func (m *PluginManager) Update(id string, patch PluginPatch) (PluginEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !pluginIDPattern.MatchString(id) {
		return PluginEntry{}, fmt.Errorf("%w: invalid plugin id %q", ErrPluginInvalid, id)
	}
	state, ok, err := m.getStateLocked(id)
	if err != nil {
		return PluginEntry{}, err
	}
	if !ok || !state.Installed {
		return PluginEntry{}, fmt.Errorf("%w: %s is not installed", ErrPluginNotFound, id)
	}
	if patch.Enabled != nil {
		state.Enabled = *patch.Enabled
	}
	if patch.ResetStandIDs {
		state.StandIDs = nil
	} else if patch.StandIDs != nil {
		copied := normalizeStringList(*patch.StandIDs)
		state.StandIDs = &copied
	}
	if patch.GrantedPermissions != nil {
		// 重新授权针对的是现在这份文件。
		if state.ApprovedDigest, err = m.contentDigestLocked(id); err != nil {
			return PluginEntry{}, fmt.Errorf("%w: %v", ErrPluginInvalid, err)
		}
		state.GrantedPermissions = normalizeStringList(*patch.GrantedPermissions)
	}
	state.UpdatedAt = time.Now()
	if err := m.putStateLocked(state); err != nil {
		return PluginEntry{}, err
	}
	entries, err := m.listLocked("")
	if err != nil {
		return PluginEntry{}, err
	}
	for _, entry := range entries {
		if entry.ID == id {
			return entry, nil
		}
	}
	return PluginEntry{}, fmt.Errorf("%w: %s", ErrPluginNotFound, id)
}

func (m *PluginManager) Uninstall(id string, purgeData bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !pluginIDPattern.MatchString(id) {
		return fmt.Errorf("%w: invalid plugin id %q", ErrPluginInvalid, id)
	}
	if _, official := m.catalog[id]; official {
		// 官方插件卸载后留一行 installed=0：AuthorizeLegacyAction 靠它区分「本人卸载了」和「从没装过」。
		if err := m.putStateLocked(PluginStateRecord{ID: id, UpdatedAt: time.Now()}); err != nil {
			return err
		}
	} else if err := m.deleteStateLocked(id); err != nil {
		return err
	}
	dir := filepath.Join(m.rootDir, id)
	if err := os.RemoveAll(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove plugin dir: %w", err)
	}
	if purgeData {
		dataPath := filepath.Join(m.pluginData, id)
		if err := os.RemoveAll(dataPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove plugin data dir: %w", err)
		}
	}
	return nil
}

// CheckPluginDir 对本地插件目录做无副作用静态校验（供 cc-stand plugin check 与 API 共用）。
func CheckPluginDir(dir string) PluginCheckReport {
	return checkPluginDir(dir, true)
}

// checkPluginDir 的 requireDirID 表示目录名必须等于插件 id。导入的来源目录（例如 GitHub 归档解出的
// owner-repo-sha）不受这个限制：以清单里的 id 为准，落盘时再放进 plugins/<id>/。
func checkPluginDir(dir string, requireDirID bool) PluginCheckReport {
	clean := filepath.Clean(strings.TrimSpace(dir))
	report := PluginCheckReport{Path: clean}
	info, err := os.Stat(clean)
	if err != nil {
		report.Errors = append(report.Errors, fmt.Sprintf("目录不可访问：%v", err))
		return report
	}
	if !info.IsDir() {
		report.Errors = append(report.Errors, "目标路径不是目录")
		return report
	}
	expectedID := ""
	if requireDirID {
		expectedID = filepath.Base(clean)
		report.ID = expectedID
		if !pluginIDPattern.MatchString(expectedID) {
			report.Errors = append(report.Errors, fmt.Sprintf("目录名 %q 不符合插件 ID 规范（^[a-z0-9][a-z0-9-]{0,31}$）", expectedID))
		}
	}
	manifestPath := filepath.Join(clean, pluginManifestFile)
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		report.Errors = append(report.Errors, fmt.Sprintf("缺少 %s：%v", pluginManifestFile, err))
		return report
	}
	var manifest PluginManifest
	if err := yaml.Unmarshal(raw, &manifest); err != nil {
		report.Errors = append(report.Errors, fmt.Sprintf("解析 %s 失败：%v", pluginManifestFile, err))
		return report
	}
	errs, warns := validateManifestRules(&manifest, expectedID, clean)
	if !requireDirID {
		report.ID = manifest.ID
	}
	report.Errors = append(report.Errors, errs...)
	report.Warnings = append(report.Warnings, warns...)
	if _, err := os.Stat(filepath.Join(clean, "RECIPE.md")); errors.Is(err, os.ErrNotExist) {
		report.Warnings = append(report.Warnings, "建议补充 RECIPE.md，方便全局 Stand 在安装前审计风险与辅助配置")
	}
	report.Manifest = &manifest
	report.OK = len(report.Errors) == 0
	return report
}

// CheckPluginYAML 对单个 plugin.yaml 文本做静态校验。
func CheckPluginYAML(expectedID, raw string) PluginCheckReport {
	report := PluginCheckReport{ID: strings.TrimSpace(expectedID)}
	var manifest PluginManifest
	if err := yaml.Unmarshal([]byte(raw), &manifest); err != nil {
		report.Errors = append(report.Errors, fmt.Sprintf("解析 YAML 失败：%v", err))
		return report
	}
	if report.ID == "" {
		report.ID = strings.TrimSpace(manifest.ID)
	}
	errs, warns := validateManifestRules(&manifest, report.ID, "")
	report.Errors = append(report.Errors, errs...)
	report.Warnings = append(report.Warnings, warns...)
	report.Manifest = &manifest
	report.OK = len(report.Errors) == 0
	return report
}

func validateManifestRules(manifest *PluginManifest, expectedID, pluginDir string) ([]string, []string) {
	var errs, warns []string
	if ver := strings.TrimSpace(manifest.APIVersion); ver != "" && ver != pluginAPIVersion {
		errs = append(errs, fmt.Sprintf("不支持的 api_version %q（当前仅支持 %s）", ver, pluginAPIVersion))
	}
	manifest.ID = strings.TrimSpace(manifest.ID)
	manifest.Name = strings.TrimSpace(manifest.Name)
	if manifest.ID == "" {
		manifest.ID = expectedID
	}
	if !pluginIDPattern.MatchString(manifest.ID) {
		errs = append(errs, fmt.Sprintf("无效插件 id %q", manifest.ID))
	} else if expectedID != "" && manifest.ID != expectedID {
		errs = append(errs, fmt.Sprintf("清单 id %q 必须与目录名 %q 一致", manifest.ID, expectedID))
	}
	if manifest.Name == "" {
		errs = append(errs, "缺少必填字段 name")
	}

	// 规范化权限风险三档：read | local_write | external_write（兼容旧 low/medium/high）
	permSet := make(map[string]bool, len(manifest.Permissions))
	for i := range manifest.Permissions {
		p := &manifest.Permissions[i]
		p.ID = strings.TrimSpace(p.ID)
		p.Label = strings.TrimSpace(p.Label)
		if p.ID == "" {
			errs = append(errs, "permissions 存在空 id")
			continue
		}
		if permSet[p.ID] {
			errs = append(errs, fmt.Sprintf("permissions 存在重复 id %q", p.ID))
		}
		permSet[p.ID] = true
		p.Risk = normalizePermissionRisk(p.Risk)
		if p.Risk == "" {
			errs = append(errs, fmt.Sprintf("permission %q 的 risk 无效（仅支持 read | local_write | external_write）", p.ID))
		}
		if p.Label == "" {
			warns = append(warns, fmt.Sprintf("permission %q 缺少面向用户的 label 说明", p.ID))
		}
	}

	// 校验触发器
	triggerSet := make(map[string]bool, len(manifest.Triggers))
	for _, t := range manifest.Triggers {
		tid := strings.TrimSpace(t.ID)
		if !pluginSubIDPattern.MatchString(tid) {
			errs = append(errs, fmt.Sprintf("触发器 id %q 非法", t.ID))
		} else if triggerSet[tid] {
			errs = append(errs, fmt.Sprintf("触发器 id %q 重复", tid))
		}
		triggerSet[tid] = true
		if req := strings.TrimSpace(t.RequiresPermission); req != "" && !permSet[req] {
			errs = append(errs, fmt.Sprintf("触发器 %q 引用了未在 permissions 声明的权限 %q", tid, req))
		}
		if t.TimeoutSec < 0 || t.TimeoutSec > 30 {
			errs = append(errs, fmt.Sprintf("触发器 %q 的 timeout_sec 超出范围（0~30）", tid))
		}
		if len(t.Command) > 0 {
			if err := validatePluginCommandPath(pluginDir, t.Command[0]); err != nil {
				errs = append(errs, fmt.Sprintf("触发器 %q 的 command 路径非法：%v", tid, err))
			}
		}
	}

	// 校验动作
	actionSet := make(map[string]bool, len(manifest.Actions))
	for i, a := range manifest.Actions {
		aid := strings.TrimSpace(a.ID)
		if !pluginSubIDPattern.MatchString(aid) {
			errs = append(errs, fmt.Sprintf("动作 id %q 非法", a.ID))
		} else if actionSet[aid] {
			errs = append(errs, fmt.Sprintf("动作 id %q 重复", aid))
		}
		actionSet[aid] = true
		if req := strings.TrimSpace(a.RequiresPermission); req != "" && !permSet[req] {
			errs = append(errs, fmt.Sprintf("动作 %q 引用了未在 permissions 声明的权限 %q", aid, req))
		}
		if se := strings.TrimSpace(a.SideEffect); se != "" && normalizePermissionRisk(se) == "" {
			errs = append(errs, fmt.Sprintf("动作 %q 的 side_effect %q 无效", aid, se))
		} else if effective := effectiveActionSideEffect(*manifest, a); se == "" {
			// 漏填时取所引用权限的风险档，不按 read 处理；写回清单，页面和审批看到的是同一档。
			manifest.Actions[i].SideEffect = effective
		} else if declared := normalizePermissionRisk(se); declared != effective {
			errs = append(errs, fmt.Sprintf("动作 %q 的 side_effect 是 %s，低于所引用权限 %q 的风险 %s", aid, declared, strings.TrimSpace(a.RequiresPermission), effective))
		} else if risk := declaredPermissionRisk(*manifest, a.RequiresPermission); risk != "" && risk != declared {
			warns = append(warns, fmt.Sprintf("动作 %q 的 side_effect 是 %s，高于所引用权限 %q 的风险 %s；授权时只会按权限的风险提示本人，建议调高权限风险", aid, declared, strings.TrimSpace(a.RequiresPermission), risk))
		}
		if a.TimeoutSec < 0 || a.TimeoutSec > 30 {
			errs = append(errs, fmt.Sprintf("动作 %q 的 timeout_sec 超出范围（0~30）", aid))
		}
		for _, v := range a.Visibility {
			if v != "model" && v != "app" {
				errs = append(errs, fmt.Sprintf("动作 %q 的 visibility %q 无效（仅支持 model | app）", aid, v))
			}
		}
		if len(a.Command) > 0 {
			if err := validatePluginCommandPath(pluginDir, a.Command[0]); err != nil {
				errs = append(errs, fmt.Sprintf("动作 %q 的 command 路径非法：%v", aid, err))
			}
		} else if strings.EqualFold(strings.TrimSpace(manifest.Runtime.Kind), "cli") {
			warns = append(warns, fmt.Sprintf("CLI 插件动作 %q 未声明 command", aid))
		}
		if strings.EqualFold(strings.TrimSpace(manifest.Runtime.Kind), "http") {
			if _, _, err := validatePluginHTTPTarget(manifest.Runtime.Endpoint, a.Endpoint, a.Method); err != nil {
				errs = append(errs, fmt.Sprintf("HTTP 插件动作 %q 配置非法：%v", aid, err))
			}
		}
	}

	// 校验页面
	if manifest.Page != nil {
		kind := strings.ToLower(strings.TrimSpace(manifest.Page.Kind))
		if kind == "" {
			kind = "builtin"
		}
		if kind != "builtin" && kind != "html" {
			errs = append(errs, fmt.Sprintf("不支持的 page.kind %q（支持 builtin | html）", manifest.Page.Kind))
		}
		if kind == "html" && strings.TrimSpace(manifest.Page.Route) == "" {
			manifest.Page.Route = "/plugins/app/" + manifest.ID
		}
		if manifest.Page.Route != "" && !strings.HasPrefix(manifest.Page.Route, "/") {
			errs = append(errs, "page.route 必须以 / 开头")
		}
		if kind == "html" && strings.TrimSpace(manifest.Page.Entry) != "" {
			if err := validateRelativePluginPath(manifest.Page.Entry); err != nil {
				errs = append(errs, fmt.Sprintf("page.entry 非法：%v", err))
			} else if pluginDir != "" {
				if _, err := resolveSafeSubpath(pluginDir, manifest.Page.Entry); err != nil {
					errs = append(errs, fmt.Sprintf("page.entry 不可访问或越界：%v", err))
				}
			}
		}
	}

	// 校验 skills/ 路径防逃逸
	for _, rel := range manifest.Skills {
		if err := validateRelativePluginPath(rel); err != nil {
			errs = append(errs, fmt.Sprintf("skills 路径 %q 非法：%v", rel, err))
			continue
		}
		if pluginDir != "" {
			if _, err := resolveSafeSubpath(pluginDir, rel); err != nil {
				errs = append(errs, fmt.Sprintf("skills 文件 %q 不存在或越界：%v", rel, err))
			}
		}
	}

	return errs, warns
}

func normalizePermissionRisk(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "read", "low":
		return "read"
	case "local_write", "medium":
		return "local_write"
	case "external_write", "high":
		return "external_write"
	default:
		return ""
	}
}

// declaredPermissionRisk 返回清单里某项权限的风险档；没有声明这项权限时为空。
func declaredPermissionRisk(manifest PluginManifest, permission string) string {
	permission = strings.TrimSpace(permission)
	for _, p := range manifest.Permissions {
		if permission != "" && strings.TrimSpace(p.ID) == permission {
			return normalizePermissionRisk(p.Risk)
		}
	}
	return ""
}

// effectiveActionSideEffect 是判断要不要本人批准时用的风险档：动作的 side_effect 和所引用权限的 risk 取较高的一档。
func effectiveActionSideEffect(manifest PluginManifest, action PluginAction) string {
	rank := map[string]int{"read": 0, "local_write": 1, "external_write": 2}
	effect := normalizePermissionRisk(action.SideEffect)
	if risk := declaredPermissionRisk(manifest, action.RequiresPermission); rank[risk] > rank[effect] {
		return risk
	}
	return effect
}

func validatePluginCommandPath(pluginDir, bin string) error {
	trimmed := strings.TrimSpace(bin)
	if trimmed == "" {
		return errors.New("command executable is empty")
	}
	// 仅在看起来是相对路径或包含路径分隔符时执行目录逃逸检查；普通 PATH 命令名（如 python3 / sh / kbase）放行
	if strings.HasPrefix(trimmed, "/") || filepath.IsAbs(trimmed) {
		return errors.New("不允许在 command 中使用绝对路径，请使用插件内相对路径或 PATH 命令名")
	}
	if strings.ContainsAny(trimmed, `/\`) || strings.HasPrefix(trimmed, ".") {
		if err := validateRelativePluginPath(trimmed); err != nil {
			return err
		}
		if pluginDir != "" {
			if _, err := resolveSafeSubpath(pluginDir, trimmed); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateRelativePluginPath(rel string) error {
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" {
		return errors.New("path is empty")
	}
	if strings.HasPrefix(trimmed, "/") || strings.Contains(trimmed, "\\") {
		return errors.New("must be a relative slash path")
	}
	cleaned := filepath.ToSlash(filepath.Clean(trimmed))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return errors.New("path escapes plugin root")
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") {
			return fmt.Errorf("forbidden segment %q", seg)
		}
	}
	return nil
}

func resolveSafeSubpath(rootDir, rel string) (string, error) {
	if err := validateRelativePluginPath(rel); err != nil {
		return "", err
	}
	realRoot, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		return "", err
	}
	full := filepath.Join(rootDir, filepath.FromSlash(filepath.Clean(rel)))
	realFull, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", err
	}
	if realFull != realRoot && !strings.HasPrefix(realFull, realRoot+string(os.PathSeparator)) {
		return "", errors.New("symlink escapes plugin directory")
	}
	info, err := os.Stat(realFull)
	if err != nil || info.IsDir() {
		return "", errors.New("target is not a regular file")
	}
	return realFull, nil
}

func (m *PluginManager) resolvePluginFile(id, rel string) (string, error) {
	return resolveSafeSubpath(filepath.Join(m.rootDir, id), rel)
}

func readAndValidateManifest(path, expectedID string) (PluginManifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return PluginManifest{}, err
	}
	var manifest PluginManifest
	if err := yaml.Unmarshal(data, &manifest); err != nil {
		return PluginManifest{}, fmt.Errorf("parse %s: %w", pluginManifestFile, err)
	}
	errs, _ := validateManifestRules(&manifest, expectedID, filepath.Dir(path))
	if len(errs) > 0 {
		return PluginManifest{}, errors.New(strings.Join(errs, "; "))
	}
	return manifest, nil
}

func (m *PluginManager) listLocked(sortBy string) ([]PluginEntry, error) {
	states, err := m.loadStatesLocked()
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(m.order))
	ids := make([]string, 0, len(m.order))
	for _, id := range m.order {
		seen[id] = true
		ids = append(ids, id)
	}
	if dirEntries, err := os.ReadDir(m.rootDir); err == nil {
		var extra []string
		for _, d := range dirEntries {
			if !d.IsDir() || strings.HasPrefix(d.Name(), ".") {
				continue
			}
			if !pluginIDPattern.MatchString(d.Name()) || seen[d.Name()] {
				continue
			}
			seen[d.Name()] = true
			extra = append(extra, d.Name())
		}
		sort.Strings(extra)
		ids = append(ids, extra...)
	}

	out := make([]PluginEntry, 0, len(ids))
	for _, id := range ids {
		state := states[id]
		manifestPath := m.manifestPath(id)
		diskExists := false
		if _, err := os.Stat(manifestPath); err == nil {
			diskExists = true
		}
		if state.Installed || diskExists {
			loaded, loadErr := readAndValidateManifest(manifestPath, id)
			if loadErr != nil {
				fallback, hasFallback := m.catalog[id]
				name := id
				if hasFallback {
					name = fallback.Name
				}
				out = append(out, PluginEntry{
					ID:                 id,
					Name:               name,
					Category:           fallback.Category,
					Summary:            fallback.Summary,
					Author:             fallback.Author,
					Source:             fallback.Source,
					Official:           hasFallback,
					BuiltIn:            hasFallback,
					Installed:          state.Installed,
					Enabled:            state.Enabled,
					Status:             "error",
					Error:              loadErr.Error(),
					GrantedPermissions: state.GrantedPermissions,
					StandIDs:           cloneStringSlicePtr(state.StandIDs),
					ManifestPath:       filepath.ToSlash(filepath.Join("plugins", id, pluginManifestFile)),
				})
				continue
			}
			loaded = m.enrichOfficialBuiltinManifest(id, loaded)
			out = append(out, m.buildEntryLocked(id, loaded, true, state))
			continue
		}
		if def, ok := m.catalog[id]; ok {
			out = append(out, m.buildEntryLocked(id, def, false, state))
		}
	}

	// 追加社区 Gallery 条目（不与已扫描到的本地或官方 ID 重复），支持按 stars / updated 排序
	gallery := m.loadGalleryLocked()
	community := make([]PluginEntry, 0, len(gallery))
	for _, item := range gallery {
		if seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		community = append(community, item.toEntry())
	}
	sortCommunityEntries(community, sortBy)
	out = append(out, community...)
	return out, nil
}

func (m *PluginManager) enrichOfficialBuiltinManifest(id string, manifest PluginManifest) PluginManifest {
	def, ok := m.catalog[id]
	if !ok || strings.ToLower(strings.TrimSpace(manifest.Runtime.Kind)) != "builtin" {
		return manifest
	}
	declaredPerms := make(map[string]bool, len(manifest.Permissions))
	for _, p := range manifest.Permissions {
		declaredPerms[p.ID] = true
	}
	existingTriggers := make(map[string]bool, len(manifest.Triggers))
	for _, t := range manifest.Triggers {
		existingTriggers[t.ID] = true
	}
	for _, t := range def.Triggers {
		if existingTriggers[t.ID] {
			continue
		}
		if t.RequiresPermission != "" && !declaredPerms[t.RequiresPermission] {
			continue
		}
		manifest.Triggers = append(manifest.Triggers, t)
	}
	existingActions := make(map[string]bool, len(manifest.Actions))
	for _, a := range manifest.Actions {
		existingActions[a.ID] = true
	}
	for _, a := range def.Actions {
		if existingActions[a.ID] {
			continue
		}
		if a.RequiresPermission != "" && !declaredPerms[a.RequiresPermission] {
			continue
		}
		manifest.Actions = append(manifest.Actions, a)
	}
	return manifest
}

// pluginExternalCalls 列出插件会在本机执行的命令和会请求的地址，供本人授权前核对。
func pluginExternalCalls(manifest PluginManifest) (commands, urls []string) {
	add := func(list []string, item string) []string {
		if item == "" || slices.Contains(list, item) {
			return list
		}
		return append(list, item)
	}
	// 触发器的探测命令和 runtime.kind 无关，声明了就会执行。
	for _, t := range manifest.Triggers {
		commands = add(commands, strings.Join(t.Command, " "))
	}
	kind := strings.ToLower(strings.TrimSpace(manifest.Runtime.Kind))
	for _, a := range manifest.Actions {
		switch kind {
		case "cli":
			commands = add(commands, strings.Join(a.Command, " "))
		case "http":
			if target, err := resolvePluginHTTPEndpoint(manifest.Runtime.Endpoint, a.Endpoint); err == nil {
				urls = add(urls, target)
			}
		}
	}
	return commands, urls
}

func (m *PluginManager) buildEntryLocked(id string, manifest PluginManifest, onDisk bool, state PluginStateRecord) PluginEntry {
	_, isOfficial := m.catalog[id]
	entry := PluginEntry{
		ID:                 id,
		Name:               firstNonEmpty(manifest.Name, id),
		Version:            manifest.Version,
		Category:           manifest.Category,
		Summary:            manifest.Summary,
		Author:             manifest.Author,
		Source:             manifest.Source,
		Homepage:           firstNonEmpty(manifest.Homepage, state.SourceURL),
		Tags:               append([]string(nil), manifest.Tags...),
		Official:           isOfficial,
		BuiltIn:            isOfficial,
		RuntimeKind:        firstNonEmpty(manifest.Runtime.Kind, "builtin"),
		Installed:          state.Installed,
		Enabled:            state.Installed && state.Enabled,
		Permissions:        manifest.Permissions,
		GrantedPermissions: append([]string(nil), state.GrantedPermissions...),
		Triggers:           manifest.Triggers,
		Actions:            manifest.Actions,
		Artifacts:          manifest.Artifacts,
		StandIDs:           cloneStringSlicePtr(state.StandIDs),
		DataDir:            filepath.ToSlash(filepath.Join("plugin-data", id)),
	}
	entry.RunCommands, entry.RequestURLs = pluginExternalCalls(manifest)
	if manifest.Page != nil {
		entry.PageKind = firstNonEmpty(strings.ToLower(strings.TrimSpace(manifest.Page.Kind)), "builtin")
		route := strings.TrimSpace(manifest.Page.Route)
		if entry.PageKind == "html" {
			// 第三方 HTML 沙箱页面强制收口在 /plugins/app/<id>，防止清单声明劫持主控制台核心路由。
			route = "/plugins/app/" + id
		} else if isOfficial {
			switch route {
			case "/todos":
				route = "/plugins/todos"
			case "/calendar":
				route = "/plugins/calendar"
			}
		}
		entry.Page = route
		entry.NavIcon = manifest.Page.NavIcon
	}
	if onDisk || state.Installed {
		entry.ManifestPath = filepath.ToSlash(filepath.Join("plugins", id, pluginManifestFile))
	}
	switch {
	case !state.Installed:
		entry.Status = "available"
	case len(missingPermissions(permissionIDs(manifest.Permissions), state.GrantedPermissions)) > 0:
		entry.Status = "pending_reapproval"
		entry.Error = "插件声明了新权限，重新确认后才会继续运行"
	case m.contentChangedLocked(entry, manifest, state):
		entry.Status = "pending_reapproval"
		entry.Error = "插件的文件和上次确认时不同，重新确认后才会继续运行"
	case !state.Enabled:
		entry.Status = "disabled"
	default:
		entry.Status = "active"
	}
	return entry
}

func (m *PluginManager) manifestPath(id string) string {
	return filepath.Join(m.rootDir, id, pluginManifestFile)
}

func (m *PluginManager) loadStatesLocked() (map[string]PluginStateRecord, error) {
	if m.store != nil {
		return m.store.ListPluginStates()
	}
	out := make(map[string]PluginStateRecord, len(m.memStates))
	for k, v := range m.memStates {
		out[k] = v
	}
	return out, nil
}

func (m *PluginManager) getStateLocked(id string) (PluginStateRecord, bool, error) {
	if m.store != nil {
		return m.store.GetPluginState(id)
	}
	rec, ok := m.memStates[id]
	return rec, ok, nil
}

func (m *PluginManager) putStateLocked(rec PluginStateRecord) error {
	if m.store != nil {
		return m.store.PutPluginState(rec)
	}
	m.memStates[rec.ID] = rec
	return nil
}

func (m *PluginManager) deleteStateLocked(id string) error {
	if m.store != nil {
		return m.store.DeletePluginState(id)
	}
	delete(m.memStates, id)
	return nil
}

// migrateLegacyStateFileIfNeeded 一次性把早期演示版 plugins/.state.json 迁入 SQLite plugins 表。
func (m *PluginManager) migrateLegacyStateFileIfNeeded() error {
	if m.store == nil || strings.TrimSpace(m.rootDir) == "" {
		return nil
	}
	legacyPath := filepath.Join(m.rootDir, legacyStateFile)
	data, err := os.ReadFile(legacyPath)
	if err != nil {
		return nil
	}
	var payload struct {
		Plugins map[string]struct {
			Installed          bool      `json:"installed"`
			Enabled            bool      `json:"enabled"`
			GrantedPermissions []string  `json:"granted_permissions"`
			StandIDs           *[]string `json:"stand_ids"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil
	}
	existing, err := m.store.ListPluginStates()
	if err != nil {
		return err
	}
	for id, st := range payload.Plugins {
		if _, already := existing[id]; already || !pluginIDPattern.MatchString(id) {
			continue
		}
		_ = m.store.PutPluginState(PluginStateRecord{
			ID:                 id,
			Installed:          st.Installed,
			Enabled:            st.Enabled,
			GrantedPermissions: st.GrantedPermissions,
			StandIDs:           cloneStringSlicePtr(st.StandIDs),
			UpdatedAt:          time.Now(),
		})
	}
	_ = os.Rename(legacyPath, legacyPath+".migrated")
	return nil
}

func pluginAllowsStand(standIDs *[]string, standID string) bool {
	if standIDs == nil {
		return true
	}
	for _, id := range *standIDs {
		if id == standID {
			return true
		}
	}
	return false
}

func permissionIDs(perms []PluginPermission) []string {
	out := make([]string, 0, len(perms))
	for _, p := range perms {
		if id := strings.TrimSpace(p.ID); id != "" {
			out = append(out, id)
		}
	}
	return out
}

func missingPermissions(required, granted []string) []string {
	have := make(map[string]bool, len(granted))
	for _, g := range granted {
		have[strings.TrimSpace(g)] = true
	}
	var missing []string
	for _, r := range required {
		if !have[r] {
			missing = append(missing, r)
		}
	}
	return missing
}

func normalizeStringList(items []string) []string {
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

func cloneStringSlicePtr(in *[]string) *[]string {
	if in == nil {
		return nil
	}
	copied := append([]string(nil), (*in)...)
	return &copied
}
