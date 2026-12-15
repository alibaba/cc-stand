package main

import (
	"flag"
	"fmt"
	"sort"
	"strings"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// runStatusCmd implements `cc-stand status`: a single headless health overview
// (server, daemon, DWS link, and inbox backlog) so the operator can see system
// state without opening the web console.
func runStatusCmd(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	_ = fs.Parse(args)

	var status map[string]any
	if err := apiGet(*configPath, "/api/status", &status); err != nil {
		fatalErr(err)
	}
	var daemon map[string]any
	daemonErr := apiGet(*configPath, "/api/daemon/status", &daemon)
	var dws bridge.DWSStatusResponse
	dwsErr := apiGet(*configPath, "/api/dws/status", &dws)
	var schedule bridge.ScheduleStatus
	scheduleErr := apiGet(*configPath, "/api/schedules/status", &schedule)
	items, inboxErr := fetchInbox(*configPath, "", false)

	if *asJSON {
		// The JSON face answers to scripts and other agents, so it must not turn
		// "the server did not answer" into a negative fact either: a failed fetch
		// leaves the zero-valued struct, which reads as
		// `installed:false`/`authenticated:false`/`schedule_enabled:false`/`total:0`
		// and `inbox_count:0` — indistinguishable from a real negative. Each block
		// therefore carries its fetch error as a sibling field (`null` when the
		// data is trustworthy), which is additive: existing consumers keep reading
		// the same objects.
		printJSON(map[string]any{
			"status":         status,
			"daemon":         daemon,
			"daemon_error":   statusFetchError(daemonErr),
			"dws":            dws,
			"dws_error":      statusFetchError(dwsErr),
			"schedule":       schedule,
			"schedule_error": statusFetchError(scheduleErr),
			"inbox_count":    len(items),
			"inbox_error":    statusFetchError(inboxErr),
		})
		return
	}

	fmt.Printf("cc-stand %v  (pid %v)\n", status["version"], status["pid"])
	fmt.Println(compareBuildStamps(
		buildStamp{Version: version, Commit: commit, BuildTime: buildTime},
		buildStampFromStatus(status), true).summaryLine())
	fmt.Printf("server:   %v\n", status["server_addr"])
	fmt.Printf("config:   %v\n", status["config_path"])
	fmt.Printf("data_dir: %v\n", status["data_dir"])
	fmt.Printf("daemon:   %s\n", daemonLabel(daemon))
	fmt.Printf("dws:      %s\n", dwsStatusLine(dws, dwsErr))
	fmt.Printf("schedule: %s\n", scheduleSummary(schedule, scheduleErr))
	if agents, ok := status["registered_agents"].([]any); ok && len(agents) > 0 {
		labels := make([]string, 0, len(agents))
		for _, a := range agents {
			labels = append(labels, fmt.Sprint(a))
		}
		fmt.Printf("agents:   %s\n", strings.Join(labels, ", "))
	}
	fmt.Printf("inbox:    %d item(s)%s%s\n", len(items), inboxByStatus(items), inboxFetchNote(inboxErr))
}

// statusFetchError renders one block's fetch failure for the JSON face: nil (JSON
// `null`) when the payload is trustworthy, the reason otherwise. `null` versus a
// string is what separates "the server said no" from "the server did not answer".
func statusFetchError(err error) any {
	if err == nil {
		return nil
	}
	return err.Error()
}

// inboxFetchNote keeps the text face honest about the same distinction: a failed
// inbox fetch must not print a bare count that reads as "nothing pending".
func inboxFetchNote(err error) string {
	if err == nil {
		return ""
	}
	return " (unknown: 无法读取 inbox: " + err.Error() + ")"
}

// runPoll triggers a single poll on the running server (distinct from the
// `poll-once` command, which drives the engine in-process without a server).
func runPoll(args []string) {
	fs := flag.NewFlagSet("poll", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	_ = fs.Parse(args)
	var resp struct {
		NewMessages int `json:"new_messages"`
	}
	if err := apiPost(*configPath, "/api/poll-once", struct{}{}, &resp); err != nil {
		fatalErr(err)
	}
	fmt.Printf("new_messages=%d\n", resp.NewMessages)
}

func daemonLabel(d map[string]any) string {
	if d == nil {
		return "unknown"
	}
	if running, _ := d["running"].(bool); running {
		if pid := d["pid"]; pid != nil {
			return fmt.Sprintf("running (pid %v)", pid)
		}
		return "running"
	}
	return "stopped"
}

// dwsStatusLine renders the `dws:` line. A failed fetch must never read as a
// negative fact: with the error discarded, the zero-valued response rendered as
// "not installed", which is the same failure shape P3 fixed for build stamps —
// unavailable data presented as healthy-but-empty. The distinction is not
// cosmetic here: the identity fields feed isSelfMessage, so an operator who
// reads "not installed" or a bare "authenticated" cannot tell that the
// owner-reply guard and outbound attribution have silently stopped working.
func dwsStatusLine(st bridge.DWSStatusResponse, fetchErr error) string {
	if fetchErr != nil {
		return "unknown (无法读取 DWS 状态: " + fetchErr.Error() + ")"
	}
	return dwsSummary(st)
}

// scheduleSummary is the same rule for the schedule block: a failed fetch is
// "unknown", not "disabled, 0 active / 0 total".
func scheduleSummary(st bridge.ScheduleStatus, fetchErr error) string {
	if fetchErr != nil {
		return "unknown (无法读取调度状态: " + fetchErr.Error() + ")"
	}
	return fmt.Sprintf("%s, %d active / %d total (%d with error)",
		scheduleEnabledLabel(st.ScheduleEnabled), st.ActiveJobs, st.Total, st.JobsWithError)
}

func dwsSummary(st bridge.DWSStatusResponse) string {
	switch {
	case !st.Installed:
		return "not installed"
	case !st.Authenticated:
		return "installed, not logged in (run: cc-stand dws login)"
	case !st.VersionOK:
		return "version too old (upgrade from Web settings)"
	case st.SelfOK && st.Self != nil:
		label := "ok — " + selfLabel(st.Self)
		if st.SelfSource != "" {
			label += " (identity: " + st.SelfSource + ")"
		}
		pending := 0
		for _, identity := range st.IdentityProfiles {
			if !identity.Ready {
				pending++
			}
		}
		if pending > 0 {
			label += fmt.Sprintf("；%d 个组织身份待补全，请点「刷新连接」修复", pending)
		}
		return label
	case st.SelfDegraded:
		// Authentication was verified through the unread-conversations fallback,
		// but get-self failed, so Self is nil and msg.IsSelf cannot be derived.
		// That silently takes the owner-reply guard and outbound attribution out
		// of the loop (isSelfMessage swallows the identity error and returns
		// false), so it must not render as a bare "authenticated".
		//
		// This case must stay ahead of the "profiles pending" one: IdentityProfiles
		// is appended per configured profile regardless of whether any identity
		// resolved (bridge/dws_status.go), and SelfDegraded is set exactly when none
		// did, so both are true together whenever a profile list exists. Ordered the
		// other way the degraded fact — the one that says the guard is out of the
		// loop — is swallowed by the milder "identity incomplete" wording.
		label := "degraded — 已登录但身份不可用（get-self 失败）；本人消息识别与出站归属已退化，请点「刷新连接」"
		if st.SelfError != nil {
			if st.SelfError.Kind != "" {
				label += "（" + st.SelfError.Kind + "）"
			} else if st.SelfError.Message != "" {
				label += "（" + st.SelfError.Message + "）"
			}
		}
		return label
	case len(st.IdentityProfiles) > 0:
		return "已登录，账号身份待补全；已验证的 @我仍可触发，请点「刷新连接」自动修复或填写 openDingTalkId"
	default:
		return "authenticated"
	}
}

func selfLabel(s *platformapi.SelfInfo) string {
	if s == nil {
		return ""
	}
	name := s.Nick
	if name == "" {
		name = s.Name
	}
	if s.UserID != "" {
		return fmt.Sprintf("%s (%s)", name, s.UserID)
	}
	return name
}

// inboxByStatus renders a compact " (draft: 2, processing: 1)" breakdown.
func inboxByStatus(items []bridge.InboxItem) string {
	if len(items) == 0 {
		return ""
	}
	counts := map[string]int{}
	for _, it := range items {
		counts[string(it.Status)]++
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s: %d", k, counts[k]))
	}
	return " (" + strings.Join(parts, ", ") + ")"
}
