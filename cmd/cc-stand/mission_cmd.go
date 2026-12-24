package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

const missionUsage = `usage: cc-stand mission <command>
  start --stdin                         创建事项记录（JSON: goal, context, source_message_id, request_id）
  list [--scope originated|received]     查询我发起或参与的事项
  show <id> [--offset N] [--limit N]      查看记录、当前工作摘要及关联内部往来
  update <id> --stdin                    更新 goal/context/progress/brief（发起方）
  note <id> [--message <消息ID>] --stdin   追加一条跟进记录；写过的不改
  expect <id> --stdin                    记下在等什么（JSON: wait_for, text）
  expect <id> --drop <序号>               撤掉一条等待条件
  archive <id> [--reason done|cancelled]  结束事项，不撤回或中断消息；开着长期跟进时只是提议结束
  reopen <id>                           重新打开已结束的事项
  follow <id> --on|--off [--days N]       长期跟进（只给本人）
  members|requester <id> --stdin         改要听的成员、发起人（只给本人）
  satisfy|retract <id> --question <序号>   确认或撤回等待条件的成立（只给本人）
  settle <id> --question <序号> --adopt|--dismiss [--stdin]  处理候选回答、待确认的说明和结束提议；确认说明时可改正文（只给本人）
  instruct <id> --stdin                 直接写一份说明，立即生效（只给本人）
  rehandoff|code|release <id>           重新交接、重新取接手码、收回交接；release --reason lost 表示执行体丢了（只给本人）
  watch <id> --change on|off|resume|verified|limits|reserved  开关和恢复值守（只给本人）
    [--reviewed 3,5] [--daily-limit N] [--streak-limit N] [--reserved 甲,乙]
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
	case "start", "list", "show", "update", "archive", "reopen", "note", "expect",
		"follow", "members", "requester", "settle", "satisfy", "retract",
		"instruct", "rehandoff", "code", "release", "watch":
	default:
		return fmt.Errorf("unknown mission command %q\n%s", op, missionUsage)
	}
	fs := flag.NewFlagSet("mission "+op, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	useStdin := fs.Bool("stdin", false, "read record JSON from stdin")
	subID := fs.String("subscription", "", "owner: source subscription")
	scope := fs.String("scope", "", "originated or received")
	archived := fs.Bool("include-archived", false, "include archived records")
	offset := fs.Int("offset", 0, "pagination offset")
	limit := fs.Int("limit", 25, "pagination limit")
	message := fs.String("message", "", "note: trigger message of this turn being recorded")
	instruction := fs.Int64("instruction", 0, "expect: instruction this condition follows from")
	drop := fs.Int64("drop", 0, "expect: withdraw a waiting condition")
	reason := fs.String("reason", "", "archive: done or cancelled; release: lost")
	question := fs.Int64("question", 0, "ledger sequence of the condition or proposal")
	on := fs.Bool("on", false, "follow: turn on")
	off := fs.Bool("off", false, "follow: turn off")
	days := fs.Int("days", 0, "follow: reminder days")
	adopt := fs.Bool("adopt", false, "settle: accept")
	dismiss := fs.Bool("dismiss", false, "settle: decline")
	change := fs.String("change", "", "watch: on, off, resume, verified, limits or reserved")
	reviewed := fs.String("reviewed", "", "watch: comma separated instruction sequences read before turning on")
	dailyLimit := fs.Int("daily-limit", 0, "watch: automatic exchanges per day")
	streakLimit := fs.Int("streak-limit", 0, "watch: automatic exchanges in a row without a person")
	reserved := fs.String("reserved", "", "watch: comma separated items left to the owner")
	rest := args[1:]
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		rest = append(append([]string(nil), rest[1:]...), rest[0])
	}
	if helped, err := parseContinue(fs, rest); helped || err != nil {
		return err
	}
	var req bridge.MissionRecordRequest
	switch {
	case op == "start", op == "update", op == "expect" && *drop == 0, op == "members", op == "requester":
		if !*useStdin {
			return fmt.Errorf("mission %s requires --stdin", op)
		}
		if err := decodeMissionStdin(stdin, &req); err != nil {
			return err
		}
		if req.ProxySubscriptionID != "" || req.ID != "" {
			return errors.New("use command flags for subscription and record identity")
		}
	case op == "note", op == "instruct", op == "settle" && *useStdin:
		if !*useStdin {
			return fmt.Errorf("mission %s requires --stdin", op)
		}
		body, err := readNormalizedStdin(io.LimitReader(stdin, 64001))
		if err != nil {
			return err
		}
		if err := validateOutboundStdin(body); err != nil {
			return err
		}
		req.Text, req.MessageID = string(body), strings.TrimSpace(*message)
	case *useStdin:
		return fmt.Errorf("mission %s does not read --stdin", op)
	}
	switch op {
	case "expect":
		req.Drop = *drop
		if *instruction != 0 {
			req.Instruction = *instruction
		}
	case "archive", "release":
		req.Reason = *reason
	case "follow":
		if *on == *off {
			return errors.New("mission follow requires --on or --off")
		}
		req.On, req.ReminderDays = on, *days
	case "settle":
		if *adopt == *dismiss {
			return errors.New("mission settle requires --adopt or --dismiss")
		}
		req.Seq, req.Change = *question, "dismiss"
		if *adopt {
			req.Change = "adopt"
		}
	case "satisfy", "retract":
		req.Question = *question
	case "watch":
		req.Change, req.DailyLimit, req.StreakLimit, req.Reserved = *change, *dailyLimit, *streakLimit, splitList(*reserved)
		for _, item := range splitList(*reviewed) {
			seq, err := strconv.ParseInt(item, 10, 64)
			if err != nil {
				return errors.New("mission watch --reviewed takes instruction sequences, e.g. 3,5")
			}
			req.Reviewed = append(req.Reviewed, seq)
		}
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
	req.ProxySubscriptionID, req.Scope, req.IncludeArchived, req.Offset, req.Limit = *subID, *scope, *archived, *offset, *limit
	if hasImplicitProxyContext() && *subID != "" {
		return errors.New("Agent 模式使用当前 Turn 的订阅；--subscription 仅用于本人控制，请移除该参数")
	}
	data, err := postMissionCommand(*configPath, "/api/internal/mission/"+op, &req)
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
	if code := missionErrorCode(lower); code != "" {
		return errors.New(code)
	}
	for _, stable := range []string{
		"stale_turn", "forbidden", "idempotency_conflict",
		"mission_access_denied", "mission_origin_required", "request_id_conflict", "mission_not_found",
		"cross_subscription_messages_disabled", "reply_message_scope_mismatch", "participant_endpoint_changed",
	} {
		if strings.Contains(lower, stable) {
			return errors.New(stable)
		}
	}
	return errors.New("mission_command_failed")
}

// missionErrorCode 认出事项命令的拒绝原因；都是固定的代码和说明，不含路径和正文。
func missionErrorCode(message string) string {
	for _, stable := range []string{
		"owner_required", "mission_cc_required", "mission_not_in_round", "listen_round_command_refused",
		"mission_archived", "already_answered", "pending_settled", "not_answered", "too_many_members", "throttled",
		"source_message_not_found", "question_not_found", "pending_not_found", "member_not_found", "cc_not_found",
		"message_not_in_round", "requester_missing", "condition_not_own", "condition_self_answer",
		"condition_same_round", "answer_needs_unsure", "user_id_required",
		"mission brief is too long", "mission note is too long", "mission text is required", "invalid wait_for",
		"invalid archive reason", "invalid reminder days", "mission not found",
		"grant_required", "grant_suspended", "no_outbound", "already_claimed", "use instruct", "instructions_unreviewed",
		"verify_required", "nothing_to_verify", "watch_off", "handoff_not_found", "instruction_not_found", "instruction_required",
		"invalid watch change", "invalid watch limits",
	} {
		if strings.Contains(message, stable) {
			return stable
		}
	}
	return ""
}

func splitList(value string) []string {
	var out []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func writeMissionJSON(stdout io.Writer, data []byte) error {
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err != nil {
		return fmt.Errorf("decode mission response: %w", err)
	}
	_, err := fmt.Fprintln(stdout, compact.String())
	return err
}
