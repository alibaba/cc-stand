package dingconfig

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestRemovedProgramNotifyConfigPreservesSubscriptionRules(t *testing.T) {
	var cfg Config
	if err := yaml.Unmarshal([]byte(`program_notify:
  enabled: false
  callers:
    - source: task-intake
      subscriptions: [sub-old]
subscriptions:
  - id: sub-old
    enabled: false
    allow_extended_send: false
    send_policy: approval
`), &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.ApplyDefaults()
	if len(cfg.Subscriptions) != 1 || cfg.Subscriptions[0].IsEnabled() || cfg.Subscriptions[0].AllowExtendedSend || cfg.Subscriptions[0].SendPolicy != SendPolicyApproval {
		t.Fatal("old notification config changed existing subscription restrictions")
	}
	data, err := yaml.Marshal(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "program_notify") {
		t.Fatal("removed program notification config was written back")
	}
}
