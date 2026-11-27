package dingtalkdws

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMessageEventsPinProfileAndCloseOwnedConsumer(t *testing.T) {
	dir := t.TempDir()
	bin, calls, closed := filepath.Join(dir, "dws"), filepath.Join(dir, "calls"), filepath.Join(dir, "closed")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
echo '[event] ready event_count=2 bus_pid=42' >&2
echo '{"type":"user_im_message_receive_group_all","conversation_id":"cid-one","message_id":"m-one","content":"private-content","create_time":"2026-10-23T08:00:00Z"}'
echo '{"type":"user_im_message_receive_group_all","conversation_id":"cid-one","message_id":"m-local","create_time":"2026-10-23 16:00:00"}'
echo '{"type":"user_im_message_receive_o2o_all","conversation_id":"cid-two","message_id":"m-millis","create_time":"1000"}'
while IFS= read -r line; do :; done
echo closed > %q
`, calls, closed)
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a := New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready, received, done := make(chan struct{}, 1), make(chan MessageEvent, 3), make(chan error, 1)
	go func() {
		done <- a.ListenMessageEvents(ctx, "corp-one:user-one", func() { ready <- struct{}{} }, func(e MessageEvent) { received <- e })
	}()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("consumer never became ready")
	}
	select {
	case event := <-received:
		if event.ConversationID != "cid-one" || event.MessageID != "m-one" || event.SingleChat || event.CreatedAt.IsZero() {
			t.Fatalf("invalid event hint: %+v", event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("event missing")
	}
	for _, want := range []struct {
		id     string
		at     time.Time
		direct bool
	}{
		{"m-local", time.Date(2026, 10, 23, 16, 0, 0, 0, time.Local), false},
		{"m-millis", time.UnixMilli(1000), true},
	} {
		select {
		case event := <-received:
			if event.MessageID != want.id || !event.CreatedAt.Equal(want.at) || event.SingleChat != want.direct {
				t.Fatalf("event %s = %+v; want time %v, direct %v", want.id, event, want.at, want.direct)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("event %s missing", want.id)
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("exit = %v", err)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("consumer did not join")
	}
	if _, err := os.Stat(closed); err != nil {
		t.Fatal("consumer did not receive stdin EOF")
	}
	data, _ := os.ReadFile(calls)
	if !strings.Contains(string(data), "--profile corp-one:user-one") || strings.Contains(string(data), "--ephemeral") || strings.Contains(string(data), "event stop") {
		t.Fatalf("unsafe subscription ownership: %s", data)
	}
}

func TestMessageEventsFailureDoesNotExposeOutputOrUseCurrentProfile(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'secret-token and private-content' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	a := New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	err := a.ListenMessageEvents(context.Background(), "corp-one", func() { t.Error("unexpected ready") }, func(MessageEvent) { t.Error("unexpected event") })
	if err == nil || strings.Contains(err.Error(), "secret-token") || strings.Contains(err.Error(), "private-content") {
		t.Fatalf("unsafe error: %v", err)
	}
	err = a.ListenMessageEvents(context.Background(), "", func() {}, func(MessageEvent) {})
	if err == nil || !strings.Contains(err.Error(), "explicit profile") {
		t.Fatalf("blank/current identity accepted: %v", err)
	}
}

func TestMessageEventLineFramingIsBoundedAndHandlesSplitWrites(t *testing.T) {
	var lines []string
	cancelled := false
	w := &eventLineWriter{limit: 8, cancel: func() { cancelled = true }, line: func(line []byte) error { lines = append(lines, string(line)); return nil }}
	for _, chunk := range []string{"ab", "c\nde", "f\n"} {
		if _, err := w.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(lines, ",") != "abc,def" {
		t.Fatal(lines)
	}
	if _, err := w.Write([]byte("123456789")); err == nil || !cancelled {
		t.Fatal("oversized output did not stop consumer")
	}
}
