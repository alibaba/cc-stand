package bridge

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

const subscriptionForkCreatedBy = "subscription_fork"

type SubscriptionForkRequest struct {
	Type           string `json:"type"`
	Target         string `json:"target"`
	TargetOpenID   string `json:"target_open_id,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	Profile        string `json:"profile,omitempty"`
	Name           string `json:"name"`
}

type subscriptionForkBootstrap struct {
	subscription dingconfig.SubscriptionConfig
	sourceName   string
}

var subscriptionForkExcludedRoots = map[string]struct{}{
	".cc-stand": {},
	// Read-only compatibility: never copy legacy staged attachments into a
	// forked subscription workspace. cc-stand does not create or migrate this
	// directory.
	".cc-connect": {},
	".proxy.pid":  {},
	"AGENTS.md":   {},
	"archive":     {},
	"dreams":      {},
}

var subscriptionForkExcludedPaths = map[string]struct{}{
	filepath.Join("memory", "session-handoff.md"): {},
	filepath.Join("memory", "session-summary.md"): {},
}

func (s *Server) forkSubscription(
	ctx context.Context,
	sourceID string,
	req SubscriptionForkRequest,
) (subscriptionForkBootstrap, error) {
	sourceID = strings.TrimSpace(sourceID)
	req.Type = strings.TrimSpace(req.Type)
	req.Target = strings.TrimSpace(req.Target)
	req.TargetOpenID = strings.TrimSpace(req.TargetOpenID)
	req.ConversationID = strings.TrimSpace(req.ConversationID)
	req.Profile = strings.TrimSpace(req.Profile)
	req.Name = strings.TrimSpace(req.Name)
	if sourceID == "" {
		return subscriptionForkBootstrap{}, httpError{status: http.StatusBadRequest, msg: "source subscription ID is required"}
	}
	if req.Type != "user" && req.Type != "group" {
		return subscriptionForkBootstrap{}, httpError{status: http.StatusBadRequest, msg: "fork target type must be user or group"}
	}
	if req.Target == "" {
		return subscriptionForkBootstrap{}, httpError{status: http.StatusBadRequest, msg: "fork target is required"}
	}
	if req.Name == "" {
		return subscriptionForkBootstrap{}, httpError{status: http.StatusBadRequest, msg: "fork target name is required"}
	}
	if req.Type == "group" && req.ConversationID == "" {
		req.ConversationID = req.Target
	}

	snapshot := s.configSnapshot()
	sourceIndex := subscriptionIndexByID(snapshot.Subscriptions, sourceID)
	if sourceIndex < 0 {
		return subscriptionForkBootstrap{}, httpError{status: http.StatusNotFound, msg: "source subscription not found"}
	}
	instance := snapshot.Subscriptions[sourceIndex].Platform

	targetSource := dingconfig.SourceConfig{
		Type:           req.Type,
		Target:         req.Target,
		TargetOpenID:   req.TargetOpenID,
		ConversationID: req.ConversationID,
		Profile:        req.Profile,
	}
	// fork 与订阅创建、配置保存新增走同一规则：新建单聊必须显式组织，
	// 空 profile 物化为当前主组织稳定 selector，无法确认时 400。
	if err := s.requireOrgOnNewDirectSource(ctx, &targetSource, instance); err != nil {
		return subscriptionForkBootstrap{}, err
	}
	targetConfig := s.configSnapshot()
	targetConfig.Subscriptions = []dingconfig.SubscriptionConfig{{
		Platform: instance,
		Source:   targetSource,
	}}
	if err := canonicalizeSubscriptionProfiles(ctx, targetConfig, nil, false); err != nil {
		return subscriptionForkBootstrap{}, httpError{status: http.StatusBadRequest, msg: err.Error()}
	}
	targetSource = targetConfig.Subscriptions[0].Source

	var bootstrap subscriptionForkBootstrap
	// pollCycleMu serializes the fork with poll cycles (which may create the
	// same target through group commands); pollMu is only taken inside the
	// narrow increment commit.
	if err := s.engine.pollCycleMu.LockContext(ctx); err != nil {
		return subscriptionForkBootstrap{}, err
	}
	defer s.engine.pollCycleMu.Unlock()
	cycle := s.engine.beginPollCycle()
	var err error
	bootstrap, err = s.engine.forkSubscriptionLocked(cycle, sourceID, targetSource, req.Name, s.configSaver)
	if err != nil {
		return subscriptionForkBootstrap{}, err
	}

	snapshot = s.configSnapshot()
	s.Broadcast("subscriptions_changed", s.subscriptionViews(snapshot.Subscriptions))
	s.Broadcast("config_changed", snapshot)
	return bootstrap, nil
}

// forkSubscriptionLocked is shared by the HTTP API and owner-authored group
// command path. The caller owns pollCycleMu so target validation and
// workspace preparation are serialized against poll cycles; the config itself
// switches through the narrow increment commit, which persists before
// publishing and re-checks the target under the config write lock.
func (e *Engine) forkSubscriptionLocked(
	cycle *pollCycle,
	sourceID string,
	targetSource dingconfig.SourceConfig,
	targetName string,
	save func(*dingconfig.Config) error,
) (subscriptionForkBootstrap, error) {
	sourceIdx := cycleSubscriptionIndexByID(cycle.cfg, sourceID)
	if sourceIdx < 0 {
		return subscriptionForkBootstrap{}, httpError{status: http.StatusNotFound, msg: "source subscription not found"}
	}
	source := cloneSubscriptionConfig(cycle.cfg.Subscriptions[sourceIdx])
	targetID := derivePlatformSubscriptionID(source.Platform, targetSource)
	if source.IsGlobalAgent() {
		return subscriptionForkBootstrap{}, httpError{status: http.StatusBadRequest, msg: "global subscriptions cannot be forked"}
	}
	if cycleSubscriptionIndexByID(cycle.cfg, targetID) >= 0 {
		return subscriptionForkBootstrap{}, httpError{status: http.StatusConflict, msg: "target conversation already has a subscription"}
	}

	cloned := source
	cloned.ID = targetID
	cloned.Name = strings.TrimSpace(targetName)
	cloned.OwnerName = ""
	cloned.AgentRole = dingconfig.AgentRoleStandard
	cloned.Source = targetSource
	cloned.CreatedBy = subscriptionForkCreatedBy
	cloned.DefaultSubscriptionKind = ""
	enabled := true
	cloned.Enabled = &enabled

	next := cycle.cfg.Clone()
	next.Subscriptions = append(next.Subscriptions, cloned)
	next.ApplyDefaults()
	ensureDreamSchedulerEnabledForSubscriptions(next)
	if err := next.Validate(); err != nil {
		return subscriptionForkBootstrap{}, fmt.Errorf("validate forked subscription: %w", err)
	}
	if err := validateSubscriptionProxyWorkDirs(next.Subscriptions); err != nil {
		return subscriptionForkBootstrap{}, err
	}
	cloned = next.Subscriptions[len(next.Subscriptions)-1]

	finalProxyDir, err := prepareForkedProxyWorkspace(next.Runtime.DataDir, source, cloned)
	if err != nil {
		return subscriptionForkBootstrap{}, err
	}
	committed := false
	defer func() {
		if !committed {
			if removeErr := os.RemoveAll(finalProxyDir); removeErr != nil {
				slog.Warn("rollback forked proxy workspace failed", "path", finalProxyDir, "error", removeErr)
			}
		}
	}()
	// Persist-before-publish under the config write lock; the target is
	// re-checked against the live config so a concurrent creator wins. The
	// caller-supplied saver keeps the HTTP failure harness authoritative.
	err = e.commitConfigIncrementPersisted(func(live *dingconfig.Config) error {
		if subscriptionIndexByID(live.Subscriptions, targetID) >= 0 {
			return httpError{status: http.StatusConflict, msg: "target conversation already has a subscription"}
		}
		live.Subscriptions = append(live.Subscriptions, cloned)
		ensureDreamSchedulerEnabledForSubscriptions(live)
		return nil
	}, save)
	if err != nil {
		return subscriptionForkBootstrap{}, fmt.Errorf("save forked subscription: %w", err)
	}
	committed = true
	e.refreshCycleFromLive(cycle)
	idx := cycleSubscriptionIndexByID(cycle.cfg, targetID)
	return subscriptionForkBootstrap{subscription: cycle.cfg.Subscriptions[idx], sourceName: source.Name}, nil
}

func cloneSubscriptionConfig(sub dingconfig.SubscriptionConfig) dingconfig.SubscriptionConfig {
	cloned := (&dingconfig.Config{Subscriptions: []dingconfig.SubscriptionConfig{sub}}).Clone()
	return cloned.Subscriptions[0]
}

// prepareForkedProxyWorkspace is called while config mutation is serialized and
// after the target subscription ID has been proven absent. An existing target
// directory is therefore an orphan left by a process crash between rename and
// config save, and can be removed before rebuilding it.
func prepareForkedProxyWorkspace(dataDir string, source, target dingconfig.SubscriptionConfig) (string, error) {
	sourceDir := ProxyWorkDir(dataDir, source.ID)
	finalDir := ProxyWorkDir(dataDir, target.ID)
	if _, err := os.Lstat(finalDir); err == nil {
		if err := os.RemoveAll(finalDir); err != nil {
			return "", fmt.Errorf("remove orphaned target proxy workspace: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("inspect target proxy workspace: %w", err)
	}
	parent := filepath.Dir(finalDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", fmt.Errorf("create proxy workspace parent: %w", err)
	}
	tempDir, err := os.MkdirTemp(parent, ".subscription-fork-"+target.ID+"-")
	if err != nil {
		return "", fmt.Errorf("create forked proxy workspace staging directory: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(tempDir)
		}
	}()
	if err := copySubscriptionForkSeed(sourceDir, tempDir); err != nil {
		return "", err
	}
	now := time.Now()
	if _, err := writeInitialMemoryWorkspace(tempDir, target, nil, now, now); err != nil {
		return "", fmt.Errorf("initialize forked proxy workspace: %w", err)
	}
	if err := os.Rename(tempDir, finalDir); err != nil {
		return "", fmt.Errorf("commit forked proxy workspace: %w", err)
	}
	cleanup = false
	return finalDir, nil
}

func copySubscriptionForkSeed(sourceDir, targetDir string) error {
	if _, err := os.Stat(sourceDir); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect source proxy workspace: %w", err)
	}
	return filepath.WalkDir(sourceDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(sourceDir, path)
		if err != nil {
			return err
		}
		if relative == "." {
			return nil
		}
		root := strings.Split(relative, string(filepath.Separator))[0]
		if _, excluded := subscriptionForkExcludedRoots[root]; excluded {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if _, excluded := subscriptionForkExcludedPaths[relative]; excluded {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("source proxy workspace contains symlink %q", relative)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		targetPath := filepath.Join(targetDir, relative)
		if entry.IsDir() {
			return os.MkdirAll(targetPath, info.Mode().Perm())
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("source proxy workspace contains unsupported file %q", relative)
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return err
		}
		sourceFile, err := os.Open(path)
		if err != nil {
			return err
		}
		targetFile, err := os.OpenFile(targetPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
		if err != nil {
			_ = sourceFile.Close()
			return err
		}
		_, copyErr := io.Copy(targetFile, sourceFile)
		closeTargetErr := targetFile.Close()
		closeSourceErr := sourceFile.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeTargetErr != nil {
			return closeTargetErr
		}
		return closeSourceErr
	})
}

func subscriptionForkReceipt(bootstrap subscriptionForkBootstrap) string {
	sub := bootstrap.subscription
	return fmt.Sprintf(
		"[cc-stand] 已基于「%s」为「%s」创建订阅。\n%s｜项目：%s｜回复：%s｜任务：%s\n已继承原订阅的 Proxy 记忆。",
		strings.TrimSpace(bootstrap.sourceName),
		strings.TrimSpace(sub.Name),
		subscriptionForkTriggerSummary(sub),
		subscriptionForkProjectSummary(sub),
		subscriptionForkSendPolicySummary(sub.SendPolicy),
		subscriptionForkExecutionPolicySummary(sub.ExecutionPolicy),
	)
}

func subscriptionForkProjectSummary(sub dingconfig.SubscriptionConfig) string {
	proxy := subscriptionForkWorkDirName(sub.Proxy.WorkDir)
	execution := subscriptionForkWorkDirName(sub.Execution.WorkDir)
	switch {
	case proxy != "" && proxy == execution:
		return proxy
	case proxy != "" && execution != "":
		return "Proxy " + proxy + " / Execution " + execution
	case proxy != "":
		return proxy
	case execution != "":
		return execution
	default:
		return "默认目录"
	}
}

func subscriptionForkWorkDirName(workDir string) string {
	workDir = strings.TrimSpace(workDir)
	if workDir == "" {
		return ""
	}
	return filepath.Base(filepath.Clean(workDir))
}

func subscriptionForkTriggerSummary(sub dingconfig.SubscriptionConfig) string {
	keywords := strings.Join(sub.TriggerKeywords, "、")
	scope := sub.EffectiveTriggerScope()
	if scope == "none" {
		return "触发：关闭"
	}
	if keywords != "" {
		switch scope {
		case "others":
			return "触发：其他成员使用关键词 " + keywords
		case "me":
			return "触发：本人使用关键词 " + keywords
		default:
			return "触发词：" + keywords
		}
	}
	switch scope {
	case "others":
		return "触发：其他成员消息"
	case "me":
		return "触发：本人消息"
	default:
		return "触发：全部消息"
	}
}

func subscriptionForkSendPolicySummary(policy string) string {
	switch policy {
	case dingconfig.SendPolicyAlways:
		return "直接发送"
	case dingconfig.SendPolicyAuto:
		return "自动发送"
	default:
		return "审批后发送"
	}
}

func subscriptionForkExecutionPolicySummary(policy string) string {
	switch policy {
	case dingconfig.ExecutionPolicyAuto:
		return "自动执行"
	case dingconfig.ExecutionPolicyDisabled:
		return "不启用"
	default:
		return "必须委派"
	}
}

func (e *Engine) bootstrapForkedSubscription(ctx context.Context, bootstrap subscriptionForkBootstrap) error {
	sub := bootstrap.subscription
	if _, err := e.DirectSend(ctx, sub.ID, subscriptionForkReceipt(bootstrap)); err != nil {
		return fmt.Errorf("send forked subscription receipt: %w", err)
	}
	helloInstruction := withCCStandDingTalkCommandSource("这是新订阅创建后的首次问候。请立即在当前会话回复且只回复：你好")
	if _, err := e.submitProactive(context.Background(), eventSourceSystem, "", sub, helloInstruction, ProactiveOptions{}); err != nil {
		return fmt.Errorf("start forked subscription hello: %w", err)
	}
	return nil
}
