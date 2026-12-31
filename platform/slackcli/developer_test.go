package slackcli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func cliFixture(t *testing.T, expires int64) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "")
	t.Setenv("CC_STAND_SLACK_BIN", "")
	path := filepath.Join(dir, ".slack", cliFile)
	data := fmt.Sprintf(`{"session":{"team_id":"T_A","user_id":"U1","team_domain":"Alpine","token":"before","refresh_token":"old-rotate","exp":%d,"unknown":{"number":9007199254740993}},"T_B":{"token":"unrelated"},"meta":[1,2,3]}`, expires)
	if os.Mkdir(filepath.Dir(path), 0700) != nil || os.WriteFile(path, []byte(data), 0644) != nil {
		t.Fatal("fixture")
	}
	return path
}

func TestCLIProactiveAndReactiveRenewal(t *testing.T) {
	for _, reactive := range []bool{false, true} {
		t.Run(fmt.Sprint(reactive), func(t *testing.T) {
			expires := time.Now().Unix() + 50
			if reactive {
				expires += 3600
			}
			path := cliFixture(t, expires)
			before, _ := os.Stat(path)
			var rotates, validates, creates atomic.Int32
			api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.RawQuery != "" {
					t.Error("unsafe renewal request")
				}
				switch r.URL.Path {
				case "/api/tooling.tokens.rotate":
					if rotates.Add(1) != 1 || r.Header.Get("Authorization") != "" || r.FormValue("refresh_token") != "old-rotate" || len(r.Form) != 1 {
						t.Error("wrong rotation")
					}
					_, _ = io.WriteString(w, `{"ok":true,"token":"after","refresh_token":"new-rotate","team_id":"T_A","user_id":"U1","exp":4102444800}`)
				case "/api/apps.manifest.validate":
					if validates.Add(1) == 1 && reactive {
						if r.Header.Get("Authorization") != "Bearer before" {
							t.Error("incorrect validation")
						}
						_, _ = io.WriteString(w, `{"ok":false,"error":"token_expired"}`)
						return
					}
					if r.Header.Get("Authorization") != "Bearer after" {
						t.Error("renewed grant missing")
					}
					_, _ = io.WriteString(w, `{"ok":true}`)
				case "/api/apps.manifest.create":
					if creates.Add(1) != 1 || r.Header.Get("Authorization") != "Bearer after" {
						t.Error("ambiguous create")
					}
					_, _ = io.WriteString(w, `{"ok":true,"app_id":"A1","credentials":{"client_id":"1.2","client_secret":"test-only"}}`)
				default:
					t.Error("unexpected API")
				}
			})
			o := NewOAuth(NewWithTransport(t.TempDir(), api))
			link, _, err := o.Start(t.Context(), Options{Team: "T_A"}, "http://127.0.0.1:18741/callback")
			if err != nil || rotates.Load() != 1 || creates.Load() != 1 || strings.Contains(link, "rotate") || strings.Contains(link, "after") {
				t.Fatal("renewal failed")
			}
			after, err := os.Stat(path)
			data, _ := os.ReadFile(path)
			d := developers()["T_A"]
			var saved map[string]struct {
				Updated time.Time `json:"last_updated"`
			}
			_ = json.Unmarshal(data, &saved)
			if err != nil || os.SameFile(before, after) || after.Mode().Perm() != 0600 || d.Token != "after" || d.Refresh != "new-rotate" || d.Expires != 4102444800 || saved["session"].Updated.IsZero() || developers()["T_B"].Token != "unrelated" || !bytes.Contains(data, []byte("9007199254740993")) || !bytes.Contains(data, []byte(`"meta":[1,2,3]`)) {
				t.Fatal("credential rotation lost metadata or isolation")
			}
		})
	}
}

func TestCLIRotationSerialized(t *testing.T) {
	cliFixture(t, 1)
	old := developers()["T_A"]
	var calls atomic.Int32
	api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"ok":true,"token":"after","refresh_token":"new-rotate","exp":4102444800}`)
	})
	done := make(chan bool, 2)
	for range 2 {
		a := NewWithTransport(t.TempDir(), api)
		go func() { token, err := a.rotateDeveloper(t.Context(), old); done <- err == nil && token == "after" }()
	}
	first, second := <-done, <-done
	if !first || !second || calls.Load() != 1 {
		t.Fatalf("reused a consumed developer grant first=%v second=%v requests=%d", first, second, calls.Load())
	}
}

func TestCLIRotationRejectsUnsafeChanges(t *testing.T) {
	for _, scenario := range []string{"symlink", "changed", "wrong_team", "error", "expired_again"} {
		t.Run(scenario, func(t *testing.T) {
			path := cliFixture(t, 1)
			original, _ := os.ReadFile(path)
			d := developers()["T_A"]
			if scenario == "symlink" {
				if os.Rename(path, path+".other") != nil || os.Symlink(path+".other", path) != nil {
					t.Fatal("fixture")
				}
				if len(Teams()) != 0 {
					t.Fatal("discovered symlink")
				}
			}
			var calls atomic.Int32
			api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) > 2 {
					t.Error("rotation loop")
					return
				}
				switch scenario {
				case "wrong_team":
					_, _ = io.WriteString(w, `{"ok":true,"token":"after","refresh_token":"new-rotate","team_id":"T_B","exp":4102444800}`)
				case "error":
					_, _ = io.WriteString(w, `{"ok":false,"error":"private-canary","message":"private-canary"}`)
				case "changed":
					if os.WriteFile(path, []byte(`{"T_A":{"token":"replaced"}}`), 0600) != nil {
						t.Error("fixture")
					}
					_, _ = io.WriteString(w, `{"ok":true,"token":"after","refresh_token":"new-rotate","exp":4102444800}`)
				case "expired_again":
					if r.URL.Path == "/api/tooling.tokens.rotate" {
						_, _ = io.WriteString(w, `{"ok":true,"token":"after","refresh_token":"new-rotate","exp":4102444800}`)
					} else {
						_, _ = io.WriteString(w, `{"ok":false,"error":"token_expired"}`)
					}
				default:
					t.Error("unsafe credential used")
				}
			})
			a := NewWithTransport(t.TempDir(), api)
			var err error
			if scenario == "expired_again" {
				_, _, err = NewOAuth(a).Start(t.Context(), Options{Team: "T_A"}, "http://127.0.0.1:18741/callback")
			} else {
				_, err = a.rotateDeveloper(t.Context(), d)
			}
			if err == nil || strings.Contains(err.Error(), "private-canary") {
				t.Fatal("unsafe failure")
			}
			data, _ := os.ReadFile(path)
			switch scenario {
			case "expired_again":
				if calls.Load() != 2 {
					t.Fatal("expected one validation")
				}
			case "changed":
				if developers()["T_A"].Token != "replaced" {
					t.Fatal("overwrote CLI login")
				}
			default:
				if !bytes.Equal(data, original) {
					t.Fatal("modified original")
				}
			}
		})
	}
}
