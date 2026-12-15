package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

func newHandoffIDFlagSet(stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("handoff-id", flag.ContinueOnError)
	if stderr == nil {
		stderr = io.Discard
	}
	fs.SetOutput(stderr)
	return fs
}

func registerHandoffIDFlags(fs *flag.FlagSet) (configPath, title, description, stableKey *string) {
	configPath = fs.String("config", dingconfig.DefaultPath(), "配置文件路径")
	title = fs.String("title", "", "任务标题；重试时保持原样")
	description = fs.String("description", "", "任务内容；重试时保持原样")
	stableKey = fs.String("stable-key", "", "可选业务键；同一订阅下恒返回同一请求 ID")
	_ = fs.Bool("json", false, "输出 JSON（默认）")
	return configPath, title, description, stableKey
}

// handoffIDDeclaresStableKey reports whether this build's handoff-id command
// registers --stable-key. Doctor uses the same flag set the command parses,
// which is what `handoff-id --help` lists.
func handoffIDDeclaresStableKey() bool {
	fs := newHandoffIDFlagSet(io.Discard)
	registerHandoffIDFlags(fs)
	return fs.Lookup("stable-key") != nil
}

func runHandoffIDCommand(args []string, stdout, stderr io.Writer) int {
	fs := newHandoffIDFlagSet(stderr)
	configPath, title, description, stableKey := registerHandoffIDFlags(fs)
	if helped, err := parseContinue(fs, args); helped {
		return 0
	} else if err != nil {
		return 1
	}
	if fs.NArg() != 0 || strings.TrimSpace(*title) == "" || strings.TrimSpace(*description) == "" {
		fmt.Fprintln(stderr, "用法：cc-stand handoff-id --title <标题> --description <内容> --json")
		return 1
	}
	subID := strings.TrimSpace(os.Getenv(bridge.ProxySubscriptionEnv))
	if subID == "" || currentTurnCapability() == "" || strings.TrimSpace(os.Getenv("CC_STAND_EXEC_ID")) != "" {
		fmt.Fprintln(stderr, "handoff-id 需要当前 Proxy 轮次的上下文")
		return 1
	}
	body := map[string]string{
		"proxy_subscription_id": subID, "title": *title, "description": *description,
	}
	stableKeySet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "stable-key" {
			stableKeySet = true
		}
	})
	if stableKeySet {
		if _, err := bridge.NormalizeHandoffStableKey(*stableKey); err != nil {
			fmt.Fprintln(stderr, "业务键无效：必须以字母或数字开头，其余只允许字母、数字和 . _ : @ / -，最长 128 个字符，区分大小写；全空白会报错")
			return 1
		}
		body["stable_key"] = *stableKey
	}
	ctx, cancel := context.WithTimeout(context.Background(), executionTerminalDeliveryLimit)
	defer cancel()
	var identity bridge.HandoffIdentity
	if err := postInternalJSONContext(ctx, *configPath, "/api/internal/proxy/handoff-id", body, &identity); err != nil {
		fmt.Fprintln(stderr, "取得提交标识失败：", err)
		return 1
	}
	if identity.SubscriptionID != subID || strings.TrimSpace(identity.RequestID) == "" {
		fmt.Fprintln(stderr, "服务未返回有效的提交标识")
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(identity); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
