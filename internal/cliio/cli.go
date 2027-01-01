// Package cliio runs local JSON connectors without forwarding diagnostic streams.
package cliio

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/internal/childproc"
	"github.com/alibaba/cc-stand/internal/cliresolve"
	"github.com/alibaba/cc-stand/internal/procgroup"
)

type Failure struct {
	Kind    string
	Unknown bool
	Code    int // the service's error number, when it gave one
}

func (e Failure) Error() string        { return e.Kind }
func (e Failure) OutcomeUnknown() bool { return e.Unknown }
func Reject() error                    { return Failure{Kind: "request rejected"} }
func Unknown() error                   { return Failure{Kind: "unconfirmed response", Unknown: true} }
func JSON(v any) string                { b, _ := json.Marshal(v); return string(b) }

// Some CLIs put upgrade notices before or after the JSON value.
func Decode(raw []byte) (json.RawMessage, error) {
	for i, c := range raw {
		if c != '{' && c != '[' {
			continue
		}
		var v json.RawMessage
		if json.NewDecoder(bytes.NewReader(raw[i:])).Decode(&v) == nil {
			return v, nil
		}
	}
	return nil, Unknown()
}

// ResolveBinary honors an explicit path before looking up a connector on PATH.
// A configured but missing executable must not silently select a different one.
func ResolveBinary(bin string) (string, error) {
	switch bin {
	case "slack":
		return cliresolve.Resolve(os.Getenv("CC_STAND_SLACK_BIN"), bin)
	case "lark-cli":
		return cliresolve.Resolve(os.Getenv("CC_STAND_LARK_CLI_BIN"), bin)
	default:
		return cliresolve.Resolve(bin, "")
	}
}

// Command prepares a connector with the same resolution and environment for
// streaming and single-response calls.
func Command(ctx context.Context, bin, dir string, env []string, args ...string) (*exec.Cmd, error) {
	path, e := ResolveBinary(bin)
	if e != nil {
		return nil, Reject()
	}
	cmd := childproc.CommandContext(ctx, path, args...)
	// npm launchers can spawn a native CLI which inherits their pipes.
	procgroup.Prepare(cmd)
	cmd.Cancel = func() error { return procgroup.ForceKill(cmd) }
	cmd.Dir = dir
	cmd.WaitDelay = time.Second
	cmd.Env = []string{}
	for _, pair := range os.Environ() {
		name, _, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(name, "LARKSUITE_CLI_") || strings.HasPrefix(name, "LARK_CLI_") ||
			strings.HasPrefix(name, "OPENCLAW_") || strings.HasPrefix(name, "HERMES_") ||
			strings.HasPrefix(name, "SLACK_") || strings.HasPrefix(name, "CC_STAND_GOOGLE_") ||
			name == "CC_STAND_SLACK_USER_TOKEN" || name == "CC_STAND_TOKEN" {
			continue
		}
		cmd.Env = append(cmd.Env, pair)
	}
	cmd.Env = append(cmd.Env, env...)
	return cmd, nil
}

func Run(ctx context.Context, bin, dir string, env []string, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd, e := Command(ctx, bin, dir, env, args...)
	if e != nil {
		return nil, e
	}
	raw, e := cmd.Output()
	if e != nil {
		if cmd.Process == nil {
			return nil, Reject()
		}
		if ctx.Err() != nil {
			return nil, Unknown()
		}
		if len(raw) == 0 {
			if x, ok := e.(*exec.ExitError); ok {
				raw = x.Stderr
			}
		}
		return raw, Unknown()
	}
	return raw, nil
}
