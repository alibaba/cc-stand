//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise the built binary and owner-only HTTP API. The daemon stays off,
// so creating a wake must not launch any real Agent or external action.
func TestContinuationOwnerCLISchedulesAndCancels(t *testing.T) {
	dir := t.TempDir()
	dataDir, addr := filepath.Join(dir, "data"), freeAddr(t)
	config := writeConfig(t, dir, dataDir, writeFakeDWS(t, filepath.Join(dir, "dws.log")), addr)
	t.Setenv("CC_STAND_OWNER_CONTROL_TOKEN", rand.Text()+rand.Text())
	t.Setenv("CC_STAND_ADDR", addr)
	t.Setenv("CC_STAND_PROXY_SUBSCRIPTION_ID", "")
	t.Setenv("CC_STAND_PROXY_TURN_CAPABILITY", "")
	t.Setenv("CC_STAND_EXEC_ID", "")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var log bytes.Buffer
	cmd := exec.CommandContext(ctx, ccStandBin, "server", "--config", config, "--data-dir", dataDir, "--addr", addr)
	cmd.Env, cmd.Stdout, cmd.Stderr = cleanEnv(config, dataDir), &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	baseURL := "http://" + addr
	waitForHTTP(t, baseURL+"/healthz", &log)
	run := func(body string, dst any, args ...string) {
		t.Helper()
		c := exec.CommandContext(ctx, ccStandBin, append([]string{"continuation"}, args...)...)
		c.Env = cleanEnv(config, dataDir)
		c.Stdin = strings.NewReader(body)
		var out, stderr bytes.Buffer
		c.Stdout, c.Stderr = &out, &stderr
		if err := c.Run(); err != nil {
			t.Fatalf("continuation %s failed: %v, %s", args[0], err, stderr.String())
		}
		if err := json.Unmarshal(out.Bytes(), dst); err != nil {
			t.Fatal(err)
		}
	}
	var list struct {
		Targets []struct {
			CCID string `json:"cc_id"`
		} `json:"targets"`
	}
	run("", &list, "targets")
	var id string
	for _, target := range list.Targets {
		if target.CCID != "" {
			id = target.CCID
			break
		}
	}
	if id == "" {
		t.Fatal("expected an automatically created conversation CC")
	}
	type receipt struct {
		ID        string `json:"id"`
		Kind      string `json:"kind"`
		Status    string `json:"status"`
		Duplicate bool   `json:"duplicate"`
	}
	var first, repeat, cancelled receipt
	create := []string{"wake", "--from-cc", id, "--after", "10m", "--request-id", "build-42", "--stdin"}
	run("检查构建 42", &first, create...)
	run("检查构建 42", &repeat, create...)
	if !strings.HasPrefix(first.ID, "cont_") || first.Kind != "wake" || first.Status != "scheduled" || first.Duplicate || repeat.ID != first.ID || !repeat.Duplicate {
		t.Fatal("expected one stable scheduled event")
	}
	var activity struct {
		Entries []receipt `json:"entries"`
	}
	getJSON(t, baseURL+"/api/continuations", &activity)
	if len(activity.Entries) != 1 || activity.Entries[0].ID != first.ID || activity.Entries[0].Kind != first.Kind {
		t.Fatal("web activity did not see the scheduled wake")
	}
	run("", &cancelled, "cancel", "--id", first.ID)
	if cancelled.Status != "cancelled" {
		t.Fatal("no cancellation acknowledgement")
	}
	run("", &activity, "pending")
	if len(activity.Entries) != 0 {
		t.Fatal("cancelled event is still pending")
	}
}
