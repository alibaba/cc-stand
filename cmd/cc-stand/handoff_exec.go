package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/bridge/handoffwatch"
	"github.com/alibaba/cc-stand/dingconfig"
)

const (
	handoffIDEnv  = "CC_STAND_HANDOFF_ID"
	handoffRunEnv = "CC_STAND_RUN_ID"

	handoffRetryFor = time.Minute // cc-stand 正在重启时，执行体的一条命令最多等它多久
)

// handoffHTTPClient 给长轮询用，比普通命令等得久。
var handoffHTTPClient = &http.Client{Timeout: 90 * time.Second}

const handoffUsage = `usage: cc-stand handoff <command>
执行体（在接手码对应的目录里运行；交接 ID 用 --handoff 或环境变量 CC_STAND_HANDOFF_ID）：
  claim <接手码>                         接手，返回完整的交接包
  show [--after <序号>]                  重新读交接包；带 --after 只看那之后的
  ask --stdin                           提一个问题；先存检查点
  report --kind progress|checkpoint --stdin   报进度、存检查点
  report --kind effect-intent|effect-done --effect <名字> --stdin   不能重做的动作，做之前和做之后各报一次
  wait [--timeout 55s]                  等新内容（没有值守时用）
  done --stdin                          交结果
本人：
  watch <接手码>|--handoff <交接 ID> [--run-timeout 60m] [--min-interval 1m] -- <命令…>
                                        前台值守：有了新内容就在这个目录起一个新进程做一个回合
Stand：
  answer --mission <id> --question <序号> (--message <消息ID> [--unsure] | --stdin)
                                        用本轮的一条群消息让等待条件成立；说话的不是发起人，或者拿不准时加 --unsure，交给本人决定
  submit --mission <id> [--message <消息ID>,…] --stdin
                                        把追加的要求写成一份说明；默认要本人确认才生效
执行体的命令加 --json 输出原始响应；写入的命令可用 --event <id> 指定事件 ID，重试时用同一个`

func runHandoff(args []string) {
	if err := runHandoffCommand(args, os.Stdin, os.Stdout); err != nil {
		fatalErr(err)
	}
}

func runHandoffCommand(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(handoffUsage)
	}
	if cliHelpToken(args[0]) {
		fmt.Fprintln(os.Stderr, handoffUsage)
		return nil
	}
	switch args[0] {
	case "answer", "submit":
		return runHandoffStandCommand(args[0], args[1:], stdin, stdout)
	case "claim", "show", "ask", "report", "wait", "done", "watch":
	default:
		return fmt.Errorf("unknown handoff command %q\n%s", args[0], handoffUsage)
	}
	if hasImplicitProxyContext() || currentTurnCapability() != "" || strings.TrimSpace(os.Getenv(bridge.ExecIDEnv)) != "" {
		return errors.New("executor_required: 这条命令给接手的执行体用，Stand 轮次和委托执行里不能运行")
	}
	if args[0] == "watch" {
		return runHandoffWatch(args[1:], stdout)
	}
	return runHandoffExecutorCommand(args[0], args[1:], stdin, stdout)
}

func runHandoffStandCommand(op string, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("handoff "+op, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	mission := fs.String("mission", "", "mission ID")
	question := fs.Int64("question", 0, "answer: ledger sequence of the condition")
	message := fs.String("message", "", "trigger message of this turn")
	unsure := fs.Bool("unsure", false, "answer: leave the decision to the owner")
	useStdin := fs.Bool("stdin", false, "read text from stdin")
	if helped, err := parseContinue(fs, args); helped || err != nil {
		return err
	}
	if *mission == "" || len(fs.Args()) != 0 ||
		op == "answer" && (*question == 0 || (*message != "") == *useStdin) ||
		op == "submit" && (!*useStdin || *question != 0 || *unsure) {
		return errors.New(handoffUsage)
	}
	req := bridge.MissionRecordRequest{ID: *mission}
	if op == "answer" {
		req.Question, req.MessageID, req.Unsure, req.SelfAnswer = *question, strings.TrimSpace(*message), *unsure, *useStdin
	} else {
		req.MessageIDs = splitList(*message)
	}
	if *useStdin {
		text, err := readHandoffText(stdin)
		if err != nil {
			return err
		}
		req.Text = text
	}
	data, err := postMissionCommand(*configPath, "/api/internal/mission/"+op, &req)
	if err != nil {
		return err
	}
	return writeMissionJSON(stdout, data)
}

func readHandoffText(stdin io.Reader) (string, error) {
	body, err := readNormalizedStdin(io.LimitReader(stdin, 64001))
	if err != nil {
		return "", err
	}
	if err := validateOutboundStdin(body); err != nil {
		return "", err
	}
	return string(body), nil
}

func runHandoffExecutorCommand(op string, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("handoff "+op, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	handoff := fs.String("handoff", strings.TrimSpace(os.Getenv(handoffIDEnv)), "handoff ID")
	event := fs.String("event", "", "event ID; reuse it when retrying")
	kind := fs.String("kind", "", "report: progress, checkpoint, effect-intent or effect-done")
	effect := fs.String("effect", "", "report: name of the action that must not be repeated")
	after := fs.Int64("after", 0, "show: only entries after this sequence")
	timeout := fs.Duration("timeout", 55*time.Second, "wait: how long to wait")
	useStdin := fs.Bool("stdin", false, "read text from stdin")
	asJSON := fs.Bool("json", false, "print the raw response")
	if err := parseCLIArgs(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, handoffUsage)
			return nil
		}
		return err
	}
	req := bridge.HandoffRequest{Handoff: strings.TrimSpace(*handoff), RunID: strings.TrimSpace(os.Getenv(handoffRunEnv))}
	writes := op == "ask" || op == "report" || op == "done"
	switch {
	case op == "claim":
		if fs.NArg() != 1 {
			return errors.New("usage: cc-stand handoff claim <接手码>")
		}
		req = bridge.HandoffRequest{Code: fs.Arg(0)}
	case fs.NArg() != 0:
		return errors.New(handoffUsage)
	case req.Handoff == "":
		return fmt.Errorf("handoff %s requires --handoff <交接 ID> or %s", op, handoffIDEnv)
	case writes != *useStdin:
		return fmt.Errorf("handoff %s: --stdin is required to submit text and refused otherwise", op)
	case op == "show" && flagWasSet(fs, "after"):
		req.After = after
	case op == "wait":
		req.TimeoutMS = min(*timeout, time.Minute).Milliseconds()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	if op == "claim" {
		req.Dir = dir
	}
	if writes {
		if req.Text, err = readHandoffText(stdin); err != nil {
			return err
		}
		req.Kind, req.Effect = *kind, *effect
	}
	if writes || op == "claim" {
		if req.Event = strings.TrimSpace(*event); req.Event == "" {
			req.Event = newHandoffEventID()
		}
	}
	if op == "claim" || op == "ask" || op == "done" || op == "report" && *kind == "checkpoint" {
		for _, repo := range handoffwatch.RepoState(ctx, dir) {
			req.Repos = append(req.Repos, bridge.MissionRepoState(repo))
		}
	}
	var response bridge.HandoffResponse
	raw, err := callHandoffPatiently(ctx, *configPath, op, req, &response)
	if err != nil {
		if req.Event != "" {
			return fmt.Errorf("%w\n事件 ID：%s（重试时加 --event %s，不会记两次）", err, req.Event, req.Event)
		}
		return err
	}
	if *asJSON {
		if err := writeMissionJSON(stdout, raw); err != nil {
			return err
		}
	} else {
		writeHandoffText(stdout, &response)
	}
	switch response.Status {
	case "accepted", "duplicate", "finished", "timeout":
		return nil
	case "throttled":
		if op == "report" {
			return nil
		}
	}
	return fmt.Errorf("handoff %s: %s", op, handoffStatus(&response))
}

func flagWasSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

func newHandoffEventID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "ev_" + hex.EncodeToString(b)
}

func handoffStatus(response *bridge.HandoffResponse) string {
	if response.Reason != "" && response.Reason != response.Status {
		return response.Status + "/" + response.Reason
	}
	return response.Status
}

var handoffStatusText = map[string]string{
	"accepted":            "已记下",
	"duplicate":           "已经记过了（同一个事件 ID），没有再记一次",
	"conflict":            "这个事件 ID 已经记过别的内容，没有覆盖；换一个事件 ID 再报",
	"stale":               "有你还没读到的新内容，这次没有收。先运行 cc-stand handoff show，再决定要不要重报",
	"checkpoint_required": "提问之前先存一个检查点：cc-stand handoff report --kind checkpoint --stdin",
	"throttled":           "太频繁了：进度已经记下，但不会马上转告；提问没有收，先等已有问题的回答",
	"finished":            "结果已经交过了，在等本人看",
	"timeout":             "还没有新内容",
	"refused":             "没有接受",
}

func writeHandoffText(stdout io.Writer, response *bridge.HandoffResponse) {
	switch {
	case response.Message != "":
		_, _ = fmt.Fprintln(stdout, response.Message)
	case response.Pack != nil:
		_, _ = fmt.Fprint(stdout, response.Pack.Text())
	default:
		_, _ = fmt.Fprintln(stdout, handoffStatusText[response.Status])
	}
	switch response.Control {
	case "reload":
		if response.Status == "accepted" {
			_, _ = fmt.Fprintln(stdout, "有新的内容，请运行 cc-stand handoff show 重新读。")
		}
	case "stop":
		_, _ = fmt.Fprintln(stdout, "stop：立刻停下。")
	}
}

func callHandoff(ctx context.Context, configPath, op string, req any) ([]byte, error) {
	res, err := doAPIRequestContext(ctx, handoffHTTPClient, configPath, http.MethodPost, "/api/internal/handoff/"+op, req, nil)
	switch {
	case err != nil:
		return nil, fmt.Errorf("%w: %w", handoffwatch.ErrUnavailable, err)
	case res.Status == http.StatusServiceUnavailable:
		return nil, fmt.Errorf("%w: %w", handoffwatch.ErrUnavailable, res.apiError())
	case res.Status < 200 || res.Status >= 300:
		return nil, res.apiError()
	}
	return res.Body, nil
}

// callHandoffPatiently：cc-stand 重启的那一会儿用同一个请求重试，事件 ID 不变，所以不会记两次。
func callHandoffPatiently(ctx context.Context, configPath, op string, req, response any) ([]byte, error) {
	deadline := time.Now().Add(handoffRetryFor)
	for {
		raw, err := callHandoff(ctx, configPath, op, req)
		if err == nil {
			return raw, json.Unmarshal(raw, response)
		}
		if !errors.Is(err, handoffwatch.ErrUnavailable) || ctx.Err() != nil || time.Now().After(deadline) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(time.Second):
		}
	}
}

type handoffWatchBridge struct{ configPath string }

func (b handoffWatchBridge) Call(ctx context.Context, op string, req handoffwatch.Request) (*handoffwatch.Response, error) {
	raw, err := callHandoff(ctx, b.configPath, op, req)
	if err != nil {
		return nil, err
	}
	var response handoffwatch.Response
	return &response, json.Unmarshal(raw, &response)
}

func runHandoffWatch(args []string, stdout io.Writer) error {
	if strings.TrimSpace(os.Getenv(handoffRunEnv)) != "" {
		return errors.New("值守起的回合里不能再起值守")
	}
	var command []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, command = args[:i], args[i+1:]
	}
	fs := flag.NewFlagSet("handoff watch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	handoff := fs.String("handoff", "", "handoff ID, once claimed")
	runTimeout := fs.Duration("run-timeout", handoffwatch.DefaultRunTimeout, "how long one run may take")
	minInterval := fs.Duration("min-interval", handoffwatch.DefaultMinInterval, "pause between two runs")
	if err := parseCLIArgs(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, handoffUsage)
			return nil
		}
		return err
	}
	if len(command) == 0 || fs.NArg() > 1 || (fs.NArg() == 1) == (*handoff != "") || *runTimeout <= 0 || *minInterval < 0 {
		return errors.New("usage: cc-stand handoff watch <接手码>|--handoff <交接 ID> [--run-timeout 60m] [--min-interval 1m] -- <命令…>")
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	config, err := filepath.Abs(*configPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	watcher := handoffwatch.Watcher{
		Bridge: handoffWatchBridge{config}, Handoff: *handoff, Code: fs.Arg(0), Dir: dir, Repos: handoffwatch.RepoState(ctx, dir),
		Command: command, RunTimeout: *runTimeout, MinInterval: *minInterval,
		Env: func(handoffID, runID string) []string {
			return handoffRunEnviron(os.Environ(), config, handoffID, runID)
		},
		Stdout: os.Stdout, Stderr: os.Stderr, Log: stdout,
	}
	err = watcher.Run(ctx)
	var stopped *handoffwatch.Stopped
	if errors.As(err, &stopped) && !stopped.Failed() {
		_, _ = fmt.Fprintln(stdout, "[值守] 停止："+stopped.Error())
		return nil
	}
	if err == nil {
		_, _ = fmt.Fprintln(stdout, "[值守] 已停止")
	}
	return err
}

// handoffRunEnviron 是一个回合的环境：带上交接和回合标识，去掉本人的控制令牌和别的轮次身份。
func handoffRunEnviron(environ []string, config, handoffID, runID string) []string {
	drop := []string{
		bridge.OwnerControlTokenEnv, bridge.ProxySubscriptionEnv, bridge.ProxyTurnCapabilityEnv,
		bridge.ExecIDEnv, bridge.ExecHistoryCapabilityEnv, handoffIDEnv, handoffRunEnv, "CC_STAND_CONFIG",
	}
	env := slices.DeleteFunc(slices.Clone(environ), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(drop, name)
	})
	return append(env, handoffIDEnv+"="+handoffID, handoffRunEnv+"="+runID, "CC_STAND_CONFIG="+config)
}
