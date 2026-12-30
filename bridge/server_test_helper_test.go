package bridge

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

func mustNewServer(t testing.TB, path string, cfg *dingconfig.Config, engine *Engine) *Server {
	t.Helper()
	s, err := NewServer(path, cfg, engine)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return s
}

// currentConfigETag 读取 GET /api/config 的强 ETag，供整份 PUT 测试
// 满足 If-Match 前置条件。
func currentConfigETag(t testing.TB, server *Server) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/config status = %d, body = %s", rec.Code, rec.Body.String())
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("GET /api/config missing ETag header")
	}
	return etag
}

// detachStandTree 让这个用例里的对话走旧的订阅路径：摘掉 Stand 树，删掉启动时补的接管 CC。
// 旧路径是 CC 轮次叠加覆盖的底子，守它本身行为的用例（订阅保存对在途轮次的影响等）用这个。
func detachStandTree(t testing.TB, server *Server) {
	t.Helper()
	for _, sub := range server.configSnapshot().Subscriptions {
		if _, err := server.engine.store.DeleteCCBySource(CCSourceConversation, sub.ID); err != nil {
			t.Fatal(err)
		}
	}
	server.SetWorkspace(nil)
}
