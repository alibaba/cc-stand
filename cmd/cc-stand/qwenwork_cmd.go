package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/alibaba/cc-stand/agent/qwenwork"
	"github.com/alibaba/cc-stand/dingconfig"
)

func runQwenWork(args []string, out, errOut io.Writer) int {
	return runQwenWorkWithResume(args, out, errOut, qwenwork.Resume)
}

func runQwenWorkWithResume(args []string, out, errOut io.Writer, resume func(context.Context, map[string]any, string) error) int {
	const usage = "用法：cc-stand qwenwork <login|status|refresh|logout|resume> [--config 路径] [--agent profile] [--auth-dir 目录]"
	if len(args) == 0 {
		fmt.Fprintln(errOut, usage)
		return 2
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(out, usage)
		return 0
	}
	command := args[0]
	if command != "login" && command != "status" && command != "refresh" && command != "logout" && command != "resume" {
		fmt.Fprintln(errOut, "千问办公子命令无效")
		return 2
	}
	fs := flag.NewFlagSet("qwenwork "+command, flag.ContinueOnError)
	fs.SetOutput(errOut)
	config := fs.String("config", "", "cc-stand YAML 配置路径")
	profile := fs.String("agent", "", "配置中的千问办公 agent profile")
	authDir := fs.String("auth-dir", "", "共享千问办公认证目录")
	teamID := fs.String("team-id", "", "集团 team ID（仅登录，多个集团时必须指定）")
	noBrowser := fs.Bool("no-browser", false, "只输出登录地址，自行在浏览器打开")
	var sessionID, cwd, configDir, nativeBin, model, mode string
	if command == "resume" {
		fs.StringVar(&sessionID, "session", "", "要恢复的原生会话 ID")
		fs.StringVar(&cwd, "cwd", "", "原会话的绝对工作目录（默认当前目录）")
		fs.StringVar(&configDir, "config-dir", "", "原生 CLI 配置与会话目录")
		fs.StringVar(&nativeBin, "qoderclicn-bin", "", "原生 qoderclicn 路径")
		fs.StringVar(&model, "model", "", "原生模型 ID")
		fs.StringVar(&mode, "permission-mode", "", "default 或 bypassPermissions")
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		return 2
	}
	if command != "login" && (*teamID != "" || *noBrowser) {
		fmt.Fprintln(errOut, "--team-id 和 --no-browser 仅用于 login")
		return 2
	}
	if command == "resume" && sessionID == "" {
		fmt.Fprintln(errOut, "恢复千问办公会话需要 --session <原生会话 ID>")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 6*time.Minute)
	defer cancel()
	if command == "resume" {
		opts, err := qwenWorkResumeOptions(*config, *profile, *authDir)
		if err == nil {
			if cwd == "" {
				cwd, err = os.Getwd()
			}
			for key, value := range map[string]string{"work_dir": cwd, "config_dir": configDir, "qoderclicn_bin": nativeBin, "model": model, "mode": mode} {
				if value != "" {
					opts[key] = value
				}
			}
		}
		if err == nil {
			err = resume(ctx, opts, sessionID)
		}
		if err != nil {
			fmt.Fprintln(errOut, err)
			return 1
		}
		return 0
	}
	dir, err := qwenWorkAuthDir(*config, *profile, *authDir)
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	manager := qwenwork.NewAuthManager(dir)
	var status qwenwork.AuthStatus
	switch command {
	case "login":
		status, err = manager.Login(ctx, *teamID, func(url string) error {
			fmt.Fprintln(out, "请在浏览器完成千问办公集团登录：")
			fmt.Fprintln(out, url)
			if !*noBrowser {
				openBrowser(url)
			}
			return nil
		})
	case "status":
		status, err = manager.Status(ctx)
	case "refresh":
		status, err = manager.Refresh(ctx)
	case "logout":
		err = manager.Logout(ctx)
		status.LoginRequired = true
	}
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	if err := json.NewEncoder(out).Encode(status); err != nil {
		return 1
	}
	return 0
}

func qwenWorkResumeOptions(configPath, profile, authOverride string) (map[string]any, error) {
	// Backend commands already freeze every launch option. An explicit identity
	// must not depend on an unrelated default YAML on the terminal's machine.
	if configPath == "" && profile == "" && authOverride != "" {
		return map[string]any{"auth_dir": dingconfig.ExpandPath(authOverride)}, nil
	}
	if configPath == "" {
		configPath = dingconfig.DefaultPath()
	}
	cfg, err := dingconfig.Load(configPath)
	if err != nil && !(os.IsNotExist(err) && profile == "") {
		return nil, fmt.Errorf("读取千问办公配置失败: %w", err)
	}
	opts := map[string]any{"auth_dir": qwenwork.DefaultAuthDir()}
	if cfg != nil {
		opts["auth_dir"] = filepath.Join(cfg.Runtime.DataDir, "qwenwork")
		if profile != "" {
			agent, ok := cfg.Agents[profile]
			if !ok || agent.Type != "qwenwork" {
				return nil, fmt.Errorf("agent profile %q 不是千问办公", profile)
			}
			opts = agent.ToOptions(cfg.Runtime.DataDir)
		}
	}
	if authOverride != "" {
		opts["auth_dir"] = dingconfig.ExpandPath(authOverride)
	}
	return opts, nil
}

func qwenWorkAuthDir(configPath, profile, override string) (string, error) {
	if override != "" {
		return dingconfig.ExpandPath(override), nil
	}
	if configPath == "" {
		configPath = dingconfig.DefaultPath()
	}
	cfg, err := dingconfig.Load(configPath)
	if os.IsNotExist(err) && profile == "" {
		return qwenwork.DefaultAuthDir(), nil
	}
	if err != nil {
		return "", fmt.Errorf("读取千问办公配置失败: %w", err)
	}
	if profile != "" {
		agent, ok := cfg.Agents[profile]
		if !ok || agent.Type != "qwenwork" {
			return "", fmt.Errorf("agent profile %q 不是千问办公", profile)
		}
		if dir, ok := agent.Options["auth_dir"].(string); ok && dir != "" {
			return dingconfig.ExpandPath(dir), nil
		}
	}
	return filepath.Join(cfg.Runtime.DataDir, "qwenwork"), nil
}
