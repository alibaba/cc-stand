package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

const continuationUsage = `接力（Continuation）
用法：cc-stand continuation <操作> [参数]
  targets                                            列出 Stand 和可指定的对话 CC
  send (--stand <id> | --cc <id>) --stdin           交给独立 Stand 或指定 CC
  reply --in-reply-to <委托ID> --stdin               向原通道回传一次最终结果
  wake (--after 10m | --at <RFC3339>) --stdin        到点唤醒原通道一次
  pending                                            查看待唤醒记录
  cancel --id <等待ID>                               取消尚未触发的等待

send 和 wake 可附 --mission <事项ID> 和 --request-id <稳定请求键>。
本人发起时另加 --from-stand <id> 或 --from-cc <id>。Proxy 使用当前轮次身份。
正文从标准输入读取。收到回执仅表示内部接收，外发由发起方按原策略决定。`

func runContinuationCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(continuationUsage)
	}
	if cliHelpToken(args[0]) {
		_, err := fmt.Fprintln(out, continuationUsage)
		return err
	}
	op := args[0]
	var r bridge.ContinuationRequest
	fs := flag.NewFlagSet("continuation "+op, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() { _, _ = fmt.Fprintln(out, continuationUsage) }
	config := fs.String("config", dingconfig.DefaultPath(), "配置文件")
	fs.StringVar(&r.FromStand, "from-stand", "", "本人的发起 Stand")
	fs.StringVar(&r.FromCC, "from-cc", "", "本人的发起 CC")
	var stdin bool
	switch op {
	case "send", "reply", "wake":
		fs.BoolVar(&stdin, "stdin", false, "从标准输入读取正文")
		if op != "reply" {
			fs.StringVar(&r.MissionID, "mission", "", "关联事项")
			fs.StringVar(&r.RequestID, "request-id", "", "稳定请求键")
		}
		switch op {
		case "send":
			fs.StringVar(&r.StandID, "stand", "", "目标 Stand")
			fs.StringVar(&r.CCID, "cc", "", "目标 CC")
		case "reply":
			fs.StringVar(&r.InReplyTo, "in-reply-to", "", "原委托")
		case "wake":
			fs.StringVar(&r.After, "after", "", "相对时间")
			fs.StringVar(&r.At, "at", "", "带时区的时间")
		}
	case "targets", "pending":
	case "cancel":
		fs.StringVar(&r.ID, "id", "", "等待 ID")
	default:
		return errors.New(continuationUsage)
	}
	if helped, err := parseContinue(fs, args[1:]); helped || err != nil {
		return err
	}
	if fs.NArg() != 0 || r.FromStand != "" && r.FromCC != "" ||
		op == "send" && (r.StandID == "") == (r.CCID == "") ||
		op == "reply" && r.InReplyTo == "" ||
		op == "wake" && (r.At == "") == (r.After == "") ||
		op == "cancel" && r.ID == "" {
		return errors.New(continuationUsage)
	}
	if os.Getenv(bridge.ExecIDEnv) != "" {
		return errors.New("当前处于 Execution 轮次，不能发起接力，请将结果交还 Proxy")
	}
	proxy := hasImplicitProxyContext()
	if proxy && (r.FromStand != "" || r.FromCC != "") {
		return errors.New("请用当前 Proxy 轮次发起接力，不要指定来源")
	}
	if !proxy && os.Getenv(bridge.ProxyTurnCapabilityEnv) != "" {
		return errors.New("当前 Proxy 绑定不完整")
	}
	if op == "send" || op == "reply" || op == "wake" {
		if !stdin || !proxy && r.FromStand == "" && r.FromCC == "" {
			return errors.New(continuationUsage)
		}
		raw, err := readNormalizedStdin(io.LimitReader(in, 64001))
		if err != nil {
			return err
		}
		r.Content = strings.TrimSpace(string(raw))
		if r.Content == "" || len(raw) > 64000 {
			return errors.New("交接正文须为 1 至 64000 字节")
		}
	}
	path := "/api/internal/continuation/" + op
	var data json.RawMessage
	if proxy {
		if _, err := resolveImplicitProxyTurn(*config); err != nil {
			return sanitizeTurnContextError(err)
		}
		r.ProxySubscriptionID = strings.TrimSpace(os.Getenv(bridge.ProxySubscriptionEnv))
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		body, err := postInternalContext(ctx, *config, path, r)
		if err != nil {
			for _, code := range []string{"invalid_continuation_request", "continuation_binding_changed", "continuation_already_settled", "continuation_schedule_disabled", "continuation_forbidden", "continuation_internal_only"} {
				if strings.Contains(err.Error(), code) {
					return errors.New(code)
				}
			}
			return sanitizeMissionCommandError(err)
		}
		data = body
	} else if err := apiPostOwner(*config, path, r, &data); err != nil {
		return err
	}
	return writeMissionJSON(out, data)
}
