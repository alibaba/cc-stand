package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

func runAct(args []string) {
	if err := runActCommand(args, os.Stdin, os.Stdout); err != nil {
		if errors.Is(err, errStaleTurnControl) {
			os.Exit(staleTurnControlExitCode)
		}
		if errors.Is(err, errLossyOutboundStdin) {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		log.Fatal(err)
	}
}

func runActCommand(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("act", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	useStdin := fs.Bool("stdin", false, "read action plan JSON from stdin")
	itemFlag := fs.String("item", "", "explicit inbox item id (debug/compatibility)")
	if helped, err := parseContinue(fs, args); helped || err != nil {
		return err
	}
	positional := fs.Args()
	if !*useStdin {
		return fmt.Errorf("usage: cc-stand act -stdin [--item <item_id>]")
	}
	itemID := strings.TrimSpace(*itemFlag)
	implicit := false
	var turn implicitProxyTurnContext
	if itemID == "" && len(positional) == 0 && hasImplicitProxyContext() {
		var err error
		turn, err = resolveImplicitProxyTurn(*configPath)
		if err != nil {
			return sanitizeTurnContextError(err)
		}
		itemID = turn.ItemID
		implicit = true
	} else if itemID == "" && len(positional) == 1 {
		itemID = strings.TrimSpace(positional[0])
	} else if itemID == "" || len(positional) != 0 {
		return fmt.Errorf("usage: cc-stand act -stdin [--item <item_id>]")
	}
	data, err := readNormalizedStdin(stdin)
	if err != nil {
		return fmt.Errorf("read stdin: %w", err)
	}
	if err := validateOutboundStdin(data); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var request bridge.ActionPlanRequest
	if err := decoder.Decode(&request); err != nil {
		return fmt.Errorf("decode action plan: %w", err)
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return fmt.Errorf("decode action plan: trailing JSON value")
	}
	if implicit {
		request.Revision = turn.Revision
	}
	submission := bridge.ActionPlanSubmission{ItemID: itemID, ImplicitTurn: implicit, ActionPlanRequest: request}
	result, err := postInternal(*configPath, "/api/internal/act", &submission)
	if err != nil {
		if implicit {
			return sanitizeTurnContextError(err)
		}
		return err
	}
	if implicit {
		return writeImplicitActionPlanResult(stdout, result)
	}
	_, err = fmt.Fprintln(stdout, strings.TrimSpace(string(result)))
	return err
}

func writeImplicitActionPlanResult(stdout io.Writer, data []byte) error {
	var result bridge.ActionPlanResult
	if err := json.Unmarshal(data, &result); err != nil {
		return fmt.Errorf("decode implicit action result: %w", err)
	}
	for _, problem := range result.Errors {
		if problem.Path == "revision" || problem.Reason == "stale_revision" || problem.Reason == "stale_plan" {
			return errStaleTurnControl
		}
	}
	type safeProblem struct {
		Path    string   `json:"path,omitempty"`
		Reason  string   `json:"reason"`
		Allowed []string `json:"allowed,omitempty"`
	}
	problems := make([]safeProblem, 0, len(result.Errors))
	for _, problem := range result.Errors {
		problems = append(problems, safeProblem{Path: problem.Path, Reason: problem.Reason, Allowed: problem.Allowed})
	}
	safe := struct {
		Status string        `json:"status"`
		Errors []safeProblem `json:"errors,omitempty"`
	}{Status: result.Status, Errors: problems}
	encoded, err := json.Marshal(safe)
	if err != nil {
		return fmt.Errorf("encode implicit action result: %w", err)
	}
	_, err = fmt.Fprintln(stdout, string(encoded))
	return err
}
