package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/internal/cliresolve"
)

func runAgent(args []string) {
	if len(args) == 0 {
		agentUsage()
		return
	}
	verb, rest := args[0], args[1:]
	if cliHelpToken(verb) {
		agentUsage()
		return
	}
	switch verb {
	case "list", "ls":
		agentList(rest)
	case "set-default", "default", "use":
		agentSetDefault(rest)
	default:
		fmt.Fprintf(os.Stderr, "unknown agent verb %q\n", verb)
		agentUsage()
		os.Exit(2)
	}
}

func agentList(args []string) {
	fs := flag.NewFlagSet("agent list", flag.ExitOnError)
	_ = fs.Parse(args)

	cliByType := map[string]string{
		"antigravity": "agy",
		"claudecode":  "claude",
		"codex":       "codex",
		"cursor":      "cursor-agent",
		"deepseek":    "dsh",
		"hermes":      "hermes",
		"kimi":        "kimi",
		"openclaw":    "openclaw",
		"opencode":    "opencode",
		"pi":          "pi",
		"qoder":       "qodercli",
		"qoderclicn":  "qoderclicn",
		"qwen":        "qwen",
		"qwenwork":    "qoderclicn",
		"traecli":     "traecli",
	}
	defs := agentruntime.DefaultRegistry.List()
	sort.Slice(defs, func(i, j int) bool { return defs[i].Type < defs[j].Type })
	for _, def := range defs {
		bin := cliByType[def.Type]
		if bin == "" {
			fmt.Printf("%-14s %-18s builtin (no CLI dependency)\n", def.Type, def.DisplayName)
			continue
		}
		if resolved, err := cliresolve.Resolve("", bin); err == nil {
			fmt.Printf("%-14s %-18s installed (%s)\n", def.Type, def.DisplayName, resolved)
		} else {
			fmt.Printf("%-14s %-18s not found (%s)\n", def.Type, def.DisplayName, bin)
		}
	}
}

func agentSetDefault(args []string) {
	fs := flag.NewFlagSet("agent set-default", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand agent set-default [--config path] <type>")
		os.Exit(2)
	}

	agentType := strings.TrimSpace(fs.Arg(0))
	if err := setDefaultAgent(*configPath, agentType); err != nil {
		fatalErr(err)
	}
	fmt.Printf("default agent: %s (subscription_proxy, execution)\n", agentType)
}

func setDefaultAgent(configPath, agentType string) error {
	if err := validateDefaultAgentType(agentType); err != nil {
		return err
	}
	var cfg dingconfig.Config
	if err := apiGet(configPath, "/api/config", &cfg); err != nil {
		return err
	}
	cfg.SetDefaultAgentType(agentType)
	return apiRequest(configPath, http.MethodPut, "/api/config", &cfg, nil)
}

func validateDefaultAgentType(agentType string) error {
	available := agentruntime.ListRegisteredAgents()
	sort.Strings(available)
	found := false
	for _, candidate := range available {
		if agentType == candidate {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("unknown agent %q; available: %s", agentType, strings.Join(available, ", "))
	}
	// set-default writes both roles, so a proxy-unsuitable type cannot be the
	// default at all. Fail here rather than letting Config.Validate reject the
	// PUT, so the message names the one role that is still available.
	if reason, blocked := dingconfig.ProxyRoleRejection(agentType); blocked {
		return fmt.Errorf("%s 不能作为默认 agent（默认会同时设置 subscription_proxy 与 execution）：%s。\n"+
			"只把它用于执行：在控制台或配置里单独设置 agents.execution.type: %s", agentType, reason, agentType)
	}
	return nil
}

func agentUsage() {
	fmt.Println("usage: cc-stand agent <list | set-default [--config path] <type>>")
}
