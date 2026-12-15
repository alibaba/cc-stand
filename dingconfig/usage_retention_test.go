package dingconfig

import (
	"encoding/json"
	"gopkg.in/yaml.v3"
	"path/filepath"
	"testing"
)

func TestUsageRetentionConfigRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ApplyDefaults()
	if cfg.Runtime.UsageRetentionDays != 90 {
		t.Fatal("default retention", cfg.Runtime.UsageRetentionDays)
	}
	for _, days := range []int{30, 90, 180, 36500} {
		cfg.Runtime.UsageRetentionDays = days
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := Save(path, cfg); err != nil {
			t.Fatal(err)
		}
		loaded, err := Load(path)
		if err != nil || loaded.Runtime.UsageRetentionDays != days {
			t.Fatalf("yaml %d %v", days, err)
		}
		raw, err := json.Marshal(cfg.Runtime)
		if err != nil {
			t.Fatal(err)
		}
		var rt RuntimeConfig
		if err = json.Unmarshal(raw, &rt); err != nil || rt.UsageRetentionDays != days {
			t.Fatalf("json %d %v", days, err)
		}
	}
	for _, days := range []int{-1, 1, 29, 36501} {
		cfg.Runtime.UsageRetentionDays = days
		if err := cfg.Validate(); err == nil {
			t.Fatalf("accepted %d", days)
		}
	}
	for _, raw := range []string{"runtime: {}", "runtime: {usage_retention_days: 0}"} {
		var c Config
		if err := yaml.Unmarshal([]byte(raw), &c); err != nil {
			t.Fatal(err)
		}
		c.ApplyDefaults()
		if c.Runtime.UsageRetentionDays != 90 {
			t.Fatal("legacy default")
		}
	}
}
