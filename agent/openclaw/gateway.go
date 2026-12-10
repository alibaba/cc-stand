package openclaw

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/agent/acpsession"
)

const minimumVersion = "2026.9.2"

type gateway struct {
	bin, agentID, model string
	env                 []string
}
type gatewaySession struct {
	Key       string `json:"key"`
	CWD       string `json:"spawnedCwd"`
	Workspace string `json:"spawnedWorkspaceDir"`
}

func (s gatewaySession) checkCWD(want string) error {
	raw := strings.TrimSpace(s.CWD)
	if raw == "" {
		raw = strings.TrimSpace(s.Workspace)
	}
	if raw == "" {
		return fmt.Errorf("openclaw: Gateway session 缺少工作目录，无法安全恢复")
	}
	cwd, err := acpsession.CanonicalWorkDir(raw)
	if err != nil {
		return fmt.Errorf("openclaw: 解析 Gateway session 工作目录失败: %w", err)
	}
	if cwd != want {
		return fmt.Errorf("openclaw: Gateway session 工作目录与配置不一致")
	}
	return nil
}

func (g gateway) command(ctx context.Context, args ...string) ([]byte, error) {
	// The CLI's 15s request deadline leaves 5s for startup and pipe cleanup.
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := acpsession.CommandOutput(ctx, g.bin, g.env, args...)
	if ctx.Err() != nil {
		return nil, fmt.Errorf("openclaw: CLI 请求超时或已取消: %w", ctx.Err())
	}
	if err != nil {
		// CLI stderr can contain credentials or Gateway message payloads.
		return nil, fmt.Errorf("openclaw: CLI 请求失败，请检查 Gateway 连接与授权: %w", err)
	}
	return out, nil
}

func (g gateway) call(ctx context.Context, method string, params any, response any) error {
	data, err := json.Marshal(params)
	if err != nil {
		return err
	}
	args := []string{"gateway", "call", method, "--json", "--params", string(data), "--timeout", "15000"}
	out, err := g.command(ctx, args...)
	if err != nil {
		return fmt.Errorf("openclaw %s: %w", method, err)
	}
	if err := json.Unmarshal(out, response); err != nil {
		return fmt.Errorf("openclaw %s: CLI 未返回有效 JSON", method)
	}
	return nil
}

var versionPattern = regexp.MustCompile(`\b(20[0-9]{2})\.([0-9]+)\.([0-9]+)(-[0-9A-Za-z.-]+)?\b`)

func supportedVersion(raw string) bool {
	parts := versionPattern.FindStringSubmatch(raw)
	if len(parts) != 5 || parts[4] != "" {
		return false
	}
	for i, want := range []int{2026, 9, 2} {
		got, _ := strconv.Atoi(parts[i+1])
		if got != want {
			return got > want
		}
	}
	return true
}

func (g gateway) checkVersion(ctx context.Context) error {
	out, err := g.command(ctx, "--version")
	if err != nil {
		return err
	}
	if !supportedVersion(string(out)) {
		return fmt.Errorf("openclaw: CLI 需要 %s 或更新的正式版本", minimumVersion)
	}
	var presence []struct {
		Mode    string `json:"mode"`
		Reason  string `json:"reason"`
		Version string `json:"version"`
	}
	if err := g.call(ctx, "system-presence", map[string]any{}, &presence); err != nil {
		return err
	}
	for _, peer := range presence {
		if peer.Mode == "gateway" && peer.Reason == "self" && supportedVersion(peer.Version) {
			return nil
		}
	}
	return fmt.Errorf("openclaw: Gateway 需要 %s 或更新的正式版本", minimumVersion)
}
