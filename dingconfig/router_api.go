package dingconfig

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// APIOnly 仅用于语义匹配，不注册到 Agent 运行时。
const APIOnly = "api_only"

const (
	ProtocolOpenAI    = "openai"
	ProtocolAnthropic = "anthropic"
	ProtocolJev       = "jev"
)

func (a AgentConfig) RouterProtocol() string {
	if a.APIProtocol == "" {
		return ProtocolOpenAI
	}
	return a.APIProtocol
}

// RouterAPIKey 只在 YAML 持久化。配置响应、冲突快照和 SSE 不回传密钥。
type RouterAPIKey string

func (RouterAPIKey) MarshalJSON() ([]byte, error) { return []byte(`""`), nil }
func (RouterAPIKey) String() string               { return "[redacted]" }
func (RouterAPIKey) GoString() string             { return "[redacted]" }

// RouterOnly reports profiles that are not implicit CLI dependencies of
// regular workers. Keep an explicitly assigned CLI profile reachable.
func (c *Config) RouterOnly(name string) bool {
	if c.Agents[name].Type == APIOnly {
		return true
	}
	if name != SemanticMatcherProfile || name == c.DefaultAgentName("proxy") || name == c.DefaultAgentName("execution") || name == c.A2A.BackendAgent {
		return false
	}
	for _, sub := range c.Subscriptions {
		if sub.ProxyAgent == name || sub.ExecutionAgent == name {
			return false
		}
	}
	return true
}

func (a AgentConfig) hasRouterFields() bool {
	return a.APIKey != "" || a.BaseURL != "" || a.APIProtocol != ""
}

func (a AgentConfig) RouterEndpoint() (string, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(a.BaseURL), "/"))
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", fmt.Errorf("请填写有效的 Base URL，不含凭据、查询参数或片段")
	}
	local := strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback()
	if u.Scheme != "https" && (u.Scheme != "http" || !local) {
		return "", fmt.Errorf("请使用 HTTPS 的 Base URL，本机回环地址可使用 HTTP")
	}
	if u.Path == "" {
		u.Path = "/v1"
	}
	var suffix string
	switch a.RouterProtocol() {
	case ProtocolOpenAI:
		suffix = "/chat/completions"
	case ProtocolAnthropic:
		suffix = "/messages"
	case ProtocolJev:
		suffix = "/systemone"
	default:
		return "", fmt.Errorf("语义匹配不支持该接口协议")
	}
	if !strings.HasSuffix(u.Path, suffix) {
		for _, path := range []string{"/chat/completions", "/messages", "/systemone"} {
			if strings.HasSuffix(u.Path, path) {
				return "", fmt.Errorf("接口路径与所选协议不一致，请检查 Base URL")
			}
		}
		u.Path += suffix
	}
	return u.String(), nil
}

func (c *Config) validateAPIRouters() error {
	for name, a := range c.Agents {
		if a.Type != APIOnly {
			if a.hasRouterFields() {
				return fmt.Errorf("接口协议、Base URL 和 API Key 仅适用于「仅 API」配置")
			}
			continue
		}
		if name == DefaultProxyAgentName || name == "execution" || name == c.DefaultAgentName("proxy") || name == c.DefaultAgentName("execution") || name == c.A2A.BackendAgent {
			return fmt.Errorf("仅 API 配置只能用于语义匹配")
		}
		if _, err := a.RouterEndpoint(); err != nil {
			return err
		}
		if strings.TrimSpace(a.Model) == "" || strings.TrimSpace(string(a.APIKey)) == "" || strings.ContainsAny(string(a.APIKey), " \t\r\n") {
			return fmt.Errorf("仅 API 需要模型名称和有效的 API Key，更改 Base URL 后请重新输入密钥")
		}
		if a.PermissionMode != "" || a.WorkDir != "" || a.SystemPrompt != "" || len(a.Options) != 0 {
			return fmt.Errorf("仅 API 配置不使用 Agent 权限、工作目录、提示词或启动选项")
		}
	}
	for _, sub := range c.Subscriptions {
		if c.Agents[sub.ProxyAgent].Type == APIOnly || c.Agents[sub.ExecutionAgent].Type == APIOnly ||
			sub.Proxy.Type == APIOnly || sub.Execution.Type == APIOnly || sub.Proxy.hasRouterFields() || sub.Execution.hasRouterFields() {
			return fmt.Errorf("仅 API 配置不能用于对话的消息处理或任务执行")
		}
	}
	return nil
}
