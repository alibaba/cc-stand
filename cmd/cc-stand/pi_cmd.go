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
	"syscall"

	"github.com/alibaba/cc-stand/agent/pi"
)

func runPi(args []string, out, errOut io.Writer) int {
	return runPiWithResume(args, out, errOut, pi.Resume)
}

func runPiWithResume(args []string, out, errOut io.Writer, resume func(context.Context, map[string]any, string) error) int {
	const usage = "用法：cc-stand pi resume --session <会话 ID> [--cwd 绝对目录] --session-root <私有会话目录> [--cli-path Pi 路径]"
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(out, usage)
		return 0
	}
	if len(args) == 0 || args[0] != "resume" {
		fmt.Fprintln(errOut, usage)
		return 2
	}
	fs := flag.NewFlagSet("pi resume", flag.ContinueOnError)
	fs.SetOutput(errOut)
	sessionID := fs.String("session", "", "要恢复的原生会话 ID")
	cwd := fs.String("cwd", "", "原会话的绝对工作目录（默认当前目录）")
	sessionRoot := fs.String("session-root", "", "Pi 私有会话存储目录")
	cliPath := fs.String("cli-path", "", "原生 Pi CLI 路径")
	model := fs.String("model", "", "原生 Pi 模型")
	thinking := fs.String("thinking", "", "原生 Pi 思考级别")
	cliArgsText := fs.String("cli-args", "", "原生 Pi 启动参数 JSON 数组")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 || *sessionID == "" || *sessionRoot == "" {
		fmt.Fprintln(errOut, usage)
		return 2
	}
	if *cwd == "" {
		dir, err := os.Getwd()
		if err != nil {
			fmt.Fprintln(errOut, err)
			return 1
		}
		*cwd = dir
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	opts := map[string]any{"work_dir": *cwd, "session_root": *sessionRoot}
	if *cliPath != "" {
		opts["cli_path"] = *cliPath
	}
	if *model != "" {
		opts["model"] = *model
	}
	if *thinking != "" {
		opts["thinking"] = *thinking
	}
	if *cliArgsText != "" {
		var cliArgs []string
		if err := json.Unmarshal([]byte(*cliArgsText), &cliArgs); err != nil {
			fmt.Fprintln(errOut, "无效的 --cli-args，应为字符串 JSON 数组")
			return 2
		}
		opts["cli_args"] = cliArgs
	}
	if err := resume(ctx, opts, *sessionID); err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	return 0
}
