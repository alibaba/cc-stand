package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	platformapi "github.com/alibaba/cc-stand/platform"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	_ "github.com/alibaba/cc-stand/agent/antigravity"
	_ "github.com/alibaba/cc-stand/agent/claudecode"
	_ "github.com/alibaba/cc-stand/agent/codex"
	_ "github.com/alibaba/cc-stand/agent/cursor"
	_ "github.com/alibaba/cc-stand/agent/deepseek"
	_ "github.com/alibaba/cc-stand/agent/hermes"
	_ "github.com/alibaba/cc-stand/agent/kimi"
	_ "github.com/alibaba/cc-stand/agent/openclaw"
	_ "github.com/alibaba/cc-stand/agent/opencode"
	_ "github.com/alibaba/cc-stand/agent/pi"
	_ "github.com/alibaba/cc-stand/agent/qoder"
	_ "github.com/alibaba/cc-stand/agent/qwen"
	_ "github.com/alibaba/cc-stand/agent/qwenwork"
	"github.com/alibaba/cc-stand/agent/runtime"
	_ "github.com/alibaba/cc-stand/agent/traecli"
	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/internal/bundledws"
	"github.com/alibaba/cc-stand/internal/distribution"
)

var (
	version   = "dev"
	commit    = "none"
	buildTime = "unknown"
)

func main() {
	log.SetFlags(0)
	args, err := prepareContextFile(os.Args[1:])
	if err != nil {
		log.Fatal(err)
	}
	os.Args = append([]string{os.Args[0]}, args...)
	if len(os.Args) < 2 {
		runServer([]string{"--open", "--start-daemon"})
		return
	}
	switch os.Args[1] {
	case "-h", "--help", "help":
		usage()
		return
	case "-v", "--version", "version":
		printVersion()
		return
	case "--no-browser":
		runServer(os.Args[2:])
		return
	}
	switch os.Args[1] {
	case "server":
		runServer(os.Args[2:])
	case "daemon":
		runDaemon(os.Args[2:])
	case "poll-once":
		runPollOnce(os.Args[2:])
	case "doctor":
		runDoctor(os.Args[2:])
	case "init-config":
		runInitConfig(os.Args[2:])
	case "reply":
		runReply(os.Args[2:])
	case "act":
		runAct(os.Args[2:])
	case "recall":
		runRecall(os.Args[2:])
	case "todo":
		runTodo(os.Args[2:])
	case "plugin":
		runPlugin(os.Args[2:])
	case "react":
		runReact(os.Args[2:])
	case "react-text":
		runReactText(os.Args[2:])
	case "unreact":
		runUnreact(os.Args[2:])
	case "execute":
		runExecute(os.Args[2:])
	case "progress":
		runProgress(os.Args[2:])
	case "execution":
		runExecution(os.Args[2:])
	case "ignore":
		runIgnore(os.Args[2:])
	case "timer":
		if err := runTimerCommand(os.Args[2:], os.Stdin, os.Stdout); err != nil {
			fatalErr(err)
		}
	case "continuation":
		if err := runContinuationCommand(os.Args[2:], os.Stdin, os.Stdout); err != nil {
			fatalErr(err)
		}
	case "mission":
		runMission(os.Args[2:])
	case "history":
		runHistory(os.Args[2:])
	case "rich":
		runRich(os.Args[2:])
	case "knowledge":
		if err := runKnowledgeCommand(os.Args[2:], os.Stdin, os.Stdout); err != nil {
			fatalErr(err)
		}
	case "notify":
		runNotify(os.Args[2:])
	case "a2a":
		runA2A(os.Args[2:])
	case "init-memory":
		runInitMemory(os.Args[2:])
	case "dream":
		runDream(os.Args[2:])
	case "tui":
		runTUI(os.Args[2:])
	case "ui":
		// 保留原终端入口及其连接参数。
		if len(os.Args) == 2 || strings.HasPrefix(os.Args[2], "-") && !cliHelpToken(os.Args[2]) {
			runTUI(os.Args[2:])
			return
		}
		if err := runUI(os.Args[2:], os.Stdin, os.Stdout); err != nil {
			fatalErr(err)
		}
	case "status":
		runStatusCmd(os.Args[2:])
	case "handoff-id":
		os.Exit(runHandoffIDCommand(os.Args[2:], os.Stdout, os.Stderr))
	case "talk":
		os.Exit(runTalkCommand(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	case "health":
		os.Exit(runHealthCommand(os.Args[2:], os.Stdout, os.Stderr))
	case "inbox":
		runInbox(os.Args[2:])
	case "config":
		runConfig(os.Args[2:])
	case "prompt":
		runPrompt(os.Args[2:])
	case "agent":
		runAgent(os.Args[2:])
	case "subs", "subscriptions":
		runSubs(os.Args[2:])
	case "schedule", "schedules":
		runSchedule(os.Args[2:])
	case "search":
		runSearch(os.Args[2:])
	case "dws":
		runDWS(os.Args[2:])
	case "pi":
		os.Exit(runPi(os.Args[2:], os.Stdout, os.Stderr))
	case "qwenwork":
		os.Exit(runQwenWork(os.Args[2:], os.Stdout, os.Stderr))
	case "logs":
		runLogs(os.Args[2:])
	case "issue", "feedback":
		runIssue(os.Args[2:])
	case "poll":
		runPoll(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func runServer(args []string) {
	fs := flag.NewFlagSet("server", flag.ExitOnError)
	configPath := fs.String("config", "", "config path")
	dataDir := fs.String("data-dir", "", "data directory")
	addr := fs.String("addr", "", "listen address")
	shareAddr := fs.String("share-addr", "", "单卡分享的独立监听地址，默认关闭")
	shareURL := fs.String("share-url", "", "来客访问分享服务的 HTTP(S) 源地址，如 https://forms.example.org")
	open := fs.Bool("open", false, "open web console in browser")
	startDaemon := fs.Bool("start-daemon", false, "start the in-process daemon with the server")
	_ = fs.Parse(args)
	if *shareURL != "" && *shareAddr == "" {
		log.Fatal("--share-url 需要同时指定 --share-addr")
	}
	paths := resolveServerPaths(*configPath, *dataDir)
	// The same signal context covers both the pre-bind handoff wait and bounded
	// service shutdown after the listener is acquired.
	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	// Load the config before any bind attempt: the handoff wait budget comes
	// from runtime.handoff_wait, and binding must happen before the Store is
	// created — a waiting process must not hold the data-dir exclusive lock,
	// and a data-dir lock failure must not mask an EADDRINUSE handoff.
	earlyCfg, err := dingconfig.Ensure(paths.ConfigPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	if paths.DataDir != "" {
		earlyCfg.Runtime.DataDir = paths.DataDir
	}
	listen := earlyCfg.Runtime.ServerAddr
	if *addr != "" {
		listen = *addr
	}
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		listener = handleBindFailure(ctx, listen, err, earlyCfg.Runtime.HandoffWait)
	}
	cfg, engine := mustEngineWithDataDir(paths.ConfigPath, paths.DataDir)
	defer engine.Store().Close()
	// Surface soft configuration warnings once at startup: an unknown
	// trigger_scope silently falls back to "others" and changes which messages
	// start a round, which is invisible everywhere else. `cc-stand doctor` lists
	// the same warnings.
	for _, warning := range cfg.Lint() {
		slog.Warn("config warning", "path", warning.Path, "detail", warning.Message)
	}
	srv, err := bridge.NewServer(paths.ConfigPath, cfg, engine)
	if err != nil {
		log.Fatalf("create cc-stand server: %v", err)
	}
	srv.SetBuildInfo(bridge.BuildInfo{Version: version, Commit: commit, BuildTime: buildTime})
	srv.SetListenAddr(listen)
	srv.SetWebFS(embeddedWebFS())
	if *shareAddr != "" {
		if err := srv.StartUIShare(*shareAddr, *shareURL); err != nil {
			log.Fatalf("启动卡片分享失败：%v", err)
		}
	}
	var cleanupRestartRequested, cleanupResumeDaemon atomic.Bool
	executable, executableErr := os.Executable()
	if runtime.GOOS != "windows" && executableErr == nil {
		srv.SetSubscriptionCleanupRestart(func(resumeDaemon bool) {
			cleanupResumeDaemon.Store(resumeDaemon)
			cleanupRestartRequested.Store(true)
			stopSignals()
		})
	}
	if *startDaemon {
		if _, err := srv.StartDaemon(); err != nil {
			log.Fatal(err)
		}
	}
	slog.Info("cc-stand server listening", "addr", listen, "config", paths.ConfigPath, "data_dir", cfg.Runtime.DataDir, "distribution", distribution.ID())
	if *open {
		url := localServerURL(listen)
		printStartupSummary(url, cfg)
		openBrowserSoon(url)
	}
	serveErr := serveHTTPUntilContext(ctx, listener, srv.Handler())
	closed := closeServerWithin(srv, serverResourceCloseTimeout)
	if !closed {
		slog.Warn("cc-stand server resource cleanup exceeded shutdown timeout")
	}
	if cleanupRestartRequested.Load() {
		if !closed || serveErr != nil {
			if err := srv.AbortSubscriptionCleanup("服务未能完成安全关停，未执行清理；请检查后台任务后重试"); err != nil {
				log.Fatalf("abort subscription cleanup: %v", err)
			}
			return
		}
		if err := srv.ConfirmSubscriptionCleanupShutdown(); err != nil {
			if abortErr := srv.AbortSubscriptionCleanup("服务或 Agent 未完成安全关停，未执行清理"); abortErr != nil {
				log.Fatalf("abort subscription cleanup: %v", abortErr)
			}
			slog.Error("subscription cleanup restart refused", "error", err)
			return
		}
		if err := engine.Store().Close(); err != nil {
			if abortErr := srv.AbortSubscriptionCleanup("存储未能安全关闭，未执行清理"); abortErr != nil {
				log.Fatalf("abort subscription cleanup: %v", abortErr)
			}
			log.Fatalf("close store before cleanup restart: %v", err)
		}
		if err := restartServerProcess(executable, subscriptionCleanupRestartArgs(paths.ConfigPath, cfg.Runtime.DataDir, listener.Addr().String(), *shareAddr, *shareURL, cleanupResumeDaemon.Load())); err != nil {
			log.Fatalf("restart for subscription cleanup: %v", err)
		}
	}
	if serveErr != nil {
		log.Fatal(serveErr)
	}
}

func subscriptionCleanupRestartArgs(configPath, dataDir, addr, shareAddr, shareURL string, resumeDaemon bool) []string {
	args := []string{"server", "--config", configPath, "--data-dir", dataDir, "--addr", addr}
	if shareAddr != "" {
		args = append(args, "--share-addr", shareAddr)
	}
	if shareURL != "" {
		args = append(args, "--share-url", shareURL)
	}
	if resumeDaemon {
		args = append(args, "--start-daemon")
	}
	return args
}

const (
	serverHTTPShutdownTimeout  = 5 * time.Second
	serverResourceCloseTimeout = 20 * time.Second
)

func serveHTTPUntilContext(ctx context.Context, listener net.Listener, handler http.Handler) error {
	httpServer := &http.Server{
		Handler: handler,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- httpServer.Serve(listener)
	}()
	select {
	case err := <-serveErr:
		return normalizeHTTPServeError(err)
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), serverHTTPShutdownTimeout)
		shutdownErr := httpServer.Shutdown(shutdownCtx)
		cancel()
		if shutdownErr != nil {
			_ = httpServer.Close()
		}
		return errors.Join(shutdownErr, normalizeHTTPServeError(<-serveErr))
	}
}

func normalizeHTTPServeError(err error) error {
	if err == nil || errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

type serverCloser interface {
	Close()
}

func closeServerWithin(closer serverCloser, timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		closer.Close()
	}()
	if timeout <= 0 {
		<-done
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// exitCodeAddrInUse is returned when the listen address stays occupied past
// the handoff wait budget (or the wait is disabled via a negative
// runtime.handoff_wait). It must stay distinct from the generic failure code 1
// so supervisors can tell a live incumbent apart from a crash loop.
const exitCodeAddrInUse = 3

// handleBindFailure implements the SVIP-1 startup handoff: instead of exiting
// rc=3 and trusting whatever restart semantics an external watchdog happens to
// have, wait in-process for the incumbent to release the address and take it
// over. Returns the listener on a successful takeover. On a cancelled wait
// (SIGINT/SIGTERM) it exits cleanly; on budget exhaustion (or when the wait is
// explicitly disabled) it keeps the original rc=3 contract for human
// intervention. Never returns nil.
func handleBindFailure(ctx context.Context, listen string, bindErr error, handoffWait time.Duration) net.Listener {
	log.Printf("cc-stand server cannot listen on %s: %v", listen, bindErr)
	if handoffWait < 0 {
		log.Printf("port handoff wait disabled (runtime.handoff_wait < 0); exiting for the supervisor")
		os.Exit(exitCodeAddrInUse)
	}
	log.Printf("waiting up to %s for the current holder to release %s, then taking over in-process", handoffWait, listen)
	listener, err := waitForPortHandoff(ctx, listen, defaultHandoffOptions(handoffWait))
	if err == nil {
		return listener
	}
	if ctx.Err() != nil {
		log.Printf("shutdown requested while waiting for %s; giving up the handoff", listen)
		os.Exit(0)
	}
	if errors.Is(err, errHandoffTimeout) {
		if incumbent := probeExistingServer(listen); incumbent != "" {
			log.Printf("a running cc-stand server still holds this address: %s", incumbent)
		}
		log.Printf("still cannot bind after the %s handoff wait; stop the running server first (cc-stand daemon stop / make stop), then retry", handoffWait)
		os.Exit(exitCodeAddrInUse)
	}
	log.Fatalf("wait for listen address: %v", err)
	return nil
}

// probeExistingServer reports the version/pid banner of a live cc-stand
// server on addr, or "" when nothing cc-stand-like answers. Best effort only:
// the caller already knows the bind failed.
func probeExistingServer(addr string) string {
	return probeExistingServerWithin(addr, 2*time.Second)
}

func probeExistingServerWithin(addr string, timeout time.Duration) string {
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(localServerURL(addr) + "/api/status")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var status struct {
		App     string `json:"app"`
		Version string `json:"version"`
		PID     int    `json:"pid"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil || status.App != "cc-stand" {
		return ""
	}
	return fmt.Sprintf("cc-stand %s (pid %d)", status.Version, status.PID)
}

func printVersion() {
	fmt.Printf("cc-stand %s\ncommit: %s\nbuilt: %s\ndistribution: %s\n", version, commit, buildTime, distribution.ID())
}

func localServerURL(listen string) string {
	if strings.HasPrefix(listen, ":") {
		return "http://127.0.0.1" + listen
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://" + listen
	}
	if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func openBrowserSoon(rawURL string) {
	go func() {
		time.Sleep(800 * time.Millisecond)
		if err := openBrowser(rawURL); err != nil {
			slog.Warn("open browser failed", "url", rawURL, "error", err)
			fmt.Printf("cc-stand web console: %s\n", rawURL)
		}
	}()
}

func openBrowser(rawURL string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", rawURL).Start()
	case "windows":
		return exec.Command("cmd", "/c", "start", rawURL).Start()
	case "linux":
		if _, err := exec.LookPath("xdg-open"); err != nil {
			return err
		}
		return exec.Command("xdg-open", rawURL).Start()
	default:
		return fmt.Errorf("unsupported platform %s", runtime.GOOS)
	}
}

func printStartupSummary(rawURL string, cfg *dingconfig.Config) {
	fmt.Printf("cc-stand WebUI: %s\n", rawURL)
	fmt.Println("dependency check:")
	printAgentChecks(checkConfiguredAgents(cfg), "")
	dwsBin := configuredDWSBin(cfg)
	if executableExists(dwsBin) {
		fmt.Printf("  dws: ok (%s)\n", dwsBin)
	} else {
		fmt.Println("  dws: missing (npx bootstrap installs it; open WebUI settings to login DWS)")
	}
	fmt.Println("opening browser...")
}

func configuredDWSBin(cfg *dingconfig.Config) string {
	dwsBin := "~/.local/bin/dws"
	if p, ok := cfg.Platforms["dingtalkdws"]; ok {
		if v, ok := p.Options["dws_bin"].(string); ok && v != "" {
			dwsBin = v
		}
	}
	return dingconfig.ExpandPath(dwsBin)
}

func executableExists(path string) bool {
	if path == "" {
		return false
	}
	if strings.ContainsRune(path, os.PathSeparator) {
		info, err := os.Stat(path)
		return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
	}
	_, err := exec.LookPath(path)
	return err == nil
}

type serverPaths struct {
	ConfigPath string
	DataDir    string
}

func resolveServerPaths(configPath, dataDir string) serverPaths {
	if dataDir != "" {
		dataDir = dingconfig.ExpandPath(dataDir)
	}
	if configPath != "" {
		return serverPaths{ConfigPath: dingconfig.ExpandPath(configPath), DataDir: dataDir}
	}
	if dataDir != "" {
		return serverPaths{ConfigPath: filepath.Join(dataDir, "config.yaml"), DataDir: dataDir}
	}
	return serverPaths{ConfigPath: dingconfig.DefaultPath()}
}

func runDaemon(args []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		runDaemonControl(args)
		return
	}
	runServer(daemonServerArgs(args))
}

func daemonServerArgs(args []string) []string {
	serverArgs := append([]string{}, args...)
	return append(serverArgs, "--start-daemon")
}

func runPollOnce(args []string) {
	fs := flag.NewFlagSet("poll-once", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	_ = fs.Parse(args)
	_, engine := mustEngine(*configPath)
	defer engine.Store().Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	n, err := engine.PollOnce(ctx)
	if err != nil {
		drainUsageBeforeExit(engine.Store())
		log.Fatal(err)
	}
	fmt.Printf("new_messages=%d\n", n)
}

// agentCheck is one line of doctor's agent dependency report.
//
// Unverified is not a third flavour of OK: it marks a probe whose conclusion
// this process cannot reach at all, so a reader must not treat OK as evidence.
// The only case today is run_as_user isolation, where the CLI has to exist in
// the TARGET user's PATH — the supervisor's own LookPath says nothing about it,
// and the adapter deliberately skips that check for the same reason.
type agentCheck struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	OK         bool   `json:"ok"`
	Unverified bool   `json:"unverified,omitempty"`
	Detail     string `json:"detail"`
}

// checkConfiguredAgents probes every agent the config can actually reach: the
// named templates plus each subscription's proxy/execution override.
//
// Probing means constructing the agent with its real options. That is the only
// way to learn anything about its CLI dependency — agentruntime.RegisterAgent stores a
// factory, not metadata, so CLIBinaryName() is unreachable without an instance
// — and it is also the most accurate check: every CLI-backed adapter validates
// its binary inside New(), so a constructor error IS the actionable "not
// installed" signal, complete with the adapter's own install hint. All
// registered constructors only parse options and LookPath; none writes files,
// spawns processes or makes network calls.
func checkConfiguredAgents(cfg *dingconfig.Config) []agentCheck {
	type entry struct {
		name  string
		agent dingconfig.AgentConfig
	}
	entries := make([]entry, 0, len(cfg.Agents))
	for name, ac := range cfg.Agents {
		// Stand routing is optional. Its built-in type/model snapshot may lack
		// a worker's explicit CLI path, so probing it here could falsely flag
		// a missing dependency for entirely rule-based configurations.
		if cfg.RouterOnly(name) {
			continue
		}
		entries = append(entries, entry{name: name, agent: ac})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	// Subscription-level overrides bypass the named templates entirely, so a
	// template-only sweep would miss the agent a subscription actually runs.
	for _, sub := range cfg.Subscriptions {
		if sub.Proxy.Type != "" {
			entries = append(entries, entry{name: "subscription " + sub.ID + " proxy", agent: sub.Proxy})
		}
		if sub.Execution.Type != "" {
			entries = append(entries, entry{name: "subscription " + sub.ID + " execution", agent: sub.Execution})
		}
	}

	checks := make([]agentCheck, 0, len(entries))
	for _, e := range entries {
		if e.agent.Type == "" {
			continue
		}
		checks = append(checks, probeAgent(e.name, e.agent, cfg.Runtime.DataDir))
	}
	return checks
}

func probeAgent(name string, ac dingconfig.AgentConfig, dataDir string) agentCheck {
	check := agentCheck{Name: name, Type: ac.Type}
	agent, err := agentruntime.CreateAgent(ac.Type, ac.ToOptions(dataDir))
	if err != nil {
		check.Detail = err.Error()
		return check
	}
	defer func() { _ = agent.Stop() }()

	check.OK = true
	info, ok := agent.(agentruntime.AgentDoctorInfo)
	if !ok {
		check.Detail = "no CLI dependency"
		return check
	}
	label := info.CLIDisplayName()
	if label == "" {
		label = ac.Type
	}
	bin := info.CLIBinaryName()
	if bin == "" {
		check.Detail = label + ", no CLI dependency"
		return check
	}
	// run_as_user breaks the "constructor success proves the CLI is usable"
	// assumption this probe rests on: the adapter skips its own LookPath because
	// the supervisor's PATH is the wrong PATH, and doctor cannot spawn a sudo
	// probe as the target user from a read-only diagnostic. So report the truth
	// — unverified — instead of a health conclusion.
	if runAs, ok := agent.(interface{ GetRunAsUser() string }); ok {
		if target := strings.TrimSpace(runAs.GetRunAsUser()); target != "" {
			check.OK = false
			check.Unverified = true
			check.Detail = fmt.Sprintf("%s: %s must be installed in run_as_user %q's PATH; not verifiable from this user", label, bin, target)
			return check
		}
	}
	// LookPath here only enriches the message. It must never fail the check:
	// an adapter may legitimately resolve a binary outside PATH (e.g. hermes
	// with options.hermes_bin), and New() already proved it is usable.
	if path, lookErr := exec.LookPath(bin); lookErr == nil {
		check.Detail = fmt.Sprintf("%s: %s", label, path)
		return check
	}
	check.Detail = fmt.Sprintf("%s: %s resolved outside PATH", label, bin)
	return check
}

func printAgentChecks(checks []agentCheck, indent string) {
	if len(checks) == 0 {
		fmt.Printf("%sagents: none configured\n", indent)
		return
	}
	fmt.Printf("%sagents:\n", indent)
	for _, c := range checks {
		switch {
		case c.OK:
			fmt.Printf("%s  %s (%s): ok (%s)\n", indent, c.Name, c.Type, c.Detail)
		case c.Unverified:
			fmt.Printf("%s  %s (%s): unverified — %s\n", indent, c.Name, c.Type, c.Detail)
		default:
			fmt.Printf("%s  %s (%s): missing — %s\n", indent, c.Name, c.Type, c.Detail)
		}
	}
}

func runDoctor(args []string) {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	peerHandoffBin := fs.String("task-intake", "", "task-intake binary for the handoff capability probe (default: $CC_STAND_PEER_HANDOFF_BIN or task-intake)")
	_ = fs.Parse(args)
	cfg, err := dingconfig.Ensure(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	agentChecks := checkConfiguredAgents(cfg)
	report := map[string]any{
		"config_path":   *configPath,
		"data_dir":      cfg.Runtime.DataDir,
		"subscriptions": len(cfg.Subscriptions),
		"agents":        agentChecks,
		// claude_ok predates the per-agent check and is kept for compatibility
		// with anything scraping `doctor --json`; agents[] is authoritative.
		"claude_ok":      executableInPath("claude"),
		"dws_bin":        configuredDWSBin(cfg),
		"dws_bin_ok":     executableExists(configuredDWSBin(cfg)),
		"server_addr":    serverBaseAddr(*configPath),
		"server_ok":      false,
		"daemon_running": false,
	}
	report["bundled_dws_available"] = bundledws.Available()
	report["leaked_processes"] = bridge.LoadLeakedProcesses(cfg.Runtime.DataDir)
	// Soft configuration warnings: values that still work but silently fell back
	// to a default (an unknown trigger_scope is the concrete case). Validate()
	// cannot reject them because Load validates, and a rejected on-disk config
	// would stop the server from booting.
	report["config_warnings"] = cfg.Lint()
	if pinned, err := bundledws.Pinned(); err == nil {
		report["bundled_dws_version"] = pinned.Version
	}
	if bundledws.Available() {
		// doctor 幂等自愈：缺 dws 或低于门禁时落盘内嵌二进制，达标则 skip。
		bundledCtx, bundledCancel := context.WithTimeout(context.Background(), time.Minute)
		if res, err := bridge.EnsureBundledDWS(bundledCtx); err != nil {
			report["bundled_dws_install"] = "failed: " + err.Error()
		} else {
			report["bundled_dws_install"] = res.Action
		}
		bundledCancel()
		report["dws_bin_ok"] = executableExists(configuredDWSBin(cfg))
	}
	var status map[string]any
	if err := apiGet(*configPath, "/api/status", &status); err == nil {
		report["server_ok"] = true
		report["server"] = status
		var daemon map[string]any
		if err := apiGet(*configPath, "/api/daemon/status", &daemon); err == nil {
			report["daemon"] = daemon
			if running, _ := daemon["running"].(bool); running {
				report["daemon_running"] = true
			}
		}
		var dws bridge.DWSStatusResponse
		if err := apiGet(*configPath, "/api/dws/status", &dws); err == nil {
			report["dws"] = dws
		}
		var schedule bridge.ScheduleStatus
		if err := apiGet(*configPath, "/api/schedules/status", &schedule); err == nil {
			report["schedule"] = schedule
		}
	} else {
		report["server_error"] = err.Error()
	}
	// CLI ↔ server build pairing: an ad-hoc or stale binary pair produces
	// protocol-level failures (for example a whole-document config PUT rejected
	// with 428 because the older CLI never sends If-Match) that no other doctor
	// check can attribute. Report the verdict even when it cannot be decided.
	cliStamp := buildStamp{Version: version, Commit: commit, BuildTime: buildTime}
	pairing := compareBuildStamps(cliStamp, buildStampFromStatus(status), report["server_ok"].(bool))
	report["cli_build"] = cliStamp
	report["server_build"] = pairing.Server
	report["build_pairing"] = pairing
	report["build_ok"] = pairing.ok()
	probeCtx, probeCancel := context.WithTimeout(context.Background(), peerHandoffProbeTimeout)
	report["peer_handoff"] = peerHandoffDoctor(probeCtx, resolvePeerHandoffBin(*peerHandoffBin), cfg.Subscriptions)
	probeCancel()
	report["self_handoff"] = selfHandoffDoctor(cfg.Subscriptions)
	gitCtx, gitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	knowledgeGit, knowledgeGitErr := tree.CheckGit(gitCtx)
	gitCancel()
	report["knowledge_git_version"] = knowledgeGit
	report["knowledge_git_ok"] = knowledgeGitErr == nil
	if *asJSON {
		printJSON(report)
		return
	}
	fmt.Printf("config: %s\n", *configPath)
	fmt.Printf("data_dir: %s\n", cfg.Runtime.DataDir)
	fmt.Println(pairing.summaryLine())
	printAgentChecks(agentChecks, "")
	dwsBin := configuredDWSBin(cfg)
	if _, err := os.Stat(dwsBin); err != nil {
		fmt.Printf("dws: missing at %s (%v)\n", dwsBin, err)
	} else {
		fmt.Printf("dws: ok (%s)\n", dwsBin)
	}
	if available, _ := report["bundled_dws_available"].(bool); available {
		fmt.Printf("bundled_dws: v%v (%v)\n", report["bundled_dws_version"], report["bundled_dws_install"])
	} else {
		fmt.Println("bundled_dws: not embedded in this build")
	}
	if knowledgeGitErr != nil {
		fmt.Printf("knowledge_git: %v\n", knowledgeGitErr)
	} else {
		fmt.Printf("knowledge_git: ok (%s)\n", knowledgeGit)
	}
	if report["server_ok"].(bool) {
		fmt.Printf("server: ok (%s)\n", report["server_addr"])
		if daemon, ok := report["daemon"].(map[string]any); ok {
			fmt.Printf("daemon: %s\n", daemonLabel(daemon))
		}
		if dws, ok := report["dws"].(bridge.DWSStatusResponse); ok {
			fmt.Printf("dws_api: %s\n", dwsSummary(dws))
		}
		if schedule, ok := report["schedule"].(bridge.ScheduleStatus); ok {
			fmt.Printf("schedule: %s, %d active / %d total (%d with error)\n",
				scheduleEnabledLabel(schedule.ScheduleEnabled), schedule.ActiveJobs, schedule.Total, schedule.JobsWithError)
		}
	} else {
		fmt.Printf("server: unreachable (%v)\n", report["server_error"])
	}
	if leaks := bridge.LoadLeakedProcesses(cfg.Runtime.DataDir); len(leaks) > 0 {
		fmt.Printf("leaked_processes: %d abandoned teardown(s)\n", len(leaks))
		for _, l := range leaks {
			fmt.Printf("  leak: owner=%s pid=%d command=%s abandoned_at=%s reason=%s\n",
				l.Owner, l.PID, l.Command, l.AbandonedAt.Format(time.RFC3339), l.Reason)
		}
	}
	if peer, ok := report["peer_handoff"].(peerHandoffReport); ok {
		printPeerHandoff(peer)
	}
	if self, ok := report["self_handoff"].(peerHandoffReport); ok {
		printSelfHandoff(self)
	}
	fmt.Printf("subscriptions: %d\n", len(cfg.Subscriptions))
	for _, warning := range cfg.Lint() {
		fmt.Printf("config warning: %s: %s\n", warning.Path, warning.Message)
	}
}

func executableInPath(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func runInitConfig(args []string) {
	fs := flag.NewFlagSet("init-config", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	_ = fs.Parse(args)
	cfg := dingconfig.DefaultConfig()
	if err := dingconfig.Save(*configPath, cfg); err != nil {
		log.Fatal(err)
	}
	fmt.Println(*configPath)
}

func mustEngine(configPath string) (*dingconfig.Config, *bridge.Engine) {
	return mustEngineWithDataDir(configPath, "")
}

func mustEngineWithDataDir(configPath, dataDir string) (*dingconfig.Config, *bridge.Engine) {
	cfg, err := dingconfig.Ensure(configPath)
	if err != nil {
		log.Fatal(err)
	}
	if dataDir != "" {
		cfg.Runtime.DataDir = dataDir
	}
	store, err := bridge.NewStoreWithSubscriptionCleanup(cfg.Runtime.DataDir, cfg, cfg.Runtime.InboxTerminalRetention)
	if err != nil {
		log.Fatal(err)
	}
	engine, err := bridge.OpenEngine(cfg, store, configPath, platformapi.DefaultRegistry)
	if err != nil {
		_ = store.Close()
		log.Fatal(err)
	}
	engine.DetectSelf()
	engine.EnsureSelfSubscription(configPath)
	return cfg, engine
}

func usage() {
	fmt.Println(`usage: cc-stand [--context-file <path>] [command]

Run without a command to start the local WebUI and daemon.

--context-file  订阅工具上下文文件；完整 Proxy 环境绑定优先，无绑定时读取一次。

commands:
  server       start API server and web console
  daemon       poll dws subscriptions continuously
  poll-once    poll dws once
  doctor       check local dependencies, peer handoff readiness, and server health
  logs         show recent cc-stand logs
  issue        create a cc-stand Code issue with diagnostics
  init-config  write default config

headless console (client of a running server, no browser needed):
  tui          full-screen console: Inbox / Runtime / Settings (over SSH)
  ui           查看、发布和操作当前对话的 A2UI 卡片，无参数时打开终端控制台
  status       show server, daemon, dws, and inbox overview
  handoff-id   为当前 Proxy 任务取得稳定请求 ID
  talk         从原 Agent App 发起临时单聊并接收回复
  health       read-only health envelope for peer callers (cc-stand health --json)
  inbox        list and act on inbox items (approve/reply/ignore/...)
  config       view or edit the live config in $EDITOR
  prompt       edit and preview the shared global/subscription Prompt source
  agent        switch the default proxy and execution agent
  subs         list, inspect, and steer subscriptions
  schedule     manage native scheduled proactive tasks
  search       search DingTalk people, groups, and pinned conversations
  dws          check or repair the dws link (status/login/install/fix)
  pi           Pi 原生终端恢复
  qwenwork     千问办公集团登录、续签和原生终端恢复
  poll         trigger one poll on the running server

  reply        send a reply for an inbox item (used by proxy agent)
  act          submit an atomic action plan for an inbox item (used by proxy agent)
  recall       list cc-stand replies eligible for recall (used by proxy agent)
  todo         list or inspect visible DingTalk todos (read-only)
  react        add an emoji reaction to an inbox item (used by proxy agent)
  react-text   add a short text + emoji reaction to an inbox item (used by proxy agent)
  unreact      remove an emoji reaction from an inbox item (used by proxy agent)
  execute      run execution agent for an inbox item (used by proxy agent)
  progress     submit a structured milestone/input request (used by execution agent)
  execution    list/status/history/interrupt execution sessions
  ignore       mark an inbox item as ignored (used by proxy agent)
  mission      manage shared subscription working records
  continuation Stand 接力、回传与一次性定时唤醒
  timer        在当前对话创建和管理自己的定时 CC（Proxy）
  history      query conversation history for a subscription (used by proxy agent)
  rich         list/read/search rich media refs (used by proxy agent)
  knowledge    查资料、提修改建议（供 Stand 处理一轮时使用）
  notify       push a browser notification to the user (used by proxy agent)
  a2a          delegate a task to a configured A2A target (used by proxy/execution agent)

  init-memory  initialize subscription proxy memory workspace
  dream        consolidate subscription memory for a natural day`)
}
