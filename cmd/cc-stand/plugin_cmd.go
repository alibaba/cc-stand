package main

import (
	"encoding/json"
	"flag"
	"fmt"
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
	case "init":
		runPluginInit(args[1:])
	case "check":
		runPluginCheck(args[1:])
	case "import":
		runPluginImport(args[1:])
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
  cc-stand plugin init   <id> [flags]                      生成可发布的插件目录脚手架（plugin.yaml + RECIPE.md + 脚本）
  cc-stand plugin check  <dir> [--publish] [--json]        静态校验插件目录与 plugin.yaml（--publish 含发布前检查）
  cc-stand plugin import <source> [--config <path>]        从 GitHub 仓库（github:owner/repo）或本机目录导入到待确认态
  cc-stand plugin list   [--data-dir <dir>] [--json]       列出已安装与可用插件
  cc-stand plugin act    <plugin>:<action> [flags]         经由四层权限闸门执行受控插件动作`)
}

// reorderPluginFlags 允许用户把 --flag 写在位置参数后面（例如 `plugin check ./dir --publish` 或 `plugin init foo --with-page`），
// 弥补 Go 标准库 flag.FlagSet 遇到首个位置参数即停止解析的限制。
func reorderPluginFlags(args []string, boolFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if strings.Contains(name, "=") || boolFlags[name] {
				continue
			}
			if i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func runPluginInit(args []string) {
	fs := flag.NewFlagSet("plugin init", flag.ExitOnError)
	dir := fs.String("dir", "", "parent directory (default: current directory)")
	name := fs.String("name", "", "display name")
	author := fs.String("author", "", "author or GitHub handle")
	category := fs.String("category", "", "plugin category")
	summary := fs.String("summary", "", "short summary")
	withPage := fs.Bool("with-page", false, "include sandbox HTML page starter (ui/index.html)")
	asJSON := fs.Bool("json", false, "output JSON result")
	_ = fs.Parse(reorderPluginFlags(args, map[string]bool{"with-page": true, "json": true}))
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand plugin init <id> [--dir <parent>] [--name <title>] [--author <name>] [--with-page]")
		os.Exit(2)
	}
	res, err := bridge.InitPluginScaffold(bridge.PluginScaffoldOptions{
		ParentDir: *dir,
		ID:        fs.Arg(0),
		Name:      *name,
		Author:    *author,
		Category:  *category,
		Summary:   *summary,
		WithPage:  *withPage,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "plugin init failed: %v\n", err)
		os.Exit(1)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return
	}
	fmt.Printf("Created plugin scaffold %q at %s\n", res.ID, res.Dir)
	for _, f := range res.Files {
		fmt.Printf("  + %s\n", f)
	}
	fmt.Println("Next:")
	fmt.Printf("  1. Check locally: cc-stand plugin check %s --publish\n", res.Dir)
	fmt.Printf("  2. Import locally: cc-stand plugin import %s\n", res.Dir)
	fmt.Println("  3. Publish: push to a public GitHub repo and add topic `cc-stand-plugin`")
}

func runPluginCheck(args []string) {
	fs := flag.NewFlagSet("plugin check", flag.ExitOnError)
	publish := fs.Bool("publish", false, "run publish-readiness checks (RECIPE.md/README.md, metadata, no secrets)")
	asJSON := fs.Bool("json", false, "output JSON report")
	_ = fs.Parse(reorderPluginFlags(args, map[string]bool{"publish": true, "json": true}))
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand plugin check <plugin-dir> [--publish] [--json]")
		os.Exit(2)
	}
	dir := fs.Arg(0)
	if strings.HasPrefix(dir, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, dir[2:])
		}
	}
	var report bridge.PluginCheckReport
	if *publish {
		report = bridge.CheckPluginDirForPublish(dir)
	} else {
		report = bridge.CheckPluginDir(dir)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
	} else {
		if report.OK {
			label := "static check"
			if *publish {
				label = "publish check"
			}
			fmt.Printf("OK: plugin %q (%s) passed %s\n", report.ID, report.Path, label)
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

func runPluginImport(args []string) {
	fs := flag.NewFlagSet("plugin import", flag.ExitOnError)
	configPath := fs.String("config", "", "config path")
	asJSON := fs.Bool("json", false, "output JSON response")
	_ = fs.Parse(reorderPluginFlags(args, map[string]bool{"json": true}))
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand plugin import <github:owner/repo[/subdir] | github-url | local-dir> [--config <path>]")
		os.Exit(2)
	}
	cfgPath := strings.TrimSpace(*configPath)
	if cfgPath == "" {
		cfgPath = dingconfig.DefaultPath()
	}
	payload := map[string]any{"source": strings.TrimSpace(fs.Arg(0))}
	var out struct {
		Plugin bridge.PluginEntry `json:"plugin"`
	}
	if err := apiRequest(cfgPath, "POST", "/api/plugins/import", payload, &out); err != nil {
		fmt.Fprintf(os.Stderr, "plugin import failed: %v\n", err)
		os.Exit(1)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return
	}
	fmt.Printf("Imported plugin %q (%s) -> status=%s\n", out.Plugin.ID, out.Plugin.Name, out.Plugin.Status)
	if !out.Plugin.Installed {
		fmt.Println("请在 cc-stand 控制台「插件」页核对权限并点击「同意并安装」。")
	} else if out.Plugin.Status == "pending_reapproval" {
		fmt.Println(out.Plugin.Error + "，请到控制台「插件」页确认。")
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
		defer store.Close()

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

func runPluginAct(args []string) {
	fs := flag.NewFlagSet("plugin act", flag.ExitOnError)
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
	_ = fs.Parse(reorderPluginFlags(args, nil))
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand plugin act <plugin>:<action> [--stand <id>] [--cc <id>] [--params '<json>']")
		os.Exit(2)
	}
	parts := strings.SplitN(strings.TrimSpace(fs.Arg(0)), ":", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		fmt.Fprintln(os.Stderr, "action target must be <plugin>:<action>, e.g. calendar:event_create")
		os.Exit(2)
	}
	params := map[string]any{}
	if strings.TrimSpace(*paramsJSON) != "" {
		if err := json.Unmarshal([]byte(*paramsJSON), &params); err != nil {
			fmt.Fprintf(os.Stderr, "invalid --params JSON: %v\n", err)
			os.Exit(2)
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
	apiPath := fmt.Sprintf("/api/plugins/%s/actions/%s", url.PathEscape(parts[0]), url.PathEscape(parts[1]))
	var out map[string]any
	if err := apiRequest(cfgPath, "POST", apiPath, payload, &out); err != nil {
		fmt.Fprintf(os.Stderr, "plugin act failed: %v\n", err)
		os.Exit(1)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
}
