package main

import (
	"testing"

	"github.com/alibaba/cc-stand/platform"
)

func TestOptionalPlatformsRegistered(t *testing.T) {
	for _, name := range []string{"dingtalkdws", "linkedin", "wechat"} {
		def, ok := platform.DefaultRegistry.Lookup(name)
		if !ok || def.New == nil || def.ValidateSource == nil {
			t.Errorf("missing platform definition for %q", name)
			continue
		}
		if name != "dingtalkdws" && def.ValidateSource(platform.Source{}) == nil {
			t.Errorf("%q accepted a subscription without account or chat", name)
		}
	}
}
