package pluginrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const largeID = "18446744073709551615"

func options() Options {
	return Options{Offer: Offer{Protocol: Version, ConnectorID: "test", APIVersions: []int{2, 1}}, Timeout: 5 * time.Second}
}

func manifest() Hello {
	return Hello{Protocol: Version, ConnectorID: "test", APIVersion: 1, AuthModel: "plugin",
		Capabilities: []Method{Read, Prepare, Deliver, Stream, History, Roster, Media, React, Recall, Receipt, Identity, ResolveSource, Conversations, Ack}}
}

func source() Source { return Source{Type: "group", Profile: "work", ConversationID: "channel"} }

func message() Message {
	return Message{ID: largeID, ConversationID: "channel", AgentSent: AgentSentNo, Content: "line one\nline two", Provenance: UntrustedExternal}
}

func outbound(op string) Outbound        { return Outbound{Source: source(), Text: "text", OperationID: op} }
func delivery(op string) *DeliverRequest { q := DeliverRequest(outbound(op)); return &q }

type fixture struct {
	crashFile string
	cancelled chan struct{}
	count     atomic.Int32
}

func newFixture() *fixture { return &fixture{cancelled: make(chan struct{}, 1)} }

func (f *fixture) Call(ctx context.Context, q Request, emit Emit) (Result, error) {
	switch r := q.(type) {
	case *IdentityRequest:
		return Result{Identity: &SelfInfo{UserID: largeID, Name: "account", Workspace: "work", Provenance: UntrustedExternal}}, nil
	case *ResolveSourceRequest:
		out := r.Source
		out.Profile = "canonical"
		return Result{Source: &out}, nil
	case *ConversationsRequest:
		return Result{Conversations: &ConversationPage{Entries: []ActiveConversation{{ID: "channel", Source: source(), UnreadCount: 1, LastMessageCreateUnixMilli: 123, Provenance: UntrustedExternal}}, BatchID: largeID}}, nil
	case *AckRequest:
		if r.BatchID != largeID {
			return Result{}, ErrRemote
		}
		return Result{Mutation: &Mutation{Outcome: Confirmed}}, nil
	case *ReadRequest:
		if r.Cursor == "extended" {
			return Result{Page: &Page{Messages: []Message{extendedMessage()}, LocalBuffer: true, HoldAutomation: true, Start: true, Skipped: r.Through, BatchID: largeID}}, nil
		}
		switch r.Cursor {
		case "panic":
			panic("sensitive failure")
		case "error":
			return Result{}, errors.New("sensitive failure")
		case "oversize":
			return Result{Page: &Page{Messages: []Message{}, Cursor: strings.Repeat("x", MaxFrame)}}, nil
		}
		return Result{Page: &Page{Messages: []Message{message()}, Complete: true, CoveredThrough: r.Through}}, nil
	case *HistoryRequest:
		if r.Cursor == "stale" {
			return Result{}, fmt.Errorf("history: %w", ErrCursor)
		}
		return Result{Page: &Page{Messages: []Message{message()}, Start: true}}, nil
	case *PrepareRequest:
		o := Outbound(*r)
		if o.Source.Profile == "" || o.Source.Profile == "alias" {
			o.Source.Profile = "canonical"
		}
		if o.OperationID == "redirect" {
			o.Source.ConversationID = "other"
		}
		return Result{Prepared: &o}, nil
	case *DeliverRequest:
		f.count.Add(1)
		if f.crashFile != "" {
			file, err := os.OpenFile(f.crashFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
			if err != nil {
				os.Exit(4)
			}
			_, _ = file.WriteString("x")
			_ = file.Close()
			os.Exit(23)
		}
		switch r.OperationID {
		case "timeout":
			<-ctx.Done()
			f.cancelled <- struct{}{}
			return Result{}, ctx.Err()
		case "error":
			return Result{}, io.ErrUnexpectedEOF
		case "panic":
			panic("connector panic")
		}
		return Result{Mutation: &Mutation{Outcome: MutationOutcome(r.OperationID), Receipt: &SendReceipt{OpenTaskID: largeID}}}, nil
	case *ReactRequest, *RecallRequest, *ReceiptRequest:
		return Result{Mutation: &Mutation{Outcome: Confirmed, MessageID: largeID}}, nil
	case *StreamRequest:
		if r.Cursor == "account" {
			for _, e := range accountEvents() {
				if err := emit(e); err != nil {
					return Result{}, err
				}
			}
			return Result{}, nil
		}
		msg := message()
		send := func(key string) error { return emit(Event{Cursor: "cursor-" + key, DedupKey: key, Message: &msg}) }
		if err := send("a"); err != nil {
			return Result{}, err
		}
		switch r.Cursor {
		case "block":
			<-ctx.Done()
			f.cancelled <- struct{}{}
			return Result{}, ctx.Err()
		case "flood":
			for i := range streamBuffer * 4 {
				if err := send(strconv.Itoa(i)); err != nil {
					break
				}
			}
			<-ctx.Done()
			f.cancelled <- struct{}{}
			return Result{}, ctx.Err()
		}
		if err := send("a"); err != nil {
			return Result{}, err
		}
		return Result{}, send("b")
	case *RosterRequest:
		if r.Query == "wait-cancel" {
			select {
			case <-f.cancelled:
			case <-ctx.Done():
				return Result{}, ctx.Err()
			}
		}
		return Result{Roster: &RosterPage{Entries: []Contact{{ID: largeID, Kind: "user", Name: r.Query, Provenance: UntrustedExternal}}}}, nil
	case *MediaRequest:
		return Result{Media: &MediaChunk{Data: []byte{0, 13, 10, 255}, Provenance: UntrustedExternal}}, nil
	case *ShutdownRequest:
		return Result{}, nil
	}
	return Result{}, ErrUnsupported
}

// TestPluginProcess runs as a real plugin binary, with no go test output on stdout.
func TestPluginProcess(t *testing.T) {
	args := flag.Args()
	if len(args) < 1 || args[0] != "pluginrpc-test" {
		return
	}
	for _, key := range []string{"PLUGINRPC_FAKE_SECRET", "HOME", "USERPROFILE", "PATH"} {
		if _, ok := os.LookupEnv(key); ok {
			os.Exit(3)
		}
	}
	_, _ = io.WriteString(os.Stderr, strings.Repeat("diagnostic", 10000))
	f := newFixture()
	info := manifest()
	if len(args) > 1 {
		if args[1] == "host-auth" {
			info.AuthModel = "host"
		} else {
			f.crashFile = args[1]
		}
	}
	if Serve(context.Background(), os.Stdin, os.Stdout, info, f) != nil {
		os.Exit(5)
	}
	os.Exit(0)
}

func startChild(t *testing.T, extra ...string) *Host {
	t.Helper()
	t.Setenv("PLUGINRPC_FAKE_SECRET", "must-not-inherit")
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := append([]string{"-test.run=^TestPluginProcess$", "--", "pluginrpc-test"}, extra...)
	h, err := Start(t.Context(), bin, args, options())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	if !h.StderrTruncated() {
		t.Fatal("stderr was not drained and capped")
	}
	return h
}

func local(t *testing.T, f Connector, info Hello) *Host {
	t.Helper()
	var reg Registry
	if err := reg.Register(info, func() (Connector, error) { return f, nil }); err != nil {
		t.Fatal(err)
	}
	h, err := reg.Open(t.Context(), options())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func call(t *testing.T, h *Host, q Request) Result {
	t.Helper()
	out, err := h.Call(t.Context(), q, nil)
	if err != nil {
		t.Fatalf("%s: %v", q.Method(), err)
	}
	return out
}

func TestContract(t *testing.T) {
	for _, mode := range []string{"inproc", "stdio"} {
		t.Run(mode, func(t *testing.T) {
			var h *Host
			if mode == "inproc" {
				h = local(t, newFixture(), manifest())
			} else {
				h = startChild(t)
			}
			testExtendedContract(t, h)
			info := h.Hello()
			if !info.accepts(options().Offer) || info.AuthModel != "plugin" || !slices.Equal(info.Capabilities, manifest().Capabilities) {
				t.Fatal(info)
			}
			info.Capabilities[0] = Recall
			stamp := "2026-01-01T00:00:00Z"
			page := call(t, h, &ReadRequest{Source: source(), Through: stamp}).Page
			if !page.Complete || page.CoveredThrough != stamp || len(page.Messages) != 1 || page.Messages[0].ID != largeID ||
				page.Messages[0].AgentSent != AgentSentNo || page.Messages[0].Content != message().Content {
				t.Fatal("incorrect read")
			}
			if !call(t, h, &HistoryRequest{Source: source(), Before: stamp}).Page.Start {
				t.Fatal("history")
			}
			for _, want := range []MutationOutcome{Confirmed, Rejected, Unknown} {
				o := PrepareRequest(outbound(string(want)))
				prepared := call(t, h, &o).Prepared
				write := DeliverRequest(*prepared)
				got := call(t, h, &write).Mutation
				if got.Outcome != want || got.Receipt.OpenTaskID != largeID || got.MessageID != "" {
					t.Fatal(got)
				}
				receipt := ReceiptRequest(*got.Receipt)
				if call(t, h, &receipt).Mutation.MessageID != largeID {
					t.Fatal("receipt")
				}
			}
			recall := RecallRequest{Source: source(), OperationID: "op", MessageID: largeID}
			for _, q := range []Request{&ReactRequest{RecallRequest: recall, Emoji: "wave"}, &recall} {
				if call(t, h, q).Mutation.Outcome != Confirmed {
					t.Fatal(q.Method())
				}
			}
			if call(t, h, &RosterRequest{}).Roster.Entries[0].ID != largeID {
				t.Fatal("roster")
			}
			chunk := call(t, h, &MediaRequest{Source: source(), MessageID: largeID, ResourceID: "r"}).Media
			if !slices.Equal(chunk.Data, []byte{0, 13, 10, 255}) {
				t.Fatal("media")
			}
			var cursors []string
			_, err := h.Call(t.Context(), &StreamRequest{Source: source()}, func(e Event) error {
				cursors = append(cursors, e.Cursor)
				return nil
			})
			if err != nil || !slices.Equal(cursors, []string{"cursor-a", "cursor-b"}) {
				t.Fatal(cursors, err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
			defer cancel()
			var pushed bool
			_, err = h.Call(ctx, &StreamRequest{Source: source(), Cursor: "block"}, func(e Event) error {
				pushed = true
				// The reader must remain available while a stream is in progress.
				_, err := h.Call(ctx, &ReadRequest{Source: source()}, nil)
				return err
			})
			if !pushed || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("stream timeout", err)
			}
			call(t, h, &RosterRequest{Query: "wait-cancel"})
			if err = h.Shutdown(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err = h.Call(t.Context(), &RosterRequest{}, nil); !errors.Is(err, ErrClosed) {
				t.Fatal(err)
			}
		})
	}
}

func TestCrashDoesNotReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "attempts")
	h := startChild(t, path)
	if m := call(t, h, delivery("confirmed")).Mutation; m.Outcome != Unknown {
		t.Fatal(m)
	}
	if _, err := h.Call(t.Context(), &RosterRequest{}, nil); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	_ = h.Close()
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "x" {
		t.Fatalf("attempts=%d err=%v", len(b), err)
	}
}

func TestAmbiguousMutations(t *testing.T) {
	f := newFixture()
	h := local(t, f, manifest())
	for _, op := range []string{"panic", "error", "invalid-outcome"} {
		if call(t, h, delivery(op)).Mutation.Outcome != Unknown {
			t.Fatal(op)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	result, err := h.Call(ctx, delivery("timeout"), nil)
	if err != nil || result.Mutation.Outcome != Unknown {
		t.Fatal(result, err)
	}
	call(t, h, &RosterRequest{Query: "wait-cancel"})
	if f.count.Load() != 4 {
		t.Fatal("mutation replay")
	}
}

func TestBackpressureAndShutdown(t *testing.T) {
	f := newFixture()
	h := local(t, f, manifest())
	count := 0
	_, err := h.Call(t.Context(), &StreamRequest{Source: source(), Cursor: "flood"}, func(e Event) error {
		count++
		if count == 1 {
			// Block consumption until the host observes overflow and cancels.
			call(t, h, &RosterRequest{Query: "wait-cancel"})
		}
		return nil
	})
	if !errors.Is(err, ErrBusy) || count > streamBuffer+1 {
		t.Fatal(count, err)
	}
	started := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		_, err := h.Call(t.Context(), &StreamRequest{Source: source(), Cursor: "block"}, func(e Event) error { close(started); return nil })
		result <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no stream notification")
	}
	if err = h.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = <-result; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestRegistry(t *testing.T) {
	var r Registry
	info := manifest()
	info.Capabilities = []Method{Read}
	f := func() (Connector, error) {
		if _, ok := r.Lookup("test"); !ok {
			return nil, ErrProtocol
		}
		return newFixture(), nil
	}
	if r.Register(info, f) != nil || r.Register(info, f) == nil {
		t.Fatal("registration")
	}
	info.Capabilities[0] = Deliver
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			other := manifest()
			other.ConnectorID = "test-" + strconv.Itoa(i)
			if err := r.Register(other, f); err != nil {
				t.Error(err)
			}
			for range 25 {
				d, ok := r.Lookup("test")
				if !ok || !d.Supports(Read) || d.Supports(Deliver) {
					t.Error("capability alias")
					return
				}
				d.Capabilities[0] = Deliver
			}
		}()
	}
	wg.Wait()
	h, err := r.Open(t.Context(), options())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	if _, err = h.Call(t.Context(), delivery("confirmed"), nil); err != ErrUnsupported {
		t.Fatal(err)
	}
	for _, o := range []Offer{{2, "test", []int{1}}, {1, "test", []int{3}}, {1, "wrong", []int{1}}} {
		if _, err = r.Open(t.Context(), Options{Offer: o}); err == nil {
			t.Fatal(o)
		}
	}
	for _, caps := range [][]Method{{Read, Read}, {Deliver}, {"invalid"}, {Shutdown}} {
		invalid := manifest()
		invalid.Capabilities = caps
		var other Registry
		if other.Register(invalid, f) == nil {
			t.Fatal(caps)
		}
	}
}

func TestMalformedFrames(t *testing.T) {
	in, w := io.Pipe()
	out, writer := io.Pipe()
	defer func() { _ = out.Close() }()
	defer func() { _ = w.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	info := manifest()
	info.Capabilities = []Method{Read, Recall}
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, in, writer, info, newFixture()) }()
	reader := bufio.NewReader(out)
	send := func(line string, want int) {
		t.Helper()
		if _, err := io.WriteString(w, line+"\n"); err != nil {
			t.Fatal(err)
		}
		b, err := readFrame(reader, false)
		if err != nil {
			t.Fatal(err)
		}
		var r rpcResponse
		if checkFrame(b) != nil || decode(b, &r) != nil || r.JSONRPC != "2.0" || (r.Error == nil) == (r.Result == nil) {
			t.Fatal("invalid reply")
		}
		if want == 0 {
			if r.Error != nil || r.ID == nil {
				t.Fatal(string(b))
			}
		} else if r.Error == nil || r.Error.Code != want {
			t.Fatal(want, string(b))
		}
	}
	const greeting = `{"jsonrpc":"2.0","id":"1","method":"plugin.hello","params":{"protocol":1,"connector_id":"test","api_versions":[1]}}`
	const read = `{"jsonrpc":"2.0","id":"2","method":"connector.read","params":{"source":{"type":"group","target":"chat"}}}`
	send("{bad", -32700)
	send(greeting+" {}", -32700)
	send("[]", -32600)
	send(strings.Repeat("x", MaxFrame+1)+greeting, -32001)
	send(strings.Replace(greeting, "2.0", "1.0", 1), -32600)
	send(strings.Replace(greeting, `"protocol":1`, `"protocol":2`, 1), -32602)
	send(strings.Replace(greeting, `[1]`, `[2]`, 1), -32602)
	for _, id := range []string{`0`, `null`, `""`, `"01"`, `"-1"`, `"bad"`, `"1","id":"2"`, `"1","ID":"2"`} {
		send(strings.Replace(greeting, `"1"`, id, 1), -32600)
	}
	for _, params := range []string{"", `,"params":[]`, `,"params":null`, `,"params":1`, `,"params":"x"`} {
		send(`{"jsonrpc":"2.0","id":"2","method":"connector.read"`+params+"}", -32600)
	}
	send(read, -32002)
	send(greeting, 0)
	send(greeting, -32602)
	send(`{"jsonrpc":"2.0","id":"2","method":"connector.read"}`, -32600)
	send(`{"jsonrpc":"2.0","id":"2","method":"connector.read","params":false}`, -32600)
	send(strings.Replace(read, "connector.read", "connector.deliver", 1), -32601)
	send(strings.Replace(read, `"target":"chat"`, `"target":9223372036854775807`, 1), -32602)
	send(strings.Replace(read, `"target":"chat"`, `"raw":{}`, 1), -32602)
	send(`{"jsonrpc":"2.0","id":"3","method":"connector.recall","params":{"source":{"type":"user","target":"a"},"message_id":18446744073709551615,"operation_id":"op"}}`, -32602)
	send(read, 0)
	send(`{"jsonrpc":"2.0","id":"4","method":"plugin.shutdown","params":{}}`, 0)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestInvalidResultsAndLimits(t *testing.T) {
	h := local(t, newFixture(), manifest())
	for _, cursor := range []string{"panic", "error", "oversize"} {
		_, err := h.Call(t.Context(), &ReadRequest{Source: source(), Cursor: cursor}, nil)
		want := ErrRemote
		if cursor == "oversize" {
			want = ErrOversize
		}
		if err != want {
			t.Fatal(err)
		}
	}
	if _, err := h.Call(t.Context(), &RosterRequest{Query: strings.Repeat("x", MaxFrame)}, nil); err != ErrOversize {
		t.Fatal(err)
	}
	if _, err := h.Call(t.Context(), &PrepareRequest{Source: source(), Text: "text", OperationID: "redirect"}, nil); err != ErrRemote {
		t.Fatal(err)
	}
	for _, q := range []Request{nil, (*ReadRequest)(nil), &ReadRequest{}, &RecallRequest{}, &ReactRequest{}, &DeliverRequest{}} {
		if _, err := h.Call(t.Context(), q, nil); err != ErrProtocol {
			t.Fatal(q, err)
		}
	}
	call(t, h, &ReadRequest{Source: source()})
	for _, v := range []string{`{"id":18446744073709551615,"conversation_id":"ch","provenance":"untrusted_external"}`,
		`{"id":"a","conversation_id":"ch","agent_sent":"false","provenance":"untrusted_external"}`,
		`{"id":"a","conversation_id":"ch","provenance":"trusted"}`,
		`{"id":"a","conversation_id":"ch","raw":{"token":"redacted"}}`} {
		var m Message
		if decode([]byte(v), &m) == nil && m.valid() {
			t.Fatal("accepted invalid message")
		}
	}
}

func TestBadChildOutput(t *testing.T) {
	for _, bad := range []string{
		`{"jsonrpc":"2.0","id":"2","result":{"page":{"messages":[{"id":42,"conversation_id":"c","provenance":"untrusted_external"}]}}}`,
		`{"jsonrpc":"2.0","id":2,"result":{}}`,
		`{"jsonrpc":"1.0","id":"2","result":{}}`,
		`{"jsonrpc":"2.0","id":"2","result":{},"error":{"code":-1,"message":"private"}}`,
		strings.Repeat("x", MaxFrame+1),
	} {
		h := newHost(options())
		reader, stdin := io.Pipe()
		stdout, writer := io.Pipe()
		h.in, h.out = stdin, stdout
		go func() {
			defer close(h.exited)
			defer func() { _ = reader.Close() }()
			defer func() { _ = writer.Close() }()
			r := bufio.NewReader(reader)
			_, _ = readFrame(r, false)
			info, _ := json.Marshal(manifest())
			_, _ = fmt.Fprintf(writer, "{\"jsonrpc\":\"2.0\",\"id\":\"1\",\"result\":%s}\n", info)
			_, _ = readFrame(r, false)
			_, _ = io.WriteString(writer, bad+"\n")
		}()
		if _, err := h.negotiate(t.Context(), options().Offer); err != nil {
			t.Fatal(err)
		}
		_, err := h.Call(t.Context(), &ReadRequest{Source: source()}, nil)
		if err != ErrProtocol && err != ErrOversize {
			t.Fatal(err)
		}
		_ = h.Close()
	}
}

func extendedMessage() Message {
	m := message()
	m.ClientMessageID = largeID
	m.EditedAt = 1234
	m.Deleted = true
	m.SenderKind = SenderUnverified
	m.IsBot, m.System, m.MentionsMe = true, true, true
	m.MentionIDs = []string{largeID}
	m.QuotedMessage = &QuotedMessage{ID: largeID, Sender: "user", Content: "quote"}
	m.Attachments = []Attachment{{ResourceID: largeID, Kind: "video", Type: "file", FileName: "video", MimeType: "video/mp4", PosterID: "poster", Size: 42, DurationMS: 200, Transcript: "caption"}}
	m.RichRefs = []RichRef{{ID: largeID, Kind: "document", NodeID: largeID, MinutesID: largeID}}
	m.Card = &MessageCard{Title: "display", Blocks: []CardBlock{{Kind: "row", Children: []CardBlock{{Kind: "text", Text: "sample"}}}}}
	m.Reactions = []MessageReaction{{Emoji: "wave", Users: []string{largeID}, Count: 1}}
	return m
}

func accountEvents() []Event {
	m := extendedMessage()
	return []Event{
		{Cursor: "1", DedupKey: "a", Message: &m, Revised: true},
		{Cursor: "2", DedupKey: "b", Reaction: &ReactionChange{ConversationID: "channel", MessageID: largeID, Emoji: "wave", User: largeID, Removed: true}},
		{Cursor: "3", DedupKey: "c", Hint: &Hint{ConversationID: "another", SingleChat: true}},
	}
}

func testExtendedContract(t *testing.T, h *Host) {
	t.Helper()
	if call(t, h, &IdentityRequest{Profile: "work"}).Identity.UserID != largeID {
		t.Fatal("identity")
	}
	for _, profile := range []string{"", "alias"} {
		s := source()
		s.Profile = profile
		target := call(t, h, &ResolveSourceRequest{Source: s}).Source
		if target.Profile != "canonical" {
			t.Fatal("unresolved profile")
		}
		q := &PrepareRequest{Source: s, OperationID: "ok", OriginalID: largeID, Thread: true, Note: "caption", MediaType: "file", ResourceID: largeID}
		got := call(t, h, q).Prepared
		if got.Source != *target || !got.Thread || got.Note != q.Note {
			t.Fatal("profile normalization or reply lost")
		}
	}
	chats := call(t, h, &ConversationsRequest{Profile: "work", Limit: 1}).Conversations
	if chats.Entries[0].Source != source() || chats.Entries[0].UnreadCount != 1 {
		t.Fatal("conversations")
	}
	stamp := "2026-03-01T00:00:00Z"
	page := call(t, h, &ReadRequest{Source: source(), Cursor: "extended", Through: stamp}).Page
	if !page.Start || !page.LocalBuffer || !page.HoldAutomation || page.Skipped != stamp || page.BatchID != chats.BatchID || !reflect.DeepEqual(page.Messages, []Message{extendedMessage()}) {
		t.Fatal("lost message or read state")
	}
	if call(t, h, &AckRequest{Profile: "work", BatchID: page.BatchID}).Mutation.Outcome != Confirmed {
		t.Fatal("ack")
	}
	if call(t, h, &AckRequest{Profile: "work", BatchID: "invalid"}).Mutation.Outcome != Unknown {
		t.Fatal("ambiguous ack")
	}
	if _, err := h.Call(t.Context(), &HistoryRequest{Source: source(), Cursor: "stale"}, nil); !errors.Is(err, ErrCursor) {
		t.Fatal(err)
	}
	var events []Event
	_, err := h.Call(t.Context(), &StreamRequest{Source: Source{Profile: "work"}, Cursor: "account"}, func(e Event) error {
		events = append(events, e)
		return nil
	})
	if err != nil || !reflect.DeepEqual(events, accountEvents()) {
		t.Fatal("account stream", err)
	}
}

func TestInvalidExtensions(t *testing.T) {
	q := PrepareRequest(outbound("op"))
	for _, redirect := range []func(*Source){
		func(s *Source) { s.Type = "user" }, func(s *Source) { s.Target = "other" },
		func(s *Source) { s.TargetOpenID = "other" }, func(s *Source) { s.ConversationID = "other" },
		func(s *Source) { s.Profile = "" },
	} {
		o := Outbound(q)
		redirect(&o.Source)
		if (Result{Prepared: &o}).valid(&q) || (Result{Source: &o.Source}).valid(&ResolveSourceRequest{Source: q.Source}) {
			t.Fatal("redirect")
		}
	}
	q.Thread = true
	if q.valid() {
		t.Fatal("thread without original")
	}
	events := accountEvents()
	mixed := events[0]
	mixed.Reaction = events[1].Reaction
	revised := events[2]
	revised.Revised = true
	if mixed.valid() || revised.valid() || (Event{DedupKey: "k", Cursor: "c"}).valid() {
		t.Fatal("ambiguous event")
	}
	m := extendedMessage()
	m.SenderKind = "verified"
	if m.valid() {
		t.Fatal("invalid sender kind")
	}
	m.SenderKind = SenderPerson
	if !m.valid() {
		t.Fatal("person")
	}
	m.Attachments[0].ResourceID = " "
	if m.valid() {
		t.Fatal("missing resource")
	}
	for _, b := range []string{
		`{"quoted_message":{"id":1}}`, `{"attachments":[{"resource_id":1}]}`, `{"rich_refs":[{"id":1}]}`,
		`{"card":{"blocks":[{"kind":"text","action_id":"send"}]}}`, `{"mention_ids":[1]}`,
	} {
		var m Message
		if decode([]byte(b), &m) == nil {
			t.Fatal("accepted numeric id or card action")
		}
	}
}

func TestNullIDOnlyOnError(t *testing.T) {
	for _, line := range []string{
		`{"jsonrpc":"2.0","id":null,"method":"connector.read","params":{}}`,
		`{"jsonrpc":"2.0","id":null,"result":{}}`,
		`{"jsonrpc":"2.0","id":null,"error":{}}`,
		`{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":null}}`,
		`{"jsonrpc":"2.0","id":"1","result":{"id":null}}`,
		`{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"bad"},"result":{}}`,
	} {
		if checkFrame([]byte(line)) == nil {
			t.Fatal("illegal null")
		}
	}
}

func TestHostAuthRequired(t *testing.T) {
	info := manifest()
	info.AuthModel = "host"
	var reg Registry
	var created bool
	if err := reg.Register(info, func() (Connector, error) { created = true; return newFixture(), nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Open(t.Context(), options()); err != ErrProtocol || created {
		t.Fatal("unbound factory", err)
	}
	opts := options()
	opts.HostAuth = true
	h, err := reg.Open(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	_ = h.Close()
	if _, err := Start(t.Context(), "relative.exe", nil, options()); err != ErrProtocol {
		t.Fatal(err)
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-test.run=^TestPluginProcess$", "--", "pluginrpc-test", "host-auth"}
	if _, err := Start(t.Context(), bin, args, options()); err != ErrProtocol {
		t.Fatal("unbound subprocess", err)
	}
	h, err = Start(t.Context(), bin, args, opts)
	if err != nil {
		t.Fatal(err)
	}
	_ = h.Close()
}
