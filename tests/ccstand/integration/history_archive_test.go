//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Full CLI -> HTTP -> archive with a real directory lock and legacy shards.
// No daemon, external credentials, real account or worker are used.
func TestHistoryArchiveCLIAndTimeline(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	log := filepath.Join(dir, "dws.log")
	dws := writeFakeDWS(t, log)
	addr := freeAddr(t)
	path := writeConfig(t, dir, dataDir, dws, addr)
	cfg, err := dingconfig.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Runtime.SetScheduleEnabled(false)
	cfg.Runtime.DreamEnabled = false
	cfg.Subscriptions = nil
	if err = os.MkdirAll(filepath.Join(dataDir, "messages"), 0700); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour).UnixMilli()
	for _, id := range []string{"archive-a", "archive-b"} {
		off := false
		cfg.Subscriptions = append(cfg.Subscriptions, dingconfig.SubscriptionConfig{ID: id, Name: id, Enabled: &off, Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Profile: "corp-primary", Target: "test-" + id, ConversationID: "test-" + id}, SendPolicy: "approval", TriggerScope: "none", Mode: "translate_private"})
		rows := make([]platformapi.Message, 21)
		for i := range rows {
			rows[i] = platformapi.Message{ID: fmt.Sprint(i + 1), Content: "synthetic\nmessage", CreateTimeUnixMilli: at, ConversationID: "test-" + id, Raw: map[string]any{"private-transport-field": true}}
		}
		raw, _ := json.Marshal(map[string]any{"messages": rows, "sync_cursor": at})
		if err = os.WriteFile(filepath.Join(dataDir, "messages", id+".json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg.ApplyDefaults()
	if err = dingconfig.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	env := []string{"HOME=" + dir, "USERPROFILE=" + dir, "PATH=" + filepath.Dir(dws), "CC_STAND_ADDR=" + addr, "CC_STAND_CONFIG=" + path, "CC_STAND_DATA_DIR=" + dataDir, bridge.OwnerControlTokenEnv + "=" + strings.Repeat("s", 32)}
	server := exec.CommandContext(ctx, ccStandBin, "server", "--addr", addr, "--config", path, "--data-dir", dataDir)
	server.Env = env
	var output bytes.Buffer
	server.Stdout = &output
	server.Stderr = &output
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = server.Wait() }()
	base := "http://" + addr
	waitForHTTP(t, base+"/healthz", &output)
	cmd := exec.CommandContext(ctx, ccStandBin, "history", "archive-a", "--format", "jsonl", "--local-only", "--also", "archive-b", "--limit", "20", "--all-pages")
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	var exit *exec.ExitError
	if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("want 3 (local rows with unknown coverage), got %v %q", err, stderr.String())
	}
	var summary bridge.HistoryPage
	if json.Unmarshal(stderr.Bytes(), &summary) != nil || summary.Truncated || summary.Status != "partial" || len(summary.Scopes) != 2 {
		t.Fatalf("bad status: %q", stderr.String())
	}
	seen := map[string]bool{}
	for _, raw := range bytes.Split(bytes.TrimSpace(stdout.Bytes()), []byte{10}) {
		var row bridge.HistoryRecord
		if err := json.Unmarshal(raw, &row); err != nil || row.Text != "synthetic\nmessage" || bytes.Contains(raw, []byte("private-transport-field")) {
			t.Fatalf("bad exported record: %v", err)
		}
		key := row.SubscriptionID + "-" + row.MessageID
		if seen[key] {
			t.Fatal("duplicate row")
		}
		seen[key] = true
	}
	if len(seen) != 42 {
		t.Fatalf("lost rows: %d", len(seen))
	}
	cursor := ""
	var ids []string
	for i := 0; i < 4; i++ {
		var p struct {
			Messages []platformapi.Message `json:"messages"`
			Next     string                `json:"next_cursor"`
			HasMore  bool                  `json:"has_more"`
			Archive  struct {
				Count   int   `json:"count"`
				Payload int64 `json:"payload_bytes"`
			} `json:"archive"`
		}
		getJSON(t, base+"/api/subscriptions/archive-a/messages?limit=10&local_only=true&before="+url.QueryEscape(cursor), &p)
		if p.Archive.Count != 21 || p.Archive.Payload <= 0 {
			t.Fatalf("invalid archive counters: %+v", p.Archive)
		}
		for _, m := range p.Messages {
			ids = append(ids, m.ID)
		}
		if !p.HasMore {
			break
		}
		if p.Next == "" || p.Next == cursor {
			t.Fatal("no keyset progress")
		}
		cursor = p.Next
	}
	if len(ids) != 21 || ids[0] != "12" || ids[10] != "2" || ids[20] != "1" {
		t.Fatalf("same-time pagination: %v", ids)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"chat message list --", "chat message list-direct", "chat message send", "chat message reply"} {
		if bytes.Contains(calls, []byte(s)) {
			t.Errorf("local query called platform: %s", s)
		}
	}
}
