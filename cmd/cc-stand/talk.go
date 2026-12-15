package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

const talkUsage = `用法：cc-stand talk <命令>
  start --to <OpenID> --profile <组织> --request-id <ID> --stdin [--ttl 24h]
  send <talk-id> --request-id <ID> --stdin
  status <talk-id>
  list
  close <talk-id> --after <event-id> --request-id <ID> [--reason completed]

发起、发送、关闭均需绑定原 App：--agent codex --session <thread-id> --cwd <目录>。
Codex App 可从 CODEX_THREAD_ID 识别当前聊天；缺少来源时拒绝操作。
正文只从标准输入读取；回执输出 JSON。`

const talkCLITextLimit = 64 * 1024

func runTalkCommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if err := runTalk(args, stdin, stdout, stderr); err != nil {
		fmt.Fprintln(stderr, "会话操作失败：", err)
		return 1
	}
	return 0
}

func runTalk(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New(talkUsage)
	}
	if cliHelpToken(args[0]) {
		_, err := fmt.Fprintln(stderr, talkUsage)
		return err
	}
	op := args[0]
	mutating := op == "start" || op == "send" || op == "close"
	if !mutating && op != "status" && op != "list" {
		return fmt.Errorf("未知的 talk 命令 %q\n%s", op, talkUsage)
	}
	fs := flag.NewFlagSet("talk "+op, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), talkUsage)
		fs.PrintDefaults()
	}
	configPath := fs.String("config", dingconfig.DefaultPath(), "配置文件路径")
	_ = fs.Bool("json", false, "输出 JSON（默认）")
	var origin bridge.TalkOrigin
	var requestID, target, profile, after, reason string
	var useStdin bool
	var ttl time.Duration
	if mutating {
		fs.StringVar(&origin.AgentType, "agent", "codex", "来源 App 的 Agent 类型")
		fs.StringVar(&origin.SessionID, "session", os.Getenv("CODEX_THREAD_ID"), "来源 App 的原聊天 ID")
		fs.StringVar(&origin.WorkDir, "cwd", "", "来源 App 的工作目录（默认当前目录）")
		fs.StringVar(&requestID, "request-id", "", "本次操作的稳定请求 ID；重试保持原样")
	}
	if op == "start" {
		fs.StringVar(&target, "to", "", "联系人 OpenID")
		fs.StringVar(&profile, "profile", "", "明确的组织 profile")
		fs.DurationVar(&ttl, "ttl", 24*time.Hour, "监听租期")
	}
	if op == "start" || op == "send" {
		fs.BoolVar(&useStdin, "stdin", false, "从标准输入读取消息正文")
	}
	if op == "close" {
		fs.StringVar(&after, "after", "", "已处理的最新回流事件 ID")
		fs.StringVar(&reason, "reason", "completed", "关闭原因")
	}
	if err := parseCLIArgs(fs, args[1:]); errors.Is(err, flag.ErrHelp) {
		fs.Usage()
		return nil
	} else if err != nil {
		return err
	}
	needsID := op == "send" || op == "status" || op == "close"
	if needsID && fs.NArg() != 1 || !needsID && fs.NArg() != 0 {
		return errors.New(talkUsage)
	}
	id := ""
	if needsID {
		id = fs.Arg(0)
		if strings.TrimSpace(id) == "" || strings.ContainsAny(id, "/\\?#") {
			return errors.New("talk-id 无效")
		}
	}
	if mutating {
		// These environments belong to bridge-owned Proxy/Execution decisions.
		// The App route must never provide a second sending authority for them.
		if strings.TrimSpace(os.Getenv("CC_STAND_EXEC_ID")) != "" ||
			strings.TrimSpace(os.Getenv(bridge.ProxySubscriptionEnv)) != "" ||
			strings.TrimSpace(os.Getenv(bridge.ProxyTurnCapabilityEnv)) != "" {
			return errors.New("Proxy 和 Execution 不能调用 talk 发起、发送或关闭会话")
		}
		if strings.TrimSpace(requestID) == "" {
			return errors.New("需要 --request-id；重试时使用同一个 ID")
		}
		origin.AgentType = strings.TrimSpace(origin.AgentType)
		origin.SessionID = strings.TrimSpace(origin.SessionID)
		if origin.AgentType == "" || origin.SessionID == "" {
			return errors.New("需要明确的 --agent 和 --session，或 Codex App 的 CODEX_THREAD_ID")
		}
		if strings.TrimSpace(origin.WorkDir) == "" {
			var err error
			origin.WorkDir, err = os.Getwd()
			if err != nil {
				return errors.New("无法确定工作目录，请显式提供 --cwd")
			}
		}
	}
	if op == "start" {
		if strings.TrimSpace(target) == "" || strings.TrimSpace(profile) == "" {
			return errors.New("发起会话需要 --to 和 --profile；目标和组织不能省略")
		}
		if ttl <= 0 || ttl%time.Second != 0 {
			return errors.New("--ttl 必须是正整数秒，如 30m 或 24h")
		}
	}
	if op == "close" && (strings.TrimSpace(after) == "" || strings.TrimSpace(reason) == "") {
		return errors.New("关闭会话需要 --after 和非空的 --reason")
	}
	var body string
	if op == "start" || op == "send" {
		if !useStdin {
			return errors.New("消息正文只接受 --stdin")
		}
		if stdin == nil {
			return errors.New("无法读取标准输入")
		}
		data, err := io.ReadAll(io.LimitReader(stdin, talkCLITextLimit+1))
		if err != nil {
			return fmt.Errorf("读取消息正文失败：%w", err)
		}
		if len(data) > talkCLITextLimit || strings.TrimSpace(string(data)) == "" {
			return fmt.Errorf("消息正文需要 1 到 %d 字节", talkCLITextLimit)
		}
		body = string(data)
	}
	serverURL, err := url.Parse(internalURL(serverBaseAddr(*configPath), "/api/talk"))
	if err != nil || !isLoopbackControlURL(serverURL) {
		return errors.New("talk 只支持本机 cc-stand server，请检查 CC_STAND_ADDR 或 server_addr")
	}
	path := "/api/talk"
	var payload any
	method := http.MethodGet
	if needsID {
		path += "/" + url.PathEscape(id)
	}
	switch op {
	case "start":
		path += "/start"
		method, payload = http.MethodPost, bridge.TalkStartRequest{
			TargetOpenID: target, Profile: profile, RequestID: requestID, Body: body,
			Origin: origin, TTLSeconds: int64(ttl / time.Second),
		}
	case "send":
		path += "/send"
		method, payload = http.MethodPost, bridge.TalkSendRequest{RequestID: requestID, Body: body, Origin: origin}
	case "close":
		path += "/close"
		method, payload = http.MethodPost, bridge.TalkCloseRequest{RequestID: requestID, After: after, Reason: reason, Origin: origin}
	}
	var result json.RawMessage
	if err := apiRequest(*configPath, method, path, payload, &result); err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(result)
}
