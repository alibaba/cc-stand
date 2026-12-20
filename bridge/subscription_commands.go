package bridge

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

const subscriptionCommandCreateCreatedBy = "group_create_command"

type groupSubscriptionCommand struct {
	kind      string
	sourceRef string
}

type subscriptionCommandBootstrap struct {
	subscription dingconfig.SubscriptionConfig
	receipt      string
}

func parseGroupSubscriptionCommand(content string) (groupSubscriptionCommand, bool) {
	command, ok := parseCCStandDingTalkCommand(content)
	if !ok {
		return groupSubscriptionCommand{}, false
	}
	if command == "create" {
		return groupSubscriptionCommand{kind: "create"}, true
	}
	for _, verb := range []string{"fork", "分身"} {
		if !strings.HasPrefix(command, verb) || len(command) == len(verb) {
			continue
		}
		next := command[len(verb)]
		if next != ' ' && next != '\t' && next != '\n' && next != '\r' {
			continue
		}
		sourceRef := strings.TrimSpace(command[len(verb):])
		if sourceRef != "" {
			return groupSubscriptionCommand{kind: "fork", sourceRef: sourceRef}, true
		}
	}
	return groupSubscriptionCommand{}, false
}

// processGroupSubscriptionCommands runs while PollOnce owns pollCycleMu. Only
// strict commands written by the authenticated account in an unsubscribed
// group are accepted. Config creation goes through the narrow increment
// commit (persist before publish); the returned bootstraps must run after
// pollCycleMu is released.
func (e *Engine) processGroupSubscriptionCommands(
	ctx context.Context,
	cycle *pollCycle,
	platform string,
	profile string,
	conversations []platformapi.ConversationMessages,
) ([]subscriptionCommandBootstrap, error) {
	if platform != "dingtalkdws" {
		return nil, nil
	}
	created := make([]subscriptionCommandBootstrap, 0)
	for _, conversation := range conversations {
		conversationID := strings.TrimSpace(conversation.ConversationID)
		if conversation.SingleChat || conversationID == "" || e.hasGroupSubscription(cycle, conversationID) {
			continue
		}
		for _, raw := range conversation.Messages {
			command, ok := parseGroupSubscriptionCommand(raw.Content)
			if !ok {
				continue
			}
			msg := raw
			msg.Profile = profile
			if msg.ConversationID == "" {
				msg.ConversationID = conversationID
			}
			isSelf, err := e.classifySelfMessage(msg)
			if err != nil {
				slog.Warn("ignored group subscription command with unverifiable sender", "profile", profile, "conversation", conversationID, "message_id", msg.ID, "error", err)
				continue
			}
			if !isSelf {
				continue
			}

			targetSource := dingconfig.SourceConfig{
				Type:           "group",
				Target:         conversationID,
				ConversationID: conversationID,
				Profile:        e.explicitProfileSelector(ctx, e.dwsAdapterFor("dingtalkdws"), profile),
			}
			targetName := strings.TrimSpace(conversation.Title)
			if targetName == "" {
				targetName = conversationID
			}

			var bootstrap subscriptionCommandBootstrap
			switch command.kind {
			case "fork":
				sourceID, resolveErr := e.resolveGroupForkSourceID(cycle, command.sourceRef)
				if resolveErr != nil {
					slog.Warn("ignored invalid group fork command", "profile", profile, "conversation", conversationID, "error", resolveErr)
					continue
				}
				forked, forkErr := e.forkSubscriptionLocked(cycle, sourceID, targetSource, targetName, e.saveConfig)
				if forkErr != nil {
					return created, forkErr
				}
				bootstrap = subscriptionCommandBootstrap{
					subscription: forked.subscription,
					receipt:      subscriptionForkReceipt(forked),
				}
			case "create":
				createdSub, createErr := e.createDefaultGroupSubscriptionLocked(cycle, targetSource, targetName)
				if createErr != nil {
					return created, createErr
				}
				bootstrap = subscriptionCommandBootstrap{
					subscription: createdSub,
					receipt:      defaultSubscriptionCreateReceipt(createdSub),
				}
			default:
				continue
			}
			created = append(created, bootstrap)
			if err := e.persistGroupSubscriptionCommand(bootstrap.subscription, msg); err != nil {
				return created, err
			}
			break
		}
	}
	return created, nil
}

func (e *Engine) hasGroupSubscription(cycle *pollCycle, conversationID string) bool {
	conversationID = strings.TrimSpace(conversationID)
	for _, sub := range cycle.cfg.Subscriptions {
		if sub.Source.Type != "group" {
			continue
		}
		if strings.TrimSpace(sub.Source.Target) == conversationID || strings.TrimSpace(sub.Source.ConversationID) == conversationID {
			return true
		}
	}
	return false
}

func (e *Engine) resolveGroupForkSourceID(cycle *pollCycle, sourceRef string) (string, error) {
	sourceRef = strings.TrimSpace(sourceRef)
	for _, sub := range cycle.cfg.Subscriptions {
		if sub.ID != sourceRef {
			continue
		}
		if sub.IsGlobalAgent() {
			return "", fmt.Errorf("不能从全局订阅 %q Fork", sub.Name)
		}
		return sub.ID, nil
	}
	matchedID := ""
	for _, sub := range cycle.cfg.Subscriptions {
		if strings.TrimSpace(sub.Name) != sourceRef {
			continue
		}
		if matchedID != "" {
			return "", fmt.Errorf("名称 %q 匹配多个订阅，请改用订阅 ID", sourceRef)
		}
		matchedID = sub.ID
	}
	if matchedID == "" {
		return "", fmt.Errorf("未找到订阅 %q", sourceRef)
	}
	for _, sub := range cycle.cfg.Subscriptions {
		if sub.ID == matchedID && sub.IsGlobalAgent() {
			return "", fmt.Errorf("不能从全局订阅 %q Fork", sub.Name)
		}
	}
	return matchedID, nil
}

func (e *Engine) createDefaultGroupSubscriptionLocked(
	cycle *pollCycle,
	targetSource dingconfig.SourceConfig,
	targetName string,
) (dingconfig.SubscriptionConfig, error) {
	targetID := deriveSubscriptionID(targetSource)
	if cycleSubscriptionIndexByID(cycle.cfg, targetID) >= 0 || e.hasGroupSubscription(cycle, targetSource.ConversationID) {
		return dingconfig.SubscriptionConfig{}, fmt.Errorf("target conversation already has a subscription")
	}
	enabled := true
	created := dingconfig.SubscriptionConfig{
		ID:              targetID,
		Name:            strings.TrimSpace(targetName),
		Platform:        "dingtalkdws",
		Source:          targetSource,
		Mode:            dingconfig.ModeTranslatePrivate,
		SendPolicy:      dingconfig.SendPolicyApproval,
		ExecutionPolicy: dingconfig.ExecutionPolicyAuto,
		ProxyAgent:      cycle.cfg.DefaultAgentName("proxy"),
		ExecutionAgent:  cycle.cfg.DefaultAgentName("execution"),
		ReplyMode:       dingconfig.ReplyModeResultOnly,
		CreatedBy:       subscriptionCommandCreateCreatedBy,
		Enabled:         &enabled,
	}
	next := cycle.cfg.Clone()
	next.Subscriptions = append(next.Subscriptions, created)
	next.ApplyDefaults()
	ensureDreamSchedulerEnabledForSubscriptions(next)
	if err := next.Validate(); err != nil {
		return dingconfig.SubscriptionConfig{}, fmt.Errorf("validate default subscription: %w", err)
	}
	if err := validateSubscriptionProxyWorkDirs(next.Subscriptions); err != nil {
		return dingconfig.SubscriptionConfig{}, err
	}
	created = next.Subscriptions[len(next.Subscriptions)-1]
	finalProxyDir, err := prepareDefaultSubscriptionWorkspace(next.Runtime.DataDir, created)
	if err != nil {
		return dingconfig.SubscriptionConfig{}, err
	}
	committed := false
	defer func() {
		if !committed {
			if removeErr := os.RemoveAll(finalProxyDir); removeErr != nil {
				slog.Warn("rollback default subscription workspace failed", "path", finalProxyDir, "error", removeErr)
			}
		}
	}()
	// Persist-before-publish: the live config only switches after the save
	// succeeds; a concurrent save that already created the target wins and the
	// workspace is rolled back.
	err = e.commitConfigIncrement(func(live *dingconfig.Config) error {
		if subscriptionIndexByID(live.Subscriptions, targetID) >= 0 {
			return fmt.Errorf("target conversation already has a subscription")
		}
		live.Subscriptions = append(live.Subscriptions, created)
		ensureDreamSchedulerEnabledForSubscriptions(live)
		return nil
	})
	if err != nil {
		return dingconfig.SubscriptionConfig{}, fmt.Errorf("save default subscription: %w", err)
	}
	committed = true
	e.refreshCycleFromLive(cycle)
	idx := cycleSubscriptionIndexByID(cycle.cfg, targetID)
	return cycle.cfg.Subscriptions[idx], nil
}

func prepareDefaultSubscriptionWorkspace(dataDir string, target dingconfig.SubscriptionConfig) (string, error) {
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
	tempDir, err := os.MkdirTemp(parent, ".subscription-create-"+target.ID+"-")
	if err != nil {
		return "", fmt.Errorf("create default proxy workspace staging directory: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(tempDir)
		}
	}()
	now := time.Now()
	if _, err := writeInitialMemoryWorkspace(tempDir, target, nil, now, now); err != nil {
		return "", fmt.Errorf("initialize default proxy workspace: %w", err)
	}
	if err := os.Rename(tempDir, finalDir); err != nil {
		return "", fmt.Errorf("commit default proxy workspace: %w", err)
	}
	cleanup = false
	return finalDir, nil
}

func defaultSubscriptionCreateReceipt(sub dingconfig.SubscriptionConfig) string {
	return fmt.Sprintf(
		"[cc-stand] 已使用默认模板为「%s」创建订阅。\n%s｜项目：%s｜回复：%s｜任务：%s\nProxy 记忆已初始化。",
		strings.TrimSpace(sub.Name),
		subscriptionForkTriggerSummary(sub),
		subscriptionForkProjectSummary(sub),
		subscriptionForkSendPolicySummary(sub.SendPolicy),
		subscriptionForkExecutionPolicySummary(sub.ExecutionPolicy),
	)
}

func (e *Engine) bootstrapSubscriptionCommand(ctx context.Context, bootstrap subscriptionCommandBootstrap) error {
	if _, err := e.DirectSend(ctx, bootstrap.subscription.ID, bootstrap.receipt); err != nil {
		return fmt.Errorf("send subscription command receipt: %w", err)
	}
	helloInstruction := withCCStandDingTalkCommandSource("这是新订阅创建后的首次问候。请立即在当前会话回复且只回复：你好")
	if _, err := e.submitProactive(context.Background(), eventSourceSystem, "", bootstrap.subscription, helloInstruction, ProactiveOptions{}); err != nil {
		return fmt.Errorf("start subscription command hello: %w", err)
	}
	return nil
}

func (e *Engine) persistGroupSubscriptionCommand(sub dingconfig.SubscriptionConfig, msg platformapi.Message) error {
	msg.IsSelf = true
	if _, err := e.store.PersistMessages(sub.ID, []platformapi.Message{msg}, msg.CreateTimeUnixMilli); err != nil {
		return fmt.Errorf("persist group subscription command: %w", err)
	}
	if err := e.store.MarkSeen(sub.ID, msg.ID); err != nil {
		return fmt.Errorf("mark group subscription command seen: %w", err)
	}
	if err := e.store.SetPollCursor(sub.ID, pollCursorForMessage(msg)); err != nil {
		return fmt.Errorf("advance created subscription cursor: %w", err)
	}
	e.emit("message_received", map[string]any{"subscription_id": sub.ID, "message": msg})
	return nil
}
