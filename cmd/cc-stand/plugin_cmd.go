package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

func runPlugin(args []string) {
	if len(args) == 0 {
		printPluginUsage()
		os.Exit(2)
	}
	switch args[0] {
	case "check":
		runPluginCheck(args[1:])
	case "list":
		runPluginList(args[1:])
	case "act":
		runPluginAct(args[1:])
	case "-h", "--help", "help":
		printPluginUsage()
	default:
		fmt.Fprintf(os.Stderr, "unknown plugin subcommand: %s\n", args[0])
		printPluginUsage()
		os.Exit(2)
	}
}

func printPluginUsage() {
	fmt.Println(`Usage:
  cc-stand plugin check <dir> [--json]                  静态校验插件目录与 plugin.yaml
  cc-stand plugin list  [--data-dir <dir>] [--json]     列出已安装与可用插件
  cc-stand plugin act   <plugin>:<action> [flags]       经由四层权限闸门执行受控插件动作`)
}

// parseWithPositionals 解析 flags 和位置参数混排的命令行。标准库的 flag 遇到第一个位置参数就停下，
// 写在它后面的 flags 会被悄悄忽略。
func parseWithPositionals(fs *flag.FlagSet, args []string) ([]string, error) {
	var positionals []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return positionals, nil
		}
		positionals = append(positionals, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func runPluginCheck(args []string) {
	fs := flag.NewFlagSet("plugin check", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "output JSON report")
	dirs, _ := parseWithPositionals(fs, args)
	if len(dirs) != 1 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand plugin check <plugin-dir> [--json]")
		os.Exit(2)
	}
	dir := dirs[0]
	if strings.HasPrefix(dir, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, dir[2:])
		}
	}
	report := bridge.CheckPluginDir(dir)
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
	} else {
		if report.OK {
			fmt.Printf("OK: plugin %q (%s) passed static check\n", report.ID, report.Path)
		} else {
			fmt.Fprintf(os.Stderr, "FAILED: plugin %q (%s)\n", report.ID, report.Path)
			for _, e := range report.Errors {
				fmt.Fprintf(os.Stderr, "  [error] %s\n", e)
			}
		}
		for _, w := range report.Warnings {
			fmt.Printf("  [warn]  %s\n", w)
		}
	}
	if !report.OK {
		os.Exit(1)
	}
}

func runPluginList(args []string) {
	fs := flag.NewFlagSet("plugin list", flag.ExitOnError)
	configPath := fs.String("config", "", "config path")
	dataDirFlag := fs.String("data-dir", "", "data dir")
	sortBy := fs.String("sort", "stars", "community sort: stars | updated")
	asJSON := fs.Bool("json", false, "output JSON")
	_ = fs.Parse(args)

	cfgPath := strings.TrimSpace(*configPath)
	if cfgPath == "" {
		cfgPath = dingconfig.DefaultPath()
	}

	var entries []bridge.PluginEntry
	apiPath := "/api/plugins?sort=" + url.QueryEscape(strings.TrimSpace(*sortBy))
	var apiResp struct {
		Plugins []bridge.PluginEntry `json:"plugins"`
	}
	if strings.TrimSpace(*dataDirFlag) == "" || strings.TrimSpace(os.Getenv(serverAddrEnv)) != "" {
		if err := apiGetWithTimeout(cfgPath, apiPath, &apiResp, 5*time.Second); err == nil {
			entries = apiResp.Plugins
		}
	}

	if entries == nil {
		dataDir := strings.TrimSpace(*dataDirFlag)
		if dataDir == "" {
			cfg, err := dingconfig.Load(cfgPath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "load config (%s): %v\n", cfgPath, err)
				os.Exit(1)
			}
			dataDir = cfg.Runtime.DataDir
		}
		store, err := bridge.NewStore(dataDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "open store (若 server 正在运行，请通过 CC_STAND_ADDR=127.0.0.1:8430 查询): %v\n", err)
			os.Exit(1)
		}
		defer func() { _ = store.Close() }()

		pm := bridge.NewPluginManager(dataDir, store)
		var errList error
		entries, errList = pm.List(*sortBy)
		if errList != nil {
			fmt.Fprintf(os.Stderr, "list plugins: %v\n", errList)
			os.Exit(1)
		}
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"plugins": entries})
		return
	}
	for _, p := range entries {
		kind := "社区"
		if p.Official {
			kind = "官方"
		}
		fmt.Printf("%-14s %-10s %-18s [%s] %s\n", p.ID, p.Name, p.Status, kind, p.Summary)
	}
}

// errPluginActUsage：命令行写错了，还没有发出请求。
var errPluginActUsage = errors.New("usage: cc-stand plugin act <plugin>:<action> [--stand <id>] [--cc <id>] [--params '<json>']")

func runPluginAct(args []string) {
	err := runPluginActCommand(args, os.Stdout)
	switch {
	case err == nil || errors.Is(err, flag.ErrHelp):
	case errors.Is(err, errPluginActUsage):
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	default:
		fmt.Fprintf(os.Stderr, "plugin act failed: %v\n", err)
		os.Exit(1)
	}
}

func runPluginActCommand(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("plugin act", flag.ContinueOnError)
	configPath := fs.String("config", "", "config path")
	standID := fs.String("stand", "", "stand id")
	ccID := fs.String("cc", "", "cc rule id")
	itemID := fs.String("item", "", "inbox item id")
	paramsJSON := fs.String("params", "", "JSON object of action parameters")
	title := fs.String("title", "", "shortcut param: title")
	idFlag := fs.String("id", "", "shortcut param: target entity id")
	start := fs.String("start", "", "shortcut param: RFC3339 start time")
	end := fs.String("end", "", "shortcut param: RFC3339 end time")
	due := fs.String("due", "", "shortcut param: due_at")
	location := fs.String("location", "", "shortcut param: location")
	desc := fs.String("desc", "", "shortcut param: description")
	targets, err := parseWithPositionals(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		return err
	}
	if err != nil {
		return fmt.Errorf("%w\n%v", errPluginActUsage, err)
	}
	if len(targets) != 1 {
		// 多半是 --params 的 JSON 没有加引号，被 shell 拆开了；不能丢掉多出来的部分照样执行。
		return fmt.Errorf("%w\nexpected exactly one <plugin>:<action>, got %d arguments", errPluginActUsage, len(targets))
	}
	pluginID, actionID, _ := strings.Cut(strings.TrimSpace(targets[0]), ":")
	if pluginID == "" || actionID == "" {
		return fmt.Errorf("%w\naction target must be <plugin>:<action>, e.g. calendar:event_create", errPluginActUsage)
	}
	params := map[string]any{}
	if strings.TrimSpace(*paramsJSON) != "" {
		if err := json.Unmarshal([]byte(*paramsJSON), &params); err != nil || params == nil {
			return fmt.Errorf("%w\n--params must be a JSON object", errPluginActUsage)
		}
	}
	if strings.TrimSpace(*title) != "" {
		params["title"] = strings.TrimSpace(*title)
	}
	if strings.TrimSpace(*idFlag) != "" {
		params["id"] = strings.TrimSpace(*idFlag)
	}
	if strings.TrimSpace(*start) != "" {
		params["start"] = strings.TrimSpace(*start)
	}
	if strings.TrimSpace(*end) != "" {
		params["end"] = strings.TrimSpace(*end)
	}
	if strings.TrimSpace(*due) != "" {
		params["due_at"] = strings.TrimSpace(*due)
	}
	if strings.TrimSpace(*location) != "" {
		params["location"] = strings.TrimSpace(*location)
	}
	if strings.TrimSpace(*desc) != "" {
		params["description"] = strings.TrimSpace(*desc)
	}

	cfgPath := strings.TrimSpace(*configPath)
	if cfgPath == "" {
		cfgPath = dingconfig.DefaultPath()
	}
	payload := map[string]any{
		"stand_id": strings.TrimSpace(*standID),
		"cc_id":    strings.TrimSpace(*ccID),
		"item_id":  strings.TrimSpace(*itemID),
		"params":   params,
	}
	if os.Getenv(bridge.ExecIDEnv) != "" {
		return errors.New("当前处于 Execution 轮次，不能调用插件动作，请将结果交还 Proxy")
	}
	if hasImplicitProxyContext() {
		// 有的 Agent 会话只带对话的标识，要先换到当前轮次的凭证，否则会被当成本人的匿名请求。
		if _, err := resolveImplicitProxyTurn(cfgPath); err != nil {
			return sanitizeTurnContextError(err)
		}
	}
	apiPath := fmt.Sprintf("/api/plugins/%s/actions/%s", url.PathEscape(pluginID), url.PathEscape(actionID))
	var out map[string]any
	if err := apiRequest(cfgPath, http.MethodPost, apiPath, payload, &out); err != nil {
		return err
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}
