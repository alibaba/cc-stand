package main

import (
	"fmt"
	"strings"
)

// Build stamp pairing for the CLI ↔ server couple.
//
// The CLI and the running server are separate processes that may come from
// different builds: a launchd-managed server keeps running across a
// `git pull && make build`, an npm-installed CLI can point at a locally built
// server, and an ad-hoc integration binary may carry no ldflags at all. When
// the pair disagrees, control-plane calls fail in ways that look like server
// bugs (a whole-document config PUT rejected with 428 because the older CLI
// never learned to send If-Match). `doctor` must be able to prove or rule out
// that mismatch instead of leaving the operator to read source.

// buildStamp is one side of the CLI/server build pair. It mirrors the
// bridge.BuildInfo shape returned by GET /api/status.
type buildStamp struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildTime string `json:"build_time"`
}

// unstampedVersion, unstampedCommit and unstampedBuildTime are the compiled-in
// placeholders replaced by `-ldflags` in release builds (see Makefile). A build
// still carrying them was produced without version injection.
const (
	unstampedVersion   = "dev"
	unstampedCommit    = "none"
	unstampedBuildTime = "unknown"
)

// stamped reports whether the stamp carries real build identity. Version alone
// is not enough: "dev" is the placeholder, and a commit of "none" means nothing
// was injected, so the pair cannot be compared at all.
func (b buildStamp) stamped() bool {
	return strings.TrimSpace(b.Commit) != "" &&
		!strings.EqualFold(strings.TrimSpace(b.Commit), unstampedCommit)
}

// String renders the stamp for operator-facing output.
func (b buildStamp) String() string {
	version := strings.TrimSpace(b.Version)
	if version == "" {
		version = unstampedVersion
	}
	commit := strings.TrimSpace(b.Commit)
	if commit == "" {
		commit = unstampedCommit
	}
	if !b.stamped() {
		return fmt.Sprintf("%s (unknown-build, commit %s)", version, commit)
	}
	short := commit
	if len(short) > 12 {
		short = short[:12]
	}
	return fmt.Sprintf("%s (%s)", version, short)
}

// buildStampFromStatus extracts the server-side stamp from the untyped
// GET /api/status payload.
func buildStampFromStatus(status map[string]any) buildStamp {
	if status == nil {
		return buildStamp{}
	}
	pick := func(key string) string {
		if v, ok := status[key].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	return buildStamp{
		Version:   pick("version"),
		Commit:    pick("commit"),
		BuildTime: pick("build_time"),
	}
}

// Build pairing outcomes, ordered from most to least actionable.
const (
	// buildPairingMatch means both sides are stamped and share a commit.
	buildPairingMatch = "match"
	// buildPairingMismatch means both sides are stamped but differ: the CLI and
	// the running server were built from different sources.
	buildPairingMismatch = "mismatch"
	// buildPairingUnknown means at least one side carries no usable stamp, or
	// the server could not be reached, so agreement cannot be decided.
	buildPairingUnknown = "unknown"
)

// buildPairing is the verdict of comparing the CLI stamp against the server's.
type buildPairing struct {
	CLI    buildStamp `json:"cli"`
	Server buildStamp `json:"server"`
	// Result is one of buildPairingMatch / buildPairingMismatch /
	// buildPairingUnknown.
	Result string `json:"result"`
	// ServerReachable distinguishes "server down" from "server up but
	// unstamped"; both are Unknown but need different operator action.
	ServerReachable bool   `json:"server_reachable"`
	Detail          string `json:"detail,omitempty"`
}

// compareBuildStamps classifies the CLI/server pair. Commit is the identity:
// version strings repeat across builds and a dev build may legitimately carry
// the same version as the server while differing in content.
func compareBuildStamps(cli, server buildStamp, serverReachable bool) buildPairing {
	pairing := buildPairing{CLI: cli, Server: server, ServerReachable: serverReachable}
	switch {
	case !serverReachable:
		pairing.Result = buildPairingUnknown
		pairing.Detail = "server 未连接，无法核对 CLI 与 server 构建"
	case !cli.stamped() && !server.stamped():
		pairing.Result = buildPairingUnknown
		pairing.Detail = "CLI 与 server 都缺少版本戳（构建时未注入 version/commit）"
	case !cli.stamped():
		pairing.Result = buildPairingUnknown
		pairing.Detail = "CLI 缺少版本戳（构建时未注入 version/commit），无法核对与 server 的构建"
	case !server.stamped():
		pairing.Result = buildPairingUnknown
		pairing.Detail = "server 缺少版本戳（构建时未注入 version/commit），无法核对与 CLI 的构建"
	case strings.EqualFold(cli.Commit, server.Commit):
		pairing.Result = buildPairingMatch
	default:
		pairing.Result = buildPairingMismatch
		pairing.Detail = "CLI 与 server 构建不一致；协议性错误（428/412/409）可能由此引起，请重启 server 或重装 CLI"
	}
	return pairing
}

// ok reports whether the pairing proves the two processes agree. Unknown is not
// ok: it means the check could not self-certify, which is exactly the blind
// spot that hid the config-edit 428 in the field.
func (p buildPairing) ok() bool { return p.Result == buildPairingMatch }

// summaryLine renders the pairing for `doctor` / `status` text output.
func (p buildPairing) summaryLine() string {
	label := fmt.Sprintf("cli %s / server %s", p.CLI, p.Server)
	switch p.Result {
	case buildPairingMatch:
		return fmt.Sprintf("build: ok (%s)", label)
	case buildPairingMismatch:
		return fmt.Sprintf("build: MISMATCH (%s) — %s", label, p.Detail)
	default:
		return fmt.Sprintf("build: unknown (%s) — %s", label, p.Detail)
	}
}
