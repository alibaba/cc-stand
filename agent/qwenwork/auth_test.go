//go:build !windows

package qwenwork

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var testIdentity = identity{User: "synthetic-user", Org: "synthetic-org", Team: "synthetic-team"}

func testToken(tag string, expires int64) string {
	b, _ := json.Marshal(map[string]any{"exp": expires, "tag": tag})
	return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(b) + ".synthetic"
}
func authFixture(t *testing.T, expires time.Duration) (*AuthManager, credential) {
	t.Helper()
	m := NewAuthManager(filepath.Join(t.TempDir(), "account"))
	if err := privateDir(m.dir); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1800000000, 0)
	m.now = func() time.Time { return now }
	c := credential{Version: 1, Access: testToken("initial", now.Add(expires).Unix()), Refresh: "synthetic-refresh", Expires: now.Add(expires).Unix(), Identity: testIdentity}
	if err := m.save(c); err != nil {
		t.Fatal(err)
	}
	return m, c
}
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
func accountJSON(id identity) map[string]any {
	return map[string]any{"data": map[string]any{"user": map[string]any{"id": id.User, "isBiz": true, "orgId": id.Org, "teamId": id.Team}}}
}

func TestRefreshRotatesOnceAcrossManagersAndProcesses(t *testing.T) {
	m, old := authFixture(t, time.Minute)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/deviceToken/refresh":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["refresh_token"] != old.Refresh || body["team_id"] != testIdentity.Team || body["target"] != "biz" {
				w.WriteHeader(400)
				return
			}
			calls.Add(1)
			writeJSON(w, map[string]any{"device_token": testToken("next", m.now().Add(7*24*time.Hour).Unix()), "refresh_token": "synthetic-next-refresh", "expires_in": 604800})
		case "/api/v1/adapter/user/account-context":
			writeJSON(w, accountJSON(testIdentity))
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			manager := NewAuthManager(m.dir)
			manager.now = m.now
			manager.baseURL = server.URL
			_, err := manager.AccessToken(t.Context())
			errs <- err
		}()
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestAuthSubprocess$", "--", "qwen-auth-helper")
			cmd.Env = append(os.Environ(), "QW_TEST_DIR="+m.dir, "QW_TEST_ENDPOINT="+server.URL)
			if output, err := cmd.CombinedOutput(); err != nil {
				errs <- fmt.Errorf("auth subprocess: %w (%s)", err, output)
			} else {
				errs <- nil
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("refresh calls=%d; want one shared rotation", calls.Load())
	}
	next, err := m.read()
	if err != nil {
		t.Fatal(err)
	}
	if next.Refresh == old.Refresh || next.Access == old.Access || next.Refreshing || next.Identity != old.Identity {
		t.Fatal("rotated pair or identity was not preserved")
	}
	status, err := m.Status(t.Context())
	if err != nil || !status.LoggedIn || status.LoginRequired {
		t.Fatalf("status=%+v err=%v", status, err)
	}
	b, _ := json.Marshal(status)
	if strings.Contains(string(b), next.Refresh) || strings.Contains(string(b), next.Access) || strings.Contains(string(b), testIdentity.User) {
		t.Fatal("status exposes credentials or user ID")
	}
}

func TestAuthSubprocess(t *testing.T) {
	if !strings.Contains(strings.Join(os.Args, " "), "qwen-auth-helper") {
		return
	}
	m := NewAuthManager(os.Getenv("QW_TEST_DIR"))
	m.baseURL = os.Getenv("QW_TEST_ENDPOINT")
	m.now = func() time.Time { return time.Unix(1800000000, 0) }
	if _, err := m.AccessToken(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshFailureRequiresLoginWithoutReplayingRequest(t *testing.T) {
	for _, fault := range []string{"unauthorized", "identity_changed", "missing_pair", "bad_expiry"} {
		t.Run(fault, func(t *testing.T) {
			m, _ := authFixture(t, time.Minute)
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "refresh") {
					calls.Add(1)
					if fault == "unauthorized" {
						w.WriteHeader(401)
						fmt.Fprint(w, "synthetic-refresh secret must stay private")
						return
					}
					response := map[string]any{"device_token": testToken("rotated", m.now().Add(7*24*time.Hour).Unix()), "refresh_token": "synthetic-rotated", "expires_in": 604800}
					if fault == "missing_pair" {
						delete(response, "refresh_token")
					}
					if fault == "bad_expiry" {
						response["expires_at"] = m.now().Add(-time.Hour).Unix()
					}
					writeJSON(w, response)
					return
				}
				id := testIdentity
				if fault == "identity_changed" {
					id.Org = "another-org"
				}
				writeJSON(w, accountJSON(id))
			}))
			defer server.Close()
			m.baseURL = server.URL
			if _, err := m.AccessToken(t.Context()); err == nil || strings.Contains(err.Error(), "synthetic-refresh") || strings.Contains(err.Error(), "synthetic-rotated") {
				t.Fatalf("unsafe or missing error: %v", err)
			}
			if _, err := m.AccessToken(t.Context()); !errors.Is(err, ErrLoginRequired) {
				t.Fatalf("uncertain rotation reused: %v", err)
			}
			if calls.Load() != 1 {
				t.Fatal("refresh request was replayed")
			}
			status, err := m.Status(t.Context())
			if err != nil || !status.LoginRequired || status.LoggedIn {
				t.Fatalf("status=%+v err=%v", status, err)
			}
		})
	}
}

func TestLoginValidatesPKCEAndSwitchesGroup(t *testing.T) {
	for _, fault := range []string{"success", "pkce", "multiple_groups"} {
		t.Run(fault, func(t *testing.T) {
			m := NewAuthManager(filepath.Join(t.TempDir(), "account"))
			now := time.Now()
			m.now = func() time.Time { return now }
			var nonce, challenge string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/deviceToken/poll":
					if r.URL.Query().Get("nonce") != nonce || r.URL.Query().Get("verifier") == "" {
						t.Error("poll binding absent")
					}
					bound := challenge
					if fault == "pkce" {
						bound = "wrong"
					}
					writeJSON(w, map[string]any{"token": testToken("personal", now.Add(7*24*time.Hour).Unix()), "refresh_token": "synthetic-refresh", "expires_in": 604800, "nonce": nonce, "code_challenge": bound, "code_challenge_method": "S256"})
				case "/api/v1/adapter/user/account-context":
					if strings.Contains(r.Header.Get("Authorization"), testToken("group", now.Add(7*24*time.Hour).Unix())) {
						writeJSON(w, accountJSON(testIdentity))
					} else {
						writeJSON(w, map[string]any{"user": map[string]any{"is_biz": false}})
					}
				case "/api/v1/adapter/auth/identities":
					item := map[string]any{"status": "active", "org_id": testIdentity.Org, "team_id": testIdentity.Team}
					items := []any{item}
					if fault == "multiple_groups" {
						items = append(items, map[string]any{"status": "active", "org_id": "other", "team_id": "other"})
					}
					writeJSON(w, map[string]any{"identities": items})
				case "/api/v1/adapter/auth/switch":
					writeJSON(w, map[string]any{"access_token": testToken("group", now.Add(7*24*time.Hour).Unix())})
				default:
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			m.baseURL = server.URL
			status, err := m.Login(t.Context(), "", func(raw string) error {
				u, e := url.Parse(raw)
				if e != nil {
					return e
				}
				callback, e := url.Parse(u.Query().Get("oauth_callback"))
				if e != nil {
					return e
				}
				nonce = callback.Query().Get("nonce")
				challenge = callback.Query().Get("challenge")
				return nil
			})
			if fault == "success" {
				if err != nil || !status.LoggedIn || !status.Group {
					t.Fatalf("login=%+v err=%v", status, err)
				}
			} else {
				if err == nil {
					t.Fatal("invalid binding/group accepted")
				}
				if _, err := os.Stat(m.path()); !os.IsNotExist(err) {
					t.Fatal("failed login saved credentials")
				}
			}
		})
	}
}

func TestCredentialStoreRejectsPermissionsSymlinksAndCancelledLock(t *testing.T) {
	m, _ := authFixture(t, time.Hour)
	if err := os.Chmod(m.path(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.AccessToken(t.Context()); err == nil {
		t.Fatal("world-readable credential accepted")
	}
	_ = os.Chmod(m.path(), 0o600)
	real := m.path() + ".real"
	_ = os.Rename(m.path(), real)
	_ = os.Symlink(real, m.path())
	if _, err := m.AccessToken(t.Context()); err == nil {
		t.Fatal("symlink credential accepted")
	}
	_ = os.Remove(m.path())
	_ = os.Rename(real, m.path())
	unlock, err := m.lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.AccessToken(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("lock cancellation=%v", err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := m.AccessToken(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("contended lock deadline=%v", err)
	}
	other := NewAuthManager(filepath.Join(t.TempDir(), "absent"))
	status, err := other.Status(t.Context())
	if err != nil || !status.LoginRequired {
		t.Fatalf("absent status=%+v err=%v", status, err)
	}
	if _, err := os.Stat(other.dir); !os.IsNotExist(err) {
		t.Fatal("read-only status created auth directory")
	}
}

func TestHTTPRedirectAndTransportErrorsDoNotExposeSecrets(t *testing.T) {
	m, _ := authFixture(t, time.Minute)
	var reached atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached.Add(1) }))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, 302) }))
	defer server.Close()
	m.baseURL = server.URL
	if _, err := m.AccessToken(t.Context()); err == nil {
		t.Fatal("redirect accepted")
	}
	if reached.Load() != 0 {
		t.Fatal("credential request followed redirect")
	}
	m.http.Transport = errorTransport{}
	_, _, err := m.request(t.Context(), "GET", "/poll?verifier=synthetic-private-verifier", "", nil)
	if err == nil || strings.Contains(err.Error(), "synthetic-private") {
		t.Fatalf("unsafe transport error: %v", err)
	}
}

type errorTransport struct{}

func (errorTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("synthetic-private transport error")
}
