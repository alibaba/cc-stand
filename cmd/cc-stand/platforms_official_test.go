package main

import (
	"os"
	"testing"

	"github.com/alibaba/cc-stand/platform"
)

func TestOfficialConnectorFactories(t *testing.T) {
	for _, key := range []string{"CC_STAND_SLACK_USER_TOKEN", "CC_STAND_SLACK_BIN", "CC_STAND_LARK_CLI_BIN", "CC_STAND_GOOGLE_CLIENT_ID", "CC_STAND_GOOGLE_CLIENT_SECRET"} {
		t.Setenv(key, "")
	}
	if _, ok := platform.DefaultRegistry.Lookup("dingtalkdws"); !ok {
		t.Fatal("missing built-in DingTalk adapter")
	}
	for _, typ := range []string{"gmail", "lark", "slack"} {
		t.Run(typ, func(t *testing.T) {
			dir := t.TempDir()
			opts := map[string]any{"dir": dir, "profile": "sample", "configDir": dir}
			first, err := platform.DefaultRegistry.Create(typ, opts)
			if err != nil {
				t.Fatal(err)
			}
			second, err := platform.DefaultRegistry.Create(typ, opts)
			if err != nil || first == second {
				t.Fatal("expected independent instances", err)
			}
			if _, ok := first.(platform.IdentityReader); !ok {
				t.Fatal("missing identity reader")
			}
			// Invalid intents must fail before contacting any platform.
			if _, err = first.Prepare(t.Context(), platform.Outbound{}); err == nil {
				t.Fatal("accepted empty intent")
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatal("factory or preparation wrote account state", err)
			}
		})
	}
	for _, dir := range []string{"", "relative"} {
		if _, err := platform.DefaultRegistry.Create("gmail", map[string]any{"dir": dir}); err == nil {
			t.Fatal("implicit mailbox in working directory")
		}
	}
}
