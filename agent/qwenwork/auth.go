// Package qwenwork connects the CN QwenWork device identity to the native CLI.
package qwenwork

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

const gateway = "https://gateway.qwenwork.cn"
const clientID = "e883ade2-e6e3-4d6d-adf7-f92ceff5fdcb"
const refreshAhead = 5 * time.Minute

var ErrLoginRequired = errors.New("千问办公凭据不可用，请运行 cc-stand qwenwork login")
var errNotBiz = errors.New("未确认千问办公集团身份")

type identity struct {
	User string `json:"user"`
	Org  string `json:"org"`
	Team string `json:"team"`
}

type credential struct {
	Version  int      `json:"version"`
	Access   string   `json:"access_token"`
	Refresh  string   `json:"refresh_token"`
	Expires  int64    `json:"expires_at"`
	Identity identity `json:"identity"`
	// Persist intent before a rotating request. An uncertain response must not
	// be retried with a possibly consumed refresh token after process restart.
	Refreshing bool `json:"refreshing,omitempty"`
}

// AuthStatus intentionally omits both credentials and principal identifiers.
type AuthStatus struct {
	LoggedIn         bool      `json:"logged_in"`
	Group            bool      `json:"group"`
	ExpiresAt        time.Time `json:"expires_at,omitempty"`
	RefreshAvailable bool      `json:"refresh_available"`
	LoginRequired    bool      `json:"login_required"`
	TokenExpired     bool      `json:"token_expired"`
}

// AuthManager is stateless between calls; the file lock is the single owner of
// each account's read/refresh/write transaction, including across processes.
type AuthManager struct {
	dir     string
	baseURL string
	http    *http.Client
	now     func() time.Time
}

func NewAuthManager(dir string) *AuthManager {
	return &AuthManager{dir: expandPath(dir), baseURL: gateway, now: time.Now,
		http: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (m *AuthManager) path() string { return filepath.Join(m.dir, "credentials.json") }

func (m *AuthManager) read() (credential, error) {
	var c credential
	f, err := openPrivateFile(m.path(), false)
	if errors.Is(err, os.ErrNotExist) {
		return c, ErrLoginRequired
	}
	if err != nil {
		return c, err
	}
	defer f.Close()
	d := json.NewDecoder(io.LimitReader(f, 256*1024))
	d.DisallowUnknownFields()
	if d.Decode(&c) != nil || c.Version != 1 || c.Access == "" || c.Refresh == "" || c.Expires <= 0 || c.Identity.User == "" || c.Identity.Org == "" || c.Identity.Team == "" {
		return credential{}, ErrLoginRequired
	}
	return c, nil
}

func (m *AuthManager) save(c credential) error {
	data, err := json.Marshal(c)
	if err != nil {
		return errors.New("千问办公凭据编码失败")
	}
	if err := agentruntime.AtomicWriteFile(m.path(), data, 0o600); err != nil {
		return errors.New("千问办公凭据保存失败；请检查私有目录后重新登录")
	}
	return syncPrivateDir(m.dir)
}

func statusOf(c credential, now time.Time) AuthStatus {
	return AuthStatus{LoggedIn: !c.Refreshing, Group: true, ExpiresAt: time.Unix(c.Expires, 0).UTC(), RefreshAvailable: !c.Refreshing && c.Refresh != "", LoginRequired: c.Refreshing, TokenExpired: c.Expires <= now.Unix()}
}

func (m *AuthManager) Status(ctx context.Context) (AuthStatus, error) {
	if _, err := os.Lstat(m.dir); errors.Is(err, os.ErrNotExist) {
		return AuthStatus{LoginRequired: true}, nil
	}
	unlock, err := m.lock(ctx)
	if err != nil {
		return AuthStatus{}, err
	}
	defer unlock()
	c, err := m.read()
	if errors.Is(err, ErrLoginRequired) {
		return AuthStatus{LoginRequired: true}, nil
	}
	if err != nil {
		return AuthStatus{}, err
	}
	return statusOf(c, m.now()), nil
}

func (m *AuthManager) Logout(ctx context.Context) error {
	unlock, err := m.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := openAndClosePrivate(m.path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Remove(m.path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("千问办公凭据删除失败")
	}
	return syncPrivateDir(m.dir)
}

func (m *AuthManager) AccessToken(ctx context.Context) (string, error) {
	c, err := m.ensure(ctx, false)
	return c.Access, err
}

func (m *AuthManager) Refresh(ctx context.Context) (AuthStatus, error) {
	c, err := m.ensure(ctx, true)
	if err != nil {
		return AuthStatus{}, err
	}
	return statusOf(c, m.now()), nil
}

func (m *AuthManager) ensure(ctx context.Context, force bool) (credential, error) {
	unlock, err := m.lock(ctx)
	if err != nil {
		return credential{}, err
	}
	defer unlock()
	c, err := m.read()
	if err != nil {
		return credential{}, err
	}
	if c.Refreshing {
		return credential{}, ErrLoginRequired
	}
	if !force && time.Unix(c.Expires, 0).After(m.now().Add(refreshAhead)) {
		return c, nil
	}
	c.Refreshing = true
	if err := m.save(c); err != nil {
		return credential{}, err
	}
	data, _, err := m.request(ctx, "POST", "/api/v1/deviceToken/refresh", "", map[string]any{"refresh_token": c.Refresh, "target": "biz", "team_id": c.Identity.Team})
	if err != nil {
		return credential{}, fmt.Errorf("千问办公续签失败（结果可能不明确，需要重新登录）: %w", err)
	}
	next, err := parseCredential(data, m.now(), "device_token")
	if err != nil {
		return credential{}, err
	}
	next.Identity, err = m.account(ctx, next.Access)
	if err != nil {
		return credential{}, err
	}
	if next.Identity != c.Identity {
		return credential{}, errors.New("千问办公刷新身份发生变化，已停止使用，请重新登录")
	}
	if err := m.save(next); err != nil {
		return credential{}, err
	}
	return next, nil
}

func parseCredential(data map[string]any, now time.Time, accessKey string) (credential, error) {
	c := credential{Version: 1, Access: field(data, accessKey), Refresh: field(data, "refresh_token")}
	c.Expires = expiry(data, c.Access, now)
	if c.Access == "" || c.Refresh == "" || c.Expires <= now.Add(refreshAhead).Unix() {
		return credential{}, errors.New("千问办公认证响应缺少有效凭据，请重新登录")
	}
	return c, nil
}

func expiry(data map[string]any, token string, now time.Time) int64 {
	var expires int64
	if raw := field(data, "expires_at"); raw != "" {
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			expires = t.Unix()
		} else {
			n, _ := strconv.ParseInt(raw, 10, 64)
			if n > 1e12 {
				n /= 1000
			}
			expires = n
		}
	}
	// JWT metadata is only an expiry upper bound; identity is verified remotely.
	parts := strings.Split(token, ".")
	if len(parts) == 3 {
		if b, err := base64.RawURLEncoding.DecodeString(parts[1]); err == nil {
			var claims struct {
				Exp int64 `json:"exp"`
			}
			if json.Unmarshal(b, &claims) == nil && claims.Exp > 0 && (expires == 0 || claims.Exp < expires) {
				expires = claims.Exp
			}
		}
	}
	if expires == 0 {
		seconds, _ := strconv.ParseInt(field(data, "expires_in"), 10, 64)
		if seconds > 0 {
			expires = now.Unix() + seconds
		}
	}
	return expires
}

func (m *AuthManager) Login(ctx context.Context, teamID string, showURL func(string) error) (AuthStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	verifier, err := randomURLString(64)
	if err != nil {
		return AuthStatus{}, err
	}
	nonce, err := randomUUID()
	if err != nil {
		return AuthStatus{}, err
	}
	machine, err := randomUUID()
	if err != nil {
		return AuthStatus{}, err
	}
	hash := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(hash[:])
	params := url.Values{"challenge": {challenge}, "challenge_method": {"S256"}, "nonce": {nonce}, "machine_id": {machine}, "client_id": {clientID}, "redirect_uri": {"qwenwork-cn://"}}
	callback := m.baseURL + "/device/selectAccounts?" + params.Encode()
	loginURL := m.baseURL + "/users/sign-in?" + url.Values{"biz_variant": {"qoderwork"}, "oauth_callback": {callback}}.Encode()
	if err := showURL(loginURL); err != nil {
		return AuthStatus{}, errors.New("千问办公登录页面未打开")
	}
	poll := "/api/v1/deviceToken/poll?" + url.Values{"nonce": {nonce}, "verifier": {verifier}, "challenge_method": {"S256"}}.Encode()
	for {
		data, status, err := m.request(ctx, "GET", poll, "", nil)
		if err != nil && status != http.StatusNotFound {
			return AuthStatus{}, err
		}
		if status == http.StatusOK && field(data, "token") != "" {
			if field(data, "nonce") != nonce || field(data, "code_challenge") != challenge || field(data, "code_challenge_method") != "S256" {
				return AuthStatus{}, errors.New("千问办公登录 PKCE 绑定不匹配")
			}
			c, err := parseCredential(data, m.now(), "token")
			if err != nil {
				return AuthStatus{}, err
			}
			c.Access, c.Identity, err = m.selectGroup(ctx, c.Access, teamID)
			if err != nil {
				return AuthStatus{}, err
			}
			// A group switch can return a different access JWT with an earlier expiry.
			if e := expiry(map[string]any{}, c.Access, m.now()); e > 0 && e < c.Expires {
				c.Expires = e
			}
			unlock, err := m.lock(ctx)
			if err != nil {
				return AuthStatus{}, err
			}
			defer unlock()
			if err := m.save(c); err != nil {
				return AuthStatus{}, err
			}
			return statusOf(c, m.now()), nil
		}
		if err := waitContext(ctx, time.Second); err != nil {
			return AuthStatus{}, err
		}
	}
}

func randomURLString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", errors.New("千问办公 PKCE 随机数生成失败")
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func randomUUID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", errors.New("千问办公 PKCE 随机数生成失败")
	}
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	s := hex.EncodeToString(b)
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:], nil
}

func (m *AuthManager) selectGroup(ctx context.Context, token, team string) (string, identity, error) {
	id, err := m.account(ctx, token)
	if err == nil && (team == "" || id.Team == team) {
		return token, id, nil
	}
	if err != nil && !errors.Is(err, errNotBiz) {
		return "", identity{}, err
	}
	data, _, err := m.request(ctx, "GET", "/api/v1/adapter/auth/identities", token, nil)
	if err != nil {
		return "", identity{}, err
	}
	items, _ := data["identities"].([]any)
	var candidates []map[string]any
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if ok && field(item, "status") == "active" && field(item, "org_id") != "" && field(item, "team_id") != "" && (team == "" || field(item, "team_id") == team) {
			candidates = append(candidates, item)
		}
	}
	if len(candidates) != 1 {
		return "", identity{}, errors.New("千问办公集团身份不唯一或不存在，请用 login --team-id 指定集团")
	}
	chosen := candidates[0]
	data, _, err = m.request(ctx, "POST", "/api/v1/adapter/auth/switch", token, map[string]any{"target": "biz", "team_id": field(chosen, "team_id")})
	if err != nil {
		return "", identity{}, err
	}
	next := field(data, "access_token", "token")
	if next == "" {
		return "", identity{}, errors.New("千问办公集团切换没有返回凭据")
	}
	id, err = m.account(ctx, next)
	if err != nil {
		return "", identity{}, err
	}
	if id.Org != field(chosen, "org_id") || id.Team != field(chosen, "team_id") {
		return "", identity{}, errors.New("千问办公集团切换身份不匹配")
	}
	return next, id, nil
}

func (m *AuthManager) account(ctx context.Context, token string) (identity, error) {
	data, _, err := m.request(ctx, "GET", "/api/v1/adapter/user/account-context?include=user,plan,quota,page,data_sharing", token, nil)
	if err != nil {
		return identity{}, err
	}
	merged := make(map[string]any, len(data))
	for k, v := range data {
		merged[k] = v
	}
	if user, ok := data["user"].(map[string]any); ok {
		for k, v := range user {
			merged[k] = v
		}
	}
	org, _ := merged["organization"].(map[string]any)
	biz, _ := merged["is_biz"].(bool)
	if b, ok := merged["isBiz"].(bool); ok {
		biz = b
	}
	id := identity{User: field(merged, "id", "user_id", "uid"), Org: field(merged, "orgId", "organization_id", "organizationId"), Team: field(merged, "team_id", "teamId")}
	if id.Org == "" {
		id.Org = field(org, "org_id", "orgId", "id")
	}
	if id.Team == "" {
		id.Team = field(org, "team_id", "teamId")
	}
	if !biz || id.User == "" || id.Org == "" || id.Team == "" {
		return identity{}, errNotBiz
	}
	return id, nil
}

func field(data map[string]any, keys ...string) string {
	for _, k := range keys {
		switch v := data[k].(type) {
		case string:
			if v != "" {
				return v
			}
		case json.Number:
			return v.String()
		}
	}
	return ""
}

func (m *AuthManager) request(ctx context.Context, method, path, token string, body any) (map[string]any, int, error) {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, 0, errors.New("千问办公请求编码失败")
		}
		reader = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, m.baseURL+path, reader)
	if err != nil {
		return nil, 0, errors.New("千问办公请求创建失败")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := m.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		return nil, 0, errors.New("千问办公网络请求失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("千问办公认证接口 HTTP %d", resp.StatusCode)
	}
	var data map[string]any
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 1024*1024))
	decoder.UseNumber()
	if decoder.Decode(&data) != nil || data == nil {
		return nil, resp.StatusCode, errors.New("千问办公认证接口响应格式无效")
	}
	if inner, ok := data["data"].(map[string]any); ok {
		data = inner
	}
	return data, resp.StatusCode, nil
}

func waitContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func expandPath(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(path, "~"), "/"))
		}
	}
	return path
}
