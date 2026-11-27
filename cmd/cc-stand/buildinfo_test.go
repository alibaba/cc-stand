package main

import (
	"strings"
	"testing"
)

// TestCompareBuildStamps covers the CLI↔server pairing check that `doctor` was
// missing: it verified that the server is alive, DWS works and agents construct,
// but never that the CLI and the running server came from the same build. A
// mismatched pair produces protocol-level failures (a config PUT rejected with
// 428 because the older CLI never learned If-Match) that no other check can
// attribute, leaving the operator to read source.
func TestCompareBuildStamps(t *testing.T) {
	stamped := buildStamp{Version: "v2.5.3", Commit: "2e2f43484abcdef", BuildTime: "2026-09-15T10:00:00Z"}
	sameBuild := buildStamp{Version: "v2.5.3", Commit: "2e2f43484abcdef", BuildTime: "2026-09-15T10:00:00Z"}
	otherBuild := buildStamp{Version: "v2.5.3", Commit: "99a6d3b70ffff", BuildTime: "2026-09-14T10:00:00Z"}
	unstamped := buildStamp{Version: unstampedVersion, Commit: unstampedCommit, BuildTime: unstampedBuildTime}

	cases := []struct {
		name            string
		cli             buildStamp
		server          buildStamp
		serverReachable bool
		want            string
		wantOK          bool
	}{
		{"same commit", stamped, sameBuild, true, buildPairingMatch, true},
		{"different commit, same version", stamped, otherBuild, true, buildPairingMismatch, false},
		{"cli unstamped", unstamped, sameBuild, true, buildPairingUnknown, false},
		{"server unstamped", stamped, unstamped, true, buildPairingUnknown, false},
		{"both unstamped", unstamped, unstamped, true, buildPairingUnknown, false},
		{"server unreachable", stamped, buildStamp{}, false, buildPairingUnknown, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := compareBuildStamps(tc.cli, tc.server, tc.serverReachable)
			if got.Result != tc.want {
				t.Errorf("result = %q, want %q", got.Result, tc.want)
			}
			if got.ok() != tc.wantOK {
				t.Errorf("ok() = %v, want %v", got.ok(), tc.wantOK)
			}
			if tc.want != buildPairingMatch && strings.TrimSpace(got.Detail) == "" {
				t.Error("a non-match verdict must explain itself")
			}
			if line := got.summaryLine(); !strings.Contains(line, "build:") {
				t.Errorf("summaryLine = %q, want a build: prefix", line)
			}
		})
	}

	// A dev build that legitimately shares the release version string must still
	// be judged by commit, not by version.
	devCLI := buildStamp{Version: "v2.5.3", Commit: "deadbeef", BuildTime: "unknown"}
	if got := compareBuildStamps(devCLI, sameBuild, true); got.Result != buildPairingMismatch {
		t.Fatalf("result = %q, want mismatch: commit is the identity", got.Result)
	}
}

func TestBuildStampStamped(t *testing.T) {
	for _, stamp := range []buildStamp{
		{},
		{Version: "v1.0.0"},
		{Version: "v1.0.0", Commit: unstampedCommit},
		{Version: "v1.0.0", Commit: "NONE"},
		{Version: "v1.0.0", Commit: "   "},
	} {
		if stamp.stamped() {
			t.Errorf("%+v must not count as stamped", stamp)
		}
	}
	if !(buildStamp{Commit: "abc123"}).stamped() {
		t.Error("a real commit must count as stamped")
	}
}

func TestBuildStampString(t *testing.T) {
	got := buildStamp{Version: "v2.5.3", Commit: "2e2f43484abcdef"}.String()
	if !strings.Contains(got, "v2.5.3") || !strings.Contains(got, "2e2f43484abc") {
		t.Fatalf("String() = %q, want version plus a shortened commit", got)
	}
	if strings.Contains(got, "2e2f43484abcdef") {
		t.Fatalf("String() = %q, want the commit shortened", got)
	}
	unknown := buildStamp{Version: unstampedVersion, Commit: unstampedCommit}.String()
	if !strings.Contains(unknown, "unknown-build") {
		t.Fatalf("String() = %q, want an explicit unknown-build marker", unknown)
	}
}

func TestBuildStampFromStatus(t *testing.T) {
	got := buildStampFromStatus(map[string]any{
		"app":        "cc-stand",
		"version":    "v2.5.3",
		"commit":     "2e2f43484",
		"build_time": "2026-09-15T10:00:00Z",
		"pid":        4242,
	})
	want := buildStamp{Version: "v2.5.3", Commit: "2e2f43484", BuildTime: "2026-09-15T10:00:00Z"}
	if got != want {
		t.Fatalf("stamp = %+v, want %+v", got, want)
	}
	if stamp := buildStampFromStatus(nil); stamp.stamped() {
		t.Fatalf("nil status must yield an unstamped value, got %+v", stamp)
	}
	// A non-string field must not panic or be coerced.
	if stamp := buildStampFromStatus(map[string]any{"commit": 123}); stamp.stamped() {
		t.Fatalf("non-string commit must be ignored, got %+v", stamp)
	}
}
