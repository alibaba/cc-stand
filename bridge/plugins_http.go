package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

// pluginHTTPAllowLoopbackForTest 仅用于同包单测连接 httptest.Server，生产路径始终为 false。
var pluginHTTPAllowLoopbackForTest = false

// validatePluginHTTPTarget 对 HTTP 插件声明的 endpoint 与 method 做静态安全校验。
func validatePluginHTTPTarget(baseEndpoint, actionEndpoint, method string) (string, string, error) {
	resolved, err := resolvePluginHTTPEndpoint(baseEndpoint, actionEndpoint)
	if err != nil {
		return "", "", err
	}
	m := strings.ToUpper(strings.TrimSpace(method))
	if m == "" {
		m = http.MethodPost
	}
	switch m {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return "", "", fmt.Errorf("不支持的 HTTP method %q（仅支持 GET / POST / PUT / PATCH / DELETE）", method)
	}
	return resolved, m, nil
}

func resolvePluginHTTPEndpoint(baseEndpoint, actionEndpoint string) (string, error) {
	base := strings.TrimSpace(baseEndpoint)
	act := strings.TrimSpace(actionEndpoint)
	var raw string
	switch {
	case act != "" && (strings.HasPrefix(strings.ToLower(act), "http://") || strings.HasPrefix(strings.ToLower(act), "https://")):
		raw = act
	case act != "" && strings.HasPrefix(act, "/"):
		if base == "" {
			return "", fmt.Errorf("动作使用相对路径 %q 时必须在 runtime.endpoint 中声明基础地址", act)
		}
		raw = strings.TrimRight(base, "/") + act
	case act == "" && base != "":
		raw = base
	default:
		return "", errors.New("HTTP 插件动作缺少 endpoint（请在 action.endpoint 或 runtime.endpoint 中声明）")
	}

	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
		return "", fmt.Errorf("无效的 HTTP endpoint %q（必须为 http:// 或 https:// 完整地址）", raw)
	}
	if u.User != nil {
		return "", errors.New("endpoint 不允许在 URL 中内嵌用户名或密码")
	}
	if !pluginHTTPAllowLoopbackForTest {
		if err := rejectForbiddenPluginHTTPHost(u.Hostname()); err != nil {
			return "", err
		}
	}
	return u.String(), nil
}

// rejectForbiddenPluginHTTPHost 静态拒绝回环、未指定和链路本地地址，防止插件回调本机控制面或云元数据服务。
func rejectForbiddenPluginHTTPHost(host string) error {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return errors.New("endpoint 缺少主机名")
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || h == "0.0.0.0" || h == "::" {
		return fmt.Errorf("安全策略禁止 HTTP 插件请求本机回环地址 %q", host)
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return rejectForbiddenPluginHTTPAddr(addr)
	}
	return nil
}

// alibabaCloudMetadataAddr 是阿里云的元数据地址，不在链路本地网段里，要单独拦。
var alibabaCloudMetadataAddr = netip.MustParseAddr("100.100.100.200")

// rejectForbiddenPluginHTTPAddr 拦下本机、链路本地和云元数据地址。内网网段有意放行：公司内的插件
// 多半要访问内网服务；会请求哪些地址在授权弹窗里列给本人看。
func rejectForbiddenPluginHTTPAddr(addr netip.Addr) error {
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsUnspecified() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() {
		return fmt.Errorf("安全策略禁止 HTTP 插件连接回环或链路本地地址 %s", addr.String())
	}
	if addr == alibabaCloudMetadataAddr {
		return fmt.Errorf("安全策略禁止 HTTP 插件连接云服务器元数据地址 %s", addr.String())
	}
	return nil
}

func executeHTTPPluginAction(
	ctx context.Context,
	manifest PluginManifest,
	action PluginAction,
	standID, ccID string,
	params map[string]any,
) (any, error) {
	endpoint, method, err := validatePluginHTTPTarget(manifest.Runtime.Endpoint, action.Endpoint, action.Method)
	if err != nil {
		return nil, err
	}

	timeout := boundedCLIPluginTimeout(action.TimeoutSec, manifest.Runtime.TimeoutSec, defaultCLIPluginActionTimeout)
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var body io.Reader
	reqURL := endpoint
	if method == http.MethodGet {
		if len(params) > 0 {
			u, _ := url.Parse(endpoint)
			q := u.Query()
			for k, v := range params {
				if v == nil {
					continue
				}
				switch tv := v.(type) {
				case string:
					q.Set(k, tv)
				default:
					raw, _ := json.Marshal(tv)
					q.Set(k, string(raw))
				}
			}
			u.RawQuery = q.Encode()
			reqURL = u.String()
		}
	} else {
		payload := map[string]any{
			"plugin_id": manifest.ID,
			"action_id": action.ID,
			"stand_id":  standID,
			"cc_id":     ccID,
			"params":    params,
		}
		rawBody, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("encode http plugin request: %w", err)
		}
		body = bytes.NewReader(rawBody)
	}

	req, err := http.NewRequestWithContext(reqCtx, method, reqURL, body)
	if err != nil {
		return nil, fmt.Errorf("build http plugin request: %w", err)
	}
	req.Header.Set("User-Agent", "cc-stand-plugin-http/1")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-CC-Stand-Plugin-ID", manifest.ID)
	req.Header.Set("X-CC-Stand-Action-ID", action.ID)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	dialer := &net.Dialer{Timeout: minDuration(timeout, 10*time.Second)}
	transport := &http.Transport{
		Proxy: nil, // 不走隐式代理绕过目标 IP 校验
		DialContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
			host, port, splitErr := net.SplitHostPort(addr)
			if splitErr != nil {
				return nil, splitErr
			}
			if !pluginHTTPAllowLoopbackForTest {
				if err := rejectForbiddenPluginHTTPHost(host); err != nil {
					return nil, err
				}
				ips, lookupErr := net.DefaultResolver.LookupNetIP(dctx, "ip", host)
				if lookupErr != nil {
					return nil, lookupErr
				}
				if len(ips) == 0 {
					return nil, fmt.Errorf("无法解析主机 %q", host)
				}
				for _, ip := range ips {
					if err := rejectForbiddenPluginHTTPAddr(ip); err != nil {
						return nil, err
					}
				}
				return dialer.DialContext(dctx, network, net.JoinHostPort(ips[0].String(), port))
			}
			return dialer.DialContext(dctx, network, addr)
		},
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		Timeout:   timeout,
		// 禁止自动跟随重定向，防止外部端点通过 302 把请求导向本机回环控制面。
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	var sent atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(reqCtx, &httptrace.ClientTrace{
		WroteHeaders: func() { sent.Store(true) },
	}))
	resp, err := client.Do(req)
	if err != nil {
		if !sent.Load() {
			return nil, pluginNotSentError(fmt.Sprintf("HTTP 插件动作 %s:%s 请求没有发出：%v", manifest.ID, action.ID, err))
		}
		if errors.Is(err, context.DeadlineExceeded) || reqCtx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("HTTP 插件动作 %s:%s 超时（>%s）：%w", manifest.ID, action.ID, timeout, context.DeadlineExceeded)
		}
		return nil, pluginOutcomeUnknownError(fmt.Errorf("HTTP 插件动作 %s:%s 请求失败：%w", manifest.ID, action.ID, err))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, fmt.Errorf("HTTP 插件动作 %s:%s 返回重定向（HTTP %d），安全策略不自动跟随重定向", manifest.ID, action.ID, resp.StatusCode)
	}

	rawResp, readErr := io.ReadAll(io.LimitReader(resp.Body, maxCLIPluginOutputBytes+1))
	if readErr != nil {
		if errors.Is(readErr, context.DeadlineExceeded) || reqCtx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("读取 HTTP 插件响应超时：%w", context.DeadlineExceeded)
		}
		return nil, pluginOutcomeUnknownError(fmt.Errorf("读取 HTTP 插件响应失败：%w", readErr))
	}
	if len(rawResp) > maxCLIPluginOutputBytes {
		return nil, pluginOutcomeUnknownError(fmt.Errorf("HTTP 插件动作 %s:%s 响应超过 64 KiB 上限", manifest.ID, action.ID))
	}
	trimmed := strings.TrimSpace(string(rawResp))
	if resp.StatusCode >= 400 {
		msg := truncateRunes(trimmed, 300)
		if msg == "" {
			msg = resp.Status
		}
		failure := fmt.Errorf("HTTP 插件动作 %s:%s 返回 HTTP %d：%s", manifest.ID, action.ID, resp.StatusCode, msg)
		if resp.StatusCode >= 500 {
			// 5xx 可能是网关超时或对方处理到一半出错，不能当作没有生效。
			return nil, pluginOutcomeUnknownError(failure)
		}
		return nil, failure
	}
	if trimmed == "" {
		return map[string]any{"ok": true, "action": manifest.ID + ":" + action.ID, "status_code": resp.StatusCode}, nil
	}
	var parsed any
	if json.Unmarshal(rawResp, &parsed) == nil {
		return map[string]any{
			"ok":          true,
			"action":      manifest.ID + ":" + action.ID,
			"status_code": resp.StatusCode,
			"result":      parsed,
		}, nil
	}
	return map[string]any{
		"ok":          true,
		"action":      manifest.ID + ":" + action.ID,
		"status_code": resp.StatusCode,
		"output":      trimmed,
	}, nil
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}
