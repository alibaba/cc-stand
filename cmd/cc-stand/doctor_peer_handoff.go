package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"cc-stand/dingconfig"
)

const (
	handoffCapabilitiesSchema = "handoff-capabilities/v1"
	// peerHandoffProbeTimeout bounds one `handoff capabilities --json` call.
	// The peer CLI is a Python entry point; the one measured run took 1.24s
	// (docs/verification/peer-handoff-readiness-2026-09-30.md), a single sample
	// rather than a distribution. 2s left under 2x headroom, so a slow or cold
	// peer quietly degraded doctor to unreachable and the import precheck to
	// declaration-only. 5s keeps that margin without making either path feel
	// hung; both stay cancellable through ctx.
	peerHandoffProbeTimeout = 5 * time.Second
	peerHandoffEnvBin       = "CC_STAND_PEER_HANDOFF_BIN"
	peerHandoffStdoutMax    = 64 * 1024
)

// peerHandoffIntent is one capability the peer claims it can perform.
// Omitted available decodes as false, which is the fail-closed reading.
// reason and since are null on the published envelope when the intent has
// nothing to say, and requires is an empty array when no flag is missing.
// Those shapes must decode; doctor still judges only available.
type peerHandoffIntent struct {
	Available bool     `json:"available"`
	Reason    *string  `json:"reason"`
	Requires  []string `json:"requires"`
	Since     *string  `json:"since"`
}

// peerHandoffCaps is the machine-readable envelope from
// `task-intake handoff capabilities --json`. Unknown keys, including
// identity.account, are ignored on purpose.
type peerHandoffCaps struct {
	SchemaVersion string                       `json:"schema_version"`
	Version       string                       `json:"version"`
	Intents       map[string]peerHandoffIntent `json:"intents"`
}

// peerHandoffReport is the doctor section. Blocking stays false: an
// unreachable peer must not fail the rest of doctor.
type peerHandoffReport struct {
	OK       bool     `json:"ok"`
	Status   string   `json:"status"`
	Blocking bool     `json:"blocking"`
	Binary   string   `json:"binary"`
	Version  string   `json:"peer_version,omitempty"`
	Missing  []string `json:"missing,omitempty"`
	Detail   string   `json:"detail"`
	Repair   string   `json:"repair,omitempty"`
}

// peerHandoffProber is the seam tests replace. Production calls the binary.
var peerHandoffProber = probePeerHandoffCapabilities

// selfHandoffAvailable reports whether this build provides one local
// capability. Tests replace it to simulate an older binary.
var selfHandoffAvailable = func(name string) bool {
	switch name {
	case dingconfig.SelfHandoffCapabilityStableKey:
		return handoffIDDeclaresStableKey()
	default:
		return false
	}
}

func resolvePeerHandoffBin(flagValue string) string {
	if bin := strings.TrimSpace(flagValue); bin != "" {
		return bin
	}
	if bin := strings.TrimSpace(os.Getenv(peerHandoffEnvBin)); bin != "" {
		return bin
	}
	return "task-intake"
}

func peerHandoffDoctor(ctx context.Context, bin string, subs []dingconfig.SubscriptionConfig) peerHandoffReport {
	report := peerHandoffReport{Blocking: false, Binary: bin, Status: "unreachable"}
	names, declErr := declaredHandoffCapabilities(subs)
	if declErr != nil {
		report.Status = "missing"
		report.Detail = declErr.Error()
		if strings.Contains(declErr.Error(), "requires_self") {
			report.Repair = "把本机能力写到 handoff_requires_self，不要写进对端 requires.capabilities"
		} else {
			report.Repair = "把订阅 handoff_requires.peer 改成 task-intake，能力名只用小写字母、数字和下划线"
		}
		return report
	}
	view, err := peerHandoffProber(ctx, bin)
	if err != nil {
		report.Detail = "对端不可达（" + err.Error() + "）"
		report.Repair = "确认 " + bin + " 可执行，然后运行 task-intake handoff capabilities --json"
		return report
	}
	report.Version = strings.TrimSpace(view.Version)
	if len(names) == 0 {
		report.OK = true
		report.Status = "ready"
		report.Detail = "没有订阅声明交接能力"
		return report
	}
	var missing []string
	var reasons []string
	for _, name := range names {
		intent, ok := view.Intents[name]
		if ok && intent.Available {
			continue
		}
		missing = append(missing, name)
		if ok {
			if reason := intent.reasonText(); reason != "" {
				reasons = append(reasons, name+"："+reason)
			}
		}
	}
	if len(missing) > 0 {
		report.Status = "missing"
		report.Missing = missing
		report.Detail = "能力缺失 " + strings.Join(missing, ", ")
		if len(reasons) > 0 {
			report.Detail += "（" + strings.Join(reasons, "；") + "）"
		}
		report.Repair = "升级 task-intake，直到 task-intake handoff capabilities --json 里这些 intent 的 available 为 true：" + strings.Join(missing, ", ")
		return report
	}
	report.OK = true
	report.Status = "ready"
	report.Detail = "已声明能力均可用：" + strings.Join(names, ", ")
	return report
}

func declaredHandoffCapabilities(subs []dingconfig.SubscriptionConfig) ([]string, error) {
	seen := map[string]bool{}
	var names []string
	for _, sub := range subs {
		req := sub.HandoffRequires
		if req == nil {
			continue
		}
		if err := req.Validate(); err != nil {
			id := strings.TrimSpace(sub.ID)
			if id == "" {
				id = "（未命名）"
			}
			return nil, fmt.Errorf("订阅 %s 的交接能力声明无效：%s", id, err.Error())
		}
		for _, name := range req.Capabilities {
			if seen[name] {
				continue
			}
			seen[name] = true
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}

func (intent peerHandoffIntent) reasonText() string {
	if intent.Reason == nil {
		return ""
	}
	return strings.TrimSpace(*intent.Reason)
}

func probePeerHandoffCapabilities(ctx context.Context, bin string) (peerHandoffCaps, error) {
	path, err := resolvePeerHandoffPath(bin)
	if err != nil {
		return peerHandoffCaps{}, err
	}
	cmd := exec.CommandContext(ctx, path, "handoff", "capabilities", "--json")
	cmd.WaitDelay = 200 * time.Millisecond
	stdout := &cappedBuffer{max: peerHandoffStdoutMax}
	cmd.Stdout = stdout
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			return peerHandoffCaps{}, fmt.Errorf("超过时限未返回")
		}
		return peerHandoffCaps{}, fmt.Errorf("命令失败")
	}
	if stdout.over {
		return peerHandoffCaps{}, fmt.Errorf("能力面过大")
	}
	var view peerHandoffCaps
	if err := json.Unmarshal(stdout.Bytes(), &view); err != nil {
		return peerHandoffCaps{}, fmt.Errorf("能力面不是 JSON")
	}
	if view.SchemaVersion != handoffCapabilitiesSchema {
		return peerHandoffCaps{}, fmt.Errorf("能力面 schema_version 不是 %s", handoffCapabilitiesSchema)
	}
	return view, nil
}

func resolvePeerHandoffPath(bin string) (string, error) {
	if strings.Contains(bin, string(os.PathSeparator)) {
		info, err := os.Stat(bin)
		if err != nil || info.IsDir() {
			return "", fmt.Errorf("找不到可执行文件 %s", bin)
		}
		return bin, nil
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return "", fmt.Errorf("找不到可执行文件 %s", bin)
	}
	return path, nil
}

func selfHandoffDoctor(subs []dingconfig.SubscriptionConfig) peerHandoffReport {
	report := peerHandoffReport{Blocking: false, Status: "missing"}
	names, err := declaredSelfHandoffCapabilities(subs)
	if err != nil {
		report.Detail = err.Error()
		report.Repair = "把本机能力写到 handoff_requires_self，不要写进对端 requires.capabilities"
		return report
	}
	if len(names) == 0 {
		report.OK = true
		report.Status = "ready"
		report.Detail = "没有订阅声明本机交接能力"
		return report
	}
	var missing []string
	for _, name := range names {
		if selfHandoffAvailable(name) {
			continue
		}
		missing = append(missing, name)
	}
	if len(missing) > 0 {
		report.Missing = missing
		report.Detail = "本机缺少 " + strings.Join(missing, ", ")
		report.Repair = "升级 cc-stand，直到 cc-stand handoff-id --help 出现 stable-key"
		return report
	}
	report.OK = true
	report.Status = "ready"
	report.Detail = "本机构建提供：" + strings.Join(names, ", ")
	return report
}

func declaredSelfHandoffCapabilities(subs []dingconfig.SubscriptionConfig) ([]string, error) {
	seen := map[string]bool{}
	var names []string
	for _, sub := range subs {
		if len(sub.HandoffRequiresSelf) == 0 {
			continue
		}
		if err := dingconfig.ValidateHandoffRequiresSelf(sub.HandoffRequiresSelf); err != nil {
			id := strings.TrimSpace(sub.ID)
			if id == "" {
				id = "（未命名）"
			}
			return nil, fmt.Errorf("订阅 %s 的本机能力声明无效：%s", id, err.Error())
		}
		for _, name := range sub.HandoffRequiresSelf {
			if seen[name] {
				continue
			}
			seen[name] = true
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}

func precheckImportSelf(names []string) error {
	if len(names) == 0 {
		return nil
	}
	var missing []string
	for _, name := range names {
		if !selfHandoffAvailable(name) {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("本机能力预检未通过：本机缺少 %s\n修复: 升级 cc-stand，直到 cc-stand handoff-id --help 出现 stable-key", strings.Join(missing, ", "))
}

func handoffSelfPersisted(sent, saved []string) error {
	if len(sent) == 0 {
		return nil
	}
	if strings.Join(saved, "\x00") != strings.Join(sent, "\x00") {
		return fmt.Errorf("规则面已提交，但服务端没有保存 handoff_requires_self；当前 server 不认识本机能力声明，需要升级到带该字段的 cc-stand 再导入")
	}
	return nil
}

func printSelfHandoff(report peerHandoffReport) {
	switch report.Status {
	case "ready":
		fmt.Printf("self_handoff: ok — %s\n", report.Detail)
	default:
		fmt.Printf("self_handoff: fail — %s\n", report.Detail)
		if report.Repair != "" {
			fmt.Printf("  修复: %s\n", report.Repair)
		}
	}
}

func printPeerHandoff(report peerHandoffReport) {
	switch report.Status {
	case "ready":
		fmt.Printf("peer_handoff: ok — %s\n", report.Detail)
	case "missing":
		fmt.Printf("peer_handoff: fail — %s\n", report.Detail)
		if report.Repair != "" {
			fmt.Printf("  修复: %s\n", report.Repair)
		}
	default:
		fmt.Printf("peer_handoff: unreachable — %s\n", report.Detail)
		if report.Repair != "" {
			fmt.Printf("  修复: %s\n", report.Repair)
		}
	}
}

// precheckImportHandoff runs the same probe import uses before a write.
// A missing capability refuses the import. An unreadable peer only records
// the declaration.
func precheckImportHandoff(requires *dingconfig.SubscriptionTemplateRequires, bin string) (string, error) {
	if requires == nil || len(requires.Capabilities) == 0 {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), peerHandoffProbeTimeout)
	defer cancel()
	report := peerHandoffDoctor(ctx, bin, []dingconfig.SubscriptionConfig{{
		ID:              "import",
		HandoffRequires: requires,
	}})
	switch report.Status {
	case "unreachable":
		// Carry report.Detail through: it names the reason (超过时限未返回 /
		// 命令失败 / 找不到可执行文件 / 能力面不是 JSON). Without it a timeout and a
		// broken peer print the same note, and the operator cannot tell whether
		// to wait longer or to fix the binary.
		detail := strings.TrimSpace(report.Detail)
		if detail == "" {
			detail = "对端不可达"
		}
		return detail + "，本次只记录交接能力声明，运行期由 cc-stand doctor 报告", nil
	case "missing":
		repair := report.Repair
		if repair == "" {
			repair = "升级 task-intake 后重试"
		}
		return "", fmt.Errorf("交接能力预检未通过：%s\n修复: %s", report.Detail, repair)
	default:
		return "", nil
	}
}

func handoffRequiresPersisted(sent, saved *dingconfig.SubscriptionTemplateRequires) error {
	if sent == nil {
		return nil
	}
	if saved == nil || saved.Peer != sent.Peer || strings.Join(saved.Capabilities, "\x00") != strings.Join(sent.Capabilities, "\x00") {
		return fmt.Errorf("规则面已提交，但服务端没有保存 handoff_requires；当前 server 不认识交接能力声明，需要升级到带该字段的 cc-stand 再导入")
	}
	return nil
}

type cappedBuffer struct {
	bytes.Buffer
	max  int
	over bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.max > 0 && c.Len()+len(p) > c.max {
		c.over = true
		return len(p), nil
	}
	return c.Buffer.Write(p)
}
