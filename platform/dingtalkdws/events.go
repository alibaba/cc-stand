package dingtalkdws

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// MessageEvent is a discovery hint. Only history can prove message contents,
// mentions, identity and continuous coverage; the body is never retained here.
type MessageEvent struct {
	ConversationID string
	MessageID      string
	SingleChat     bool
	CreatedAt      time.Time
}

// MessageEventProfile resolves a stable explicit selector before a host claims
// its subscription-creation budget. Blank/current-only identities fail closed.
func (a *Adapter) MessageEventProfile(ctx context.Context, profile string) (string, error) {
	selector, err := a.sourceProfile(ctx, platformapi.Source{Profile: strings.TrimSpace(profile)}, Message{})
	if err != nil || selector == "" {
		return "", fmt.Errorf("dingtalkdws: event stream requires a resolved explicit profile")
	}
	return selector, nil
}

// ListenMessageEvents consumes both receive streams using a pinned identity.
// It makes one subscription attempt. DWS owns reconnects after ready; callers
// must not restart this command indefinitely on subscription creation failures.
func (a *Adapter) ListenMessageEvents(ctx context.Context, profile string, ready func(), receive func(MessageEvent)) error {
	selector, err := a.MessageEventProfile(ctx, profile)
	if err != nil {
		return err
	}
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(streamCtx, a.DWSBin, a.withProfile(selector).argsWithProfile([]string{
		"event", "consume", "user_im_message_receive_o2o_all", "user_im_message_receive_group_all",
		"--flatten", "--format", "ndjson"})...)
	cmd.Env = append(DWSCommandEnv(os.Environ()), "GODEBUG=netdns=go")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("dingtalkdws: open event input")
	}
	defer func() {
		// Cancel reports the close error to os/exec below. After Run returns,
		// this is only local cleanup; Cancel may already have closed the pipe.
		_ = stdin.Close()
	}()
	// EOF lets DWS clean subscriptions owned by this consumer. Do not terminate
	// its shared bus or force-unsubscribe a subscription reused by another app.
	cmd.Cancel = func() error { return stdin.Close() }
	cmd.WaitDelay = 5 * time.Second
	startup := time.AfterFunc(30*time.Second, cancel)
	defer startup.Stop()
	var once sync.Once
	cmd.Stderr = &eventLineWriter{limit: 64 << 10, cancel: cancel, line: func(line []byte) error {
		if strings.HasPrefix(string(line), "[event] ready event_count=2 ") && streamCtx.Err() == nil {
			once.Do(func() { startup.Stop(); ready() })
		}
		return nil // stderr may contain credentials: never return or log it.
	}}
	cmd.Stdout = &eventLineWriter{limit: 2 << 20, cancel: cancel, line: func(line []byte) error {
		var raw struct {
			Type           string `json:"type"`
			ConversationID string `json:"conversation_id"`
			MessageID      string `json:"message_id"`
			CreateTime     string `json:"create_time"`
		}
		if json.Unmarshal(line, &raw) != nil || raw.ConversationID == "" || len(raw.ConversationID) > 4096 || len(raw.MessageID) > 4096 {
			cancel()
			return fmt.Errorf("invalid event hint")
		}
		if raw.Type != "user_im_message_receive_o2o_all" && raw.Type != "user_im_message_receive_group_all" {
			return nil
		}
		receive(MessageEvent{ConversationID: raw.ConversationID, MessageID: raw.MessageID,
			SingleChat: raw.Type == "user_im_message_receive_o2o_all", CreatedAt: parseMessageCreateTime(raw.CreateTime)})
		return nil
	}}
	if err := cmd.Run(); ctx.Err() != nil {
		return ctx.Err()
	} else if err != nil {
		return fmt.Errorf("dingtalkdws: event consumer unavailable; using polling")
	}
	return fmt.Errorf("dingtalkdws: event consumer exited; using polling")
}

// os/exec owns the pipe-copy goroutines and bounds their join with WaitDelay.
// Unlike scanner goroutines joined before Wait, an inherited pipe cannot hang
// shutdown forever. Each writer is used by exactly one pipe-copy goroutine.
type eventLineWriter struct {
	buffer []byte
	limit  int
	line   func([]byte) error
	cancel context.CancelFunc
}

func (w *eventLineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		part := p
		if i >= 0 {
			part = p[:i]
		}
		if len(w.buffer)+len(part) > w.limit {
			if w.cancel != nil {
				w.cancel()
			}
			return 0, io.ErrShortBuffer
		}
		w.buffer = append(w.buffer, part...)
		if i < 0 {
			break
		}
		if len(bytes.TrimSpace(w.buffer)) > 0 {
			if err := w.line(w.buffer); err != nil {
				return 0, err
			}
		}
		w.buffer = w.buffer[:0]
		p = p[i+1:]
	}
	return n, nil
}
