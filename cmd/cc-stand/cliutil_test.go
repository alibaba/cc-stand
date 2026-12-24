package main

import (
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

// TestParseCLIArgsAcceptsFlagsAfterPositional covers the field report that
// `cc-stand subs show <id> --json` printed YAML with no warning: Go's flag
// package stops at the first non-flag token, so the trailing flag became an
// ignored positional argument and a script downstream got the wrong format.
func TestParseCLIArgsAcceptsFlagsAfterPositional(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		wantJSON   bool
		wantConfig string
		wantPos    []string
	}{
		{
			name:     "flags first",
			args:     []string{"-json", "-config", "/tmp/a.yaml", "sub_1"},
			wantJSON: true, wantConfig: "/tmp/a.yaml", wantPos: []string{"sub_1"},
		},
		{
			name:     "flag after positional",
			args:     []string{"sub_1", "-json"},
			wantJSON: true, wantPos: []string{"sub_1"},
		},
		{
			name:     "double dash flag after positional",
			args:     []string{"sub_1", "--json"},
			wantJSON: true, wantPos: []string{"sub_1"},
		},
		{
			name:       "valued flag after positional",
			args:       []string{"sub_1", "-config", "/tmp/b.yaml"},
			wantConfig: "/tmp/b.yaml", wantPos: []string{"sub_1"},
		},
		{
			name:     "mixed order",
			args:     []string{"-config", "/tmp/c.yaml", "sub_1", "-json", "extra"},
			wantJSON: true, wantConfig: "/tmp/c.yaml", wantPos: []string{"sub_1", "extra"},
		},
		{
			name:       "inline value after positional",
			args:       []string{"sub_1", "-config=/tmp/d.yaml"},
			wantConfig: "/tmp/d.yaml", wantPos: []string{"sub_1"},
		},
		{
			name:     "bool false after positional",
			args:     []string{"sub_1", "-json=false"},
			wantJSON: false, wantPos: []string{"sub_1"},
		},
		{
			name:    "terminator keeps later tokens positional",
			args:    []string{"sub_1", "--", "-json"},
			wantPos: []string{"sub_1", "-json"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := flag.NewFlagSet("test", flag.ContinueOnError)
			configPath := fs.String("config", "", "config path")
			asJSON := fs.Bool("json", false, "emit raw JSON")
			if err := parseCLIArgs(fs, tc.args); err != nil {
				t.Fatalf("parseCLIArgs(%v) = %v", tc.args, err)
			}
			if *asJSON != tc.wantJSON {
				t.Errorf("json = %v, want %v", *asJSON, tc.wantJSON)
			}
			if *configPath != tc.wantConfig {
				t.Errorf("config = %q, want %q", *configPath, tc.wantConfig)
			}
			got := fs.Args()
			if len(got) != len(tc.wantPos) {
				t.Fatalf("positional = %v, want %v", got, tc.wantPos)
			}
			for i := range got {
				if got[i] != tc.wantPos[i] {
					t.Fatalf("positional = %v, want %v", got, tc.wantPos)
				}
			}
			if id := firstPositional(fs.Args()); len(tc.wantPos) > 0 && id != tc.wantPos[0] {
				t.Errorf("firstPositional = %q, want %q", id, tc.wantPos[0])
			}
		})
	}
}

// The shared CLI client carries both the exact worker binding and the
// invocation's capability, including when the user passes the original ID.
func TestRunHistoryForwardsProxyLane(t *testing.T) {
	const lane = "g1~cc:cc_side"
	t.Setenv(bridge.ProxySubscriptionEnv, lane)
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "test-turn")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/history" || r.Header.Get(bridge.ProxySubscriptionHeader) != lane || r.Header.Get(bridge.ProxyTurnCapabilityHeader) != "test-turn" {
			t.Error("missing Proxy binding")
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"content": "ok"})
	}))
	defer srv.Close()
	t.Setenv(serverAddrEnv, srv.URL)
	if out := captureStdout(t, func() { runHistory([]string{"g1"}) }); out != "ok" {
		t.Fatalf("history returned %q", out)
	}
}

// TestParseCLIArgsRejectsUnknownAndDanglingFlags keeps the failure mode loud:
// the bug being fixed was silence, so a typo must still error rather than be
// permuted into a positional argument.
func TestParseCLIArgsRejectsUnknownAndDanglingFlags(t *testing.T) {
	t.Run("unknown flag", func(t *testing.T) {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		_ = fs.Bool("json", false, "")
		fs.SetOutput(&discardWriter{})
		err := parseCLIArgs(fs, []string{"sub_1", "-jsonn"})
		if err == nil {
			t.Fatal("an unknown flag must error, not be swallowed as a positional")
		}
		// The splitter must hand unknown flags to the stdlib rather than
		// inventing a misleading "needs an argument" diagnosis.
		if !strings.Contains(err.Error(), "not defined") {
			t.Fatalf("err = %v, want the stdlib undefined-flag message", err)
		}
	})
	t.Run("unknown flag does not swallow the next positional", func(t *testing.T) {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		_ = fs.Bool("json", false, "")
		fs.SetOutput(&discardWriter{})
		_ = parseCLIArgs(fs, []string{"sub_1", "-jsonn", "sub_2"})
		// fs.Parse stops at the unknown flag; what matters is that the splitter
		// did not consume sub_2 as its value.
		flags, positional, err := splitCLIArgs(fs, []string{"sub_1", "-jsonn", "sub_2"})
		if err != nil {
			t.Fatalf("splitCLIArgs = %v, want nil", err)
		}
		if len(positional) != 2 || positional[0] != "sub_1" || positional[1] != "sub_2" {
			t.Fatalf("positional = %v, want [sub_1 sub_2]", positional)
		}
		if len(flags) != 1 || flags[0] != "-jsonn" {
			t.Fatalf("flags = %v, want [-jsonn]", flags)
		}
	})
	t.Run("dangling valued flag", func(t *testing.T) {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		_ = fs.String("config", "", "")
		fs.SetOutput(&discardWriter{})
		if err := parseCLIArgs(fs, []string{"sub_1", "-config"}); err == nil {
			t.Fatal("a valued flag with no value must error")
		}
	})
	// stdlib flag answers an unregistered -h/-help with usage and exit 0, not
	// with "flag needs an argument". The permutation must not degrade that.
	for _, helpFlag := range []string{"-h", "-help", "--help"} {
		t.Run("help idiom "+helpFlag, func(t *testing.T) {
			fs := flag.NewFlagSet("test", flag.ContinueOnError)
			_ = fs.Bool("json", false, "")
			fs.SetOutput(&discardWriter{})
			err := parseCLIArgs(fs, []string{"sub_1", helpFlag})
			if !errors.Is(err, flag.ErrHelp) {
				t.Fatalf("err = %v, want flag.ErrHelp", err)
			}
		})
	}
	t.Run("registered help flag is left alone", func(t *testing.T) {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		help := fs.Bool("help", false, "")
		fs.SetOutput(&discardWriter{})
		if err := parseCLIArgs(fs, []string{"sub_1", "-help"}); err != nil {
			t.Fatalf("parseCLIArgs = %v, want nil", err)
		}
		if !*help {
			t.Fatal("a registered -help flag must be parsed normally")
		}
	})
}

// TestParseTriStateFlag covers the subscription switches that need an explicit
// "leave it inherited" option, which a plain bool flag cannot express.
func TestParseTriStateFlag(t *testing.T) {
	for _, value := range []string{"true", "TRUE", "1", "yes", "on"} {
		got, err := parseTriStateFlag("x", value, false)
		if err != nil || got == nil || !*got {
			t.Errorf("parseTriStateFlag(%q) = %v, %v; want true", value, got, err)
		}
	}
	for _, value := range []string{"false", "0", "no", "off"} {
		got, err := parseTriStateFlag("x", value, false)
		if err != nil || got == nil || *got {
			t.Errorf("parseTriStateFlag(%q) = %v, %v; want false", value, got, err)
		}
	}
	for _, value := range []string{"inherit", "default", ""} {
		got, err := parseTriStateFlag("x", value, true)
		if err != nil || got != nil {
			t.Errorf("parseTriStateFlag(%q, inherit allowed) = %v, %v; want nil", value, got, err)
		}
	}
	if _, err := parseTriStateFlag("x", "", false); err == nil {
		t.Error("an empty value must error when inherit is not allowed")
	}
	if _, err := parseTriStateFlag("x", "maybe", true); err == nil {
		t.Error("an unrecognized value must error")
	}
}

// TestNoCallSiteDiscardsParseCLIArgsError is a static guard for the regression
// the permutation helper introduced: `_ = parseCLIArgs(...)` leaves fs.Parse
// unrun when the argument split fails, so every flag keeps its default and the
// verb silently executes with the wrong arguments. `inbox list -help` used to
// list the entire live inbox instead of failing.
//
// The guard scans real statements only, so the explanatory comment in cliutil.go
// does not trip it.
func TestNoCallSiteDiscardsParseCLIArgsError(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	scanned := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		scanned++
		for i, line := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//") {
				continue
			}
			if strings.Contains(trimmed, "_ = parseCLIArgs(") {
				t.Errorf("%s:%d discards the parse error: %s\nuse mustParseCLIArgs(fs, args) instead", name, i+1, trimmed)
			}
		}
	}
	if scanned < 20 {
		t.Fatalf("scanned only %d files; the guard would pass vacuously", scanned)
	}
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// TestRunHistoryHonoursTrailingFlags is the reviewer's P4 follow-up: `history` is
// the highest-frequency read-only entry point for Proxy debugging, and its own
// usage string advertised `cc-stand history <subscription_id> [--limit N]` while
// the implementation stopped parsing at the subscription id. `--limit 50`
// therefore silently returned the default 20 rows — wrong data with no error,
// which is the exact failure class this MR exists to remove.
func TestRunHistoryHonoursTrailingFlags(t *testing.T) {
	// This is a fresh local CLI invocation. Other in-process command tests
	// can leave a cached turn capability that a new process would not have.
	resetMissionTestCapability(t)
	t.Setenv(bridge.ProxySubscriptionEnv, "")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "")
	cases := []struct {
		name      string
		args      []string
		wantLimit float64
		wantSub   string
	}{
		{
			name:      "flag after positional",
			args:      []string{"sub_hist", "-limit", "50"},
			wantLimit: 50, wantSub: "sub_hist",
		},
		{
			name:      "flag before positional",
			args:      []string{"-limit", "7", "sub_hist"},
			wantLimit: 7, wantSub: "sub_hist",
		},
		{
			name:      "default when no flag given",
			args:      []string{"sub_hist"},
			wantLimit: 20, wantSub: "sub_hist",
		},
		{
			name:      "double-dash form after positional",
			args:      []string{"sub_hist", "--limit", "3"},
			wantLimit: 3, wantSub: "sub_hist",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(bridge.ProxySubscriptionHeader) != "" || r.Header.Get(bridge.ProxyTurnCapabilityHeader) != "" {
					t.Error("local history request unexpectedly carried a Proxy binding")
				}
				if r.URL.Path != "/api/internal/history" {
					http.NotFound(w, r)
					return
				}
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Errorf("decode body: %v", err)
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"content": "ok"})
			}))
			defer srv.Close()

			cfgPath := writeExecuteTestConfig(t, srv.URL)
			args := append([]string{"-config", cfgPath}, tc.args...)
			_ = captureStdout(t, func() { runHistory(args) })

			if got == nil {
				t.Fatal("history did not reach the server")
			}
			if limit, _ := got["limit"].(float64); limit != tc.wantLimit {
				t.Errorf("limit = %v, want %v", got["limit"], tc.wantLimit)
			}
			if sub, _ := got["subscription_id"].(string); sub != tc.wantSub {
				t.Errorf("subscription_id = %v, want %v", got["subscription_id"], tc.wantSub)
			}
		})
	}
}
