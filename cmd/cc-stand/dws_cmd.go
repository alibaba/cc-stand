package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

// runDWS implements `cc-stand dws [verb]` to check and repair the DWS link
// (DingTalk personal message transport) headlessly.
func runDWS(args []string) {
	verb := "status"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		verb, rest = args[0], args[1:]
	}
	switch verb {
	case "status":
		dwsShowStatus(rest)
	case "login":
		dwsSimple(rest, "/api/dws/login")
	case "install":
		dwsInstall(rest)
	case "fix":
		dwsSimple(rest, "/api/dws/fix")
	case "install-bundled":
		dwsInstallBundled(rest)
	default:
		fmt.Fprintf(os.Stderr, "unknown dws verb %q\n", verb)
		fmt.Fprintln(os.Stderr, "usage: cc-stand dws [status|login|install|fix|install-bundled] [--json]")
		os.Exit(2)
	}
}

func dwsShowStatus(args []string) {
	fs := flag.NewFlagSet("dws status", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	_ = fs.Parse(args)

	var st bridge.DWSStatusResponse
	if err := apiGet(*configPath, "/api/dws/status", &st); err != nil {
		fatalErr(err)
	}
	if *asJSON {
		printJSON(st)
		return
	}
	fmt.Printf("installed:     %s\n", okBadge(st.Installed))
	fmt.Printf("bin:           %s\n", st.Bin)
	fmt.Printf("authenticated: %s\n", okBadge(st.Authenticated))
	fmt.Printf("version_ok:    %s\n", okBadge(st.VersionOK))
	fmt.Printf("self_ok:       %s\n", okBadge(st.SelfOK))
	if st.Self != nil {
		fmt.Printf("self:          %s\n", selfLabel(st.Self))
	}
	if st.AuthError != nil {
		fmt.Printf("auth_error:    %v\n", st.AuthError)
	}
	if st.VersionError != nil {
		fmt.Printf("version_error: %s %s\n", st.VersionError.Message, st.VersionError.Hint)
	}
	if !st.Installed {
		fmt.Printf("\ninstall with:  %s\n", st.InstallCommand)
	} else if !st.Authenticated {
		fmt.Printf("\nlogin with:    cc-stand dws login   (%s)\n", st.LoginCommand)
	}
}

// dwsInstall 触发受控安装并轮询到终态，避免 CLI 只打印 “installing” 就退出。
func dwsInstall(args []string) {
	fs := flag.NewFlagSet("dws install", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	_ = fs.Parse(args)

	var state bridge.DWSInstallState
	if err := apiPost(*configPath, "/api/dws/install", struct{}{}, &state); err != nil {
		fatalErr(err)
	}
	if state.Status != "installing" {
		printJSON(state)
		if state.Status == "failed" {
			os.Exit(1)
		}
		return
	}

	deadline := time.Now().Add(6 * time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(time.Second)
		if err := apiGet(*configPath, "/api/dws/install", &state); err != nil {
			fatalErr(err)
		}
		if state.Status != "installing" {
			break
		}
	}
	printJSON(state)
	if state.Status != "success" {
		os.Exit(1)
	}
}

func dwsSimple(args []string, path string) {
	fs := flag.NewFlagSet("dws", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	_ = fs.Parse(args)
	var resp map[string]any
	if err := apiPost(*configPath, path, struct{}{}, &resp); err != nil {
		fatalErr(err)
	}
	printJSON(resp)
}

func dwsInstallBundled(args []string) {
	fs := flag.NewFlagSet("dws install-bundled", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	_ = fs.Parse(args)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if runtime.GOOS == "windows" {
		cfg, err := dingconfig.Load(*configPath)
		if err != nil {
			fatalErr(err)
		}
		res, err := bridge.EnsureBundledWindowsDWS(ctx, bridge.DWSBinFromConfig(cfg))
		if err != nil {
			fatalErr(err)
		}
		fmt.Printf("action:  %s\nbin:     %s\nversion: %s\n", res.Action, res.Path, res.Version)
		return
	}
	res, err := bridge.EnsureBundledDWS(ctx)
	if err != nil {
		fatalErr(err)
	}
	fmt.Printf("action:  %s\nbin:     %s\nversion: %s\n", res.Action, res.Bin, res.Version)
}

func okBadge(ok bool) string {
	if ok {
		return "ok"
	}
	return "missing"
}
