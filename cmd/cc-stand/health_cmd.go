package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// healthEnvelope retains the existing machine-readable shape for CLI consumers:
// status, daemon_running, active_turns, last_poll_at, server_version,
// server_commit, cli_version, cli_commit, program_notify, subscriptions。
type healthEnvelope struct {
	Status        string               `json:"status"`
	DaemonRunning bool                 `json:"daemon_running"`
	ActiveTurns   int                  `json:"active_turns"`
	LastPollAt    *string              `json:"last_poll_at"`
	ServerVersion *string              `json:"server_version"`
	ServerCommit  *string              `json:"server_commit"`
	CLIVersion    *string              `json:"cli_version"`
	CLICommit     *string              `json:"cli_commit"`
	ProgramNotify healthProgramNotify  `json:"program_notify"`
	Subscriptions []healthSubscription `json:"subscriptions"`
}

type healthProgramNotify struct {
	Enabled          bool    `json:"enabled"`
	Source           *string `json:"source"`
	SourceAuthorized *bool   `json:"source_authorized"`
}

type healthSubscription struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Enabled       bool   `json:"enabled"`
	NotifyAllowed *bool  `json:"notify_allowed"`
}

type healthArgs struct {
	configPath string
	asJSON     bool
	source     string
	sourceSet  bool
	help       bool
	parseErr   string
}

const healthUsage = "usage: cc-stand health [--json] [--source <name>] [--config <path>]\n只读：订阅四字段由本机 --config 派生，健康旁路只打 GET /api/health（带超时）；与运行中的 server 共用同一配置文件。健康读成功不代表可发通知。"

func parseHealthArgs(args []string) healthArgs {
	parsed := healthArgs{configPath: dingconfig.DefaultPath()}
	setValue := func(name, value string) {
		switch name {
		case "config":
			parsed.configPath = value
		case "source":
			parsed.source = value
			parsed.sourceSet = true
		}
	}
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			if len(args) > index+1 {
				parsed.parseErr = fmt.Sprintf("意外的位置参数 %q", args[index+1])
			}
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			parsed.parseErr = fmt.Sprintf("意外的位置参数 %q", arg)
			continue
		}
		name := programNotifyFlagName(arg)
		value, hasValue := "", false
		if eq := strings.IndexByte(arg, '='); eq >= 0 {
			value, hasValue = arg[eq+1:], true
		}
		switch name {
		case "config", "source":
			if !hasValue {
				if index+1 >= len(args) {
					parsed.parseErr = fmt.Sprintf("选项缺少取值：%s", arg)
					return parsed
				}
				index++
				value = args[index]
			}
			setValue(name, value)
		case "json":
			flagValue := true
			if hasValue {
				parsedValue, err := strconv.ParseBool(value)
				if err != nil {
					parsed.parseErr = fmt.Sprintf("选项取值非法：%s", arg)
					return parsed
				}
				flagValue = parsedValue
			}
			parsed.asJSON = flagValue
		case "h", "help":
			parsed.help = true
			return parsed
		default:
			parsed.parseErr = fmt.Sprintf("未知选项：%s", arg)
			return parsed
		}
	}
	return parsed
}

// runHealthCommand implements `cc-stand health`. Exit 0 is a complete success
// envelope (including daemon_running=false). Any failure writes empty stdout,
// a human diagnostic to stderr, and a non-zero status — no error_code, no
// partial envelope. Flag parsing is handwritten so unknown options cannot
// dump usage onto stdout.
func runHealthCommand(args []string, stdout, stderr io.Writer) int {
	return runHealthCommandWithDeps(args, stdout, stderr, defaultHealthReadDeps())
}

// runHealthCommandWithDeps is runHealthCommand with the tunables injected.
// Tests call this instead of rewriting package state.
func runHealthCommandWithDeps(args []string, stdout, stderr io.Writer, deps healthReadDeps) int {
	parsed := parseHealthArgs(args)
	fail := func(reason string) int {
		fmt.Fprintln(stderr, "error:", reason)
		return 1
	}
	if parsed.help {
		fmt.Fprintln(stderr, healthUsage)
		return 0
	}
	if parsed.parseErr != "" {
		return fail(parsed.parseErr)
	}
	if parsed.sourceSet && strings.TrimSpace(parsed.source) == "" {
		return fail("选项缺少取值：--source")
	}

	envelope, err := gatherHealthRead(parsed.configPath, parsed.source, parsed.sourceSet, deps)
	if err != nil {
		return fail(err.Error())
	}
	if !parsed.asJSON {
		writeHealthText(stdout, envelope)
		return 0
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		return fail("无法编码健康信封：" + err.Error())
	}
	fmt.Fprintln(stdout, string(data))
	return 0
}

// healthDefaultBypassTimeout bounds the only HTTP call this verb makes
// (GET /api/health). The control-plane client is 30s and would hide a Store-lock
// stall; this bound makes "agent turn 卡死或 Store 慢 I/O 时仍必须可响应"
// fail-closed instead of assumed.
const healthDefaultBypassTimeout = 2 * time.Second

// healthReadDeps carries the verb's tunables by value. The bypass timeout used
// to be a package-level var that a test overwrote in place: an unsynchronized
// write to shared state, invisible to -race only while every test in this
// package stays serial, and wrong for every concurrent caller the moment that
// changes (two parallel health reads then share whichever bound was written
// last). Injecting keeps the production default and lets one test bound its own
// call without touching anyone else's.
type healthReadDeps struct {
	// bypassTimeout bounds GET /api/health. Zero or negative falls back to
	// healthDefaultBypassTimeout, so a zero-valued deps is production-correct.
	bypassTimeout time.Duration
}

// defaultHealthReadDeps is what the CLI entry point runs with.
func defaultHealthReadDeps() healthReadDeps {
	return healthReadDeps{bypassTimeout: healthDefaultBypassTimeout}
}

// timeout resolves the effective bound for the health bypass call.
func (d healthReadDeps) timeout() time.Duration {
	if d.bypassTimeout <= 0 {
		return healthDefaultBypassTimeout
	}
	return d.bypassTimeout
}

// Health failure diagnostics. This verb is fail-closed — empty stdout, non-zero
// exit, no error_code, no partial envelope — so the stderr line is the whole
// signal an operator or a calling agent gets. Three causes must not read the
// same: a config file that cannot be read and one whose contents are rejected
// have different fixes, and both differ from "the server is not answering".
const (
	// healthDiagConfigUnreadable: the path is missing, is a directory, or this
	// process has no read permission on it.
	healthDiagConfigUnreadable = "配置文件不可读"
	// healthDiagConfigInvalid: the file is readable but yaml parsing or
	// dingconfig.Config.Validate rejects its contents.
	healthDiagConfigInvalid = "配置内容非法"
	// healthDiagServerUnreachable: GET /api/health never got an answer — dial
	// refused, name resolution, or the bypass bound fired.
	healthDiagServerUnreachable = "无法连接 cc-stand 服务"
)

func gatherHealthRead(configPath, source string, sourceSet bool, deps healthReadDeps) (healthEnvelope, error) {
	cfg, err := loadHealthConfig(configPath)
	if err != nil {
		return healthEnvelope{}, err
	}

	var health struct {
		DaemonRunning *bool           `json:"daemon_running"`
		ActiveTurns   *int            `json:"active_turns"`
		LastPollAt    json.RawMessage `json:"last_poll_at"`
	}
	if err := apiGetWithTimeout(configPath, "/api/health", &health, deps.timeout()); err != nil {
		return healthEnvelope{}, healthBypassError(err, deps.timeout())
	}
	if health.DaemonRunning == nil {
		return healthEnvelope{}, fmt.Errorf("健康旁路未返回 daemon_running")
	}
	if health.ActiveTurns == nil {
		return healthEnvelope{}, fmt.Errorf("健康旁路未返回 active_turns")
	}
	lastPoll, err := parseHealthLastPollAt(health.LastPollAt)
	if err != nil {
		return healthEnvelope{}, err
	}

	// Keep the legacy JSON shape for task-intake's strict decoder. These
	// booleans now report a local capability, never source authentication.
	notify := healthProgramNotify{Enabled: true}
	if sourceSet {
		notify.Source = healthOptionalString(source)
		authorized := true
		notify.SourceAuthorized = &authorized
	}

	cliVersion, cliCommit := healthCLIStamps()
	return healthEnvelope{
		Status:        "ok",
		DaemonRunning: *health.DaemonRunning,
		ActiveTurns:   *health.ActiveTurns,
		LastPollAt:    lastPoll,
		// Server stamps stay null: GET /api/status PersistLeakedProcesses on
		// every read (mkdir + atomic write). Contract allows null and does not
		// treat it as failure. CLI stamps come from this binary's ldflags.
		ServerVersion: nil,
		ServerCommit:  nil,
		CLIVersion:    cliVersion,
		CLICommit:     cliCommit,
		ProgramNotify: notify,
		Subscriptions: healthSubscriptionsFromConfig(cfg, source, sourceSet),
	}, nil
}

// loadHealthConfig keeps dingconfig.Load's fail-closed behaviour but splits its
// single untyped error into the two causes an operator can act on. Load is
// ReadFile + yaml.Unmarshal + ApplyDefaults + Validate and returns each stage's
// error unwrapped, so the read stage is identifiable here as *fs.PathError
// without changing dingconfig or inventing a partial-success envelope.
func loadHealthConfig(path string) (*dingconfig.Config, error) {
	cfg, err := dingconfig.Load(path)
	if err == nil {
		return cfg, nil
	}
	if healthConfigUnreadable(path, err) {
		// The *fs.PathError already carries the path; do not repeat it.
		return nil, fmt.Errorf("%s：%w", healthDiagConfigUnreadable, err)
	}
	return nil, fmt.Errorf("%s（%s）：%w", healthDiagConfigInvalid, path, err)
}

// healthConfigUnreadable reports whether Load failed before it could look at the
// contents: missing path, permission denied, or a directory where a file was
// expected. The os.Stat fallback keeps the label honest if dingconfig ever wraps
// its read error — "内容非法" is only claimed for a file that is really there.
func healthConfigUnreadable(path string, err error) bool {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return true
	}
	_, statErr := os.Stat(path)
	return statErr != nil
}

// healthBypassError labels the verb's only HTTP call so stderr can tell "the
// server is not answering" from "the server answered something wrong". Only
// transport failures are relabelled: a non-2xx keeps its status-bearing
// apiError text, and an undecodable or incomplete body keeps its own specific
// message — calling either of those "unreachable" would send the operator to
// the wrong fix. Every branch stays fail-closed in the caller.
func healthBypassError(err error, timeout time.Duration) error {
	var netErr net.Error
	if err == nil || !errors.As(err, &netErr) {
		return err
	}
	if netErr.Timeout() {
		return fmt.Errorf("%s：健康旁路超时（上限 %s）：%w", healthDiagServerUnreachable, timeout, err)
	}
	return fmt.Errorf("%s：%w", healthDiagServerUnreachable, err)
}

// healthCLIStamps renders this binary's build identity for the envelope. The
// contract wants null when a stamp is unavailable, and the compiled-in
// placeholders (unstampedVersion / unstampedCommit, see buildinfo.go) mean
// -ldflags never ran — so an unstamped build must not echo "dev"/"none" as if
// they were real identity. buildStamp.stamped() is the rule doctor and status
// already apply to the CLI/server pair; reusing it keeps one definition of
// "unstamped" instead of a second, string-matching one here.
func healthCLIStamps() (*string, *string) {
	stamp := buildStamp{Version: version, Commit: commit}
	if !stamp.stamped() {
		return nil, nil
	}
	// stamped() proves Commit is real; Version can still be the placeholder when
	// a build injected only the commit, and that field is then unavailable too.
	return healthStampedField(stamp.Version, unstampedVersion), healthStampedField(stamp.Commit, unstampedCommit)
}

// healthStampedField keeps a real stamp value and nulls a field that still
// carries its placeholder.
func healthStampedField(value, placeholder string) *string {
	if strings.EqualFold(strings.TrimSpace(value), placeholder) {
		return nil
	}
	return healthOptionalString(value)
}

// healthSubscriptionsFromConfig derives the four envelope fields from the
// already-loaded local config. This is the B1 lock-free path: we do not call
// GET /api/subscriptions (that handler holds Store.mu and may ReadFile).
//
// Deployment assumption: the CLI and the running server share this config file
// (same --config / CC_STAND_CONFIG). A second instance with a different file
// would see that file's list, not the other process's in-memory view.
//
// enabled uses SubscriptionConfig.IsEnabled (nil || *Enabled), matching both
// the previous HTTP decode (missing JSON enabled → true) and the runtime gate.
func healthSubscriptionsFromConfig(cfg *dingconfig.Config, source string, sourceSet bool) []healthSubscription {
	if cfg == nil {
		return []healthSubscription{}
	}
	subs := make([]healthSubscription, 0, len(cfg.Subscriptions))
	for _, sub := range cfg.Subscriptions {
		entry := healthSubscription{
			ID:      sub.ID,
			Name:    sub.Name,
			Enabled: sub.IsEnabled(),
		}
		if sourceSet {
			allowed := entry.Enabled && sub.AllowExtendedSend
			entry.NotifyAllowed = &allowed
		}
		subs = append(subs, entry)
	}
	return subs
}

func parseHealthLastPollAt(raw json.RawMessage) (*string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, fmt.Errorf("last_poll_at 不是字符串或 null")
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	if _, err := time.Parse(time.RFC3339, value); err != nil {
		return nil, fmt.Errorf("last_poll_at 不是 RFC3339")
	}
	return &value, nil
}

func healthOptionalString(value string) *string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	v := value
	return &v
}

func writeHealthText(w io.Writer, envelope healthEnvelope) {
	daemon := "stopped"
	if envelope.DaemonRunning {
		daemon = "running"
	}
	lastPoll := "never"
	if envelope.LastPollAt != nil {
		lastPoll = *envelope.LastPollAt
	}
	fmt.Fprintf(w, "status:        %s\n", envelope.Status)
	fmt.Fprintf(w, "daemon:        %s\n", daemon)
	fmt.Fprintf(w, "active_turns:  %d\n", envelope.ActiveTurns)
	fmt.Fprintf(w, "last_poll_at:  %s\n", lastPoll)
	fmt.Fprintf(w, "server:        %s\n", healthStampText(envelope.ServerVersion, envelope.ServerCommit))
	fmt.Fprintf(w, "cli:           %s\n", healthStampText(envelope.CLIVersion, envelope.CLICommit))
	fmt.Fprintf(w, "subscriptions: %d\n", len(envelope.Subscriptions))
	for _, sub := range envelope.Subscriptions {
		fmt.Fprintf(w, "  %s  %s  enabled=%t  notify_allowed=%s\n",
			sub.ID, sub.Name, sub.Enabled, healthBoolPointerText(sub.NotifyAllowed))
	}
}

func healthStampText(version, commit *string) string {
	if version == nil && commit == nil {
		return "unknown"
	}
	v, c := healthPointerText(version), healthPointerText(commit)
	if v == "-" {
		v = "unknown"
	}
	if c == "-" {
		return v
	}
	return v + " (" + c + ")"
}

func healthPointerText(value *string) string {
	if value == nil {
		return "-"
	}
	return *value
}

func healthBoolPointerText(value *bool) string {
	if value == nil {
		return "-"
	}
	return strconv.FormatBool(*value)
}
