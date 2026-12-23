package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/alibaba/cc-stand/bridge"
)

type implicitProxyTurnContext struct {
	ItemID     string `json:"item_id"`
	Revision   int64  `json:"revision"`
	Capability string `json:"turn_capability"`
	Listening  bool   `json:"listening,omitempty"`
}

var implicitTurnCapability struct {
	sync.RWMutex
	value string
}

func currentTurnCapability() string {
	if capability := strings.TrimSpace(os.Getenv(bridge.ProxyTurnCapabilityEnv)); capability != "" {
		return capability
	}
	implicitTurnCapability.RLock()
	defer implicitTurnCapability.RUnlock()
	return implicitTurnCapability.value
}

func hasImplicitProxyContext() bool {
	return strings.TrimSpace(os.Getenv(bridge.ProxySubscriptionEnv)) != ""
}

func resolveImplicitProxyTurn(configPath string) (implicitProxyTurnContext, error) {
	return resolveImplicitTurnContext(configPath, "/api/internal/proxy/context")
}

func resolveImplicitTurnContext(configPath, path string) (implicitProxyTurnContext, error) {
	var resolved implicitProxyTurnContext
	ctx, cancel := context.WithTimeout(context.Background(), executionTerminalDeliveryLimit)
	defer cancel()
	if err := postInternalJSONContext(ctx, configPath, path, map[string]string{
		"proxy_subscription_id": strings.TrimSpace(os.Getenv(bridge.ProxySubscriptionEnv)),
	}, &resolved); err != nil {
		return implicitProxyTurnContext{}, err
	}
	if strings.TrimSpace(resolved.ItemID) == "" || resolved.Revision < 1 || strings.TrimSpace(resolved.Capability) == "" {
		return implicitProxyTurnContext{}, fmt.Errorf("proxy context returned an invalid item or revision")
	}
	implicitTurnCapability.Lock()
	implicitTurnCapability.value = resolved.Capability
	implicitTurnCapability.Unlock()
	return resolved, nil
}
