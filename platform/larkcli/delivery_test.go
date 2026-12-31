package larkcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	p "github.com/alibaba/cc-stand/platform"
)

func TestLarkSendOutcomes(t *testing.T) {
	dir := t.TempDir()
	bin, _ := filepath.Abs("testdata/lark.py")
	t.Setenv("CC_STAND_FIXTURE", dir)
	a := NewInstance("test", "", bin)
	for _, tc := range []struct {
		name, output string
		state        p.DeliveryState
		want         string
	}{
		{"windows", "keyring notice\r\n" + `{"ok":true,"identity":"user","data":{"message_id":"om_ok","chat_id":"oc_dm"}}` + "\r\n", p.DeliveryConfirmed, ""},
		{"bare", `{"message_id":"om_ok","chat_id":"oc_dm"}`, p.DeliveryConfirmed, ""},
		{"scope", `{"ok":false,"identity":"user","error":{"type":"authorization","subtype":"missing_scope","code":99991679,"message":"PRIVATE"}}`, p.DeliveryRejected, "im:message.send_as_user"},
		{"authorization", `{"ok":false,"error":{"type":"authorization"}}`, p.DeliveryRejected, "denied"},
		{"legacy", `{"error":{"code":99991676}}`, p.DeliveryRejected, "im:message.send_as_user"},
		{"recipient", `{"ok":false,"error":{"type":"api","code":230034}}`, p.DeliveryRejected, "recipient"},
		{"token", `{"ok":false,"error":{"type":"authentication","subtype":"token_expired"}}`, p.DeliveryRejected, "sign in"},
		{"rate", `{"ok":false,"error":{"type":"api","code":99991400,"subtype":"rate_limit"}}`, p.DeliveryRejected, "rate"},
		{"proxy", `{"ok":false,"error":{"type":"network","subtype":"transport","message":"Post \"https://open.feishu.cn/open-apis/im/v1/messages\": proxyconnect tcp: dial tcp PRIVATE: connectex: refused"}}`, p.DeliveryRejected, "proxy"},
		{"lost", `{"ok":false,"error":{"type":"network","subtype":"transport","message":"io: Peer disconnected PRIVATE"}}`, p.DeliveryUnknown, "connection"},
		{"server", `{"ok":false,"error":{"type":"api","subtype":"server_error","code":500}}`, p.DeliveryUnknown, "confirm"},
		{"wrong chat", `{"ok":true,"data":{"message_id":"om_wrong","chat_id":"oc_other"}}`, p.DeliveryUnknown, "receipt"},
		{"missing", `{"ok":true,"data":{}}`, p.DeliveryUnknown, "receipt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, "send-output"), []byte(tc.output), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := a.Deliver(t.Context(), p.Outbound{Source: p.Source{Profile: "test", ConversationID: "oc_dm"}, OperationID: "one", Text: "test"})
			if got.State != tc.state || p.IsUnknownMutation(err) != (tc.state == p.DeliveryUnknown) || (err == nil) != (tc.state == p.DeliveryConfirmed) || !strings.Contains(strings.ToLower(got.Detail), tc.want) || strings.Contains(got.Detail, "PRIVATE") {
				t.Errorf("%+v %v", got, err)
			}
		})
	}
}

func TestSendScopeAliases(t *testing.T) {
	for _, scope := range []string{SendScope, "im:message:send_as_user"} {
		if matchingScope([]string{scope}, SendScope) != SendScope {
			t.Fatalf("expected canonical send scope for %s", scope)
		}
	}
	if hasScope([]string{"im:message", "im:message:send_as_bot"}, SendScope) {
		t.Fatal("inferred send as user")
	}
}

func TestLarkFileDeliveryFormatsIdempotencyAndErrorClassification(t *testing.T) {
	dir := t.TempDir()
	bin, _ := filepath.Abs("testdata/lark.py")
	t.Setenv("CC_STAND_FIXTURE", dir)
	a := NewInstance("test", "", bin)
	src := p.Source{Profile: "test", ConversationID: "oc_dm"}

	// 1. Verify .html (with CJK + parentheses), .pdf, .docx, .zip file uploads,
	// deterministic 48-char idempotency keys, relative ./basename invocation, and nested/flat message_id extraction.
	files := []struct {
		name       string
		outputJSON string
		wantMsgID  string
		wantFileID string
		thread     bool
	}{
		{
			name:       "哈萨克斯坦政治经济与中资企业进入研判_2026年12月(2).html",
			outputJSON: `{"ok":true,"identity":"user","data":{"message_id":"om_html_1","chat_id":"oc_dm","file_key":"file_v3_html"}}`,
			wantMsgID:  "om_html_1",
			wantFileID: "file_v3_html",
		},
		{
			name:       "research-report.pdf",
			outputJSON: `{"ok":true,"data":{"message":{"message_id":"om_pdf_nested","chat_id":"oc_dm"},"file_key":"file_v3_pdf"}}`,
			wantMsgID:  "om_pdf_nested",
			wantFileID: "file_v3_pdf",
			thread:     true,
		},
		{
			name:       "briefing.docx",
			outputJSON: `{"ok":true,"data":{"message_id":"om_docx_1","chat_id":"oc_dm"}}`,
			wantMsgID:  "om_docx_1",
		},
		{
			name:       "bundle.zip",
			outputJSON: `{"ok":true,"data":{"message_id":"om_zip_1","chat_id":"oc_dm"}}`,
			wantMsgID:  "om_zip_1",
		},
	}

	for _, tc := range files {
		t.Run(tc.name, func(t *testing.T) {
			fileDir := t.TempDir()
			filePath := filepath.Join(fileDir, tc.name)
			if err := os.WriteFile(filePath, []byte("fixture-bytes-"+tc.name), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "send-output"), []byte(tc.outputJSON), 0600); err != nil {
				t.Fatal(err)
			}
			_ = os.Remove(filepath.Join(dir, "lark.log"))

			out := p.Outbound{
				Source:      src,
				OperationID: "op-file-" + tc.name,
				FilePath:    filePath,
				MediaType:   "file",
			}
			if tc.thread {
				out.Thread = true
				out.Original = p.Message{ConversationID: "oc_dm", OpenMessageID: "om_root_1", Profile: "test"}
			}
			if _, err := a.Prepare(t.Context(), out); err != nil {
				t.Fatalf("Prepare rejected valid %s file send: %v", tc.name, err)
			}
			got, err := a.Deliver(t.Context(), out)
			if err != nil || got.State != p.DeliveryConfirmed || got.MessageID != tc.wantMsgID || got.Receipt.OpenMessageID != tc.wantMsgID || got.Receipt.FileID != tc.wantFileID {
				t.Fatalf("Deliver(%s) unexpected outcome: got=%+v err=%v", tc.name, got, err)
			}

			// Replay with identical OperationID produces the exact same 48-char --idempotency-key.
			if _, err := a.Deliver(t.Context(), out); err != nil {
				t.Fatal(err)
			}
			logBytes, err := os.ReadFile(filepath.Join(dir, "lark.log"))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
			if len(lines) != 4 || lines[0] != lines[2] || lines[1] != lines[3] {
				t.Fatalf("idempotent retry produced different CLI invocations: %q", lines)
			}
			if !strings.Contains(lines[0], "--file file=./"+tc.name) {
				t.Fatalf("expected relative --file ./%s argument, got %q", tc.name, lines[0])
			}
			lines = lines[1:]
			if tc.thread && (!strings.Contains(lines[0], "+messages-reply") || !strings.Contains(lines[0], "--reply-in-thread")) {
				t.Fatalf("expected thread reply flags on file leg, got %q", lines[0])
			}
		})
	}

	// 2. Prepare enforces clean two-leg contract: rejects mixed FilePath + Text / AITag / DisclosureText / Mentions, empty 0B files, and >30 MiB files.
	validFile := filepath.Join(t.TempDir(), "report.html")
	if err := os.WriteFile(validFile, []byte("<html>ok</html>"), 0600); err != nil {
		t.Fatal(err)
	}
	emptyFile := filepath.Join(t.TempDir(), "empty.html")
	if err := os.WriteFile(emptyFile, nil, 0600); err != nil {
		t.Fatal(err)
	}
	hugeFile := filepath.Join(t.TempDir(), "huge.zip")
	hf, err := os.OpenFile(hugeFile, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := hf.Truncate(maxLarkUploadBytes + 1); err != nil {
		_ = hf.Close()
		t.Fatal(err)
	}
	_ = hf.Close()

	for name, bad := range map[string]p.Outbound{
		"mixed_text":       {Source: src, OperationID: "b1", FilePath: validFile, MediaType: "file", Text: "caption"},
		"mixed_aitag":      {Source: src, OperationID: "b2", FilePath: validFile, MediaType: "file", AITag: true},
		"mixed_disclosure": {Source: src, OperationID: "b3", FilePath: validFile, MediaType: "file", DisclosureText: "— AI"},
		"mixed_mentions":   {Source: src, OperationID: "b4", FilePath: validFile, MediaType: "file", Mentions: []string{"ou_peer"}},
		"empty_file":       {Source: src, OperationID: "b5", FilePath: emptyFile, MediaType: "file"},
		"oversize_30mib":   {Source: src, OperationID: "b6", FilePath: hugeFile, MediaType: "file"},
	} {
		if _, err := a.Prepare(t.Context(), bad); err == nil {
			t.Fatalf("expected Prepare to reject %s", name)
		}
	}

	// 3. File upload missing_scope (im:resource & im:message.send_as_user) and 234xxx file errors map strictly to DeliveryRejected without leaking private diagnostics.
	for _, tc := range []struct {
		name, output string
		state        p.DeliveryState
		want         string
	}{
		{
			name:   "missing_resource_scope",
			output: `{"ok":false,"identity":"user","error":{"type":"authorization","subtype":"missing_scope","code":99991679,"message":"missing scope im:resource SECRET_TOKEN"}}`,
			state:  p.DeliveryRejected,
			want:   "im:resource",
		},
		{
			name:   "file_rejected_234001",
			output: `{"ok":false,"error":{"type":"api","code":234001,"message":"invalid file SECRET_PATH"}}`,
			state:  p.DeliveryRejected,
			want:   "file attachment",
		},
		{
			name:   "file_too_large_234006",
			output: `{"ok":false,"error":{"type":"api","subtype":"file_too_large","code":234006,"message":"SECRET_PATH"}}`,
			state:  p.DeliveryRejected,
			want:   "file attachment",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, "send-output"), []byte(tc.output), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := a.Deliver(t.Context(), p.Outbound{Source: src, OperationID: "err-" + tc.name, FilePath: validFile, MediaType: "file"})
			if got.State != tc.state || p.IsUnknownMutation(err) || err == nil || !strings.Contains(strings.ToLower(got.Detail), tc.want) || strings.Contains(got.Detail, "SECRET") {
				t.Fatalf("unexpected error classification for %s: got=%+v err=%v", tc.name, got, err)
			}
		})
	}
}
