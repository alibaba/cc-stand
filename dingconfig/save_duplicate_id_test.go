package dingconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSaveRefusesDuplicateSubscriptionID 守住写盘侧的硬不变量。
//
// Load 会因 `duplicate subscription id` 拒绝整份配置：轮询每轮在装载阶段失败、
// 重启直接拒启，所有钉钉订阅停止摄取。所以重复 ID 必须在写盘前被拦下，而不是等
// 下一次启动再炸——v2.6.5 的自订阅重复 ID 事故就是这么把用户的 config 写死的。
func TestSaveRefusesDuplicateSubscriptionID(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cfg := DefaultConfig()
	cfg.Runtime.DataDir = dir
	sub := SubscriptionConfig{ID: "sub_dup", Name: "我自己", Platform: "dingtalkdws", Source: SourceConfig{Type: "user", TargetOpenID: "open-self"}}
	cfg.Subscriptions = []SubscriptionConfig{sub, sub}

	if err := Save(path, cfg); err == nil {
		t.Fatal("Save err = nil, want duplicate subscription id refused")
	} else if !strings.Contains(err.Error(), "duplicate subscription id \"sub_dup\"") {
		t.Fatalf("Save err = %v, want it to name the duplicate id", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("config file exists after refused save (err=%v), want the bad config never written", err)
	}
}

// TestSavePreservesPreviousConfigOnRefusedWrite 确认拒绝写盘不会破坏已经可用的配置：
// 拦截重复 ID 之后，磁盘上仍是上一份能 Load 回来的内容。
func TestSavePreservesPreviousConfigOnRefusedWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	good := DefaultConfig()
	good.Runtime.DataDir = dir
	good.Subscriptions = []SubscriptionConfig{{ID: "sub_first", Name: "已有订阅", Platform: "dingtalkdws", Source: SourceConfig{Type: "group", Target: "cid-1"}}}
	if err := Save(path, good); err != nil {
		t.Fatalf("seed save: %v", err)
	}

	bad := good.Clone()
	bad.Subscriptions = append(bad.Subscriptions, SubscriptionConfig{ID: "sub_first", Name: "重复条目", Platform: "dingtalkdws", Source: SourceConfig{Type: "user", TargetOpenID: "open-self"}})
	if err := Save(path, bad); err == nil {
		t.Fatal("Save err = nil, want duplicate subscription id refused")
	}

	reloaded, err := Load(path)
	if err != nil {
		t.Fatalf("reload previous good config: %v", err)
	}
	if len(reloaded.Subscriptions) != 1 || reloaded.Subscriptions[0].Name != "已有订阅" {
		t.Fatalf("persisted subscriptions = %#v, want the untouched previous config", reloaded.Subscriptions)
	}
}

// TestSaveAllowsEmptyIDSkip 说明写盘闸只管重复，不管空 ID：空 ID 仍由 Validate
// 在装载侧拦下，写盘侧拦住空 ID 会弄坏存量调用方（测试夹具、初始化路径）。
func TestSaveAllowsEmptyIDSkip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cfg := DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Subscriptions = []SubscriptionConfig{
		{ID: "", Name: "无 ID", Platform: "dingtalkdws", Source: SourceConfig{Type: "group", Target: "cid-1"}},
		{ID: "", Name: "也无 ID", Platform: "dingtalkdws", Source: SourceConfig{Type: "group", Target: "cid-2"}},
	}
	if err := Save(path, cfg); err != nil {
		t.Fatalf("Save err = %v, want empty ids left to Validate", err)
	}
}
