package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/a2a"
	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

const staleTurnControlExitCode = 75

var errStaleTurnControl = errors.New("stale_turn")

func runReply(args []string) {
	if err := runReplyCommand(args, os.Stdin, os.Stdout); err != nil {
		if errors.Is(err, errStaleTurnControl) {
			// A stale implicit action is rejected, but its exact-turn fence lets
			// bridge classify the provider ToolResult as an internal supersede
			// control. Keep stderr empty so stale_turn never becomes model text.
			os.Exit(staleTurnControlExitCode)
		}
		if errors.Is(err, errLossyOutboundStdin) {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		log.Fatal(err)
	}
}

func runReplyCommand(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("reply", flag.ExitOnError)
	reviewBasisFlag := fs.String("review-basis", "", "internal review notes; never sent with the reply")
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	useStdin := fs.Bool("stdin", false, "read content from stdin")
	itemFlag := fs.String("item", "", "explicit inbox item id (debug/compatibility)")
	continueTurn := fs.Bool("continue", false, "send a non-terminal progress reply and keep the current turn open")
	draft := fs.Bool("draft", false, "force draft mode (skip auto-send, require human approval)")
	atSender := fs.Bool("at-sender", false, "@ the original message sender in group chat reply")
	quote := fs.Bool("quote", false, "quote the original message in reply")
	messageID := fs.String("message-id", "", "target message_id when quoting or mentioning a sender")
	var atOpenIDs repeatedStringFlag
	fs.Var(&atOpenIDs, "at-open-id", "@ a DingTalk member by openDingTalkId; repeatable and requires allow_extended_send")
	_ = fs.Parse(args)

	basis, basisErr := bridge.NormalizeReviewBasis(*reviewBasisFlag)
	if basisErr != nil {
		return basisErr
	}
	positional := fs.Args()
	if *continueTurn && *draft {
		return fmt.Errorf("--continue cannot be used with --draft")
	}
	itemID := strings.TrimSpace(*itemFlag)
	implicit := itemID == "" && hasImplicitProxyContext() && *useStdin && len(positional) == 0
	var implicitRevision int64
	contentArgs := positional
	if implicit {
		turn, err := resolveImplicitProxyTurn(*configPath)
		if err != nil {
			return sanitizeTurnContextError(err)
		}
		itemID = turn.ItemID
		implicitRevision = turn.Revision
	} else if itemID == "" {
		if len(positional) < 1 {
			return fmt.Errorf("usage: cc-stand reply [--continue] [-draft] [-quote] -stdin [--item <item_id>]")
		}
		itemID = positional[0]
		contentArgs = positional[1:]
	}

	var content string
	if *useStdin {
		data, err := readNormalizedStdin(stdin)
		if err != nil {
			return fmt.Errorf("read stdin: %w", err)
		}
		if err := validateOutboundStdin(data); err != nil {
			return err
		}
		content = strings.TrimSpace(string(data))
	} else if len(contentArgs) > 0 {
		content = strings.Join(contentArgs, " ")
	} else {
		return fmt.Errorf("content is required (pass as argument or use --stdin)")
	}

	body := map[string]any{
		"item_id": itemID,
		"content": content,
	}
	if basis != "" {
		body["review_basis"] = basis
	}
	if implicit {
		body["implicit_turn"] = true
	}
	if *continueTurn {
		body["continue_turn"] = true
	}
	if implicitRevision > 0 {
		body["revision"] = implicitRevision
	}
	if *draft {
		body["force_draft"] = "true"
	}
	if *atSender {
		body["at_sender"] = true
	}
	if strings.TrimSpace(*messageID) != "" {
		body["message_id"] = strings.TrimSpace(*messageID)
	}
	if len(atOpenIDs) > 0 {
		body["at_open_ids"] = []string(atOpenIDs)
	}
	if *quote {
		body["quote"] = true
	}
	data, err := postInternal(*configPath, "/api/internal/reply", body)
	if err != nil {
		if implicit {
			return sanitizeTurnContextError(err)
		}
		return err
	}
	fmt.Fprintln(stdout, strings.TrimSpace(string(data)))
	return nil
}

func sanitizeTurnContextError(err error) error {
	if err == nil {
		return nil
	}
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "stale_revision") || strings.Contains(message, "stale_plan"):
		// Preserve P26's typed control signal: the command wrapper emits its
		// dedicated empty-stderr exit code and bridge records turn_superseded.
		return errStaleTurnControl
	case strings.Contains(message, "message_id") && (strings.Contains(message, "not found") || strings.Contains(message, "unknown_message_id")):
		return errors.New("invalid_message_id")
	case strings.Contains(message, "turn_context_unavailable") || strings.Contains(message, "context unavailable") ||
		strings.Contains(message, "no active proxy round") || strings.Contains(message, "subscription") && strings.Contains(message, "not found"):
		return errors.New("implicit_turn_context_missing: no active subscription turn is available; wait for a current Proxy turn")
	case strings.Contains(message, "turn_context_forbidden"):
		return errors.New("implicit_turn_forbidden: this turn cannot use subscription reply or action tools")
	case strings.Contains(message, "stale_turn") || strings.Contains(message, "turn_context_mismatch") ||
		strings.Contains(message, "inbox item") && strings.Contains(message, "not found"):
		// Do not translate this class to stale_turn here. P26 owns stale-turn
		// scheduling/re-entry; this issue only makes the visible error distinct.
		return errors.New("implicit_turn_context_expired: this implicit turn is no longer current; stop and wait for fresh context")
	case strings.Contains(message, "interrupted"):
		return errors.New("turn_interrupted")
	case strings.Contains(message, "unknown delivery") || strings.Contains(message, "may have completed") ||
		strings.Contains(message, "reconcile delivery") || strings.Contains(message, "sent state could not be persisted"):
		return errors.New("implicit_turn_delivery_unknown: delivery may have completed; do not retry until the user verifies the external result")
	case strings.Contains(message, "load config:") || strings.Contains(message, "request failed:") ||
		strings.Contains(message, "context deadline exceeded") || strings.Contains(message, "connection refused") ||
		strings.Contains(message, "server error (502)") || strings.Contains(message, "server error (503)") || strings.Contains(message, "server error (504)"):
		return errors.New("implicit_turn_service_unavailable: cc-stand could not serve the operation; check the local server or configuration and retry")
	case strings.Contains(message, "parse response:") || strings.Contains(message, "decode implicit action result:") ||
		strings.Contains(message, "proxy context returned an invalid"):
		return errors.New("implicit_turn_protocol_error: cc-stand returned an invalid internal response; check CLI and server versions")
	case strings.Contains(message, "server error (400)") || strings.Contains(message, "invalid action plan") ||
		strings.Contains(message, "is required") || strings.Contains(message, "requires exactly") ||
		strings.Contains(message, "cannot force") || strings.Contains(message, "unsupported turn outcome"):
		return errors.New("implicit_turn_request_invalid: the operation was rejected; correct the request and retry")
	default:
		return errors.New("implicit_turn_operation_failed: the operation could not be completed; inspect current state before retrying")
	}
}

func runReact(args []string) {
	runEmoji(args, false)
}

func runUnreact(args []string) {
	runEmoji(args, true)
}

func runReactText(args []string) {
	if err := runReactTextCommand(args, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func runReactTextCommand(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("react-text", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	itemFlag := fs.String("item", "", "explicit inbox item id (debug/compatibility)")
	messageID := fs.String("message-id", "", "目标消息 ID（可来自当前会话历史）")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: cc-stand react-text <item_id> <short text with emoji, at most 9 Unicode characters>")
		fmt.Fprintln(fs.Output(), "example: cc-stand react-text <item_id> \"这是秘密🤭\"")
		fmt.Fprintln(fs.Output())
		fs.PrintDefaults()
	}
	if helped, err := parseContinue(fs, args); helped || err != nil {
		return err
	}

	positional := fs.Args()
	itemID := strings.TrimSpace(*itemFlag)
	textArgs := positional
	implicit := false
	var revision int64
	if itemID == "" && len(positional) == 1 && hasImplicitProxyContext() {
		if err := requireImplicitReactionMessageID(*messageID); err != nil {
			return err
		}
		turn, err := resolveImplicitProxyTurn(*configPath)
		if err != nil {
			return sanitizeTurnContextError(err)
		}
		implicit = true
		itemID = turn.ItemID
		revision = turn.Revision
	} else if itemID == "" && len(positional) >= 2 {
		itemID = positional[0]
		textArgs = positional[1:]
	}
	if itemID == "" || len(textArgs) == 0 {
		return fmt.Errorf("usage: cc-stand react-text [--item <item_id>] [--message-id <message_id>] <short text with emoji>")
	}
	body := map[string]any{
		"item_id":    itemID,
		"message_id": strings.TrimSpace(*messageID),
		"text":       strings.Join(textArgs, " "),
	}
	if revision > 0 {
		body["revision"] = revision
		body["implicit_turn"] = true
	}
	data, err := postInternal(*configPath, "/api/internal/react-text", body)
	if err != nil {
		if implicit {
			return sanitizeTurnContextError(err)
		}
		return err
	}
	_, err = fmt.Fprintln(stdout, strings.TrimSpace(string(data)))
	return err
}

func runEmoji(args []string, remove bool) {
	if err := runEmojiCommand(args, remove, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func runEmojiCommand(args []string, remove bool, stdout io.Writer) error {
	command := "react"
	path := "/api/internal/react"
	if remove {
		command = "unreact"
		path = "/api/internal/unreact"
	}
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	itemFlag := fs.String("item", "", "explicit inbox item id (debug/compatibility)")
	messageID := fs.String("message-id", "", "目标消息 ID（可来自当前会话历史）")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "usage: cc-stand %s [-message-id <message_id>] <item_id> <emoji>\n\n", command)
		fmt.Fprintln(fs.Output(), "emoji must be one of DingTalk's default emoji names:")
		fmt.Fprintln(fs.Output(), wrapWords(dingtalkdws.DefaultEmojiNames(), 88))
		fmt.Fprintln(fs.Output())
		fs.PrintDefaults()
	}
	if helped, err := parseContinue(fs, args); helped || err != nil {
		return err
	}

	positional := fs.Args()
	itemID := strings.TrimSpace(*itemFlag)
	emojiArgs := positional
	implicit := false
	var revision int64
	if itemID == "" && len(positional) == 1 && hasImplicitProxyContext() {
		if err := requireImplicitReactionMessageID(*messageID); err != nil {
			return err
		}
		turn, err := resolveImplicitProxyTurn(*configPath)
		if err != nil {
			return sanitizeTurnContextError(err)
		}
		implicit = true
		itemID = turn.ItemID
		revision = turn.Revision
	} else if itemID == "" && len(positional) >= 2 {
		itemID = positional[0]
		emojiArgs = positional[1:]
	}
	if itemID == "" || len(emojiArgs) == 0 {
		return fmt.Errorf("usage: cc-stand %s [--item <item_id>] [--message-id <message_id>] <emoji>", command)
	}
	body := map[string]any{
		"item_id":    itemID,
		"message_id": strings.TrimSpace(*messageID),
		"emoji":      strings.Join(emojiArgs, " "),
	}
	if revision > 0 {
		body["revision"] = revision
		body["implicit_turn"] = true
	}
	data, err := postInternal(*configPath, path, body)
	if err != nil {
		if implicit {
			return sanitizeTurnContextError(err)
		}
		return err
	}
	_, err = fmt.Fprintln(stdout, strings.TrimSpace(string(data)))
	return err
}

func requireImplicitReactionMessageID(messageID string) error {
	if strings.TrimSpace(messageID) == "" {
		return fmt.Errorf("--message-id is required for reactions in a subscription turn")
	}
	return nil
}

func wrapWords(words []string, width int) string {
	var b strings.Builder
	lineLen := 0
	for i, word := range words {
		sep := ""
		if i > 0 {
			sep = "、"
		}
		nextLen := len([]rune(sep + word))
		if lineLen > 0 && lineLen+nextLen > width {
			b.WriteByte('\n')
			sep = ""
			lineLen = 0
			nextLen = len([]rune(word))
		}
		b.WriteString(sep)
		b.WriteString(word)
		lineLen += nextLen
	}
	return b.String()
}

func runExecute(args []string) {
	fs := flag.NewFlagSet("execute", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	detach := fs.Bool("detach", false, "run execution in a detached child process")
	preparedStartStdin := fs.Bool("prepared-start-stdin", false, "read a bridge-prepared execution start from stdin (internal)")
	selfRegisterProcess := fs.Bool("self-register-process", false, "register and renew the detached execution lease (internal)")
	logPath := fs.String("log", "", "log path for --detach")
	itemFlag := fs.String("item", "", "explicit inbox item id (optional; defaults to current active proxy round)")
	revisionFlag := fs.Int64("revision", 0, "explicit/debug expected turn revision")
	newSession := fs.Bool("new", false, "create a saved execution session")
	agentFlag := fs.String("agent", "", "configured agent name or unique type for a new execution session")
	sessionIDFlag := fs.String("id", "", "existing execution session id to reuse")
	externalSessionIDFlag := fs.String("external", "", "provider-native session id to adopt and continue")
	nameFlag := fs.String("name", "", "execution session name for --new or --fork")
	forkFlag := fs.String("fork", "", "fork an existing execution session id")
	ephemeralFlag := fs.Bool("ephemeral", false, "run in a disposable execution session")
	_ = fs.Parse(args)

	positional := fs.Args()
	if len(positional) < 1 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand execute [--detach] [--item <item_id>] <task>")
		fmt.Fprintln(os.Stderr, "       cc-stand execute [--detach] <item_id> <task>  # legacy")
		os.Exit(2)
	}
	itemID, taskArgs := resolveExecuteCLIArgs(*itemFlag, positional, strings.TrimSpace(os.Getenv("CC_STAND_PROXY_SUBSCRIPTION_ID")) != "")
	task := strings.Join(taskArgs, " ")

	if *detach {
		if *preparedStartStdin {
			log.Fatal("--prepared-start-stdin cannot be used with --detach")
		}
		result, err := executeDetached(*configPath, itemID, task, *logPath, executeCLIOptions{
			Revision:          *revisionFlag,
			New:               *newSession,
			Agent:             *agentFlag,
			SessionID:         *sessionIDFlag,
			ExternalSessionID: *externalSessionIDFlag,
			Name:              *nameFlag,
			ForkSessionID:     *forkFlag,
			Ephemeral:         *ephemeralFlag,
		})
		if err != nil {
			log.Fatal(err)
		}
		out, _ := json.Marshal(result)
		fmt.Println(string(out))
		return
	}
	var preparedStart *executeStartResponse
	if *preparedStartStdin {
		var start executeStartResponse
		decoder := json.NewDecoder(os.Stdin)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&start); err != nil {
			log.Fatalf("read prepared execution start: %v", err)
		}
		preparedStart = &start
	}
	execCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stopSignals()
	var onLeaseLost func(error)
	if *selfRegisterProcess {
		onLeaseLost = func(cause error) {
			fmt.Fprintf(os.Stderr, "detached execution lease lost: %v\n", cause)
			os.Exit(1)
		}
	}
	if err := executeForeground(execCtx, *configPath, itemID, task, os.Stdout, executeCLIOptions{
		Revision:          *revisionFlag,
		New:               *newSession,
		Agent:             *agentFlag,
		SessionID:         *sessionIDFlag,
		ExternalSessionID: *externalSessionIDFlag,
		Name:              *nameFlag,
		ForkSessionID:     *forkFlag,
		Ephemeral:         *ephemeralFlag,
		PreparedStart:     preparedStart,
		SelfRegister:      true, // Foreground and detached runs both maintain a bridge lease.
		OnLeaseLost:       onLeaseLost,
	}); err != nil {
		log.Fatal(err)
	}
}

func resolveExecuteCLIArgs(explicitItemID string, positional []string, implicitProxyContext bool) (string, []string) {
	itemID := strings.TrimSpace(explicitItemID)
	taskArgs := positional
	if itemID == "" && !implicitProxyContext && len(positional) >= 2 {
		itemID = positional[0]
		taskArgs = positional[1:]
	}
	return itemID, taskArgs
}

func runProgress(args []string) {
	if err := runProgressCommand(args, os.Stdout); err != nil {
		fatalErr(err)
	}
}

func runProgressCommand(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("progress", flag.ContinueOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	itemID := fs.String("item", strings.TrimSpace(os.Getenv("CC_STAND_EXEC_ITEM_ID")), "origin inbox item id")
	execID := fs.String("exec-id", strings.TrimSpace(os.Getenv("CC_STAND_EXEC_ID")), "execution id")
	sessionID := fs.String("session-id", strings.TrimSpace(os.Getenv("CC_STAND_EXEC_SESSION_ID")), "execution session id")
	legacySequence := fs.Int64("sequence", 0, "deprecated: sequence is allocated by bridge")
	kind := fs.String("kind", "", "milestone or input_required")
	summary := fs.String("summary", "", "verified milestone or required input")
	if helped, err := parseContinue(fs, args); helped || err != nil {
		return err
	}
	if strings.TrimSpace(*summary) == "" && len(fs.Args()) > 0 {
		*summary = strings.Join(fs.Args(), " ")
	}
	if (strings.TrimSpace(*itemID) == "") != (strings.TrimSpace(*execID) == "") {
		return fmt.Errorf("execution 环境绑定不完整；item 与 exec-id 必须同时提供")
	}
	if (*execID == "" && strings.TrimSpace(*sessionID) == "") || strings.TrimSpace(*kind) == "" || strings.TrimSpace(*summary) == "" {
		return fmt.Errorf("usage: cc-stand progress [--session-id <session>] --kind <milestone|input_required> --summary <text>")
	}
	var result bridge.ExternalExecuteProgressResult
	ctx, cancel := context.WithTimeout(context.Background(), executionLeaseRequestLimit)
	defer cancel()
	if err := postInternalJSONContext(ctx, *configPath, "/api/internal/execute/progress", bridge.ExternalExecuteProgressRequest{
		ItemID: *itemID, ExecID: *execID, SessionID: *sessionID, Sequence: *legacySequence,
		Kind: bridge.ExecutionProgressKind(strings.TrimSpace(*kind)), Summary: *summary,
	}, &result); err != nil {
		return fmt.Errorf("上报执行进度失败: %w", err)
	}
	return json.NewEncoder(out).Encode(result)
}

func runExecution(args []string) {
	if len(args) >= 1 && cliHelpToken(args[0]) {
		fmt.Fprintln(os.Stderr, "usage: cc-stand execution <list|status|history|interrupt> [--id <session_id>]")
		return
	}
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand execution <list|status|history|interrupt> [--id <session_id>]")
		os.Exit(2)
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("execution list", flag.ExitOnError)
		configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
		_ = fs.Parse(args[1:])
		data, err := postInternal(*configPath, "/api/internal/execution/list", map[string]string{})
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(strings.TrimSpace(string(data)))
	case "status":
		runExecutionSessionQuery(args[1:], "/api/internal/execution/status", "execution status")
	case "history":
		runExecutionSessionQuery(args[1:], "/api/internal/execution/history", "execution history")
	case "interrupt", "stop", "pause":
		runExecutionInterrupt(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown execution command %q\n", args[0])
		os.Exit(2)
	}
}

func runExecutionInterrupt(args []string) {
	fs := flag.NewFlagSet("execution interrupt", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	mustParseCLIArgs(fs, args)
	sessionID := strings.TrimSpace(firstPositional(fs.Args()))
	if sessionID == "" {
		fmt.Fprintln(os.Stderr, "usage: cc-stand execution interrupt <session_id>")
		os.Exit(2)
	}
	data, err := interruptExecutionSession(*configPath, sessionID)
	if err != nil {
		fatalErr(err)
	}
	fmt.Println(strings.TrimSpace(string(data)))
}

func interruptExecutionSession(configPath, sessionID string) ([]byte, error) {
	return postInternal(configPath, "/api/internal/execution/interrupt", map[string]string{
		"session_id": strings.TrimSpace(sessionID),
	})
}

func runExecutionSessionQuery(args []string, path, name string) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	sessionID := fs.String("id", "", "execution session id")
	_ = fs.Parse(args)
	if *sessionID == "" && len(fs.Args()) > 0 {
		*sessionID = fs.Args()[0]
	}
	if strings.TrimSpace(*sessionID) == "" {
		fmt.Fprintf(os.Stderr, "usage: cc-stand %s --id <session_id>\n", name)
		os.Exit(2)
	}
	data, err := postInternal(*configPath, path, map[string]string{"session_id": strings.TrimSpace(*sessionID)})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(strings.TrimSpace(string(data)))
}

func runIgnore(args []string) {
	if err := runIgnoreCommand(args, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func runIgnoreCommand(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("ignore", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	itemFlag := fs.String("item", "", "explicit inbox item id (debug/compatibility)")
	if helped, err := parseContinue(fs, args); helped || err != nil {
		return err
	}

	positional := fs.Args()
	itemID := strings.TrimSpace(*itemFlag)
	var implicitRevision int64
	reasonArgs := positional
	implicitContext := hasImplicitProxyContext()
	if itemID == "" && len(positional) > 0 && !implicitContext {
		itemID = positional[0]
		reasonArgs = positional[1:]
	}
	if itemID == "" && implicitContext {
		turn, err := resolveImplicitProxyTurn(*configPath)
		if err != nil {
			return sanitizeTurnContextError(err)
		}
		itemID = turn.ItemID
		implicitRevision = turn.Revision
	}
	if itemID == "" {
		return fmt.Errorf("usage: cc-stand ignore [--item <item_id>] [reason]")
	}
	reason := ""
	if len(reasonArgs) > 0 {
		reason = strings.Join(reasonArgs, " ")
	}

	body := map[string]any{
		"item_id": itemID,
		"reason":  reason,
	}
	if implicitRevision > 0 {
		body["revision"] = implicitRevision
		body["implicit_turn"] = true
	}
	data, err := postInternal(*configPath, "/api/internal/ignore", body)
	if err != nil {
		if implicitRevision > 0 {
			return sanitizeTurnContextError(err)
		}
		return err
	}
	_, err = fmt.Fprintln(stdout, strings.TrimSpace(string(data)))
	return err
}

func looksLikeGeneratedInboxItemID(value string) bool {
	value = strings.TrimSpace(value)
	marker := strings.LastIndex(value, "-r")
	if marker <= 0 {
		return false
	}
	parts := strings.Split(value[marker+2:], "-")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return false
	}
	for _, part := range parts[:2] {
		for _, r := range part {
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'z')) {
				return false
			}
		}
	}
	return true
}

func runNotify(args []string) {
	fs := flag.NewFlagSet("notify", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	_ = fs.Parse(args)

	positional := fs.Args()
	if len(positional) < 2 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand notify <title> <body>")
		os.Exit(2)
	}
	title := positional[0]
	body := strings.Join(positional[1:], " ")

	resp := callInternal(*configPath, "/api/notify", map[string]string{
		"title": title,
		"body":  body,
	})
	fmt.Println(resp)
}

func runHistory(args []string) {
	fs := flag.NewFlagSet("history", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	limit := fs.Int("limit", 20, "max messages to return")
	after := fs.Int64("after", 0, "only return messages after this unix timestamp (seconds)")
	before := fs.Int64("before", 0, "only return messages before this unix timestamp (seconds)")
	mustParseCLIArgs(fs, args)

	// Exactly one positional: `history <sub> --limit 50` used to stop parsing at
	// the subscription id, silently returning the default 20 rows while the usage
	// string right below advertised the flag-after-id form. Extra positionals are
	// therefore an error, not something to ignore.
	positional := fs.Args()
	if len(positional) != 1 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand history <subscription_id> [--limit N] [--after TIMESTAMP] [--before TIMESTAMP]")
		os.Exit(2)
	}
	subID := positional[0]

	// Convert seconds to milliseconds for the API
	afterMilli := *after * 1000
	beforeMilli := *before * 1000

	body := map[string]any{
		"subscription_id": subID,
		"limit":           *limit,
	}
	if afterMilli > 0 {
		body["after_milli"] = afterMilli
	}
	if beforeMilli > 0 {
		body["before_milli"] = beforeMilli
	}

	payload, err := json.Marshal(body)
	if err != nil {
		log.Fatalf("marshal body: %v", err)
	}
	// Resolve through the shared helper instead of hand-rolling the URL. The old
	// `"http://" + host` concatenation ignored CC_STAND_ADDR (which every other
	// CLI verb honours ahead of config) and turned a full-URL server_addr into
	// "http://http//…". The local variable is not named `url` so it cannot shadow
	// the net/url package.
	endpoint := internalURL(serverBaseAddr(*configPath), "/api/internal/history")
	resp, err := http.Post(endpoint, "application/json", bytes.NewReader(payload)) //nolint:gosec
	if err != nil {
		log.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		log.Fatalf("server error (%d): %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}

	var result struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		log.Fatalf("parse response: %v", err)
	}
	fmt.Print(result.Content)
}

func runRich(args []string) {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand rich <list|read|search> ...")
		os.Exit(2)
	}
	if cliHelpToken(args[0]) {
		fmt.Fprintln(os.Stderr, "usage: cc-stand rich <list|read|search> ...")
		return
	}
	switch args[0] {
	case "list":
		runRichList(args[1:])
	case "read":
		runRichRead(args[1:])
	case "search":
		runRichSearch(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown rich command %q\n", args[0])
		os.Exit(2)
	}
}

func runRichList(args []string) {
	if err := runRichListCommand(args, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func runRichListCommand(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("rich list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	format := fs.String("format", "text", "output format: text|json")
	itemFlag := fs.String("item", "", "explicit inbox item id (debug/compatibility)")
	if helped, err := parseContinue(fs, args); helped || err != nil {
		return err
	}
	itemID := strings.TrimSpace(*itemFlag)
	implicit := false
	if itemID == "" && len(fs.Args()) == 0 && hasImplicitProxyContext() {
		turn, err := resolveImplicitProxyTurn(*configPath)
		if err != nil {
			return sanitizeTurnContextError(err)
		}
		implicit = true
		itemID = turn.ItemID
	} else if itemID == "" && len(fs.Args()) == 1 {
		itemID = fs.Args()[0]
	}
	if itemID == "" || (strings.TrimSpace(*itemFlag) != "" && len(fs.Args()) != 0) || len(fs.Args()) > 1 {
		return fmt.Errorf("usage: cc-stand rich list [--item <item_id>] [--format json]")
	}
	data, err := postInternal(*configPath, "/api/internal/rich/list", map[string]any{
		"item_id":       itemID,
		"format":        *format,
		"implicit_turn": implicit,
	})
	if err != nil {
		if implicit {
			return sanitizeTurnContextError(err)
		}
		return err
	}
	return printInternalContentTo(stdout, data, *format)
}

func runRichRead(args []string) {
	if err := runRichReadCommand(args, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func runRichReadCommand(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("rich read", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	instance := fs.String("platform", "", "platform instance for direct resource access")
	account := fs.String("account", "", "platform account for direct resource access")
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	format := fs.String("format", "text", "output format: text|json")
	subID := fs.String("subscription", "", "subscription id for history message lookup")
	msgID := fs.String("message", "", "message id for history message lookup")
	minutesID := fs.String("minutes-id", "", "DingTalk minutes taskUuid")
	docNode := fs.String("doc-node", "", "DingTalk document node ID or URL")
	itemFlag := fs.String("item", "", "explicit inbox item id (debug/compatibility)")
	refresh := fs.Bool("refresh", false, "refresh cached content")
	full := fs.Bool("full", false, "read more transcription pages when supported")
	if helped, err := parseContinue(fs, args); helped || err != nil {
		return err
	}
	pos := fs.Args()
	implicit := false
	body := map[string]any{
		"platform": *instance,
		"account":  *account,
		"format":   *format,
		"refresh":  *refresh,
		"full":     *full,
	}
	if *minutesID != "" || *docNode != "" {
		if (*minutesID != "" && *docNode != "") || *subID != "" || *msgID != "" || len(pos) != 0 {
			return fmt.Errorf("usage: cc-stand rich read --minutes-id <taskUuid> [--refresh] [--full] [--format json]")
		}
		if *minutesID != "" {
			body["minutes_id"] = *minutesID
		} else {
			body["doc_node"] = *docNode
		}
	} else if *subID != "" || *msgID != "" {
		if *subID == "" || *msgID == "" || len(pos) < 1 {
			return fmt.Errorf("usage: cc-stand rich read --subscription <sub_id> --message <message_id> <ref_id>")
		}
		body["subscription_id"] = *subID
		body["message_id"] = *msgID
		body["ref_id"] = pos[0]
	} else {
		itemID := strings.TrimSpace(*itemFlag)
		handle := ""
		if itemID == "" && len(pos) == 1 && hasImplicitProxyContext() {
			turn, err := resolveImplicitProxyTurn(*configPath)
			if err != nil {
				return sanitizeTurnContextError(err)
			}
			implicit = true
			itemID = turn.ItemID
			handle = pos[0]
		} else if itemID == "" && len(pos) == 2 {
			itemID, handle = pos[0], pos[1]
		} else if itemID != "" && len(pos) == 1 {
			handle = pos[0]
		}
		if itemID == "" || strings.TrimSpace(handle) == "" {
			return fmt.Errorf("usage: cc-stand rich read [--item <item_id>] <handle> [--refresh] [--full] [--format json]")
		}
		body["item_id"] = itemID
		body["handle"] = handle
	}
	data, err := postInternal(*configPath, "/api/internal/rich/read", body)
	if err != nil {
		if implicit {
			return sanitizeTurnContextError(err)
		}
		return err
	}
	return printInternalContentTo(stdout, data, *format)
}

func runRichSearch(args []string) {
	fs := flag.NewFlagSet("rich search", flag.ExitOnError)
	instance := fs.String("platform", "", "platform instance for direct resource access")
	account := fs.String("account", "", "platform account for direct resource access")
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	format := fs.String("format", "text", "output format: text|json")
	limit := fs.Int("limit", 10, "max candidates")
	flagArgs, pos, err := splitRichSearchArgs(args)
	if errors.Is(err, errRichSearchHelp) {
		fmt.Fprintln(os.Stderr, "usage: cc-stand rich search <doc|minutes> <query> [--limit N] [--format json]")
		fs.SetOutput(os.Stderr)
		fs.PrintDefaults()
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, "usage: cc-stand rich search <doc|minutes> <query> [--limit N] [--format json]")
		os.Exit(2)
	}
	_ = fs.Parse(flagArgs)
	if len(pos) < 2 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand rich search <doc|minutes> <query> [--limit N] [--format json]")
		os.Exit(2)
	}
	data, err := postInternal(*configPath, "/api/internal/rich/search", map[string]any{
		"platform": *instance,
		"account":  *account,
		"kind":     pos[0],
		"query":    strings.Join(pos[1:], " "),
		"limit":    *limit,
		"format":   *format,
	})
	if err != nil {
		log.Fatal(err)
	}
	printInternalContent(data, *format)
}

var errRichSearchHelp = errors.New("rich search help")

func splitRichSearchArgs(args []string) (flagArgs, positional []string, err error) {
	valueFlags := map[string]struct{}{
		"platform": {},
		"account":  {},
		"config":   {},
		"format":   {},
		"limit":    {},
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			positional = append(positional, arg)
			continue
		}
		if cliHelpToken(arg) {
			return nil, nil, errRichSearchHelp
		}
		nameValue := strings.TrimLeft(arg, "-")
		name, value, hasInlineValue := strings.Cut(nameValue, "=")
		if _, ok := valueFlags[name]; !ok {
			return nil, nil, fmt.Errorf("unknown rich search flag %q", arg)
		}
		flagArgs = append(flagArgs, arg)
		if !hasInlineValue {
			if i+1 >= len(args) || (args[i+1] != "-" && strings.HasPrefix(args[i+1], "-")) {
				return nil, nil, fmt.Errorf("rich search flag %q requires a value", arg)
			}
			i++
			value = args[i]
			flagArgs = append(flagArgs, value)
		}
		if err := validateRichSearchFlagValue(name, value); err != nil {
			return nil, nil, err
		}
	}
	return flagArgs, positional, nil
}

func validateRichSearchFlagValue(name, value string) error {
	if value == "" {
		return fmt.Errorf("rich search flag --%s requires a value", name)
	}
	switch name {
	case "format":
		if value != "text" && value != "json" {
			return fmt.Errorf("rich search format must be text or json, got %q", value)
		}
	case "limit":
		limit, err := strconv.Atoi(value)
		if err != nil || limit <= 0 {
			return fmt.Errorf("rich search limit must be a positive integer, got %q", value)
		}
	}
	return nil
}

func printInternalContent(data []byte, format string) {
	if err := printInternalContentTo(os.Stdout, data, format); err != nil {
		log.Fatal(err)
	}
}

func printInternalContentTo(stdout io.Writer, data []byte, format string) error {
	if format == "json" {
		_, err := fmt.Fprintln(stdout, strings.TrimSpace(string(data)))
		return err
	}
	var result struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return fmt.Errorf("parse response: %w", err)
	}
	_, err := fmt.Fprint(stdout, result.Content)
	return err
}

// runA2A is the `cc-stand a2a` client: delegate a task to an A2A agent and print
// the reply. Default target is the local bridge; --target <name> resolves a
// configured external target; --url is an ad-hoc override.
func runA2A(args []string) {
	fs := flag.NewFlagSet("a2a", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	url := fs.String("url", "", "A2A JSON-RPC endpoint (overrides --target and the local bridge)")
	target := fs.String("target", "", "named A2A target from config (a2a.targets)")
	useStdin := fs.Bool("stdin", false, "read the message from stdin")
	card := fs.Bool("card", false, "fetch and print the agent card, then exit")
	_ = fs.Parse(args)

	cfg, err := dingconfig.Load(*configPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	var endpoint, cardURL, bearer string
	switch {
	case *url != "":
		endpoint = *url
	case *target != "":
		t, ok := cfg.A2A.Target(*target)
		if !ok {
			log.Fatalf("a2a target %q not found in config (a2a.targets)", *target)
		}
		endpoint = t.URL
		cardURL = t.CardURL
		bearer = t.AuthToken
	default:
		// local bridge
		addr := cfg.Runtime.ServerAddr
		if addr == "" {
			addr = ":8420"
		}
		host := addr
		if strings.HasPrefix(host, ":") {
			host = "localhost" + host
		}
		endpoint = fmt.Sprintf("http://%s/a2a", host)
		bearer = cfg.A2A.AuthToken
	}

	client := a2a.NewClient(endpoint, bearer)
	ctx := context.Background()

	if *card {
		if cardURL == "" {
			cardURL = strings.TrimRight(endpoint, "/") + "/agent-card.json"
		}
		c, err := client.GetAgentCard(ctx, cardURL)
		if err != nil {
			log.Fatalf("get agent card: %v", err)
		}
		out, _ := json.MarshalIndent(c, "", "  ")
		fmt.Println(string(out))
		return
	}

	var message string
	if *useStdin {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			log.Fatalf("read stdin: %v", err)
		}
		message = strings.TrimSpace(string(data))
	} else {
		positional := fs.Args()
		if len(positional) < 1 {
			fmt.Fprintln(os.Stderr, "usage: cc-stand a2a [--url ENDPOINT] <message>")
			fmt.Fprintln(os.Stderr, "       cc-stand a2a [--url ENDPOINT] --stdin")
			fmt.Fprintln(os.Stderr, "       cc-stand a2a [--url ENDPOINT] --card")
			os.Exit(2)
		}
		message = strings.Join(positional, " ")
	}
	if message == "" {
		log.Fatal("message is required (pass as argument or use --stdin)")
	}

	reply, err := client.SendMessage(ctx, message)
	if err != nil {
		log.Fatalf("a2a send: %v", err)
	}
	fmt.Println(reply)
}

func callInternal(configPath, path string, body any) string {
	data, err := postInternal(configPath, path, body)
	if err != nil {
		log.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

type executeStartResponse struct {
	ItemID                 string                 `json:"item_id"`
	ExecID                 string                 `json:"exec_id"`
	SessionID              string                 `json:"session_id"`
	Name                   string                 `json:"name"`
	Workspace              string                 `json:"workspace"`
	AgentWorkDir           string                 `json:"agent_work_dir"`
	Ephemeral              bool                   `json:"ephemeral"`
	Status                 string                 `json:"status"`
	Prompt                 string                 `json:"prompt"`
	Agent                  dingconfig.AgentConfig `json:"agent"`
	ResumeID               string                 `json:"resume_id"`
	ProviderTransport      string                 `json:"provider_transport"`
	ForkSession            bool                   `json:"fork_session"`
	PromptDeliveryContract string                 `json:"prompt_delivery_contract"`
	DeadlineAt             time.Time              `json:"deadline_at"`
	// Dispatch context mirrored from bridge.ExternalExecuteStart. These are the
	// supported way for an execution agent to learn which subscription, source
	// kind and sender a task belongs to; parsing them back out of the item ID
	// prefix is an implementation detail, not a contract.
	SubscriptionID string `json:"subscription_id"`
	SourceType     string `json:"source_type"`
	SenderRef      string `json:"sender_ref"`
}

type executeCLIOptions struct {
	Revision          int64
	New               bool
	Agent             string
	SessionID         string
	ExternalSessionID string
	Name              string
	ForkSessionID     string
	Ephemeral         bool
	PreparedStart     *executeStartResponse
	SelfRegister      bool
	OnLeaseLost       func(error)
	Timeout           time.Duration
}

const (
	executionTerminalRetryInterval  = 100 * time.Millisecond
	executionTerminalDeliveryLimit  = 10 * time.Second
	executionLeaseRequestLimit      = 3 * time.Second
	executionLeaseRenewFailureLimit = 3
)

var executionLeaseRenewInterval = 5 * time.Second

func executeForeground(ctx context.Context, configPath, itemID, task string, out io.Writer, optArgs ...executeCLIOptions) (err error) {
	opts := executeCLIOptions{}
	if len(optArgs) > 0 {
		opts = optArgs[0]
	}
	implicitTurn := strings.TrimSpace(itemID) == "" && hasImplicitProxyContext() && opts.PreparedStart == nil
	var start executeStartResponse
	defer func() {
		if implicitTurn && err != nil {
			err = sanitizeImplicitExecutionError(err, start.ItemID)
		}
	}()
	cfg, err := dingconfig.Load(configPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	var session agentruntime.AgentSession
	var lastUsage *agentruntime.TokenUsageSnapshot
	terminalSelected := false
	stopLeaseRenewal := func() {}
	reportFailure := func(cause error) {
		if terminalSelected || cause == nil {
			return
		}
		terminalSelected = true
		callbackItemID := strings.TrimSpace(start.ItemID)
		if callbackItemID == "" {
			callbackItemID = strings.TrimSpace(itemID)
		}
		if callbackItemID == "" {
			return
		}
		_ = postExecuteFailure(configPath, callbackItemID, start, cause, agentruntime.FinalTokenUsage(session, lastUsage))
	}
	defer func() {
		if err != nil {
			reportFailure(err)
		}
	}()
	if opts.PreparedStart != nil {
		start = *opts.PreparedStart
	} else {
		if err = requestExecuteStart(configPath, itemID, task, opts, &start); err != nil {
			return err
		}
	}
	if err = validateExecuteStart(start); err != nil {
		return err
	}
	itemID = strings.TrimSpace(start.ItemID)
	execID := strings.TrimSpace(start.ExecID)
	timeout, err := externalExecutionTimeout(start, opts.Timeout)
	if err != nil {
		return err
	}
	timeoutCtx, timeoutCancel := executionTaskContext(ctx, timeout)
	defer timeoutCancel()
	execCtx, cancel := context.WithCancelCause(timeoutCtx)
	var leaseRenewalDone chan struct{}
	stopLeaseRenewal = func() {
		cancel(nil)
		if leaseRenewalDone != nil {
			<-leaseRenewalDone
			leaseRenewalDone = nil
		}
	}
	defer stopLeaseRenewal()
	if opts.SelfRegister {
		registerCtx, cancelRegister := context.WithTimeout(execCtx, executionTerminalDeliveryLimit)
		status, registerErr := registerDetachedProcessStatusContext(registerCtx, configPath, itemID, os.Getpid(), start, timeout)
		cancelRegister()
		if registerErr != nil {
			return fmt.Errorf("register detached execution lease: %w", registerErr)
		}
		if status == "already_finished" {
			terminalSelected = true
			return fmt.Errorf("execution lease %q is already finished", execID)
		}
		leaseRenewalDone = make(chan struct{})
		go func() {
			defer close(leaseRenewalDone)
			renewDetachedExecutionLease(execCtx, cancel, configPath, itemID, start, timeout, opts.OnLeaseLost)
		}()
	}

	agent, err := agentruntime.CreateAgent(start.Agent.Type, start.Agent.ToOptions(cfg.Runtime.DataDir))
	if err != nil {
		return fmt.Errorf("create execution agent: %w", err)
	}
	if injector, ok := agent.(agentruntime.SessionEnvInjector); ok {
		bin := strings.TrimSpace(os.Getenv("CC_STAND_BIN"))
		if bin == "" {
			bin, _ = os.Executable()
		}
		injector.SetSessionEnv([]string{
			bridge.ProxySubscriptionEnv,
			bridge.ProxyTurnCapabilityEnv,
			bridge.OwnerControlTokenEnv,
			"CC_STAND_CONFIG=" + configPath,
			"CC_STAND_BIN=" + bin,
			bridge.ExecItemEnv + "=" + itemID,
			bridge.ExecIDEnv + "=" + execID,
			bridge.ExecSessionEnv + "=" + strings.TrimSpace(start.SessionID),
			// Dispatch context: subscription, source kind and the stable
			// (subscription-scoped, non-reversible) sender handle. All three are
			// injected even when empty, which keeps them distinguishable: an empty
			// subscription id means the server predates this contract, while an
			// empty sender ref alongside a populated subscription id means this
			// round has no single attributable sender and a per-person gate must
			// fail closed.
			bridge.ExecSubscriptionEnv + "=" + strings.TrimSpace(start.SubscriptionID),
			bridge.ExecSourceEnv + "=" + strings.TrimSpace(start.SourceType),
			bridge.ExecSenderEnv + "=" + strings.TrimSpace(start.SenderRef),
		})
	}
	defer agent.Stop()
	if start.ForkSession {
		forker, ok := agent.(agentruntime.SessionForker)
		if !ok {
			return fmt.Errorf("execution agent %q does not support session fork", start.Agent.Type)
		}
		session, err = forker.ForkSession(execCtx, start.ResumeID)
	} else if transport := strings.TrimSpace(start.ProviderTransport); transport != "" {
		starter, ok := agent.(agentruntime.ExternalSessionStarter)
		if !ok {
			return fmt.Errorf("execution agent %q does not support external session transport %q", start.Agent.Type, transport)
		}
		session, err = starter.StartExternalSession(execCtx, start.ResumeID, transport)
	} else {
		session, err = agent.StartSession(execCtx, start.ResumeID)
	}
	if err != nil {
		return fmt.Errorf("start execution session: %w", err)
	}
	defer session.Close()
	if namer, ok := session.(agentruntime.SessionNamer); ok {
		if nameErr := namer.SetSessionName(start.Name); nameErr != nil {
			slog.Warn("name execution agent session", "execution_session_id", start.SessionID, "error", nameErr)
		}
	}
	if err := session.Send(start.Prompt, nil, nil); err != nil {
		return fmt.Errorf("send execution prompt: %w", err)
	}

	var final strings.Builder
	for {
		select {
		case <-execCtx.Done():
			cause := context.Cause(execCtx)
			if errors.Is(cause, context.DeadlineExceeded) && timeout > 0 {
				cause = fmt.Errorf("execution timed out after %s", timeout)
			}
			reportFailure(cause)
			return cause
		case evt, ok := <-session.Events():
			if !ok {
				return fmt.Errorf("execution session closed")
			}
			if evt.Usage != nil {
				lastUsage = evt.Usage
			}
			if evt.Type == agentruntime.EventUsage {
				continue
			}
			if agentruntime.IsNoiseEvent(evt) {
				continue
			}
			if err := writeExecutionEvent(out, evt); err != nil {
				return err
			}
			var eventResp struct {
				Status string `json:"status"`
			}
			eventCtx, cancelEvent := context.WithTimeout(execCtx, executionLeaseRequestLimit)
			_ = postInternalJSONContext(eventCtx, configPath, "/api/internal/execute/event", map[string]any{
				"item_id":                  itemID,
				"event":                    evt,
				"workspace":                start.Workspace,
				"session_id":               start.SessionID,
				"name":                     start.Name,
				"agent_work_dir":           start.AgentWorkDir,
				"ephemeral":                start.Ephemeral,
				"exec_id":                  execID,
				"prompt_delivery_contract": start.PromptDeliveryContract,
			}, &eventResp)
			cancelEvent()
			if eventResp.Status == "interrupted" {
				return fmt.Errorf("execution interrupted")
			}

			if evt.Type == agentruntime.EventText && evt.Content != "" {
				final.WriteString(evt.Content)
			}
			if evt.Type == agentruntime.EventResult {
				providerID := session.CurrentSessionID()
				if start.ForkSession && (providerID == "" || providerID == start.ResumeID) {
					return fmt.Errorf("execution fork did not create an independent provider session")
				}
				result := evt.Content
				if result == "" {
					result = final.String()
				}
				terminalSelected = true
				return postExecutionTerminal(configPath, map[string]string{
					"item_id":                  itemID,
					"exec_id":                  execID,
					"result":                   result,
					"workspace":                start.Workspace,
					"session_id":               start.SessionID,
					"name":                     start.Name,
					"agent_work_dir":           start.AgentWorkDir,
					"ephemeral":                strconv.FormatBool(start.Ephemeral),
					"agent_session_id":         providerID,
					"prompt_delivery_contract": start.PromptDeliveryContract,
				}, start.DeadlineAt, agentruntime.FinalTokenUsage(session, lastUsage))
			}
			if evt.Type == agentruntime.EventError {
				msg := evt.Content
				if evt.Error != nil {
					msg = evt.Error.Error()
				}
				providerID := session.CurrentSessionID()
				if start.ForkSession && providerID == start.ResumeID {
					providerID = ""
				}
				terminalSelected = true
				callbackErr := postExecutionTerminal(configPath, map[string]string{
					"item_id":                  itemID,
					"exec_id":                  execID,
					"error":                    msg,
					"workspace":                start.Workspace,
					"session_id":               start.SessionID,
					"name":                     start.Name,
					"agent_work_dir":           start.AgentWorkDir,
					"ephemeral":                strconv.FormatBool(start.Ephemeral),
					"agent_session_id":         providerID,
					"prompt_delivery_contract": start.PromptDeliveryContract,
				}, start.DeadlineAt, agentruntime.FinalTokenUsage(session, lastUsage))
				if callbackErr != nil {
					return fmt.Errorf("deliver execution error result: %w", callbackErr)
				}
				return fmt.Errorf("%s", msg)
			}
		}
	}
}

func requestExecuteStart(configPath, itemID, task string, opts executeCLIOptions, start *executeStartResponse) error {
	ctx, cancel := context.WithTimeout(context.Background(), executionTerminalDeliveryLimit)
	defer cancel()
	return postInternalJSONContext(ctx, configPath, "/api/internal/execute/start", map[string]any{
		"item_id":               itemID,
		"proxy_subscription_id": strings.TrimSpace(os.Getenv(bridge.ProxySubscriptionEnv)),
		"task":                  task,
		"revision":              opts.Revision,
		"new":                   opts.New,
		"session_id":            opts.SessionID,
		"external_session_id":   opts.ExternalSessionID,
		"name":                  opts.Name,
		"agent":                 opts.Agent,
		"fork_session_id":       opts.ForkSessionID,
		"ephemeral":             opts.Ephemeral,
	}, start)
}

func validateExecuteStart(start executeStartResponse) error {
	if start.Prompt == "" {
		return fmt.Errorf("execute start returned empty prompt")
	}
	if start.Agent.Type == "" {
		return fmt.Errorf("execute start returned empty agent type")
	}
	if strings.TrimSpace(start.ItemID) == "" {
		return fmt.Errorf("execute start returned empty item_id")
	}
	if strings.TrimSpace(start.ExecID) == "" {
		return fmt.Errorf("execute start returned empty exec_id")
	}
	return nil
}

// A zero budget means no task deadline, while preserving caller cancellation.
func executionTaskContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout > 0 {
		return context.WithTimeout(parent, timeout)
	}
	return context.WithCancel(parent)
}

func externalExecutionTimeout(start executeStartResponse, override time.Duration) (time.Duration, error) {
	if override > 0 {
		return override, nil
	}
	if !start.DeadlineAt.IsZero() {
		remaining := time.Until(start.DeadlineAt)
		if remaining <= 0 {
			return 0, fmt.Errorf("execution deadline already expired at %s", start.DeadlineAt.Format(time.RFC3339))
		}
		return remaining, nil
	}
	// Legacy timeout_mins is intentionally ignored for ordinary tasks.
	return 0, nil
}

func postExecuteFailure(configPath, itemID string, start executeStartResponse, cause error, usage ...*agentruntime.TokenUsageSnapshot) error {
	if cause == nil || strings.TrimSpace(itemID) == "" {
		return nil
	}
	return postExecutionTerminal(configPath, map[string]string{
		"item_id":                  strings.TrimSpace(itemID),
		"exec_id":                  strings.TrimSpace(start.ExecID),
		"error":                    cause.Error(),
		"workspace":                start.Workspace,
		"session_id":               start.SessionID,
		"name":                     start.Name,
		"agent_work_dir":           start.AgentWorkDir,
		"ephemeral":                strconv.FormatBool(start.Ephemeral),
		"agent_session_id":         "",
		"prompt_delivery_contract": start.PromptDeliveryContract,
	}, start.DeadlineAt, usage...)
}

type executeDetachedResult struct {
	Status     string    `json:"status"`
	LogPath    string    `json:"log_path"`
	ExecID     string    `json:"exec_id"`
	SessionID  string    `json:"session_id,omitempty"`
	Name       string    `json:"name,omitempty"`
	DeadlineAt time.Time `json:"deadline_at"`
}

func executeDetached(configPath, itemID, task, logPath string, optArgs ...executeCLIOptions) (result executeDetachedResult, err error) {
	opts := executeCLIOptions{}
	if len(optArgs) > 0 {
		opts = optArgs[0]
	}
	implicitTurn := strings.TrimSpace(itemID) == "" && hasImplicitProxyContext()
	resolvedItemID := ""
	defer func() {
		if implicitTurn && err != nil {
			err = sanitizeImplicitExecutionError(err, resolvedItemID)
		}
	}()
	cfg, err := dingconfig.Load(configPath)
	if err != nil {
		return executeDetachedResult{}, fmt.Errorf("load config: %w", err)
	}
	resolvedItemID, err = resolveExecuteItemID(configPath, itemID)
	if err != nil {
		return executeDetachedResult{}, err
	}
	if logPath == "" {
		logDir := filepath.Join(cfg.Runtime.DataDir, "executions")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			return executeDetachedResult{}, err
		}
		// The path is printed by `execute --detach`, so it must not embed the
		// bridge-owned inbox item ID used by an implicit Proxy turn.
		logPath = filepath.Join(logDir, fmt.Sprintf("run-%d.log", time.Now().UnixNano()))
	} else if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return executeDetachedResult{}, err
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return executeDetachedResult{}, err
	}
	defer logFile.Close()

	bin := os.Getenv("CC_STAND_BIN")
	if bin == "" {
		bin, err = os.Executable()
		if err != nil {
			return executeDetachedResult{}, err
		}
	}
	var start executeStartResponse
	if err := requestExecuteStart(configPath, resolvedItemID, task, opts, &start); err != nil {
		return executeDetachedResult{}, err
	}
	if err := validateExecuteStart(start); err != nil {
		_ = postExecuteFailure(configPath, resolvedItemID, start, err)
		return executeDetachedResult{}, err
	}
	timeout, err := externalExecutionTimeout(start, opts.Timeout)
	if err != nil {
		_ = postExecuteFailure(configPath, resolvedItemID, start, err)
		return executeDetachedResult{}, err
	}
	preparedStart, err := json.Marshal(start)
	if err != nil {
		_ = postExecuteFailure(configPath, resolvedItemID, start, err)
		return executeDetachedResult{}, err
	}

	args := []string{"execute", "--config", configPath, "--item", resolvedItemID, "--prepared-start-stdin", "--self-register-process"}
	if opts.Revision > 0 {
		args = append(args, "--revision", strconv.FormatInt(opts.Revision, 10))
	}
	if opts.New {
		args = append(args, "--new")
	}
	if opts.SessionID != "" {
		args = append(args, "--id", opts.SessionID)
	}
	if opts.ExternalSessionID != "" {
		args = append(args, "--external", opts.ExternalSessionID)
	}
	if opts.Name != "" {
		args = append(args, "--name", opts.Name)
	}
	if opts.Agent != "" {
		args = append(args, "--agent", opts.Agent)
	}
	if opts.ForkSessionID != "" {
		args = append(args, "--fork", opts.ForkSessionID)
	}
	if opts.Ephemeral {
		args = append(args, "--ephemeral")
	}
	args = append(args, task)
	cmd := exec.Command(bin, args...) //nolint:gosec
	cmd.Env = agentruntime.MergeEnv(os.Environ(), []string{bridge.ProxySubscriptionEnv})
	configureDetachedCommand(cmd)
	cmd.Stdin = bytes.NewReader(preparedStart)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = postExecuteFailure(configPath, resolvedItemID, start, err)
		return executeDetachedResult{}, err
	}
	if err := registerDetachedProcess(configPath, resolvedItemID, cmd.Process.Pid, start, timeout); err != nil {
		cause := err
		if stopErr := stopDetachedProcessAndWait(cmd.Process.Pid, 2*time.Second); stopErr != nil {
			cause = errors.Join(err, stopErr)
		}
		_ = postExecuteFailure(configPath, resolvedItemID, start, cause)
		return executeDetachedResult{}, cause
	}
	deadlineAt := start.DeadlineAt
	if deadlineAt.IsZero() && timeout > 0 {
		deadlineAt = time.Now().Add(timeout)
	}
	return executeDetachedResult{
		Status: "accepted", LogPath: logPath, ExecID: start.ExecID,
		SessionID: start.SessionID, Name: start.Name, DeadlineAt: deadlineAt,
	}, nil
}

func sanitizeImplicitExecutionError(err error, itemID string) error {
	if err == nil {
		return nil
	}
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "stale_turn") || strings.Contains(lower, "stale execution revision") || strings.Contains(lower, "stale_revision"):
		return errors.New("stale_turn")
	case strings.Contains(lower, "turn_interrupted"):
		return errors.New("turn_interrupted")
	}
	message := err.Error()
	if itemID = strings.TrimSpace(itemID); itemID != "" {
		message = strings.ReplaceAll(message, itemID, "current turn")
	}
	return errors.New(message)
}

func registerDetachedProcess(configPath, itemID string, pid int, start executeStartResponse, timeout time.Duration) error {
	_, err := registerDetachedProcessStatus(configPath, itemID, pid, start, timeout)
	return err
}

func registerDetachedProcessStatus(configPath, itemID string, pid int, start executeStartResponse, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), executionTerminalDeliveryLimit)
	defer cancel()
	return registerDetachedProcessStatusContext(ctx, configPath, itemID, pid, start, timeout)
}

func registerDetachedProcessStatusContext(ctx context.Context, configPath, itemID string, pid int, start executeStartResponse, timeout time.Duration) (string, error) {
	deadlineAt := start.DeadlineAt
	if deadlineAt.IsZero() && timeout > 0 {
		deadlineAt = time.Now().Add(timeout)
	}
	var response struct {
		Status string `json:"status"`
	}
	err := postInternalJSONContext(ctx, configPath, "/api/internal/execute/process", map[string]any{
		"item_id":        itemID,
		"exec_id":        start.ExecID,
		"pid":            pid,
		"action":         "register",
		"deadline_at":    deadlineAt,
		"workspace":      start.Workspace,
		"session_id":     start.SessionID,
		"name":           start.Name,
		"agent_work_dir": start.AgentWorkDir,
		"ephemeral":      start.Ephemeral,
	}, &response)
	if err == nil && response.Status != "ok" && response.Status != "already_finished" {
		return response.Status, fmt.Errorf("unexpected execution process registration status %q", response.Status)
	}
	return response.Status, err
}

func renewDetachedExecutionLease(ctx context.Context, cancel context.CancelCauseFunc, configPath, itemID string, start executeStartResponse, timeout time.Duration, onLeaseLost func(error)) {
	ticker := time.NewTicker(executionLeaseRenewInterval)
	defer ticker.Stop()
	consecutiveFailures := 0
	loseLease := func(cause error) {
		cancel(cause)
		if onLeaseLost != nil {
			onLeaseLost(cause)
		}
	}
	for {
		select {
		case <-ctx.Done():
			cause := context.Cause(ctx)
			if cause != nil && !errors.Is(cause, context.Canceled) && onLeaseLost != nil {
				onLeaseLost(cause)
			}
			return
		case <-ticker.C:
			requestCtx, cancelRequest := context.WithTimeout(ctx, executionLeaseRequestLimit)
			status, err := registerDetachedProcessStatusContext(requestCtx, configPath, itemID, os.Getpid(), start, timeout)
			cancelRequest()
			if err != nil {
				consecutiveFailures++
				if consecutiveFailures >= executionLeaseRenewFailureLimit {
					loseLease(fmt.Errorf("execution lease renewal failed %d consecutive times: %w", consecutiveFailures, err))
					return
				}
				continue
			}
			consecutiveFailures = 0
			if status == "already_finished" {
				loseLease(fmt.Errorf("execution lease was closed by bridge"))
				return
			}
		}
	}
}

type executeResolveResponse struct {
	ItemID string `json:"item_id"`
}

func resolveExecuteItemID(configPath, id string) (string, error) {
	if strings.TrimSpace(id) == "" && hasImplicitProxyContext() {
		turn, err := resolveImplicitProxyTurn(configPath)
		if err != nil {
			return "", err
		}
		return turn.ItemID, nil
	}
	var resp executeResolveResponse
	ctx, cancel := context.WithTimeout(context.Background(), executionTerminalDeliveryLimit)
	defer cancel()
	if err := postInternalJSONContext(ctx, configPath, "/api/internal/execute/resolve", map[string]string{
		"item_id":               strings.TrimSpace(id),
		"proxy_subscription_id": strings.TrimSpace(os.Getenv(bridge.ProxySubscriptionEnv)),
	}, &resp); err != nil {
		return "", err
	}
	if resp.ItemID == "" {
		return "", fmt.Errorf("execute resolve returned empty item_id")
	}
	return resp.ItemID, nil
}

func writeExecutionEvent(out io.Writer, evt agentruntime.Event) error {
	switch evt.Type {
	case agentruntime.EventThinking:
		if strings.TrimSpace(evt.Content) != "" {
			_, err := fmt.Fprintf(out, "thinking: %s\n", strings.TrimSpace(evt.Content))
			return err
		}
	case agentruntime.EventToolUse:
		_, err := fmt.Fprintf(out, "tool: %s\n%s\n", evt.ToolName, strings.TrimSpace(evt.ToolInput))
		return err
	case agentruntime.EventToolResult:
		result := strings.TrimSpace(evt.ToolResult)
		if result == "" {
			result = strings.TrimSpace(evt.Content)
		}
		_, err := fmt.Fprintf(out, "tool_result: %s %s\n%s\n", evt.ToolName, evt.ToolStatus, result)
		return err
	case agentruntime.EventText:
		if evt.Content != "" {
			_, err := fmt.Fprint(out, evt.Content)
			return err
		}
	case agentruntime.EventResult:
		if evt.Content != "" {
			_, err := fmt.Fprintf(out, "\nresult: %s\n", strings.TrimSpace(evt.Content))
			return err
		}
	}
	return nil
}

func postInternal(configPath, path string, body any) ([]byte, error) {
	return postInternalContext(context.Background(), configPath, path, body)
}

func postInternalContext(ctx context.Context, configPath, path string, body any) ([]byte, error) {
	// CC_STAND_ADDR (see client.go) routes ahead of config: the L2 replay harness
	// sets it so the pilot CLI reaches the in-process server without loading the
	// deliberately-blocked hermes-proxy config.
	addr := strings.TrimSpace(os.Getenv(serverAddrEnv))
	if addr == "" {
		cfg, err := dingconfig.Load(configPath)
		if err != nil {
			return nil, fmt.Errorf("load config: %w", err)
		}
		addr = cfg.Runtime.ServerAddr
		if addr == "" {
			addr = ":8420"
		}
	}
	url := internalURL(addr, path)

	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal body: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload)) //nolint:gosec
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if capability := currentTurnCapability(); capability != "" {
		req.Header.Set(bridge.ProxyTurnCapabilityHeader, capability)
		req.Header.Set(bridge.ProxySubscriptionHeader, strings.TrimSpace(os.Getenv(bridge.ProxySubscriptionEnv)))
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("server error (%d): %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return data, nil
}

func postExecutionTerminal(configPath string, body map[string]string, executionDeadline time.Time, usage ...*agentruntime.TokenUsageSnapshot) error {
	payload := make(map[string]any, len(body)+1)
	for k, v := range body {
		payload[k] = v
	}
	if len(usage) > 0 && usage[0] != nil {
		payload["token_usage"] = usage[0]
	}
	deliveryDeadline := executionDeadline.Add(executionTerminalDeliveryLimit)
	minimumDeadline := time.Now().Add(executionTerminalDeliveryLimit)
	if deliveryDeadline.Before(minimumDeadline) {
		deliveryDeadline = minimumDeadline
	}
	ctx, cancel := context.WithDeadline(context.Background(), deliveryDeadline)
	defer cancel()
	var lastErr error
	for {
		_, err := postInternalContext(ctx, configPath, "/api/internal/execute/result", payload)
		if err == nil {
			return nil
		}
		lastErr = err
		timer := time.NewTimer(executionTerminalRetryInterval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return fmt.Errorf("deliver execution terminal callback: %w", lastErr)
		case <-timer.C:
		}
	}
}

func postInternalJSON(configPath, path string, body any, out any) error {
	return postInternalJSONContext(context.Background(), configPath, path, body, out)
}

func postInternalJSONContext(ctx context.Context, configPath, path string, body any, out any) error {
	data, err := postInternalContext(ctx, configPath, path, body)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("parse response: %w", err)
	}
	return nil
}

func internalURL(addr, path string) string {
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		return strings.TrimRight(addr, "/") + path
	}
	host := addr
	if strings.HasPrefix(host, ":") {
		host = "localhost" + host
	}
	return fmt.Sprintf("http://%s%s", host, path)
}
