package bridge

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

// ProxyContextFile is a private CLI invocation snapshot. The model receives
// only its stable path; item/revision resolution remains owned by the server.
type ProxyContextFile struct {
	Version        int    `json:"version"`
	ConfigPath     string `json:"config_path"`
	ServerAddr     string `json:"server_addr"`
	SubscriptionID string `json:"proxy_subscription_id"`
	Capability     string `json:"turn_capability,omitempty"`
}

func proxyContextFilePath(stateDir string) string {
	return proxyContextFilePathForLane(stateDir, "")
}

// proxyContextFilePathForLane 是某条通道的绑定文件；每条通道各一个（见 lane.go）。
func proxyContextFilePathForLane(stateDir, lane string) string {
	return filepath.Join(stateDir, proxyContextFileName(lane))
}

func (e *Engine) writeProxyContextFile(path, subID, capability string) error {
	if path == "" {
		return nil
	}
	configPath := e.configPath
	if configPath == "" {
		configPath = dingconfig.DefaultPath()
	}
	addr, _ := e.controlAddr.Load().(string)
	if addr == "" {
		addr = ":8420"
	}
	value := ProxyContextFile{Version: 1, ConfigPath: configPath, ServerAddr: addr, SubscriptionID: subID, Capability: capability}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create proxy context directory: %w", err)
	}
	if err := agentruntime.AtomicWriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("publish proxy context file: %w", err)
	}
	return nil
}

// Called while the config authority is held. Revocation on the server is the
// security boundary even if a filesystem cleanup fails or an old CLI has
// already loaded a snapshot.
func revokeRemovedProxyContextFiles(old, next *dingconfig.Config) {
	enabled := make(map[string]bool, len(next.Subscriptions))
	for _, sub := range next.Subscriptions {
		enabled[sub.ID] = sub.IsEnabled()
	}
	for _, sub := range old.Subscriptions {
		if !enabled[sub.ID] {
			_ = os.Remove(proxyContextFilePath(ProxyWorkDir(old.Runtime.DataDir, sub.ID)))
		}
	}
}
