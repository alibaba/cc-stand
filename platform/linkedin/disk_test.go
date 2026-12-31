//go:build unix

package linkedin

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/internal/unipiletest"
)

// Redirect writes to a non-directory for deterministic I/O failures.
func TestFailedWriteKeepsAccountKeyAndInterval(t *testing.T) {
	r := newRig(t)
	full := func(run func()) {
		old := r.dir + ".saved"
		if err := os.Rename(r.dir, old); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := os.Remove(r.dir); err != nil {
				t.Error(err)
			}
			if err := os.Rename(old, r.dir); err != nil {
				t.Fatal(err)
			}
		}()
		if err := os.WriteFile(r.dir, nil, 0600); err != nil {
			t.Fatal(err)
		}
		run()
	}
	open := func() *Adapter {
		return NewWith(Options{Dir: r.dir, API: r.api, Transport: http.DefaultTransport, Now: func() time.Time { return r.at }})
	}
	r.a = open()
	if err := r.a.SetKey(t.Context(), unipiletest.Key); err != nil {
		t.Fatal(err)
	}
	if err := r.a.SetInterval(120); err != nil {
		t.Fatal(err)
	}
	r.signIn()
	r.list()
	listed := r.a.st.ListedAt
	r.at = r.at.Add(3 * time.Hour)
	full(func() {
		r.list()
		if r.a.SetKey(t.Context(), unipiletest.Key) == nil || r.a.SetInterval(30) == nil || r.a.Forget() == nil {
			t.Error("a failed write was not reported")
		}
	})
	if r.a.st.ListedAt == listed || r.a.Used()["chats"] < 4 || !r.a.Connected() {
		t.Fatalf("did not go on in memory: %+v", r.a.st)
	}
	if text := r.a.Diagnostic().Text; !strings.Contains(text, "could not store") {
		t.Fatal(text)
	}
	again := open()
	if !again.Connected() || again.st.ListedAt != listed || !again.KeyConfigured() || again.Interval() != 120 {
		t.Fatalf("lost what was stored: %+v", again.st)
	}
	if left, _ := filepath.Glob(filepath.Join(r.dir, ".tmp-*")); len(left) > 0 {
		t.Fatal("left temporary files", left)
	}

	// The next write that succeeds catches up.
	r.at = r.at.Add(3 * time.Hour)
	r.list()
	if text := r.a.Diagnostic().Text; strings.Contains(text, "could not store") {
		t.Fatal(text)
	}
	if again = open(); again.st.ListedAt != r.a.st.ListedAt {
		t.Fatal("the file is still old")
	}
	full(func() {
		if err := r.a.Remove(t.Context()); err != nil {
			t.Error("removed at the connector, reported as failed:", err)
		}
	})
	if !r.a.NeedsSignIn() {
		t.Fatal("goes on with a removed account")
	}
	if info, err := os.Stat(r.a.path); err != nil || info.Size() == 0 {
		t.Fatal(info, err)
	}
}
