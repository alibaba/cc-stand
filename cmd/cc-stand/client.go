package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

// The headless CLI/TUI talks to a running `cc-stand server` over the same HTTP
// API the web console uses. This keeps a single owner of the engine (the
// server process) and avoids two processes mutating the data dir concurrently.
//
// serverAddrEnv overrides server-address resolution ahead of config. It is the
// same variable deploy/install-launchd.sh uses for the listen address, so a
// client reading it targets exactly where the server listens. The L2
// model-replay harness sets it to the httptest URL so the pilot CLI can route
// to the in-process server without loading the deliberately-blocked
// hermes-proxy config (Config.Validate rejects hermes as proxy, see
// dingconfig/proxy_role.go). Unset in normal operation, so config resolution
// is unchanged.
const serverAddrEnv = "CC_STAND_ADDR"

// serverBaseAddr resolves the address every CLI command dials, ahead of
// config: CC_STAND_ADDR wins when set, then the config's server_addr, then
// :8420 to match postInternal in action.go.
func serverBaseAddr(configPath string) string {
	if addr := strings.TrimSpace(os.Getenv(serverAddrEnv)); addr != "" {
		return addr
	}
	addr := ":8420"
	if cfg, err := dingconfig.Load(configPath); err == nil && strings.TrimSpace(cfg.Runtime.ServerAddr) != "" {
		addr = cfg.Runtime.ServerAddr
	}
	return addr
}

var apiHTTPClient = &http.Client{Timeout: 30 * time.Second}

// apiRequest performs a JSON request against the running server's API and
// decodes the response into out (when non-nil). body, when non-nil, is sent as
// a JSON request payload. It understands the server's {"error": "..."}
// envelope returned on non-2xx responses, and turns a dial failure into an
// actionable hint instead of a raw syscall error.
func apiRequest(configPath, method, path string, body, out any) error {
	return apiRequestWithHeaders(configPath, method, path, body, out, nil)
}

func apiGet(configPath, path string, out any) error {
	return apiRequest(configPath, http.MethodGet, path, nil, out)
}

// apiGetWithTimeout is the health-verb bypass path: it must fail closed on a
// hung or lock-contended server instead of sitting behind the 30s control-plane
// client. Other CLI commands keep apiHTTPClient.
func apiGetWithTimeout(configPath, path string, out any, timeout time.Duration) error {
	if timeout <= 0 {
		return apiGet(configPath, path, out)
	}
	res, err := doAPIRequestWithClient(&http.Client{Timeout: timeout}, configPath, http.MethodGet, path, nil, nil)
	if err != nil {
		return err
	}
	if res.Status < 200 || res.Status >= 300 {
		return res.apiError()
	}
	if out != nil {
		if err := json.Unmarshal(res.Body, out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

func apiPost(configPath, path string, body, out any) error {
	return apiRequest(configPath, http.MethodPost, path, body, out)
}

func apiPostOwner(configPath, path string, body, out any) error {
	token := strings.TrimSpace(os.Getenv(bridge.OwnerControlTokenEnv))
	if len(token) < 32 {
		return fmt.Errorf("owner control authority is unavailable; set %s to the same secret used by the server", bridge.OwnerControlTokenEnv)
	}
	target, err := url.Parse(internalURL(serverBaseAddr(configPath), path))
	if err != nil || !isLoopbackControlURL(target) {
		return fmt.Errorf("owner control authority is restricted to the loopback cc-stand server")
	}
	return apiRequestWithHeaders(configPath, http.MethodPost, path, body, out, map[string]string{
		bridge.OwnerControlTokenHeader: token,
	})
}

func apiRequestWithHeaders(configPath, method, path string, body, out any, headers map[string]string) error {
	res, err := doAPIRequest(configPath, method, path, body, headers)
	if err != nil {
		return err
	}
	if res.Status < 200 || res.Status >= 300 {
		return res.apiError()
	}
	if out != nil {
		if err := json.Unmarshal(res.Body, out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

// apiError is a non-2xx server response. It keeps the historical
// "server error (<status>): <message>" rendering so existing string matching
// stays valid, while letting callers branch on the HTTP status for
// protocol-level failures such as a missing or stale If-Match precondition.
type apiError struct {
	Status int
	Msg    string
}

func (e apiError) Error() string {
	return fmt.Sprintf("server error (%d): %s", e.Status, e.Msg)
}

// apiResponse is the raw outcome of one control-plane request.
type apiResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

func (r apiResponse) apiError() error {
	var env struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(r.Body, &env) == nil && env.Error != "" {
		return apiError{Status: r.Status, Msg: env.Error}
	}
	return apiError{Status: r.Status, Msg: strings.TrimSpace(string(r.Body))}
}

// etag returns the response ETag without surrounding whitespace, or "".
func (r apiResponse) etag() string {
	return strings.TrimSpace(r.Header.Get("ETag"))
}

// apiRequestStatus reports the HTTP status behind err, or 0 when err is not a
// server response (transport failure, decode error, local validation).
func apiRequestStatus(err error) int {
	var ae apiError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

// apiGetWithETag fetches a resource plus its ETag so a later conditional write
// can carry If-Match. Servers that omit ETag yield an empty string.
func apiGetWithETag(configPath, path string, out any) (string, error) {
	res, err := doAPIRequest(configPath, http.MethodGet, path, nil, nil)
	if err != nil {
		return "", err
	}
	if res.Status < 200 || res.Status >= 300 {
		return "", res.apiError()
	}
	if out != nil {
		if err := json.Unmarshal(res.Body, out); err != nil {
			return "", fmt.Errorf("decode response: %w", err)
		}
	}
	return res.etag(), nil
}

// doAPIRequest performs one JSON request against the running server's API and
// returns the raw response. It understands the server's {"error": "..."}
// envelope only at the apiResponse.apiError boundary, and turns a dial failure
// into an actionable hint instead of a raw syscall error.
func doAPIRequest(configPath, method, path string, body any, headers map[string]string) (apiResponse, error) {
	return doAPIRequestWithClient(apiHTTPClient, configPath, method, path, body, headers)
}

func doAPIRequestWithClient(client *http.Client, configPath, method, path string, body any, headers map[string]string) (apiResponse, error) {
	return doAPIRequestContext(context.Background(), client, configPath, method, path, body, headers)
}

func doAPIRequestContext(ctx context.Context, client *http.Client, configPath, method, path string, body any, headers map[string]string) (apiResponse, error) {
	if client == nil {
		client = apiHTTPClient
	}
	addr := serverBaseAddr(configPath)
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return apiResponse{}, fmt.Errorf("marshal request body: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, internalURL(addr, path), reader)
	if err != nil {
		return apiResponse{}, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	capability := currentTurnCapability()
	ownerControlAllowed := isLoopbackControlURL(req.URL)
	// 活动轮次期间，界面的本人读取和写入接受同样的控制凭据。
	uiRead := method == http.MethodGet && (req.URL.Path == "/api/ui/surfaces" || req.URL.Path == "/api/ui/share") &&
		!hasImplicitProxyContext() && os.Getenv(bridge.ExecIDEnv) == ""
	if headers[bridge.HistoryExecCapabilityHeader] != "" {
		if !ownerControlAllowed || capability != "" {
			return apiResponse{}, fmt.Errorf("execution history requires a local service")
		}
	}
	if uiRead || headers[bridge.HistoryExecCapabilityHeader] != "" {
		local := *client
		local.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &local
	}
	if capability != "" {
		req.Header.Set(bridge.ProxyTurnCapabilityHeader, capability)
		req.Header.Set(bridge.ProxySubscriptionHeader, strings.TrimSpace(os.Getenv(bridge.ProxySubscriptionEnv)))
	} else if ownerControlAllowed && (isMutatingHTTPMethod(method) || uiRead) && headers[bridge.HistoryExecIDHeader] == "" {
		// Owner authority belongs to the human control process and is stripped
		// from every Agent session. Carry it on ordinary CLI control-plane calls
		// so they remain usable while a standard Proxy Turn is active.
		if token := strings.TrimSpace(os.Getenv(bridge.OwnerControlTokenEnv)); len(token) >= 32 {
			req.Header.Set(bridge.OwnerControlTokenHeader, token)
		}
	}
	for key, value := range headers {
		if strings.EqualFold(key, bridge.OwnerControlTokenHeader) && (capability != "" || !ownerControlAllowed) {
			continue
		}
		req.Header.Set(key, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		return apiResponse{}, fmt.Errorf("cannot reach cc-stand server at %s: %w\nstart it headless with: cc-stand server --no-browser", addr, err)
	}
	defer resp.Body.Close()
	data, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return apiResponse{}, fmt.Errorf("read response body: %w", readErr)
		}
		// Keep the HTTP status in the error: callers classify retryable gateway
		// failures by matching "server error (5xx)", so a body read failure must
		// not disguise a 502 as a transport error. Report the truncation instead
		// of handing back a partial payload for JSON decoding.
		return apiResponse{}, apiError{
			Status: resp.StatusCode,
			Msg:    fmt.Sprintf("reading response body: %v", readErr),
		}
	}
	return apiResponse{Status: resp.StatusCode, Header: resp.Header, Body: data}, nil
}

func isMutatingHTTPMethod(method string) bool {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func isLoopbackControlURL(target *url.URL) bool {
	if target == nil {
		return false
	}
	host := strings.TrimSpace(target.Hostname())
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
