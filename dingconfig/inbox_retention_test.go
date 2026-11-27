package dingconfig

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestInboxTerminalRetentionDefaultsToSevenDays(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
agents: {}
platforms: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Runtime.InboxTerminalRetention; got != DefaultInboxTerminalRetention {
		t.Fatalf("runtime.inbox_terminal_retention = %s, want default %s", got, DefaultInboxTerminalRetention)
	}
	if DefaultInboxTerminalRetention != 7*24*time.Hour {
		t.Fatalf("DefaultInboxTerminalRetention = %s, want 168h", DefaultInboxTerminalRetention)
	}
}

func TestInboxTerminalRetentionExplicitDurationAndDisable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
  inbox_terminal_retention: 24h
agents: {}
platforms: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Runtime.InboxTerminalRetention; got != 24*time.Hour {
		t.Fatalf("runtime.inbox_terminal_retention = %s, want 24h", got)
	}

	// Negative disables eviction and must survive ApplyDefaults.
	path = filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
  inbox_terminal_retention: -1
agents: {}
platforms: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Runtime.InboxTerminalRetention; got >= 0 {
		t.Fatalf("runtime.inbox_terminal_retention = %s, want negative (disabled)", got)
	}
}

func TestInboxTerminalRetentionRejectsInvalidValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
  inbox_terminal_retention: not-a-duration
agents: {}
platforms: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("Load succeeded with invalid runtime.inbox_terminal_retention")
	}
}

// 正值下限是回显守卫窗口（导出常量 EchoGuardWindow）：低于下限的正值会被拒绝，
// 0 回填默认、负值关闭逐出，两者不受下限约束。
//
// 两个边界串由常量**推导**而不是写死：写死 "9m59s"/"10m" 时，改 EchoGuardWindow 的绝对值会让本
// 测试报红，但报错信息只说「配置被拒」，读的人得自己反推是驻留下限变了（评审 246851468 实测到的
// 正是这个形状）。推导之后本文件不再持有该值的第二份副本，改窗口时这里跟着走。
//
// 「报红的地方只剩 bridge 侧那条写明语义的绝对值锚点」这句在写下时**并不成立**，评审 246860512
// 实测出 4 条红：锚点之外还有三条共用 fixture 的守卫，因为 fixture 把「刚超出窗口」写死成
// `-11 * time.Minute`，窗口一变 fixture 自身就不成立。现在 bridge 侧所有代表「生产窗口」的
// 偏移与实参都由 `EchoGuardWindow` 推导（`TestEchoGuardWindowIsTheOnlyWindowLiteral` 连测试文件
// 一起扫，禁止把时长字面量当窗口传），同一枚 30 分钟变异复跑后**只剩锚点一条红**，
// 这句话才是核实过的事实。
func TestInboxTerminalRetentionEchoGuardFloorBoundary(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		wantErr bool
	}{
		{"just below floor rejected", (EchoGuardWindow - time.Second).String(), true},
		{"floor accepted", EchoGuardWindow.String(), false},
		{"negative disables eviction", "-1", false},
		{"zero uses default", "0", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
  inbox_terminal_retention: `+tc.value+`
agents: {}
platforms: {}
`), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := Load(path)
			if tc.wantErr && err == nil {
				t.Fatalf("Load succeeded with runtime.inbox_terminal_retention = %s, want rejection below the echo guard window floor", tc.value)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Load failed with runtime.inbox_terminal_retention = %s: %v", tc.value, err)
			}
		})
	}
}

func TestInboxTerminalRetentionYAMLRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg := DefaultConfig()
	cfg.Runtime.InboxTerminalRetention = 48 * time.Hour
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.Runtime.InboxTerminalRetention; got != 48*time.Hour {
		t.Fatalf("round-tripped runtime.inbox_terminal_retention = %s, want 48h", got)
	}
}
