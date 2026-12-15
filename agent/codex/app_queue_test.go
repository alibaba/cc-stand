//go:build !windows

package codex

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fakeCodexNativeQueueID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"

func TestCodexAppQueueOfficialSentenceReceipt(t *testing.T) {
	s, a, _ := newFakeCodexNativeQueue(t, "receipt-period")
	receipt, err := a.QueueAppTurn(context.Background(), s.threadID, "event", "合成官方句号收据")
	if err != nil || receipt.State != "queued" || receipt.QueueID != fakeCodexNativeQueueID {
		t.Fatalf("official CLI receipt = %+v, %v", receipt, err)
	}
	s.waitClosed(t)
}

func TestCodexAppQueueReceiptParserRequiresExactSentence(t *testing.T) {
	for _, tc := range []struct {
		name, suffix string
		want         bool
	}{
		{"official-period", "synthetic-thread.\n", true},
		{"legacy-no-period", "synthetic-thread\n", true},
		{"wrong-thread", "synthetic-thread-other.\n", false},
		{"thread-prefix", "other-synthetic-thread.\n", false},
		{"extra-period", "synthetic-thread..\n", false},
		{"extra-text", "synthetic-thread. ignored\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := []byte("Queued message " + fakeCodexNativeQueueID + " for thread " + tc.suffix)
			got := parseCodexAppQueueReceipt(output, "synthetic-thread")
			if (got == fakeCodexNativeQueueID) != tc.want {
				t.Fatalf("receipt matched=%t, want=%t", got != "", tc.want)
			}
		})
	}
	output := "Queued message " + fakeCodexNativeQueueID + " for thread synthetic-thread.\n"
	if parseCodexAppQueueReceipt([]byte(output+output), "synthetic-thread") != "" {
		t.Fatal("multiple receipts must remain ambiguous")
	}
}

func TestCodexAppQueueBusyUsesOfficialCLIAndNativeReceipt(t *testing.T) {
	s, a, log := newFakeCodexNativeQueue(t, "success")
	s.mu.Lock()
	s.status = "active"
	s.mu.Unlock()
	a.configEnv = append(a.configEnv, "CODEX_HOME="+t.TempDir(), "CC_STAND_QUEUE_CONFIG=config")
	a.sessionEnv = []string{"CC_STAND_QUEUE_SESSION=session"}
	prompt := "  合成排队输入\n保留正文与空白。\n"
	receipt, err := a.QueueAppTurn(context.Background(), s.threadID, "event-native", prompt)
	if err != nil || receipt.State != "queued" || receipt.QueueID != fakeCodexNativeQueueID || receipt.TurnID != "" {
		t.Fatalf("QueueAppTurn = %+v, %v", receipt, err)
	}
	s.waitClosed(t)
	calls := readFakeCodexQueueCalls(t, log)
	if len(calls) != 2 || calls[0].Command != "help" || calls[1].Command != "queue" || canonicalCodexCWD(calls[1].CWD) != canonicalCodexCWD(s.workDir) || canonicalCodexCWD(calls[1].Home) != canonicalCodexCWD(s.home) || calls[1].Config != "config" || calls[1].Session != "session" || !calls[1].Extra {
		t.Fatalf("CLI configuration or command routing changed: %+v", calls)
	}
	input, _ := codexAppEventInput("event-native", prompt)
	if calls[1].ThreadID != s.threadID || calls[1].Input != input {
		t.Fatal("CLI did not preserve the exact thread and canonical complete input")
	}
	found, err := a.FindAppTurn(context.Background(), s.threadID, "event-native", prompt)
	if err != nil || found != receipt {
		t.Fatalf("native queue reconciliation = %+v, %v", found, err)
	}
	s.waitClosed(t)
	replayed, err := a.QueueAppTurn(context.Background(), s.threadID, "event-native", prompt)
	if err != nil || replayed != receipt || len(readFakeCodexQueueCalls(t, log)) != 2 {
		t.Fatalf("repeated event created another CLI write: %+v %v", replayed, err)
	}
	s.waitClosed(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.starts != 0 || s.status != "active" || s.unexpectedMethod != "" {
		t.Fatalf("native queue resumed, steered or cancelled App: starts=%d status=%s method=%s", s.starts, s.status, s.unexpectedMethod)
	}
}

func TestCodexAppQueueUnavailableOwnerAndCWDNeverInvokeCLI(t *testing.T) {
	for _, wrongCWD := range []bool{false, true} {
		t.Run(fmt.Sprint(wrongCWD), func(t *testing.T) {
			s, a, log := newFakeCodexNativeQueue(t, "success")
			if wrongCWD {
				a.workDir = t.TempDir()
			} else {
				_ = s.listener.Close()
			}
			receipt, err := a.QueueAppTurn(context.Background(), s.threadID, "event", "合成正文")
			if err == nil || receipt.State != "unknown" || len(readFakeCodexQueueCalls(t, log)) != 0 {
				t.Fatalf("failed owner verification invoked CLI: %+v %v", receipt, err)
			}
		})
	}
}

func TestCodexAppQueueUnsupportedCLIProvesNoWrite(t *testing.T) {
	s, a, log := newFakeCodexNativeQueue(t, "unsupported")
	receipt, err := a.QueueAppTurn(context.Background(), s.threadID, "event", "合成正文")
	if err != nil || receipt.State != "busy" || receipt.QueueID != "" {
		t.Fatalf("unsupported queue capability = %+v %v", receipt, err)
	}
	s.waitClosed(t)
	calls := readFakeCodexQueueCalls(t, log)
	if len(calls) != 1 || calls[0].Command != "help" {
		t.Fatalf("unsupported CLI was used to write: %+v", calls)
	}
}

func TestCodexAppQueueLostResponseReconcilesWithoutSecondWrite(t *testing.T) {
	for _, mode := range []string{"bad-response", "fail-after-commit"} {
		t.Run(mode, func(t *testing.T) {
			s, a, log := newFakeCodexNativeQueue(t, mode)
			prompt := "不可出现在错误中的合成正文"
			receipt, err := a.QueueAppTurn(context.Background(), s.threadID, "event", prompt)
			if err == nil || receipt.State != "unknown" || strings.Contains(err.Error(), prompt) {
				t.Fatalf("unproven command result = %+v %v", receipt, err)
			}
			s.waitClosed(t)
			found, err := a.FindAppTurn(context.Background(), s.threadID, "event", prompt)
			if err != nil || found.State != "queued" || found.QueueID != fakeCodexNativeQueueID || len(readFakeCodexQueueCalls(t, log)) != 2 {
				t.Fatalf("read-only reconciliation = %+v %v", found, err)
			}
			s.waitClosed(t)
		})
	}
}

func TestCodexAppQueueCancellationAfterCommitOnlyFindsQueue(t *testing.T) {
	s, a, log := newFakeCodexNativeQueue(t, "hold-after-commit")
	ackPath := filepath.Join(s.home, "queue-test-ack.sock")
	listener, err := net.Listen("unix", ackPath)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	a.configEnv = append(a.configEnv, "CC_STAND_QUEUE_ACK="+ackPath)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		receipt, err := a.QueueAppTurn(ctx, s.threadID, "event", "合成取消测试")
		if err == nil || receipt.State != "unknown" {
			t.Errorf("cancelled queue = %+v %v", receipt, err)
		}
	}()
	_ = listener.(*net.UnixListener).SetDeadline(time.Now().Add(5 * time.Second))
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ack := make([]byte, 1)
	if _, err := conn.Read(ack); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled CLI did not exit")
	}
	s.waitClosed(t)
	found, err := a.FindAppTurn(context.Background(), s.threadID, "event", "合成取消测试")
	if err != nil || found.State != "queued" || len(readFakeCodexQueueCalls(t, log)) != 2 {
		t.Fatalf("cancelled successful write was lost or repeated: %+v %v", found, err)
	}
	s.waitClosed(t)
}

func TestCodexAppQueueReceiptRequiresUniqueExactNativeRow(t *testing.T) {
	for _, mode := range []string{"wrong-thread", "wrong-input", "duplicate", "wrong-receipt"} {
		t.Run(mode, func(t *testing.T) {
			s, a, _ := newFakeCodexNativeQueue(t, mode)
			receipt, err := a.QueueAppTurn(context.Background(), s.threadID, "event", " 合成原文\n")
			if err == nil || receipt.State != "unknown" || receipt.TurnID != "" || receipt.QueueID != "" {
				t.Fatalf("unverified native receipt became accepted: %+v %v", receipt, err)
			}
			s.waitClosed(t)
		})
	}
}

func TestCodexAppFindQueueAndTurnAmbiguityAndNativeConsumption(t *testing.T) {
	s, a, log := newFakeCodexNativeQueue(t, "success")
	input, _ := codexAppEventInput("event", "合成原文")
	insertFakeCodexNativeQueue(t, s.home, fakeCodexNativeQueueID, s.threadID, input)
	s.mu.Lock()
	s.turns = map[string]any{"turn": map[string]any{"turnId": "synthetic-consumed-turn", "params": map[string]any{"input": []any{map[string]any{"type": "text", "text": input}}}}}
	s.mu.Unlock()
	found, err := a.FindAppTurn(context.Background(), s.threadID, "event", "合成原文")
	if err == nil || found.State != "unknown" {
		t.Fatalf("queue plus turn was not ambiguous: %+v %v", found, err)
	}
	s.waitClosed(t)
	if _, err := a.QueueAppTurn(context.Background(), s.threadID, "event", "合成原文"); err == nil || len(readFakeCodexQueueCalls(t, log)) != 0 {
		t.Fatal("ambiguous event was queued again")
	}
	s.waitClosed(t)
	db := openFakeCodexNativeQueue(t, s.home)
	if _, err := db.Exec("DELETE FROM queued_items WHERE id = ?", fakeCodexNativeQueueID); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	found, err = a.FindAppTurn(context.Background(), s.threadID, "event", "合成原文")
	if err != nil || found.State != "accepted" || found.TurnID != "synthetic-consumed-turn" || found.QueueID != "" {
		t.Fatalf("consumed native queue did not map exact turn: %+v %v", found, err)
	}
	s.waitClosed(t)
	s.mu.Lock()
	s.turns = nil
	s.mu.Unlock()
	found, err = a.FindAppTurn(context.Background(), s.threadID, "event", "合成原文")
	if err != nil || found.State != "unknown" {
		t.Fatalf("disappeared queue without exact turn became retryable: %+v %v", found, err)
	}
	s.waitClosed(t)
}

func TestCodexAppIdleDeliverDoesNotDuplicateNativeQueue(t *testing.T) {
	s, a, log := newFakeCodexNativeQueue(t, "success")
	input, _ := codexAppEventInput("event", "合成已排队正文")
	insertFakeCodexNativeQueue(t, s.home, fakeCodexNativeQueueID, s.threadID, input)
	receipt, err := a.DeliverAppTurn(context.Background(), s.threadID, "event", "合成已排队正文")
	if err != nil || receipt.State != "queued" || receipt.QueueID != fakeCodexNativeQueueID || len(readFakeCodexQueueCalls(t, log)) != 0 {
		t.Fatalf("idle direct delivery duplicated queued input: %+v %v", receipt, err)
	}
	s.waitClosed(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.starts != 0 {
		t.Fatal("a second App turn was started for an existing queue item")
	}
}

func TestCodexAppFindNativeQueueRequiresSingleTextExactInput(t *testing.T) {
	s, a, _ := newFakeCodexNativeQueue(t, "success")
	input, _ := codexAppEventInput("event", "  合成原文\n")
	db := openFakeCodexNativeQueue(t, s.home)
	defer db.Close()
	for _, tc := range []struct {
		name, thread, text string
		content            []map[string]any
	}{
		{name: "other-thread", thread: "different-thread", text: input},
		{name: "truncated", thread: s.threadID, text: input[:len(input)-1]},
		{name: "extra-input", thread: s.threadID, content: []map[string]any{{"type": "text", "text": input}, {"type": "text", "text": "extra"}}},
		{name: "non-text", thread: s.threadID, content: []map[string]any{{"type": "image", "text": input}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := tc.content
			if content == nil {
				content = []map[string]any{{"type": "text", "text": tc.text}}
			}
			payload, _ := json.Marshal(map[string]any{"UserInput": map[string]any{"content": content}})
			if _, err := db.Exec("INSERT INTO queued_items VALUES (?, ?, ?, 0, 1, 1)", tc.name, tc.thread, string(payload)); err != nil {
				t.Fatal(err)
			}
			found, err := a.FindAppTurn(context.Background(), s.threadID, "event", "  合成原文\n")
			if err != nil || found.State != "unknown" {
				t.Fatalf("non-exact queued input matched: %+v %v", found, err)
			}
			s.waitClosed(t)
		})
	}
}

func TestCodexAppNativeQueueReadNeverCreatesStore(t *testing.T) {
	home := t.TempDir()
	receipt, err := findCodexNativeQueueEvent(context.Background(), home, "synthetic-thread", "synthetic-input")
	if err != nil || receipt.State != "unknown" {
		t.Fatalf("absent store = %+v %v", receipt, err)
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("read-only lookup created native files: %v %v", entries, err)
	}
}

func TestCodexAppQueueUnreadableNativeStoreNeverInvokesCLI(t *testing.T) {
	s, a, log := newFakeCodexNativeQueue(t, "success")
	db := openFakeCodexNativeQueue(t, s.home)
	if _, err := db.Exec("DROP TABLE queued_items"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	receipt, err := a.QueueAppTurn(context.Background(), s.threadID, "event", "合成正文")
	if err == nil || receipt.State != "unknown" || len(readFakeCodexQueueCalls(t, log)) != 0 {
		t.Fatalf("unreadable queue permitted another write: %+v %v", receipt, err)
	}
	s.waitClosed(t)
}

func TestCodexAppQueueRemoteOverrideNeverInvokesCLI(t *testing.T) {
	s, a, log := newFakeCodexNativeQueue(t, "success")
	a.cliExtraArgs = append(a.cliExtraArgs, "--remote=unix://synthetic-other-owner")
	receipt, err := a.QueueAppTurn(context.Background(), s.threadID, "event", "合成正文")
	if err != nil || receipt.State != "busy" || len(readFakeCodexQueueCalls(t, log)) != 0 {
		t.Fatalf("remote override entered local native queue capability: %+v %v", receipt, err)
	}
	s.waitClosed(t)
}

func TestCodexAppQueueEffectiveHomeIsSharedByInspectWriteAndFind(t *testing.T) {
	for _, source := range []string{"explicit", "config-env", "session-env", "process-env"} {
		t.Run(source, func(t *testing.T) {
			s, a, log := newFakeCodexNativeQueue(t, "success")
			wrong := t.TempDir()
			t.Setenv("CODEX_HOME", wrong)
			switch source {
			case "explicit":
				a.configEnv = append(a.configEnv, "CODEX_HOME="+wrong)
				a.sessionEnv = []string{"CODEX_HOME=" + wrong}
			case "config-env":
				a.codexHome = ""
				a.configEnv = append(a.configEnv, "CODEX_HOME="+s.home)
			case "session-env":
				a.codexHome = ""
				a.configEnv = append(a.configEnv, "CODEX_HOME="+wrong)
				a.sessionEnv = []string{"CODEX_HOME=" + s.home}
			case "process-env":
				a.codexHome = ""
				t.Setenv("CODEX_HOME", s.home)
			}
			status, err := a.InspectAppSession(context.Background(), s.threadID)
			if err != nil || status.State != "idle" {
				t.Fatalf("Inspect selected another home: %+v %v", status, err)
			}
			s.waitClosed(t)
			receipt, err := a.QueueAppTurn(context.Background(), s.threadID, "event", "合成同源测试")
			if err != nil || receipt.State != "queued" {
				t.Fatalf("Queue selected another home: %+v %v", receipt, err)
			}
			s.waitClosed(t)
			found, err := a.FindAppTurn(context.Background(), s.threadID, "event", "合成同源测试")
			if err != nil || found != receipt {
				t.Fatalf("Find selected another home: %+v %v", found, err)
			}
			s.waitClosed(t)
			calls := readFakeCodexQueueCalls(t, log)
			if len(calls) != 2 || canonicalCodexCWD(calls[1].Home) != canonicalCodexCWD(s.home) {
				t.Fatalf("CLI did not use the verified home: %+v", calls)
			}
		})
	}
}

func TestCodexAppFindMatchedTurnWithUnreadableQueueRemainsUnknown(t *testing.T) {
	s, a, _ := newFakeCodexNativeQueue(t, "success")
	input, _ := codexAppEventInput("event", "合成原文")
	s.mu.Lock()
	s.turns = map[string]any{"turn": map[string]any{"turnId": "synthetic-turn", "params": map[string]any{"input": []any{map[string]any{"type": "text", "text": input}}}}}
	s.mu.Unlock()
	db := openFakeCodexNativeQueue(t, s.home)
	if _, err := db.Exec("DROP TABLE queued_items"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	receipt, err := a.FindAppTurn(context.Background(), s.threadID, "event", "合成原文")
	if err == nil || receipt.State != "unknown" || receipt.TurnID != "" {
		t.Fatalf("unreadable pending queue was dismissed despite possible duplicate: %+v %v", receipt, err)
	}
	s.waitClosed(t)
}

type fakeCodexQueueCall struct {
	Command, ThreadID, Input, CWD, Home, Config, Session string
	Extra                                                bool
}

func newFakeCodexNativeQueue(t *testing.T, mode string) (*fakeCodexAppOwner, *Agent, string) {
	t.Helper()
	s := newFakeCodexAppOwner(t)
	db := openFakeCodexNativeQueue(t, s.home)
	_ = db.Close()
	log := filepath.Join(t.TempDir(), "synthetic-cli-calls.jsonl")
	a := s.agent()
	a.cliBin = os.Args[0]
	a.cliExtraArgs = []string{"-test.run=^TestCodexNativeQueueHelper$", "--", "synthetic-extra"}
	// The helper exits before TestMain; skip the race runtime's per-process
	// shutdown sleep so synthetic capability probes do not consume the IPC budget.
	a.configEnv = []string{"CC_STAND_CODEX_QUEUE_HELPER=" + mode, "CC_STAND_QUEUE_LOG=" + log, "GORACE=atexit_sleep_ms=0"}
	return s, a, log
}

func openFakeCodexNativeQueue(t *testing.T, home string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(home, "queue_1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS queued_items (
		id TEXT PRIMARY KEY, thread_id TEXT NOT NULL, payload_json TEXT NOT NULL,
		queue_order INTEGER NOT NULL, created_at_ms INTEGER NOT NULL, updated_at_ms INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func insertFakeCodexNativeQueue(t *testing.T, home, id, threadID, input string) {
	t.Helper()
	db := openFakeCodexNativeQueue(t, home)
	defer db.Close()
	payload, _ := json.Marshal(map[string]any{"UserInput": map[string]any{"content": []map[string]any{{"type": "text", "text": input, "text_elements": []any{}}}, "client_id": id}})
	if _, err := db.Exec("INSERT INTO queued_items VALUES (?, ?, ?, 0, 1, 1)", id, threadID, string(payload)); err != nil {
		t.Fatal(err)
	}
}

func readFakeCodexQueueCalls(t *testing.T, path string) []fakeCodexQueueCall {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls []fakeCodexQueueCall
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var call fakeCodexQueueCall
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, call)
	}
	return calls
}

// This subprocess is a synthetic official-CLI substitute. Only temporary
// fixture databases are written; all production queue-store access is read-only.
func TestCodexNativeQueueHelper(t *testing.T) {
	mode := os.Getenv("CC_STAND_CODEX_QUEUE_HELPER")
	if mode == "" {
		return
	}
	args := os.Args
	start := -1
	for i, arg := range args {
		if arg == "queue" {
			start = i
			break
		}
	}
	if start < 0 {
		os.Exit(60)
	}
	call := fakeCodexQueueCall{Home: os.Getenv("CODEX_HOME"), Config: os.Getenv("CC_STAND_QUEUE_CONFIG"), Session: os.Getenv("CC_STAND_QUEUE_SESSION"), Extra: args[start-1] == "synthetic-extra"}
	call.CWD, _ = os.Getwd()
	if len(args) > start+1 && args[start+1] == "--help" {
		call.Command = "help"
	} else {
		call.Command = "queue"
		for i := start + 1; i+1 < len(args); i++ {
			switch args[i] {
			case "--thread":
				call.ThreadID = args[i+1]
			case "--message":
				call.Input = args[i+1]
			}
		}
	}
	f, err := os.OpenFile(os.Getenv("CC_STAND_QUEUE_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		os.Exit(61)
	}
	_ = json.NewEncoder(f).Encode(call)
	_ = f.Close()
	if call.Command == "help" {
		if mode == "unsupported" {
			fmt.Println("unknown subcommand")
			os.Exit(2)
		}
		fmt.Println("Usage: codex queue --thread <THREAD> --message <TEXT>")
		os.Exit(0)
	}
	threadID, input := call.ThreadID, call.Input
	if mode == "wrong-thread" {
		threadID = "different-thread"
	}
	if mode == "wrong-input" {
		input += "changed"
	}
	insertFakeCodexNativeQueue(t, call.Home, fakeCodexNativeQueueID, threadID, input)
	if mode == "duplicate" {
		insertFakeCodexNativeQueue(t, call.Home, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", threadID, input)
	}
	if mode == "hold-after-commit" {
		conn, err := net.Dial("unix", os.Getenv("CC_STAND_QUEUE_ACK"))
		if err != nil {
			os.Exit(62)
		}
		_, _ = conn.Write([]byte{1})
		_, _ = conn.Read(make([]byte, 1))
		os.Exit(63)
	}
	if mode == "fail-after-commit" {
		fmt.Fprintln(os.Stderr, input)
		os.Exit(42)
	}
	if mode == "bad-response" {
		fmt.Println("synthetic malformed response")
		os.Exit(0)
	}
	queueID := fakeCodexNativeQueueID
	if mode == "wrong-receipt" {
		queueID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	}
	if mode == "receipt-period" {
		fmt.Printf("Queued message %s for thread %s.\n", queueID, call.ThreadID)
	} else {
		fmt.Printf("Queued message %s for thread %s\n", queueID, call.ThreadID)
	}
	os.Exit(0)
}
