package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// The `dws:` / `schedule:` lines must never turn "the server did not answer" into
// a negative fact. With the fetch error discarded, a zero-valued response rendered
// as "not installed" and "disabled, 0 active / 0 total" — the same shape P3 fixed
// for build stamps (missing data must land on `unknown`, never on "healthy").
// The peer review traced a real consequence: identity fields feed isSelfMessage,
// so an operator reading a normal-looking block cannot tell that the owner-reply
// guard and outbound attribution have silently stopped working.
func TestDWSStatusLineDistinguishesUnavailableFromNegative(t *testing.T) {
	fetchErr := errors.New("get /api/dws/status: connection refused")

	t.Run("failed fetch is unknown, not 'not installed'", func(t *testing.T) {
		got := dwsStatusLine(bridge.DWSStatusResponse{}, fetchErr)
		if !strings.HasPrefix(got, "unknown") {
			t.Fatalf("dwsStatusLine = %q, want an unknown verdict", got)
		}
		if strings.Contains(got, "not installed") {
			t.Fatalf("dwsStatusLine = %q, must not claim DWS is missing when the fetch failed", got)
		}
		if !strings.Contains(got, "connection refused") {
			t.Fatalf("dwsStatusLine = %q, want the underlying cause", got)
		}
	})

	t.Run("zero value without an error still reports not installed", func(t *testing.T) {
		if got := dwsStatusLine(bridge.DWSStatusResponse{}, nil); got != "not installed" {
			t.Fatalf("dwsStatusLine = %q, want the real negative fact when the fetch succeeded", got)
		}
	})

	t.Run("degraded identity is named, not rendered as plain authenticated", func(t *testing.T) {
		st := bridge.DWSStatusResponse{
			Installed: true, Authenticated: true, VersionOK: true,
			SelfOK: false, SelfDegraded: true,
			SelfError: &bridge.DWSAvailabilityIssue{Kind: "self_unavailable", Message: "get-self failed"},
		}
		got := dwsStatusLine(st, nil)
		if !strings.HasPrefix(got, "degraded") {
			t.Fatalf("dwsStatusLine = %q, want a degraded verdict", got)
		}
		if !strings.Contains(got, "身份不可用") || !strings.Contains(got, "self_unavailable") {
			t.Fatalf("dwsStatusLine = %q, want the identity failure and its kind", got)
		}
		if got == "authenticated" {
			t.Fatal("a degraded identity must not render as a bare \"authenticated\"")
		}
	})

	// The two conditions are not mutually exclusive: bridge/dws_status.go appends
	// one IdentityProfiles entry per configured profile regardless of whether any
	// identity resolved, and sets SelfDegraded exactly when none did (the
	// identity-repair path in bridge/server.go can also produce the pair). With the
	// degraded case ordered after the profile one, the milder "identity incomplete"
	// wording swallowed the fact that isSelfMessage — and with it the owner-reply
	// guard and outbound attribution — had left the loop.
	t.Run("degraded wins over a non-empty profile list", func(t *testing.T) {
		st := bridge.DWSStatusResponse{
			Installed: true, Authenticated: true, VersionOK: true,
			SelfOK: false, SelfDegraded: true,
			SelfError: &bridge.DWSAvailabilityIssue{Kind: "self_unavailable", Message: "get-self failed"},
			IdentityProfiles: []bridge.DWSIdentityProfile{
				{Profile: "corp-a", Ready: false},
			},
		}
		got := dwsStatusLine(st, nil)
		if !strings.HasPrefix(got, "degraded") {
			t.Fatalf("dwsStatusLine = %q, want the degraded verdict when both degraded and a profile list are true", got)
		}
		if !strings.Contains(got, "出站归属已退化") {
			t.Fatalf("dwsStatusLine = %q, want the consequence named", got)
		}
		if strings.Contains(got, "账号身份待补全") {
			t.Fatalf("dwsStatusLine = %q, the profile-pending wording must not shadow the degraded fact", got)
		}
	})

	t.Run("profile list without degradation keeps the pending wording", func(t *testing.T) {
		st := bridge.DWSStatusResponse{
			Installed: true, Authenticated: true, VersionOK: true,
			SelfOK: false,
			IdentityProfiles: []bridge.DWSIdentityProfile{
				{Profile: "corp-a", Ready: false},
			},
		}
		got := dwsStatusLine(st, nil)
		if !strings.Contains(got, "账号身份待补全") {
			t.Fatalf("dwsStatusLine = %q, want the identity-pending label when nothing is degraded", got)
		}
		if strings.HasPrefix(got, "degraded") {
			t.Fatalf("dwsStatusLine = %q, must not claim degradation the server did not report", got)
		}
	})

	t.Run("healthy identity keeps the existing ok line", func(t *testing.T) {
		st := bridge.DWSStatusResponse{
			Installed: true, Authenticated: true, VersionOK: true,
			SelfOK: true, Self: &platformapi.SelfInfo{Nick: "小数", UserID: "u1"},
		}
		got := dwsStatusLine(st, nil)
		if !strings.HasPrefix(got, "ok — ") || !strings.Contains(got, "小数") {
			t.Fatalf("dwsStatusLine = %q, want the healthy label", got)
		}
	})
}

func TestScheduleSummaryDistinguishesUnavailableFromDisabled(t *testing.T) {
	got := scheduleSummary(bridge.ScheduleStatus{}, errors.New("boom"))
	if !strings.HasPrefix(got, "unknown") || !strings.Contains(got, "boom") {
		t.Fatalf("scheduleSummary = %q, want unknown with the cause", got)
	}
	if strings.Contains(got, "disabled") {
		t.Fatalf("scheduleSummary = %q, must not claim the schedule is disabled when the fetch failed", got)
	}

	ok := scheduleSummary(bridge.ScheduleStatus{ScheduleEnabled: true, ActiveJobs: 1, Total: 2, JobsWithError: 0}, nil)
	if ok != "enabled, 1 active / 2 total (0 with error)" {
		t.Fatalf("scheduleSummary = %q, want the existing shape preserved", ok)
	}
}
