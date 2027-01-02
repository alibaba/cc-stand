package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/bridge/mission"
	"github.com/alibaba/cc-stand/dingconfig"
)

const missionUsage = `usage: cc-stand mission <command>
  start --stdin                         创建事项记录（JSON: goal, context, source_message_id, request_id）
  list [--scope originated|received]     查询我发起或参与的事项
  show <id> [--offset N] [--limit N]      查看记录、经过及关联内部往来
  update <id> --stdin                    更新 goal/context/progress/brief（来源 CC；brief 含 agreed、blocked、next）
  note <id> [--message <消息ID>] --stdin  追加一条跟进记录，写过的不改（来源 CC）
  expect <id> --who requester|member|owner|external [--name <成员>] --stdin  记下在等谁的什么（来源 CC）
  expect <id> --drop <序号>              撤掉自己建的等待条件（来源 CC）
  archive <id> [--reason done|cancelled] 归档记录，不撤回或中断消息；开着长期跟进时只提议，由本人定（来源 CC）
  reopen <id>                           重新打开已归档的记录（来源 CC）
  --subscription <id>                   本人控制时指定订阅；Agent 身份由当前 Turn 确认`

const subsMessageUsage = "usage: cc-stand subs message --to <id> [--mission <id>] [--in-reply-to <id>] --stdin"

func runMission(args []string) {
	if err := runMissionCommand(args, os.Stdin, os.Stdout); err != nil {
		fatalErr(err)
	}
}

func runMissionCommand(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(missionUsage)
	}
	if cliHelpToken(args[0]) {
		fmt.Fprintln(os.Stderr, missionUsage)
		return nil
	}
	op := args[0]
	switch op {
	case "start", "list", "show", "update", "note", "expect", "archive", "reopen":
	default:
		return fmt.Errorf("unknown mission command %q\n%s", op, missionUsage)
	}
	fs := flag.NewFlagSet("mission "+op, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	useStdin := fs.Bool("stdin", false, "read record JSON or text from stdin")
	subID := fs.String("subscription", "", "owner: source subscription")
	scope := fs.String("scope", "", "originated or received")
	archived := fs.Bool("include-archived", false, "include archived records")
	offset := fs.Int("offset", 0, "pagination offset")
	limit := fs.Int("limit", 25, "pagination limit")
	var reason, message, who, name string
	var drop int64
	switch op {
	case "archive":
		fs.StringVar(&reason, "reason", "", "done or cancelled")
	case "note":
		fs.StringVar(&message, "message", "", "trigger message of this Turn the note is based on")
	case "expect":
		fs.StringVar(&who, "who", "", "requester, member, owner or external")
		fs.StringVar(&name, "name", "", "member name")
		fs.Int64Var(&drop, "drop", 0, "withdraw a condition by its ledger sequence")
	}
	rest := args[1:]
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		rest = append(append([]string(nil), rest[1:]...), rest[0])
	}
	if helped, err := parseContinue(fs, rest); helped || err != nil {
		return err
	}
	var req bridge.MissionRecordRequest
	switch {
	case op == "start" || op == "update":
		if !*useStdin {
			return fmt.Errorf("mission %s requires --stdin", op)
		}
		if err := decodeMissionStdin(stdin, &req); err != nil {
			return err
		}
		if req.ProxySubscriptionID != "" || req.ID != "" {
			return errors.New("use command flags for subscription and record identity")
		}
	case op == "note" || op == "expect" && drop == 0:
		if !*useStdin || op == "expect" && who == "" {
			return errors.New(missionUsage)
		}
		text, err := readNormalizedStdin(io.LimitReader(stdin, bridge.MissionInternalMaxBodyBytes))
		if err != nil {
			return err
		}
		req.Text, req.MessageID = string(text), message
		if op == "expect" {
			req.WaitFor = &mission.WaitFor{Who: who, Person: mission.Person{Name: name}}
		}
	case *useStdin || who != "" || name != "":
		return errors.New(missionUsage)
	}
	path := "/api/internal/mission/" + op
	if drop != 0 {
		path, req.Seq = "/api/internal/mission/drop", drop
	}
	needsID := op != "start" && op != "list"
	if needsID {
		if len(fs.Args()) != 1 {
			return errors.New(missionUsage)
		}
		req.ID = fs.Args()[0]
	} else if len(fs.Args()) != 0 {
		return errors.New(missionUsage)
	}
	if op == "archive" {
		req.Reason = reason
	}
	req.ProxySubscriptionID, req.Scope, req.IncludeArchived, req.Offset, req.Limit = *subID, *scope, *archived, *offset, *limit
	if hasImplicitProxyContext() && *subID != "" {
		return errors.New("Agent 模式使用当前 Turn 的订阅；--subscription 仅用于本人控制，请移除该参数")
	}
	data, err := postMissionCommand(*configPath, path, &req)
	if err != nil {
		return err
	}
	return writeMissionJSON(stdout, data)
}

func postMissionCommand(configPath, path string, req *bridge.MissionRecordRequest) ([]byte, error) {
	if hasImplicitProxyContext() {
		if _, err := resolveImplicitProxyTurn(configPath); err != nil {
			return nil, sanitizeTurnContextError(err)
		}
		req.ProxySubscriptionID = strings.TrimSpace(os.Getenv(bridge.ProxySubscriptionEnv))
		data, err := postInternal(configPath, path, req)
		return data, sanitizeMissionCommandError(err)
	}
	var data json.RawMessage
	err := apiPostOwner(configPath, path, req, &data)
	return data, err
}

func runSubsMessage(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("subs message", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	source := fs.String("subscription", "", "owner: source subscription")
	target := fs.String("to", "", "target subscription")
	mission := fs.String("mission", "", "shared mission ID")
	reply := fs.String("in-reply-to", "", "internal message ID being answered")
	key := fs.String("request-id", "", "idempotency key within this Turn")
	useStdin := fs.Bool("stdin", false, "read plain text body from stdin")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), subsMessageUsage)
		fs.PrintDefaults()
	}
	if helped, err := parseContinue(fs, args); helped || err != nil {
		return err
	}
	if !*useStdin || *target == "" || len(fs.Args()) != 0 {
		return errors.New(subsMessageUsage)
	}
	body, err := readNormalizedStdin(io.LimitReader(stdin, 64001))
	if err != nil {
		return err
	}
	if len(body) > 64000 || strings.TrimSpace(string(body)) == "" {
		return errors.New("message body must contain 1 to 64000 bytes")
	}
	req := bridge.SubscriptionMessageRequest{ProxySubscriptionID: *source, To: *target, Content: string(body), MissionID: *mission, InReplyTo: *reply, RequestID: *key}
	var data json.RawMessage
	if hasImplicitProxyContext() {
		if *source != "" {
			return errors.New("Agent 模式使用当前 Turn 的订阅；--subscription 仅用于本人控制，请移除该参数")
		}
		if _, err := resolveImplicitProxyTurn(*configPath); err != nil {
			return sanitizeTurnContextError(err)
		}
		req.ProxySubscriptionID = strings.TrimSpace(os.Getenv(bridge.ProxySubscriptionEnv))
		data, err = postInternal(*configPath, "/api/internal/subscription-message", req)
		err = sanitizeMissionCommandError(err)
	} else {
		err = apiPostOwner(*configPath, "/api/internal/subscription-message", req, &data)
	}
	if err != nil {
		return err
	}
	return writeMissionJSON(stdout, data)
}

func decodeMissionStdin(stdin io.Reader, target any) error {
	data, err := readNormalizedStdin(io.LimitReader(stdin, bridge.MissionInternalMaxBodyBytes+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > bridge.MissionInternalMaxBodyBytes {
		return fmt.Errorf("mission input exceeds %d bytes", bridge.MissionInternalMaxBodyBytes)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return errors.New("trailing JSON value")
	}
	return nil
}

func sanitizeMissionCommandError(err error) error {
	if err == nil {
		return nil
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "idempotency conflict") {
		return errors.New("idempotency_conflict")
	}
	for _, stable := range []string{
		"stale_turn", "forbidden", "idempotency_conflict",
		"mission_access_denied", "mission_origin_required", "mission_cc_required", "mission_stand_unconfirmed",
		"mission_archived", "field does not belong to this command", "text is required", "text is too long", "mission brief is too long", "invalid wait_for", "requester_missing",
		"member_not_found", "throttled", "condition_not_found", "condition_not_own",
		"message_not_in_round", "invalid archive reason", "request_id_conflict", "mission_not_found",
		"cross_subscription_messages_disabled", "reply_message_scope_mismatch", "participant_endpoint_changed",
	} {
		if strings.Contains(lower, stable) {
			return errors.New(stable)
		}
	}
	return errors.New("mission_command_failed")
}

func writeMissionJSON(stdout io.Writer, data []byte) error {
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err != nil {
		return fmt.Errorf("decode mission response: %w", err)
	}
	_, err := fmt.Fprintln(stdout, compact.String())
	return err
}
