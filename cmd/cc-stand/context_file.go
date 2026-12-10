package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/alibaba/cc-stand/bridge"
)

// prepareContextFile runs once, before CLI dispatch. Every request in this
// invocation uses the same captured values; a server rejection never rereads
// the file to acquire a newer turn's capability.
func prepareContextFile(args []string) ([]string, error) {
	path := ""
	if len(args) > 0 && args[0] == "--context-file" {
		if len(args) < 3 || strings.TrimSpace(args[1]) == "" {
			return nil, fmt.Errorf("用法：cc-stand --context-file <路径> <命令>")
		}
		path, args = args[1], args[2:]
	} else if len(args) > 0 && strings.HasPrefix(args[0], "--context-file=") {
		path, args = strings.TrimPrefix(args[0], "--context-file="), args[1:]
		if path == "" || len(args) == 0 {
			return nil, fmt.Errorf("用法：cc-stand --context-file <路径> <命令>")
		}
	}
	if path == "" {
		return args, nil
	}
	subID := strings.TrimSpace(os.Getenv(bridge.ProxySubscriptionEnv))
	capability := strings.TrimSpace(os.Getenv(bridge.ProxyTurnCapabilityEnv))
	if subID != "" || capability != "" {
		if subID == "" || capability == "" {
			return nil, fmt.Errorf("Proxy 环境绑定不完整，不能回退到 context-file")
		}
		return args, nil // complete environment always wins, including an expired one
	}
	if strings.TrimSpace(os.Getenv("CC_STAND_EXEC_ID")) != "" {
		return nil, fmt.Errorf("Execution 不能使用 Proxy context-file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("读取 context-file 失败: %w", err)
	}
	defer f.Close()
	var snapshot bridge.ProxyContextFile
	decoder := json.NewDecoder(io.LimitReader(f, 64*1024))
	if err := decoder.Decode(&snapshot); err != nil {
		return nil, fmt.Errorf("context-file 内容无效")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("context-file 内容无效")
	}
	if snapshot.Version != 1 || strings.TrimSpace(snapshot.SubscriptionID) == "" || strings.TrimSpace(snapshot.ConfigPath) == "" || strings.TrimSpace(snapshot.ServerAddr) == "" {
		return nil, fmt.Errorf("context-file 缺少订阅或连接信息")
	}
	if strings.TrimSpace(snapshot.Capability) == "" {
		return nil, fmt.Errorf("该订阅当前没有活动的 Proxy 轮次")
	}
	env := map[string]string{
		"CC_STAND_CONFIG": snapshot.ConfigPath, serverAddrEnv: snapshot.ServerAddr,
		bridge.ProxySubscriptionEnv: snapshot.SubscriptionID, bridge.ProxyTurnCapabilityEnv: snapshot.Capability,
	}
	// Validate every value before installing any part of the captured binding.
	// Errors name fields without disclosing their capability or other contents.
	for key, value := range env {
		if strings.ContainsRune(value, 0) {
			return nil, fmt.Errorf("应用 context-file 失败: %s 含无效的空字符", key)
		}
	}
	for key, value := range env {
		if err := os.Setenv(key, value); err != nil {
			return nil, fmt.Errorf("应用 context-file 失败: %s: %w", key, err)
		}
	}
	return args, nil
}
