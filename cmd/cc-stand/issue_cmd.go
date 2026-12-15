package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/internal/distribution"
	"github.com/alibaba/cc-stand/internal/issue"
)

const defaultIssueRepo = distribution.DefaultIssueRepo

// issueCommandRunner is kept as the seam for tests and internal tooling that
// provides an alternative mcporter runner.
var issueCommandRunner issue.CommandRunner = issue.ExecRunner

func runIssue(args []string) {
	verb := "create"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		verb, rest = args[0], args[1:]
	}
	switch verb {
	case "create", "bug":
		issueCreate(rest, false)
	case "req", "requirement":
		issueCreate(rest, true)
	default:
		fmt.Fprintf(os.Stderr, "unknown issue verb %q\n", verb)
		fmt.Fprintln(os.Stderr, "usage: cc-stand issue create --title <title> [--actual ... --expected ... --steps ...]")
		os.Exit(2)
	}
}

func issueCreate(args []string, forceReq bool) {
	fs := flag.NewFlagSet("issue create", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	repo := fs.String("repo", defaultIssueRepo, "issue target repo (owner/name)")
	title := fs.String("title", "", "issue title")
	priority := fs.String("priority", "P2", "priority: P0, P1, or P2")
	asReq := fs.Bool("req", forceReq, "create a requirement instead of a bug")
	description := fs.String("description", "", "free-form description")
	steps := fs.String("steps", "", "reproduction steps")
	expected := fs.String("expected", "", "expected behavior")
	actual := fs.String("actual", "", "actual behavior")
	impact := fs.String("impact", "", "impact scope")
	assignee := fs.String("assignee", "", "assignee (internal backend only)")
	includeDiagnostics := fs.Bool("diagnostics", true, "include cc-stand status and log tail")
	noDiagnostics := fs.Bool("no-diagnostics", false, "do not include cc-stand status and log tail")
	printOnly := fs.Bool("print", false, "print issue markdown instead of submitting")
	dryRun := fs.Bool("dry-run", false, "alias for --print")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	backend := fs.String("backend", "", "issue backend: local (print) or an overlay-registered name")
	_ = fs.Parse(args)

	trimmedTitle := strings.TrimSpace(*title)
	if trimmedTitle == "" {
		fmt.Fprintln(os.Stderr, "issue create requires --title")
		os.Exit(2)
	}
	issueType := "BUG"
	if *asReq {
		issueType = "REQ"
	}
	fullTitle, err := issueTitle(*priority, trimmedTitle)
	if err != nil {
		fatalErr(err)
	}
	body := issueMarkdown(issueType, issueReport{
		Description: strings.TrimSpace(*description),
		Steps:       strings.TrimSpace(*steps),
		Expected:    strings.TrimSpace(*expected),
		Actual:      strings.TrimSpace(*actual),
		Impact:      strings.TrimSpace(*impact),
		Diagnostics: *includeDiagnostics && !*noDiagnostics,
		ConfigPath:  *configPath,
	})
	if *printOnly || *dryRun {
		if *asJSON {
			printJSON(map[string]any{"repo": *repo, "title": fullTitle, "issueType": issueType, "description": body})
			return
		}
		fmt.Printf("# %s\n\n%s\n", fullTitle, body)
		return
	}
	result, err := submitIssue(*backend, *repo, fullTitle, issueType, body, strings.TrimSpace(*assignee))
	if err != nil {
		if *asJSON {
			printJSON(map[string]any{
				"submitted":   false,
				"error":       err.Error(),
				"repo":        *repo,
				"title":       fullTitle,
				"issueType":   issueType,
				"description": body,
			})
			return
		}
		if errors.Is(err, issue.ErrNoBackend) {
			fmt.Println(issueManualHint(*repo))
		} else {
			fmt.Printf("submit issue failed: %v\n\n", err)
			fmt.Println(issueManualHint(*repo))
		}
		fmt.Printf("\n# %s\n\n%s\n", fullTitle, body)
		return
	}
	if *asJSON {
		fmt.Print(string(result.Raw))
		if len(result.Raw) == 0 || result.Raw[len(result.Raw)-1] != '\n' {
			fmt.Println()
		}
		return
	}
	fmt.Println(result.Summary)
}

// issueBackendFor resolves the submit backend. --backend wins, then the
// CC_STAND_ISSUE_BACKEND override / build default. Unknown or unregistered
// names degrade to the printable local report (see issue.Resolve).
func issueBackendFor(name string) issue.Backend {
	return issue.Resolve(name, issueCommandRunner)
}

func submitIssue(backendName, repo, title, issueType, body, assignee string) (issue.Result, error) {
	return issueBackendFor(backendName).Submit(issue.Request{
		Repo:        repo,
		Title:       title,
		IssueType:   issueType,
		Description: body,
		Assignee:    assignee,
	})
}

func issueManualHint(repo string) string {
	return fmt.Sprintf("Here is the report to submit manually at %s (repo %s):", distribution.IssuesURL(), repo)
}

func issueTitle(priority, title string) (string, error) {
	priority = strings.ToUpper(strings.TrimSpace(priority))
	if priority == "" {
		priority = "P2"
	}
	if priority != "P0" && priority != "P1" && priority != "P2" {
		return "", fmt.Errorf("priority must be P0, P1, or P2")
	}
	if strings.HasPrefix(title, "【P") {
		return title, nil
	}
	return fmt.Sprintf("【%s】%s", priority, title), nil
}

type issueReport struct {
	Description string
	Steps       string
	Expected    string
	Actual      string
	Impact      string
	Diagnostics bool
	ConfigPath  string
}

func issueMarkdown(issueType string, report issueReport) string {
	var sb strings.Builder
	if issueType == "REQ" {
		sb.WriteString("## 背景\n\n")
		writeIssueValue(&sb, report.Description, "请描述为什么需要这个能力。\n")
		sb.WriteString("\n## 目标\n\n")
		writeIssueValue(&sb, report.Expected, "请描述期望达成的效果。\n")
		sb.WriteString("\n## 验收标准\n\n- [ ] 待补充\n")
	} else {
		sb.WriteString("## 问题描述\n\n")
		writeIssueValue(&sb, report.Description, "请描述遇到的问题。\n")
		sb.WriteString("\n## 复现步骤\n\n")
		writeIssueValue(&sb, report.Steps, "1. 待补充\n")
		sb.WriteString("\n## 期望行为\n\n")
		writeIssueValue(&sb, report.Expected, "待补充\n")
		sb.WriteString("\n## 实际行为\n\n")
		writeIssueValue(&sb, report.Actual, "待补充\n")
		sb.WriteString("\n## 影响\n\n")
		writeIssueValue(&sb, report.Impact, "待补充\n")
	}
	if report.Diagnostics {
		sb.WriteString("\n## cc-stand 诊断\n\n")
		sb.WriteString(buildIssueDiagnostics(report.ConfigPath))
	}
	return sb.String()
}

func writeIssueValue(sb *strings.Builder, value, fallback string) {
	if strings.TrimSpace(value) == "" {
		sb.WriteString(fallback)
		return
	}
	sb.WriteString(value)
	if !strings.HasSuffix(value, "\n") {
		sb.WriteString("\n")
	}
}

func buildIssueDiagnostics(configPath string) string {
	cfg, err := dingconfig.Ensure(configPath)
	if err != nil {
		return fmt.Sprintf("- config: %v\n", err)
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("- config: `%s`\n", configPath))
	sb.WriteString(fmt.Sprintf("- data_dir: `%s`\n", cfg.Runtime.DataDir))
	if status := issueStatusSnapshot(configPath); status != "" {
		sb.WriteString("\n```json\n")
		sb.WriteString(status)
		sb.WriteString("\n```\n")
	}
	logs := collectLogEntries(logCandidates(cfg.Runtime.DataDir, "auto"), 40, "")
	if len(logs) > 0 {
		sb.WriteString("\n### 最近日志\n\n```text\n")
		for _, line := range logs {
			sb.WriteString("[")
			sb.WriteString(line.Source)
			sb.WriteString("] ")
			sb.WriteString(line.Line)
			sb.WriteByte('\n')
		}
		sb.WriteString("```\n")
	}
	return sb.String()
}

func issueStatusSnapshot(configPath string) string {
	snapshot := map[string]any{}
	var status map[string]any
	if err := apiGet(configPath, "/api/status", &status); err != nil {
		snapshot["server_error"] = err.Error()
	} else {
		snapshot["status"] = status
	}
	var daemon map[string]any
	if err := apiGet(configPath, "/api/daemon/status", &daemon); err == nil {
		snapshot["daemon"] = daemon
	}
	var dws bridge.DWSStatusResponse
	if err := apiGet(configPath, "/api/dws/status", &dws); err == nil {
		snapshot["dws"] = map[string]any{
			"installed":     dws.Installed,
			"authenticated": dws.Authenticated,
			"version_ok":    dws.VersionOK,
			"self_ok":       dws.SelfOK,
			"bin":           dws.Bin,
		}
	}
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return ""
	}
	return string(data)
}
