package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/internal/textutil"
	"gopkg.in/yaml.v3"
)

// runSubs implements `cc-stand subs [verb]` for inspecting and steering the
// configured DingTalk subscriptions from the terminal.
func runSubs(args []string) {
	verb := "list"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		verb, rest = args[0], args[1:]
	}
	switch verb {
	case "list", "ls":
		subsList(rest)
	case "add", "create":
		subsAdd(rest)
	case "fork":
		subsFork(rest)
	case "export":
		subsExport(rest)
	case "import":
		subsImport(rest)
	case "show", "view":
		subsShow(rest)
	case "edit", "update":
		subsEdit(rest)
	case "rm", "remove", "delete":
		subsRemove(rest)
	case "set-mode":
		subsSetMode(rest)
	case "set-policy":
		subsSetPolicy(rest)
	case "set-role":
		subsSetRole(rest)
	case "enable":
		subsSetEnabled(rest, true)
	case "disable", "pause":
		subsSetEnabled(rest, false)
	case "message":
		if err := runSubsMessage(rest, os.Stdin, os.Stdout); err != nil {
			fatalErr(err)
		}
	case "send":
		if programNotifyInvocation(rest) {
			os.Exit(runSubsSendProgram(rest, os.Stdin, os.Stdout, os.Stderr))
		}
		subsText(rest, "send", "sent")
	case "proactive":
		subsText(rest, "proactive", "started")
	case "dismiss-all":
		subsDismissAll(rest)
	default:
		fmt.Fprintf(os.Stderr, "unknown subs verb %q\n", verb)
		fmt.Fprintln(os.Stderr, subsUsage)
		os.Exit(2)
	}
}

const subsUsage = `usage: cc-stand subs [verb]

  list [--json]                 list configured subscriptions (default)
  add --type user|group --target <id> --name <name> [options]
  fork <source-id> --target <id> --name <name> [--type group|user]
                                 copy settings and Proxy memory to a new chat
  export <id> [--out <file>] [--example name=value]
                                 导出规则面模板（不含路由身份与发送权限）
  import <id> --file <path> [--param name=value]... [--dry-run]
                                 把规则面模板应用到已有订阅；占位符未全部替换则拒绝
  show <id> [--json]            show one subscription in detail
  edit <id> [options]           edit subscription fields
  rm <id>                       remove a subscription
  set-mode <id> <mode>          set advanced proxy mode (default: translate_private)
  set-policy <id> <policy>      set send policy (approval, auto, always)
  set-role [--confirm] <id> <role>
                                 set agent role; global requires --confirm
  enable <id>                   enable a subscription
  disable <id>                  disable a subscription
  message --to <id> --stdin     向订阅发送内部消息，可带 --mission 和 --in-reply-to
  send <id> <text...>           本人控制：直接向聊天发送消息
  proactive <id> <text...>      本人控制：向订阅发起主动指令
  dismiss-all <id>              dismiss all inbox items for a subscription

主动协调需开启本订阅的跨订阅开关；开启全局管理即具备该资格。
已启用的目标可接收请求并关联回传，无需开启主动开关。
一次性通知/问答直接 message；持续跟进先创建或复用 Mission，再带 --mission 发消息。
回传原请求带 --in-reply-to；最终 reply/act 后仅当前运行调用可回传该请求的真实结果。`

type repeatedStringFlag []string

func (f *repeatedStringFlag) String() string {
	return strings.Join(*f, ",")
}

func (f *repeatedStringFlag) Set(v string) error {
	v = strings.TrimSpace(v)
	if v != "" {
		*f = append(*f, v)
	}
	return nil
}

func subsAdd(args []string) {
	fs := flag.NewFlagSet("subs add", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	sourceType := fs.String("type", "", "source type: user or group")
	target := fs.String("target", "", "DingTalk userId or openConversationId")
	targetOpenID := fs.String("target-open-id", "", "DingTalk openDingTalkId for user subscriptions")
	profile := fs.String("profile", "", "DWS profile for this subscription")
	name := fs.String("name", "", "subscription display name")
	mode := fs.String("mode", "", "subscription mode")
	sendPolicy := fs.String("send-policy", "", "send policy: approval, auto, or always")
	agentRole := fs.String("agent-role", "", "agent role: standard or global")
	confirm := fs.Bool("confirm", false, "confirm enabling the global agent role")
	executionPolicy := fs.String("execution-policy", dingconfig.ExecutionPolicyAuto, "execution policy: required, auto, or disabled")
	rules := fs.String("rules", "", "proxy rules")
	executionRules := fs.String("execution-rules", "", "execution rules")
	replyRules := fs.String("reply-rules", "", "reply rules")
	triggerScope := fs.String("trigger-scope", "", "trigger scope: all, others, me, none")
	proxyAgent := fs.String("proxy-agent", "", "proxy agent config key")
	executionAgent := fs.String("execution-agent", "", "execution agent config key")
	enableDream := fs.Bool("dream-enable", false, "enable nightly dream for this subscription")
	allowExtendedSend := fs.Bool("allow-extended-send", false, "allow proactive sends and explicit member mentions")
	disallowExtendedSend := fs.Bool("disallow-extended-send", false, "disallow proactive sends and explicit member mentions")
	disabled := fs.Bool("disabled", false, "create disabled")
	triggerMatch := fs.String("trigger-match", "", "structured trigger condition as a JSON object (all/any group or one condition); replaces any existing condition")
	var triggerKeywords repeatedStringFlag
	fs.Var(&triggerKeywords, "trigger-keyword", "trigger keyword; repeatable")
	_ = fs.Parse(args)
	if *allowExtendedSend && *disallowExtendedSend {
		fatalErr(fmt.Errorf("--allow-extended-send and --disallow-extended-send cannot be used together"))
	}

	if *sourceType != "user" && *sourceType != "group" {
		fmt.Fprintln(os.Stderr, "usage: cc-stand subs add --type user|group --target <id> --name <name> [options]")
		os.Exit(2)
	}
	if strings.TrimSpace(*target) == "" {
		fmt.Fprintln(os.Stderr, "subs add requires --target")
		os.Exit(2)
	}
	subName := strings.TrimSpace(*name)
	if subName == "" {
		subName = strings.TrimSpace(*target)
	}
	sub := dingconfig.SubscriptionConfig{
		Name:            subName,
		Platform:        "dingtalkdws",
		Source:          dingconfig.SourceConfig{Type: *sourceType, Target: strings.TrimSpace(*target), TargetOpenID: strings.TrimSpace(*targetOpenID), Profile: strings.TrimSpace(*profile)},
		Mode:            strings.TrimSpace(*mode),
		SendPolicy:      strings.TrimSpace(*sendPolicy),
		AgentRole:       strings.TrimSpace(*agentRole),
		ExecutionPolicy: strings.TrimSpace(*executionPolicy),
		Rules:           strings.TrimSpace(*rules),
		ExecutionRules:  strings.TrimSpace(*executionRules),
		ReplyRules:      strings.TrimSpace(*replyRules),
		TriggerScope:    strings.TrimSpace(*triggerScope),
		ProxyAgent:      strings.TrimSpace(*proxyAgent),
		ExecutionAgent:  strings.TrimSpace(*executionAgent),
		DreamEnabled:    *enableDream,
	}
	// The API request needs the concrete product default, but this is not an
	// explicit user choice unless one of the flags below was provided.
	sub.AllowExtendedSend = true
	if *allowExtendedSend {
		sub.SetAllowExtendedSend(true)
	}
	if *disallowExtendedSend {
		sub.SetAllowExtendedSend(false)
	}
	if len(triggerKeywords) > 0 {
		sub.TriggerKeywords = append([]string(nil), triggerKeywords...)
	}
	if visitedFlags(fs)["trigger-match"] {
		match, warnings, err := parseTriggerMatchFlag(*triggerMatch)
		if err != nil {
			fatalErr(err)
		}
		warnTriggerMatch(warnings)
		sub.TriggerMatch = match
	}
	if sub.AgentRole != "" && !validAgentRole(sub.AgentRole) {
		fatalErr(fmt.Errorf("invalid agent role %q; use standard or global", sub.AgentRole))
	}
	if err := validateGlobalRoleConfirmation(sub.AgentRole, *confirm); err != nil {
		fatalErr(err)
	}
	if *disabled {
		off := false
		sub.Enabled = &off
	}
	var created dingconfig.SubscriptionConfig
	if err := apiPost(*configPath, "/api/subscriptions", sub, &created); err != nil {
		fatalErr(err)
	}
	fmt.Printf("%s: added %s\n", created.ID, created.Name)
}

func subsFork(args []string) {
	sourceID := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sourceID = args[0]
		args = args[1:]
	}
	fs := flag.NewFlagSet("subs fork", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	targetType := fs.String("type", "group", "target type: group or user")
	target := fs.String("target", "", "DingTalk userId or openConversationId")
	targetOpenID := fs.String("target-open-id", "", "DingTalk openDingTalkId for user subscriptions")
	conversationID := fs.String("conversation-id", "", "DingTalk conversation ID")
	profile := fs.String("profile", "", "DWS profile for the target subscription")
	name := fs.String("name", "", "target group or person name")
	mustParseCLIArgs(fs, args)
	if sourceID == "" {
		sourceID = firstPositional(fs.Args())
	}
	if sourceID == "" || (*targetType != "group" && *targetType != "user") ||
		strings.TrimSpace(*target) == "" || strings.TrimSpace(*name) == "" {
		fmt.Fprintln(os.Stderr, "usage: cc-stand subs fork <source-id> --target <id> --name <name> [--type group|user]")
		os.Exit(2)
	}
	body := bridge.SubscriptionForkRequest{
		Type:           *targetType,
		Target:         *target,
		TargetOpenID:   *targetOpenID,
		ConversationID: *conversationID,
		Profile:        *profile,
		Name:           *name,
	}
	var created dingconfig.SubscriptionConfig
	if err := apiPost(
		*configPath,
		"/api/subscriptions/"+url.PathEscape(sourceID)+"/fork",
		body,
		&created,
	); err != nil {
		fatalErr(err)
	}
	fmt.Printf("%s: forked %s\n", created.ID, created.Name)
}

func subsList(args []string) {
	fs := flag.NewFlagSet("subs list", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	_ = fs.Parse(args)

	subs, err := fetchSubscriptions(*configPath)
	if err != nil {
		fatalErr(err)
	}
	if *asJSON {
		printJSON(subs)
		return
	}
	if len(subs) == 0 {
		fmt.Println("no subscriptions configured")
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tPLATFORM\tROLE\tMODE\tSEND_POLICY\tENABLED")
	for _, s := range subs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			s.ID, textutil.Truncate(s.Name, 24), s.Platform, s.EffectiveAgentRole(), s.Mode, s.SendPolicy, enabledStr(s.Enabled))
	}
	_ = tw.Flush()
}

func subsShow(args []string) {
	fs := flag.NewFlagSet("subs show", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	mustParseCLIArgs(fs, args)
	id := firstPositional(fs.Args())
	if id == "" {
		fmt.Fprintln(os.Stderr, "usage: cc-stand subs show <id>")
		os.Exit(2)
	}
	subs, err := fetchSubscriptions(*configPath)
	if err != nil {
		fatalErr(err)
	}
	for _, s := range subs {
		if s.ID == id {
			if *asJSON {
				printJSON(s)
				return
			}
			data, _ := yaml.Marshal(&s)
			fmt.Print(string(data))
			return
		}
	}
	fatalErr(fmt.Errorf("subscription %q not found", id))
}

func subsEdit(args []string) {
	id := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id = args[0]
		args = args[1:]
	}
	fs := flag.NewFlagSet("subs edit", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	name := fs.String("name", "", "subscription display name")
	mode := fs.String("mode", "", "subscription mode")
	sendPolicy := fs.String("send-policy", "", "send policy: approval, auto, or always")
	agentRole := fs.String("agent-role", "", "agent role: standard or global")
	confirm := fs.Bool("confirm", false, "confirm enabling the global agent role")
	executionPolicy := fs.String("execution-policy", "", "execution policy: required, auto, or disabled")
	rules := fs.String("rules", "", "proxy rules")
	executionRules := fs.String("execution-rules", "", "execution rules")
	replyRules := fs.String("reply-rules", "", "reply rules")
	triggerScope := fs.String("trigger-scope", "", "trigger scope: all, others, me, none")
	clearTriggerKeywords := fs.Bool("clear-trigger-keywords", false, "clear trigger keywords")
	clearTriggerMatch := fs.Bool("clear-trigger-match", false, "clear the structured trigger condition")
	enable := fs.Bool("enable", false, "enable subscription")
	disable := fs.Bool("disable", false, "disable subscription")
	dreamEnable := fs.Bool("dream-enable", false, "enable nightly dream")
	dreamDisable := fs.Bool("dream-disable", false, "disable nightly dream")
	allowExtendedSend := fs.Bool("allow-extended-send", false, "allow proactive sends and explicit member mentions")
	disallowExtendedSend := fs.Bool("disallow-extended-send", false, "disallow proactive sends and explicit member mentions")
	proxyAgent := fs.String("proxy-agent", "", "proxy agent config key")
	executionAgent := fs.String("execution-agent", "", "execution agent config key")
	proxyWorkDir := fs.String("proxy-work-dir", "", "proxy agent work directory")
	executionWorkDir := fs.String("execution-work-dir", "", "execution agent work directory")
	var triggerKeywords repeatedStringFlag
	fs.Var(&triggerKeywords, "trigger-keyword", "trigger keyword; repeatable and replaces existing keywords when provided")
	triggerMatch := fs.String("trigger-match", "", "structured trigger condition as a JSON object (all/any group or one condition); replaces the whole condition tree when provided")
	skipOwnerReplied := fs.String("skip-if-owner-replied", "", "send-time gate: skip AI auto-send when the owner already replied (true or false)")
	skipPreRoundOwnerReplied := fs.String("skip-pre-round-if-owner-replied", "", "pre-round gate: drop the round before the agent starts when a self message already answered (true, false, or inherit)")
	mustParseCLIArgs(fs, args)
	if id == "" {
		id = firstPositional(fs.Args())
	}
	if id == "" {
		fmt.Fprintln(os.Stderr, "usage: cc-stand subs edit <id> [options]")
		os.Exit(2)
	}
	if *enable && *disable {
		fatalErr(fmt.Errorf("--enable and --disable cannot be used together"))
	}
	if *dreamEnable && *dreamDisable {
		fatalErr(fmt.Errorf("--dream-enable and --dream-disable cannot be used together"))
	}
	if *allowExtendedSend && *disallowExtendedSend {
		fatalErr(fmt.Errorf("--allow-extended-send and --disallow-extended-send cannot be used together"))
	}
	set := visitedFlags(fs)
	// Unlike the keyword pair (where a later --trigger-keyword wins over
	// --clear-trigger-keywords), an explicit replace and an explicit clear in the
	// same command have no defensible winner: the operator's intent is ambiguous,
	// and guessing would silently drop one of the two edits. Checked before the
	// read so a contradictory command never touches the server at all.
	if *clearTriggerMatch && set["trigger-match"] {
		fatalErr(fmt.Errorf("--trigger-match and --clear-trigger-match cannot be used together"))
	}
	// Parsed before the read: a malformed tree is an author error, and it should
	// be reported without depending on the server being reachable at all.
	var requestedMatch *dingconfig.TriggerMatch
	if set["trigger-match"] {
		match, warnings, err := parseTriggerMatchFlag(*triggerMatch)
		if err != nil {
			fatalErr(err)
		}
		warnTriggerMatch(warnings)
		requestedMatch = match
	}

	var sub dingconfig.SubscriptionConfig
	if err := apiGet(*configPath, "/api/subscriptions/"+url.PathEscape(id), &sub); err != nil {
		fatalErr(err)
	}
	if set["name"] {
		sub.Name = strings.TrimSpace(*name)
	}
	if set["mode"] {
		if !validSubscriptionMode(*mode) {
			fatalErr(fmt.Errorf("invalid mode %q; use transparent, translate_with_source, or translate_private", *mode))
		}
		sub.Mode = *mode
	}
	if set["send-policy"] {
		if !validSendPolicy(*sendPolicy) {
			fatalErr(fmt.Errorf("invalid send policy %q; use approval, auto, or always", *sendPolicy))
		}
		sub.SendPolicy = *sendPolicy
	}
	if set["agent-role"] {
		if !validAgentRole(*agentRole) {
			fatalErr(fmt.Errorf("invalid agent role %q; use standard or global", *agentRole))
		}
		if err := validateGlobalRoleConfirmation(*agentRole, *confirm); err != nil {
			fatalErr(err)
		}
		sub.AgentRole = *agentRole
	}
	if set["execution-policy"] {
		if !validExecutionPolicy(*executionPolicy) {
			fatalErr(fmt.Errorf("invalid execution policy %q; use required, auto, or disabled", *executionPolicy))
		}
		sub.ExecutionPolicy = *executionPolicy
	}
	if set["rules"] {
		sub.Rules = *rules
	}
	if set["execution-rules"] {
		sub.ExecutionRules = *executionRules
	}
	if set["reply-rules"] {
		sub.ReplyRules = *replyRules
	}
	if set["trigger-scope"] {
		sub.TriggerScope = *triggerScope
	}
	if set["proxy-agent"] {
		sub.ProxyAgent = strings.TrimSpace(*proxyAgent)
	}
	if set["execution-agent"] {
		sub.ExecutionAgent = strings.TrimSpace(*executionAgent)
	}
	if set["proxy-work-dir"] {
		sub.Proxy.WorkDir = strings.TrimSpace(*proxyWorkDir)
	}
	if set["execution-work-dir"] {
		sub.Execution.WorkDir = strings.TrimSpace(*executionWorkDir)
	}
	if *clearTriggerKeywords {
		sub.TriggerKeywords = nil
	}
	if len(triggerKeywords) > 0 {
		sub.TriggerKeywords = append([]string(nil), triggerKeywords...)
	}
	if *clearTriggerMatch {
		sub.TriggerMatch = nil
	}
	if requestedMatch != nil {
		sub.TriggerMatch = requestedMatch
	}
	if *enable {
		on := true
		sub.Enabled = &on
	}
	if *disable {
		off := false
		sub.Enabled = &off
	}
	if *dreamEnable {
		sub.DreamEnabled = true
	}
	if *dreamDisable {
		sub.DreamEnabled = false
	}
	if *allowExtendedSend {
		sub.SetAllowExtendedSend(true)
	}
	if *disallowExtendedSend {
		sub.SetAllowExtendedSend(false)
	}
	// The two owner-reply gates are independent switches: the send-time gate is
	// the anti-double-reply net, the pre-round gate is the token saver. A
	// same-account multi-instance deployment typically wants the first without
	// the second, which previously required a whole-document `config edit`.
	if set["skip-if-owner-replied"] {
		value, err := parseTriStateFlag("skip-if-owner-replied", *skipOwnerReplied, false)
		if err != nil {
			fatalErr(err)
		}
		sub.SkipIfOwnerReplied = value
	}
	if set["skip-pre-round-if-owner-replied"] {
		value, err := parseTriStateFlag("skip-pre-round-if-owner-replied", *skipPreRoundOwnerReplied, true)
		if err != nil {
			fatalErr(err)
		}
		sub.SkipPreRoundIfOwnerReplied = value
	}
	if err := apiRequest(*configPath, "PUT", "/api/subscriptions/"+url.PathEscape(id), sub, nil); err != nil {
		fatalErr(err)
	}
	fmt.Printf("%s: updated\n", id)
}

// parseTriStateFlag resolves an explicit true/false/inherit flag value into the
// *bool shape subscription config uses. inherit (only allowed when
// allowInherit) clears the field so the accessor falls back to its documented
// default instead of pinning a value the operator never chose.
func parseTriStateFlag(name, value string, allowInherit bool) (*bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true", "1", "yes", "on":
		on := true
		return &on, nil
	case "false", "0", "no", "off":
		off := false
		return &off, nil
	case "inherit", "default", "":
		if !allowInherit {
			return nil, fmt.Errorf("--%s needs true or false", name)
		}
		return nil, nil
	default:
		if allowInherit {
			return nil, fmt.Errorf("invalid --%s %q; use true, false, or inherit", name, value)
		}
		return nil, fmt.Errorf("invalid --%s %q; use true or false", name, value)
	}
}

func subsRemove(args []string) {
	fs := flag.NewFlagSet("subs rm", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	mustParseCLIArgs(fs, args)
	id := firstPositional(fs.Args())
	if id == "" {
		fmt.Fprintln(os.Stderr, "usage: cc-stand subs rm <id>")
		os.Exit(2)
	}
	if err := apiRequest(*configPath, "DELETE", "/api/subscriptions/"+url.PathEscape(id), nil, nil); err != nil {
		fatalErr(err)
	}
	fmt.Printf("%s: removed\n", id)
}

func subsSetMode(args []string) {
	fs := flag.NewFlagSet("subs set-mode", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	_ = fs.Parse(args)
	pos := fs.Args()
	if len(pos) != 2 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand subs set-mode <id> <transparent|translate_with_source|translate_private>")
		os.Exit(2)
	}
	id, mode := pos[0], pos[1]
	if !validSubscriptionMode(mode) {
		fmt.Fprintf(os.Stderr, "invalid mode %q; use transparent, translate_with_source, or translate_private\n", mode)
		os.Exit(2)
	}

	var sub dingconfig.SubscriptionConfig
	if err := apiGet(*configPath, "/api/subscriptions/"+url.PathEscape(id), &sub); err != nil {
		fatalErr(err)
	}
	sub.Mode = mode
	if err := apiRequest(*configPath, "PUT", "/api/subscriptions/"+url.PathEscape(id), sub, nil); err != nil {
		fatalErr(err)
	}
	fmt.Printf("%s: mode=%s\n", id, mode)
}

func validSubscriptionMode(mode string) bool {
	switch mode {
	case dingconfig.ModeTransparent, dingconfig.ModeTranslateWithSource, dingconfig.ModeTranslatePrivate:
		return true
	default:
		return false
	}
}

func validSendPolicy(policy string) bool {
	switch policy {
	case dingconfig.SendPolicyApproval, dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways:
		return true
	default:
		return false
	}
}

func validAgentRole(role string) bool {
	switch role {
	case dingconfig.AgentRoleStandard, dingconfig.AgentRoleGlobal:
		return true
	default:
		return false
	}
}

func validExecutionPolicy(policy string) bool {
	switch policy {
	case dingconfig.ExecutionPolicyRequired, dingconfig.ExecutionPolicyAuto, dingconfig.ExecutionPolicyDisabled:
		return true
	default:
		return false
	}
}

func validateGlobalRoleConfirmation(role string, confirmed bool) error {
	if role == dingconfig.AgentRoleGlobal && !confirmed {
		return fmt.Errorf("refusing to enable the global agent role without confirmation: this grants messages triggered from the trusted group permission to manage all cc-stand subscriptions and global settings. Review the group members and trigger scope, then rerun with --confirm")
	}
	return nil
}

func subsSetRole(args []string) {
	fs := flag.NewFlagSet("subs set-role", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	confirm := fs.Bool("confirm", false, "confirm enabling the global agent role")
	_ = fs.Parse(args)
	pos := fs.Args()
	if len(pos) != 2 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand subs set-role [--confirm] <id> <standard|global>")
		os.Exit(2)
	}
	if !validAgentRole(pos[1]) {
		fatalErr(fmt.Errorf("invalid agent role %q; use standard or global", pos[1]))
	}
	if err := validateGlobalRoleConfirmation(pos[1], *confirm); err != nil {
		fatalErr(err)
	}
	var sub dingconfig.SubscriptionConfig
	if err := apiGet(*configPath, "/api/subscriptions/"+url.PathEscape(pos[0]), &sub); err != nil {
		fatalErr(err)
	}
	sub.AgentRole = pos[1]
	if err := apiRequest(*configPath, "PUT", "/api/subscriptions/"+url.PathEscape(pos[0]), sub, nil); err != nil {
		fatalErr(err)
	}
	fmt.Printf("%s: agent_role=%s\n", pos[0], pos[1])
}

func subsSetPolicy(args []string) {
	fs := flag.NewFlagSet("subs set-policy", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	_ = fs.Parse(args)
	pos := fs.Args()
	if len(pos) != 2 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand subs set-policy <id> <approval|auto|always>")
		os.Exit(2)
	}
	if !validSendPolicy(pos[1]) {
		fatalErr(fmt.Errorf("invalid send policy %q; use approval, auto, or always", pos[1]))
	}
	var sub dingconfig.SubscriptionConfig
	if err := apiGet(*configPath, "/api/subscriptions/"+url.PathEscape(pos[0]), &sub); err != nil {
		fatalErr(err)
	}
	sub.SendPolicy = pos[1]
	if err := apiRequest(*configPath, "PUT", "/api/subscriptions/"+url.PathEscape(pos[0]), sub, nil); err != nil {
		fatalErr(err)
	}
	fmt.Printf("%s: send_policy=%s\n", pos[0], pos[1])
}

func subsSetEnabled(args []string, enabled bool) {
	name := "subs enable"
	if !enabled {
		name = "subs disable"
	}
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	mustParseCLIArgs(fs, args)
	id := firstPositional(fs.Args())
	if id == "" {
		fmt.Fprintf(os.Stderr, "usage: cc-stand %s <id>\n", name)
		os.Exit(2)
	}
	var sub dingconfig.SubscriptionConfig
	if err := apiGet(*configPath, "/api/subscriptions/"+url.PathEscape(id), &sub); err != nil {
		fatalErr(err)
	}
	sub.Enabled = &enabled
	if err := apiRequest(*configPath, "PUT", "/api/subscriptions/"+url.PathEscape(id), sub, nil); err != nil {
		fatalErr(err)
	}
	fmt.Printf("%s: enabled=%s\n", id, enabledStr(&enabled))
}

// parseTriggerMatchFlag 解析 --trigger-match 的 JSON 并做本地校验。
//
// 服务器在 PUT/POST 时也会校验一遍，这里再挡一次是为了让「正则写错」「键名
// 拼错」这类作者错误在发起请求前就以非零码结束，错误信息直接指向出错的节点
// 路径（trigger_match.all[1].matches: ...），而不是让用户去翻服务端日志。
// 解析用 dingconfig.TriggerMatch 的严格解码，未知键在这里就会被拒。
// parseTriggerMatchFlag decodes and validates one --trigger-match tree. The
// returned warnings are the non-fatal "works, but probably not how you meant it"
// class from dingconfig.Config.Lint, reported here so the operator sees them at
// the moment of the change instead of only at the next server start.
func parseTriggerMatchFlag(value string) (*dingconfig.TriggerMatch, []dingconfig.ConfigWarning, error) {
	var match dingconfig.TriggerMatch
	if err := json.Unmarshal([]byte(value), &match); err != nil {
		return nil, nil, fmt.Errorf("--trigger-match: %w", err)
	}
	if err := dingconfig.ValidateTriggerMatch(&match); err != nil {
		return nil, nil, fmt.Errorf("--trigger-match: %w", err)
	}
	return &match, dingconfig.TriggerMatchMeWitnessWarnings("trigger_match", &match), nil
}

func warnTriggerMatch(warnings []dingconfig.ConfigWarning) {
	for _, warning := range warnings {
		fmt.Fprintf(os.Stderr, "warning: %s: %s\n", warning.Path, warning.Message)
	}
}

func visitedFlags(fs *flag.FlagSet) map[string]bool {
	out := map[string]bool{}
	fs.Visit(func(f *flag.Flag) {
		out[f.Name] = true
	})
	return out
}

func subsText(args []string, action, doneMsg string) {
	fs := flag.NewFlagSet("subs "+action, flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	_ = fs.Parse(args)
	pos := fs.Args()
	if len(pos) < 2 {
		fmt.Fprintf(os.Stderr, "usage: cc-stand subs %s <id> <text...>\n", action)
		os.Exit(2)
	}
	id := pos[0]
	if action == "proactive" || action == "send" {
		if err := authorizeImplicitProxySubscriptionControl(action); err != nil {
			fatalErr(err)
		}
	}
	body := map[string]string{"content": strings.Join(pos[1:], " ")}
	if err := apiPost(*configPath, "/api/subscriptions/"+url.PathEscape(id)+"/"+action, body, nil); err != nil {
		fatalErr(err)
	}
	fmt.Printf("%s: %s\n", id, doneMsg)
}

func authorizeImplicitProxySubscriptionControl(action string) error {
	if !hasImplicitProxyContext() {
		return nil
	}
	return fmt.Errorf("subs %s 仅供本人操作；Agent 跨订阅沟通请使用 subs message", action)
}

func subsDismissAll(args []string) {
	fs := flag.NewFlagSet("subs dismiss-all", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	mustParseCLIArgs(fs, args)
	id := firstPositional(fs.Args())
	if id == "" {
		fmt.Fprintln(os.Stderr, "usage: cc-stand subs dismiss-all <id>")
		os.Exit(2)
	}
	var resp struct {
		Dismissed int `json:"dismissed"`
	}
	if err := apiPost(*configPath, "/api/subscriptions/"+url.PathEscape(id)+"/dismiss-all", struct{}{}, &resp); err != nil {
		fatalErr(err)
	}
	fmt.Printf("%s: dismissed %d item(s)\n", id, resp.Dismissed)
}

func fetchSubscriptions(configPath string) ([]dingconfig.SubscriptionConfig, error) {
	var subs []dingconfig.SubscriptionConfig
	if err := apiGet(configPath, "/api/subscriptions", &subs); err != nil {
		return nil, err
	}
	return subs, nil
}

func enabledStr(b *bool) string {
	if b == nil || *b {
		return "yes"
	}
	return "no"
}
