package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/internal/textutil"
)

// runInbox implements `cc-stand inbox [verb] ...`, a headless replacement for
// the web console's inbox view. All verbs are thin clients of the running
// server's /api/inbox endpoints.
func runInbox(args []string) {
	verb := "list"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		verb, rest = args[0], args[1:]
	}
	switch verb {
	case "list", "ls":
		inboxList(rest)
	case "show", "view":
		inboxShow(rest)
	case "approve":
		inboxAction(rest, "approve", "", "approved")
	case "ignore":
		inboxAction(rest, "ignore", "", "ignored")
	case "interrupt", "stop":
		inboxAction(rest, "interrupt", "", "interrupted")
	case "reprocess", "rerun":
		inboxAction(rest, "reprocess", "", "reprocessing")
	case "draft":
		inboxAction(rest, "convert-to-draft", "", "converted to draft")
	case "reply":
		inboxActionWithText(rest, "reply", "reply", "replied")
	case "instruct", "instruction":
		inboxActionWithText(rest, "instruction", "instruction", "instruction added")
	case "dismiss-all":
		inboxDismissAll()
	default:
		fmt.Fprintf(os.Stderr, "unknown inbox verb %q\n", verb)
		fmt.Fprintln(os.Stderr, inboxUsage)
		os.Exit(2)
	}
}

const inboxUsage = `usage: cc-stand inbox [verb]

  list [--sub <id>] [--status <s>] [--all] [--open] [--json] [--metadata-only]
                                               list inbox items (default)
  show <id> [--json] [--metadata-only]         show one item and its related rounds
  approve <id>                                         approve and send the draft
  reply <id> <text...>                                 send a reply for the item
  ignore <id>                                          mark the item as ignored
  instruct <id> <text...>                              add a steering instruction
  interrupt <id>                                       interrupt the current round
  reprocess <id>                                       re-run from the original message
  draft <id>                                           convert the item to a draft
  dismiss-all                                          dismiss every inbox item`

func inboxList(args []string) {
	fs := flag.NewFlagSet("inbox list", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	sub := fs.String("sub", "", "filter by subscription id")
	status := fs.String("status", "", "filter by status (e.g. draft, pending_reply, processing)")
	all := fs.Bool("all", false, "include system/memory items")
	open := fs.Bool("open", false, "only items waiting on the operator (same rule as the web console badge)")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	metadataOnly := fs.Bool("metadata-only", false, "output without message bodies, raw DWS payloads or agent text; safe to log")
	mustParseCLIArgs(fs, args)

	items, err := fetchInbox(*configPath, *sub, *all)
	if err != nil {
		fatalErr(err)
	}
	if *status != "" {
		want := strings.ToLower(*status)
		kept := items[:0]
		for _, it := range items {
			if strings.ToLower(string(it.Status)) == want {
				kept = append(kept, it)
			}
		}
		items = kept
	}
	if *open {
		kept := items[:0]
		for _, it := range items {
			if isOpenInboxItem(it) {
				kept = append(kept, it)
			}
		}
		items = kept
	}
	if *asJSON {
		if *metadataOnly {
			printJSON(inboxItemsMetadataOf(items))
			return
		}
		printJSON(items)
		return
	}
	if len(items) == 0 {
		fmt.Println("inbox is empty")
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	if *metadataOnly {
		// No PREVIEW / FROM column: both carry message text or a real person's
		// display name, which is exactly what this mode must not put in a log.
		fmt.Fprintln(tw, "ID\tSTATUS\tSUBSCRIPTION\tAGE\tMSGS\tEVENTS\tDECISION\tORIGIN")
		for _, it := range items {
			meta := inboxItemMetadataOf(it)
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%d\t%s\t%s\n",
				meta.ID, meta.Status, textutil.Truncate(meta.Subscription, 18), relAge(meta.CreatedAt),
				meta.MessageCount, meta.EventCount, dash(meta.DecisionAction), dash(meta.OriginItemID))
		}
		_ = tw.Flush()
		return
	}
	fmt.Fprintln(tw, "ID\tSTATUS\tSUBSCRIPTION\tFROM\tAGE\tPREVIEW")
	for _, it := range items {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			it.ID, it.Status, textutil.Truncate(it.Subscription, 18),
			textutil.Truncate(it.Message.Sender, 12), relAge(it.CreatedAt), inboxPreview(it))
	}
	_ = tw.Flush()
}

func inboxShow(args []string) {
	fs := flag.NewFlagSet("inbox show", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	metadataOnly := fs.Bool("metadata-only", false, "output without message bodies, raw DWS payloads or agent text; safe to log")
	mustParseCLIArgs(fs, args)
	id := firstPositional(fs.Args())
	if id == "" {
		fmt.Fprintln(os.Stderr, "usage: cc-stand inbox show <id>")
		os.Exit(2)
	}
	var item bridge.InboxItem
	if err := apiGet(*configPath, "/api/inbox/"+url.PathEscape(id), &item); err != nil {
		fatalErr(err)
	}
	// Resolved once and shared by every output mode, so the JSON and text views
	// cannot disagree about which rounds are linked — and so no mode pays for a
	// second sibling fetch.
	related, relatedErr := resolveRelatedRounds(*configPath, &item)
	noteRelatedRoundsLookupFailure(relatedErr)
	if *asJSON {
		if *metadataOnly {
			meta := inboxItemMetadataOf(item)
			meta.RelatedItems = related
			printJSON(meta)
			return
		}
		printJSON(inboxShowJSON{InboxItem: item, RelatedItems: related})
		return
	}
	if *metadataOnly {
		// The text view goes through the same allowlist projection as the JSON
		// modes. Rendering the item and dropping related rounds instead — what
		// this branch used to do — left the one combination that still printed
		// message bodies, sender display names and agent reasoning behind a flag
		// whose help text promises "safe to log".
		renderInboxMetadataDetail(inboxItemMetadataOf(item), related)
		return
	}
	renderInboxDetail(&item)
	renderRelatedRounds(related)
}

// resolveRelatedRounds resolves the round cross-links through
// InboxItem.OriginItemID.
//
// A detached execution produces two items: the deterministic result round
// (`<sub>-exec-<hash>`) that carries the terminal decision, and the origin round
// (`<sub>-<round>-<seq>`) that carries the messages. Reading only one of them
// gives contradictory answers to "did this round send anything?", and recovering
// the other by parsing the ID prefix is an implementation detail, not a
// contract.
//
// This is the single resolver for every view: the human-readable rendering and
// the JSON / metadata projections all consume its output, so the two cannot
// drift. The lookup is best effort — a failure is returned alongside nil so each
// caller can decide how to report it, and none of them may fail silently
// ("no related rounds" and "could not look them up" are different facts).
func resolveRelatedRounds(configPath string, it *bridge.InboxItem) ([]relatedRound, error) {
	if it == nil || strings.TrimSpace(it.SubscriptionID) == "" {
		return nil, nil
	}
	siblings, err := fetchInbox(configPath, it.SubscriptionID, true)
	if err != nil {
		return nil, err
	}
	var out []relatedRound
	for i := range siblings {
		sib := siblings[i]
		if sib.ID == it.ID {
			continue
		}
		switch {
		case sib.OriginItemID == it.ID:
			out = append(out, relatedRound{
				ID: sib.ID, Status: string(sib.Status),
				DecisionAction: decisionActionOf(&sib), Direction: "derived",
			})
		case it.OriginItemID != "" && sib.ID == it.OriginItemID:
			out = append(out, relatedRound{
				ID: sib.ID, Status: string(sib.Status),
				DecisionAction: decisionActionOf(&sib), Direction: "origin",
			})
		}
	}
	return out, nil
}

func decisionActionOf(it *bridge.InboxItem) string {
	if it == nil || it.Decision == nil {
		return ""
	}
	return strings.TrimSpace(it.Decision.Action)
}

// noteRelatedRoundsLookupFailure reports a failed cross-link lookup on stderr.
// The item itself is still emitted, so the failure must not fail the command —
// but it must not be silent either, which is the same silent degradation P4 was
// filed about. stderr keeps stdout pipeable.
func noteRelatedRoundsLookupFailure(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "note: 无法列出关联轮次: %v\n", err)
	}
}

// renderRelatedRounds prints already-resolved cross-links in a human-readable
// view. It takes the resolver output rather than resolving again so the plain
// and metadata text views show exactly the rounds the JSON projections carry.
func renderRelatedRounds(related []relatedRound) {
	if len(related) == 0 {
		return
	}
	fmt.Println("\nrelated rounds:")
	for _, r := range related {
		suffix := ""
		if r.DecisionAction != "" {
			suffix = "  decision=" + r.DecisionAction
		}
		fmt.Printf("  %-8s %s  %s%s\n", r.Direction+":", r.ID, r.Status, suffix)
	}
}

// renderInboxDetail prints the shared detail block (see detailString) plus the
// proxy decision, which the compact TUI view omits.
func renderInboxDetail(it *bridge.InboxItem) {
	fmt.Print(detailString(it))
	if it.Decision != nil {
		if data, err := json.MarshalIndent(it.Decision, "", "  "); err == nil {
			fmt.Printf("\ndecision:\n%s\n", indent(string(data)))
		}
	}
}

func inboxAction(args []string, action, _ /*field*/, doneMsg string) {
	fs := flag.NewFlagSet("inbox "+action, flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	mustParseCLIArgs(fs, args)
	id := firstPositional(fs.Args())
	if id == "" {
		fmt.Fprintf(os.Stderr, "usage: cc-stand inbox %s <id>\n", action)
		os.Exit(2)
	}
	if err := apiPost(*configPath, "/api/inbox/"+url.PathEscape(id)+"/"+action, struct{}{}, nil); err != nil {
		fatalErr(err)
	}
	fmt.Printf("%s: %s\n", id, doneMsg)
}

func inboxActionWithText(args []string, action, field, doneMsg string) {
	fs := flag.NewFlagSet("inbox "+action, flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	_ = fs.Parse(args)
	pos := fs.Args()
	if len(pos) < 2 {
		fmt.Fprintf(os.Stderr, "usage: cc-stand inbox %s <id> <text...>\n", action)
		os.Exit(2)
	}
	id := pos[0]
	text := strings.Join(pos[1:], " ")
	body := map[string]string{field: text}
	if err := apiPost(*configPath, "/api/inbox/"+url.PathEscape(id)+"/"+action, body, nil); err != nil {
		fatalErr(err)
	}
	fmt.Printf("%s: %s\n", id, doneMsg)
}

func inboxDismissAll() {
	configPath := dingconfig.DefaultPath()
	var resp struct {
		Dismissed int `json:"dismissed"`
	}
	if err := apiPost(configPath, "/api/inbox/dismiss-all", struct{}{}, &resp); err != nil {
		fatalErr(err)
	}
	fmt.Printf("dismissed %d item(s)\n", resp.Dismissed)
}

// fetchInbox retrieves inbox items from the running server, applying the
// subscription and include-system filters server-side.
func fetchInbox(configPath, sub string, includeSystem bool) ([]bridge.InboxItem, error) {
	q := url.Values{}
	if sub != "" {
		q.Set("subscription_id", sub)
	}
	if includeSystem {
		q.Set("include_system", "1")
	}
	path := "/api/inbox"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var items []bridge.InboxItem
	if err := apiGet(configPath, path, &items); err != nil {
		return nil, err
	}
	return items, nil
}

// inboxPreview picks the most informative one-line summary for a list row:
// the pending draft if there is one, otherwise the incoming message.
func inboxPreview(it bridge.InboxItem) string {
	text := it.Message.Content
	if it.Status == bridge.StatusDraft && strings.TrimSpace(it.ReplyDraft) != "" {
		text = "→ " + it.ReplyDraft
	}
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\n", " "), "\t", " ")
	return textutil.Truncate(strings.TrimSpace(text), 50)
}

func relAge(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}
