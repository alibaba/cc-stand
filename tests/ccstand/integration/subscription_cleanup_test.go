//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// L1: real cmd/cc-stand, HTTP, SQLite and Unix exec; synthetic records only.
// No daemon/Agent is started, and every DWS call uses the existing harness mock.
func TestSubscriptionCleanupRestartsSameProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("subscription cleanup requires Unix exec; Windows rejects restart")
	}
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	configPath := filepath.Join(dir, "config.yaml")
	dwsLog := filepath.Join(dir, "dws.log")
	dwsBin := writeFakeDWS(t, dwsLog)

	// cleanEnv inherits credentials, agent overrides and the real HOME. Keep
	// TestMain's binary builder and fake DWS, but use an allowlisted runtime env.
	env := []string{"PATH=" + filepath.Dir(dwsBin), "LANG=C", "TZ=UTC"}
	for key, value := range map[string]string{
		"HOME": filepath.Join(dir, "home"), "USERPROFILE": filepath.Join(dir, "home"),
		"XDG_CONFIG_HOME": filepath.Join(dir, "config"), "XDG_CACHE_HOME": filepath.Join(dir, "cache"),
		"XDG_DATA_HOME": filepath.Join(dir, "xdg-data"), "XDG_STATE_HOME": filepath.Join(dir, "state"),
		"APPDATA": filepath.Join(dir, "appdata"), "LOCALAPPDATA": filepath.Join(dir, "local-appdata"),
		"TMPDIR": filepath.Join(dir, "tmp"), "TMP": filepath.Join(dir, "tmp"), "TEMP": filepath.Join(dir, "tmp"),
	} {
		if err := os.MkdirAll(value, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv(key, value)
		env = append(env, key+"="+value)
	}
	for key, value := range map[string]string{"CC_STAND_CONFIG": configPath, "CC_STAND_DATA_DIR": dataDir} {
		t.Setenv(key, value)
		env = append(env, key+"="+value)
	}
	writeConfig(t, dir, dataDir, dwsBin, "127.0.0.1:0")
	cfg, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Runtime.SetScheduleEnabled(false)
	cfg.Runtime.DreamEnabled = false
	cfg.Subscriptions = nil
	const target, other = "cleanup-target", "cleanup-target-other"
	for _, sid := range []string{target, other} {
		enabled := false // Disabled subscriptions do not undergo startup ID migration.
		cfg.Subscriptions = append(cfg.Subscriptions, dingconfig.SubscriptionConfig{
			ID: sid, Name: sid, Platform: "dingtalkdws", Enabled: &enabled,
			Source: dingconfig.SourceConfig{Type: "group", Target: "synthetic-" + sid, ConversationID: "synthetic-" + sid, Profile: "corp-primary"},
			Mode:   "translate_private", SendPolicy: "approval", TriggerScope: "none", Rules: "synthetic retained rule",
		})
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("invalid cleanup fixture: %v", err)
	}
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	configBefore := cleanupReadFile(t, configPath)
	store, err := bridge.NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if store != nil {
			_ = store.Close()
		}
	})
	at := time.Now().UTC().Add(-48 * time.Hour)
	files := make(map[string][]byte)
	for _, sid := range []string{target, other} {
		message := platformapi.Message{ID: sid + "-message", Content: sid + " synthetic history", CreateTimeUnixMilli: at.UnixMilli()}
		if n, err := store.PersistMessages(sid, []platformapi.Message{message}, at.UnixMilli()); err != nil || n != 1 {
			t.Fatalf("seed messages: n=%d err=%v", n, err)
		}
		if err := store.MarkSeen(sid, message.ID); err != nil {
			t.Fatal(err)
		}
		if err := store.UpsertItem(&bridge.InboxItem{
			ID: sid + "-item", SubscriptionID: sid, Status: bridge.StatusIgnored,
			Message: message, CreatedAt: at, UpdatedAt: at,
			Events: []bridge.EventRecord{{Role: "proxy", SessionID: sid + "-historical", Content: "synthetic processing event"}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SetSessionWithRuntimeMetadata("subscription:"+sid+":proxy", sid+"-session", "synthetic-prompt", "codex", "synthetic-config"); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"memory.md", "profile.md", "style.md", "memory/session-summary.md", "memory/session-handoff.md", "archive/history.jsonl", "dreams/state.json", "AGENTS.md", "custom/keep.txt"} {
			files[filepath.Join("subscriptions", sid, name)] = []byte(sid + ":" + name)
		}
		files[filepath.Join("attachments", "dingtalkdws", sid, "synthetic.txt")] = []byte(sid + " synthetic attachment")
	}
	for name, contents := range files {
		path := filepath.Join(dataDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, contents, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "messages", target+".json")); !os.IsNotExist(err) {
		t.Fatal("unexpected legacy message file")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	addr := freeAddr(t) // Deliberately different from config's :0; exec must retain --addr.
	logPath := filepath.Join(dir, "server.log")
	output, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	cmd := exec.CommandContext(ctx, ccStandBin, "server", "--config", configPath, "--data-dir", dataDir, "--addr", addr)
	cmd.Env, cmd.Dir = env, dir
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(done) // The sole Wait goroutine owns completion.
	}()
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			_ = cmd.Process.Signal(os.Interrupt) // Only the child created above.
			shutdown, shutdownCancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer shutdownCancel()
			select {
			case <-done:
			case <-shutdown.Done():
				cancel()
				<-done
			}
		})
	}
	defer stop()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("isolated server exit: %v\noutput:\n%s", waitErr, cleanupReadFile(t, logPath))
		}
	})
	transport := &http.Transport{DisableKeepAlives: true} // No inherited proxy or old-generation connection.
	defer transport.CloseIdleConnections()
	api := cleanupTestHTTP{baseURL: "http://" + addr, client: &http.Client{Transport: transport, Timeout: time.Second}}
	checkJSON := func(method, path string, body any, authorized bool, want int, out any) {
		t.Helper()
		code, data, err := api.request(ctx, method, path, body, authorized)
		if err != nil || code != want {
			t.Fatalf("%s %s: status=%d want=%d err=%v body=%s", method, path, code, want, err, data)
		}
		if out != nil {
			if err := json.Unmarshal(data, out); err != nil {
				t.Fatalf("decode %s: %v", path, err)
			}
		}
	}
	waitForCleanupCondition(t, ctx, done, "initial readiness", func() (bool, error) {
		code, _, err := api.request(ctx, http.MethodGet, "/healthz", nil, false)
		return code == http.StatusOK, err
	})
	assertProcess := func() {
		t.Helper()
		var status struct {
			PID        int    `json:"pid"`
			App        string `json:"app"`
			DataDir    string `json:"data_dir"`
			ConfigPath string `json:"config_path"`
			Addr       string `json:"server_addr"`
		}
		checkJSON(http.MethodGet, "/api/status", nil, false, http.StatusOK, &status)
		if status.PID != cmd.Process.Pid || status.App != "cc-stand" || status.DataDir != dataDir || status.ConfigPath != configPath || status.Addr != addr {
			t.Fatalf("server identity changed: %+v, child PID=%d addr=%s", status, cmd.Process.Pid, addr)
		}
		var health struct {
			PID         int    `json:"pid"`
			Daemon      bool   `json:"daemon_running"`
			ActiveTurns int    `json:"active_turns"`
			LastPoll    string `json:"last_poll_at"`
		}
		checkJSON(http.MethodGet, "/healthz", nil, false, http.StatusOK, &health)
		if health.PID != cmd.Process.Pid || health.Daemon || health.ActiveTurns != 0 || health.LastPoll != "" {
			t.Fatalf("cleanup started a daemon/Agent or changed PID: %+v", health)
		}
	}
	assertProcess()
	var beforeItems []bridge.InboxItem
	checkJSON(http.MethodGet, "/api/inbox", nil, false, http.StatusOK, &beforeItems)
	if len(beforeItems) != 2 {
		t.Fatalf("seeded inbox count=%d, want 2", len(beforeItems))
	}
	cleanupPath := "/api/subscriptions/" + target + "/cleanup"
	checkJSON(http.MethodGet, cleanupPath, nil, false, http.StatusForbidden, nil)
	var preview struct {
		SubscriptionID   string                         `json:"subscription_id"`
		PreviewToken     string                         `json:"preview_token"`
		RequiresRestart  bool                           `json:"requires_restart"`
		RestartAvailable bool                           `json:"restart_available"`
		Blockers         []string                       `json:"blockers"`
		LatestJob        *bridge.SubscriptionCleanupJob `json:"latest_job"`
	}
	checkJSON(http.MethodGet, cleanupPath, nil, true, http.StatusOK, &preview)
	if preview.SubscriptionID != target || preview.PreviewToken == "" || !preview.RequiresRestart || !preview.RestartAvailable || len(preview.Blockers) != 0 || preview.LatestJob != nil {
		t.Fatalf("unexpected cleanup preview: %+v", preview)
	}
	body := map[string]any{
		"categories": []string{bridge.SubscriptionCleanupMessages, bridge.SubscriptionCleanupProcessing, bridge.SubscriptionCleanupMemory, bridge.SubscriptionCleanupAttachments, bridge.SubscriptionCleanupAgentSessions, bridge.SubscriptionCleanupBackups},
		"confirmed":  true, "allow_restart": true, "preview_token": preview.PreviewToken, "request_id": "cleanup-integration-1",
	}
	for _, consent := range []string{"confirmed", "allow_restart"} {
		body[consent] = false
		checkJSON(http.MethodPost, cleanupPath, body, true, http.StatusBadRequest, nil)
		body[consent] = true
	}
	// Denials and preview must neither queue a job nor mutate any seeded data.
	checkJSON(http.MethodGet, cleanupPath, nil, true, http.StatusOK, &preview)
	if preview.LatestJob != nil {
		t.Fatalf("denied request queued cleanup: %+v", preview.LatestJob)
	}
	for name, contents := range files {
		cleanupAssertFile(t, filepath.Join(dataDir, name), contents)
	}
	for _, sid := range []string{target, other} {
		var page struct {
			Messages []platformapi.Message `json:"messages"`
		}
		checkJSON(http.MethodGet, "/api/subscriptions/"+sid+"/messages?local_only=true", nil, false, http.StatusOK, &page)
		if len(page.Messages) != 1 || page.Messages[0].Content != sid+" synthetic history" {
			t.Fatal("denied request changed messages")
		}
	}
	cleanupAssertFile(t, configPath, configBefore)
	var afterDenied []bridge.InboxItem
	checkJSON(http.MethodGet, "/api/inbox", nil, false, http.StatusOK, &afterDenied)
	// Equal timestamps do not define inbox order.
	sort.Slice(beforeItems, func(i, j int) bool { return beforeItems[i].ID < beforeItems[j].ID })
	sort.Slice(afterDenied, func(i, j int) bool { return afterDenied[i].ID < afterDenied[j].ID })
	if !reflect.DeepEqual(beforeItems, afterDenied) {
		t.Fatalf("denied cleanup changed processing records: before=%+v after=%+v", beforeItems, afterDenied)
	}

	eventsRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, api.baseURL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	events, err := (&http.Client{Transport: transport}).Do(eventsRequest)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Body.Close()
	if events.StatusCode != http.StatusOK || events.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("event stream was not established: %d", events.StatusCode)
	}
	eventsDone := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, events.Body)
		eventsDone <- err
	}()
	select {
	case err := <-eventsDone:
		t.Fatalf("event stream ended before cleanup: %v", err)
	default:
	}
	var queued bridge.SubscriptionCleanupJob
	checkJSON(http.MethodPost, cleanupPath, body, true, http.StatusAccepted, &queued)
	if queued.Status != "queued" || queued.ShutdownConfirmed || !queued.RequiresRestart || queued.ID != body["request_id"] || queued.SubscriptionID != target {
		t.Fatalf("unexpected accepted job: %+v", queued)
	}
	var completed bridge.SubscriptionCleanupJob
	jobPath := cleanupPath + "/" + queued.ID
	waitForCleanupCondition(t, ctx, done, "cleanup terminal result after exec", func() (bool, error) {
		code, data, err := api.request(ctx, http.MethodGet, jobPath, nil, true)
		if err != nil || code != http.StatusOK {
			return false, fmt.Errorf("result status=%d: %v", code, err)
		}
		if err := json.Unmarshal(data, &completed); err != nil {
			return false, err
		}
		return completed.Status != "queued" && completed.Status != "running", nil
	})
	if completed.Status != "partial" || !completed.ShutdownConfirmed || completed.RequiresRestart || completed.Error != "" || completed.RequestID != queued.RequestID || !completed.CreatedAt.Equal(queued.CreatedAt) || !completed.Cutoff.Equal(queued.Cutoff) {
		t.Fatalf("cleanup did not safely finish: %+v", completed)
	}
	select {
	case err := <-eventsDone:
		if err != nil {
			t.Fatalf("event stream did not close gracefully: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("event stream survived the process restart")
	}
	results := map[string]string{}
	for _, result := range completed.Results {
		if _, duplicate := results[result.Category]; duplicate {
			t.Fatalf("duplicate category result: %+v", result)
		}
		results[result.Category] = result.Status
	}
	wantResults := map[string]string{"messages": "completed", "processing": "completed", "memory": "completed", "attachments": "partial", "agent_sessions": "partial", "backups": "completed"}
	if !reflect.DeepEqual(results, wantResults) {
		t.Fatalf("category results=%v, want %v", results, wantResults)
	}
	assertProcess()
	var afterCleanup []bridge.InboxItem
	checkJSON(http.MethodGet, "/api/inbox", nil, false, http.StatusOK, &afterCleanup)
	if len(afterCleanup) != 1 || afterCleanup[0].SubscriptionID != other {
		t.Fatalf("restarted Engine retained target or lost other inbox: %+v", afterCleanup)
	}
	for _, item := range beforeItems {
		if item.SubscriptionID == other && !reflect.DeepEqual(afterCleanup[0], item) {
			t.Fatal("restarted Engine changed other processing record")
		}
	}
	checkJSON(http.MethodGet, jobPath, nil, false, http.StatusForbidden, nil)
	ledgerPath := filepath.Join(dataDir, "subscription-cleanup.json")
	ledgerBefore := cleanupReadFile(t, ledgerPath)
	// The old generation's preview is intentionally reused: request ID replay
	// must return the durable result, not need a fresh token or schedule exec.
	for i := 0; i < 2; i++ {
		var replay bridge.SubscriptionCleanupJob
		checkJSON(http.MethodGet, jobPath, nil, true, http.StatusOK, &replay)
		if !reflect.DeepEqual(replay, completed) {
			t.Fatal("repeated result query changed the durable result")
		}
		checkJSON(http.MethodPost, cleanupPath, body, true, http.StatusOK, &replay)
		if !reflect.DeepEqual(replay, completed) {
			t.Fatal("idempotent POST changed the durable result")
		}
	}
	// Observe health through a bounded polling window longer than the scheduled
	// restart delay. Same PID alone cannot detect an erroneous second exec.
	stable, stableCancel := context.WithTimeout(ctx, time.Second)
	defer stableCancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
observe:
	for {
		select {
		case <-stable.Done():
			break observe
		case <-done:
			t.Fatal("server exited after idempotent POST")
		case <-ticker.C:
			assertProcess()
		}
	}
	if ctx.Err() != nil {
		t.Fatal(ctx.Err())
	}
	stop()
	if waitErr != nil {
		t.Fatalf("isolated server failed to exit cleanly: %v", waitErr)
	}
	if starts := bytes.Count(cleanupReadFile(t, logPath), []byte("cc-stand server listening")); starts != 2 {
		t.Fatalf("server startup count=%d, want initial startup plus one exec", starts)
	}
	cleanupAssertFile(t, ledgerPath, ledgerBefore)
	cleanupAssertFile(t, configPath, configBefore)
	for name, contents := range files {
		preserved := strings.HasPrefix(name, filepath.Join("subscriptions", other)+string(os.PathSeparator)) || strings.HasPrefix(name, filepath.Join("attachments", "dingtalkdws", other)+string(os.PathSeparator)) || strings.HasSuffix(name, "AGENTS.md") || strings.HasSuffix(name, filepath.Join("custom", "keep.txt"))
		path := filepath.Join(dataDir, name)
		if preserved {
			cleanupAssertFile(t, path, contents)
		} else if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("target file survived cleanup: %s: %v", name, err)
		}
	}
	// Reopen only after our process exits: use the public Store, never bypass
	// the data-dir lock, and verify both archived records and retained fences.
	store, err = bridge.NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(store.LoadMessages(target, 0, 0, 10)) != 0 || store.Item(target+"-item") != nil || store.Session("subscription:"+target+":proxy") != "" {
		t.Fatal("target messages, processing records or session binding survived")
	}
	if messages := store.LoadMessages(other, 0, 0, 10); len(messages) != 1 || messages[0].Content != other+" synthetic history" {
		t.Fatalf("other subscription messages changed: %+v", messages)
	}
	for _, item := range beforeItems {
		if item.SubscriptionID == other && !reflect.DeepEqual(store.Item(item.ID), &item) {
			t.Fatal("other subscription processing record changed")
		}
	}
	if store.Session("subscription:"+other+":proxy") != other+"-session" || !store.Seen(target, target+"-message") || store.SubscriptionCleanupCutoff(target).UnixMilli() != completed.Cutoff.UnixMilli() || !store.SubscriptionCleanupCutoff(other).IsZero() {
		t.Fatal("cleanup lost another session, dedup evidence or cutoff isolation")
	}
	job, err := store.SubscriptionCleanupJob(target, queued.ID)
	if err != nil || !reflect.DeepEqual(job, &completed) {
		t.Fatalf("durable result changed after reopening: %+v err=%v", job, err)
	}
	calls := string(cleanupReadFile(t, dwsLog))
	if !strings.Contains(calls, "profile list") || !strings.Contains(calls, "contact user get-self") {
		t.Fatalf("expected startup calls did not reach fake DWS: %s", calls)
	}
	for _, line := range strings.Split(strings.TrimSpace(calls), "\n") {
		if !strings.Contains(line, "profile list") && !strings.Contains(line, "contact user get-self") && !strings.Contains(line, "contact user search") && !strings.Contains(line, "chat message list-unread-conversations") {
			t.Fatalf("unexpected DWS call with daemon stopped: %s", line)
		}
	}
}

type cleanupTestHTTP struct {
	baseURL string
	client  *http.Client
}

func (c cleanupTestHTTP) request(ctx context.Context, method, path string, input any, authorized bool) (int, []byte, error) {
	var body bytes.Buffer
	if input != nil {
		if err := json.NewEncoder(&body).Encode(input); err != nil {
			return 0, nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, &body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if authorized {
		req.Header.Set("Origin", c.baseURL)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}

func waitForCleanupCondition(t *testing.T, parent context.Context, done <-chan struct{}, description string, ready func() (bool, error)) {
	t.Helper()
	// Match the harness's 30-second readiness budget, with cancellation and a
	// process-exit check rather than a fixed sleep around the exec handoff.
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	var lastErr error
	for {
		ok, err := ready()
		lastErr = err
		if ok && err == nil {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s: %v (last response: %v)", description, ctx.Err(), lastErr)
		case <-done:
			t.Fatalf("server exited while waiting for %s (last response: %v)", description, lastErr)
		case <-ticker.C:
		}
	}
}

func cleanupReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func cleanupAssertFile(t *testing.T, path string, want []byte) {
	t.Helper()
	if !bytes.Equal(cleanupReadFile(t, path), want) {
		t.Fatalf("file changed: %s", path)
	}
}
