//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise the actual console and model wire formats, without using a real
// account, provider or agent. Stop before the aggregation window elapses.
func TestServerSemanticMatcherActivityAndRetry(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model    string
			Messages []struct{ Content string }
		}
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer test-only" ||
			json.NewDecoder(r.Body).Decode(&body) != nil || body.Model != "router-test" || len(body.Messages) != 2 ||
			!strings.Contains(body.Messages[1].Content, "hello from fake dws") ||
			!strings.Contains(body.Messages[1].Content, "greetings") {
			t.Error("unexpected router request")
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if calls.Add(1) == 1 {
			select {
			case <-r.Context().Done():
				return
			case <-release:
			}
			http.Error(w, "synthetic rejection", http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"{\"matches\":[{\"ref\":\"r1\",\"context_refs\":[]}]}"}}]}`)
	}))
	defer router.Close()

	dir := t.TempDir()
	dataDir, logPath, addr := filepath.Join(dir, "data"), filepath.Join(dir, "dws.log"), freeAddr(t)
	configPath := writeConfig(t, dir, dataDir, writeFakeDWS(t, logPath), addr)
	cfg, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	config := strings.NewReplacer("message_process_delay: 10ms", "message_process_delay: 2m",
		"listen_interval: 1s", "listen_interval: 1m",
		"agents: {}", `agents:
  subscription_proxy:
    type: codex
  execution:
    type: codex
  semantic_matcher:
    type: api_only
    model: router-test
    api_key: test-only
    base_url: `+yamlQuote(router.URL)).Replace(string(cfg))
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var output bytes.Buffer
	cmd := exec.CommandContext(ctx, ccStandBin, "server", "--config", configPath, "--data-dir", dataDir, "--addr", addr)
	cmd.Env = append(cleanEnv(configPath, dataDir), "HOME="+dir, "PATH=/bin:/usr/bin")
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	base := "http://" + addr
	waitForHTTP(t, base+"/healthz", &output)
	var rules struct{ CC []map[string]any }
	getJSON(t, base+"/api/cc?source_kind=conversation&takeover=true", &rules)
	if len(rules.CC) != 1 {
		t.Fatalf("expected one takeover, got %d", len(rules.CC))
	}
	rule := rules.CC[0]
	id := rule["id"].(string)
	rule["when"] = map[string]any{"trigger_scope": "all", "semantic_trigger": map[string]string{"description": "greetings"}}
	payload, err := json.Marshal(rule)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPut, base+"/api/cc/"+id, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update CC: HTTP %d", resp.StatusCode)
	}

	type decision struct {
		ID, Status, Stage string
		ErrorKind         string `json:"error_kind"`
		Retryable         bool
	}
	await := func(stage string) decision {
		t.Helper()
		var last decision
		for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
			var list struct{ Routing map[string][]decision }
			getJSON(t, base+"/api/cc", &list)
			if rows := list.Routing[id]; len(rows) == 1 {
				last = rows[0]
				if last.Stage == stage {
					return last
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("waiting for %s, last=%+v calls=%d", stage, last, calls.Load())
		return decision{}
	}
	postJSON(t, base+"/api/daemon/start", nil, nil)
	progress := await("evaluating")
	close(release)
	failed := await("failed")
	if progress.Status != "routing" || failed.ID != progress.ID || !failed.Retryable || failed.ErrorKind != "auth" || calls.Load() != 1 {
		t.Fatalf("unexpected retry state: %+v -> %+v calls=%d", progress, failed, calls.Load())
	}
	postJSON(t, base+"/api/cc/"+id+"/retry-route", map[string]string{"route_id": failed.ID}, nil)
	matched := await("aggregating")
	if matched.Status != "matched" || matched.ID == failed.ID || matched.Retryable || calls.Load() != 2 {
		t.Fatalf("unexpected result: %+v calls=%d", matched, calls.Load())
	}
	postJSON(t, base+"/api/daemon/stop", nil, nil)
	if log, err := os.ReadFile(logPath); err != nil || bytes.Contains(log, []byte("chat message send")) {
		t.Fatalf("unexpected send or unreadable fixture log: %v", err)
	}
}
