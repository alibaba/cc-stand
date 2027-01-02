package larkcli

import (
	"context"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/internal/childproc"
)

var systemProxy struct {
	sync.Mutex
	until time.Time
	env   []string
}

// Finder-launched apps often lack proxy environment variables. Honor explicit
// operator settings and cache the macOS fallback across history page reads.
func proxyEnvironment() []string {
	if runtime.GOOS != "darwin" {
		return nil
	}
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		if os.Getenv(key) != "" {
			return nil
		}
	}
	systemProxy.Lock()
	defer systemProxy.Unlock()
	if time.Now().After(systemProxy.until) {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		b, _ := childproc.CommandContext(ctx, "/usr/sbin/scutil", "--proxy").Output()
		systemProxy.env = parseProxy(string(b))
		systemProxy.until = time.Now().Add(15 * time.Second)
	}
	return systemProxy.env
}

func parseProxy(raw string) []string {
	fields := map[string]string{}
	var bypass []string
	for _, line := range strings.Split(raw, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), " : ")
		if !ok {
			continue
		}
		if _, err := strconv.Atoi(k); err == nil {
			bypass = append(bypass, v)
		}
		fields[k] = v
	}
	for _, kind := range []string{"HTTPS", "HTTP", "SOCKS"} {
		host, port := fields[kind+"Proxy"], fields[kind+"Port"]
		n, err := strconv.ParseUint(port, 10, 16)
		if fields[kind+"Enable"] != "1" || err != nil || n == 0 || host == "" || strings.ContainsAny(host, " /@?#\\") {
			continue
		}
		scheme := "http://"
		if kind == "SOCKS" {
			scheme = "socks5://"
		}
		env := []string{"HTTPS_PROXY=" + scheme + net.JoinHostPort(host, port)}
		if os.Getenv("NO_PROXY") == "" && os.Getenv("no_proxy") == "" && len(bypass) > 0 {
			env = append(env, "NO_PROXY="+strings.Join(bypass, ","))
		}
		return env
	}
	return nil
}
