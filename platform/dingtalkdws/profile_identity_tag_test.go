package dingtalkdws

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestCachedProfileTagRequiresDiscoveredBinding(t *testing.T) {
	dir := t.TempDir()
	bin, calls := filepath.Join(dir, "dws"), filepath.Join(dir, "calls")
	script := fmt.Sprintf(`#!/bin/sh
echo "$*" >> %q
echo '{"success":true,"primaryProfile":"corp-primary","profiles":[{"corpId":"corp-primary","corpName":"Shared name","name":"primary-alias","status":"active"},{"corpId":"corp-secondary","corpName":"Shared name","name":"secondary-alias","status":"active"}]}'
`, calls)
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a := New(map[string]any{"dws_bin": bin})
	for _, selector := range []string{"corp-primary", "primary-alias", "corp-secondary", "unknown", "Shared name"} {
		if got := a.CachedProfileTag(selector); got != selector {
			t.Fatalf("cold cache inferred %q -> %q", selector, got)
		}
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatal("identity-cache lookup performed discovery")
	}
	if _, err := a.ProfileTags(context.Background()); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	for _, failDiscovery := range []bool{false, true} {
		if failDiscovery {
			if err := os.WriteFile(bin, []byte("#!/bin/sh\necho unavailable >&2\nexit 1\n"), 0700); err != nil {
				t.Fatal(err)
			}
			a.InvalidateProfileCache()
			if _, err := a.discoverProfiles(context.Background()); err == nil {
				t.Fatal("expected discovery failure")
			}
		}
		for selector, want := range map[string]string{"": "", " corp-primary ": "", "primary-alias": "", "corp-secondary": "corp-secondary", "secondary-alias": "corp-secondary", "Shared name": "Shared name", "unknown": "unknown"} {
			if got := a.CachedProfileTag(selector); got != want {
				t.Fatalf("stale=%v selector=%q got=%q want=%q", failDiscovery, selector, got, want)
			}
		}
	}
	after, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("cached lookup performed I/O")
	}
	a.DiscoverProfiles = false
	if got := a.CachedProfileTag("corp-primary"); got != "corp-primary" {
		t.Fatalf("explicit-only configuration acquired primary tag: %q", got)
	}
}

func TestFetchHistoryPagesNormalizesExplicitPrimaryWithoutWarmup(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
case "$*" in
 "profile list --format json") echo '{"success":true,"profiles":[{"corpId":"corp-primary","status":"active"}]}' ;;
 *) echo '{"success":true,"result":{"messages":[{"openMessageId":"incoming","profile":"untrusted-wire-tag","timestamp":1}]}}' ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	a := New(map[string]any{"dws_bin": bin})
	count := 0
	_, err := a.FetchHistoryPages(context.Background(), platformapi.Source{Type: "group", Target: "cid-test", Profile: "corp-primary"}, time.UnixMilli(0), time.UnixMilli(2), func(page []Message, _ time.Time) error {
		for _, msg := range page {
			count++
			if msg.Profile != "" {
				t.Errorf("explicit primary page tag=%q, want blank primary", msg.Profile)
			}
		}
		return nil
	})
	if err != nil || count == 0 {
		t.Fatalf("history: count=%d err=%v", count, err)
	}
}
