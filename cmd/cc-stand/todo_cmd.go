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

func runTodo(args []string) {
	if err := runTodoCommand(args, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func runTodoCommand(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: cc-stand todo <list|get> [options]")
	}
	if cliHelpToken(args[0]) {
		fmt.Fprintln(os.Stderr, "usage: cc-stand todo <list|get> [options]")
		return nil
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("todo list", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
		itemID := fs.String("item-id", "", "current inbox item id")
		itemAlias := fs.String("item", "", "explicit inbox item id (debug/compatibility)")
		status := fs.String("status", "", "open or done")
		page := fs.Int("page", 1, "page number")
		size := fs.Int("size", 20, "item count")
		if helped, err := parseContinue(fs, args[1:]); helped || err != nil {
			return err
		}
		if len(fs.Args()) != 0 {
			return fmt.Errorf("usage: cc-stand todo list [--item-id <item_id>] [--status open|done] [--page 1] [--size 20]")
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
			implicit = true
			resolvedItemID = turn.ItemID
		}
		if resolvedItemID == "" {
			return fmt.Errorf("todo list item-id is required outside an implicit proxy turn")
		}
		body := map[string]any{"item_id": resolvedItemID, "page": *page, "size": *size}
		if strings.TrimSpace(*status) != "" {
			switch strings.ToLower(strings.TrimSpace(*status)) {
			case "open":
				body["done"] = false
			case "done":
				body["done"] = true
			default:
				return fmt.Errorf("todo list status must be open or done")
			}
		}
		return postTodoRead(*configPath, "/api/internal/todo/list", body, stdout, implicit)
	case "get":
		fs := flag.NewFlagSet("todo get", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
		itemID := fs.String("item-id", "", "current inbox item id")
		itemAlias := fs.String("item", "", "explicit inbox item id (debug/compatibility)")
		taskID := fs.String("task-id", "", "DingTalk todo task id")
		if helped, err := parseContinue(fs, args[1:]); helped || err != nil {
			return err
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
			implicit = true
			resolvedItemID = turn.ItemID
		}
		if len(fs.Args()) != 0 || resolvedItemID == "" || strings.TrimSpace(*taskID) == "" {
			return fmt.Errorf("usage: cc-stand todo get [--item-id <item_id>] --task-id <task_id>")
		}
		return postTodoRead(*configPath, "/api/internal/todo/get", map[string]any{
			"item_id": resolvedItemID, "task_id": strings.TrimSpace(*taskID),
		}, stdout, implicit)
	default:
		return fmt.Errorf("unknown todo command %q; use list or get", args[0])
	}
}

func postTodoRead(configPath, path string, body any, stdout io.Writer, implicit bool) error {
	result, err := postInternal(configPath, path, body)
	if err != nil {
		if implicit {
			return sanitizeTurnContextError(err)
		}
		return err
	}
	_, err = fmt.Fprintln(stdout, strings.TrimSpace(string(result)))
	return err
}
