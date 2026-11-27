package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cc-stand/dingconfig"
)

func peerReason(s string) *string { return &s }

func stubPeerProber(t *testing.T, fn func(context.Context, string) (peerHandoffCaps, error)) {
	t.Helper()
	prev := peerHandoffProber
	peerHandoffProber = fn
	t.Cleanup(func() { peerHandoffProber = prev })
}

func writeFakePeerHandoffBin(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "task-intake")
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPeerHandoffProbeReadsArgvAndDropsIdentity(t *testing.T) {
	bin := writeFakePeerHandoffBin(t, `#!/bin/sh
printf '%s\n' "$@" > "$(dirname "$0")/argv"
printf '%s\n' '{"schema_version":"handoff-capabilities/v1","version":"9.9.9","identity":{"account":"do-not-leak-account"},"contracts":["x"],"intents":{"mr_review_admit":{"available":true},"mr_review_stable_key":{"available":true},"unused_intent":{"available":false}}}'
`)
	ctx, cancel := context.WithTimeout(context.Background(), peerHandoffProbeTimeout)
	defer cancel()
	report := peerHandoffDoctor(ctx, bin, []dingconfig.SubscriptionConfig{{
		ID: "sub",
		HandoffRequires: &dingconfig.SubscriptionTemplateRequires{
			Peer:         "task-intake",
			Capabilities: []string{"mr_review_admit"},
		},
	}})
	if !report.OK || report.Status != "ready" || report.Blocking {
		t.Fatalf("report = %#v", report)
	}
	if report.Version != "9.9.9" || !strings.Contains(report.Detail, "mr_review_admit") {
		t.Fatalf("report = %#v", report)
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(bin), "argv"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "handoff\ncapabilities\n--json\n" {
		t.Fatalf("argv = %q", raw)
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "do-not-leak-account") || strings.Contains(report.Detail, "do-not-leak-account") {
		t.Fatalf("identity leaked into doctor report: %s", encoded)
	}
}

func TestPeerHandoffProbeFailureModes(t *testing.T) {
	cases := []struct {
		name string
		bin  string
		body string
		want string
	}{
		{
			name: "timeout",
			body: "#!/bin/sh\nexec sleep 30\n",
			want: "超过时限未返回",
		},
		{
			name: "nonzero",
			body: "#!/bin/sh\necho secret-stderr >&2\nexit 3\n",
			want: "命令失败",
		},
		{
			name: "bad json",
			body: "#!/bin/sh\nprintf '%s\\n' 'not-json'\n",
			want: "能力面不是 JSON",
		},
		{
			name: "wrong schema",
			body: "#!/bin/sh\nprintf '%s\\n' '{\"schema_version\":\"handoff-capabilities/v0\",\"intents\":{}}'\n",
			want: "schema_version",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin := tc.bin
			if bin == "" {
				bin = writeFakePeerHandoffBin(t, tc.body)
			}
			timeout := peerHandoffProbeTimeout
			if tc.name == "timeout" {
				timeout = 200 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			_, err := probePeerHandoffCapabilities(ctx, bin)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "secret-stderr") {
				t.Fatalf("stderr leaked: %v", err)
			}
		})
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := probePeerHandoffCapabilities(ctx, filepath.Join(t.TempDir(), "missing-task-intake"))
	if err == nil || !strings.Contains(err.Error(), "找不到可执行文件") {
		t.Fatalf("missing binary err = %v", err)
	}
}

func TestPeerHandoffDoctorStates(t *testing.T) {
	ready := peerHandoffCaps{
		SchemaVersion: handoffCapabilitiesSchema,
		Version:       "1",
		Intents: map[string]peerHandoffIntent{
			"mr_review_admit":      {Available: true},
			"mr_review_stable_key": {Available: true},
			"extra_intent":         {Available: false, Reason: peerReason("ignore me")},
		},
	}
	declared := []dingconfig.SubscriptionConfig{{
		HandoffRequires: &dingconfig.SubscriptionTemplateRequires{
			Peer:         "task-intake",
			Capabilities: []string{"mr_review_admit"},
		},
	}}

	stubPeerProber(t, func(context.Context, string) (peerHandoffCaps, error) {
		return ready, nil
	})
	none := peerHandoffDoctor(context.Background(), "task-intake", nil)
	if none.Status != "ready" || !none.OK || none.Blocking || !strings.Contains(none.Detail, "没有订阅声明") {
		t.Fatalf("empty declarations = %#v", none)
	}
	ok := peerHandoffDoctor(context.Background(), "task-intake", declared)
	if ok.Status != "ready" || !ok.OK {
		t.Fatalf("ready = %#v", ok)
	}

	stubPeerProber(t, func(context.Context, string) (peerHandoffCaps, error) {
		return peerHandoffCaps{
			SchemaVersion: handoffCapabilitiesSchema,
			Intents:       map[string]peerHandoffIntent{"mr_review_admit": {Reason: peerReason("本版本没有 MR 评审事实参数")}},
		}, nil
	})
	missing := peerHandoffDoctor(context.Background(), "task-intake", declared)
	if missing.Status != "missing" || missing.OK || missing.Blocking || len(missing.Missing) != 1 || missing.Missing[0] != "mr_review_admit" {
		t.Fatalf("omitted available = %#v", missing)
	}
	if !strings.Contains(missing.Detail, "能力缺失") || !strings.Contains(missing.Repair, "mr_review_admit") {
		t.Fatalf("repair = %#v", missing)
	}
	text := captureStdout(t, func() { printPeerHandoff(missing) })
	if !strings.Contains(text, "peer_handoff: fail") || !strings.Contains(text, "修复:") {
		t.Fatalf("text = %q", text)
	}

	stubPeerProber(t, func(context.Context, string) (peerHandoffCaps, error) {
		return peerHandoffCaps{}, os.ErrNotExist
	})
	down := peerHandoffDoctor(context.Background(), "task-intake", declared)
	if down.Status != "unreachable" || down.OK || down.Blocking || !strings.Contains(down.Detail, "对端不可达") {
		t.Fatalf("unreachable = %#v", down)
	}
	downText := captureStdout(t, func() { printPeerHandoff(down) })
	if !strings.Contains(downText, "peer_handoff: unreachable") || !strings.Contains(downText, "修复:") {
		t.Fatalf("text = %q", downText)
	}

	bad := peerHandoffDoctor(context.Background(), "task-intake", []dingconfig.SubscriptionConfig{{
		ID:              "sub_bad",
		HandoffRequires: &dingconfig.SubscriptionTemplateRequires{Peer: "other", Capabilities: []string{"mr_review_admit"}},
	}})
	if bad.Status != "missing" || !strings.Contains(bad.Detail, "sub_bad") {
		t.Fatalf("bad declaration = %#v", bad)
	}
}

func TestPeerHandoffProbeAcceptsPublishedNullsAndExtraIntents(t *testing.T) {
	body := `#!/bin/sh
printf '%s\n' '{"schema_version":"handoff-capabilities/v1","product":"task-intake","version":"0.36.2","contracts":{"work_item_admit":"v1","routing_result":"v1"},"intents":{"work_item_admit":{"available":true,"requires":[],"since":null,"reason":null},"work_item_admit_preview":{"available":true,"requires":[],"since":null,"reason":null},"mr_review_admit":{"available":false,"requires":["--mr-review-provider"],"since":"未发布","reason":"本版本没有 MR 评审事实参数"}},"identity":{"account":"do-not-leak-account"}}'
`
	bin := writeFakePeerHandoffBin(t, body)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	view, err := probePeerHandoffCapabilities(ctx, bin)
	if err != nil {
		t.Fatal(err)
	}
	if !view.Intents["work_item_admit"].Available || view.Intents["work_item_admit"].Reason != nil || view.Intents["work_item_admit"].Since != nil {
		t.Fatalf("available intent = %#v", view.Intents["work_item_admit"])
	}
	if len(view.Intents["work_item_admit"].Requires) != 0 {
		t.Fatalf("empty requires = %#v", view.Intents["work_item_admit"].Requires)
	}
	if _, ok := view.Intents["work_item_admit_preview"]; !ok {
		t.Fatal("extra intent dropped")
	}
	report := peerHandoffDoctor(ctx, bin, []dingconfig.SubscriptionConfig{{
		ID: "sub",
		HandoffRequires: &dingconfig.SubscriptionTemplateRequires{
			Peer:         "task-intake",
			Capabilities: []string{"mr_review_admit"},
		},
	}})
	if report.OK || report.Blocking || report.Status != "missing" || len(report.Missing) != 1 || report.Missing[0] != "mr_review_admit" {
		t.Fatalf("report = %#v", report)
	}
	if !strings.Contains(report.Detail, "本版本没有 MR 评审事实参数") || !strings.Contains(report.Repair, "mr_review_admit") {
		t.Fatalf("report = %#v", report)
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "do-not-leak-account") {
		t.Fatalf("identity leaked: %s", encoded)
	}
}

func TestSelfHandoffIsJudgedApartFromThePeer(t *testing.T) {
	declared := []dingconfig.SubscriptionConfig{{
		ID:                  "sub",
		HandoffRequiresSelf: []string{dingconfig.SelfHandoffCapabilityStableKey},
	}}
	ok := selfHandoffDoctor(declared)
	if !ok.OK || ok.Status != "ready" || ok.Blocking || !strings.Contains(ok.Detail, dingconfig.SelfHandoffCapabilityStableKey) {
		t.Fatalf("ready = %#v", ok)
	}
	text := captureStdout(t, func() { printSelfHandoff(ok) })
	if !strings.Contains(text, "self_handoff: ok") {
		t.Fatalf("text = %q", text)
	}

	prev := selfHandoffAvailable
	selfHandoffAvailable = func(string) bool { return false }
	t.Cleanup(func() { selfHandoffAvailable = prev })
	missing := selfHandoffDoctor(declared)
	if missing.OK || missing.Blocking || missing.Status != "missing" || len(missing.Missing) != 1 {
		t.Fatalf("missing = %#v", missing)
	}
	if !strings.Contains(missing.Repair, "handoff-id --help") {
		t.Fatalf("repair = %q", missing.Repair)
	}

	stubPeerProber(t, func(context.Context, string) (peerHandoffCaps, error) {
		t.Fatal("a self capability in the peer list must not be sent to task-intake")
		return peerHandoffCaps{}, nil
	})
	peer := peerHandoffDoctor(context.Background(), "task-intake", []dingconfig.SubscriptionConfig{{
		ID: "sub",
		HandoffRequires: &dingconfig.SubscriptionTemplateRequires{
			Peer:         "task-intake",
			Capabilities: []string{dingconfig.SelfHandoffCapabilityStableKey},
		},
	}})
	if peer.Status != "missing" || peer.Blocking || !strings.Contains(peer.Detail, "本机能力") || !strings.Contains(peer.Repair, "requires_self") {
		t.Fatalf("peer list = %#v", peer)
	}
}

func TestResolvePeerHandoffBinPrefersFlag(t *testing.T) {
	t.Setenv(peerHandoffEnvBin, "/from/env")
	if got := resolvePeerHandoffBin("/from/flag"); got != "/from/flag" {
		t.Fatalf("flag = %s", got)
	}
	if got := resolvePeerHandoffBin("  "); got != "/from/env" {
		t.Fatalf("env = %s", got)
	}
	t.Setenv(peerHandoffEnvBin, "")
	if got := resolvePeerHandoffBin(""); got != "task-intake" {
		t.Fatalf("default = %s", got)
	}
}

// measuredPeerProbeCost is the one real timing we have for
// `task-intake handoff capabilities --json`
// (docs/verification/peer-handoff-readiness-2026-09-30.md). It is a single
// sample, not a distribution, so the guard below asks for headroom rather than
// an exact budget.
const measuredPeerProbeCost = 1240 * time.Millisecond

func TestPeerHandoffProbeTimeoutKeepsHeadroom(t *testing.T) {
	// Below roughly 4x the measured cost a cold or slow peer crosses the
	// deadline: doctor degrades to unreachable and the import precheck degrades
	// to declaration-only, both silently.
	if peerHandoffProbeTimeout < 4*measuredPeerProbeCost {
		t.Fatalf("peerHandoffProbeTimeout = %s, want at least %s (4x the measured %s)",
			peerHandoffProbeTimeout, 4*measuredPeerProbeCost, measuredPeerProbeCost)
	}
}

func TestPrecheckImportHandoffNamesUnreachableReason(t *testing.T) {
	requires := &dingconfig.SubscriptionTemplateRequires{
		Peer:         dingconfig.SubscriptionTemplatePeerHandoffTarget,
		Capabilities: []string{"mr_review_admit"},
	}
	// probePeerHandoffCapabilities already maps a deadline to 超过时限未返回 and a
	// non-zero exit to 命令失败 (TestPeerHandoffProbeFailureModes). The note has to
	// keep that difference: without it the operator cannot tell whether to wait
	// longer or to go fix the peer binary.
	var notes []string
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{name: "timeout", err: errors.New("超过时限未返回"), want: "超过时限未返回"},
		{name: "nonzero", err: errors.New("命令失败"), want: "命令失败"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubPeerProber(t, func(context.Context, string) (peerHandoffCaps, error) {
				return peerHandoffCaps{}, tc.err
			})
			note, err := precheckImportHandoff(requires, "task-intake")
			if err != nil {
				t.Fatalf("unreachable must not refuse the import: %v", err)
			}
			if !strings.Contains(note, tc.want) {
				t.Fatalf("note = %q, want it to name %q", note, tc.want)
			}
			if !strings.Contains(note, "只记录交接能力声明") {
				t.Fatalf("note lost the declaration-only wording: %q", note)
			}
			notes = append(notes, note)
		})
	}
	if len(notes) == 2 && notes[0] == notes[1] {
		t.Fatalf("timeout and command failure produced the same note: %q", notes[0])
	}
}
