package main

import (
	"flag"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/alibaba/cc-stand/dingconfig"
)

type searchContact struct {
	Name           string `json:"name"`
	Nick           string `json:"nick"`
	UserID         string `json:"userId"`
	OpenDingTalkID string `json:"openDingTalkId"`
	Department     string `json:"department"`
	Profile        string `json:"profile,omitempty"`
}

type searchGroup struct {
	Title              string `json:"title"`
	OpenConversationID string `json:"openConversationId"`
	MemberCount        int    `json:"memberCount"`
	MyRole             string `json:"myRole"`
	GroupType          string `json:"groupType"`
	Profile            string `json:"profile,omitempty"`
}

type searchActiveConversation struct {
	ID          string                  `json:"id"`
	Title       string                  `json:"title"`
	Type        string                  `json:"type"`
	UnreadCount int                     `json:"unread_count"`
	Source      dingconfig.SourceConfig `json:"source"`
}

func runSearch(args []string) {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, searchUsage)
		os.Exit(2)
	}
	if cliHelpToken(args[0]) {
		fmt.Fprintln(os.Stderr, searchUsage)
		return
	}
	switch args[0] {
	case "person", "people":
		searchPerson(args[1:])
	case "group":
		searchGroupCmd(args[1:])
	case "top":
		searchTop(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown search verb %q\n", args[0])
		fmt.Fprintln(os.Stderr, searchUsage)
		os.Exit(2)
	}
}

const searchUsage = `usage: cc-stand search <verb>

  person <query> [--json]                     search DingTalk people
  group <query> [--json]                      search DingTalk groups
  top [--limit N] [--exclude-muted] [--json]  list pinned conversations`

func searchPerson(args []string) {
	if argsRequestHelp(args) {
		fmt.Fprintln(os.Stderr, "usage: cc-stand search person <query> [--json]")
		return
	}
	configPath, asJSON, pos, platform := parseSearchPlatformFlags("search person", args)
	q := strings.TrimSpace(strings.Join(pos, " "))
	if q == "" {
		fmt.Fprintln(os.Stderr, "usage: cc-stand search person <query> [--json]")
		os.Exit(2)
	}
	var out []searchContact
	if err := apiGet(configPath, "/api/search/person?q="+url.QueryEscape(q)+searchPlatformQuery(platform), &out); err != nil {
		fatalErr(err)
	}
	if asJSON {
		printJSON(out)
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tNICK\tUSER_ID\tOPEN_DINGTALK_ID\tDEPARTMENT\tPROFILE")
	for _, c := range out {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", c.Name, c.Nick, c.UserID, c.OpenDingTalkID, c.Department, c.Profile)
	}
	_ = tw.Flush()
}

func searchGroupCmd(args []string) {
	if argsRequestHelp(args) {
		fmt.Fprintln(os.Stderr, "usage: cc-stand search group <query> [--json]")
		return
	}
	configPath, asJSON, pos, platform := parseSearchPlatformFlags("search group", args)
	q := strings.TrimSpace(strings.Join(pos, " "))
	if q == "" {
		fmt.Fprintln(os.Stderr, "usage: cc-stand search group <query> [--json]")
		os.Exit(2)
	}
	var out []searchGroup
	if err := apiGet(configPath, "/api/search/group?q="+url.QueryEscape(q)+searchPlatformQuery(platform), &out); err != nil {
		fatalErr(err)
	}
	if asJSON {
		printJSON(out)
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TITLE\tOPEN_CONVERSATION_ID\tMEMBERS\tROLE\tTYPE\tPROFILE")
	for _, g := range out {
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\n", g.Title, g.OpenConversationID, g.MemberCount, g.MyRole, g.GroupType, g.Profile)
	}
	_ = tw.Flush()
}

func parseSearchCommonFlags(name string, args []string) (string, bool, []string) {
	cfg, json, pos, _ := parseSearchPlatformFlags(name, args)
	return cfg, json, pos
}
func parseSearchPlatformFlags(name string, args []string) (string, bool, []string, string) {
	platform := ""
	configPath := dingconfig.DefaultPath()
	asJSON := false
	var pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--platform":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--platform requires an instance")
				os.Exit(2)
			}
			i++
			platform = args[i]
		case strings.HasPrefix(arg, "--platform="):
			platform = strings.TrimPrefix(arg, "--platform=")
		case arg == "--json":
			asJSON = true
		case arg == "--config":
			if i+1 >= len(args) {
				fmt.Fprintf(os.Stderr, "usage: cc-stand %s <query> [--json]\n", name)
				os.Exit(2)
			}
			i++
			configPath = args[i]
		case strings.HasPrefix(arg, "--config="):
			configPath = strings.TrimPrefix(arg, "--config=")
		case strings.HasPrefix(arg, "-"):
			fmt.Fprintf(os.Stderr, "unknown %s flag %q\n", name, arg)
			os.Exit(2)
		default:
			pos = append(pos, arg)
		}
	}
	return configPath, asJSON, pos, platform
}

func searchTop(args []string) {
	fs := flag.NewFlagSet("search top", flag.ExitOnError)
	platform := fs.String("platform", "", "platform instance")
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	limit := fs.Int("limit", 25, "max pinned conversations")
	excludeMuted := fs.Bool("exclude-muted", false, "exclude muted conversations")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	_ = fs.Parse(args)
	q := url.Values{}
	if *platform != "" {
		q.Set("platform", *platform)
	}
	q.Set("limit", strconv.Itoa(*limit))
	if *excludeMuted {
		q.Set("exclude-muted", "true")
	}
	var out []searchActiveConversation
	if err := apiGet(*configPath, "/api/conversations/top?"+q.Encode(), &out); err != nil {
		fatalErr(err)
	}
	if *asJSON {
		printJSON(out)
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TITLE\tTYPE\tUNREAD\tSOURCE_TYPE\tTARGET\tTARGET_OPEN_ID\tPROFILE")
	for _, c := range out {
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\t%s\n", c.Title, c.Type, c.UnreadCount, c.Source.Type, c.Source.Target, c.Source.TargetOpenID, c.Source.Profile)
	}
	_ = tw.Flush()
}

func searchPlatformQuery(instance string) string {
	if instance == "" {
		return ""
	}
	return "&platform=" + url.QueryEscape(instance)
}
