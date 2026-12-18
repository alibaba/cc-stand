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
	case "check":
		runPluginCheck(args[1:])
	case "list":
		runPluginList(args[1:])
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
  cc-stand plugin check <dir> [--json]      静态校验插件目录与 plugin.yaml
  cc-stand plugin list  [--data-dir <dir>] [--json]  列出已安装与可用插件`)
}

func runPluginCheck(args []string) {
	fs := flag.NewFlagSet("plugin check", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "output JSON report")
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand plugin check <plugin-dir> [--json]")
		os.Exit(2)
	}
	dir := fs.Arg(0)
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
