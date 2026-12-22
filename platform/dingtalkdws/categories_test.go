package dingtalkdws

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListProfileConversationCategoriesReadsMemberships(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  "profile list --format json") echo '{"success":true,"primaryProfile":"corp-primary:user-1","currentProfile":"corp-primary:user-1","profiles":[{"profile":"corp-primary:user-1","corpId":"corp-primary","corpName":"主组织","userId":"user-1","userName":"me","status":"active","isPrimary":true}]}' ;;
  "chat category list --format json --profile corp-primary") echo '{"success":true,"result":{"categories":[{"categoryId":11,"title":"运维"},{"categoryId":22,"title":"运维"},{"categoryId":33,"title":"团队"},{"categoryId":44,"title":"空分组"}]}}' ;;
  "chat category list-conversations --category-id 11 --format json --profile corp-primary") echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-1","singleChat":false,"title":"群一"}]}}' ;;
  "chat category list-conversations --category-id 22 --format json --profile corp-primary") echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-1","singleChat":false,"title":"群一"}]}}' ;;
  "chat category list-conversations --category-id 33 --format json --profile corp-primary") echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-2","singleChat":true,"title":"单聊"}]}}' ;;
  "chat category list-conversations --category-id 44 --format json --profile corp-primary") echo '{"success":true,"result":{"conversations":[]}}' ;;
  "chat list-top-conversations --limit 1000 --format json --profile corp-primary") echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-pin-1"},{"openConversationId":"cid-pin-2"},{"openConversationId":"cid-pin-1"}]}}' ;;
  *) echo "unexpected args: $*" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	snapshots, err := New(map[string]any{"dws_bin": bin}).ListProfileConversationCategories(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshots) != 1 {
		t.Fatalf("snapshots = %#v, want one profile", snapshots)
	}
	snapshot := snapshots[0]
	if snapshot.Profile != "" || snapshot.Selector != "corp-primary" || snapshot.Organization != "主组织" {
		t.Fatalf("snapshot profile identity = %#v", snapshot)
	}
	if len(snapshot.Categories) != 4 || snapshot.Categories[0].CategoryID != 11 || snapshot.Categories[1].Title != "运维" {
		t.Fatalf("categories = %#v", snapshot.Categories)
	}
	if got := snapshot.ConversationCategoryIDs["cid-1"]; len(got) != 2 || got[0] != 11 || got[1] != 22 {
		t.Fatalf("cid-1 categories = %v, want [11 22]", got)
	}
	if got := snapshot.ConversationCategoryIDs["cid-2"]; len(got) != 1 || got[0] != 33 {
		t.Fatalf("cid-2 categories = %v, want [33]", got)
	}
	if _, ok := snapshot.ConversationCategoryIDs["cid-missing"]; ok {
		t.Fatalf("unexpected membership for missing conversation")
	}
	if len(snapshot.PinnedConversationIDs) != 2 || snapshot.PinnedConversationIDs[0] != "cid-pin-1" || snapshot.PinnedConversationIDs[1] != "cid-pin-2" {
		t.Fatalf("pinned = %v, want deduplicated [cid-pin-1 cid-pin-2]", snapshot.PinnedConversationIDs)
	}
}

func TestListProfileConversationCategoriesRejectsMalformedResponse(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  "profile list --format json") echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","corpName":"主组织","status":"active"}]}' ;;
  "chat category list --format json --profile corp-primary") echo '{"success":false,"errorMsg":"denied"}' ;;
  *) echo "unexpected args: $*" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := New(map[string]any{"dws_bin": bin}).ListProfileConversationCategories(context.Background())
	if err == nil || !strings.Contains(err.Error(), "响应格式无效") {
		t.Fatalf("error = %v, want response format error", err)
	}
}
