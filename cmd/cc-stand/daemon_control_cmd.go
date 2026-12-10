package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/alibaba/cc-stand/dingconfig"
)

func runDaemonControl(args []string) {
	verb := args[0]
	rest := args[1:]
	switch verb {
	case "status":
		daemonControlStatus(rest)
	case "start":
		daemonControlPost(rest, "/api/daemon/start")
	case "stop":
		daemonControlPost(rest, "/api/daemon/stop")
	default:
		fmt.Fprintf(os.Stderr, "unknown daemon verb %q\n", verb)
		fmt.Fprintln(os.Stderr, "usage: cc-stand daemon [status|start|stop] [--json]")
		os.Exit(2)
	}
}

func daemonControlStatus(args []string) {
	fs := flag.NewFlagSet("daemon status", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	_ = fs.Parse(args)
	var daemon map[string]any
	if err := apiGet(*configPath, "/api/daemon/status", &daemon); err != nil {
		fatalErr(err)
	}
	if *asJSON {
		printJSON(daemon)
		return
	}
	fmt.Println(daemonLabel(daemon))
}

func daemonControlPost(args []string, path string) {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	_ = fs.Parse(args)
	var resp map[string]any
	if err := apiPost(*configPath, path, struct{}{}, &resp); err != nil {
		fatalErr(err)
	}
	if *asJSON {
		printJSON(resp)
		return
	}
	parts := make([]string, 0, len(resp))
	for k, v := range resp {
		parts = append(parts, fmt.Sprintf("%s=%v", k, v))
	}
	fmt.Println(strings.Join(parts, " "))
}
