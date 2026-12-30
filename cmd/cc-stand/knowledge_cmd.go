package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

const knowledgeUsage = `查资料和更新资料（供 Stand 在处理一轮时使用）
用法：cc-stand knowledge <操作> [参数]
  list                                              列出可以查的资料
  search <关键词> [关键词…]                          按关键词搜，命中词多的在前
  read <路径> [--line N]                             读一份资料，长的从第 N 行接着读
  propose <路径> --reason <为什么改> --stdin          提修改建议，本人批准后生效

propose 从标准输入读改完之后的全文；路径不存在时是新建。`

func runKnowledgeCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(knowledgeUsage)
	}
	if cliHelpToken(args[0]) {
		_, err := fmt.Fprintln(out, knowledgeUsage)
		return err
	}
	op := args[0]
	fs := flag.NewFlagSet("knowledge "+op, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	config := fs.String("config", dingconfig.DefaultPath(), "配置文件")
	var line int
	var reason string
	var stdin bool
	switch op {
	case "list", "search":
	case "read":
		fs.IntVar(&line, "line", 1, "从第几行读起")
	case "propose":
		fs.StringVar(&reason, "reason", "", "为什么改")
		fs.BoolVar(&stdin, "stdin", false, "从标准输入读全文")
	default:
		return errors.New(knowledgeUsage)
	}
	flags, positional := args[1:], []string(nil)
	if op == "search" {
		flags, positional = splitSearchArgs(args[1:])
	}
	if err := parseCLIArgs(fs, flags); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err = fmt.Fprintln(out, knowledgeUsage)
		}
		return err
	}
	if op != "search" {
		positional = fs.Args()
	}
	body := map[string]any{}
	switch op {
	case "list":
		if len(positional) != 0 {
			return errors.New(knowledgeUsage)
		}
	case "search":
		body["query"] = strings.Join(positional, " ")
	default:
		if len(positional) != 1 || op == "propose" && !stdin {
			return errors.New(knowledgeUsage)
		}
		body["path"] = positional[0]
	}
	if op == "read" {
		body["line"] = line
	}
	if op == "propose" {
		content, err := readNormalizedStdin(io.LimitReader(in, 1<<20+1))
		if err != nil {
			return err
		}
		if len(content) > 1<<20 {
			return errors.New("正文不能超过 1 MB")
		}
		body["content"], body["reason"] = string(content), reason
	}
	if os.Getenv(bridge.ExecIDEnv) != "" || !hasImplicitProxyContext() {
		return errors.New("只有正在处理一轮的 Stand 能用这个命令；本人请直接打开知识库页面")
	}
	if _, err := resolveImplicitProxyTurn(*config); err != nil {
		return sanitizeTurnContextError(err)
	}
	data, err := postInternal(*config, "/api/internal/knowledge/"+op, body)
	if err != nil {
		if strings.Contains(err.Error(), "turn_context") || strings.Contains(err.Error(), "stale_turn") {
			return sanitizeTurnContextError(err)
		}
		return err
	}
	return printInternalContentTo(out, data, "text")
}

// splitSearchArgs 只把最前面的 --config 和 --help 当成参数；搜索词可能以 - 开头，其余的和 -- 后面的都是搜索词。
func splitSearchArgs(args []string) (flags, terms []string) {
	rest := args
	for len(rest) > 0 {
		name, _, inline := strings.Cut(rest[0], "=")
		switch {
		case rest[0] == "--":
			return flags, rest[1:]
		case cliHelpToken(rest[0]), inline && (name == "--config" || name == "-config"):
			flags, rest = append(flags, rest[0]), rest[1:]
		case name == "--config" || name == "-config":
			n := min(2, len(rest))
			flags, rest = append(flags, rest[:n]...), rest[n:]
		default:
			return flags, rest
		}
	}
	return flags, nil
}
