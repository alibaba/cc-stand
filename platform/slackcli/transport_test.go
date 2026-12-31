package slackcli

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func clearProxies(t *testing.T) {
	t.Helper()
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "ALL_PROXY", "REQUEST_METHOD"} {
		t.Setenv(k, "")
		t.Setenv(strings.ToLower(k), "")
	}
}

func TestSystemAndShellProxies(t *testing.T) {
	clearProxies(t)
	settings := " HTTPSEnable : 1\n HTTPSProxy : 127.0.0.1\n HTTPSPort : 7897\n HTTPEnable : 1\n HTTPProxy : localhost\n HTTPPort : 8000\n SOCKSEnable : 1\n SOCKSProxy : ::1\n SOCKSPort : 9000"
	if parseProxy(settings) != "http://127.0.0.1:7897" || parseProxy(strings.Replace(settings, "HTTPSEnable : 1", "HTTPSEnable : 0", 1)) != "http://localhost:8000" || parseProxy(strings.ReplaceAll(settings, "Proxy : localhost", "Proxy : user@localhost")+"\n HTTPSPort : 65536") != "socks5://[::1]:9000" || parseProxy("HTTPSEnable : 0") != "" {
		t.Fatal("unexpected scutil proxy choice")
	}
	calls := 0
	system := func() string { calls++; return parseProxy(settings) }
	check := func(tr *slackTransport, host, want string) {
		t.Helper()
		u, err := tr.Proxy(httptest.NewRequest("GET", "https://"+host+"/api/auth.test", nil))
		if err != nil || u == nil && want != "" || u != nil && u.String() != want {
			t.Fatalf("unexpected proxy for %s", host)
		}
	}
	t.Setenv("no_proxy", "bypass.example")
	tr := newTransport(system)
	if tr.TLSHandshakeTimeout != 10*time.Second || tr.IdleConnTimeout <= 0 || !tr.ForceAttemptHTTP2 || tr.ResponseHeaderTimeout <= 0 {
		t.Fatal("missing transport timeouts")
	}
	for _, host := range []string{"localhost:18741", "LOCALHOST", "127.0.0.1", "127.3.2.1", "[::1]"} {
		check(tr, host, "")
	}
	if calls != 0 {
		t.Fatal("loopback requested system proxy")
	}
	check(tr, "slack.com", "http://127.0.0.1:7897")
	check(tr, "files.slack.com", "http://127.0.0.1:7897")
	check(tr, "bypass.example", "")
	for _, env := range []struct{ key, value string }{{"all_proxy", "socks5://localhost:1030"}, {"HTTP_PROXY", "http://localhost:1031"}, {"HTTPS_PROXY", "http://localhost:1032"}} {
		t.Setenv(env.key, env.value)
		explicit := newTransport(system)
		check(explicit, "slack.com", env.value)
		check(explicit, "bypass.example", "")
		check(explicit, "127.0.0.1", "")
	}
	if calls != 1 {
		t.Fatal("system proxy cache or precedence")
	}
}

func TestLargeUploadWaitsForItsAnswer(t *testing.T) {
	clearProxies(t)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(400 * time.Millisecond)
	}))
	defer slow.Close()
	tr := newTransport(nil)
	tr.ResponseHeaderTimeout = 50 * time.Millisecond
	client := http.Client{Transport: tr}
	for size, want := range map[int]bool{100: false, 1 << 20: true} {
		res, err := client.Post(slow.URL, "application/octet-stream", strings.NewReader(strings.Repeat("x", size)))
		if err == nil {
			_ = res.Body.Close()
		}
		if want != (err == nil) {
			t.Error(size, err)
		}
	}
}

func TestRefusedAutomaticProxyFallback(t *testing.T) {
	clearProxies(t)
	var requests atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || string(body) != "fixture" {
			t.Error("request body lost")
		}
		requests.Add(1)
	}))
	defer origin.Close()
	target, _ := url.Parse(origin.URL)
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	proxy, _ := url.Parse(dead.URL)
	for _, auto := range []bool{true, false} {
		if !auto {
			t.Setenv("HTTP_PROXY", dead.URL)
		}
		tr := newTransport(func() string { return dead.URL })
		dial := tr.DialContext
		tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			switch address {
			case proxy.Host:
				return dial(ctx, network, address)
			case "service.example:80":
				return dial(ctx, network, target.Host)
			default:
				return nil, errors.New("unexpected dial")
			}
		}
		client := http.Client{Transport: tr, Timeout: 3 * time.Second}
		res, err := client.Post("http://service.example/", "text/plain", strings.NewReader("fixture"))
		if res != nil {
			_ = res.Body.Close()
		}
		tr.CloseIdleConnections()
		if auto != (err == nil) || requests.Load() != 1 {
			t.Fatalf("unexpected fallback with auto=%v", auto)
		}
	}
}
