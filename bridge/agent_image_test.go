package bridge

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

func agentImageRequest(server *Server, itemID, source string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/inbox/"+itemID+"/image?source="+url.QueryEscape(source), nil))
	return recorder
}

func TestAgentImageServesReferencedBytes(t *testing.T) {
	for _, syntax := range []string{"absolute", "file_url", "spaces", "escaped_parentheses", "balanced_parentheses", "file_link", "reference", "relative", "decision", "execution_result", "proxy_event", "execution_event"} {
		t.Run(syntax, func(t *testing.T) {
			engine, _, id := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
			root := t.TempDir()
			engine.cfg.Subscriptions[0].Proxy.WorkDir = root
			name := "plot.png"
			if syntax == "spaces" {
				name = "my plot.png"
			}
			if syntax == "escaped_parentheses" || syntax == "balanced_parentheses" {
				name = "plot(1).png"
			}
			path := filepath.Join(root, name)
			data := consoleTestImage(t)
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			source, target := path, path
			if syntax == "file_url" {
				source = (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
				target = source
			}
			if syntax == "relative" {
				source, target = name, name
			}
			if syntax == "spaces" {
				target = "<" + path + ">"
				source = strings.ReplaceAll(path, " ", "%20")
			}
			if syntax == "escaped_parentheses" {
				target = strings.NewReplacer("(", `\(`, ")", `\)`).Replace(path)
			}
			text := "这是生成的图片：\n\n![生成的图片](" + target + ")"
			if syntax == "file_link" {
				text = "[生成的图片](" + target + ")"
			}
			if syntax == "reference" {
				text = "![生成的图片][plot]\n\n[plot]: " + target
			}
			_, err := engine.store.MutateItem(id, func(item *InboxItem) {
				switch syntax {
				case "decision":
					item.Decision = &Decision{ReplyDraft: text}
				case "execution_result":
					item.ExecutionResult = text
				case "proxy_event":
					item.Events = []EventRecord{{Role: "proxy", Type: "text", Content: text}}
				case "execution_event":
					item.Events = []EventRecord{{Role: "execution", Type: "result", Content: text}}
				default:
					item.ReplyDraft = text
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			server := mustNewServer(t, "", engine.cfg, engine)
			response := agentImageRequest(server, id, source)
			if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), data) {
				t.Fatalf("status=%d; bytes=%d; body=%q", response.Code, response.Body.Len(), response.Body.String())
			}
			if response.Header().Get("Content-Type") != "image/png" || response.Header().Get("X-Content-Type-Options") != "nosniff" || response.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatalf("headers=%v", response.Header())
			}
			// The image route must not change the existing JSON detail route or state.
			detail := httptest.NewRecorder()
			server.Handler().ServeHTTP(detail, httptest.NewRequest(http.MethodGet, "/api/inbox/"+id, nil))
			var restored InboxItem
			if err := json.Unmarshal(detail.Body.Bytes(), &restored); err != nil || restored.ID != id || restored.SentAt != nil {
				t.Fatalf("detail=%s; err=%v", detail.Body.String(), err)
			}
		})
	}
}

func TestAgentImageRejectsUnreferencedSources(t *testing.T) {
	engine, _, id := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	path := filepath.Join(t.TempDir(), "private.png")
	if err := os.WriteFile(path, consoleTestImage(t), 0600); err != nil {
		t.Fatal(err)
	}
	text := "![图片](" + path + ")"
	server := mustNewServer(t, "", engine.cfg, engine)
	for _, kind := range []string{"absent", "message", "instruction", "thinking", "tool_input", "tool_result", "control", "inline_code", "fenced_code", "indented_code", "other_path", "incomplete"} {
		t.Run(kind, func(t *testing.T) {
			_, err := engine.store.MutateItem(id, func(item *InboxItem) {
				item.ReplyDraft, item.ExecutionResult, item.Decision, item.Events, item.Instructions = "", "", nil, nil, nil
				item.Message.Content = ""
				switch kind {
				case "message":
					item.Message.Content = text
				case "instruction":
					item.Instructions = []UserInstruction{{Content: text}}
				case "thinking":
					item.Events = []EventRecord{{Role: "proxy", Type: "thinking", Content: text}}
				case "tool_input":
					item.Events = []EventRecord{{Role: "proxy", Type: "tool_use", ToolName: "Bash", ToolInput: text, Content: text}}
				case "tool_result":
					item.Events = []EventRecord{{Role: "execution", Type: "tool_result", ToolResult: text, Content: text}}
				case "control":
					item.Events = []EventRecord{{Role: "proxy", Type: "text", Control: "turn_superseded", Content: text}}
				case "inline_code":
					item.ReplyDraft = "`" + text + "`"
				case "fenced_code":
					item.ReplyDraft = "```md\n" + text + "\n```"
				case "indented_code":
					item.ReplyDraft = "    " + text
				case "other_path":
					item.ReplyDraft = "![图片](/another/plot.png)"
				case "incomplete":
					item.ReplyDraft = "![图片](" + path
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if response := agentImageRequest(server, id, path); response.Code != http.StatusForbidden {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
	if response := agentImageRequest(server, "missing-round", path); response.Code != http.StatusNotFound {
		t.Fatal(response.Code)
	}
	if response := agentImageRequest(server, id, ""); response.Code != http.StatusBadRequest {
		t.Fatal(response.Code)
	}
}

func TestAgentImageRejectsInvalidFilesAndTraversal(t *testing.T) {
	engine, _, id := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	root := t.TempDir()
	engine.cfg.Subscriptions[0].Proxy.WorkDir = root
	server := mustNewServer(t, "", engine.cfg, engine)
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"missing.png", http.StatusNotFound}, {"directory.png", http.StatusBadRequest},
		{"html.png", http.StatusUnsupportedMediaType}, {"svg.png", http.StatusUnsupportedMediaType},
		{"large.png", http.StatusRequestEntityTooLarge}, {"empty.png", http.StatusRequestEntityTooLarge},
		{"../outside.png", http.StatusForbidden}, {"symlink.png", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(root, tc.name)
			switch tc.name {
			case "missing.png":
			case "directory.png":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "html.png":
				if err := os.WriteFile(path, []byte("<!doctype html><script>alert(1)</script>"), 0600); err != nil {
					t.Fatal(err)
				}
			case "svg.png":
				if err := os.WriteFile(path, []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"></svg>"), 0600); err != nil {
					t.Fatal(err)
				}
			case "large.png":
				if err := os.WriteFile(path, consoleTestImage(t), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Truncate(path, agentImageMaxBytes+1); err != nil {
					t.Fatal(err)
				}
			case "empty.png":
				if err := os.WriteFile(path, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "../outside.png":
				if err := os.WriteFile(path, consoleTestImage(t), 0600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Remove(path) })
			case "symlink.png":
				outside := filepath.Join(t.TempDir(), "outside.png")
				if err := os.WriteFile(outside, consoleTestImage(t), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, path); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			}
			if _, err := engine.store.MutateItem(id, func(item *InboxItem) { item.ReplyDraft = "![图片](" + tc.name + ")" }); err != nil {
				t.Fatal(err)
			}
			if response := agentImageRequest(server, id, tc.name); response.Code != tc.status {
				t.Fatalf("status=%d; want=%d; body=%s", response.Code, tc.status, response.Body.String())
			}
		})
	}
	request := httptest.NewRequest(http.MethodPost, "/api/inbox/"+id+"/image?source=plot.png", nil)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatal(response.Code)
	}
}
