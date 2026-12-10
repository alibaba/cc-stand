package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

type callRecord struct {
	At             string `json:"at"`
	Command        string `json:"command"`
	OpenDingTalkID string `json:"open_dingtalk_id,omitempty"`
	Group          string `json:"group,omitempty"`
	ContentSHA256  string `json:"content_sha256,omitempty"`
	Keyword        string `json:"keyword,omitempty"`
	Profile        string `json:"profile,omitempty"`
	Format         string `json:"format"`
}

func main() {
	args := os.Args[1:]
	record := callRecord{
		At:             time.Now().UTC().Format(time.RFC3339Nano),
		Command:        commandName(args),
		OpenDingTalkID: flagValue(args, "--open-dingtalk-id"),
		Group:          flagValue(args, "--group"),
		Keyword:        flagValue(args, "--keyword"),
		Profile:        flagValue(args, "--profile"),
		Format:         flagValue(args, "--format"),
	}
	content := flagValue(args, "--content")
	if content == "" {
		content = flagValue(args, "--text")
	}
	if content != "" {
		digest := sha256.Sum256([]byte(content))
		record.ContentSHA256 = hex.EncodeToString(digest[:])
	}
	if record.Format != "json" {
		fail("strict fake DWS requires --format json")
	}
	if err := appendRecord(record); err != nil {
		fail("record call: " + err.Error())
	}

	switch {
	case hasPrefix(args, "chat", "message", "list-direct"):
		writeJSON(map[string]any{"success": true, "result": map[string]any{"messages": []any{}}})
	case hasPrefix(args, "chat", "message", "send"):
		if (record.OpenDingTalkID == "") == (record.Group == "") || record.ContentSHA256 == "" {
			fail("chat message send requires recipient and content")
		}
		recipient := record.OpenDingTalkID
		if recipient == "" {
			recipient = record.Group
		}
		blockSendIfRequested(recipient)
		writeJSON(map[string]any{"success": true, "result": map[string]any{"openTaskId": "synthetic-task-" + record.ContentSHA256[:12]}})
	case hasPrefix(args, "profile", "list"):
		writeJSON(map[string]any{
			"success": true, "primaryProfile": "corp-test", "currentProfile": "corp-test",
			"profiles": []any{map[string]any{"corpId": "corp-test", "status": "active"}},
		})
	case hasPrefix(args, "aisearch", "search"):
		var results []any
		switch record.Keyword {
		case "A":
			results = []any{map[string]any{"title": "A", "userId": "a-user", "openDingTalkId": "a-open", "meta": map[string]any{"name": "A"}}}
		case "B":
			results = []any{map[string]any{"title": "B", "userId": "b-user", "openDingTalkId": "b-open", "meta": map[string]any{"name": "B"}}}
		default:
			results = []any{}
		}
		writeJSON(map[string]any{"result": results})
	default:
		fail("strict fake DWS rejected unsupported command: " + record.Command)
	}
}

func prefix(values []string, limit int) []string {
	if len(values) < limit {
		limit = len(values)
	}
	return values[:limit]
}

func commandName(args []string) string {
	for _, candidate := range [][]string{
		{"chat", "message", "list-direct"}, {"chat", "message", "send"},
		{"profile", "list"}, {"aisearch", "search"},
	} {
		if hasPrefix(args, candidate...) {
			return strings.Join(candidate, " ")
		}
	}
	return strings.Join(prefix(args, 3), " ")
}

func hasPrefix(values []string, prefix ...string) bool {
	if len(values) < len(prefix) {
		return false
	}
	for index := range prefix {
		if values[index] != prefix[index] {
			return false
		}
	}
	return true
}

func flagValue(args []string, name string) string {
	for index := 0; index+1 < len(args); index++ {
		if args[index] == name {
			return args[index+1]
		}
	}
	return ""
}

func appendRecord(record callRecord) error {
	path := strings.TrimSpace(os.Getenv("CC_STAND_MISSION_REPLAY_DWS_LOG"))
	if path == "" {
		return fmt.Errorf("CC_STAND_MISSION_REPLAY_DWS_LOG is unset")
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = file.Write(data)
	return err
}

func blockSendIfRequested(recipient string) {
	if recipient == "" || recipient != strings.TrimSpace(os.Getenv("CC_STAND_MISSION_REPLAY_BLOCK_RECIPIENT")) {
		return
	}
	reached := strings.TrimSpace(os.Getenv("CC_STAND_MISSION_REPLAY_SEND_REACHED"))
	release := strings.TrimSpace(os.Getenv("CC_STAND_MISSION_REPLAY_SEND_RELEASE"))
	if reached == "" || release == "" {
		fail("send barrier paths are unset")
	}
	if err := os.WriteFile(reached, []byte("reached\n"), 0o600); err != nil {
		fail("write send barrier: " + err.Error())
	}
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(release); err == nil {
			return
		} else if !os.IsNotExist(err) {
			fail("read send barrier: " + err.Error())
		}
		time.Sleep(10 * time.Millisecond)
	}
	fail("timed out waiting for send barrier release")
}

func writeJSON(value any) {
	if err := json.NewEncoder(os.Stdout).Encode(value); err != nil {
		fail(err.Error())
	}
}

func fail(message string) {
	_, _ = fmt.Fprintln(os.Stderr, message)
	os.Exit(64)
}
