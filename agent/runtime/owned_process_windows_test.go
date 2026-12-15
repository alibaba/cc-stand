//go:build windows

package agentruntime

import (
	"os/exec"
	"testing"
	"time"
)

// Windows smoke：identity 非空、两次一致、进程退出后查询失败。
func TestProcessIdentityWindowsSmoke(t *testing.T) {
	cmd := exec.Command("cmd.exe", "/c", "ping -n 3 127.0.0.1 >nul")
	if err := cmd.Start(); err != nil {
		t.Skipf("无法启动 cmd.exe: %v", err)
	}
	pid := cmd.Process.Pid
	id1, err := ProcessIdentity(pid)
	if err != nil || id1 == "" {
		t.Fatalf("ProcessIdentity(%d) = %q, %v; want non-empty", pid, id1, err)
	}
	id2, err := ProcessIdentity(pid)
	if err != nil || id2 != id1 {
		t.Fatalf("identity 不稳定: %q vs %q (%v)", id1, id2, err)
	}
	_ = cmd.Wait()
	// Windows 对已退出 PID 有短暂僵尸窗口（句柄仍可打开、GetProcessTimes 可能
	// 成功），CI runner 上立即断言会偶发失败；轮询等待 identity 查询真正失败。
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := ProcessIdentity(pid); err != nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("进程退出后 ProcessIdentity 应返回错误（3s 内仍成功）")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
