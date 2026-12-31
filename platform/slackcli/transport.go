package slackcli

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/alibaba/cc-stand/internal/childproc"
	"golang.org/x/net/http/httpproxy"
	"golang.org/x/net/http2"
)

// One pool per daemon, shared by workspace adapters, OAuth and file transfers.
// The desktop process usually has no shell environment. Re-read System
// Settings periodically so changing network does not require restarting cc-stand.
var defaultTransport = sync.OnceValue(func() *slackTransport {
	var system func() string
	if runtime.GOOS == "darwin" {
		system = macOSProxy
	}
	return newTransport(system)
})

// SharedTransport is the daemon's proxy-aware pool, for other HTTPS connectors.
func SharedTransport() http.RoundTripper { return defaultTransport() }

// ProxyFor is the proxy for a TCP connection to host, or nil. Mail protocols
// have no HTTP client that would ask the pool.
func ProxyFor(ctx context.Context, host string) (*url.URL, error) {
	r, err := http.NewRequestWithContext(ctx, "GET", "https://"+host, nil)
	if err != nil {
		return nil, err
	}
	return defaultTransport().Proxy(r)
}

func macOSProxy() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := childproc.CommandContext(ctx, "/usr/sbin/scutil", "--proxy")
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	b, err := cmd.Output()
	if err != nil {
		return ""
	}
	return parseProxy(string(b))
}

func parseProxy(output string) string {
	settings := map[string]string{}
	for line := range strings.SplitSeq(output, "\n") {
		if k, v, ok := strings.Cut(line, " : "); ok {
			settings[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	for _, kind := range []string{"HTTPS", "HTTP", "SOCKS"} {
		host := strings.Trim(settings[kind+"Proxy"], "[]")
		port, err := strconv.ParseUint(settings[kind+"Port"], 10, 16)
		if settings[kind+"Enable"] != "1" || host == "" || err != nil || port == 0 || strings.ContainsAny(host, "/@?#% \\") || strings.Contains(host, ":") && net.ParseIP(host) == nil {
			continue
		}
		scheme := "http"
		if kind == "SOCKS" {
			scheme = "socks5"
		}
		return scheme + "://" + net.JoinHostPort(host, strconv.Itoa(int(port)))
	}
	return ""
}

func localHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || net.ParseIP(host).IsLoopback()
}

type proxyResolver struct {
	mu     sync.Mutex
	until  time.Time
	lookup func(*url.URL) (*url.URL, error)
	system func() string
	config httpproxy.Config
}

type directRequest struct{}

func (p *proxyResolver) proxy(req *http.Request) (*url.URL, error) {
	if localHost(req.URL.Hostname()) || req.Context().Value(directRequest{}) != nil {
		return nil, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lookup == nil || p.system != nil && time.Now().After(p.until) {
		cfg := p.config
		if p.system != nil {
			cfg.HTTPSProxy = p.system()
			cfg.HTTPProxy = cfg.HTTPSProxy
			p.until = time.Now().Add(20 * time.Second)
		}
		p.lookup = cfg.ProxyFunc()
	}
	return p.lookup(req.URL)
}

// Writing the body ends when the last bytes are in local buffers, and an
// upload may need long to drain them on a slow line. Large bodies have a pool
// that waits longer for the answer.
type slackTransport struct {
	*http.Transport
	uploads *http.Transport
}

const largeBody = 256 << 10

var errRefusedProxy = errors.New("local system proxy refused connection")

func newTransport(system func() string) *slackTransport {
	cfg := httpproxy.FromEnvironment()
	all := first(os.Getenv("ALL_PROXY"), os.Getenv("all_proxy"))
	cfg.HTTPSProxy = first(cfg.HTTPSProxy, cfg.HTTPProxy, all)
	cfg.HTTPProxy = first(cfg.HTTPProxy, all)
	if cfg.HTTPSProxy != "" || cfg.HTTPProxy != "" {
		system = nil
	}
	resolver := &proxyResolver{system: system, config: *cfg}
	return &slackTransport{newPool(resolver, system, 20*time.Second), newPool(resolver, system, 5*time.Minute)}
}

func newPool(resolver *proxyResolver, system func() string, answer time.Duration) *http.Transport {
	dialer := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 15 * time.Second}
	t := &http.Transport{
		Proxy: resolver.proxy,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, network, address)
			if system != nil && errors.Is(err, syscall.ECONNREFUSED) {
				host, _, _ := net.SplitHostPort(address)
				if localHost(host) {
					return nil, errRefusedProxy
				}
			}
			return conn, err
		},
		TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 45 * time.Second,
		ResponseHeaderTimeout: answer, ExpectContinueTimeout: time.Second,
		MaxIdleConns: 32, MaxIdleConnsPerHost: 8, ForceAttemptHTTP2: true,
	}
	// A fresh transport has no prior TLS protocol registrations.
	h2, err := http2.ConfigureTransports(t)
	if err != nil {
		panic(err)
	}
	h2.ReadIdleTimeout = 15 * time.Second
	h2.PingTimeout = 5 * time.Second
	h2.WriteByteTimeout = 15 * time.Second
	return t
}

// Only a refused TCP dial to an automatic local proxy proves that no bytes
// reached Slack. Never replay a timeout, an ambiguous POST or an explicit proxy.
func (t *slackTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	pool := t.Transport
	if r.ContentLength < 0 || r.ContentLength > largeBody {
		pool = t.uploads
	}
	res, err := pool.RoundTrip(r)
	if !errors.Is(err, errRefusedProxy) || localHost(r.URL.Hostname()) || r.Context().Err() != nil {
		return res, err
	}
	retry := r.Clone(context.WithValue(r.Context(), directRequest{}, true))
	if r.Body != nil && r.Body != http.NoBody {
		if r.GetBody == nil {
			return nil, err
		}
		retry.Body, err = r.GetBody()
		if err != nil {
			return nil, err
		}
	}
	return pool.RoundTrip(retry)
}
