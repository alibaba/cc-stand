package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"

	"cc-stand/agent/runtime"
	"cc-stand/dingconfig"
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
	case "set-default", "default", "use":
		agentSetDefault(rest)
	default:
		fmt.Fprintf(os.Stderr, "unknown agent verb %q\n", verb)
		agentUsage()
		os.Exit(2)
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
	etag, err := apiGetWithETag(configPath, "/api/config", &cfg)
	if err != nil {
		return err
	}
	cfg.SetDefaultAgentType(agentType)
	return apiRequestWithHeaders(configPath, http.MethodPut, "/api/config", &cfg, nil, configIfMatchHeaders(etag))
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
	fmt.Println("usage: cc-stand agent set-default [--config path] <type>")
}
