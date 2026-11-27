package dingtalkdws

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProbeDirectChatEvidencePinsProfileAndLimit(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"chat message list-direct"*"--profile corp-secondary"*)
    echo '{"result":{"messages":[{"msgId":"m-1","openConversationId":"cid-direct","text":"hello"}]}}'
    ;;
  *"chat message list-direct"*"--profile corp-primary"*)
    echo '{"result":{"messages":[]}}'
    ;;
  *)
    echo "unexpected args: $*" >&2
    exit 1
    ;;
esac
`, calls)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	ok, err := adapter.ProbeDirectChatEvidence(context.Background(), "corp-secondary", "88001", "")
	if err != nil {
		t.Fatalf("probe secondary error = %v", err)
	}
	if !ok {
		t.Fatalf("probe secondary = false, want conversation evidence")
	}
	ok, err = adapter.ProbeDirectChatEvidence(context.Background(), "corp-primary", "88001", "")
	if err != nil {
		t.Fatalf("probe primary error = %v", err)
	}
	if ok {
		t.Fatalf("probe primary = true, want empty evidence")
	}

	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	logged := string(data)
	if got := strings.Count(logged, "chat message list-direct"); got != 2 {
		t.Fatalf("list-direct calls = %d, want exactly one per probe", got)
	}
	if got := strings.Count(logged, "--limit 1"); got != 2 {
		t.Fatalf("lightweight --limit 1 missing, calls:\n%s", logged)
	}
	if !strings.Contains(logged, "--user 88001 --profile corp-secondary") ||
		!strings.Contains(logged, "--user 88001 --profile corp-primary") {
		t.Fatalf("probes not pinned per profile:\n%s", logged)
	}
}

func TestProbeDirectChatEvidenceOpenIDAndEmptyTarget(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
echo '{"result":{"messages":[{"msgId":"m-1","openConversationId":"cid-direct","text":"hello"}]}}'
`, calls)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})

	ok, err := adapter.ProbeDirectChatEvidence(context.Background(), "", "88001", "open-peer")
	if err != nil || !ok {
		t.Fatalf("probe with open id = %v, %v", ok, err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "--open-dingtalk-id open-peer") {
		t.Fatalf("expected --open-dingtalk-id flag, calls:\n%s", data)
	}

	if _, err := adapter.ProbeDirectChatEvidence(context.Background(), "", "", ""); err == nil {
		t.Fatalf("probe with empty target should fail")
	}
}

func TestActiveProfileSelectorsReturnsCanonicalPrimaryFirst(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"},{"corpId":"corp-gone","status":"inactive"}]}'
    ;;
  *)
    echo "unexpected args: $*" >&2
    exit 1
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	selectors, err := adapter.ActiveProfileSelectors(context.Background())
	if err != nil {
		t.Fatalf("ActiveProfileSelectors error = %v", err)
	}
	want := []string{"corp-primary", "corp-secondary"}
	if len(selectors) != len(want) {
		t.Fatalf("selectors = %q, want %q", selectors, want)
	}
	for i := range want {
		if selectors[i] != want[i] {
			t.Fatalf("selectors = %q, want %q", selectors, want)
		}
	}

	disabled := New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	if _, err := disabled.ActiveProfileSelectors(context.Background()); err == nil {
		t.Fatalf("ActiveProfileSelectors with discovery disabled should fail")
	}
}
