package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"github.com/alibaba/cc-stand/dingconfig"
)

// runRecall intentionally exposes only discovery. The mutating operation is a
// recall Action submitted through `cc-stand act`, so it cannot bypass policy.
func runRecall(args []string) {
	if err := runRecallCommand(args, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func runRecallCommand(args []string, stdout io.Writer) error {
	if len(args) == 1 && cliHelpToken(args[0]) {
		fmt.Fprintln(os.Stderr, "usage: cc-stand recall list [--item <item_id>]")
		return nil
	}
	if len(args) == 0 || args[0] != "list" {
		return fmt.Errorf("usage: cc-stand recall list [--item <item_id>]")
	}
	fs := flag.NewFlagSet("recall list", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	itemID := fs.String("item-id", "", "current item id (compatibility)")
	itemAlias := fs.String("item", "", "explicit inbox item id (debug/compatibility)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if len(fs.Args()) != 0 {
		return fmt.Errorf("usage: cc-stand recall list [--item <item_id>]")
	}
	resolvedItemID := strings.TrimSpace(*itemAlias)
	if resolvedItemID == "" {
		resolvedItemID = strings.TrimSpace(*itemID)
	}
	implicit := false
	if resolvedItemID == "" && hasImplicitProxyContext() {
		turn, err := resolveImplicitProxyTurn(*configPath)
		if err != nil {
			return sanitizeTurnContextError(err)
		}
		resolvedItemID = turn.ItemID
		implicit = true
	}
	if resolvedItemID == "" {
		return fmt.Errorf("recall list item is required outside an implicit proxy turn")
	}
	data, err := postInternal(*configPath, "/api/internal/recall/list", map[string]any{
		"item_id":       resolvedItemID,
		"implicit_turn": implicit,
	})
	if err != nil {
		if implicit {
			return sanitizeTurnContextError(err)
		}
		return err
	}
	_, err = fmt.Fprintln(stdout, strings.TrimSpace(string(data)))
	return err
}
