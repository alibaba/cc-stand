package bridge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// 云桌面流网关只有收到 X-Accel-Buffering: no 才透传流式响应；响应头也必须在连接建立时就发出，
// 否则客户端要等到第一条事件或 20 秒心跳才知道连接已建立。
func TestEventsStreamOpensImmediatelyAndOptsOutOfProxyBuffering(t *testing.T) {
	engine, _, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	server := httptest.NewServer(mustNewServer(t, "", engine.cfg, engine).Handler())
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("response headers should arrive without waiting for an event or heartbeat: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := resp.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("X-Accel-Buffering = %q", got)
	}
}
