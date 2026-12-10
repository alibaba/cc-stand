// Command l3-readonly-dws is the fail-closed `dws` stand-in for the L3-draft
// run: it forwards an allowlisted set of read-only commands to the real DWS CLI
// and refuses everything else before the real binary is ever executed.
//
// Why a shim and not a task instruction: L3-draft proves "no outward write
// observed on the controlled paths", and this shim IS the controlled path for
// every `dws` call that resolves through it. On a real L3 the execution agent
// holds a real, authenticated DWS CLI while running in yolo mode, so "it was
// told not to write" is a hope, not a boundary. This makes a write unreachable
// — the same reason the L2 replay shadows `dws` with a recorder instead of
// auditing sends after the fact.
//
// Two layers, deliberately:
//
//   - this process is the BARRIER. It decides before exec, fails closed on an
//     unreadable config or an unknown command, and denies by default.
//   - the harness re-decides afterwards on the log, with the shared parser, and
//     that is the EVIDENCE. If this program's rule were ever sloppier than the
//     harness's, a write that slipped through would still show up in the log and
//     fail the assertion. Neither layer is the other's copy.
//
// The log format (US between arguments, RS between records) is the one
// parseDWSRecorderLog already reads, so there is a single definition of the
// format rather than a second one that can drift.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"
)

// shimConfig is written by the harness. Deny-by-default means an empty Allow is
// a valid, maximally strict configuration — not "allow everything".
type shimConfig struct {
	RealDWS   string   `json:"real_dws"`
	Log       string   `json:"log"`
	DeniedLog string   `json:"denied_log"`
	Allow     []string `json:"allow"`
}

const configEnv = "CC_STAND_L3_SHIM_CONFIG"

func main() {
	// Exit codes are distinct so a harness failure cannot be read as a denial:
	// 3 = refused by policy, 4 = the shim itself could not run.
	cfg, err := loadConfig()
	if err != nil {
		fail(4, "l3-readonly-dws: %v", err)
	}
	args := os.Args[1:]
	// Recorded before the decision, so a refused attempt is evidence too: "the
	// model tried to write and was stopped" is a different finding from "the model
	// never tried", and a gate that hides the first one is useless for review.
	if err := appendRecord(cfg.Log, args); err != nil {
		fail(4, "l3-readonly-dws: record invocation: %v", err)
	}
	identity := commandIdentity(args)
	if identity == "" || !slices.Contains(cfg.Allow, identity) {
		if err := appendRecord(cfg.DeniedLog, args); err != nil {
			fail(4, "l3-readonly-dws: record denial: %v", err)
		}
		// Answer in the shape a DWS caller can parse, so a refusal surfaces as a
		// command failure rather than as a confusing JSON decode error.
		fmt.Printf("{\"success\":false,\"error\":\"refused by l3-readonly-dws: %s\"}\n", jsonEscape(identity))
		fail(3, "l3-readonly-dws: refused %q: L3-draft authorizes read-only DWS commands only", identity)
	}
	if cfg.RealDWS == "" {
		fail(4, "l3-readonly-dws: no real DWS binary configured")
	}
	// Exec rather than spawn: the real CLI inherits stdio and its exit status is
	// this process's, so nothing about the passthrough path can alter what the
	// caller sees.
	argv := append([]string{cfg.RealDWS}, args...)
	if err := syscall.Exec(cfg.RealDWS, argv, os.Environ()); err != nil {
		fail(4, "l3-readonly-dws: exec %s: %v", cfg.RealDWS, err)
	}
}

func loadConfig() (shimConfig, error) {
	path := strings.TrimSpace(os.Getenv(configEnv))
	if path == "" {
		return shimConfig{}, fmt.Errorf("%s is not set", configEnv)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return shimConfig{}, err
	}
	var cfg shimConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return shimConfig{}, err
	}
	if strings.TrimSpace(cfg.Log) == "" || strings.TrimSpace(cfg.DeniedLog) == "" {
		return shimConfig{}, fmt.Errorf("both log paths are required so a denial is always recorded")
	}
	return cfg, nil
}

// commandIdentity is the leading run of non-flag tokens, which is how DWS names
// an operation (`chat message list-direct`). Returning "" for an argv that starts
// with a flag is intentional: `--version` and friends carry no operation, and
// deny-by-default should refuse them rather than have to name them.
//
// Trailing flags are ignored on purpose. The adapter appends `--profile` after
// the operation (platform/dingtalkdws/dws.go argsWithProfile), so an identity that
// tried to include flags would depend on their order.
func commandIdentity(args []string) string {
	var tokens []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			break
		}
		tokens = append(tokens, arg)
	}
	return strings.Join(tokens, " ")
}

// appendRecord writes one invocation using the recorder format shared with the
// L2 harness: every argument terminated by US, every record by RS. Delimiters no
// argument can contain keep the call count exact even when a value holds spaces
// or newlines.
func appendRecord(path string, args []string) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	var record strings.Builder
	for _, arg := range args {
		record.WriteString(arg)
		record.WriteByte(0x1f)
	}
	record.WriteByte(0x1e)
	if _, err := file.WriteString(record.String()); err != nil {
		return err
	}
	return file.Close()
}

func jsonEscape(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(encoded[1 : len(encoded)-1])
}

func fail(code int, format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(code)
}
