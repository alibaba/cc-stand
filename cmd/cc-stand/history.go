package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/signal"
	"strings"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

func runHistory(args []string) {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	code := historyCommand(ctx, args, os.Stdout, os.Stderr)
	cancel()
	if code != 0 {
		os.Exit(code)
	}
}

func historyCommand(ctx context.Context, args []string, out, diagnostic io.Writer) int {
	fs := flag.NewFlagSet("history", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "配置文件")
	limit := fs.Int("limit", 20, "每页消息数（1 到 100）")
	after := fs.Int64("after", 0, "起始时间（Unix 秒，不含）")
	before := fs.Int64("before", 0, "结束时间（Unix 秒，不含）")
	format := fs.String("format", "text", "输出 text 或 jsonl")
	local := fs.Bool("local-only", false, "仅查询本地归档，不请求平台")
	all := fs.Bool("all-pages", false, "按时间倒序输出全部页，需 --format jsonl")
	cursor := fs.String("cursor", "", "在相同查询范围续读 JSONL")
	var also []string
	fs.Func("also", "本人授权合并回顾的其他订阅 ID，可重复", func(value string) error {
		also = append(also, strings.TrimSpace(value))
		return nil
	})
	mustParseCLIArgs(fs, args)
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" || *limit < 1 || *limit > 100 || *before < 0 || *after < 0 || *before > math.MaxInt64/1000 || *after > math.MaxInt64/1000 ||
		(*format != "jsonl" && (*format != "text" || *all || *cursor != "" || len(also) > 0)) {
		_, _ = fmt.Fprintln(diagnostic, "用法：cc-stand history <订阅ID> [--limit 1..100] [--after 秒] [--before 秒] [--local-only] [--format jsonl [--all-pages] [--also 订阅ID] [--cursor 游标]]")
		return 2
	}
	body := map[string]any{"subscription_id": fs.Arg(0), "limit": *limit}
	if *after > 0 {
		body["after_milli"] = *after * 1000
	}
	if *before > 0 {
		body["before_milli"] = *before * 1000
	}
	// A separate endpoint prevents older daemons silently ignoring local-only
	// and issuing a network request, or dropping additional subscriptions.
	endpoint := "/api/internal/history"
	if *local || *format == "jsonl" {
		endpoint += "/query"
		body["local_only"] = *local
		body["format"] = *format
		if len(also) != 0 {
			body["also"] = also
		}
	}
	headers := map[string]string{}
	if hasImplicitProxyContext() && currentTurnCapability() == "" {
		if _, err := resolveImplicitProxyTurn(*configPath); err != nil {
			_, _ = fmt.Fprintln(diagnostic, "当前代理轮次已失效，无法查询历史")
			return 1
		}
	}
	execID, itemID := strings.TrimSpace(os.Getenv(bridge.ExecIDEnv)), strings.TrimSpace(os.Getenv(bridge.ExecItemEnv))
	grant := strings.TrimSpace(os.Getenv(bridge.ExecHistoryCapabilityEnv))
	if execID != "" || itemID != "" || grant != "" || strings.TrimSpace(os.Getenv(bridge.ExecSubscriptionEnv)) != "" {
		if execID == "" || itemID == "" || grant == "" || os.Getenv(bridge.ExecSubscriptionEnv) != fs.Arg(0) || len(also) != 0 || hasImplicitProxyContext() {
			_, _ = fmt.Fprintln(diagnostic, "执行任务只能查询当前来源对话")
			return 1
		}
		headers[bridge.HistoryExecItemHeader] = itemID
		headers[bridge.HistoryExecIDHeader] = execID
		headers[bridge.HistoryExecCapabilityHeader] = grant
	}
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	next := *cursor
	for {
		if next != "" {
			body["cursor"] = next
		}
		res, err := doAPIRequestContext(ctx, apiHTTPClient, *configPath, http.MethodPost, endpoint, body, headers)
		if err != nil {
			_, _ = fmt.Fprintln(diagnostic, "历史查询失败，请检查本地服务或重试")
			return 1
		}
		if res.Status != http.StatusOK {
			switch res.Status {
			case http.StatusForbidden:
				_, _ = fmt.Fprintln(diagnostic, "本次调用无权读取该范围的历史消息")
			case http.StatusConflict:
				_, _ = fmt.Fprintln(diagnostic, "历史游标已失效，请重新查询")
			default:
				_, _ = fmt.Fprintf(diagnostic, "历史查询失败（HTTP %d），请检查范围与服务版本\n", res.Status)
			}
			return 1
		}
		if *format == "text" {
			var r struct {
				Content string `json:"content"`
			}
			if err := json.Unmarshal(res.Body, &r); err != nil {
				_, _ = fmt.Fprintln(diagnostic, "历史响应格式无效")
				return 1
			}
			if _, err := io.WriteString(out, r.Content); err != nil {
				return 1
			}
			return 0
		}
		var p bridge.HistoryPage
		if err := json.Unmarshal(res.Body, &p); err != nil || p.Format != "jsonl" || (p.Status != "complete" && p.Status != "partial") || p.Next != "" && (!p.Truncated || len(p.Records) == 0 || p.Next == next) {
			_, _ = fmt.Fprintln(diagnostic, "JSONL 响应无效，请检查服务版本")
			return 1
		}
		for _, m := range p.Records {
			if err := encoder.Encode(m); err != nil {
				return 1
			}
		}
		if *all && p.Next != "" {
			next = p.Next
			continue
		}
		p.Records = nil
		if err := json.NewEncoder(diagnostic).Encode(p); err != nil {
			return 1
		}
		if p.Truncated || p.Status == "partial" {
			return 3
		}
		return 0
	}
}
