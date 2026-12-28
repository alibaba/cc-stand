package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

func TestPluginActReadsFlagsAroundTheAction(t *testing.T) {
	resetMissionTestCapability(t)
	resetContextFileEnv(t)
	var path string
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, got = r.URL.Path, nil
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	t.Setenv(serverAddrEnv, srv.URL)

	const params = `{"title":"评审会"}`
	want := map[string]any{"stand_id": "s1", "cc_id": "c1", "item_id": "", "params": map[string]any{"title": "评审会", "location": "3 号会议室"}}
	for _, args := range [][]string{
		{"calendar:event_create", "--stand", "s1", "--cc", "c1", "--params", params, "--location", "3 号会议室"},
		{"--stand", "s1", "--cc", "c1", "--params", params, "--location", "3 号会议室", "calendar:event_create"},
		{"--stand=s1", "calendar:event_create", "--cc=c1", "--params=" + params, "--location", "3 号会议室"},
	} {
		if err := runPluginActCommand(args, io.Discard); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if path != "/api/plugins/calendar/actions/event_create" || !reflect.DeepEqual(got, want) {
			t.Fatalf("%v sent %s %v, want %v", args, path, got, want)
		}
	}

	path = ""
	for _, args := range [][]string{
		{}, {"calendar"}, {":event_create"}, {"calendar:event_create", "--unknown", "x"},
		{"calendar:event_create", "--params", "{title:"}, {"calendar:event_create", "--params", "null"},
		{"calendar:event_create", "--params", `{"title":`, `"评审会"}`}, // 没加引号，被 shell 拆开
	} {
		if err := runPluginActCommand(args, io.Discard); !errors.Is(err, errPluginActUsage) || path != "" {
			t.Fatalf("%v: err %v, request %q; want a usage error and no request", args, err, path)
		}
	}
}

// 会话里只有对话标识、没有轮次凭证时，先换到当前轮次的凭证，不能以匿名身份执行。
func TestPluginActUsesTheCurrentTurn(t *testing.T) {
	resetMissionTestCapability(t)
	resetContextFileEnv(t)
	t.Setenv(bridge.ProxySubscriptionEnv, "standchat_s1~cc:c1")
	status, acted := http.StatusOK, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/internal/proxy/context" {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"item_id":"round","revision":1,"turn_capability":"synthetic-capability"}`)
			return
		}
		acted++
		if r.Header.Get(bridge.ProxyTurnCapabilityHeader) != "synthetic-capability" || r.Header.Get(bridge.ProxySubscriptionHeader) != "standchat_s1~cc:c1" {
			t.Error("the action was sent without the turn identity")
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	t.Setenv(serverAddrEnv, srv.URL)
	args := []string{"calendar:event_delete", "--id", "ev-1"}
	if err := runPluginActCommand(args, io.Discard); err != nil || acted != 1 {
		t.Fatalf("err %v, actions %d", err, acted)
	}

	status = http.StatusConflict
	if err := runPluginActCommand(args, io.Discard); err == nil || acted != 1 {
		t.Fatalf("without a turn: err %v, actions %d; want no action", err, acted)
	}
	status = http.StatusOK
	t.Setenv(bridge.ExecIDEnv, "exec-1")
	if err := runPluginActCommand(args, io.Discard); err == nil || acted != 1 {
		t.Fatalf("from an execution: err %v, actions %d; want no action", err, acted)
	}
}

func TestParseWithPositionals(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	asJSON, name := fs.Bool("json", false, ""), fs.String("name", "", "")
	pos, err := parseWithPositionals(fs, strings.Fields("a --json b --name x"))
	if err != nil || !reflect.DeepEqual(pos, []string{"a", "b"}) || !*asJSON || *name != "x" {
		t.Fatalf("positionals %v json %v name %q err %v", pos, *asJSON, *name, err)
	}
}
