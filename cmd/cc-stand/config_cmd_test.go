package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

// TestConfigEditSendsIfMatch covers the field report that `cc-stand config edit`
// failed with 428 against every current server: the whole-document PUT is guarded
// by a strong ETag, the CLI fetched the config (and therefore the ETag) but never
// sent it back. The failure landed *after* the editor closed, so the operator
// believed the change had been applied.
func TestConfigEditSendsIfMatch(t *testing.T) {
	const serverETag = `"cfg-etag-1"`
	var (
		puts        atomic.Int32
		gotIfMatch  atomic.Value
		gotBodyKind atomic.Value
	)
	gotIfMatch.Store("<unset>")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/config" {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", serverETag)
			_ = json.NewEncoder(w).Encode(dingconfig.DefaultConfig())
		case http.MethodPut:
			puts.Add(1)
			gotIfMatch.Store(r.Header.Get("If-Match"))
			var decoded map[string]any
			_ = json.NewDecoder(r.Body).Decode(&decoded)
			gotBodyKind.Store("object")
			w.Header().Set("ETag", serverETag)
			_ = json.NewEncoder(w).Encode(dingconfig.DefaultConfig())
		default:
			http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)
	installFakeEditor(t, "# operator edit\n")
	_ = os.Remove(rejectedConfigPath())

	out := captureStdout(t, func() {
		configEdit([]string{"-config", cfgPath})
	})

	if !strings.Contains(out, "config updated") {
		t.Fatalf("output = %q, want a successful commit", out)
	}
	if puts.Load() != 1 {
		t.Fatalf("PUT count = %d, want 1", puts.Load())
	}
	if got := gotIfMatch.Load().(string); got != serverETag {
		t.Fatalf("If-Match = %q, want %q", got, serverETag)
	}
	if got := gotBodyKind.Load().(string); got != "object" {
		t.Fatalf("PUT body = %q, want a JSON config object", got)
	}
	// A committed edit must not leave a "rejected" copy behind.
	if _, err := os.Stat(rejectedConfigPath()); err == nil {
		t.Fatalf("%s should not exist after a successful commit", rejectedConfigPath())
	}
}

// TestConfigEditReplaysEditorOnConflict covers the stale-revision path: the
// server answers 409 with a fresh ETag, and the CLI must re-read the latest
// config and re-open the editor rather than silently replaying a document based
// on a revision that no longer exists.
func TestConfigEditReplaysEditorOnConflict(t *testing.T) {
	var (
		gets      atomic.Int32
		puts      atomic.Int32
		lastMatch atomic.Value
	)
	lastMatch.Store("<unset>")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/config" {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			n := gets.Add(1)
			w.Header().Set("ETag", etagForRevision(n))
			_ = json.NewEncoder(w).Encode(dingconfig.DefaultConfig())
		case http.MethodPut:
			n := puts.Add(1)
			lastMatch.Store(r.Header.Get("If-Match"))
			if n == 1 {
				w.Header().Set("ETag", etagForRevision(2))
				http.Error(w, `{"error":"config etag conflict"}`, http.StatusConflict)
				return
			}
			w.Header().Set("ETag", etagForRevision(2))
			_ = json.NewEncoder(w).Encode(dingconfig.DefaultConfig())
		default:
			http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)
	editorRuns := installFakeEditorCounting(t, "# operator edit\n")

	out := captureStdout(t, func() {
		configEdit([]string{"-config", cfgPath})
	})

	if !strings.Contains(out, "config updated") {
		t.Fatalf("output = %q, want the retry to commit", out)
	}
	if gets.Load() != 2 {
		t.Fatalf("GET count = %d, want a refresh after the conflict", gets.Load())
	}
	if puts.Load() != 2 {
		t.Fatalf("PUT count = %d, want one conflict plus one commit", puts.Load())
	}
	if runs := editorRuns(); runs != 2 {
		t.Fatalf("editor invocations = %d, want the operator to re-apply on the fresh base", runs)
	}
	if got := lastMatch.Load().(string); got != etagForRevision(2) {
		t.Fatalf("final If-Match = %q, want the refreshed %q", got, etagForRevision(2))
	}
}

func etagForRevision(n int32) string {
	return `"cfg-etag-` + string(rune('0'+n)) + `"`
}

// TestConfigIfMatchHeadersNeverInventsAPrecondition pins the fail-visible rule:
// when a server does not advertise an ETag the CLI sends no precondition and
// lets the server's own 428 surface, instead of guessing a value.
func TestConfigIfMatchHeadersNeverInventsAPrecondition(t *testing.T) {
	if got := configIfMatchHeaders(""); got != nil {
		t.Fatalf("headers = %v, want none for an empty ETag", got)
	}
	if got := configIfMatchHeaders("   "); got != nil {
		t.Fatalf("headers = %v, want none for a blank ETag", got)
	}
	got := configIfMatchHeaders(`"abc"`)
	if got["If-Match"] != `"abc"` {
		t.Fatalf("If-Match = %q, want the ETag verbatim", got["If-Match"])
	}
}

// TestConfigWriteConflictClassification covers the protocol statuses the editor
// loop branches on, and the build-pairing hint attached to them.
func TestConfigWriteConflictClassification(t *testing.T) {
	for _, status := range []int{http.StatusConflict, http.StatusPreconditionFailed} {
		err := apiError{Status: status, Msg: "conflict"}
		if !isConfigWriteConflict(err) {
			t.Errorf("status %d must be treated as a config write conflict", status)
		}
	}
	for _, status := range []int{http.StatusPreconditionRequired, http.StatusBadRequest, http.StatusInternalServerError} {
		err := apiError{Status: status, Msg: "x"}
		if isConfigWriteConflict(err) {
			t.Errorf("status %d must not be treated as a conflict", status)
		}
	}
	// 428 is the signature of a CLI that predates the precondition requirement.
	err := withBuildPairingHint(apiError{Status: http.StatusPreconditionRequired, Msg: "整份配置更新必须携带 If-Match"})
	if !strings.Contains(err.Error(), "server error (428)") {
		t.Fatalf("error = %q, want the historical rendering preserved", err.Error())
	}
	if !strings.Contains(err.Error(), "doctor") {
		t.Fatalf("error = %q, want a build-pairing hint pointing at doctor", err.Error())
	}
	// Non-protocol errors stay untouched.
	plain := withBuildPairingHint(apiError{Status: http.StatusBadRequest, Msg: "invalid"})
	if strings.Contains(plain.Error(), "doctor") {
		t.Fatalf("error = %q, want no build hint on a plain validation failure", plain.Error())
	}
	if withBuildPairingHint(nil) != nil {
		t.Fatal("nil must pass through")
	}
}

// TestRejectedConfigNoteKeepsPathHonest guards the message the operator reads
// after a rejected write: the earlier draft pointed at the editor temp file that
// the save step had just deleted.
func TestRejectedConfigNoteKeepsPathHonest(t *testing.T) {
	if got := rejectedConfigNote(""); got != "" {
		t.Fatalf("note = %q, want empty when nothing was saved", got)
	}
	note := rejectedConfigNote("/tmp/x.yaml")
	if !strings.Contains(note, "/tmp/x.yaml") {
		t.Fatalf("note = %q, want the saved path", note)
	}

	dir := t.TempDir()
	edited := []byte("subscriptions: []\n")
	tmp := filepath.Join(dir, "editor-temp.yaml")
	if err := os.WriteFile(tmp, edited, 0o600); err != nil {
		t.Fatal(err)
	}
	saved := saveRejectedConfig(edited, tmp)
	if saved != rejectedConfigPath() {
		t.Fatalf("saved = %q, want the stable rejected path %q", saved, rejectedConfigPath())
	}
	if _, err := os.Stat(rejectedConfigPath()); err != nil {
		t.Fatalf("rejected copy missing: %v", err)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("editor temp file should be removed once copied, stat err = %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(rejectedConfigPath()) })
}

// installFakeEditor points $EDITOR at a script that appends text to the file, so
// configEdit sees a changed document without a real terminal editor.
func installFakeEditor(t *testing.T, appendText string) {
	t.Helper()
	_ = installFakeEditorCounting(t, appendText)
}

// installFakeEditorCounting installs the same fake editor and returns a function
// reporting how many times it ran.
func installFakeEditorCounting(t *testing.T, appendText string) func() int32 {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "runs")
	script := filepath.Join(dir, "editor.sh")
	body := "#!/bin/sh\necho x >> \"" + marker + "\"\nprintf '%s' \"" + appendText + "\" >> \"$1\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", script)
	return func() int32 {
		data, _ := os.ReadFile(marker)
		return int32(strings.Count(string(data), "x"))
	}
}
