package bridge

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/alibaba/cc-stand/a2a"
	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

type Server struct {
	historyPages       historyPageCache
	engine             *Engine
	plugins            *PluginManager
	triggers           atomic.Pointer[triggerScheduler]    // 只在 daemon 运行期间有
	docTriggers        atomic.Pointer[docTriggerScheduler] // 只在 daemon 运行期间有
	config             *dingconfig.Config
	configPath         string
	configSaver        func(*dingconfig.Config) error
	saveConfig         func(string, *dingconfig.Config) error
	listenAddr         string
	buildInfo          BuildInfo
	clientsMu          sync.Mutex
	clients            map[chan sseMessage]bool
	recoverOnce        sync.Once
	closeOnce          sync.Once
	ownerControlToken  string
	updateTokenKey     []byte
	versionUpdateMu    sync.Mutex
	versionUpdating    bool
	cleanupMu          sync.Mutex
	cleanupRestart     func(bool)
	cleanupCloseFailed atomic.Bool

	usageMaintenanceCancel context.CancelFunc
	usageMaintenanceDone   chan struct{}

	daemonMu          sync.Mutex
	daemonHealth      atomic.Bool
	daemonCancel      context.CancelFunc
	daemonDone        chan struct{}
	daemonRunning     bool
	daemonGen         uint64
	schedules         *ScheduleScheduler
	waitDaemonRestart func()

	a2aExec   *agentExecutor
	webFS     fs.FS
	workspace tree.Workspace
	versions  *tree.Versions // 知识文档的版本；为 nil 时改动照常，只是不记版本

	deviceMu    sync.Mutex
	deviceLogin *deviceLoginState

	openCodexProject    func(context.Context, string) error
	openSessionTerminal func(context.Context, string) error

	// updateMu serializes reads/writes of the pending-update marker file.
	updateMu sync.Mutex

	// overrideMu 保护 overrideUsed:每 daemon session 只允许一次 self override
	// (持久化后再调应拒绝,需重启 daemon 重置)。防止同机进程反复伪造身份。
	overrideMu       sync.Mutex
	overrideUsed     bool
	overrideProfiles map[string]bool

	// blankProfileIssues 记录启动期空 profile 单聊订阅解析未决的提示；
	// 只在 newServer 构造期写入，resolvedDWSStatus 只读。
	blankProfileIssues []DWSAvailabilityIssue

	// repairMu 保护手动 profile 修复（/api/dws/fix 尾部步骤）的运行态与
	// 未决 issue：HTTP handler、后台续跑 goroutine 与状态查询并发访问。
	repairMu          sync.Mutex
	repairRunning     bool
	repairIssues      []DWSAvailabilityIssue
	repairIssuesValid bool

	// stockMigration 暂存统一修复产出的存量固化预览；未确认不落盘，
	// 确认端点消费后清空（见 docs/stock-blank-subscription-migration-design.md）。
	stockMigration stockMigrationState

	// installMu 保护 Windows 受控安装的单飞状态；installOS 允许测试显式
	// 指定平台，runWindowsInstall 允许测试注入安装器（避免真实执行）。
	installMu         sync.Mutex
	installOS         string
	installState      DWSInstallState
	runWindowsInstall func(context.Context, string) (*dingtalkdws.WindowsInstallResult, error)
}

// deviceLoginState 跟踪一次 DWS 设备码扫码登录的进度，供 Web 控制台展示二维码与状态。
type deviceLoginState struct {
	UserCode  string
	VerifyURL string
	Status    string // starting | pending | success | error
	Message   string
	cancel    context.CancelFunc
}

// snapshot 返回可安全 JSON 序列化的状态快照（调用方需持有 deviceMu）。
func (st *deviceLoginState) snapshot() map[string]any {
	m := map[string]any{
		"status":                    st.Status,
		"user_code":                 st.UserCode,
		"verification_uri_complete": st.VerifyURL,
	}
	if st.Message != "" {
		m["message"] = st.Message
	}
	return m
}

type sseMessage struct {
	Event string
	Data  any
}

func newServer(configPath string, cfg *dingconfig.Config, engine *Engine, saveConfig func(string, *dingconfig.Config) error) (*Server, error) {
	if saveConfig == nil {
		saveConfig = dingconfig.Save
	}
	ownerControlToken, err := ownerControlTokenFromEnv()
	if err != nil {
		return nil, fmt.Errorf("initialize owner control authority: %w", err)
	}
	updateTokenKey := make([]byte, 32)
	if _, err := rand.Read(updateTokenKey); err != nil {
		return nil, fmt.Errorf("initialize update plan authority: %w", err)
	}
	s := &Server{
		engine:              engine,
		config:              cfg,
		configPath:          configPath,
		saveConfig:          saveConfig,
		clients:             map[chan sseMessage]bool{},
		openCodexProject:    launchCodexProject,
		openSessionTerminal: launchSessionTerminal,
		waitDaemonRestart:   func() { time.Sleep(200 * time.Millisecond) },
		ownerControlToken:   ownerControlToken,
		updateTokenKey:      updateTokenKey,
		installOS:           runtime.GOOS,
		runWindowsInstall: func(ctx context.Context, target string) (*dingtalkdws.WindowsInstallResult, error) {
			return EnsureBundledWindowsDWS(ctx, target)
		},
	}
	s.configSaver = func(cfg *dingconfig.Config) error {
		if s.configPath == "" {
			return nil
		}
		return s.saveConfig(s.configPath, cfg)
	}
	engine.talkDaemonReady = s.daemonHealth.Load
	engine.SetBroadcast(s.Broadcast)
	engine.SetConfigSaver(func(cfg *dingconfig.Config) error {
		if s.configPath == "" {
			return nil
		}
		return dingconfig.Save(s.configPath, cfg)
	})
	if hasNamedSubscriptionProfile(cfg.Subscriptions) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		canonical := cfg.Clone()
		err := canonicalizeSubscriptionProfiles(ctx, canonical, nil, false)
		cancel()
		if err != nil {
			slog.Warn("canonicalize loaded subscription profiles failed", "error", err)
		} else if !subscriptionProfilesEqual(cfg.Subscriptions, canonical.Subscriptions) {
			if err := engine.store.persistLearnedSources(cfg, canonical, true, s.configSaver); err != nil {
				return nil, fmt.Errorf("save canonical subscription profiles: %w", err)
			}
			*cfg = *canonical
			engine.store.publishArchiveSources(cfg)
		}
	}
	// 空 profile 订阅启动期一次性解析（#692955，D1 修复引擎启动触发模式）。
	// 必须在 subscription ID 迁移之前运行：绑定 profile 后保留 legacy 空 profile
	// 时代的确定性 ID，迁移逻辑据此跳过或只迁移 ID，不产生重复订阅。解析写入
	// 的 profile 同时是路由身份（查重依据），因此先于
	// disableDuplicateRoutingSubscriptions（#692954）。落盘由引擎的
	// commitConfigIncrement 窄增量完成。
	{
		resolveCtx, cancelResolve := context.WithTimeout(context.Background(), blankProfileResolutionBudget)
		report := resolveBlankProfileSubscriptions(resolveCtx, engine)
		cancelResolve()
		s.blankProfileIssues = report.Issues
	}
	// 存量重复订阅合并（SVIP-5）：同会话的空 profile + 显式 profile 双订阅
	// 会被同一请求各答一遍；deriveSubscriptionID 含 profile，#692954 的同 ID
	// 去重看不见这对重复。先合并再做路由查重，重复对被收敛成一个订阅，
	// 而不是把后者简单禁用。必须在 disableDuplicateRoutingSubscriptions
	//（#692954）之前、subscription ID 迁移之前运行。
	{
		mergeCtx, cancelMerge := context.WithTimeout(context.Background(), blankProfileResolutionBudget)
		merged, mergeErr := engine.MergeDuplicateConversationSubscriptions(mergeCtx, "startup")
		cancelMerge()
		if mergeErr != nil {
			slog.Warn("merge duplicate conversation subscriptions failed", "trigger", "startup", "error", mergeErr)
		} else if merged > 0 {
			slog.Info("merged duplicate conversation subscriptions", "trigger", "startup", "merged", merged)
		}
	}
	s.disableDuplicateRoutingSubscriptions()
	// Stand 和资料的树（<data_dir>/workspace/）；打不开时相关接口返回 503，其余照常。
	// 先只交给 server：订阅 ID 迁移要用它把 Stand 上记的对话 id 一起改掉；迁移完再接到引擎上。
	ws, wsErr := tree.New(cfg.Runtime.DataDir)
	if wsErr != nil {
		slog.Warn("workspace tree unavailable", "error", wsErr)
	} else {
		s.workspace = ws
		if s.versions, err = tree.NewVersions(cfg.Runtime.DataDir); err != nil {
			slog.Warn("knowledge versions unavailable", "error", err)
		} else {
			engine.SetVersions(s.versions)
		}
	}
	if err := s.migrateSubscriptionIDs(); err != nil {
		slog.Error("subscription ID migration failed closed", "error", err)
		return nil, fmt.Errorf("migrate subscription IDs: %w", err)
	}
	if err := s.migrateExecutionSessionKeys(); err != nil {
		slog.Error("execution migration failed", "error", err)
		return nil, fmt.Errorf("migrate execution session keys: %w", err)
	}
	subs := s.configSnapshot().Subscriptions
	if wsErr == nil {
		s.SetWorkspace(ws)
		// 每个对话都要有自己的 Stand 和一条接管 CC；这次改动之前就有的对话在这里接手，
		// 照它原来的触发条件和发送策略建，行为不变。
		engine.ensureConversationCCs(subs, ccSeedSubscription, true)
	}
	if err := engine.migrateSubscriptionMemory(subs); err != nil {
		return nil, fmt.Errorf("迁移 3.x 订阅记忆失败，请保留数据目录，修复后重启：%w", err)
	}
	s.plugins = NewPluginManager(cfg.Runtime.DataDir, engine.Store())
	engine.SetPluginManager(s.plugins)
	if err := s.plugins.EnsurePluginsGuide(); err != nil {
		slog.Warn("ensure plugins AGENTS.md guide failed", "error", err)
	}
	if scheduleStore, err := NewScheduleStore(cfg.Runtime.DataDir); err != nil {
		slog.Warn("schedule store unavailable", "error", err)
	} else {
		s.schedules = NewScheduleScheduler(scheduleStore, engine, cfg)
	}
	if leaks := LoadLeakedProcesses(cfg.Runtime.DataDir); len(leaks) > 0 {
		agentruntime.DefaultLeakRegistry().Load(leaks)
		slog.Info("restored leaked process records", "count", len(leaks))
	}
	recoveryCtx, cancelRecovery := context.WithTimeout(context.Background(), triggerReactionCleanupTimeout)
	defer cancelRecovery()
	if n := engine.RecoverStaleRounds(recoveryCtx); n > 0 {
		slog.Info("recovered stale in-flight rounds from previous process", "count", n)
	}
	// Startup eviction (issue #688576): drop terminal rounds older than the
	// retention window so a restart does not re-accumulate them in memory.
	// Runs after RecoverStaleRounds so recovery still sees recent rounds.
	engine.EvictArchivedInbox(time.Now())
	usageCtx, usageCancel := context.WithCancel(context.Background())
	s.usageMaintenanceCancel = usageCancel
	s.usageMaintenanceDone = make(chan struct{})
	go s.runUsageMaintenance(usageCtx)
	return s, nil
}

func NewServer(configPath string, cfg *dingconfig.Config, engine *Engine) (*Server, error) {
	return newServer(configPath, cfg, engine, dingconfig.Save)
}

func hasNamedSubscriptionProfile(subscriptions []dingconfig.SubscriptionConfig) bool {
	for _, sub := range subscriptions {
		if strings.TrimSpace(sub.Source.Profile) != "" {
			return true
		}
	}
	return false
}

func subscriptionProfilesEqual(left, right []dingconfig.SubscriptionConfig) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if strings.TrimSpace(left[i].Source.Profile) != strings.TrimSpace(right[i].Source.Profile) {
			return false
		}
	}
	return true
}

// canonicalizeSubscriptionProfiles 把订阅里的 DWS profile selector 规范化为
// 稳定 source tag。
//
// baseline 为当前已提交配置快照时，selector 相对 baseline 未变化的订阅直接
// 跳过（它们在入库时已规范化）——无关字段保存因此零 DWS 调用。只有新增或
// selector 变化的订阅才访问 DWS。
//
// strict=true（保存路径）：变化的 selector 必须通过 VerifyProfileSelector
// 校验目标组织当前真实可用；组织不存在、DWS 不可用或名称歧义直接报错，调用方
// 保持旧磁盘、内存和 adapter 不变。strict=false（启动加载、fork 目标构造）：
// 沿用 CanonicalProfileSelector 的 fail-soft 语义，DWS 暂时不可用不阻塞启动。
// 两条路径都持久化显式 selector：主组织不再折叠回空 tag。
//
// 本函数只做外部校验，必须在配置 authority 锁之外调用。
func canonicalizeSubscriptionProfiles(ctx context.Context, cfg *dingconfig.Config, baseline *dingconfig.Config, strict bool) error {
	baselineProfiles := map[string]string{}
	if baseline != nil {
		for _, sub := range baseline.Subscriptions {
			baselineProfiles[sub.ID] = strings.TrimSpace(sub.Source.Profile)
		}
	}
	adapters := make(map[string]*dingtalkdws.Adapter)
	for i := range cfg.Subscriptions {
		sub := &cfg.Subscriptions[i]
		profile := strings.TrimSpace(sub.Source.Profile)
		if profile == "" {
			continue
		}
		if baseline != nil && baselineProfiles[sub.ID] == profile {
			continue
		}
		platform := strings.TrimSpace(sub.Platform)
		if platform == "" {
			platform = "dingtalkdws"
		}
		pcfg, ok := cfg.Platforms[platform]
		if !ok || (pcfg.Type != "" && pcfg.Type != "dingtalkdws") {
			continue
		}
		adapter := adapters[platform]
		if adapter == nil {
			adapter = dingtalkdws.New(pcfg.Options)
			adapters[platform] = adapter
		}
		var canonical string
		var err error
		if strict {
			canonical, err = adapter.VerifyProfileSelector(ctx, profile)
		} else {
			canonical, err = adapter.CanonicalProfileSelector(ctx, profile)
		}
		if err != nil {
			return fmt.Errorf("subscription %q profile %q: %w", sub.ID, profile, err)
		}
		// selector 形态保证非空输入得到非空显式组织：主组织不再折叠回空
		// tag（见 docs/require-org-on-subscribe-design.md）。
		sub.Source.Profile = canonical
	}
	return nil
}

func (s *Server) configSnapshot() *dingconfig.Config {
	if s.engine == nil {
		return s.config.Clone()
	}
	return s.engine.Config()
}

// configExternalValidationTimeout 约束保存路径上的外部探测（platform
// options 变化时的 DWS 自检），避免 DWS 卡住时保存无上限挂起。
const configExternalValidationTimeout = 10 * time.Second

// validatePlatformOptionChanges 只在 dingtalkdws platform options 相对
// baseline 真发生变化时，用候选 options 构建一次性 adapter 做一次有界
// 自检（get-self）。dws_bin 不存在/不可执行会在这里失败关闭，请求返回
// 4xx，磁盘、内存配置和当前 adapter 全保持旧值；不等到运行时才暴露。
// 无关保存零外部探测。本函数只做外部校验，必须在配置 authority 锁之外调用。
func validatePlatformOptionChanges(ctx context.Context, baseline, next *dingconfig.Config) error {
	if baseline == nil || next == nil {
		return nil
	}
	for name, pcfg := range next.Platforms {
		if pcfg.Type != "" && pcfg.Type != "dingtalkdws" {
			continue
		}
		oldPCfg, existed := baseline.Platforms[name]
		if existed && platformOptionsEqual(oldPCfg.Options, pcfg.Options) {
			continue
		}
		adapter := dingtalkdws.New(pcfg.Options)
		probeCtx, cancel := context.WithTimeout(ctx, configExternalValidationTimeout)
		_, err := adapter.GetSelf(probeCtx)
		cancel()
		if err != nil {
			return fmt.Errorf("platform %q options 校验失败：%w", name, err)
		}
	}
	return nil
}

func (s *Server) SetBuildInfo(info BuildInfo) {
	s.buildInfo = info
}

func (s *Server) SetListenAddr(addr string) {
	s.listenAddr = addr
	s.engine.controlAddr.Store(addr)
}

func (s *Server) SetWebFS(webFS fs.FS) {
	s.webFS = webFS
}

func (s *Server) runtimeDistribution() RuntimeDistribution {
	webDist := strings.TrimSpace(os.Getenv("CC_STAND_WEB_DIST"))
	if webDist == "" && s.webFS == nil {
		developmentWebDist := filepath.Join("web", "dist")
		if _, err := os.Stat(filepath.Join(developmentWebDist, "index.html")); err == nil {
			webDist = developmentWebDist
		}
	}
	executablePath, _ := resolveCurrentExecutablePath()
	return ResolveRuntimeDistribution(RuntimeDistributionConfig{
		Build:          s.buildInfo,
		EmbeddedWebFS:  s.webFS,
		DataDir:        s.configSnapshot().Runtime.DataDir,
		ExecutablePath: executablePath,
		RuntimeOwner:   os.Getenv(RuntimeOwnerEnv),
		WebDistPath:    webDist,
		Platform:       runtime.GOOS,
	})
}

// Close stops daemon-owned work and releases live Agent transports. Persisted
// provider session IDs remain available for normal resume on the next start.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		if s.usageMaintenanceCancel != nil {
			s.usageMaintenanceCancel()
			<-s.usageMaintenanceDone
		}
		s.stopDaemon()
		if s.engine != nil {
			if err := s.engine.resetRuntimes(); err != nil {
				s.cleanupCloseFailed.Store(true)
			}
		}
		if s.a2aExec != nil {
			if err := s.a2aExec.Close(); err != nil {
				s.cleanupCloseFailed.Store(true)
			}
		}
		if s.engine != nil && s.engine.store.usageWriter != nil {
			s.engine.store.usageWriter.close()
		}
	})
}

// migrateSubscriptionIDs 将旧的随机 subscription ID 迁移为基于钉钉 source 的确定性 ID。
// 两步：1) 配置里的旧 ID → 确定性 ID；2) store 里的孤儿 items 按 source 认领。
func (s *Server) migrateSubscriptionIDs() error {
	if s.configPath == "" {
		return nil
	}
	original := s.config.Clone()
	next := s.config.Clone()
	configBytes, configReadErr := os.ReadFile(s.configPath)
	var configMode os.FileMode = 0o644
	if configReadErr == nil {
		if info, err := os.Stat(s.configPath); err == nil {
			configMode = info.Mode().Perm()
		}
	} else if !errors.Is(configReadErr, os.ErrNotExist) {
		return fmt.Errorf("snapshot config before subscription migration: %w", configReadErr)
	}
	storeSnapshot := s.engine.Store().subscriptionMigrationSnapshot()
	if storeSnapshot.err != nil {
		return fmt.Errorf("snapshot store before subscription migration: %w", storeSnapshot.err)
	}
	configChanged := false
	type migrationPair struct {
		oldID, newID string
		workdirMoved bool
	}
	committed := make([]migrationPair, 0)
	rollback := func(cause error) error {
		var rollbackErr error
		for index := len(committed) - 1; index >= 0; index-- {
			pair := committed[index]
			if err := s.engine.Store().rollbackSubscriptionWorkdir(pair.oldID, pair.newID, pair.workdirMoved); err != nil {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("rollback subscription %s: %w", pair.oldID, err))
			}
		}
		if err := s.engine.Store().restoreSubscriptionMigrationSnapshot(storeSnapshot); err != nil {
			rollbackErr = errors.Join(rollbackErr, err)
		}
		if configReadErr == nil {
			if err := dingconfig.WriteFileAtomic(s.configPath, configBytes, configMode); err != nil {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("restore config snapshot: %w", err))
			}
		} else if err := os.Remove(s.configPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("remove newly created config after rollback: %w", err))
		}
		*s.config = *original
		return errors.Join(cause, rollbackErr)
	}
	for i := range next.Subscriptions {
		sub := &next.Subscriptions[i]
		if !sub.IsEnabled() {
			// 禁用的订阅不参与迁移：被查重禁用的重复项不能获得与保留订阅
			// 相同的确定性 ID；重新启用后下次启动再迁移。
			continue
		}
		if sub.Platform != "" && sub.Platform != "dingtalkdws" {
			continue
		}
		newID := deriveSubscriptionID(sub.Source)
		if sub.ID == newID || preservesPreProfileSubscriptionID(*sub) {
			continue
		}
		oldID := sub.ID
		stats, err := s.engine.Store().MigrateSubscriptionID(oldID, newID, deriveSubscriptionID)
		if err != nil {
			if errors.Is(err, errSubscriptionMigrationIdentityBound) {
				slog.Warn("订阅 ID 迁移已跳过：清理保留的通知/待办去重证据绑定原 ID，保留旧 ID 防止重复投递",
					"subscription", sub.Name, "subscription_id", oldID, "derived_id", newID, "error", err)
				continue
			}
			if errors.Is(err, errSubscriptionMigrationTargetConflict) {
				holderName, holderID := subscriptionIDHolder(next.Subscriptions, i, newID)
				slog.Warn("subscription ID migration skipped: deterministic ID collides with another subscription's data; keeping the old ID for this subscription only. Remove or disable one of the two duplicate subscriptions in config",
					"subscription", sub.Name, "subscription_id", oldID, "derived_id", newID,
					"conflicting_subscription", holderName, "conflicting_subscription_id", holderID,
					"error", err)
				continue
			}
			return rollback(fmt.Errorf("migrate subscription %s: %w", oldID, err))
		}
		if stats.Skipped > 0 {
			slog.Error("subscription ID migration blocked by quarantined dependency", "old", oldID, "new", newID, "name", sub.Name,
				"skipped_quarantined", stats.Skipped)
			continue
		}
		sub.ID = newID
		committed = append(committed, migrationPair{oldID: oldID, newID: newID, workdirMoved: stats.WorkdirMoved})
		configChanged = true
		slog.Info("migrated subscription ID", "old", oldID, "new", newID, "name", sub.Name,
			"items", stats.Migrated, "skipped_quarantined", stats.Skipped, "errors", stats.Errors)
	}

	// 认领 store 中 subscription_id 不匹配任何当前订阅的孤儿 items。
	// 按 item.Source 派生确定性 ID，如果匹配到当前某个订阅则更新。
	activeIDs := map[string]bool{}
	for _, sub := range next.Subscriptions {
		activeIDs[sub.ID] = true
	}
	stats, err := s.engine.Store().AdoptOrphanItems(activeIDs, deriveSubscriptionID)
	if err != nil {
		return rollback(fmt.Errorf("adopt orphan subscriptions: %w", err))
	}
	if stats.Migrated > 0 || stats.Skipped > 0 || stats.Errors > 0 {
		slog.Info("adopted orphan inbox items", "count", stats.Migrated,
			"skipped_quarantined", stats.Skipped, "errors", stats.Errors)
	}

	if configChanged {
		if s.configSaver == nil {
			s.configSaver = func(cfg *dingconfig.Config) error {
				if s.saveConfig != nil {
					return s.saveConfig(s.configPath, cfg)
				}
				return dingconfig.Save(s.configPath, cfg)
			}
		}
		if err := s.configSaver(next); err != nil {
			return rollback(fmt.Errorf("save config after subscription ID migration: %w", err))
		}
		*s.config = *next
		// 订阅 ID 已经落盘，CC 的来源引用和对话 Stand 上记的对话 id 跟着改；失败只记日志，不回滚已完成的迁移。
		for _, pair := range committed {
			for _, kind := range []string{CCSourceConversation, CCSourceTimer, CCSourceScript} {
				if n, err := s.engine.Store().RenameCCSource(kind, pair.oldID, pair.newID); err != nil {
					slog.Error("migrate cc source after subscription ID migration failed", "kind", kind, "old", pair.oldID, "new", pair.newID, "error", err)
				} else if n > 0 {
					slog.Info("migrated cc source", "kind", kind, "old", pair.oldID, "new", pair.newID, "cc", n)
				}
			}
			if s.workspace == nil {
				continue
			}
			if n, err := s.workspace.RenameConversation(pair.oldID, pair.newID); err != nil {
				slog.Error("migrate conversation stand after subscription ID migration failed", "old", pair.oldID, "new", pair.newID, "error", err)
			} else if n > 0 {
				slog.Info("migrated conversation stand", "old", pair.oldID, "new", pair.newID, "stands", n)
			}
		}
	}
	return nil
}

// preservesPreProfileSubscriptionID recognizes the deterministic ID a
// subscription had before source.profile existed. Runtime group profile repair
// and startup blank-profile resolution (issue #692955) deliberately keep this
// ID so a restart cannot migrate their inbox, timeline, memory or sessions.
func preservesPreProfileSubscriptionID(sub dingconfig.SubscriptionConfig) bool {
	if sub.Platform != "dingtalkdws" || strings.TrimSpace(sub.Source.Profile) == "" {
		return false
	}
	legacySource := sub.Source
	legacySource.Profile = ""
	return sub.ID == deriveSubscriptionID(legacySource)
}

// subscriptionIDHolder 在配置里查找已占据 id 的另一条订阅，用于迁移碰撞日志
// 指明冲突双方。找不到时（例如目标是历史孤儿数据）返回占位描述。
func subscriptionIDHolder(subscriptions []dingconfig.SubscriptionConfig, selfIndex int, id string) (string, string) {
	for j := range subscriptions {
		if j != selfIndex && subscriptions[j].ID == id {
			return subscriptions[j].Name, subscriptions[j].ID
		}
	}
	return "(历史孤儿数据，未匹配到现有订阅)", id
}

// disableDuplicateRoutingSubscriptions 在启动加载 config 后查重订阅路由身份
// （platform+profile+type+target+target_open_id+conversation_id）。完全重复的
// 订阅会轮询同一会话、派生出同一个确定性 ID，是启动迁移 target conflict 的
// 前置入口。这里保留第一条启用中的订阅，禁用其后的重复项，给出双方订阅名
// 级别的告警并尽力持久化；不阻塞启动。已禁用的订阅不参与查重，避免
// “首条被手动禁用、第二条启用中”的配置被整体停掉。
func (s *Server) disableDuplicateRoutingSubscriptions() {
	firstEnabledByID := map[string]int{}
	changed := false
	for i := range s.config.Subscriptions {
		sub := &s.config.Subscriptions[i]
		if !sub.IsEnabled() {
			continue
		}
		key := subscriptionRoutingIdentity(*sub)
		first, ok := firstEnabledByID[key]
		if !ok {
			firstEnabledByID[key] = i
			continue
		}
		keeper := s.config.Subscriptions[first]
		disabled := false
		sub.Enabled = &disabled
		changed = true
		slog.Warn("duplicate subscription routing identity detected; disabled the later duplicate and kept the earlier one. Remove it from config if it is no longer needed",
			"disabled_subscription", sub.Name, "disabled_subscription_id", sub.ID,
			"kept_subscription", keeper.Name, "kept_subscription_id", keeper.ID,
			"platform", strings.TrimSpace(sub.Platform),
			"profile", strings.TrimSpace(sub.Source.Profile),
			"source_type", strings.TrimSpace(sub.Source.Type),
			"target", strings.TrimSpace(sub.Source.Target),
			"target_open_id", strings.TrimSpace(sub.Source.TargetOpenID),
			"conversation_id", strings.TrimSpace(sub.Source.ConversationID))
	}
	if !changed {
		return
	}
	if s.configSaver == nil {
		return
	}
	if err := s.configSaver(s.config); err != nil {
		slog.Warn("persist config after disabling duplicate subscriptions failed", "error", err)
	}
}

// migrateExecutionSessionKeys 将旧 subscription:{id}:execution key 迁移为 execution:{workspace}。
// 同时从 inbox events 中恢复丢失的 execution session ID。
func (s *Server) migrateExecutionSessionKeys() error {
	subMap := map[string]dingconfig.SubscriptionConfig{}
	for _, sub := range s.config.Subscriptions {
		subMap[sub.ID] = sub
	}
	n, err := s.engine.Store().MigrateExecutionSessionKeys(func(subID string) string {
		sub, ok := subMap[subID]
		if !ok {
			return ""
		}
		return executionWorkspaceForSubscription(s.config.Runtime.DataDir, sub)
	})
	if err != nil {
		return err
	}
	if n > 0 {
		slog.Info("migrated execution session keys to workdir-based format", "count", n)
	}

	// 从 inbox events 中恢复 execution session ID（补救旧数据丢失场景）。
	// 对每个订阅，找最新的 execution event 的 session_id 写入 store。
	recovered := 0
	for _, sub := range s.config.Subscriptions {
		key := s.engine.executionKeyForSubscription(sub)
		if s.engine.Store().Session(key) != "" {
			continue
		}
		var latestSID string
		var latestAt time.Time
		for _, item := range s.engine.Store().ListInboxFor(InboxReadPurposeRecovery) {
			if item.SubscriptionID != sub.ID {
				continue
			}
			for _, ev := range item.Events {
				if ev.Role != "execution" || ev.SessionID == "" {
					continue
				}
				if ev.At.After(latestAt) {
					latestAt = ev.At
					latestSID = ev.SessionID
				}
			}
		}
		if latestSID != "" {
			if err := s.engine.Store().SetSession(key, latestSID); err != nil {
				slog.Warn("failed to persist recovered execution session ID", "key", key, "error", err)
			} else {
				recovered++
			}
		}
	}
	if recovered > 0 {
		slog.Info("recovered execution session IDs from inbox events", "count", recovered)
	}
	return nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/usage", s.json(s.handleUsage))
	mux.HandleFunc("/api/status", s.json(s.handleStatus))
	mux.HandleFunc("/api/data-dir/open", s.json(s.handleDataDirOpen))
	mux.HandleFunc("/api/version/check", s.json(s.handleVersionCheck))
	mux.HandleFunc("/api/version/update", s.json(s.handleVersionUpdate))
	mux.HandleFunc("/api/events", s.handleEvents)
	mux.HandleFunc("/api/config", s.json(s.handleConfig))
	mux.HandleFunc("/api/reaction-emojis", s.json(s.handleReactionEmojis))
	mux.HandleFunc("/api/prompt-profiles", s.json(s.handlePromptProfiles))
	mux.HandleFunc("/api/prompt-preview", s.json(s.handlePromptPreview))
	mux.HandleFunc("/api/v1/settings", s.json(s.handleGlobalSettings))
	mux.HandleFunc("/api/self", s.json(s.handleSelf))
	mux.HandleFunc("/api/self/override", s.json(s.handleSelfOverride))
	mux.HandleFunc("/api/dws/status", s.json(s.handleDWSStatus))
	mux.HandleFunc("/api/dws/authorization", s.json(s.handleDWSAuthorization))
	mux.HandleFunc("/api/dws/active-profiles", s.json(s.handleDWSActiveProfiles))
	mux.HandleFunc("/api/dws/profiles/delete", s.json(s.handleDWSProfileDelete))
	mux.HandleFunc("/api/dws/cross-org-authorization", s.json(s.handleDWSCrossOrgAuthorization))
	mux.HandleFunc("/api/dws/install", s.json(s.handleDWSInstall))
	mux.HandleFunc("/api/dws/login", s.json(s.handleDWSLogin))
	mux.HandleFunc("/api/dws/fix", s.json(s.handleDWSFix))
	mux.HandleFunc("/api/dws/repair-preview", s.json(s.handleRepairPreview))
	mux.HandleFunc("/api/dws/stock-migration/confirm", s.json(s.handleStockMigrationConfirm))
	mux.HandleFunc("/api/codex/projects/open", s.json(s.handleCodexProjectOpen))
	mux.HandleFunc("/api/search/person", s.json(s.handleSearchPerson))
	mux.HandleFunc("/api/search/group", s.json(s.handleSearchGroup))
	mux.HandleFunc("/api/conversations/top", s.json(s.handleTopConversations))
	mux.HandleFunc("/api/subscriptions", s.json(s.handleSubscriptions))
	mux.HandleFunc("/api/subscriptions/", s.json(s.handleSubscriptionByID))
	mux.HandleFunc("/api/tree", s.json(s.handleTree))
	mux.HandleFunc("/api/tree/", s.json(s.handleTree))
	mux.HandleFunc("/api/knowledge/", s.json(s.handleKnowledge))
	mux.HandleFunc("/api/stands", s.json(s.handleStands))
	mux.HandleFunc("/api/stands/", s.json(s.handleStandByID))
	mux.HandleFunc("/api/plugins", s.json(s.handlePlugins))
	mux.HandleFunc("/api/plugins/", s.json(s.handlePluginRoute))
	mux.HandleFunc("/api/cc", s.json(s.handleCC))
	mux.HandleFunc("/api/cc/", s.json(s.handleCCByID))
	mux.HandleFunc("/api/cc-defaults", s.json(s.handleCCDefaults))
	mux.HandleFunc("/api/cc-defaults/", s.json(s.handleCCDefaultByKind))
	mux.HandleFunc("/api/activity", s.json(s.handleActivity))
	mux.HandleFunc("/api/schedules", s.json(s.handleSchedules))
	mux.HandleFunc("/api/schedules/", s.json(s.handleScheduleByID))
	mux.HandleFunc("/api/missions", s.json(s.handleMissionRecords))
	mux.HandleFunc("/api/missions/", s.json(s.handleMissionRecords))
	mux.HandleFunc("/api/internal/mission/", s.json(s.handleMissionRecords))
	mux.HandleFunc("/api/internal/subscription-message", s.json(s.handleSubscriptionMessage))
	mux.HandleFunc("/api/internal/knowledge/", s.json(s.handleKnowledgeTurn))
	mux.HandleFunc("/api/internal/continuation/", s.json(s.handleContinuationCommand))
	mux.HandleFunc("/api/internal/timer/", s.json(s.handleTimerCommand))
	mux.HandleFunc("/api/continuations", s.json(s.handleContinuationActivity))
	mux.HandleFunc("/api/continuations/", s.json(s.handleContinuationActivity))
	mux.HandleFunc("/api/internal/program-notify", s.json(s.handleProgramNotify))
	mux.HandleFunc("/api/talk", s.json(s.handleTalk))
	mux.HandleFunc("/api/talk/start", s.json(s.handleTalk))
	mux.HandleFunc("/api/talk/", s.json(s.handleTalk))
	mux.HandleFunc("/api/inbox", s.json(s.handleInbox))
	mux.HandleFunc("/api/inbox/", s.handleInboxRoute)
	mux.HandleFunc("/api/attachments", s.handleAttachment)
	mux.HandleFunc("/api/session-shortcuts", s.json(s.handleSessionShortcuts))
	mux.HandleFunc("/api/session-shortcuts/open", s.json(s.handleSessionTerminalOpen))
	mux.HandleFunc("/api/sessions", s.json(s.handleSessions))
	mux.HandleFunc("/api/execution-sessions", s.json(s.handleExecutionSessions))
	mux.HandleFunc("/api/execution-sessions/", s.json(s.handleExecutionSessionByKey))
	mux.HandleFunc("/api/daemon/status", s.json(s.handleDaemonStatus))
	mux.HandleFunc("/api/daemon/start", s.json(s.handleDaemonStart))
	mux.HandleFunc("/api/daemon/stop", s.json(s.handleDaemonStop))
	mux.HandleFunc("/api/poll-once", s.json(s.handlePollOnce))
	mux.HandleFunc("/api/notify", s.json(s.handleNotify))
	mux.HandleFunc("/api/dws/device-login/start", s.json(s.handleDeviceLoginStart))
	mux.HandleFunc("/api/dws/device-login/cancel", s.json(s.handleDeviceLoginCancel))
	mux.HandleFunc("/api/dws/device-login", s.json(s.handleDeviceLoginStatus))
	// 健康旁路：只读原子值，不经过 Store/engine 互斥锁——
	// agent turn 卡死或 Store 慢 I/O 时仍可响应（半死检测用）。
	mux.HandleFunc("/api/diagnostics/profile", s.handleDiagnosticProfile)
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/api/health", s.handleHealth)

	mux.HandleFunc("/api/internal/reply", s.json(s.handleInternalReply))
	mux.HandleFunc("/api/internal/act", s.json(s.handleInternalAct))
	mux.HandleFunc("/api/internal/recall/list", s.json(s.handleInternalRecallList))
	mux.HandleFunc("/api/internal/todo/list", s.json(s.handleInternalTodoList))
	mux.HandleFunc("/api/internal/todo/get", s.json(s.handleInternalTodoGet))
	mux.HandleFunc("/api/internal/react", s.json(s.handleInternalReact))
	mux.HandleFunc("/api/internal/unreact", s.json(s.handleInternalUnreact))
	mux.HandleFunc("/api/internal/react-text", s.json(s.handleInternalReactText))
	mux.HandleFunc("/api/internal/rich/list", s.json(s.handleInternalRichList))
	mux.HandleFunc("/api/internal/rich/read", s.json(s.handleInternalRichRead))
	mux.HandleFunc("/api/internal/rich/search", s.json(s.handleInternalRichSearch))
	mux.HandleFunc("/api/internal/execute", s.json(s.handleInternalExecute))
	mux.HandleFunc("/api/internal/execute/resolve", s.json(s.handleInternalExecuteResolve))
	mux.HandleFunc("/api/internal/proxy/context", s.json(s.handleInternalProxyContext))
	mux.HandleFunc("/api/internal/proxy/handoff-id", s.json(s.handleInternalHandoffIdentity))
	mux.HandleFunc("/api/internal/execute/start", s.json(s.handleInternalExecuteStart))
	mux.HandleFunc("/api/internal/execute/process", s.json(s.handleInternalExecuteProcess))
	mux.HandleFunc("/api/internal/execute/event", s.json(s.handleInternalExecuteEvent))
	mux.HandleFunc("/api/internal/execute/progress", s.json(s.handleInternalExecuteProgress))
	mux.HandleFunc("/api/internal/execute/result", s.json(s.handleInternalExecuteResult))
	mux.HandleFunc("/api/internal/execution/list", s.json(s.handleInternalExecutionList))
	mux.HandleFunc("/api/internal/execution/status", s.json(s.handleInternalExecutionStatus))
	mux.HandleFunc("/api/internal/execution/history", s.json(s.handleInternalExecutionHistory))
	mux.HandleFunc("/api/internal/execution/interrupt", s.json(s.handleInternalExecutionInterrupt))
	mux.HandleFunc("/api/internal/ignore", s.json(s.handleInternalIgnore))
	mux.HandleFunc("/api/internal/history", s.json(s.handleInternalHistory))
	mux.HandleFunc("/api/internal/history/query", s.json(s.handleInternalHistory))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
	})

	// A2A 端点：把显式配置的后端 agent 暴露成 A2A agent，agent（qoder/claude）
	// 可经 `cc-stand a2a` 客户端按需委托。受 config.a2a 控制；仅在能解析出后端时挂载。
	handlerConfig := s.configSnapshot()
	if ex := newA2AExecutor(handlerConfig, s.engine.agents()); ex != nil {
		ex.usageEngine = s.engine
		token := handlerConfig.A2A.AuthToken
		// The gate must judge the address this process actually listens on, not the
		// configured one. `cc-stand server --addr` overrides runtime.server_addr
		// before net.Listen, and SetListenAddr runs before Handler(), so serverAddr()
		// (listenAddr first, config as fallback — the same effective-address
		// authority /api/status and the update flow use) is already correct here.
		// Judging handlerConfig.Runtime.ServerAddr instead would let
		// `--addr 0.0.0.0:8420` mount a token-less JSON-RPC surface on every
		// interface while the config still claims loopback, and would publish an
		// agent-card endpoint the listener is not actually reachable at.
		listenAddr := s.serverAddr()
		mount, reason := a2aMountDecision(listenAddr, token)
		if !mount {
			// Refuse rather than expose an unauthenticated JSON-RPC surface that can
			// drive an agent turn (and, on an auto-send subscription, send real
			// messages). Closing the executor keeps the shutdown path honest: we
			// never publish a2aExec for endpoints that were not mounted.
			slog.Error("a2a endpoint not mounted",
				"reason", reason, "server_addr", listenAddr,
				"configured_server_addr", handlerConfig.Runtime.ServerAddr,
				"hint", "set a2a.auth_token, or bind the effective listen address (--addr / runtime.server_addr) to loopback")
			ex.Close()
		} else {
			s.a2aExec = ex
			endpoint := a2aEndpointURL(listenAddr)
			card := a2aAgentCard(endpoint, handlerConfig.A2A.CardName, handlerConfig.A2A.CardDescription)
			a2aSrv := a2a.NewServer(card, ex)
			mux.HandleFunc(a2a.AgentCardPath, a2aBearerGuard(token, a2aSrv.HandleAgentCard))
			mux.HandleFunc("/a2a/agent-card.json", a2aBearerGuard(token, a2aSrv.HandleAgentCard))
			mux.HandleFunc("/a2a", a2aBearerGuard(token, a2aSrv.HandleRPC))
			slog.Info("a2a endpoint mounted", "endpoint", endpoint, "backend", ex.agentType, "auth", token != "", "reason", reason)
			if token == "" {
				slog.Warn("a2a endpoint mounted without auth_token: any local process can drive an agent turn",
					"endpoint", endpoint, "backend", ex.agentType)
			}
		}
	}

	// Web resources and executable update authority are resolved together.
	// A managed external directory must match the running binary; stale legacy
	// make-start/Desktop resources fall back to the embedded UI.
	distribution := s.runtimeDistribution()
	if info := distribution.Info(); info.Reason != "" {
		slog.Warn("runtime distribution fallback", "owner", info.Owner, "web_source", info.WebSource, "reason", info.Reason)
	}
	if webFS := distribution.WebFS(); webFS != nil {
		mountWebUI(mux, webFS)
	}
	handler := cors(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.engine.cleanupPending.Load() && !cleanupRequestAllowedWhileRestarting(r) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "服务正在准备清理记录并重启，请稍后重试"})
			return
		}
		// The first accepted request proves the HTTP server is listening. Only
		// then may recovered result rounds launch Proxy tools that call back into
		// these internal endpoints.
		s.recoverOnce.Do(func() {
			go s.engine.activateRecoveredExecutionResultRounds()
			go s.engine.activateRecoveredExecutionProgressRounds()
			go s.engine.activateRecoveredSubscriptionMessages()
			// 上一个进程接收了、还没落到轮次上的事件，在这里重新交付：它们开出的轮次同样会回调本服务。
			go func() {
				if n := s.engine.RecoverEvents(context.Background()); n > 0 {
					slog.Info("redelivered unfinished events from previous process", "count", n)
				}
			}()
		})
		handler.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	lastPoll, activeTurns := s.engine.Health()
	daemonRunning := s.daemonHealth.Load()
	var lastPollStr string
	if !lastPoll.IsZero() {
		lastPollStr = lastPoll.Format(time.RFC3339)
	}
	w.Header().Set("Content-Type", "application/json")
	residency := s.engine.Store().ResidencyStatsSnapshot()
	_ = json.NewEncoder(w).Encode(map[string]any{
		"pid":            os.Getpid(),
		"daemon_running": daemonRunning,
		"last_poll_at":   lastPollStr,
		"active_turns":   activeTurns,
		"poll":           s.engine.PollProgress(),
		"goroutines":     runtime.NumGoroutine(),
		"inbox_residency": map[string]any{
			"resident_rounds":          residency.ResidentRounds,
			"archived_summaries":       residency.ArchivedSummaries,
			"estimated_resident_bytes": residency.EstimatedBytes,
			"startup_rows_loaded":      residency.StartupRowsLoaded,
			"archived_point_reads":     residency.ArchivedReads,
			"cold_rehydrations":        residency.Rehydrations,
			"terminal_evictions":       residency.Evictions,
			"rounds_read_terminal":     residency.RoundsReadTerminal,
			"rounds_read_non_terminal": residency.RoundsReadOpen,
			"reads_by_purpose":         residency.ReadsByPurpose,
		},
	})
}

func launchCodexProject(ctx context.Context, projectPath string) error {
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.CommandContext(ctx, "open", "-b", "com.openai.codex", codexProjectURL(projectPath))
	} else {
		cmd = exec.CommandContext(ctx, "codex", "app", projectPath)
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("open Codex project: %w", err)
	}
	return nil
}

func codexProjectURL(projectPath string) string {
	query := url.Values{}
	query.Set("path", projectPath)
	return "codex://threads/new?" + query.Encode()
}

func (s *Server) handleCodexProjectOpen(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	projectPath := filepath.Clean(dingconfig.ExpandPath(strings.TrimSpace(body.Path)))
	if body.Path == "" || !filepath.IsAbs(projectPath) {
		return nil, httpError{status: http.StatusBadRequest, msg: "absolute project path is required"}
	}
	info, err := os.Stat(projectPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, httpError{status: http.StatusBadRequest, msg: "project path does not exist"}
		}
		return nil, fmt.Errorf("stat Codex project path: %w", err)
	}
	if !info.IsDir() {
		return nil, httpError{status: http.StatusBadRequest, msg: "project path is not a directory"}
	}
	if !s.isKnownCodexProjectPath(projectPath) {
		return nil, httpError{status: http.StatusForbidden, msg: "project path is not associated with a Codex session"}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := s.openCodexProject(ctx, projectPath); err != nil {
		return nil, err
	}
	return map[string]string{"status": "opened", "path": projectPath}, nil
}

func (s *Server) isKnownCodexProjectPath(projectPath string) bool {
	want := filepath.Clean(projectPath)
	for _, sub := range s.configSnapshot().Subscriptions {
		key := sessionKey(sub.ID, "proxy")
		if s.engine.Store().SessionAgent(key) == "codex" && filepath.Clean(s.proxyRuntimeWorkDir(sub.ID)) == want {
			return true
		}
	}
	for _, session := range s.engine.ListExecutionSessions() {
		if session.AgentType == "codex" && filepath.Clean(session.AgentWorkDir) == want {
			return true
		}
	}
	return false
}

func mountWebUI(mux *http.ServeMux, webFS fs.FS) {
	fileServer := http.FileServer(http.FS(webFS))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name != "" {
			if info, err := fs.Stat(webFS, name); err == nil && !info.IsDir() {
				fileServer.ServeHTTP(w, r)
				return
			}
		}
		index, err := fs.ReadFile(webFS, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(index)
	})
}

func (s *Server) handleAttachment(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if rawPath == "" {
		http.Error(w, "path is required", http.StatusBadRequest)
		return
	}
	path, err := filepath.Abs(rawPath)
	if err != nil {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	root, err := filepath.Abs(filepath.Join(s.configSnapshot().Runtime.DataDir, "attachments"))
	if err != nil {
		http.Error(w, "invalid attachment root", http.StatusInternalServerError)
		return
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || rel == ".." || filepath.IsAbs(rel) {
		http.Error(w, "attachment path is outside data dir", http.StatusForbidden)
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if info.IsDir() {
		http.Error(w, "attachment path is a directory", http.StatusBadRequest)
		return
	}
	if mimeType := detectFileMime(path); strings.HasPrefix(mimeType, "image/") {
		w.Header().Set("Content-Type", mimeType)
	}
	http.ServeFile(w, r, path)
}

func (s *Server) Broadcast(event string, payload any) {
	switch typed := payload.(type) {
	case *dingconfig.Config:
		payload = typed.Clone()
	case []dingconfig.SubscriptionConfig:
		payload = (&dingconfig.Config{Subscriptions: typed}).Clone().Subscriptions
	case *InboxItem:
		payload = s.engine.markSelfInboxItem(typed)
	case []*InboxItem:
		safe := make([]*InboxItem, 0, len(typed))
		for _, item := range typed {
			safe = append(safe, s.engine.markSelfInboxItem(item))
		}
		payload = safe
	}
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	for ch := range s.clients {
		select {
		case ch <- sseMessage{Event: event, Data: payload}:
		default:
		}
	}
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// 反向代理（如云桌面流网关）默认缓冲响应，SSE 需要逐响应声明不缓冲。
	w.Header().Set("X-Accel-Buffering", "no")
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	ch := make(chan sseMessage, 64)
	s.clientsMu.Lock()
	s.clients[ch] = true
	s.clientsMu.Unlock()
	defer func() {
		s.clientsMu.Lock()
		delete(s.clients, ch)
		s.clientsMu.Unlock()
		close(ch)
	}()
	// 注册后立即发出响应头，客户端不必等到第一条事件或 20 秒心跳才确认连接建立。
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-ch:
			data, _ := json.Marshal(msg.Data)
			fmt.Fprintf(w, "event: %s\n", msg.Event)
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		case <-time.After(20 * time.Second):
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) (any, error) {
	switch r.Method {
	case http.MethodGet:
		snapshot, etag, err := s.engine.ConfigSnapshotAndETag()
		if err != nil {
			return nil, err
		}
		w.Header().Set("ETag", etag)
		return snapshot, nil
	case http.MethodPut:
		if err := s.checkManagement(r, checkpoint.OpConfigWrite); err != nil {
			return nil, err
		}
		expectETag, ok := parseIfMatch(r.Header.Get("If-Match"))
		if !ok {
			return nil, httpError{
				status: http.StatusPreconditionRequired,
				msg:    "整份配置更新必须携带 If-Match；先 GET /api/config 取得 ETag 后重试",
			}
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		// body 形状校验先于 decode：部分字段提交必须在任何默认值补齐、
		// 校验或落盘之前 fail closed（见 docs/config-save-design.md）。
		if err := requireFullConfigBody(body); err != nil {
			return nil, err
		}
		var next dingconfig.Config
		if err := json.Unmarshal(body, &next); err != nil {
			return nil, err
		}
		next.ApplyDefaults()
		baseline := s.configSnapshot()
		if err := s.prepareRouterProfiles(baseline, &next); err != nil {
			return nil, err
		}
		// 纯结构校验先行：已有订阅 ID 的路由身份（含 profile）不可变，
		// 确定性换绑直接 409，零 DWS 调用。
		if err := next.Validate(); err != nil {
			return nil, err
		}
		// 新对话默认规则里允许的动作只有 bridge 认得，和 /api/cc-defaults 用同一套校验。
		for _, rule := range []dingconfig.DefaultSubscriptionRule{next.Runtime.DefaultSubscriptions.Direct, next.Runtime.DefaultSubscriptions.GroupMentions} {
			if err := validateCCBoundary(rule.Boundary.AllowedActions, rule.Boundary.SendPolicy); err != nil {
				return nil, ccAPIError(err)
			}
		}
		if err := validateSubscriptionRoutingUpdates(baseline.Subscriptions, next.Subscriptions); err != nil {
			return nil, err
		}
		// 新建单聊必须显式组织（与订阅创建、fork 同一规则）：只约束 baseline
		// 里不存在的新增订阅；存量空 profile 订阅是 D1 存量治理范畴，不动。
		baselineIDs := make(map[string]struct{}, len(baseline.Subscriptions))
		for _, sub := range baseline.Subscriptions {
			baselineIDs[sub.ID] = struct{}{}
		}
		for i := range next.Subscriptions {
			sub := &next.Subscriptions[i]
			if _, existed := baselineIDs[sub.ID]; existed {
				continue
			}
			if err := s.requireOrgOnNewDirectSource(r.Context(), &sub.Source, sub.Platform); err != nil {
				return nil, err
			}
		}
		// 外部 DWS 校验在配置锁外完成：只有 profile selector 相对当前配置
		// 变化的订阅（新增订阅）才访问 DWS；无关保存零 DWS 调用。校验失败
		// 保持旧磁盘、内存和 adapter。
		if err := canonicalizeSubscriptionProfiles(r.Context(), &next, baseline, true); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: err.Error()}
		}
		if err := validatePlatformOptionChanges(r.Context(), baseline, &next); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: err.Error()}
		}
		if err := validateSubscriptionProxyWorkDirs(next.Subscriptions); err != nil {
			return nil, err
		}
		committed, etag, err := s.commitFullConfig(w, &next, expectETag)
		if err != nil {
			return nil, err
		}
		w.Header().Set("ETag", etag)
		s.Broadcast("config_changed", committed)
		s.Broadcast("subscriptions_changed", committed.Subscriptions)
		return committed, nil
	default:
		return nil, methodNotAllowed()
	}
}

// commitFullConfig 是整份配置 PUT 的统一提交入口：ETag CAS、原子落盘、
// 原子发布内存配置与受影响 adapter 都在 engine 配置 authority 锁的短临界区
// 内完成；成功后同步 server 侧配置指针、批处理窗和 proxy workdir fence。
func (s *Server) commitFullConfig(w http.ResponseWriter, next *dingconfig.Config, expectETag string) (*dingconfig.Config, string, error) {
	oldSubscriptions := s.configSnapshot().Subscriptions
	committed, etag, err := s.engine.CommitConfigCAS(next, expectETag, s.configSaver)
	if err != nil {
		if errors.Is(err, ErrConfigConflict) {
			// 响应头与 body 同时携带当前强 ETag：头部供客户端 ApiError
			// 直接刷新令牌，body 供展示与调试。
			w.Header().Set("ETag", etag)
			return nil, "", httpError{
				status: http.StatusConflict,
				msg:    "配置已被其他修改更新：请刷新后基于最新 ETag 重新保存",
				body: map[string]any{
					"error":  "config etag conflict",
					"etag":   etag,
					"config": committed,
				},
			}
		}
		return nil, "", err
	}
	// 不重绑 s.config：Engine 提交用内容换页写入共享配置对象，Server
	// 继续引用原对象即可始终读到同一份已提交配置。
	s.engine.SetBatchWindow(batchWindowForListenInterval(committed.Runtime.ListenInterval))
	if err := s.clearChangedProxyWorkDirSessions(oldSubscriptions, committed.Subscriptions); err != nil {
		slog.Warn("failed to fence changed proxy workdir sessions; prompt hash fence will prevent resume", "error", err)
	}
	return committed, etag, nil
}

// withNarrowConfigCommit 让 server 侧窄更新（订阅增删改、全局规则、
// schedule/dream 开关）与整份 PUT 走同一提交层：锁内 clone-mutate、
// 先原子落盘、再原子发布配置与 adapter，最后同步 server 配置指针。
func (s *Server) withNarrowConfigCommit(mutate func(cfg *dingconfig.Config) error) (*dingconfig.Config, error) {
	committed, _, err := s.engine.UpdateConfig(mutate, func(cfg *dingconfig.Config) error {
		if s.configPath == "" {
			return nil
		}
		return s.saveConfig(s.configPath, cfg)
	})
	if err != nil {
		return nil, err
	}
	return committed, nil
}

func (s *Server) handleReactionEmojis(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	return map[string]any{
		"random_value": dingconfig.ReactionEmojiRandom,
		"emojis":       s.engine.platformReactionEmojis(firstNonEmpty(r.URL.Query().Get("platform"), "dingtalkdws")),
	}, nil
}

type globalRulesSettings struct {
	GlobalExecutionRules string                         `json:"global_execution_rules"`
	GlobalReplyRules     string                         `json:"global_reply_rules"`
	PromptProfile        dingconfig.PromptProfileConfig `json:"prompt_profile"`
}

func (s *Server) globalRulesSettings() globalRulesSettings {
	cfg := s.configSnapshot()
	return globalRulesSettings{
		GlobalExecutionRules: cfg.GlobalExecutionRules,
		GlobalReplyRules:     cfg.GlobalReplyRules,
		PromptProfile:        cfg.PromptProfile,
	}
}

func (s *Server) handlePromptProfiles(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	return promptProfileCatalog(), nil
}

func (s *Server) handleGlobalSettings(w http.ResponseWriter, r *http.Request) (any, error) {
	switch r.Method {
	case http.MethodGet:
		return s.globalRulesSettings(), nil
	case http.MethodPatch:
		if err := s.checkManagement(r, checkpoint.OpGlobalSettingsWrite); err != nil {
			return nil, err
		}
		var updates struct {
			GlobalExecutionRules *string                         `json:"global_execution_rules"`
			GlobalReplyRules     *string                         `json:"global_reply_rules"`
			PromptProfile        *dingconfig.PromptProfileConfig `json:"prompt_profile"`
		}
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&updates); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid global settings: " + err.Error()}
		}
		var settings globalRulesSettings
		committed, err := s.withNarrowConfigCommit(func(cfg *dingconfig.Config) error {
			if updates.GlobalExecutionRules != nil {
				cfg.GlobalExecutionRules = *updates.GlobalExecutionRules
			}
			if updates.GlobalReplyRules != nil {
				cfg.GlobalReplyRules = *updates.GlobalReplyRules
			}
			if updates.PromptProfile != nil {
				cfg.PromptProfile = *updates.PromptProfile
				if cfg.PromptProfile.Role == "" {
					cfg.PromptProfile.Role = dingconfig.PromptRoleGeneral
				}
				if cfg.PromptProfile.Risk == "" {
					cfg.PromptProfile.Risk = dingconfig.PromptRiskBalanced
				}
			}
			settings = globalRulesSettings{
				GlobalExecutionRules: cfg.GlobalExecutionRules,
				GlobalReplyRules:     cfg.GlobalReplyRules,
				PromptProfile:        cfg.PromptProfile,
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		s.Broadcast("config_changed", committed)
		return settings, nil
	default:
		return nil, methodNotAllowed()
	}
}

func validateSubscriptionProxyWorkDirs(subs []dingconfig.SubscriptionConfig) error {
	for _, sub := range subs {
		workDir := strings.TrimSpace(sub.Proxy.WorkDir)
		if workDir == "" {
			continue
		}
		expanded := dingconfig.ExpandPath(workDir)
		info, err := os.Stat(expanded)
		if err != nil {
			if os.IsNotExist(err) {
				return httpError{status: http.StatusBadRequest, msg: fmt.Sprintf("subscription %q proxy.work_dir does not exist: %s", sub.ID, workDir)}
			}
			return httpError{status: http.StatusBadRequest, msg: fmt.Sprintf("subscription %q proxy.work_dir is invalid: %s", sub.ID, err)}
		}
		if !info.IsDir() {
			return httpError{status: http.StatusBadRequest, msg: fmt.Sprintf("subscription %q proxy.work_dir is not a directory: %s", sub.ID, workDir)}
		}
	}
	return nil
}

func (s *Server) clearChangedProxyWorkDirSessions(oldSubs, newSubs []dingconfig.SubscriptionConfig) error {
	oldByID := make(map[string]string, len(oldSubs))
	for _, sub := range oldSubs {
		oldByID[sub.ID] = normalizedProxyWorkDir(sub.Proxy.WorkDir)
	}
	var errs []error
	for _, sub := range newSubs {
		if oldByID[sub.ID] == normalizedProxyWorkDir(sub.Proxy.WorkDir) {
			continue
		}
		if err := s.engine.discardRuntimeSessionAtBoundary(sessionKey(sub.ID, "proxy")); err != nil {
			errs = append(errs, fmt.Errorf("subscription %q: %w", sub.ID, err))
		}
	}
	return errors.Join(errs...)
}

func normalizedProxyWorkDir(workDir string) string {
	workDir = strings.TrimSpace(workDir)
	if workDir == "" {
		return ""
	}
	return filepath.Clean(dingconfig.ExpandPath(workDir))
}

func (s *Server) handleSelf(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	if info := s.engine.SelfInfo(); info != nil {
		return info, nil
	}
	pcfg := s.configSnapshot().Platforms["dingtalkdws"]
	adapter := dingtalkdws.New(pcfg.Options)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	infos, err := adapter.GetSelfProfiles(ctx)
	if err != nil {
		info, fallbackErr := adapter.GetSelf(ctx)
		if fallbackErr != nil {
			return nil, err
		}
		if info == nil {
			return platformapi.SelfInfo{}, nil
		}
		// Without stable primary discovery this value is display-only.
		return info, nil
	}
	info := infos[""]
	// GetSelf fallback 返回 nil(认证 OK 但无身份):不写缓存,返回空对象让前端走 override
	if info == nil {
		return platformapi.SelfInfo{}, nil
	}
	s.engine.SetSelfInfo(info)
	return info, nil
}

// userIDPattern 限制 user_id 只能是 1-20 位字母/数字/连字符,兼容正式工号(纯数字)
// 和外包/实习工号(WB12345 / V-12345 等前缀)。argv 数组形式下无 shell 注入面,
// 白名单字符不含 shell 元字符,安全。
var userIDPattern = regexp.MustCompile(`^[A-Za-z0-9\-]{1,20}$`)

const maxSelfOverrideNameRunes = 80

// hostOf 提取 URL 或裸 host 字符串的 host[:port]，去掉 scheme、path、尾斜杠。
// 处理 "https://x.example.com/"、"https://x.example.com/cc-stand"、
// "x.example.com"、"x.example.com:8420" 等形式，用于 origin/external_url 比对。
func hostOf(s string) string {
	if i := strings.Index(s, "://"); i >= 0 {
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			return u.Host
		}
		s = s[i+3:]
	}
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	return s
}

// handleSelfOverride 用户手动补全当前用户 openDingTalkId。
// 用于 GetSelf 接口失败时让用户自救:
//   - POST {user_id:"xxx"} → 后端从会话反推 openDingTalkId
//   - POST {open_id:"xxx",name:"可选名称"} → 直接使用用户提供的 openDingTalkId 和展示名称
//
// 成功后 SetSelfInfo 持久化到 store,之后 DetectSelf/poll 用持久化的身份。
//
// 安全:① user_id/open_id 至少提供一个,user_id 使用白名单,open_id 限长且不允许
// 控制空白,name 限长且不允许控制字符;② 每 daemon session 只允许一次 override(overrideUsed),持久化后再调拒绝,
// 需重启 daemon 重置,防止同机进程反复伪造身份;③ Origin 同源校验防浏览器 CSRF
// (空 Origin 的 curl 等允许)。
func (s *Server) handleSelfOverride(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	// Origin 同源校验:浏览器请求必须和 Host 同源,防 CSRF;curl 等无 Origin 的允许。
	// 当 WebUI 通过反向代理/端口映射暴露时,代理会把 Host 改写成内部地址,
	// 浏览器的 Origin 仍是公网 URL → 旧逻辑会误拦。此时通过 runtime.external_url
	// 或 X-Forwarded-Host 声明合法对外地址。
	if origin := r.Header.Get("Origin"); origin != "" {
		host := r.Host
		if host == "" {
			host = r.URL.Host
		}
		// 提取 origin / external_url 的 host[:port]（去掉 scheme、path、尾斜杠）。
		// 浏览器 Origin 一般是 scheme://host 无 path，但 external_url 是用户配置，
		// 可能带 path（https://x/cc-stand）或尾斜杠，必须按 host 比对否则反代仍 403。
		originHost := hostOf(origin)
		allowed := []string{host}
		if ext := s.configSnapshot().Runtime.ExternalURL; ext != "" {
			allowed = append(allowed, hostOf(ext))
		}
		if xf := r.Header.Get("X-Forwarded-Host"); xf != "" {
			allowed = append(allowed, xf)
		}
		ok := false
		for _, a := range allowed {
			if a == originHost {
				ok = true
				break
			}
		}
		if !ok {
			return nil, httpError{status: http.StatusForbidden, msg: "origin " + originHost + " does not match host " + host + "; if behind a proxy/port-mapping, set runtime.external_url in config"}
		}
	}
	var body struct {
		UserID  string `json:"user_id"`
		Profile string `json:"profile,omitempty"`
		// OpenID is optional. When provided, cc-stand skips the reverse-inference
		// (LookupSelfByUserID) and uses this openDingTalkId directly. This is a
		// manual escape hatch for users where reverse-inference fails (no
		// pinned/unread single chat, user never sent messages in one, or
		// same-name collision). The user is responsible for verifying the value.
		OpenID string `json:"open_id,omitempty"`
		// Name is an optional display identity for direct open_id overrides.
		// It never establishes identity by itself and is ignored on user_id-only
		// reverse inference, where DWS provides the detected name.
		Name string `json:"name,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	userID := strings.TrimSpace(body.UserID)
	openID := strings.TrimSpace(body.OpenID)
	name := strings.TrimSpace(body.Name)
	if userID == "" && openID == "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "user_id or open_id is required"}
	}
	if userID != "" && !userIDPattern.MatchString(userID) {
		return nil, httpError{status: http.StatusBadRequest, msg: "user_id must be 1-20 alphanumeric chars (letters, digits, hyphens)"}
	}
	if len(openID) > 256 || strings.ContainsAny(openID, "\r\n\t") {
		return nil, httpError{status: http.StatusBadRequest, msg: "open_id must be at most 256 characters without control whitespace"}
	}
	if strings.IndexFunc(body.Name, unicode.IsControl) >= 0 {
		return nil, httpError{status: http.StatusBadRequest, msg: "name must not contain control characters"}
	}
	if len([]rune(name)) > maxSelfOverrideNameRunes {
		return nil, httpError{status: http.StatusBadRequest, msg: "name must be at most 80 characters"}
	}
	if openID == "" && (&platformapi.SelfInfo{UserID: userID}).ComparableUserID() == "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "公共账号请填写 openDingTalkId，无需填写工号"}
	}
	profile := strings.TrimSpace(body.Profile)
	adapter := newDWSAdapter(s.configSnapshot())
	if profile != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		var err error
		profile, err = adapter.VerifyProfileTag(ctx, profile)
		cancel()
		if err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "无法确认要补全身份的组织，请刷新连接后重试"}
		}
	}
	// 速率限制:每 daemon session 只允许一次 override
	s.overrideMu.Lock()
	if (profile == "" && s.overrideUsed) || s.overrideProfiles[profile] {
		s.overrideMu.Unlock()
		return nil, httpError{status: http.StatusTooManyRequests, msg: "self override already used; restart daemon to reset"}
	}
	if s.overrideProfiles == nil {
		s.overrideProfiles = make(map[string]bool)
	}
	s.overrideProfiles[profile] = true
	if profile == "" {
		s.overrideUsed = true
	}
	s.overrideMu.Unlock()
	saved := false
	defer func() {
		if !saved {
			s.overrideMu.Lock()
			delete(s.overrideProfiles, profile)
			if profile == "" {
				s.overrideUsed = false
			}
			s.overrideMu.Unlock()
		}
	}()
	var info platformapi.SelfInfo
	if openID != "" {
		// 手填 open_id:跳过反推,直接构造 SelfInfo。名称可选；未提供时保持为空，
		// 避免把操作提示持久化为人名并注入 prompt。
		info = platformapi.SelfInfo{
			UserID: userID,
			OpenID: openID,
			Name:   name,
		}
	} else {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		var err error
		info, err = adapter.LookupSelfProfileByUserID(ctx, profile, userID)
		if err != nil {
			return nil, err
		}
	}
	info.Source = "manual"
	if err := s.engine.saveProfileSelfInfo(profile, &info); err != nil {
		return nil, fmt.Errorf("保存账号身份失败，请重试: %w", err)
	}
	saved = true
	if profile == "" && s.engine.EnsureSelfSubscription(s.configPath) {
		s.Broadcast("subscriptions_changed", s.subscriptionViews(s.configSnapshot().Subscriptions))
	}
	s.Broadcast("self_info_updated", info)
	return info, nil
}

// handleDeviceLoginStatus 返回当前设备码登录进度（轮询用）。
func (s *Server) handleDeviceLoginStatus(w http.ResponseWriter, r *http.Request) (any, error) {
	s.deviceMu.Lock()
	defer s.deviceMu.Unlock()
	if s.deviceLogin == nil {
		return map[string]any{"status": "idle"}, nil
	}
	return s.deviceLogin.snapshot(), nil
}

// handleDeviceLoginCancel 取消进行中的设备码登录。
func (s *Server) handleDeviceLoginCancel(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	s.deviceMu.Lock()
	if s.deviceLogin != nil && s.deviceLogin.cancel != nil {
		s.deviceLogin.cancel()
	}
	s.deviceMu.Unlock()
	return map[string]any{"status": "cancelled"}, nil
}

// handleDeviceLoginStart 发起一次 DWS 设备码扫码登录。后台托管长驻的
// `dws auth login --device` 进程：解析出验证链接后立即返回（前端据此渲染二维码），
// 进程在用户确认或过期后结束，结果通过状态轮询 / SSE 广播。
func (s *Server) handleDeviceLoginStart(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	s.deviceMu.Lock()
	if s.deviceLogin != nil && (s.deviceLogin.Status == "pending" || s.deviceLogin.Status == "starting") {
		snap := s.deviceLogin.snapshot()
		s.deviceMu.Unlock()
		return snap, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 16*time.Minute)
	st := &deviceLoginState{Status: "starting", cancel: cancel}
	s.deviceLogin = st
	s.deviceMu.Unlock()

	pcfg := s.configSnapshot().Platforms["dingtalkdws"]
	adapter := dingtalkdws.New(pcfg.Options)

	go func() {
		defer cancel()
		err := adapter.RunDeviceLogin(ctx, func(code, url string) {
			s.deviceMu.Lock()
			st.UserCode = code
			st.VerifyURL = url
			st.Status = "pending"
			snap := st.snapshot()
			s.deviceMu.Unlock()
			s.Broadcast("dws_device_login", snap)
		})
		s.deviceMu.Lock()
		switch {
		case ctx.Err() == context.Canceled:
			// 用户主动取消：回到空闲态，不当作错误（避免脏状态残留）。
			st.Status = "idle"
			st.Message = ""
			st.UserCode = ""
			st.VerifyURL = ""
		case err != nil:
			st.Status = "error"
			st.Message = err.Error()
		default:
			st.Status = "success"
		}
		snap := st.snapshot()
		status := st.Status
		s.deviceMu.Unlock()
		switch status {
		case "success":
			slog.Info("dws device login succeeded")
			s.engine.RefreshDWSProfiles()
		case "idle":
			slog.Info("dws device login cancelled")
		default:
			slog.Warn("dws device login ended", "error", err)
		}
		s.Broadcast("dws_device_login", snap)
	}()

	// 等待验证链接出现（最多 ~12s），让首个响应就能渲染二维码。
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		s.deviceMu.Lock()
		snap := st.snapshot()
		s.deviceMu.Unlock()
		if snap["status"] != "starting" {
			return snap, nil
		}
		time.Sleep(150 * time.Millisecond)
	}
	s.deviceMu.Lock()
	snap := st.snapshot()
	s.deviceMu.Unlock()
	return snap, nil
}

func (s *Server) handleDWSStatus(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	return s.resolvedDWSStatus(r.Context()), nil
}

func (s *Server) resolvedDWSStatus(ctx context.Context) DWSStatusResponse {
	s.engine.profileSelfInfoMu.RLock()
	cached := cloneProfileSelfInfo(s.engine.profileSelfInfo)
	s.engine.profileSelfInfoMu.RUnlock()
	cached[""] = s.engine.SelfInfo()
	status := dwsStatusWithIdentities(ctx, s.configSnapshot(), cached)
	// SelfDegraded(get-self 失败但 fallback 验证认证 OK,无身份)时:
	// 用 store 缓存覆盖 status.Self(让前端能看到 override 后的身份),不写回缓存。
	// 缓存有数据时,SelfOK 升级为 true 且 Degraded 清除;缓存空时保持 degraded 提示 override。
	if status.SelfDegraded {
		if cached := s.engine.SelfInfo(); cached.HasIdentity() {
			status.Self = cached
			status.SelfOK = true
			status.SelfDegraded = false
			status.SelfSource = identitySource(cached)
		}
	}
	// Publish newly resolved, scoped identities only after persistence succeeds.
	for profile, info := range status.profileSelfInfo {
		if cached[profile].HasIdentity() || (profile == "" && !status.primarySelf) {
			continue
		}
		if err := s.engine.saveProfileSelfInfo(profile, info); err != nil {
			slog.Warn("persist discovered DWS identity failed", "profile", profile, "error", err)
			status.IdentityCount--
			for i := range status.IdentityProfiles {
				if status.IdentityProfiles[i].Profile == profile {
					status.IdentityProfiles[i].Ready = false
					status.IdentityProfiles[i].Message = "已确认账号身份，但保存失败；请检查本地存储后重试修复。"
				}
			}
			if profile == "" {
				status.SelfOK = false
				status.SelfDegraded = true
			}
		}
	}
	s.repairMu.Lock()
	repairIssues, repairIssuesValid := s.repairIssues, s.repairIssuesValid
	s.repairMu.Unlock()
	if repairIssuesValid {
		// 手动修复扫描晚于启动解析且覆盖全部空 profile 订阅，结果为准。
		status.SubscriptionIssues = append(status.SubscriptionIssues, repairIssues...)
	} else if len(s.blankProfileIssues) > 0 {
		status.SubscriptionIssues = append(status.SubscriptionIssues, s.blankProfileIssues...)
	}
	return status
}

func (s *Server) handleDWSLogin(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	command := dingtalkdws.LoginCommand
	if runtime.GOOS == "windows" {
		command = dingtalkdws.LoginCommandForOS(runtime.GOOS, dwsBinFromConfig(s.configSnapshot()))
	}
	if err := openDWSCommand(command); err != nil {
		return nil, err
	}
	return map[string]string{"status": "opened", "command": command}, nil
}

func (s *Server) handleDWSFix(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	// 可选请求体 {"one_click": true}：一键到底，统一修复阶段把存量固化
	// 预览（含歧义归入默认组织）直接落盘；缺省保持预填不落盘语义。
	var fixReq struct {
		OneClick bool `json:"one_click"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&fixReq)
	}
	before := s.resolvedDWSStatus(r.Context())
	if !before.Installed {
		return nil, httpError{
			status: http.StatusConflict,
			msg:    "DWS CLI 未安装。请点顶部「刷新连接」按提示安装，装好后再刷新一次。",
		}
	}
	if !before.Authenticated {
		return nil, httpError{
			status: http.StatusConflict,
			msg:    "DWS 后台未登录（登录已过期或后台与终端环境不一致）。请在「刷新连接」弹窗里扫码登录。",
		}
	}
	cfg := s.configSnapshot()
	upgrading := !before.VersionOK
	result, err := dwsFix(r.Context(), cfg, upgrading)
	if err != nil {
		return nil, fmt.Errorf("%w。请在弹窗里点「重试」；若仍失败，请检查网络或查看 cc-stand 日志", err)
	}
	if upgrading {
		s.engine.RefreshDWSProfiles()
	}

	// 兜底：重启 daemon 以重置网络连接状态
	s.daemonMu.Lock()
	cancel := s.daemonCancel
	wasRunning := s.daemonRunning
	if wasRunning && cancel != nil {
		s.daemonCancel = nil
		s.daemonRunning = false
		s.daemonHealth.Store(false)
		cancel()
		if s.schedules != nil {
			s.schedules.Stop()
		}
		_ = os.Remove(filepath.Join(cfg.Runtime.DataDir, "daemon.pid"))
	}
	s.daemonMu.Unlock()

	if wasRunning {
		// 短暂等待旧 daemon 退出。该边界可注入，便于确定性验证并发 restart。
		s.waitDaemonRestart()
		// 重新启动
		logDir := filepath.Join(cfg.Runtime.DataDir, "logs")
		_ = os.MkdirAll(logDir, 0o755)
		s.daemonMu.Lock()
		if !s.daemonRunning {
			if err := s.launchDaemonLocked(cfg.Runtime.DataDir); err != nil {
				s.daemonMu.Unlock()
				return nil, err
			}
		}
		s.daemonMu.Unlock()
		result["daemon"] = "restarted"
	}

	after := s.resolvedDWSStatus(r.Context())
	if !after.VersionOK {
		return nil, httpError{
			status: http.StatusServiceUnavailable,
			msg:    fmt.Sprintf("DWS 升级后版本仍低于 %s（下载可能不完整）。请检查网络后在弹窗里点「重试」。", dingtalkdws.MinimumVersion),
		}
	}
	if !after.Authenticated {
		return nil, httpError{
			status: http.StatusServiceUnavailable,
			msg:    "DWS 刷新后仍未登录。请在「刷新连接」弹窗里重新扫码登录。",
		}
	}
	// Missing contact identity is a repair outcome, not a connection failure.
	// Continue organization repair and return an actionable manual fallback.
	result["identity_repair"] = after.IdentityProfiles
	if upgrading {
		checkCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		if err := verifyDWSReads(checkCtx, cfg, after.Self); err != nil {
			return nil, fmt.Errorf("%w。请在弹窗里点「重试」；若仍失败，请查看 cc-stand 日志", err)
		}
		checks := []string{"profile"}
		if after.Self.ComparableUserID() != "" {
			checks = append(checks, "search")
		}
		checks = append(checks, "fetch")
		result["checks"] = checks
	}
	// D1 尾步：空 profile 订阅修复（manual 触发）。连接已确认在线，修复结果
	// 不阻塞 online 结论；超 HTTP 预算时降级为后台续跑。
	repairPayload := s.runSubscriptionProfileRepair(r.Context())
	result["profile_repair"] = repairPayload
	// 统一修复一轮：批量下发跨组织授权并合成结构化汇总（见
	// docs/unified-subscription-repair-design.md）。one_click 时存量固化
	// 预览直接落盘（一键到底）。
	result["unified_repair"] = s.runUnifiedSubscriptionRepair(r.Context(), repairPayload, fixReq.OneClick)
	result["status"] = "online"
	for _, identity := range after.IdentityProfiles {
		if !identity.Ready {
			result["status"] = "needs_identity"
			break
		}
	}
	result["health"] = after
	return result, nil
}

var (
	// profileRepairHTTPTimeout 是 /api/dws/fix 内联修复的预算；超时不失败，
	// 降级为后台续跑（spec R2）。var 以便测试确定性覆盖降级路径。
	profileRepairHTTPTimeout = 30 * time.Second
	// profileRepairBackgroundTimeout 约束后台续跑的总时长。
	profileRepairBackgroundTimeout = 5 * time.Minute
)

// runSubscriptionProfileRepair 执行一次 manual profile 修复并给出可序列化
// 结果。并发调用只有第一个真正运行；HTTP 预算耗尽或客户端断开时修复转入
// 后台续跑，立即返回 status=background（issue 待后台完成后经
// /api/dws/status 可见）。
func (s *Server) runSubscriptionProfileRepair(ctx context.Context) map[string]any {
	s.repairMu.Lock()
	if s.repairRunning {
		s.repairMu.Unlock()
		return map[string]any{"status": "already_running"}
	}
	s.repairRunning = true
	s.repairMu.Unlock()

	type repairOutcome struct {
		report *RepairReport
		err    error
	}
	outcome := make(chan repairOutcome, 1)
	go func() {
		repairCtx, cancel := context.WithTimeout(context.Background(), profileRepairBackgroundTimeout)
		defer cancel()
		// unified 触发器：空 profile 单聊不静默钉，延迟到存量固化预览由
		// 用户一键确认；群订阅仍全量探测。
		report, err := s.engine.RunProfileRepair(repairCtx, ProfileRepairTriggerUnified)
		if err == nil {
			merged, mergeErr := s.engine.MergeDuplicateConversationSubscriptions(repairCtx, string(ProfileRepairTriggerUnified))
			if mergeErr != nil {
				slog.Warn("merge duplicate conversation subscriptions failed", "trigger", "manual", "error", mergeErr)
			} else if report != nil {
				report.Merged = merged
			}
		}
		outcome <- repairOutcome{report: report, err: err}
	}()

	timer := time.NewTimer(profileRepairHTTPTimeout)
	defer timer.Stop()
	select {
	case res := <-outcome:
		return s.profileRepairPayload(s.finishProfileRepair(res.report, res.err))
	case <-timer.C:
	case <-ctx.Done():
	}
	// 超时或客户端断开：后台续跑，完成后落 issue，不返回未核实的部分结果。
	go func() {
		res := <-outcome
		s.finishProfileRepair(res.report, res.err)
	}()
	return map[string]any{"status": "background"}
}

// finishProfileRepair 结束一次修复运行：清运行标志，并把未决 issue 交给
// /api/dws/status 暴露。落盘失败时只保留 fail-closed issue，不虚报改绑。
func (s *Server) finishProfileRepair(report *RepairReport, err error) *RepairReport {
	if report == nil {
		report = &RepairReport{Trigger: string(ProfileRepairTriggerUnified)}
	}
	s.repairMu.Lock()
	defer s.repairMu.Unlock()
	s.repairRunning = false
	if err != nil {
		slog.Warn("manual profile repair failed", "error", err)
		if len(report.Issues) > 0 {
			s.repairIssues = report.Issues
			s.repairIssuesValid = true
		}
		return report
	}
	issues := report.Issues
	if issues == nil {
		issues = []DWSAvailabilityIssue{}
	}
	s.repairIssues = issues
	s.repairIssuesValid = true
	return report
}

func (s *Server) profileRepairPayload(report *RepairReport) map[string]any {
	payload := map[string]any{
		"status":     "completed",
		"repaired":   0,
		"unresolved": 0,
		"skipped":    0,
		"merged":     0,
	}
	if report == nil {
		return payload
	}
	payload["repaired"] = len(report.Repaired)
	payload["unresolved"] = len(report.Unresolved)
	payload["skipped"] = len(report.Skipped)
	payload["merged"] = report.Merged
	if len(report.Repaired) > 0 {
		payload["repaired_items"] = report.Repaired
	}
	if len(report.Unresolved) > 0 {
		payload["unresolved_items"] = report.Unresolved
	}
	if len(report.Skipped) > 0 {
		payload["skipped_items"] = report.Skipped
	}
	return payload
}

func (s *Server) handleSearchPerson(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		return []any{}, nil
	}
	instance, _, scopeErr := s.richRequestScope(r, strings.TrimSpace(r.URL.Query().Get("platform")), "")
	if scopeErr != nil {
		return nil, scopeErr
	}
	adapter := capabilityFor[platformapi.Directory](s.engine, instance)
	if adapter == nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "所选平台不支持会话或联系人查询"}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	return adapter.SearchPeople(ctx, q, 10)
}

func (s *Server) handleSearchGroup(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	instance, _, scopeErr := s.richRequestScope(r, strings.TrimSpace(r.URL.Query().Get("platform")), "")
	if scopeErr != nil {
		return nil, scopeErr
	}
	adapter := capabilityFor[platformapi.Directory](s.engine, instance)
	if adapter == nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "所选平台不支持会话或联系人查询"}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	return adapter.SearchGroups(ctx, q, 20)
}

// handleTopConversations 返回当前用户的置顶会话列表,供订阅 dialog 直接选订阅。
// limit 默认 50,cap 25(每条单聊最坏 2 次串行调用 search-advanced + SearchPeople,
// 25 × 2 = 50 次网络调用,控制在 15s 超时内;并发化后再放宽)。
func (s *Server) handleTopConversations(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
			if limit > 25 {
				limit = 25
			}
		}
	}
	excludeMuted := strings.EqualFold(r.URL.Query().Get("exclude-muted"), "true")
	instance, _, scopeErr := s.richRequestScope(r, strings.TrimSpace(r.URL.Query().Get("platform")), "")
	if scopeErr != nil {
		return nil, scopeErr
	}
	adapter := capabilityFor[platformapi.Directory](s.engine, instance)
	if adapter == nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "所选平台不支持会话或联系人查询"}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	return adapter.TopConversations(ctx, limit, excludeMuted)
}

func (s *Server) handleSubscriptions(w http.ResponseWriter, r *http.Request) (any, error) {
	switch r.Method {
	case http.MethodGet:
		return s.subscriptionViews(s.configSnapshot().Subscriptions), nil
	case http.MethodPost:
		if err := s.checkManagement(r, checkpoint.OpConversationCreate); err != nil {
			return nil, err
		}
		var sub dingconfig.SubscriptionConfig
		if err := json.NewDecoder(r.Body).Decode(&sub); err != nil {
			return nil, err
		}
		// 新建单聊必须显式组织：空 profile 物化为当前主组织稳定 selector，
		// 无法确认时 400（见 docs/require-org-on-subscribe-design.md）。
		if err := s.requireOrgOnNewDirectSource(r.Context(), &sub.Source, sub.Platform); err != nil {
			return nil, err
		}
		profileConfig := s.configSnapshot()
		profileConfig.Subscriptions = []dingconfig.SubscriptionConfig{sub}
		if err := canonicalizeSubscriptionProfiles(r.Context(), profileConfig, s.configSnapshot(), true); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: err.Error()}
		}
		sub = profileConfig.Subscriptions[0]
		sub.ID = strings.TrimSpace(sub.ID)
		if sub.ID == "" {
			sub.ID = derivePlatformSubscriptionID(sub.Platform, sub.Source)
		}
		if sub.ExecutionPolicy == "" {
			sub.ExecutionPolicy = dingconfig.ExecutionPolicyAuto
		}

		var created dingconfig.SubscriptionConfig
		if _, err := s.withNarrowConfigCommit(func(cfg *dingconfig.Config) error {
			cfg.Subscriptions = append(append([]dingconfig.SubscriptionConfig(nil), cfg.Subscriptions...), sub)
			cfg.ApplyDefaults()
			ensureDreamSchedulerEnabledForSubscriptions(cfg)
			if err := cfg.Validate(); err != nil {
				return err
			}
			created = cfg.Subscriptions[len(cfg.Subscriptions)-1]
			if err := ensureInitialAgentsIndex(ProxyWorkDir(cfg.Runtime.DataDir, created.ID), created); err != nil {
				return fmt.Errorf("initialize subscription AGENTS.md: %w", err)
			}
			return nil
		}); err != nil {
			return nil, err
		}
		// 对话一建立就交给 Stand：照这类对话的默认规则建它的接管 CC。
		if _, err := s.engine.ensureConversationCC(created, ccSeedDefaultRule); err != nil && !errors.Is(err, errCCWorkspaceUnavailable) {
			slog.Warn("ensure takeover cc for new subscription failed", "subscription_id", created.ID, "error", err)
		}
		s.Broadcast("subscriptions_changed", s.subscriptionViews(s.configSnapshot().Subscriptions))
		return s.subscriptionView(created), nil
	default:
		return nil, methodNotAllowed()
	}
}

// deriveSubscriptionID 从钉钉 source 信息派生确定性 ID。
// 同一个钉钉对话（同 target_open_id 或 target）无论删除重建多少次，
// ID 不变，inbox items 天然延续。
func deriveSubscriptionID(source dingconfig.SourceConfig) string {
	key := ""
	if profile := strings.TrimSpace(source.Profile); profile != "" {
		key = profile + ":"
	}
	key += source.Type + ":"
	if source.TargetOpenID != "" {
		key += source.TargetOpenID
	} else {
		key += source.Target
	}
	h := sha256.Sum256([]byte(key))
	return "sub_" + hex.EncodeToString(h[:])
}

// Keep historical default DWS IDs stable; new instances have separate namespaces.
func derivePlatformSubscriptionID(instance string, source dingconfig.SourceConfig) string {
	if instance == "" || instance == "dingtalkdws" {
		return deriveSubscriptionID(source)
	}
	remote := firstNonEmpty(source.TargetOpenID, source.Target)
	source.Target = remote
	source.ConversationID = ""
	key := platformapi.ConversationKey(instance, source)
	sum := sha256.Sum256([]byte(key))
	return "sub_" + hex.EncodeToString(sum[:])
}

func subscriptionRoutingIdentity(sub dingconfig.SubscriptionConfig) string {
	parts := []string{
		strings.TrimSpace(sub.Platform),
		strings.TrimSpace(sub.Source.Profile),
		strings.TrimSpace(sub.Source.Type),
		strings.TrimSpace(sub.Source.Target),
		strings.TrimSpace(sub.Source.TargetOpenID),
		strings.TrimSpace(sub.Source.ConversationID),
	}
	return strings.Join(parts, "\x00")
}

// validateSubscriptionRoutingUpdates prevents an existing subscription ID from
// being rebound to another organization/conversation. Inbox state, cursors,
// memory and agent sessions are all keyed by subscription ID, so carrying that
// ID across this boundary would mix unrelated data.
func validateSubscriptionRoutingUpdates(current, next []dingconfig.SubscriptionConfig) error {
	currentByID := make(map[string]dingconfig.SubscriptionConfig, len(current))
	for _, sub := range current {
		currentByID[sub.ID] = sub
	}
	for _, sub := range next {
		previous, ok := currentByID[sub.ID]
		if !ok || subscriptionRoutingIdentity(previous) == subscriptionRoutingIdentity(sub) {
			continue
		}
		return httpError{
			status: http.StatusConflict,
			msg:    fmt.Sprintf("subscription %q routing identity is immutable; create a new subscription to change platform, profile, source type, target, or conversation_id", sub.ID),
		}
	}
	return nil
}

func subscriptionIndexByID(subscriptions []dingconfig.SubscriptionConfig, id string) int {
	for i := range subscriptions {
		if subscriptions[i].ID == id {
			return i
		}
	}
	return -1
}

type promptProfilePatch struct {
	Role             *string `json:"role"`
	Risk             *string `json:"risk"`
	Source           *string `json:"source"`
	RoleInstructions *string `json:"role_instructions"`
	RiskInstructions *string `json:"risk_instructions"`
}

func (s *Server) handleSubscriptionPromptProfile(r *http.Request, id string) (any, error) {
	switch r.Method {
	case http.MethodGet:
		cfg := s.configSnapshot()
		idx := subscriptionIndexByID(cfg.Subscriptions, id)
		if idx < 0 {
			return nil, httpError{status: http.StatusNotFound, msg: "subscription not found"}
		}
		return cfg.Subscriptions[idx].PromptProfile, nil
	case http.MethodPatch:
		if err := s.checkManagement(r, checkpoint.OpConversationPromptProfile); err != nil {
			return nil, err
		}
		var updates promptProfilePatch
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&updates); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid subscription prompt: " + err.Error()}
		}
		var updated dingconfig.PromptProfileConfig
		committed, err := s.withNarrowConfigCommit(func(cfg *dingconfig.Config) error {
			idx := subscriptionIndexByID(cfg.Subscriptions, id)
			if idx < 0 {
				return httpError{status: http.StatusNotFound, msg: "subscription not found"}
			}
			cfg.Subscriptions = append([]dingconfig.SubscriptionConfig(nil), cfg.Subscriptions...)
			profile := cfg.Subscriptions[idx].PromptProfile
			if updates.Role != nil {
				profile.Role = strings.TrimSpace(*updates.Role)
			}
			if updates.Risk != nil {
				profile.Risk = strings.TrimSpace(*updates.Risk)
			}
			if updates.Source != nil {
				profile.Source = *updates.Source
				// The Markdown source becomes authoritative once edited. Clear
				// legacy split overrides so resetting the source cannot revive
				// hidden text from the old settings model.
				profile.RoleInstructions = ""
				profile.RiskInstructions = ""
			}
			if updates.RoleInstructions != nil {
				profile.RoleInstructions = *updates.RoleInstructions
			}
			if updates.RiskInstructions != nil {
				profile.RiskInstructions = *updates.RiskInstructions
			}
			cfg.Subscriptions[idx].PromptProfile = profile
			if err := cfg.Validate(); err != nil {
				return err
			}
			updated = profile
			return nil
		})
		if err != nil {
			return nil, err
		}
		s.Broadcast("config_changed", committed)
		s.Broadcast("subscriptions_changed", s.subscriptionViews(committed.Subscriptions))
		return updated, nil
	default:
		return nil, methodNotAllowed()
	}
}

func (s *Server) handleSubscriptionByID(w http.ResponseWriter, r *http.Request) (any, error) {
	id, rest := splitAPIPath(r.URL.Path, "/api/subscriptions/")
	if rest == "cleanup" || strings.HasPrefix(rest, "cleanup/") {
		return s.handleSubscriptionCleanup(w, r, id, strings.TrimPrefix(strings.TrimPrefix(rest, "cleanup"), "/"))
	}
	if rest == "fork" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		if err := s.checkManagement(r, checkpoint.OpConversationFork); err != nil {
			return nil, err
		}
		var body SubscriptionForkRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		bootstrap, err := s.forkSubscription(r.Context(), id, body)
		if err != nil {
			return nil, err
		}
		bootstrapCtx, cancel := operationContext()
		defer cancel()
		if err := s.engine.bootstrapForkedSubscription(bootstrapCtx, bootstrap); err != nil {
			slog.Error("bootstrap forked subscription failed", "subscription", bootstrap.subscription.ID, "error", err)
		}
		return s.subscriptionView(bootstrap.subscription), nil
	}
	if rest == "prompt-preview" {
		if r.Method != http.MethodGet {
			return nil, methodNotAllowed()
		}
		return s.promptPreview(id)
	}
	if rest == "prompt-profile" {
		return s.handleSubscriptionPromptProfile(r, id)
	}
	if rest == "messages" {
		if r.Method != http.MethodGet {
			return nil, methodNotAllowed()
		}
		sub, ok := s.engine.subscription(id)
		if !ok {
			return nil, httpError{status: http.StatusNotFound, msg: "subscription not found"}
		}
		return s.subscriptionMessages(r.Context(), sub, r)
	}
	if rest == "messages/sync" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		if err := s.checkManagement(r, checkpoint.OpConversationSync); err != nil {
			return nil, err
		}
		if _, ok := s.engine.subscription(id); !ok {
			return nil, httpError{status: http.StatusNotFound, msg: "subscription not found"}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		n, err := s.engine.SyncSubscriptionMessages(ctx, id)
		if err != nil {
			// Raw DWS errors may contain credentials or private payloads.
			issue := classifyDWSAvailabilityError(err)
			return nil, httpError{status: http.StatusInternalServerError, msg: "拉取消息失败：" + issue.Hint}
		}
		return map[string]any{"subscription_id": id, "new_messages": n}, nil
	}
	if rest == "dismiss-all" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		if err := s.checkManagement(r, checkpoint.OpConversationDismissAll); err != nil {
			return nil, err
		}
		if _, ok := s.engine.subscription(id); !ok {
			return nil, httpError{status: http.StatusNotFound, msg: "subscription not found"}
		}
		n := s.engine.DismissAllContext(r.Context(), id)
		return map[string]any{"dismissed": n}, nil
	}
	if rest == "proactive" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		if err := s.authorizeProactiveRequest(r); err != nil {
			return nil, err
		}
		var body struct {
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		ctx, cancel := operationContext()
		defer cancel()
		return s.engine.StartProactive(ctx, id, body.Content)
	}
	if rest == "agent" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		if err := s.checkManagement(r, checkpoint.OpConversationProactive); err != nil {
			return nil, err
		}
		return s.handleConsoleSubmission(w, r, id, false)
	}
	if rest == "send" {
		// 直发：绕过 proxy，走 DWS 发送层；写入时间线并喂回 proxy 上下文。
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		if err := s.checkManagement(r, checkpoint.OpConversationDirectSend); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		return s.handleConsoleSubmission(w, r.WithContext(ctx), id, true)
	}
	if rest == "new-session" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		// Reset is model-free and lazy: the next real message creates the fresh
		// session with its bounded recovery context.
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		sessionID, err := s.engine.ResetProxySession(ctx, id)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"status":     "ok",
			"session_id": sessionID,
			"work_dir":   s.proxyRuntimeWorkDir(id),
			"agent_type": s.proxyAgentTypeForSubscription(id),
		}, nil
	}
	if rest == "agents-md" {
		return s.handleAgentsMD(w, r, id)
	}
	if strings.HasPrefix(rest, "memory/") || rest == "memory" {
		return s.handleMemory(w, r, id, strings.TrimPrefix(rest, "memory"))
	}
	if rest == "init-memory" {
		return s.handleInitMemory(w, r, id)
	}
	if rest == "dream" {
		return s.handleDream(w, r, id)
	}
	if rest == "dreams" || strings.HasPrefix(rest, "dreams/") {
		return s.handleDreams(w, r, id, strings.TrimPrefix(rest, "dreams"))
	}
	if rest != "" {
		return nil, httpError{status: http.StatusNotFound, msg: "not found"}
	}
	cfgSnapshot := s.configSnapshot()
	idx := -1
	for i, sub := range cfgSnapshot.Subscriptions {
		if sub.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, httpError{status: http.StatusNotFound, msg: "subscription not found"}
	}
	switch r.Method {
	case http.MethodGet:
		sub := cfgSnapshot.Subscriptions[idx]
		proxyKey := "subscription:" + id + ":proxy"
		sessionID := s.engine.Store().Session(proxyKey)
		type subscriptionWithSession struct {
			dingconfig.SubscriptionConfig
			SessionID        string                `json:"session_id,omitempty"`
			SessionWorkDir   string                `json:"session_work_dir,omitempty"`
			SessionAgentType string                `json:"session_agent_type,omitempty"`
			LastActiveAt     string                `json:"last_active_at,omitempty"`
			ExecutionSession *ExecutionSessionInfo `json:"execution_session,omitempty"`
		}
		resp := subscriptionWithSession{SubscriptionConfig: sub}
		if last := s.subscriptionLastActiveAt(sub.ID); !last.IsZero() {
			resp.LastActiveAt = last.Format(time.RFC3339Nano)
		}
		if sessionID != "" {
			resp.SessionID = sessionID
			resp.SessionWorkDir = s.proxyRuntimeWorkDir(id)
			if agentType := s.engine.Store().SessionAgent(proxyKey); agentType != "" {
				resp.SessionAgentType = agentType
			} else {
				resp.SessionAgentType = legacySessionAgentType(sessionID)
			}
		}
		resp.ExecutionSession = s.engine.ExecutionSessionForSubscription(id)
		return resp, nil
	case http.MethodPut:
		if err := s.checkManagement(r, checkpoint.OpConversationWrite); err != nil {
			return nil, err
		}
		var sub dingconfig.SubscriptionConfig
		if err := json.NewDecoder(r.Body).Decode(&sub); err != nil {
			return nil, err
		}
		if sub.ID == "" {
			sub.ID = id
		} else if sub.ID != id {
			return nil, httpError{status: http.StatusConflict, msg: "subscription ID in request body must match URL"}
		}
		// 纯结构校验先行：已有订阅 ID 的路由身份（含 profile）不可变，
		// 确定性换绑直接 409，零 DWS 调用。
		currentSub := cfgSnapshot.Subscriptions[idx]
		if err := validateSubscriptionRoutingUpdates(
			[]dingconfig.SubscriptionConfig{currentSub},
			[]dingconfig.SubscriptionConfig{sub},
		); err != nil {
			return nil, err
		}
		profileConfig := s.configSnapshot()
		profileConfig.Subscriptions = []dingconfig.SubscriptionConfig{sub}
		if err := canonicalizeSubscriptionProfiles(r.Context(), profileConfig, s.configSnapshot(), true); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: err.Error()}
		}
		sub = profileConfig.Subscriptions[0]
		oldSubscriptions := s.configSnapshot().Subscriptions
		var updated dingconfig.SubscriptionConfig
		if _, err := s.withNarrowConfigCommit(func(cfg *dingconfig.Config) error {
			currentIdx := subscriptionIndexByID(cfg.Subscriptions, id)
			if currentIdx < 0 {
				return httpError{status: http.StatusNotFound, msg: "subscription not found"}
			}
			if err := validateSubscriptionRoutingUpdates(
				[]dingconfig.SubscriptionConfig{cfg.Subscriptions[currentIdx]},
				[]dingconfig.SubscriptionConfig{sub},
			); err != nil {
				return err
			}
			cfg.Subscriptions = append([]dingconfig.SubscriptionConfig(nil), cfg.Subscriptions...)
			cfg.Subscriptions[currentIdx] = sub
			cfg.ApplyDefaults()
			ensureDreamSchedulerEnabledForSubscriptions(cfg)
			if err := cfg.Validate(); err != nil {
				return err
			}
			if err := validateSubscriptionProxyWorkDirs(cfg.Subscriptions); err != nil {
				return err
			}
			updated = cfg.Subscriptions[currentIdx]
			return nil
		}); err != nil {
			return nil, err
		}
		after := s.configSnapshot()
		if err := s.clearChangedProxyWorkDirSessions(oldSubscriptions, after.Subscriptions); err != nil {
			slog.Warn("failed to fence changed proxy workdir sessions; prompt hash fence will prevent resume", "error", err)
		}
		s.Broadcast("subscriptions_changed", s.subscriptionViews(after.Subscriptions))
		return s.subscriptionView(updated), nil
	case http.MethodDelete:
		if err := s.checkManagement(r, checkpoint.OpConversationDelete); err != nil {
			return nil, err
		}
		if _, err := s.withNarrowConfigCommit(func(cfg *dingconfig.Config) error {
			currentIdx := subscriptionIndexByID(cfg.Subscriptions, id)
			if currentIdx < 0 {
				return httpError{status: http.StatusNotFound, msg: "subscription not found"}
			}
			cfg.Subscriptions = append([]dingconfig.SubscriptionConfig(nil), cfg.Subscriptions...)
			cfg.Subscriptions = append(cfg.Subscriptions[:currentIdx], cfg.Subscriptions[currentIdx+1:]...)
			return nil
		}); err != nil {
			return nil, err
		}
		var deleted []CCRule
		for _, kind := range []string{CCSourceConversation, CCSourceTimer, CCSourceScript} {
			doomed, _ := s.engine.store.ListCC(CCFilter{SourceKind: kind, SourceRef: id})
			if _, err := s.engine.store.DeleteCCBySource(kind, id); err != nil {
				slog.Warn("delete subscription cc rules failed", "subscription_id", id, "kind", kind, "error", err)
				continue
			}
			deleted = append(deleted, doomed...)
		}
		if len(deleted) > 0 {
			s.reloadCCs()
			for _, rule := range deleted {
				s.engine.discardCCSession(rule.ID)
				s.Broadcast("cc_changed", map[string]any{"id": rule.ID})
			}
		}
		// 对话自己的 Stand：还没起名的一起删掉，起过名的留着。
		if removed, err := s.engine.removePlaceholderConversationStand(id); err != nil {
			slog.Warn("remove placeholder conversation stand failed", "subscription_id", id, "error", err)
		} else if removed != "" {
			s.reloadCCs()
			s.Broadcast("tree_changed", map[string]any{"paths": []string{tree.ConversationsDir, removed}})
		}
		s.Broadcast("subscriptions_changed", s.subscriptionViews(s.configSnapshot().Subscriptions))
		return map[string]string{"status": "ok"}, nil
	default:
		return nil, methodNotAllowed()
	}
}

func (s *Server) hasActiveStandardProxyTurn() bool {
	for _, itemID := range s.engine.activeProxyItemIDs() {
		item := s.engine.store.ItemSnapshot(itemID)
		if item == nil {
			continue
		}
		sub, ok := s.engine.subscriptionForItem(item)
		if ok && !sub.IsGlobalAgent() {
			return true
		}
	}
	return false
}

func (s *Server) isSameOriginBrowserControl(r *http.Request) bool {
	if r == nil {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		// Browsers normally omit Origin on same-origin GET requests. Fetch
		// Metadata identifies those reads without treating a headerless Proxy
		// request as owner control or changing mutation authorization.
		return r.Method == http.MethodGet && r.Header.Get("Sec-Fetch-Site") == "same-origin"
	}
	originHost := hostOf(origin)
	if originHost == "" {
		return false
	}
	requestHost := strings.TrimSpace(r.Host)
	if requestHost == "" {
		requestHost = strings.TrimSpace(r.URL.Host)
	}
	allowed := []string{requestHost}
	if external := strings.TrimSpace(s.configSnapshot().Runtime.ExternalURL); external != "" {
		allowed = append(allowed, hostOf(external))
	}
	if forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); forwarded != "" {
		allowed = append(allowed, forwarded)
	}
	for _, candidate := range allowed {
		if strings.EqualFold(strings.TrimSpace(candidate), originHost) {
			return true
		}
	}
	return false
}

type promptRuleSource struct {
	Scope string `json:"scope"`
	Label string `json:"label"`
	Order int    `json:"order"`
	Rules string `json:"rules"`
}

type promptChannelPreview struct {
	Sources        []promptRuleSource `json:"sources"`
	EffectiveRules string             `json:"effective_rules"`
	SystemPrompt   string             `json:"system_prompt"`
	UserPrompt     string             `json:"user_prompt"`
}

type subscriptionPromptPreview struct {
	SubscriptionID string                `json:"subscription_id"`
	Profile        resolvedPromptProfile `json:"profile"`
	Modules        []promptModule        `json:"modules"`
	Execution      promptChannelPreview  `json:"execution"`
	Reply          promptChannelPreview  `json:"reply"`
}

type promptPreviewRequest struct {
	SubscriptionID             string                          `json:"subscription_id"`
	PromptProfile              *dingconfig.PromptProfileConfig `json:"prompt_profile"`
	GlobalExecutionRules       *string                         `json:"global_execution_rules"`
	GlobalReplyRules           *string                         `json:"global_reply_rules"`
	SubscriptionPromptProfile  *dingconfig.PromptProfileConfig `json:"subscription_prompt_profile"`
	SubscriptionExecutionRules *string                         `json:"subscription_execution_rules"`
	SubscriptionReplyRules     *string                         `json:"subscription_reply_rules"`
}

func promptPreviewModules(profile resolvedPromptProfile) []promptModule {
	modules := []promptModule{
		{ID: "core.identity", Title: "身份与使命", Content: "系统固定：数字替身身份与对外表达边界。", Editable: false},
		{ID: "core.authority", Title: "授权、安全与固定边界", Content: "系统固定：授权来源、六类最终提交硬边界、承诺与事实约束。", Editable: false},
	}
	for _, source := range profile.Sources {
		moduleID := "profile.source"
		if source.Scope == "global" || source.Scope == "subscription" {
			moduleID += "." + source.Scope
		}
		modules = append(modules, promptModule{ID: moduleID, Title: source.Label, Content: source.Content, Editable: true})
	}
	modules = append(modules,
		promptModule{ID: "runtime.turn_protocol", Title: "Turn 协议与输入边界", Content: "系统固定：typed JSON v2、消息来源和稳定 message_id。", Editable: false},
		promptModule{ID: "runtime.action_plan", Title: "Action Plan 与发送", Content: "系统固定：工具、目标解析、send_policy、幂等和恢复。", Editable: false},
		promptModule{ID: "runtime.execution", Title: "Execution policy", Content: "系统固定：Proxy/Execution 边界与执行会话协议。", Editable: false},
	)
	return modules
}

func promptRuleSources(kind, globalRules, subscriptionRules string) []promptRuleSource {
	return []promptRuleSource{
		{Scope: "global", Label: "全局" + kind + "规则", Order: 1, Rules: strings.TrimSpace(globalRules)},
		{Scope: "subscription", Label: "订阅" + kind + "规则（冲突时优先）", Order: 2, Rules: strings.TrimSpace(subscriptionRules)},
	}
}

func promptPreviewDefaultSubscription() dingconfig.SubscriptionConfig {
	return dingconfig.SubscriptionConfig{
		ID:                "prompt-preview-global",
		Name:              "全局默认",
		Platform:          "dingtalkdws",
		Source:            dingconfig.SourceConfig{Type: "user", Target: "prompt-preview-user"},
		Mode:              dingconfig.ModeTranslatePrivate,
		SendPolicy:        dingconfig.SendPolicyApproval,
		ExecutionPolicy:   dingconfig.ExecutionPolicyRequired,
		ProxyAgent:        "subscription_proxy",
		ExecutionAgent:    "execution",
		ReplyMode:         dingconfig.ReplyModeResultOnly,
		AllowExtendedSend: true,
	}
}

func promptPreviewSubscription(cfg *dingconfig.Config, id string) (dingconfig.SubscriptionConfig, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		sub := promptPreviewDefaultSubscription()
		sub.ProxyAgent = cfg.DefaultAgentName("proxy")
		sub.ExecutionAgent = cfg.DefaultAgentName("execution")
		return sub, nil
	}
	for _, sub := range cfg.Subscriptions {
		if sub.ID == id {
			return sub, nil
		}
	}
	return dingconfig.SubscriptionConfig{}, httpError{status: http.StatusNotFound, msg: "subscription not found"}
}

func (s *Server) compilePromptPreview(cfg *dingconfig.Config, sub dingconfig.SubscriptionConfig, responseSubscriptionID string) (*subscriptionPromptPreview, error) {
	profile := resolvePromptProfile(cfg, sub)
	effective := effectivePromptSubscription(cfg, sub)

	proxyDir := ProxyWorkDir(cfg.Runtime.DataDir, sub.ID)
	proxyWorkDir := strings.TrimSpace(sub.Proxy.WorkDir)
	if proxyWorkDir == "" {
		proxyWorkDir = proxyDir
	} else {
		proxyWorkDir = dingconfig.ExpandPath(proxyWorkDir)
	}
	_, selfIdentityKnown := s.engine.selfPromptIdentity()
	proxyCfg, err := agentConfigFrom(cfg, effective, "proxy", s.engine.agents())
	if err != nil {
		return nil, err
	}
	features := s.engine.platformPromptFor(sub)
	proxyContext := []proxySystemMessageContext{{SelfIdentityKnown: selfIdentityKnown, AgentType: proxyCfg.Type, Platform: &features, Agents: s.engine.agents()}}
	if filepath.Clean(proxyWorkDir) != filepath.Clean(proxyDir) {
		proxyContext[0].AgentWorkDir = proxyWorkDir
	}
	replySystemPrompt := buildSystemMessage(effective, proxyDir, s.engine.selfNick(), proxyContext...)
	previewItem := &InboxItem{
		ID:             "prompt-preview",
		SubscriptionID: sub.ID,
		Message: platformapi.Message{
			ID:         "prompt-preview-message",
			Sender:     "[消息发送者]",
			Content:    "[本轮实际收到的消息]",
			CreateTime: "[消息时间]",
		},
	}
	replyUserPrompt := buildIncomingUserMessage(effective, previewItem)

	executionStateDir := executionWorkspaceForSubscription(cfg.Runtime.DataDir, sub)
	executionCfg, err := agentConfigFrom(cfg, effective, "execution", s.engine.agents())
	if err != nil {
		return nil, err
	}
	executionWorkDir := strings.TrimSpace(executionCfg.WorkDir)
	if executionWorkDir == "" {
		executionWorkDir = executionStateDir
	}
	executionWorkDir = dingconfig.ExpandPath(executionWorkDir)
	executionCfg.WorkDir = executionWorkDir
	executionCfg.SystemPrompt = buildExecutionSystemMessage(effective, executionWorkDir, executionStateDir, executionCfg.SystemPrompt)
	executionUserPrompt := executionPromptForAgent(effective, previewItem, "检查并完成本轮任务。", executionWorkDir, executionStateDir, executionCfg.Type, nil, s.engine.agents())

	return &subscriptionPromptPreview{
		SubscriptionID: responseSubscriptionID,
		Profile:        profile,
		Modules:        promptPreviewModules(profile),
		Execution: promptChannelPreview{
			Sources:        promptRuleSources("执行", cfg.GlobalExecutionRules, sub.ExecutionRules),
			EffectiveRules: effective.ExecutionRules,
			SystemPrompt:   executionCfg.SystemPrompt,
			UserPrompt:     executionUserPrompt,
		},
		Reply: promptChannelPreview{
			Sources:        promptRuleSources("回复", cfg.GlobalReplyRules, sub.ReplyRules),
			EffectiveRules: effective.ReplyRules,
			SystemPrompt:   replySystemPrompt,
			UserPrompt:     replyUserPrompt,
		},
	}, nil
}

func (s *Server) promptPreview(id string) (*subscriptionPromptPreview, error) {
	cfg := s.configSnapshot()
	sub, err := promptPreviewSubscription(cfg, id)
	if err != nil {
		return nil, err
	}
	return s.compilePromptPreview(cfg, sub, sub.ID)
}

// handlePromptPreview compiles a detached draft of the global Prompt settings.
// It deliberately performs no config commit, session rotation, filesystem
// preparation, or external call. An optional subscription keeps that
// subscription's more-specific overrides in the effective preview.
func (s *Server) handlePromptPreview(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var request promptPreviewRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid prompt preview: " + err.Error()}
	}

	cfg := s.configSnapshot()
	if request.PromptProfile != nil {
		cfg.PromptProfile = *request.PromptProfile
	}
	if request.GlobalExecutionRules != nil {
		cfg.GlobalExecutionRules = *request.GlobalExecutionRules
	}
	if request.GlobalReplyRules != nil {
		cfg.GlobalReplyRules = *request.GlobalReplyRules
	}
	sub, err := promptPreviewSubscription(cfg, request.SubscriptionID)
	if err != nil {
		return nil, err
	}
	if request.SubscriptionPromptProfile != nil || request.SubscriptionExecutionRules != nil || request.SubscriptionReplyRules != nil {
		if strings.TrimSpace(request.SubscriptionID) == "" {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid prompt preview: subscription draft requires subscription_id"}
		}
		if request.SubscriptionPromptProfile != nil {
			sub.PromptProfile = *request.SubscriptionPromptProfile
		}
		if request.SubscriptionExecutionRules != nil {
			sub.ExecutionRules = *request.SubscriptionExecutionRules
		}
		if request.SubscriptionReplyRules != nil {
			sub.ReplyRules = *request.SubscriptionReplyRules
		}
		if idx := subscriptionIndexByID(cfg.Subscriptions, sub.ID); idx >= 0 {
			cfg.Subscriptions[idx] = sub
		}
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid prompt preview: " + err.Error()}
	}
	return s.compilePromptPreview(cfg, sub, strings.TrimSpace(request.SubscriptionID))
}

func (s *Server) requireSchedules() (*ScheduleScheduler, error) {
	if s.schedules == nil {
		return nil, httpError{status: http.StatusInternalServerError, msg: "schedule store unavailable"}
	}
	return s.schedules, nil
}

func (s *Server) handleSchedules(w http.ResponseWriter, r *http.Request) (any, error) {
	schedules, err := s.requireSchedules()
	if err != nil {
		return nil, err
	}
	switch r.Method {
	case http.MethodGet:
		return schedules.ListViews(), nil
	case http.MethodPost:
		if err := s.checkManagement(r, checkpoint.OpScheduleCreate); err != nil {
			return nil, err
		}
		var body ScheduleCreateRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		return schedules.Create(body)
	default:
		return nil, methodNotAllowed()
	}
}

func (s *Server) handleScheduleByID(w http.ResponseWriter, r *http.Request) (any, error) {
	schedules, err := s.requireSchedules()
	if err != nil {
		return nil, err
	}
	if r.Method != http.MethodGet {
		if err := s.checkManagement(r, checkpoint.OpScheduleWrite); err != nil {
			return nil, err
		}
	}
	id, rest := splitAPIPath(r.URL.Path, "/api/schedules/")
	switch {
	case id == "status" && rest == "":
		return s.handleScheduleStatus(w, r)
	case id == "pause" && rest == "":
		return s.handleSchedulePauseResume(w, r, false)
	case id == "resume" && rest == "":
		return s.handleSchedulePauseResume(w, r, true)
	case rest == "":
		switch r.Method {
		case http.MethodGet:
			return schedules.View(id)
		case http.MethodPatch:
			var body SchedulePatchRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, err
			}
			return schedules.Patch(id, body)
		case http.MethodDelete:
			return map[string]string{"status": "deleted"}, schedules.Delete(id)
		default:
			return nil, methodNotAllowed()
		}
	case rest == "run":
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		ctx, cancel := operationContext()
		defer cancel()
		return schedules.Run(ctx, id, ScheduleTriggerManual)
	case rest == "runs":
		if r.Method != http.MethodGet {
			return nil, methodNotAllowed()
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		return schedules.Runs(id, limit)
	default:
		return nil, httpError{status: http.StatusNotFound, msg: "not found"}
	}
}

func (s *Server) handleScheduleStatus(w http.ResponseWriter, r *http.Request) (any, error) {
	schedules, err := s.requireSchedules()
	if err != nil {
		return nil, err
	}
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	s.daemonMu.Lock()
	daemonRunning := s.daemonRunning
	s.daemonMu.Unlock()
	return schedules.Status(daemonRunning), nil
}

func (s *Server) handleSchedulePauseResume(w http.ResponseWriter, r *http.Request, enabled bool) (any, error) {
	schedules, err := s.requireSchedules()
	if err != nil {
		return nil, err
	}
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	if _, err := s.withNarrowConfigCommit(func(cfg *dingconfig.Config) error {
		cfg.Runtime.SetScheduleEnabled(enabled)
		return nil
	}); err != nil {
		return nil, err
	}
	if enabled {
		s.daemonMu.Lock()
		daemonRunning := s.daemonRunning
		s.daemonMu.Unlock()
		if daemonRunning {
			if err := schedules.Start(); err != nil {
				return nil, err
			}
		}
	} else {
		schedules.Stop()
	}
	s.Broadcast("schedule_status_changed", nil)
	s.Broadcast("schedules_changed", nil)
	s.daemonMu.Lock()
	daemonRunning := s.daemonRunning
	s.daemonMu.Unlock()
	return schedules.Status(daemonRunning), nil
}

func ensureDreamSchedulerEnabledForSubscriptions(cfg *dingconfig.Config) {
	for _, sub := range cfg.Subscriptions {
		if sub.DreamEnabled {
			cfg.Runtime.DreamEnabled = true
			return
		}
	}
}

type subscriptionView struct {
	dingconfig.SubscriptionConfig
	LastActiveAt string `json:"last_active_at,omitempty"`
	// ExternalOrg marks a conversation owned by another organization. It is
	// learned from DWS cross-organization ingest failures and stays true after
	// authorization succeeds, because membership does not change with the grant.
	ExternalOrg bool `json:"external_org,omitempty"`
	// IngestIssue is the durable, user-actionable ingestion problem of this
	// subscription; it is absent while ingestion is healthy.
	IngestIssue *SubscriptionIngestIssue `json:"ingest_issue,omitempty"`
}

func (v *subscriptionView) applyIngestIssue(issue SubscriptionIngestIssue, ok bool) {
	if !ok || issue.Kind == "" {
		return
	}
	v.ExternalOrg = issue.ExternalOrg
	if issue.Active() {
		copied := issue
		v.IngestIssue = &copied
	}
}

func (s *Server) subscriptionViews(subs []dingconfig.SubscriptionConfig) []subscriptionView {
	// Compute the inbox-derived last-active time once for all subscriptions in
	// a single pass, instead of copying and sorting the full inbox per
	// subscription (O(subs × inbox) copies before).
	inboxLast := map[string]time.Time{}
	issues := map[string]SubscriptionIngestIssue{}
	if s.engine != nil && s.engine.Store() != nil {
		inboxLast = s.engine.Store().LastActiveAtBySubscription()
		issues = s.engine.Store().SubscriptionIngestIssues()
	}
	out := make([]subscriptionView, 0, len(subs))
	for _, sub := range subs {
		view := subscriptionView{SubscriptionConfig: sub}
		last := inboxLast[sub.ID]
		if s.engine != nil && s.engine.Store() != nil {
			if msgLast := s.engine.Store().LastMessageTime(sub.ID); msgLast.After(last) {
				last = msgLast
			}
		}
		if !last.IsZero() {
			view.LastActiveAt = last.Format(time.RFC3339Nano)
		}
		issue, ok := issues[sub.ID]
		view.applyIngestIssue(issue, ok)
		out = append(out, view)
	}
	return out
}

func (s *Server) subscriptionView(sub dingconfig.SubscriptionConfig) subscriptionView {
	view := subscriptionView{SubscriptionConfig: sub}
	if last := s.subscriptionLastActiveAt(sub.ID); !last.IsZero() {
		view.LastActiveAt = last.Format(time.RFC3339Nano)
	}
	if s.engine != nil && s.engine.Store() != nil {
		issue, ok := s.engine.Store().SubscriptionIngestIssue(sub.ID)
		view.applyIngestIssue(issue, ok)
	}
	return view
}

func (s *Server) subscriptionLastActiveAt(subID string) time.Time {
	if s.engine == nil || s.engine.Store() == nil {
		return time.Time{}
	}
	last := s.engine.Store().LastMessageTime(subID)
	for _, item := range s.engine.Store().ListInboxForSubscriptionFor(subID, InboxReadPurposeAggregate) {
		if item.ChatSession != "" {
			continue // Stand 对话不算这个对话的活动
		}
		candidate := item.UpdatedAt
		if item.SentAt != nil && item.SentAt.After(candidate) {
			candidate = *item.SentAt
		}
		for _, msg := range item.AllMessages() {
			if msg.CreateTimeUnixMilli > 0 {
				if t := time.UnixMilli(msg.CreateTimeUnixMilli); t.After(candidate) {
					candidate = t
				}
			}
		}
		if candidate.After(last) {
			last = candidate
		}
	}
	return last
}

func (s *Server) handleInbox(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	activeSubscriptions := map[string]bool{}
	for _, sub := range s.configSnapshot().Subscriptions {
		activeSubscriptions[sub.ID] = true
	}
	talkOwners := map[string]*TalkRecord{}
	for _, talk := range s.engine.Store().Talks() {
		talkOwners[talk.ID] = talk
	}
	subscriptionID := strings.TrimSpace(r.URL.Query().Get("subscription_id"))
	includeSystem := r.URL.Query().Get("include_system") == "1" || r.URL.Query().Get("include_system") == "true"
	visible := func(id, subID, talkID string, generation uint64) bool {
		if subscriptionID != "" && subID != subscriptionID || !includeSystem && isMemoryRunItemID(id) {
			return false
		}
		if talkID != "" {
			return talkOwnsInboxItem(talkOwners[talkID], &InboxItem{ID: id, SubscriptionID: subID, TalkID: talkID, TalkGeneration: generation})
		}
		if activeSubscriptions[subID] {
			return true
		}
		// Stand 对话的范围不在 config.yaml 里，完整列表仍按 chat_session 单独归类。
		_, isChat := standChatScopeStand(subID)
		return isChat
	}
	if r.URL.Query().Get("view") == "activity" {
		return s.engine.Store().listInboxActivity(r.Context(), visible, r.URL.Query().Get("sort") == "asc")
	}
	timeline := r.URL.Query().Get("view") == "timeline"
	if q := r.URL.Query(); timeline && q.Has("limit") {
		limit, err := strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 200 || subscriptionID == "" || q.Get("sort") == "asc" {
			return nil, httpError{status: http.StatusBadRequest, msg: "timeline requires subscription_id, descending order and limit between 1 and 200"}
		}
		page, err := s.engine.Store().inboxTimelinePage(r.Context(), subscriptionID, q.Get("before"), q.Get("focus"), limit, visible)
		if err != nil {
			return nil, err
		}
		for i, item := range page.Items {
			page.Items[i] = s.engine.timelineItem(item)
		}
		return page, nil
	}
	// When a subscription filter is present, copy and sort only that
	// subscription's items instead of the entire global inbox. The merged
	// variants include terminal rounds evicted from memory (issue #688576)
	// by reading them back from the SQLite archive.
	items, err := s.engine.Store().listInboxMergedContext(r.Context(), subscriptionID, InboxReadPurposeUIList)
	if err != nil {
		return nil, err
	}
	filtered := make([]*InboxItem, 0, len(items))
	for _, item := range items {
		if !visible(item.ID, item.SubscriptionID, item.TalkID, item.TalkGeneration) {
			continue
		}
		if timeline {
			filtered = append(filtered, s.engine.timelineItem(item))
		} else {
			filtered = append(filtered, s.engine.markSelfInboxItem(item))
		}
	}
	if r.URL.Query().Get("sort") == "asc" {
		sort.Slice(filtered, func(i, j int) bool {
			return filtered[i].CreatedAt.Before(filtered[j].CreatedAt)
		})
	}
	return filtered, nil
}

func isMemoryRunItemID(id string) bool {
	return strings.HasPrefix(id, "memory-init-") || strings.HasPrefix(id, "memory-dream-")
}

func (s *Server) handleInboxByID(w http.ResponseWriter, r *http.Request) (any, error) {
	id, rest := splitAPIPath(r.URL.Path, "/api/inbox/")
	// Every Inbox POST is an account-owner control mutation. Authorize before
	// looking up an item or decoding a body so an ordinary Proxy cannot use
	// response differences as a control-plane oracle, much less approve, edit,
	// reconcile, resend, or dismiss work in another subscription.
	if r.Method == http.MethodPost {
		if err := s.checkManagement(r, checkpoint.OpRoundControl); err != nil {
			return nil, err
		}
	}

	if id == "dismiss-all" && rest == "" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		n := s.engine.DismissAllContext(r.Context(), "")
		return map[string]any{"dismissed": n}, nil
	}

	if id == "blocked" && rest == "" {
		if r.Method != http.MethodGet {
			return nil, methodNotAllowed()
		}
		return s.engine.BlockedInboxItems(time.Now()), nil
	}

	if id == "batch-retry" && rest == "" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		ids, err := decodeBatchInboxIDs(r)
		if err != nil {
			return nil, err
		}
		ctx, cancel := operationContext()
		defer cancel()
		results := make([]BatchActionResult, 0, len(ids))
		retried := 0
		for _, itemID := range ids {
			if retryErr := s.engine.RetryActionPlan(ctx, itemID); retryErr != nil {
				results = append(results, BatchActionResult{ID: itemID, Reason: retryErr.Error()})
				continue
			}
			retried++
			results = append(results, BatchActionResult{ID: itemID, OK: true})
		}
		return map[string]any{"retried": retried, "results": results}, nil
	}

	if id == "batch-dismiss" && rest == "" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		ids, err := decodeBatchInboxIDs(r)
		if err != nil {
			return nil, err
		}
		results := s.engine.DismissInboxItems(r.Context(), ids)
		dismissed := 0
		for _, result := range results {
			if result.OK {
				dismissed++
			}
		}
		return map[string]any{"dismissed": dismissed, "results": results}, nil
	}

	item := s.engine.Store().Item(id)
	if item == nil {
		return nil, httpError{status: http.StatusNotFound, msg: "inbox item not found"}
	}
	if rest == "" {
		if r.Method != http.MethodGet {
			return nil, methodNotAllowed()
		}
		return s.engine.markSelfInboxItem(item), nil
	}
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	switch rest {
	case "steer":
		if err := s.checkManagement(r, checkpoint.OpRoundSteer); err != nil {
			return nil, err
		}
		var body struct {
			TargetID string `json:"target_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		if err := s.engine.SteerQueuedConsoleInstruction(id, body.TargetID); err != nil {
			if errors.Is(err, errQueuedInstructionChanged) {
				return nil, httpError{status: http.StatusConflict, msg: err.Error()}
			}
			return nil, err
		}
		return map[string]string{"status": "ok"}, nil
	case "instruction":
		if err := s.checkManagement(r, checkpoint.OpRoundInstruction); err != nil {
			return nil, err
		}
		var body struct {
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		ctx, cancel := operationContext()
		defer cancel()
		return map[string]string{"status": "ok"}, s.engine.AddInstruction(ctx, id, body.Content)
	case "approve":
		// 异常提醒转为草稿后，批准与直接回复都只允许本人操作。
		if item.scriptAlert() {
			if err := s.checkManagement(r, checkpoint.OpRoundReply); err != nil {
				return nil, err
			}
		}
		var body struct {
			PlanID string `json:"plan_id"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, err
			}
		}
		ctx, cancel := operationContext()
		defer cancel()
		return map[string]string{"status": "ok"}, s.engine.ApproveExpected(ctx, id, body.PlanID)
	case "reply":
		if err := s.checkManagement(r, checkpoint.OpRoundReply); err != nil {
			return nil, err
		}
		var body struct {
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		ctx, cancel := operationContext()
		defer cancel()
		return map[string]string{"status": "ok"}, s.engine.Reply(ctx, id, body.Content)
	case "interrupt":
		return map[string]string{"status": "ok"}, s.engine.InterruptItem(id)
	case "ignore":
		return map[string]string{"status": "ok"}, s.engine.IgnoreContext(r.Context(), id)
	case "action-plan/retry":
		ctx, cancel := operationContext()
		defer cancel()
		return map[string]string{"status": "ok"}, s.engine.RetryActionPlan(ctx, id)
	case "action-plan/reply":
		var body struct {
			PlanID   string `json:"plan_id"`
			ActionID string `json:"action_id"`
			Content  string `json:"content"`
		}
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid action plan reply edit: " + err.Error()}
		}
		if decoder.Decode(&struct{}{}) != io.EOF {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid action plan reply edit: trailing JSON value"}
		}
		if strings.TrimSpace(body.PlanID) == "" || strings.TrimSpace(body.ActionID) == "" || strings.TrimSpace(body.Content) == "" {
			return nil, httpError{status: http.StatusBadRequest, msg: "plan_id, action_id and content are required"}
		}
		ctx, cancel := operationContext()
		defer cancel()
		planID, err := s.engine.ReplacePendingActionPlanReply(ctx, id, body.PlanID, body.ActionID, body.Content)
		if err != nil {
			return nil, httpError{status: http.StatusConflict, msg: err.Error()}
		}
		return map[string]string{"status": "updated", "plan_id": planID}, nil
	case "action-plan/reconcile":
		var body struct {
			Executed *bool `json:"executed"`
		}
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil {
			return nil, err
		}
		if decoder.Decode(&struct{}{}) != io.EOF {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid action plan reconciliation: trailing JSON value"}
		}
		if body.Executed == nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "executed is required"}
		}
		ctx, cancel := operationContext()
		defer cancel()
		return map[string]string{"status": "ok"}, s.engine.ReconcileActionPlan(ctx, id, *body.Executed)
	case "recall":
		var body struct {
			PlanID   string `json:"plan_id"`
			ActionID string `json:"action_id"`
		}
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid recall request: " + err.Error()}
		}
		ctx, cancel := operationContext()
		defer cancel()
		recallItem, err := s.engine.RecallSentAction(ctx, RecallTargetRequest{ItemID: id, PlanID: body.PlanID, ActionID: body.ActionID})
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": "recalled", "item": recallItem}, nil
	case "reprocess":
		if item.SteeredTo != "" {
			return nil, httpError{status: http.StatusConflict, msg: "这条消息已用于引导，请在当前轮次继续"}
		}
		sub, ok := s.engine.subscriptionForItem(item)
		if !ok {
			return nil, httpError{status: http.StatusNotFound, msg: "subscription not found"}
		}
		// 重跑语义 = 从用户原始消息重新执行：清零投递游标，
		// 避免"上一轮已投递但未回复"导致 prompt 为空而空转。
		s.engine.ResetDeliveryCursors(id)
		go func() {
			if err := s.engine.ProcessInbox(context.Background(), sub, id); err != nil {
				slog.Error("reprocess failed", "id", id, "error", err)
			}
		}()
		return map[string]string{"status": "queued"}, nil
	case "convert-to-draft":
		return map[string]string{"status": "ok"}, s.engine.ConvertToDraft(id)
	default:
		return nil, httpError{status: http.StatusNotFound, msg: "not found"}
	}
}

func (s *Server) subscriptionMessages(ctx context.Context, sub dingconfig.SubscriptionConfig, r *http.Request) (any, error) {
	// Web projections include pending rounds and attachment metadata, and are
	// not the restricted history tool used by an Agent.
	if !s.historyOwner(r, false) {
		return nil, errHistoryDenied
	}
	localOnly := r.URL.Query().Get("local_only") == "true"
	snapshot, err := s.timelineSnapshot(sub, strings.TrimSpace(r.URL.Query().Get("before")), localOnly)
	if err != nil {
		return nil, timelineError(err)
	}
	var syncIssue *DWSAvailabilityIssue
	if !localOnly && snapshot.pivot.stream == 0 {
		syncIssue = s.engine.EnsureSync(ctx, sub)
	}

	limit := 80
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	messages, next, err := s.engine.store.timelineRows(ctx, snapshot, limit)
	if err != nil {
		return nil, timelineError(err)
	}
	before := snapshot.before
	hasMore := len(messages) > 0 && (snapshot.pivot.stream != 0 || before == 0 || len(messages) >= limit)
	pcfg := s.configSnapshot().Platforms["dingtalkdws"]
	adapter := dingtalkdws.New(pcfg.Options)
	if !localOnly {
		if err := s.engine.prepareTimelineMedia(ctx, sub, adapter, messages, &next.bounds[0]); err != nil {
			return nil, timelineError(err)
		}
	}
	cutoff := s.engine.Store().SubscriptionCleanupCutoff(sub.ID)
	if !cutoff.IsZero() && before > 0 && before <= cutoff.UnixMilli()+1 {
		hasMore = false
	}
	if !localOnly && snapshot.pivot.stream == 0 && before > 0 && len(messages) < limit && (cutoff.IsZero() || before > cutoff.UnixMilli()+1) {
		end := time.UnixMilli(before)
		start := end.Add(-30 * 24 * time.Hour)
		if !cutoff.IsZero() && !start.After(cutoff) {
			start = time.UnixMilli(cutoff.UnixMilli() + 1)
		}
		msgs, err := adapter.History(ctx, sub.Source, start, end, limit)
		if err != nil {
			syncIssue = classifyDWSAvailabilityError(err)
			hasMore = true
		} else if len(msgs) > 0 {
			s.engine.prepareMessagesAttachments(ctx, sub, adapter, msgs)
			if err := s.engine.withCurrentArchive(sub, func() error { _, e := s.engine.Store().AppendMessagesPersisted(sub.ID, msgs); return e }); err != nil {
				return nil, timelineError(err)
			}
			messages, next, err = s.engine.store.timelineRows(ctx, snapshot, limit)
			if err != nil {
				return nil, timelineError(err)
			}
			hasMore = len(messages) >= limit
		} else {
			hasMore = false
		}
	}
	if messages == nil {
		messages = []platformapi.Message{}
	}
	s.engine.markSelfMessages(messages)

	pending := make([]*InboxItem, 0)
	// The paged timeline already includes every open round on its first page.
	if r.URL.Query().Get("view") != "timeline" {
		for _, item := range s.engine.Store().ListInboxForSubscriptionFor(sub.ID, InboxReadPurposeUIList) {
			if item.ChatSession != "" {
				continue // Stand 对话的轮次记在「我自己」名下，但不属于它的时间线
			}
			if item.Status == StatusSent || item.Status == StatusIgnored {
				continue
			}
			pending = append(pending, s.engine.markSelfInboxItem(item))
		}
	}
	resp := map[string]any{
		"messages":    messages,
		"pending":     pending,
		"has_more":    hasMore,
		"next_before": nextMessagesBefore(messages),
		"archive":     s.engine.store.archiveInfo(sub.ID),
	}
	if err := s.engine.withCurrentArchive(sub, func() error { return nil }); err != nil {
		return nil, timelineError(err)
	}
	if localOnly {
		resp["has_more"] = next.pivot.stream != 0
	}
	if next.pivot.stream != 0 {
		resp["next_cursor"] = "page:" + s.historyPages.put(next)
	}
	if syncIssue != nil {
		resp["sync_error"] = syncIssue
	}
	return resp, nil
}

func parseMessageBefore(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", raw, time.Local); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("invalid before %q", raw)
}

func nextMessagesBefore(messages []platformapi.Message) string {
	if len(messages) == 0 {
		return ""
	}
	oldest := messages[0]
	if oldest.CreateTimeUnixMilli > 0 {
		return time.UnixMilli(oldest.CreateTimeUnixMilli).Format(time.RFC3339Nano)
	}
	if raw := strings.TrimSpace(oldest.CreateTime); raw != "" {
		if t, err := parseMessageBefore(raw); err == nil {
			return t.Format(time.RFC3339Nano)
		}
		return raw
	}
	return ""
}

func (s *Server) handleNotify(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		Title string `json:"title"`
		Body  string `json:"body"`
		Tag   string `json:"tag"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	if body.Title == "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "title is required"}
	}
	// 通知关闭时静默跳过广播，但对调用方（Agent）返回成功——避免 Agent 因通知关闭而报错。
	notifications := s.configSnapshot().Notifications
	if notifications.Enabled && notifications.AgentNotify {
		s.Broadcast("browser_notification", map[string]string{
			"title": body.Title,
			"body":  body.Body,
			"tag":   body.Tag,
		})
	}
	return map[string]string{"status": "notified"}, nil
}

func (s *Server) handleInternalReply(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		ItemID      string      `json:"item_id"`
		Content     string      `json:"content"`
		ReviewBasis ReviewBasis `json:"review_basis,omitempty"`
		ForceDraft  string      `json:"force_draft"`
		AtSender    bool        `json:"at_sender"`
		Quote       bool        `json:"quote"`
		MessageID   string      `json:"message_id"`
		Continue    bool        `json:"continue_turn"`
		Revision    int64       `json:"revision"`
		Implicit    bool        `json:"implicit_turn,omitempty"`
		AtOpenIDs   []string    `json:"at_open_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid reply: " + err.Error()}
	}
	ctx, cancel := operationContext()
	defer cancel()
	if body.Implicit {
		ctx = withStaleToolResultAudit(ctx)
		ctx = withProxyTurnCapability(ctx, r.Header.Get(ProxyTurnCapabilityHeader))
	}
	forceDraft := body.ForceDraft == "true"
	status, err := s.engine.InternalTurnReplyAtRevision(ctx, body.ItemID, body.Content, forceDraft, body.AtSender, body.AtOpenIDs, body.Quote, body.MessageID, body.Continue, body.Revision, body.ReviewBasis)
	if err != nil {
		return nil, err
	}
	return map[string]string{"status": status}, nil
}

func (s *Server) handleInternalAct(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var submission ActionPlanSubmission
	if err := decoder.Decode(&submission); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid action plan: " + err.Error()}
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid action plan: trailing JSON value"}
	}
	if strings.TrimSpace(submission.ItemID) == "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "item_id is required"}
	}
	ctx, cancel := operationContext()
	defer cancel()
	if submission.ImplicitTurn {
		ctx = withStaleToolResultAudit(ctx)
		ctx = withProxyTurnCapability(ctx, r.Header.Get(ProxyTurnCapabilityHeader))
	}
	authorization := ActionPlanAuthorization{}
	if s.engine.store.Item(submission.ItemID) != nil {
		authorization.ReplaceContinuedPlan = true
	}
	return s.engine.SubmitActionPlan(ctx, submission.ItemID, submission.ActionPlanRequest, authorization)
}

func (s *Server) handleInternalRecallList(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		ItemID       string `json:"item_id"`
		ImplicitTurn bool   `json:"implicit_turn,omitempty"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid recall list request: " + err.Error()}
	}
	item := s.engine.Store().Item(strings.TrimSpace(body.ItemID))
	if item == nil {
		return nil, httpError{status: http.StatusNotFound, msg: "inbox item not found"}
	}
	return map[string]any{"actions": s.engine.RecallableActions(item.SubscriptionID)}, nil
}

func (s *Server) handleInternalTodoList(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		ItemID string `json:"item_id"`
		Done   *bool  `json:"done,omitempty"`
		Page   int    `json:"page"`
		Size   int    `json:"size"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid todo list request: " + err.Error()}
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid todo list request: trailing JSON value"}
	}
	ctx, cancel := operationContext()
	defer cancel()
	items, err := s.engine.ListTodosForItem(ctx, body.ItemID, body.Done, body.Page, body.Size)
	if err != nil {
		return nil, err
	}
	return map[string]any{"status": "ok", "items": items}, nil
}

func (s *Server) handleInternalTodoGet(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		ItemID string `json:"item_id"`
		TaskID string `json:"task_id"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid todo get request: " + err.Error()}
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid todo get request: trailing JSON value"}
	}
	if strings.TrimSpace(body.TaskID) == "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "task_id is required"}
	}
	ctx, cancel := operationContext()
	defer cancel()
	item, err := s.engine.GetTodoForItem(ctx, body.ItemID, body.TaskID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"status": "ok", "item": item}, nil
}

func (s *Server) handleInternalReact(w http.ResponseWriter, r *http.Request) (any, error) {
	return s.handleInternalEmoji(r, false)
}

func (s *Server) handleInternalUnreact(w http.ResponseWriter, r *http.Request) (any, error) {
	return s.handleInternalEmoji(r, true)
}

func (s *Server) handleInternalReactText(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		ItemID    string `json:"item_id"`
		MessageID string `json:"message_id"`
		Text      string `json:"text"`
		Revision  int64  `json:"revision,omitempty"`
		Implicit  bool   `json:"implicit_turn,omitempty"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return nil, err
	}
	ctx, cancel := operationContext()
	defer cancel()
	if body.Implicit {
		ctx = withStaleToolResultAudit(ctx)
		ctx = withProxyTurnCapability(ctx, r.Header.Get(ProxyTurnCapabilityHeader))
	}
	status, err := s.engine.InternalReactTextAtMessageRevision(ctx, body.ItemID, body.MessageID, body.Text, body.Revision)
	if err != nil {
		return nil, err
	}
	return map[string]string{"status": status}, nil
}

func (s *Server) handleInternalEmoji(r *http.Request, remove bool) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		ItemID    string `json:"item_id"`
		MessageID string `json:"message_id,omitempty"`
		Emoji     string `json:"emoji"`
		Revision  int64  `json:"revision,omitempty"`
		Implicit  bool   `json:"implicit_turn,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	ctx, cancel := operationContext()
	defer cancel()
	if body.Implicit {
		ctx = withStaleToolResultAudit(ctx)
		ctx = withProxyTurnCapability(ctx, r.Header.Get(ProxyTurnCapabilityHeader))
	}
	status, err := s.engine.InternalReactAtMessageRevision(ctx, body.ItemID, body.MessageID, body.Emoji, remove, body.Revision)
	if err != nil {
		return nil, err
	}
	return map[string]string{"status": status}, nil
}

func (s *Server) handleInternalExecute(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		ItemID string `json:"item_id"`
		Task   string `json:"task"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	// InternalExecute 异步派发 execution agent，立即返回；
	// 不绑定 HTTP 请求的 context，goroutine 自行管理超时。
	_, err := s.engine.InternalExecute(context.Background(), body.ItemID, body.Task)
	if err != nil {
		return nil, err
	}
	return map[string]string{"status": "executing"}, nil
}

func (s *Server) handleInternalExecuteResolve(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		ItemID              string `json:"item_id"`
		ProxySubscriptionID string `json:"proxy_subscription_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	itemID := strings.TrimSpace(body.ItemID)
	var err error
	if strings.TrimSpace(body.ProxySubscriptionID) != "" {
		turn, resolveErr := s.engine.ResolveProxyTurnContext(body.ProxySubscriptionID)
		err = resolveErr
		if resolveErr == nil {
			if itemID != "" && itemID != turn.ItemID {
				err = fmt.Errorf("turn_context_mismatch")
			} else {
				itemID = turn.ItemID
			}
		}
	} else {
		itemID, err = s.engine.ResolveExternalExecuteItem(itemID, "")
	}
	if err != nil {
		return nil, err
	}
	return map[string]string{"item_id": itemID}, nil
}

func (s *Server) handleInternalProxyContext(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		ProxySubscriptionID string `json:"proxy_subscription_id"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return nil, err
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid proxy context request: trailing JSON value"}
	}
	turn, err := s.engine.ResolveProxyTurnContext(body.ProxySubscriptionID)
	if err != nil {
		return nil, err
	}
	if capability := strings.TrimSpace(r.Header.Get(ProxyTurnCapabilityHeader)); capability == "" || capability != turn.Capability {
		return nil, errors.New("stale_turn")
	}
	return turn, nil
}

func (s *Server) handleInternalExecuteStart(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		ItemID              string `json:"item_id"`
		ProxySubscriptionID string `json:"proxy_subscription_id"`
		Task                string `json:"task"`
		Revision            int64  `json:"revision"`
		New                 bool   `json:"new"`
		Agent               string `json:"agent"`
		SessionID           string `json:"session_id"`
		ExternalSessionID   string `json:"external_session_id"`
		Name                string `json:"name"`
		ForkSessionID       string `json:"fork_session_id"`
		Ephemeral           bool   `json:"ephemeral"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	modeCount := 0
	if body.Ephemeral {
		modeCount++
	}
	if body.ForkSessionID != "" {
		modeCount++
	}
	if body.SessionID != "" {
		modeCount++
	}
	if body.ExternalSessionID != "" {
		modeCount++
	}
	if body.New {
		modeCount++
	}
	if modeCount > 1 {
		return nil, httpError{status: http.StatusBadRequest, msg: "--id, --external, --new, --fork, and --ephemeral are mutually exclusive"}
	}
	mode := ExecutionStartAuto
	switch {
	case body.Ephemeral:
		mode = ExecutionStartEphemeral
	case body.ForkSessionID != "":
		mode = ExecutionStartFork
	case body.SessionID != "":
		mode = ExecutionStartExisting
	case body.ExternalSessionID != "":
		mode = ExecutionStartExternal
	case body.New:
		mode = ExecutionStartNew
	}
	itemID := strings.TrimSpace(body.ItemID)
	expectedRevision := body.Revision
	implicitTurn := strings.TrimSpace(body.ProxySubscriptionID) != ""
	if implicitTurn {
		turn, err := s.engine.ResolveProxyTurnContext(body.ProxySubscriptionID)
		if err != nil {
			return nil, err
		}
		if itemID != "" && itemID != turn.ItemID {
			return nil, fmt.Errorf("turn_context_mismatch")
		}
		itemID = turn.ItemID
		expectedRevision = turn.Revision
	} else {
		var err error
		itemID, err = s.engine.ResolveExternalExecuteItem(itemID, "")
		if err != nil {
			return nil, err
		}
	}
	return s.engine.BeginExternalExecuteContext(r.Context(), itemID, body.Task, ExecutionStartOptions{
		Mode:              mode,
		ExpectedRevision:  expectedRevision,
		TurnCapability:    r.Header.Get(ProxyTurnCapabilityHeader),
		ImplicitTurn:      implicitTurn,
		SessionID:         body.SessionID,
		ExternalSessionID: body.ExternalSessionID,
		Name:              body.Name,
		ForkSessionID:     body.ForkSessionID,
		Ephemeral:         body.Ephemeral,
		Agent:             body.Agent,
	})
}

func (s *Server) handleInternalExecuteEvent(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		ItemID                 string             `json:"item_id"`
		Event                  agentruntime.Event `json:"event"`
		Workspace              string             `json:"workspace"`
		SessionID              string             `json:"session_id"`
		Name                   string             `json:"name"`
		AgentWorkDir           string             `json:"agent_work_dir"`
		Ephemeral              bool               `json:"ephemeral"`
		ExecID                 string             `json:"exec_id"`
		PromptDeliveryContract string             `json:"prompt_delivery_contract"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	if err := s.engine.RecordExternalExecuteEvent(body.ItemID, body.Event, ExternalExecuteCompleteOptions{
		Workspace:              body.Workspace,
		SessionID:              body.SessionID,
		Name:                   body.Name,
		AgentWorkDir:           body.AgentWorkDir,
		Ephemeral:              body.Ephemeral,
		ExecID:                 body.ExecID,
		PromptDeliveryContract: body.PromptDeliveryContract,
	}); err != nil {
		return nil, err
	}
	if body.Event.Type == agentruntime.EventUsage {
		return map[string]string{"status": "ok"}, nil
	}
	if item := s.engine.Store().Item(body.ItemID); item != nil && item.UserInterrupted {
		return map[string]string{"status": "interrupted"}, nil
	}
	return map[string]string{"status": "ok"}, nil
}

func (s *Server) handleInternalExecuteProgress(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body ExternalExecuteProgressRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return nil, err
	}
	return s.engine.RecordExternalExecuteProgress(body)
}

func (s *Server) handleInternalExecuteProcess(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		ItemID       string    `json:"item_id"`
		ExecID       string    `json:"exec_id"`
		PID          int       `json:"pid"`
		Action       string    `json:"action"`
		DeadlineAt   time.Time `json:"deadline_at"`
		Workspace    string    `json:"workspace"`
		SessionID    string    `json:"session_id"`
		Name         string    `json:"name"`
		AgentWorkDir string    `json:"agent_work_dir"`
		Ephemeral    bool      `json:"ephemeral"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	switch body.Action {
	case "", "register":
		if s.engine.ExternalExecuteFinished(body.ItemID, body.ExecID) {
			return map[string]string{"status": "already_finished"}, nil
		}
		if err := s.engine.RegisterExternalExecuteProcess(body.ItemID, body.PID, ExternalExecuteProcessOptions{
			ExecID: body.ExecID, DeadlineAt: body.DeadlineAt,
			Complete: ExternalExecuteCompleteOptions{
				Workspace: body.Workspace, SessionID: body.SessionID, Name: body.Name,
				AgentWorkDir: body.AgentWorkDir, Ephemeral: body.Ephemeral,
			},
		}); errors.Is(err, errExternalExecuteFinished) {
			return map[string]string{"status": "already_finished"}, nil
		} else if err != nil {
			return nil, err
		}
	case "clear":
		s.engine.ClearExternalExecuteProcess(body.ItemID, body.ExecID)
	default:
		return nil, fmt.Errorf("unknown execute process action %q", body.Action)
	}
	return map[string]string{"status": "ok"}, nil
}

func (s *Server) handleInternalExecuteResult(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		TokenUsage             json.RawMessage `json:"token_usage"`
		ItemID                 string          `json:"item_id"`
		ExecID                 string          `json:"exec_id"`
		Result                 string          `json:"result"`
		Error                  string          `json:"error"`
		Workspace              string          `json:"workspace"`
		SessionID              string          `json:"session_id"`
		Name                   string          `json:"name"`
		AgentWorkDir           string          `json:"agent_work_dir"`
		EphemeralRaw           any             `json:"ephemeral"`
		AgentSessionID         string          `json:"agent_session_id"`
		PromptDeliveryContract string          `json:"prompt_delivery_contract"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	var usage *agentruntime.TokenUsageSnapshot
	if len(body.TokenUsage) > 0 && len(body.TokenUsage) <= 8192 {
		if err := json.Unmarshal(body.TokenUsage, &usage); err != nil {
			usage = nil
			slog.Warn("ignore malformed execution usage", "component", "usage", "event", "invalid_terminal_snapshot")
		}
	}
	ephemeral := false
	switch v := body.EphemeralRaw.(type) {
	case bool:
		ephemeral = v
	case string:
		ephemeral = v == "true"
	}
	if err := s.engine.CompleteExternalExecute(body.ItemID, body.ExecID, body.Result, body.Error, ExternalExecuteCompleteOptions{
		TokenUsage:             usage,
		Workspace:              body.Workspace,
		SessionID:              body.SessionID,
		Name:                   body.Name,
		AgentWorkDir:           body.AgentWorkDir,
		Ephemeral:              ephemeral,
		AgentSessionID:         body.AgentSessionID,
		PromptDeliveryContract: body.PromptDeliveryContract,
	}); err != nil {
		return nil, err
	}
	return map[string]string{"status": "ok"}, nil
}

func (s *Server) handleInternalExecutionList(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	return map[string]any{"sessions": s.engine.ListExecutionSessionCatalog(ctx)}, nil
}

func (s *Server) handleInternalExecutionStatus(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		SessionID string `json:"session_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	rec, err := s.engine.ExecutionSessionStatus(body.SessionID)
	if err != nil {
		return nil, err
	}
	return rec, nil
}

func (s *Server) handleInternalExecutionHistory(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		SessionID string `json:"session_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	rec, err := s.engine.ExecutionSessionStatus(body.SessionID)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"session_id": rec.ID,
		"name":       rec.Name,
		"workspace":  rec.Workspace,
		"runs":       rec.Runs,
	}, nil
}

func (s *Server) handleInternalExecutionInterrupt(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		SessionID string `json:"session_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	return s.engine.InterruptExecutionSession(body.SessionID)
}

// requireLocalOwnerControl is the V1 owner-control seam for diagnostics that
// are intentionally broader than a subscription Turn projection. cc-stand's
// supported control plane is local; a remotely reachable HTTP client must not
// gain account-wide Mission visibility merely by omitting proxy context.
const (
	OwnerControlTokenHeader = "X-CC-Stand-Owner-Control"
	OwnerControlTokenEnv    = "CC_STAND_OWNER_CONTROL_TOKEN"
)

func requireLocalOwnerControl(r *http.Request, expectedToken string) error {
	if r == nil {
		return httpError{status: http.StatusForbidden, msg: "owner-local control required"}
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || !ip.IsLoopback() {
		return httpError{status: http.StatusForbidden, msg: "owner-local control required"}
	}
	provided := strings.TrimSpace(r.Header.Get(OwnerControlTokenHeader))
	expectedToken = strings.TrimSpace(expectedToken)
	if provided == "" || expectedToken == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(expectedToken)) != 1 {
		return httpError{status: http.StatusForbidden, msg: "owner control authority required"}
	}
	return nil
}

func ownerControlTokenFromEnv() (string, error) {
	token := strings.TrimSpace(os.Getenv(OwnerControlTokenEnv))
	if token == "" {
		return "", nil
	}
	if len(token) < 32 {
		return "", fmt.Errorf("%s must contain at least 32 characters", OwnerControlTokenEnv)
	}
	return token, nil
}

func (s *Server) authorizeProxyTurnView(subscriptionID, capability string) error {
	turn, err := s.engine.ResolveProxyTurnContext(strings.TrimSpace(subscriptionID))
	if err != nil {
		return err
	}
	if strings.TrimSpace(capability) == "" || capability != turn.Capability {
		return errors.New("stale_turn")
	}
	return nil
}

func decodeStrictInternalJSON(r *http.Request, target any) error {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return errors.New("trailing JSON value")
	}
	return nil
}

func decodeMissionInternalJSON(w http.ResponseWriter, r *http.Request, target any) error {
	r.Body = http.MaxBytesReader(w, r.Body, MissionInternalMaxBodyBytes)
	return decodeStrictInternalJSON(r, target)
}

func (s *Server) handleInternalIgnore(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		ItemID   string `json:"item_id"`
		Reason   string `json:"reason"`
		Revision int64  `json:"revision"`
		Implicit bool   `json:"implicit_turn,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	ctx := r.Context()
	if body.Implicit {
		ctx = withStaleToolResultAudit(ctx)
		ctx = withProxyTurnCapability(ctx, r.Header.Get(ProxyTurnCapabilityHeader))
	}
	if err := s.engine.InternalTurnIgnoreContext(ctx, body.ItemID, body.Reason, body.Revision); err != nil {
		return nil, err
	}
	status := "ignored"
	if item := s.engine.store.Item(body.ItemID); item != nil && item.Status == StatusSent {
		status = "sent"
	}
	return map[string]string{"status": status}, nil
}

func (s *Server) handleInternalRichList(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		ItemID       string `json:"item_id"`
		Format       string `json:"format"`
		ImplicitTurn bool   `json:"implicit_turn,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	if strings.TrimSpace(body.ItemID) == "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "item_id is required"}
	}
	var handles []RichHandle
	var err error
	if body.ImplicitTurn {
		handles, err = s.engine.RichListImplicit(body.ItemID)
	} else {
		handles, err = s.engine.RichList(body.ItemID)
	}
	if err != nil {
		return nil, err
	}
	if body.Format == "json" {
		return map[string]any{"status": "ok", "items": handles}, nil
	}
	return map[string]string{"content": renderRichListText(handles)}, nil
}

func (s *Server) handleInternalRichRead(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		Platform       string `json:"platform"`
		Account        string `json:"account"`
		ItemID         string `json:"item_id"`
		Handle         string `json:"handle"`
		SubscriptionID string `json:"subscription_id"`
		MessageID      string `json:"message_id"`
		RefID          string `json:"ref_id"`
		MinutesID      string `json:"minutes_id"`
		DocNode        string `json:"doc_node"`
		Format         string `json:"format"`
		Refresh        bool   `json:"refresh"`
		Full           bool   `json:"full"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	instance, source, scopeErr := s.richRequestScope(r, body.Platform, body.Account)
	if scopeErr != nil {
		return nil, scopeErr
	}
	opts := RichReadOptions{Refresh: body.Refresh, Full: body.Full, Platform: instance, Source: source}
	ctx, cancel := operationContext()
	defer cancel()
	itemMode := strings.TrimSpace(body.ItemID) != "" || strings.TrimSpace(body.Handle) != ""
	messageMode := strings.TrimSpace(body.SubscriptionID) != "" || strings.TrimSpace(body.MessageID) != "" || strings.TrimSpace(body.RefID) != ""
	minutesMode := strings.TrimSpace(body.MinutesID) != ""
	docMode := strings.TrimSpace(body.DocNode) != ""
	modeCount := 0
	for _, selected := range []bool{itemMode, messageMode, minutesMode, docMode} {
		if selected {
			modeCount++
		}
	}
	if modeCount != 1 {
		return nil, httpError{status: http.StatusBadRequest, msg: "exactly one rich locator is required: item, history message, minutes_id, or doc_node"}
	}
	var res *RichReadResult
	var err error
	switch {
	case itemMode:
		if strings.TrimSpace(body.ItemID) == "" || strings.TrimSpace(body.Handle) == "" {
			return nil, httpError{status: http.StatusBadRequest, msg: "item_id and handle are required together"}
		}
		res, err = s.engine.RichReadItem(ctx, body.ItemID, body.Handle, opts)
	case messageMode:
		if strings.TrimSpace(body.SubscriptionID) == "" || strings.TrimSpace(body.MessageID) == "" || strings.TrimSpace(body.RefID) == "" {
			return nil, httpError{status: http.StatusBadRequest, msg: "subscription_id, message_id, and ref_id are required together"}
		}
		res, err = s.engine.RichReadMessage(ctx, body.SubscriptionID, body.MessageID, body.RefID, opts)
	case minutesMode:
		res, err = s.engine.RichReadDirect(ctx, platformapi.RichRef{Kind: "minutes", MinutesID: strings.TrimSpace(body.MinutesID)}, opts)
	case docMode:
		res, err = s.engine.RichReadDirect(ctx, platformapi.RichRef{Kind: "doc", NodeID: strings.TrimSpace(body.DocNode)}, opts)
	}
	if err != nil {
		return nil, err
	}
	if body.Format == "json" {
		return res, nil
	}
	return map[string]string{"content": renderRichReadText(res)}, nil
}

func (s *Server) handleInternalRichSearch(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		Platform string `json:"platform"`
		Account  string `json:"account"`
		Kind     string `json:"kind"`
		Query    string `json:"query"`
		Limit    int    `json:"limit"`
		Format   string `json:"format"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	if body.Kind != "doc" && body.Kind != "minutes" {
		return nil, httpError{status: http.StatusBadRequest, msg: "kind must be doc or minutes"}
	}
	if strings.TrimSpace(body.Query) == "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "query is required"}
	}
	if body.Limit <= 0 || body.Limit > 50 {
		body.Limit = 10
	}
	ctx, cancel := operationContext()
	defer cancel()
	instance, source, err := s.richRequestScope(r, body.Platform, body.Account)
	if err != nil {
		return nil, err
	}
	results, err := s.engine.RichSearchFor(ctx, instance, source, body.Kind, body.Query, body.Limit)
	if err != nil {
		return nil, err
	}
	if body.Format == "json" {
		return map[string]any{"status": "ok", "items": results}, nil
	}
	var sb strings.Builder
	if len(results) == 0 {
		sb.WriteString("（无候选）\n")
	} else {
		for i, r := range results {
			sb.WriteString(fmt.Sprintf("%d. kind=%s", i+1, r.Kind))
			if r.Title != "" {
				sb.WriteString(" title=" + strconv.Quote(r.Title))
			}
			if r.NodeID != "" {
				sb.WriteString(" node_id=" + r.NodeID)
			}
			if r.MinutesID != "" {
				sb.WriteString(" minutes_id=" + r.MinutesID)
			}
			if r.URL != "" {
				sb.WriteString(" url=" + r.URL)
			}
			sb.WriteString("\n")
		}
	}
	return map[string]string{"content": sb.String()}, nil
}

// ── AGENTS.md + memory/ 文件管理 API ──

func (s *Server) proxyDir(subID string) string {
	return ProxyWorkDir(s.configSnapshot().Runtime.DataDir, subID)
}

func (s *Server) proxyRuntimeWorkDir(subID string) string {
	for _, sub := range s.configSnapshot().Subscriptions {
		if sub.ID != subID {
			continue
		}
		if workDir := strings.TrimSpace(sub.Proxy.WorkDir); workDir != "" {
			return dingconfig.ExpandPath(workDir)
		}
		break
	}
	return s.proxyDir(subID)
}

func (s *Server) handleAgentsMD(w http.ResponseWriter, r *http.Request, subID string) (any, error) {
	path := filepath.Join(s.proxyDir(subID), "AGENTS.md")
	switch r.Method {
	case http.MethodGet:
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			return map[string]string{"content": ""}, nil
		}
		if err != nil {
			return nil, err
		}
		return map[string]string{"content": string(data)}, nil
	case http.MethodPut:
		var body struct {
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		dir := s.proxyDir(subID)
		_ = os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(path, []byte(body.Content), 0o644); err != nil {
			return nil, err
		}
		return map[string]string{"status": "saved"}, nil
	default:
		return nil, methodNotAllowed()
	}
}

func (s *Server) handleMemory(w http.ResponseWriter, r *http.Request, subID, rest string) (any, error) {
	memDir := filepath.Join(s.proxyDir(subID), "memory")

	// GET /api/subscriptions/:id/memory — 列出文件
	if rest == "" || rest == "/" {
		if r.Method != http.MethodGet {
			return nil, methodNotAllowed()
		}
		entries, err := os.ReadDir(memDir)
		if os.IsNotExist(err) {
			return []any{}, nil
		}
		if err != nil {
			return nil, err
		}
		files := make([]map[string]any, 0, len(entries))
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			info, _ := e.Info()
			entry := map[string]any{"name": e.Name()}
			if info != nil {
				entry["size"] = info.Size()
				entry["modified"] = info.ModTime()
			}
			files = append(files, entry)
		}
		return files, nil
	}

	// 子路径：/api/subscriptions/:id/memory/:name
	name := strings.TrimPrefix(rest, "/")
	if name == "" || strings.Contains(name, "/") || strings.Contains(name, "..") {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid memory file name"}
	}
	path := filepath.Join(memDir, name)

	switch r.Method {
	case http.MethodGet:
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			return nil, httpError{status: http.StatusNotFound, msg: "memory file not found"}
		}
		if err != nil {
			return nil, err
		}
		return map[string]string{"name": name, "content": string(data)}, nil
	case http.MethodPut:
		var body struct {
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		_ = os.MkdirAll(memDir, 0o755)
		if err := os.WriteFile(path, []byte(body.Content), 0o644); err != nil {
			return nil, err
		}
		return map[string]string{"status": "saved"}, nil
	case http.MethodDelete:
		err := os.Remove(path)
		if os.IsNotExist(err) {
			return nil, httpError{status: http.StatusNotFound, msg: "memory file not found"}
		}
		if err != nil {
			return nil, err
		}
		return map[string]string{"status": "deleted"}, nil
	default:
		return nil, methodNotAllowed()
	}
}

func (s *Server) handleInitMemory(w http.ResponseWriter, r *http.Request, subID string) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		Since       string `json:"since"`
		EnableDream *bool  `json:"enable_dream"`
		Async       bool   `json:"async"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	var since time.Time
	if strings.TrimSpace(body.Since) != "" {
		t, err := parseAPITime(body.Since)
		if err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid since"}
		}
		since = t
	}

	if body.Async {
		go s.runInitMemoryAsync(subID, since, body.EnableDream)
		return map[string]any{
			"status":          "started",
			"subscription_id": subID,
		}, nil
	}

	ctx, cancel := operationContext()
	defer cancel()
	return s.initSubscriptionMemory(ctx, subID, since, body.EnableDream)
}

func (s *Server) initSubscriptionMemory(ctx context.Context, subID string, since time.Time, enableDream *bool) (*MemoryInitResult, error) {
	// 对话工具栏只申请回填。未明确要求修改时，不写回（可能已变化的）记忆巩固配置。
	sub, _, _ := s.engine.memorySubscriptionSnapshot(subID)
	opts := MemoryInitOptions{Since: since, EnableDream: sub.DreamEnabled}
	if enableDream != nil {
		opts.EnableDream = *enableDream
	}
	res, err := s.engine.InitMemory(ctx, subID, opts)
	if err != nil {
		return nil, err
	}
	if enableDream != nil {
		if err := s.applyDreamConfig(subID, *enableDream); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func (s *Server) runInitMemoryAsync(subID string, since time.Time, enableDream *bool) {
	ctx, cancel := operationContext()
	defer cancel()
	res, err := s.initSubscriptionMemory(ctx, subID, since, enableDream)
	if err != nil {
		slog.Error("async init-memory failed", "subscription", subID, "err", err)
		s.Broadcast("memory_init_failed", map[string]any{
			"subscription_id": subID,
			"error":           err.Error(),
		})
		return
	}
	s.Broadcast("memory_init_complete", res)
}

func (s *Server) applyDreamConfig(subID string, enableDream bool) error {
	if _, err := s.withNarrowConfigCommit(func(cfg *dingconfig.Config) error {
		idx := subscriptionIndexByID(cfg.Subscriptions, subID)
		if idx < 0 {
			return httpError{status: http.StatusNotFound, msg: "subscription not found"}
		}
		cfg.Subscriptions = append([]dingconfig.SubscriptionConfig(nil), cfg.Subscriptions...)
		cfg.Subscriptions[idx].DreamEnabled = enableDream
		if enableDream {
			cfg.Runtime.DreamEnabled = true
		}
		return nil
	}); err != nil {
		return err
	}
	snapshot := s.configSnapshot()
	s.Broadcast("config_changed", snapshot)
	s.Broadcast("subscriptions_changed", s.subscriptionViews(snapshot.Subscriptions))
	return nil
}

func (s *Server) handleDream(w http.ResponseWriter, r *http.Request, subID string) (any, error) {
	if r.Method == http.MethodGet {
		return s.engine.DreamBackendStatus(subID)
	}
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		Date   string `json:"date"`
		DryRun bool   `json:"dry_run"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	var date time.Time
	if strings.TrimSpace(body.Date) != "" {
		t, err := time.ParseInLocation("2006-01-02", body.Date, time.Local)
		if err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid date"}
		}
		date = t
	}
	ctx, cancel := operationContext()
	defer cancel()
	return s.engine.Dream(ctx, subID, DreamOptions{Date: date, DryRun: body.DryRun})
}

func (s *Server) handleDreams(w http.ResponseWriter, r *http.Request, subID, rest string) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	if rest == "" || rest == "/" {
		return ListDreams(s.proxyDir(subID))
	}
	date := strings.TrimPrefix(rest, "/")
	out, err := ReadDream(s.proxyDir(subID), date)
	if os.IsNotExist(err) {
		return nil, httpError{status: http.StatusNotFound, msg: "dream not found"}
	}
	return out, err
}

func operationContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 15*time.Minute)
}

func parseAPITime(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid time %q", raw)
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	return s.engine.Store().Snapshot().Sessions, nil
}

func (s *Server) proxyAgentTypeForSubscription(subID string) string {
	cfg := s.configSnapshot()
	for _, sub := range cfg.Subscriptions {
		if sub.ID != subID {
			continue
		}
		if agent, ok := cfg.Agents[sub.ProxyAgent]; ok && agent.Type != "" {
			return agent.Type
		}
		break
	}
	return "claudecode"
}

func (s *Server) handleExecutionSessions(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method == http.MethodPost {
		if err := s.checkManagement(r, checkpoint.OpExecutionSessionCreate); err != nil {
			return nil, err
		}
		var body struct {
			Content        string `json:"content"`
			SubscriptionID string `json:"subscription_id"`
			Agent          string `json:"agent"`
			Name           string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		if strings.TrimSpace(body.Content) == "" || strings.TrimSpace(body.Name) == "" || strings.TrimSpace(body.Agent) == "" {
			return nil, httpError{status: http.StatusBadRequest, msg: "content, name and agent are required"}
		}
		sub, ok := s.engine.subscription(body.SubscriptionID)
		if !ok || !sub.IsEnabled() || ensureExecutionEnabled(sub) != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "choose an enabled subscription that allows execution"}
		}
		if _, err := s.engine.selectExecutionAgentConfig(sub, body.Agent, "", "", ""); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: err.Error()}
		}
		instruction := executionNewInstruction(body.Agent, body.Name, strings.TrimSpace(body.Content))
		item, err := s.engine.StartConsoleInstruction(r.Context(), body.SubscriptionID, instruction)
		if err != nil {
			return nil, err
		}
		return map[string]string{"status": "accepted", "item_id": item.ID}, nil
	}
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	return s.engine.ListExecutionSessionCatalog(ctx), nil
}

func (s *Server) handleExecutionSessionByKey(w http.ResponseWriter, r *http.Request) (any, error) {
	key, rest := splitExecutionSessionAction(r.URL.Path)
	if key == "" || rest == "" {
		return nil, httpError{status: http.StatusNotFound, msg: "unknown execution-session action"}
	}
	fullKey := key
	if rest == "new-session" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		if err := s.engine.ResetExecutionSession(fullKey); err != nil {
			return nil, err
		}
		return map[string]string{"status": "ok", "key": fullKey}, nil
	}
	if rest == "command" {
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		if err := s.checkManagement(r, checkpoint.OpExecutionSessionSend); err != nil {
			return nil, err
		}
		var body struct {
			Content        string `json:"content"`
			SubscriptionID string `json:"subscription_id"`
			Mode           string `json:"mode"`
			Name           string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		if body.SubscriptionID == "" {
			return nil, httpError{status: http.StatusBadRequest, msg: "subscription_id required"}
		}
		content := strings.TrimSpace(body.Content)
		if content == "" {
			return nil, httpError{status: http.StatusBadRequest, msg: "content required"}
		}
		_, ok := s.engine.subscription(body.SubscriptionID)
		if !ok {
			return nil, httpError{status: http.StatusNotFound, msg: "subscription not found"}
		}
		var session *ExecutionSessionInfo
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		for _, candidate := range s.engine.ListExecutionSessionCatalog(ctx) {
			if candidate.Key == fullKey {
				copy := candidate
				session = &copy
				break
			}
		}
		if session == nil {
			return nil, httpError{status: http.StatusNotFound, msg: "execution session not found"}
		}
		forkManaged := body.Mode == "fork" && session.Kind == "managed" && session.AgentSessionID != ""
		if !session.CanContinue && !forkManaged {
			return nil, httpError{status: http.StatusConflict, msg: session.BlockedReason}
		}
		if !executionContainsSubscription(session.Subscriptions, body.SubscriptionID) {
			return nil, httpError{status: http.StatusBadRequest, msg: "subscription is not associated with this execution session"}
		}
		instruction := executionContinuationInstruction(*session, content)
		if body.Mode == "fork" {
			if session.AgentSessionID == "" {
				return nil, httpError{status: http.StatusConflict, msg: "source session has no provider session id yet"}
			}
			if strings.TrimSpace(body.Name) == "" {
				return nil, httpError{status: http.StatusBadRequest, msg: "name required for fork"}
			}
			instruction = executionForkInstruction(*session, strings.TrimSpace(body.Name), content)
		} else if body.Mode != "" && body.Mode != "continue" {
			return nil, httpError{status: http.StatusBadRequest, msg: "mode must be continue or fork"}
		}
		item, err := s.engine.StartConsoleInstruction(r.Context(), body.SubscriptionID, instruction)
		if err != nil {
			return nil, err
		}
		return map[string]string{"status": "accepted", "item_id": item.ID}, nil
	}
	return nil, httpError{status: http.StatusNotFound, msg: "unknown execution-session action"}
}

// splitExecutionSessionAction parses from the action suffix instead of the
// first slash. Managed execution keys contain an absolute workdir, and net/http
// decodes %2F in URL.Path before handlers run.
func splitExecutionSessionAction(requestPath string) (key, action string) {
	trimmed := strings.TrimPrefix(requestPath, "/api/execution-sessions/")
	for _, candidate := range []string{"new-session", "command"} {
		suffix := "/" + candidate
		if strings.HasSuffix(trimmed, suffix) {
			return strings.TrimSuffix(trimmed, suffix), candidate
		}
	}
	return "", ""
}

func executionContinuationInstruction(session ExecutionSessionInfo, content string) string {
	modeFlag := "--id " + quoteExecutionCommandArg(session.SessionID)
	if session.Kind == "external" {
		modeFlag = "--external " + quoteExecutionCommandArg(session.Key)
	}
	return fmt.Sprintf(`[控制台请求继续既有 Execution]
目标类型：%s
目标 session id：%s
目标 provider session id：%s
目标名称：%s

请继续这条任务线，不要新建或切换到其他 Execution session。使用：
cc-stand execute --detach %s %s

用户指令：
%s`, session.Kind, session.SessionID, session.AgentSessionID, session.Name, modeFlag, quoteExecutionCommandArg(content), content)
}

func executionForkInstruction(session ExecutionSessionInfo, name, content string) string {
	source := session.SessionID
	if session.Kind == "external" {
		source = session.Key
	}
	return fmt.Sprintf(`[控制台请求分叉 Execution]
来源类型：%s
来源 session：%s
新会话名称：%s

请从来源 session 分叉独立的 provider 会话，在原工作目录继续；不要创建 Git worktree。使用：
cc-stand execute --detach --fork %s --name %s %s

用户指令：
%s`, session.AgentType, source, name, quoteExecutionCommandArg(source), quoteExecutionCommandArg(name), quoteExecutionCommandArg(content), content)
}

func executionNewInstruction(agent, name, content string) string {
	return fmt.Sprintf(`[控制台请求新建 Execution]
Agent 配置：%s
新会话名称：%s

请发起全新的 provider 会话，不指定模型，让配置或 Agent 默认值决定。使用：
cc-stand execute --detach --new --agent %s --name %s %s

用户指令：
%s`, agent, name, quoteExecutionCommandArg(agent), quoteExecutionCommandArg(name), quoteExecutionCommandArg(content), content)
}

func quoteExecutionCommandArg(value string) string {
	if runtime.GOOS == "windows" {
		return "'" + strings.ReplaceAll(value, "'", "''") + "'"
	}
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

func executionContainsSubscription(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func (s *Server) handlePollOnce(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	n, err := s.engine.PollOnce(r.Context())
	return map[string]any{"new_messages": n}, err
}

func (s *Server) handleStatus(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	cfg := s.configSnapshot()
	leaks := agentruntime.DefaultLeakRegistry().Snapshot()
	// Persist on read so `cc-stand doctor` can report leaks even when the
	// daemon later goes down; best-effort, diagnostics must not fail status.
	if err := PersistLeakedProcesses(cfg.Runtime.DataDir); err != nil {
		slog.Debug("persist leaked process records", "error", err)
	}
	status := map[string]any{
		"app":                "cc-stand",
		"pid":                os.Getpid(),
		"version":            s.buildInfo.Version,
		"commit":             s.buildInfo.Commit,
		"build_time":         s.buildInfo.BuildTime,
		"data_dir":           cfg.Runtime.DataDir,
		"server_addr":        s.serverAddr(),
		"config_path":        s.configPath,
		"registered_agents":  s.engine.agents().Names(),
		"agent_plugins":      s.engine.agents().List(),
		"platform_plugins":   s.engine.platformCatalog().List(),
		"platform_instances": s.engine.platformInstances(cfg),
		"leaked_processes":   leaks,
	}
	if pending := s.updatePendingStatus(); pending != nil {
		status["pending_update"] = pending
	}
	return status, nil
}

func (s *Server) serverAddr() string {
	if addr := strings.TrimSpace(s.listenAddr); addr != "" {
		return addr
	}
	return s.configSnapshot().Runtime.ServerAddr
}

func (s *Server) handleDaemonStatus(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	s.daemonMu.Lock()
	defer s.daemonMu.Unlock()
	if !s.daemonRunning {
		return map[string]any{"running": false, "pid": nil}, nil
	}
	return map[string]any{"running": true, "pid": os.Getpid()}, nil
}

func (s *Server) handleDaemonStart(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	return s.StartDaemon()
}

func (s *Server) StartDaemon() (any, error) {
	cfg := s.configSnapshot()
	logDir := filepath.Join(cfg.Runtime.DataDir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return nil, err
	}
	s.daemonMu.Lock()
	defer s.daemonMu.Unlock()
	if s.daemonRunning {
		if s.schedules != nil {
			if err := s.schedules.Start(); err != nil {
				return nil, err
			}
		}
		return map[string]any{"status": "running", "pid": os.Getpid()}, nil
	}
	// 本机无 dws 或低于门禁时落盘构建内嵌的官方 DWS。best-effort：
	// 失败不阻塞 daemon，状态页与在线升级路径照常可用。
	bundledCtx, bundledCancel := context.WithTimeout(context.Background(), time.Minute)
	if res, err := EnsureBundledDWS(bundledCtx); err != nil {
		slog.Warn("bundled DWS ensure failed", "error", err)
	} else if res.Action != "skip" {
		slog.Info("bundled DWS installed", "action", res.Action, "bin", res.Bin, "version", res.Version)
	}
	bundledCancel()
	if err := s.launchDaemonLocked(cfg.Runtime.DataDir); err != nil {
		return nil, err
	}
	s.Broadcast("schedule_status_changed", nil)
	return map[string]any{"status": "started", "pid": os.Getpid()}, nil
}

// launchDaemonLocked 登记并启动新一代 daemon，所有启动入口都走这里。
// 调用方持有 daemonMu，并已确认没有在运行。
func (s *Server) launchDaemonLocked(dataDir string) (err error) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.daemonCancel = cancel
	s.daemonDone = done
	s.daemonRunning = true
	s.daemonHealth.Store(true)
	s.daemonGen++
	daemonGen := s.daemonGen
	defer func() {
		if err != nil {
			cancel()
			s.daemonCancel = nil
			s.daemonDone = nil
			s.daemonRunning = false
			s.daemonHealth.Store(false)
		}
	}()
	pidFile := filepath.Join(dataDir, "daemon.pid")
	if err := os.WriteFile(pidFile, []byte(fmt.Sprint(os.Getpid())), 0o644); err != nil {
		return err
	}
	if s.schedules != nil {
		if err := s.schedules.Start(); err != nil {
			_ = os.Remove(pidFile)
			return err
		}
	}
	reactionLifecycle := s.engine.startTriggerReactionLifecycle(ctx)
	stopHeartbeat := s.engine.startHeartbeat(ctx)
	waitTriggers := s.startPluginTriggers(ctx)
	waitDocTriggers := s.startDocumentTriggers(ctx)

	go func() {
		defer close(done)
		s.runInProcessDaemon(ctx, daemonGen, reactionLifecycle, func() { waitDocTriggers(); waitTriggers(); stopHeartbeat() })
	}()
	return nil
}

func (s *Server) handleDaemonStop(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	if !s.stopDaemon() {
		return map[string]string{"status": "not_running"}, nil
	}
	return map[string]string{"status": "stopped"}, nil
}

const daemonStopJoinTimeout = 10 * time.Second

func (s *Server) stopDaemon() bool {
	s.daemonMu.Lock()
	cancel := s.daemonCancel
	done := s.daemonDone
	daemonGen := s.daemonGen
	if !s.daemonRunning || cancel == nil {
		s.daemonMu.Unlock()
		return false
	}
	s.daemonCancel = nil
	s.daemonRunning = false
	s.daemonHealth.Store(false)
	cancel()
	if s.schedules != nil {
		s.schedules.Stop()
	}
	_ = os.Remove(filepath.Join(s.configSnapshot().Runtime.DataDir, "daemon.pid"))
	s.daemonMu.Unlock()

	if done != nil {
		select {
		case <-done:
		case <-time.After(daemonStopJoinTimeout):
			s.cleanupCloseFailed.Store(true)
			slog.Warn("cc-stand in-process daemon did not stop within join timeout")
		}
	}
	s.daemonMu.Lock()
	if s.daemonGen == daemonGen && s.daemonDone == done {
		s.daemonDone = nil
	}
	s.daemonMu.Unlock()
	s.Broadcast("schedule_status_changed", nil)
	return true
}

func (s *Server) runInProcessDaemon(ctx context.Context, daemonGen uint64, reactionLifecycle *triggerReactionLifecycle, stopHeartbeat func()) {
	runtimeConfig := s.engine.runtimeConfigSnapshot()
	messageEvents := s.engine.startMessageEvents(ctx, runtimeConfig.DataDir)
	defer s.engine.stopMessageEvents(messageEvents)
	reaperCtx, stopReaper := context.WithCancel(ctx)
	reaperDone := make(chan struct{})
	go func() { defer close(reaperDone); s.engine.runSessionReaper(reaperCtx) }()
	defer func() { stopReaper(); <-reaperDone }()

	dataDir := runtimeConfig.DataDir
	defer s.finishDaemonGeneration(daemonGen, dataDir)
	defer s.engine.stopTriggerReactionLifecycle(reactionLifecycle)
	defer s.engine.recoverSemantic(ctx)()
	defer stopHeartbeat()
	defer s.engine.startContinuationDelivery(ctx)()
	slog.Info("cc-stand in-process daemon started", "interval", runtimeConfig.ListenInterval, "config", s.configPath)
	lastInboxEviction := time.Time{}
	for {
		pollCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		n, err := s.engine.PollOnce(pollCtx)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Error("poll failed", "error", err)
		} else if n > 0 {
			slog.Info("poll completed", "new_messages", n)
		}
		dreamCtx, dreamCancel := context.WithTimeout(ctx, 10*time.Minute)
		s.engine.RunDueDreams(dreamCtx, time.Now())
		dreamCancel()
		if now := time.Now(); now.Sub(lastInboxEviction) >= inboxEvictionInterval {
			s.engine.EvictArchivedInbox(now)
			s.engine.PruneEvents(now)
			lastInboxEviction = now
		}
		// Wait after the completed cycle. A fixed ticker can already be ready when
		// a slow poll finishes, causing an immediate catch-up cycle and sustained
		// pressure on DWS.
		runtimeConfig = s.engine.runtimeConfigSnapshot()
		timer := time.NewTimer(runtimeConfig.ListenInterval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			slog.Info("cc-stand in-process daemon stopped")
			return
		case <-timer.C:
		}
	}
}

func (s *Server) finishDaemonGeneration(daemonGen uint64, dataDir string) {
	s.daemonMu.Lock()
	defer s.daemonMu.Unlock()
	if s.daemonGen != daemonGen || s.daemonCancel == nil {
		return
	}
	s.daemonCancel = nil
	s.daemonDone = nil
	s.daemonRunning = false
	s.daemonHealth.Store(false)
	if s.schedules != nil {
		s.schedules.Stop()
	}
	_ = os.Remove(filepath.Join(dataDir, "daemon.pid"))
}

type handlerFunc func(http.ResponseWriter, *http.Request) (any, error)

func (s *Server) json(fn handlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		out, err := fn(w, r)
		if err != nil {
			status := http.StatusInternalServerError
			msg := err.Error()
			if he, ok := err.(httpError); ok {
				status = he.status
				msg = he.msg
				if he.body != nil {
					w.WriteHeader(status)
					_ = json.NewEncoder(w).Encode(he.body)
					return
				}
			}
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": msg})
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	}
}

type httpError struct {
	status int
	msg    string
	// body 可选：非 nil 时作为完整 JSON 错误响应体
	//（例如配置 409 冲突携带当前配置与 ETag）。
	body any
}

func (e httpError) Error() string { return e.msg }

func methodNotAllowed() error {
	return httpError{status: http.StatusMethodNotAllowed, msg: "method not allowed"}
}

func splitAPIPath(path, prefix string) (id string, rest string) {
	trimmed := strings.TrimPrefix(path, prefix)
	parts := strings.SplitN(trimmed, "/", 2)
	id = parts[0]
	if len(parts) > 1 {
		rest = parts[1]
	}
	return id, rest
}

const maxBatchInboxIDs = 500

func decodeBatchInboxIDs(r *http.Request) ([]string, error) {
	var body struct {
		IDs []string `json:"ids"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid batch request: " + err.Error()}
	}
	seen := make(map[string]bool, len(body.IDs))
	ids := make([]string, 0, len(body.IDs))
	for _, raw := range body.IDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, httpError{status: http.StatusBadRequest, msg: "ids is required"}
	}
	if len(ids) > maxBatchInboxIDs {
		return nil, httpError{status: http.StatusBadRequest, msg: fmt.Sprintf("too many ids: max %d per batch", maxBatchInboxIDs)}
	}
	return ids, nil
}

func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, If-Match")
		w.Header().Set("Access-Control-Expose-Headers", "ETag")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
