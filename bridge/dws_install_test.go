package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func getDWSInstall(t *testing.T, server *Server) DWSInstallState {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/dws/install", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/dws/install status = %d; body=%s", rec.Code, rec.Body.String())
	}
	var state DWSInstallState
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatalf("decode install state: %v; body=%s", err, rec.Body.String())
	}
	return state
}

func startDWSInstall(t *testing.T, server *Server) DWSInstallState {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/dws/install", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/dws/install status = %d; body=%s", rec.Code, rec.Body.String())
	}
	var state DWSInstallState
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatalf("decode install state: %v; body=%s", err, rec.Body.String())
	}
	return state
}

func waitDWSInstallDone(t *testing.T, server *Server) DWSInstallState {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		state := getDWSInstall(t, server)
		if state.Status != "installing" {
			return state
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("install did not reach a terminal state")
	return DWSInstallState{}
}

func TestDWSInstallReturnsIdleByDefault(t *testing.T) {
	server, _ := newDWSFixTestServer(t, "exit 0")
	if state := getDWSInstall(t, server); state.Status != "idle" {
		t.Fatalf("initial state = %#v, want idle", state)
	}
}

func TestDWSInstallWindowsReturnsResult(t *testing.T) {
	server, _ := newDWSFixTestServer(t, "exit 0")
	server.installOS = "windows"
	var gotTarget string
	server.runWindowsInstall = func(_ context.Context, target string) (*dingtalkdws.WindowsInstallResult, error) {
		gotTarget = target
		return &dingtalkdws.WindowsInstallResult{
			Action:  "installed",
			Version: "1.0.58",
			Path:    target,
			Source:  "test",
		}, nil
	}

	state := startDWSInstall(t, server)
	if state.Status != "installing" {
		t.Fatalf("POST state = %#v, want installing", state)
	}
	done := waitDWSInstallDone(t, server)
	if done.Status != "success" || done.Version != "1.0.58" || done.Path != gotTarget {
		t.Fatalf("final state = %#v; target=%q", done, gotTarget)
	}
	if done.Action != "installed" || done.Source != "test" || done.FinishedAt == "" {
		t.Fatalf("missing result fields: %#v", done)
	}
}

func TestDWSInstallWindowsFailureIsReported(t *testing.T) {
	server, _ := newDWSFixTestServer(t, "exit 0")
	server.installOS = "windows"
	server.runWindowsInstall = func(context.Context, string) (*dingtalkdws.WindowsInstallResult, error) {
		return nil, errors.New("校验失败：测试")
	}

	startDWSInstall(t, server)
	done := waitDWSInstallDone(t, server)
	if done.Status != "failed" || !strings.Contains(done.Error, "校验失败") {
		t.Fatalf("final state = %#v, want failed with error", done)
	}
	if done.FinishedAt == "" {
		t.Fatalf("missing finished_at: %#v", done)
	}
}

func TestDWSInstallWindowsRejectsIncompleteResult(t *testing.T) {
	server, _ := newDWSFixTestServer(t, "exit 0")
	server.installOS = "windows"
	server.runWindowsInstall = func(context.Context, string) (*dingtalkdws.WindowsInstallResult, error) {
		return &dingtalkdws.WindowsInstallResult{Action: "installed"}, nil
	}

	startDWSInstall(t, server)
	done := waitDWSInstallDone(t, server)
	if done.Status != "failed" || !strings.Contains(done.Error, "未返回版本或路径") {
		t.Fatalf("final state = %#v, want failed with incomplete result", done)
	}
}

func TestDWSInstallWindowsSingleFlight(t *testing.T) {
	server, _ := newDWSFixTestServer(t, "exit 0")
	server.installOS = "windows"
	release := make(chan struct{})
	started := make(chan struct{})
	calls := 0
	server.runWindowsInstall = func(ctx context.Context, target string) (*dingtalkdws.WindowsInstallResult, error) {
		calls++
		close(started)
		select {
		case <-release:
			return &dingtalkdws.WindowsInstallResult{Action: "installed", Version: "1.0.58", Path: target}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	startDWSInstall(t, server)
	<-started
	second := startDWSInstall(t, server)
	if second.Status != "installing" {
		t.Fatalf("second POST state = %#v, want installing", second)
	}
	close(release)
	done := waitDWSInstallDone(t, server)
	if done.Status != "success" {
		t.Fatalf("final state = %#v", done)
	}
	if calls != 1 {
		t.Fatalf("installer calls = %d, want 1", calls)
	}
}
