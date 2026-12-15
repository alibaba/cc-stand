package codex

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"

	_ "modernc.org/sqlite"
)

const (
	codexAppQueueOutputLimit    = 16 * 1024
	codexAppQueueRequestTimeout = 20 * time.Second
)

var codexAppQueueReceiptPattern = regexp.MustCompile(`^Queued message ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) for thread (\S+)$`)

// QueueAppTurn appends through the official CLI's shared native QueueStore.
// It never resumes a thread, launches an app-server, or writes SQLite itself.
func (a *Agent) QueueAppTurn(ctx context.Context, sessionID, eventID, prompt string) (agentruntime.AppTurnReceipt, error) {
	input, err := codexAppEventInput(eventID, prompt)
	if err != nil {
		return agentruntime.AppTurnReceipt{State: "unknown"}, err
	}
	ctx, cancel := context.WithTimeout(ctx, codexAppQueueRequestTimeout)
	defer cancel()
	cfg := a.appSessionConfig()
	_, _, state, closeClient, err := openCodexAppSession(ctx, sessionID, cfg.workDir, cfg.codexHome)
	if err != nil {
		return agentruntime.AppTurnReceipt{State: "unknown"}, err
	}
	defer closeClient()
	if codexAppSessionState(state) == "blocked" {
		return agentruntime.AppTurnReceipt{State: "unknown"}, errors.New("codex App thread is unavailable for queueing")
	}
	existing, err := findCodexAppEventAndQueue(ctx, state, cfg.codexHome, sessionID, input)
	if err != nil || existing.State == "accepted" || existing.State == "queued" {
		return existing, err
	}
	// A remote override would select a different owner rather than the shared
	// local QueueStore verified above. It is not this optional capability.
	for _, arg := range cfg.cliExtraArgs {
		if arg == "--remote" || strings.HasPrefix(arg, "--remote=") {
			return agentruntime.AppTurnReceipt{State: "busy"}, nil
		}
	}
	help, _, helpErr := runCodexAppQueueCLI(ctx, cfg, "queue", "--help")
	if helpErr != nil || !bytes.Contains(help, []byte("--thread")) || !bytes.Contains(help, []byte("--message")) {
		// Only a read-only capability probe ran. No queue write was attempted,
		// so the caller may retain its existing local waiting queue.
		return agentruntime.AppTurnReceipt{State: "busy"}, nil
	}
	output, started, err := runCodexAppQueueCLI(ctx, cfg, "queue", "--thread", strings.TrimSpace(sessionID), "--message", input)
	if err != nil {
		if !started {
			return agentruntime.AppTurnReceipt{State: "busy"}, nil
		}
		return agentruntime.AppTurnReceipt{State: "unknown"}, errors.New("codex App queue command outcome is unknown")
	}
	queueID := parseCodexAppQueueReceipt(output, strings.TrimSpace(sessionID))
	if queueID == "" {
		return agentruntime.AppTurnReceipt{State: "unknown"}, errors.New("codex App queue command did not return an exact receipt")
	}
	// An exit code alone is not evidence. Verify the provider's actual ID,
	// exact thread and complete original input in its own read-only store.
	queued, err := findCodexNativeQueueEvent(ctx, cfg.codexHome, sessionID, input)
	if err != nil || queued.QueueID != queueID {
		return agentruntime.AppTurnReceipt{State: "unknown"}, errors.New("codex App queue receipt could not be reconciled")
	}
	return queued, nil
}

func findCodexAppEventAndQueue(ctx context.Context, state codexDesktopConversationState, codexHome, sessionID, input string) (agentruntime.AppTurnReceipt, error) {
	turn, err := findCodexAppEvent(state, input)
	if err != nil {
		return agentruntime.AppTurnReceipt{State: "unknown"}, err
	}
	queued, err := findCodexNativeQueueEvent(ctx, codexHome, sessionID, input)
	if err != nil {
		return agentruntime.AppTurnReceipt{State: "unknown"}, err
	}
	if turn.State == "accepted" && queued.State == "queued" {
		return agentruntime.AppTurnReceipt{State: "unknown"}, errors.New("codex App event matches both a turn and a pending queue item")
	}
	if turn.State == "accepted" {
		return turn, nil
	}
	return queued, nil
}

func findCodexNativeQueueEvent(ctx context.Context, codexHome, sessionID, input string) (agentruntime.AppTurnReceipt, error) {
	unknown := agentruntime.AppTurnReceipt{State: "unknown"}
	path := filepath.Join(resolveCodexHomeDir(codexHome), "queue_1.sqlite")
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return unknown, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return unknown, errors.New("codex App native queue store is unavailable")
	}
	dsn := (&url.URL{Scheme: "file", Path: path}).String() + "?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(1000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return unknown, errors.New("codex App native queue store could not be opened read-only")
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	// SQL filters by exact thread and text before any payload crosses into the
	// adapter. UserInput and its one-text shape are validated again below.
	rows, err := db.QueryContext(ctx, `SELECT id, payload_json FROM queued_items
		WHERE thread_id = ? AND CASE WHEN json_valid(payload_json)
		THEN json_extract(payload_json, '$.UserInput.content[0].text') END = ?`, strings.TrimSpace(sessionID), input)
	if err != nil {
		return unknown, errors.New("codex App native queue query failed")
	}
	defer rows.Close()
	queueID := ""
	for rows.Next() {
		var id, payload string
		if err := rows.Scan(&id, &payload); err != nil {
			return unknown, errors.New("codex App native queue row could not be read")
		}
		var item struct {
			UserInput *struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"UserInput"`
		}
		if json.Unmarshal([]byte(payload), &item) != nil || item.UserInput == nil || len(item.UserInput.Content) != 1 ||
			item.UserInput.Content[0].Type != "text" || item.UserInput.Content[0].Text != input || strings.TrimSpace(id) == "" {
			continue
		}
		if queueID != "" {
			return unknown, errors.New("codex App event matches multiple native queue items")
		}
		queueID = id
	}
	if err := rows.Err(); err != nil {
		return unknown, errors.New("codex App native queue read did not complete")
	}
	if queueID == "" {
		return unknown, nil
	}
	return agentruntime.AppTurnReceipt{State: "queued", QueueID: queueID}, nil
}

func parseCodexAppQueueReceipt(output []byte, sessionID string) string {
	queueID := ""
	for _, line := range strings.Split(string(output), "\n") {
		match := codexAppQueueReceiptPattern.FindStringSubmatch(strings.TrimSpace(line))
		// Official CLI receipts end their sentence with a period. Keep the
		// legacy punctuation-free form, but still require an exact whole ID.
		if len(match) != 3 || (match[2] != sessionID && match[2] != sessionID+".") {
			continue
		}
		if queueID != "" {
			return ""
		}
		queueID = match[1]
	}
	return queueID
}

type codexAppQueueOutput struct{ bytes.Buffer }

func (b *codexAppQueueOutput) Write(p []byte) (int, error) {
	n := len(p)
	if remaining := codexAppQueueOutputLimit - b.Len(); remaining > 0 {
		_, _ = b.Buffer.Write(p[:min(len(p), remaining)])
	}
	return n, nil
}

func runCodexAppQueueCLI(ctx context.Context, cfg sessionStartConfig, args ...string) ([]byte, bool, error) {
	bin := strings.TrimSpace(cfg.cliBin)
	if bin == "" {
		bin = "codex"
	}
	cmd := exec.CommandContext(ctx, bin, append(append([]string(nil), cfg.cliExtraArgs...), args...)...)
	cmd.Dir = cfg.workDir
	cmd.Env = agentruntime.MergeEnv(os.Environ(), append(append([]string(nil), cfg.extraEnv...), "CODEX_HOME="+cfg.codexHome))
	prepareCmdForKill(cmd)
	cmd.Cancel = func() error { return forceKillCmd(cmd) }
	cmd.WaitDelay = time.Second
	var output codexAppQueueOutput
	cmd.Stdout, cmd.Stderr = &output, io.Discard
	if err := cmd.Start(); err != nil {
		return nil, false, errors.New("codex App queue CLI did not start")
	}
	err := cmd.Wait()
	_ = forceKillCmd(cmd)
	if err != nil {
		return nil, true, errors.New("codex App queue CLI failed")
	}
	return output.Bytes(), true, nil
}

var _ agentruntime.AppSessionQueuer = (*Agent)(nil)
