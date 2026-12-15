package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/cmd/cc-stand/tui"
)

// runTUI starts the interactive terminal console — a full-screen, keyboard
// driven replacement for the web inbox with Inbox / Runtime / Settings screens.
// It is a pure client of the running server's HTTP API, so it works over SSH
// with no browser. The screen implementation lives in cmd/cc-stand/tui.
func runTUI(args []string) {
	fs := flag.NewFlagSet("tui", flag.ExitOnError)
	configPath := fs.String("config", "", "config path (to read the server address)")
	urlFlag := fs.String("url", "", "explicit server base URL, e.g. http://127.0.0.1:8420")
	noCheck := fs.Bool("no-check", false, "skip the server reachability preflight")
	_ = fs.Parse(args)

	base := strings.TrimSpace(*urlFlag)
	if base == "" {
		base = localServerURL(serverBaseAddr(*configPath))
	}

	if !*noCheck {
		client := tui.NewClient(base)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if _, err := client.Status(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "cannot reach cc-stand server at %s: %v\n\n", base, err)
			fmt.Fprintln(os.Stderr, "Start it first, e.g.:")
			fmt.Fprintln(os.Stderr, "  cc-stand server --start-daemon")
			fmt.Fprintln(os.Stderr, "or point the TUI at a running server with --url.")
			os.Exit(1)
		}
	}

	if err := tui.Run(tui.Options{BaseURL: base, Version: version}); err != nil {
		fatalErr(err)
	}
}

// detailString renders a plain-text dump of an inbox item, shared with the
// non-interactive `inbox show` command.
func detailString(it *bridge.InboxItem) string {
	var b strings.Builder
	line := func(label, value string) {
		if strings.TrimSpace(value) != "" {
			fmt.Fprintf(&b, "%-14s %s\n", label+":", value)
		}
	}
	line("id", it.ID)
	line("status", string(it.Status))
	line("subscription", fmt.Sprintf("%s (%s)", it.Subscription, it.SubscriptionID))
	line("mode", it.Mode)
	line("send_policy", it.SendPolicy)
	line("from", it.Message.Sender)
	line("created", it.CreatedAt.Local().Format("2006-01-02 15:04:05"))
	if it.Error != "" {
		line("error", it.Error)
	}
	if strings.TrimSpace(it.Message.Content) != "" {
		fmt.Fprintf(&b, "\nmessage:\n%s\n", indent(it.Message.Content))
	}
	if strings.TrimSpace(it.ExecutionResult) != "" {
		fmt.Fprintf(&b, "\nexecution_result:\n%s\n", indent(it.ExecutionResult))
	}
	if strings.TrimSpace(it.ReplyDraft) != "" {
		fmt.Fprintf(&b, "\nreply_draft:\n%s\n", indent(it.ReplyDraft))
	}
	return b.String()
}
