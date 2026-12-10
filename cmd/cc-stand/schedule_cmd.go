package main

import (
	"flag"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/internal/textutil"
)

func runSchedule(args []string) {
	verb := "list"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		verb, rest = args[0], args[1:]
	}
	switch verb {
	case "add", "create":
		scheduleAdd(rest)
	case "list", "ls":
		scheduleList(rest)
	case "show", "view":
		scheduleShow(rest)
	case "edit", "update":
		scheduleEdit(rest)
	case "rm", "remove", "delete":
		scheduleRemove(rest)
	case "run", "exec":
		scheduleRun(rest)
	case "runs", "history":
		scheduleRuns(rest)
	case "enable":
		scheduleSetEnabled(rest, true)
	case "disable":
		scheduleSetEnabled(rest, false)
	case "pause":
		schedulePauseResume(rest, "pause")
	case "resume":
		schedulePauseResume(rest, "resume")
	case "status":
		scheduleStatus(rest)
	default:
		fmt.Fprintf(os.Stderr, "unknown schedule verb %q\n", verb)
		fmt.Fprintln(os.Stderr, scheduleUsage)
		os.Exit(2)
	}
}

const scheduleUsage = `usage: cc-stand schedule [verb]

  add (--cron <expr>|--once <time>) (--sub <id>|--self) --prompt <text> [--desc <text>] [--disabled]
  list [--json]
  show <id> [--json]
  edit <id> [--cron <expr>|--once <time>] [--sub <id>|--self] [--prompt <text>] [--desc <text>] [--enabled true|false]
  rm <id>
  run <id> [--json]
  runs <id> [--limit N] [--json]
  enable <id>
  disable <id>
  pause
  resume
  status [--json]`

func scheduleAdd(args []string) {
	fs := flag.NewFlagSet("schedule add", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	cronExpr := fs.String("cron", "", "5-field cron expression")
	once := fs.String("once", "", "one-time trigger (RFC3339 or YYYY-MM-DD HH:mm local time)")
	subID := fs.String("sub", "", "target subscription id")
	self := fs.Bool("self", false, "target the global self assistant")
	prompt := fs.String("prompt", "", "proactive instruction")
	desc := fs.String("desc", "", "description")
	disabled := fs.Bool("disabled", false, "create disabled")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	_ = fs.Parse(args)
	set := visitedFlags(fs)
	if set["cron"] == set["once"] {
		fatalErr(fmt.Errorf("exactly one of --cron or --once is required"))
	}
	normalizedCron, onceAt, err := parseScheduleTiming(*cronExpr, *once)
	if err != nil {
		fatalErr(err)
	}
	if strings.TrimSpace(*prompt) == "" || ((strings.TrimSpace(*subID) == "") == !*self) {
		fmt.Fprintln(os.Stderr, "usage: cc-stand schedule add (--cron <expr>|--once <time>) (--sub <id>|--self) --prompt <text>")
		os.Exit(2)
	}
	enabled := !*disabled
	req := bridge.ScheduleCreateRequest{
		CronExpr:    normalizedCron,
		OnceAt:      onceAt,
		Prompt:      *prompt,
		Description: *desc,
		Enabled:     &enabled,
	}
	if *self {
		req.TargetType = bridge.ScheduleTargetSelf
	} else {
		req.TargetType = bridge.ScheduleTargetSubscription
		req.TargetID = strings.TrimSpace(*subID)
	}
	var out bridge.ScheduleView
	if err := apiPost(*configPath, "/api/schedules", req, &out); err != nil {
		fatalErr(err)
	}
	if *asJSON {
		printJSON(out)
		return
	}
	fmt.Printf("schedule created: %s\n", out.ID)
	fmt.Printf("next run: %s\n", scheduleNextLabel(&out))
}

func scheduleList(args []string) {
	fs := flag.NewFlagSet("schedule list", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	_ = fs.Parse(args)
	var out []bridge.ScheduleView
	if err := apiGet(*configPath, "/api/schedules", &out); err != nil {
		fatalErr(err)
	}
	if *asJSON {
		printJSON(out)
		return
	}
	if len(out) == 0 {
		fmt.Println("no schedules configured")
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tENABLED\tTARGET\tSCHEDULE\tNEXT RUN\tLAST RUN\tERROR")
	for i := range out {
		v := &out[i]
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			v.ID, yesNo(v.Enabled), scheduleTargetLabel(v), scheduleTimingLabel(v),
			scheduleNextLabel(v), shortTime(v.LastRunAt), dash(textutil.Truncate(v.LastError, 40)))
	}
	_ = tw.Flush()
}

func scheduleShow(args []string) {
	id, args := leadingScheduleID(args)
	fs := flag.NewFlagSet("schedule show", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	mustParseCLIArgs(fs, args)
	if id == "" {
		id = firstPositional(fs.Args())
	}
	if id == "" {
		fmt.Fprintln(os.Stderr, "usage: cc-stand schedule show <id>")
		os.Exit(2)
	}
	var out bridge.ScheduleView
	if err := apiGet(*configPath, "/api/schedules/"+url.PathEscape(id), &out); err != nil {
		fatalErr(err)
	}
	if *asJSON {
		printJSON(out)
		return
	}
	printScheduleView(&out)
}

func scheduleEdit(args []string) {
	id := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id = args[0]
		args = args[1:]
	}
	fs := flag.NewFlagSet("schedule edit", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	cronExpr := fs.String("cron", "", "5-field cron expression")
	once := fs.String("once", "", "one-time trigger (RFC3339 or YYYY-MM-DD HH:mm local time)")
	subID := fs.String("sub", "", "target subscription id")
	self := fs.Bool("self", false, "target the global self assistant")
	prompt := fs.String("prompt", "", "proactive instruction")
	desc := fs.String("desc", "", "description")
	enabled := fs.String("enabled", "", "true or false")
	mustParseCLIArgs(fs, args)
	_ = self
	if id == "" {
		id = firstPositional(fs.Args())
	}
	if id == "" {
		fmt.Fprintln(os.Stderr, "usage: cc-stand schedule edit <id> [options]")
		os.Exit(2)
	}
	set := visitedFlags(fs)
	if set["self"] && set["sub"] {
		fatalErr(fmt.Errorf("--self and --sub cannot be used together"))
	}
	if set["cron"] && set["once"] {
		fatalErr(fmt.Errorf("--cron and --once cannot be used together"))
	}
	req := map[string]any{}
	if set["cron"] {
		req["cron_expr"] = *cronExpr
	}
	if set["once"] {
		_, onceAt, err := parseScheduleTiming("", *once)
		if err != nil {
			fatalErr(err)
		}
		req["once_at"] = onceAt
	}
	if set["prompt"] {
		req["prompt"] = *prompt
	}
	if set["desc"] {
		req["description"] = *desc
	}
	if set["sub"] {
		req["target_type"] = bridge.ScheduleTargetSubscription
		req["target_id"] = strings.TrimSpace(*subID)
	}
	if set["self"] {
		req["target_type"] = bridge.ScheduleTargetSelf
		req["target_id"] = ""
	}
	if set["enabled"] {
		v, err := strconv.ParseBool(*enabled)
		if err != nil {
			fatalErr(fmt.Errorf("--enabled must be true or false"))
		}
		req["enabled"] = v
	}
	var out bridge.ScheduleView
	if err := apiRequest(*configPath, "PATCH", "/api/schedules/"+url.PathEscape(id), req, &out); err != nil {
		fatalErr(err)
	}
	fmt.Printf("%s: updated\n", out.ID)
}

func scheduleRemove(args []string) {
	id, args := leadingScheduleID(args)
	fs := flag.NewFlagSet("schedule rm", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	mustParseCLIArgs(fs, args)
	if id == "" {
		id = firstPositional(fs.Args())
	}
	if id == "" {
		fmt.Fprintln(os.Stderr, "usage: cc-stand schedule rm <id>")
		os.Exit(2)
	}
	if err := apiRequest(*configPath, "DELETE", "/api/schedules/"+url.PathEscape(id), nil, nil); err != nil {
		fatalErr(err)
	}
	fmt.Printf("%s: removed\n", id)
}

func scheduleRun(args []string) {
	id, args := leadingScheduleID(args)
	fs := flag.NewFlagSet("schedule run", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	mustParseCLIArgs(fs, args)
	if id == "" {
		id = firstPositional(fs.Args())
	}
	if id == "" {
		fmt.Fprintln(os.Stderr, "usage: cc-stand schedule run <id>")
		os.Exit(2)
	}
	var out bridge.ScheduleRunResult
	if err := apiPost(*configPath, "/api/schedules/"+url.PathEscape(id)+"/run", struct{}{}, &out); err != nil {
		fatalErr(err)
	}
	if *asJSON {
		printJSON(out)
		return
	}
	if out.Warning != "" {
		fmt.Printf("warning: %s\n", out.Warning)
	}
	fmt.Printf("schedule run started: %s\n", id)
	if out.Item != nil {
		fmt.Printf("item: %s\n", out.Item.ID)
		fmt.Printf("status: %s\n", out.Item.Status)
	}
}

func scheduleRuns(args []string) {
	id, args := leadingScheduleID(args)
	fs := flag.NewFlagSet("schedule runs", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	limit := fs.Int("limit", 50, "max runs")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	mustParseCLIArgs(fs, args)
	if id == "" {
		id = firstPositional(fs.Args())
	}
	if id == "" {
		fmt.Fprintln(os.Stderr, "usage: cc-stand schedule runs <id> [--limit N]")
		os.Exit(2)
	}
	var out []bridge.ScheduleRun
	if err := apiGet(*configPath, "/api/schedules/"+url.PathEscape(id)+"/runs?limit="+strconv.Itoa(*limit), &out); err != nil {
		fatalErr(err)
	}
	if *asJSON {
		printJSON(out)
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "RUN\tTRIGGER\tSTATUS\tSTARTED\tITEM\tERROR")
	for i := range out {
		r := &out[i]
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.RunID, r.Trigger, r.Status, shortTime(r.StartedAt), dash(r.ItemID), dash(textutil.Truncate(r.Error, 40)))
	}
	_ = tw.Flush()
}

func scheduleSetEnabled(args []string, enabled bool) {
	id, args := leadingScheduleID(args)
	name := "schedule enable"
	if !enabled {
		name = "schedule disable"
	}
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	mustParseCLIArgs(fs, args)
	if id == "" {
		id = firstPositional(fs.Args())
	}
	if id == "" {
		fmt.Fprintf(os.Stderr, "usage: cc-stand %s <id>\n", name)
		os.Exit(2)
	}
	body := map[string]any{"enabled": enabled}
	if err := apiRequest(*configPath, "PATCH", "/api/schedules/"+url.PathEscape(id), body, nil); err != nil {
		fatalErr(err)
	}
	fmt.Printf("%s: enabled=%s\n", id, yesNo(enabled))
}

func schedulePauseResume(args []string, action string) {
	fs := flag.NewFlagSet("schedule "+action, flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	_ = fs.Parse(args)
	var out bridge.ScheduleStatus
	if err := apiPost(*configPath, "/api/schedules/"+action, struct{}{}, &out); err != nil {
		fatalErr(err)
	}
	if *asJSON {
		printJSON(out)
		return
	}
	fmt.Printf("schedule: %s\n", scheduleEnabledLabel(out.ScheduleEnabled))
}

func scheduleStatus(args []string) {
	fs := flag.NewFlagSet("schedule status", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	_ = fs.Parse(args)
	var out bridge.ScheduleStatus
	if err := apiGet(*configPath, "/api/schedules/status", &out); err != nil {
		fatalErr(err)
	}
	if *asJSON {
		printJSON(out)
		return
	}
	fmt.Printf("schedule: %s\n", scheduleEnabledLabel(out.ScheduleEnabled))
	fmt.Printf("daemon: %s\n", runningLabel(out.DaemonRunning))
	fmt.Printf("jobs: %d total, %d active, %d disabled\n", out.Total, out.ActiveJobs, out.DisabledJobs)
	fmt.Printf("errors: %d job(s) with last_error\n", out.JobsWithError)
	if out.NextRunAt != nil {
		fmt.Printf("next: %s at %s\n", out.NextScheduleID, shortTime(*out.NextRunAt))
	} else {
		fmt.Println("next: none")
	}
}

func scheduleNextLabel(v *bridge.ScheduleView) string {
	if v.NextRunAt != nil {
		return shortTime(*v.NextRunAt)
	}
	if v.DisabledReason != "" {
		return strings.ReplaceAll(v.DisabledReason, "_", " ")
	}
	return "-"
}

func scheduleTargetLabel(v *bridge.ScheduleView) string {
	if v.TargetType == bridge.ScheduleTargetSelf {
		return "self:" + v.TargetID
	}
	return v.TargetID
}

func scheduleTimingLabel(v *bridge.ScheduleView) string {
	if v.OnceAt != nil {
		return "once " + v.OnceAt.Local().Format("2006-01-02 15:04")
	}
	return v.CronExpr
}

func printScheduleView(v *bridge.ScheduleView) {
	fmt.Printf("id: %s\n", v.ID)
	fmt.Printf("enabled: %s\n", yesNo(v.Enabled))
	fmt.Printf("target: %s\n", scheduleTargetLabel(v))
	if v.OnceAt != nil {
		fmt.Printf("once: %s\n", v.OnceAt.Format(time.RFC3339))
	} else {
		fmt.Printf("cron: %s\n", v.CronExpr)
	}
	fmt.Printf("next_run: %s\n", scheduleNextLabel(v))
	fmt.Printf("last_run: %s\n", shortTime(v.LastRunAt))
	fmt.Printf("last_success: %s\n", shortTime(v.LastSuccessAt))
	fmt.Printf("last_error: %s\n", dash(v.LastError))
	if v.Description != "" {
		fmt.Printf("description: %s\n", v.Description)
	}
	fmt.Printf("prompt: %s\n", v.Prompt)
}

func shortTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Format("2006-01-02 15:04")
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func dash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func scheduleEnabledLabel(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "paused"
}

func runningLabel(running bool) string {
	if running {
		return "running"
	}
	return "stopped"
}

func leadingScheduleID(args []string) (string, []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args[0], args[1:]
	}
	return "", args
}

func parseScheduleTiming(cronExpr, once string) (string, *time.Time, error) {
	cronExpr = strings.TrimSpace(cronExpr)
	once = strings.TrimSpace(once)
	if (cronExpr == "") == (once == "") {
		return "", nil, fmt.Errorf("exactly one of --cron or --once is required")
	}
	if cronExpr != "" {
		return cronExpr, nil, nil
	}
	parsed, err := time.Parse(time.RFC3339, once)
	if err != nil {
		parsed, err = time.ParseInLocation("2006-01-02 15:04", once, time.Local)
	}
	if err != nil {
		return "", nil, fmt.Errorf("--once must be RFC3339 or local YYYY-MM-DD HH:mm")
	}
	return "", &parsed, nil
}
