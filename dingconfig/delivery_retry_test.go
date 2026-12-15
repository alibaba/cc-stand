package dingconfig

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// send_idempotent_replay 是三态开关：未配置默认开启，显式 false 关闭。
func TestDeliveryRetryIdempotentReplayTriState(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want bool
	}{
		{"absent defaults on", "", true},
		{"explicit false", "delivery_retry:\n  send_idempotent_replay: false\n", false},
		{"explicit true", "delivery_retry:\n  send_idempotent_replay: true\n", true},
	}
	for _, tc := range cases {
		var cfg Config
		if err := yaml.Unmarshal([]byte(tc.yaml), &cfg); err != nil {
			t.Fatalf("%s: unmarshal error = %v", tc.name, err)
		}
		cfg.ApplyDefaults()
		if got := cfg.DeliveryRetry.SendIdempotentReplayEnabled(); got != tc.want {
			t.Fatalf("%s: SendIdempotentReplayEnabled = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDeliveryRetryApplyDefaults(t *testing.T) {
	var cfg Config
	cfg.ApplyDefaults()
	if cfg.DeliveryRetry.SendAttempts != 3 {
		t.Fatalf("SendAttempts default = %d, want 3", cfg.DeliveryRetry.SendAttempts)
	}
	if cfg.DeliveryRetry.SendRetryBackoff.String() != "2s" {
		t.Fatalf("SendRetryBackoff default = %v, want 2s", cfg.DeliveryRetry.SendRetryBackoff)
	}
	cloned := cfg.Clone()
	if cloned.DeliveryRetry.SendIdempotentReplay != nil {
		t.Fatalf("Clone should keep unset SendIdempotentReplay nil")
	}
	enabled := false
	cfg.DeliveryRetry.SendIdempotentReplay = &enabled
	cloned = cfg.Clone()
	if cloned.DeliveryRetry.SendIdempotentReplay == nil || *cloned.DeliveryRetry.SendIdempotentReplay {
		t.Fatalf("Clone must deep-copy explicit false")
	}
	*cfg.DeliveryRetry.SendIdempotentReplay = true
	if *cloned.DeliveryRetry.SendIdempotentReplay {
		t.Fatalf("Clone must not share the pointer with the source")
	}
}
