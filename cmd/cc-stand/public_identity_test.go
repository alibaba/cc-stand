package main

import (
	"github.com/alibaba/cc-stand/bridge"
	platformapi "github.com/alibaba/cc-stand/platform"
	"strings"
	"testing"
)

func TestDWSSummaryReportsPendingSecondaryIdentity(t *testing.T) {
	st := bridge.DWSStatusResponse{Installed: true, Authenticated: true, VersionOK: true, SelfOK: true, Self: &platformapi.SelfInfo{OpenID: "self-open"}, SelfSource: "manual", IdentityProfiles: []bridge.DWSIdentityProfile{{Ready: true}, {Profile: "secondary", Ready: false}}}
	if got := dwsSummary(st); !strings.Contains(got, "1 个组织身份待补全") || !strings.Contains(got, "manual") {
		t.Fatalf("summary hides partial identity: %q", got)
	}
}
