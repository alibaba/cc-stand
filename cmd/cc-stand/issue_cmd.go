package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"cc-stand/bridge"
	"cc-stand/dingconfig"
)

const defaultIssueRepo = "alidingtalk-dws/cc-stand"

var issueCommandRunner = func(name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return out, fmt.Errorf("%w: %s", err, msg)
		}
		return out, err
	}
	return out, nil
}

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
	repo := fs.String("repo", defaultIssueRepo, "Code repo path")
	title := fs.String("title", "", "issue title")
	priority := fs.String("priority", "P2", "priority: P0, P1, or P2")
	asReq := fs.Bool("req", forceReq, "create a requirement instead of a bug")
	description := fs.String("description", "", "free-form description")
	steps := fs.String("steps", "", "reproduction steps")
	expected := fs.String("expected", "", "expected behavior")
	actual := fs.String("actual", "", "actual behavior")
	impact := fs.String("impact", "", "impact scope")
	assignee := fs.String("assignee", "", "assignee nick name")
	includeDiagnostics := fs.Bool("diagnostics", true, "include cc-stand status and log tail")
	noDiagnostics := fs.Bool("no-diagnostics", false, "do not include cc-stand status and log tail")
	printOnly := fs.Bool("print", false, "print issue markdown instead of submitting")
	dryRun := fs.Bool("dry-run", false, "alias for --print")
	asJSON := fs.Bool("json", false, "emit raw JSON")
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
	out, err := submitCodeIssue(*repo, fullTitle, issueType, body, strings.TrimSpace(*assignee))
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
		fmt.Printf("submit issue failed: %v\n\n", err)
		fmt.Println("mcporter or OPEN_AONE_AUTHORIZATION is not ready. Here is the report to paste manually:")
		fmt.Printf("\n# %s\n\n%s\n", fullTitle, body)
		return
	}
	if *asJSON {
		fmt.Print(string(out))
		if len(out) == 0 || out[len(out)-1] != '\n' {
			fmt.Println()
		}
		return
	}
	fmt.Println(issueSubmitSummary(out))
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

func submitCodeIssue(repo, title, issueType, description, assignee string) ([]byte, error) {
	args := []string{
		"call", "code.create_issue",
		"repo=" + repo,
		"title=" + title,
		"issueType=" + issueType,
		"description=" + description,
		"--output", "json",
	}
	if assignee != "" {
		args = append(args, "assigneeNickName="+assignee)
	}
	return issueCommandRunner("mcporter", args...)
}

func issueSubmitSummary(out []byte) string {
	var raw any
	if json.Unmarshal(out, &raw) != nil {
		return strings.TrimSpace(string(out))
	}
	data, _ := json.Marshal(raw)
	return "issue created: " + string(data)
}
