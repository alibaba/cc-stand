package pluginrpc

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

var moment = time.UnixMilli(1733341234567).UTC()

func richMessage() Message {
	return Message{Provenance: UntrustedExternal, Platform: "sample", ID: largeID, OpenMessageID: "1733341234.567000", ThreadID: "1733341234.123000", ThreadRootID: "root",
		Profile: "work", ConversationID: "channel", NativeTime: "1733341234.567000", NativeQuoteTime: "1733341234.123000", CreateTimeUnixMilli: moment.UnixMilli(),
		Sender: "peer", SenderUserID: largeID, SenderKind: SenderPerson, AgentSent: AgentSentNo, ClientMessageID: "echo",
		MentionIDs: []string{"U123"}, MentionNames: []MentionName{{ID: "U123", Name: "peer"}},
		Reactions:     []MessageReaction{{Emoji: "ok", Users: []string{largeID}, Count: 1}},
		Attachments:   []Attachment{{ResourceID: "file", Kind: "video", FileName: "file.mp4", PosterID: "cover", Video: &VideoInfo{Duration: 4, Poster: true}}},
		RichRefs:      []RichRef{{ID: "ref", Kind: "note", Title: "title"}},
		QuotedMessage: &QuotedMessage{ID: "quote", Content: "before"},
		Card: &MessageCard{Title: "card", Blocks: []CardBlock{{Kind: "group", Children: []CardBlock{{Kind: "text", Text: "body"}}}},
			Record: &MessageRecord{Version: 1, Items: []RecordItem{{Path: "0", Sender: "peer", Media: &RecordMedia{Kind: "file", HasThumb: true}}}}},
	}
}

func bridgeRead() ReadRequest {
	root := largeID
	return ReadRequest{Source: source(), From: stamp(moment.Add(-time.Hour)), Through: stamp(moment),
		Options: &ReadOptions{Probe: true, Recheck: true, RecheckFrom: stamp(moment), ColdStart: true, Buffered: true, PageSize: 12, ThreadLimit: -1, Threads: []string{"t.1"}, ThreadHints: []string{"t.1"}, State: []ThreadState{{ID: "t.1", Root: &root, Seen: &moment, From: &moment}}}}
}

type transportFixture struct {
	*fixture
	mu    sync.Mutex
	batch AckRequest
}

func newTransportFixture(crash string) *transportFixture {
	f := newFixture()
	f.crashFile = crash
	return &transportFixture{fixture: f}
}

func mediaBytes() []byte { return bytes.Repeat([]byte{0, 127, 255}, 2*MediaChunkSize/3+1) }

func (f *transportFixture) Call(ctx context.Context, q Request, emit Emit) (Result, error) {
	m := richMessage()
	switch r := q.(type) {
	case *ReadRequest:
		return r.ReadPages(ctx, func(yield func(ReadPage) error) (ReadResult, error) {
			if r.Cursor == "split" {
				m.Content = strings.Repeat("x", MaxFrame/2+1)
				next := m
				next.ID = "second"
				return ReadResult{}, yield(ReadPage{Messages: []Message{m, next}, CoveredThrough: moment})
			}
			if r.Source != source() || !reflect.DeepEqual(r.Options, bridgeRead().Options) {
				return ReadResult{}, ErrProtocol
			}
			if err := yield(ReadPage{Messages: []Message{m}, DiscoveredThreads: r.Options.Threads, ThreadID: "t.1", ThreadCoveredThrough: moment}); err != nil {
				return ReadResult{}, err
			}
			if err := yield(ReadPage{CoveredThrough: moment, Listed: &Listing{Thread: "t.1", From: parsed(r.From), Through: parsed(r.Through), IDs: []string{largeID}}}); err != nil {
				return ReadResult{}, err
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			return ReadResult{LocalBuffer: true, HoldAutomation: true, Skipped: moment, Cursor: "older", BatchID: f.batch.BatchID}, nil
		})
	case *PrepareRequest:
		v := Outbound(*r)
		v.Source.Profile = strings.TrimSpace(v.Source.Profile)
		if v.Source.Profile == "" {
			v.Source.Profile = "work"
		}
		if v.DisclosureText != "" {
			v.Text += "\n\n" + v.DisclosureText
		}
		return Result{Prepared: &v}, nil
	case *DeliverRequest:
		if f.crashFile != "" {
			return f.fixture.Call(ctx, q, emit)
		}
		if !r.Thread || !reflect.DeepEqual(r.Original, &m) {
			return Result{Mutation: &Mutation{Outcome: Rejected}}, nil
		}
		return Result{Mutation: &Mutation{Accepted: true, Outcome: Unknown, Receipt: &SendReceipt{OpenTaskID: "check", UUID: r.OperationID, Profile: r.Source.Profile}}}, nil
	case *ReceiptRequest:
		if r.OpenTaskID != "check" || r.UUID != "op" || r.Profile != "work" {
			return Result{}, ErrProtocol
		}
	case *ConversationsRequest:
		f.mu.Lock()
		defer f.mu.Unlock()
		f.batch = AckRequest{Profile: r.Profile, BatchID: rand.Text()}
		return Result{Conversations: &ConversationPage{Entries: []ActiveConversation{{ID: "channel", Source: source(), LastMessage: &m, Provenance: UntrustedExternal}}, BatchID: f.batch.BatchID}}, nil
	case *AckRequest:
		f.mu.Lock()
		defer f.mu.Unlock()
		if *r != f.batch {
			return Result{Mutation: &Mutation{Outcome: Rejected}}, nil
		}
		f.batch = AckRequest{}
		return Result{Mutation: &Mutation{Outcome: Confirmed}}, nil
	case *HistoryRequest:
		if r.Cursor == "expired" {
			return Result{}, ErrCursor
		}
		return Result{Page: &Page{Messages: []Message{m}, Start: true}}, nil
	case *ReactRequest:
		if r.Remove {
			return Result{Mutation: &Mutation{Outcome: Rejected}}, nil
		}
		if r.Text != "" {
			return Result{}, errors.New("unconfirmed")
		}
		if r.Emoji != "ok" || !reflect.DeepEqual(r.Original, &m) {
			return Result{}, ErrProtocol
		}
	case *RecallRequest:
		if r.Source != source() || r.MessageID != largeID {
			return Result{}, ErrProtocol
		}
	case *StreamRequest:
		events := accountEvents()[:2]
		events[0].Message = &m
		for _, event := range events {
			if err := emit(event); err != nil {
				return Result{}, err
			}
		}
		return Result{}, nil
	case *MediaRequest:
		return r.Chunk(ctx, func(_ context.Context, path string) error {
			if !reflect.DeepEqual(r.Message, &m) || r.ResourceID != "file" {
				return ErrProtocol
			}
			return os.WriteFile(path, mediaBytes(), 0600)
		})
	}
	return f.fixture.Call(ctx, q, emit)
}

func TestBridgeProcess(t *testing.T) {
	args := flag.Args()
	if len(args) != 2 || args[0] != "bridge-child" {
		return
	}
	c := newTransportFixture(args[1])
	if Serve(context.Background(), os.Stdin, os.Stdout, pagedManifest(), c) != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

func bridgeHost(t *testing.T, mode, crash string) *Host {
	t.Helper()
	if mode == "inproc" {
		c := newTransportFixture("")
		return local(t, c, pagedManifest())
	}
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	opts := options()
	opts.Timeout = 30 * time.Second
	h, err := Start(t.Context(), path, []string{"-test.run=^TestBridgeProcess$", "--", "bridge-child", crash}, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func TestBridgeCoverageOnlyAfterFinalFragment(t *testing.T) {
	c := newTransportFixture("")
	// Exercise the production timeout, including the race detector's
	// overhead on two half-megabyte JSON payloads.
	var registry Registry
	if err := registry.Register(pagedManifest(), func() (Connector, error) { return c, nil }); err != nil {
		t.Fatal(err)
	}
	h, err := registry.Open(t.Context(), Options{Offer: options().Offer})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()

	var pages []ReadPage
	_, err = h.Read(t.Context(), ReadRequest{Source: source(), Cursor: "split"}, func(v ReadPage) error { pages = append(pages, v); return nil })
	if err != nil || len(pages) != 2 || !pages[0].CoveredThrough.IsZero() || !pages[1].CoveredThrough.Equal(moment) {
		t.Fatal("fragment advanced coverage", len(pages), err)
	}
}

func TestTransportBridge(t *testing.T) {
	for _, mode := range []string{"inproc", "stdio"} {
		t.Run(mode, func(t *testing.T) {
			h := bridgeHost(t, mode, "")
			ctx := t.Context()
			m := richMessage()
			if call(t, h, &IdentityRequest{Profile: "work"}).Identity.UserID != largeID {
				t.Fatal("identity")
			}
			for _, name := range []string{"", " work "} {
				alias := source()
				alias.Profile = name
				v := call(t, h, &PrepareRequest{Source: alias, OperationID: "op", Text: "test", DisclosureText: "sample"}).Prepared
				if v.Source != source() || v.Text != "test\n\nsample" {
					t.Fatal("profile or disclosure")
				}
			}
			out := Outbound{Source: source(), Thread: true, OriginalID: m.ID, Original: &m, OperationID: "op", Text: "thread"}
			prepared := call(t, h, (*PrepareRequest)(&out)).Prepared
			if !reflect.DeepEqual(out, *prepared) {
				t.Fatal("thread preparation")
			}
			sent := call(t, h, (*DeliverRequest)(prepared)).Mutation
			if !sent.Accepted || sent.Outcome != Unknown || sent.Receipt == nil {
				t.Fatal("acceptance is not confirmation")
			}
			receipt := call(t, h, (*ReceiptRequest)(sent.Receipt)).Mutation
			if receipt.Outcome != Confirmed || receipt.MessageID != largeID {
				t.Fatal("receipt")
			}
			rows := call(t, h, &ConversationsRequest{Profile: "work"}).Conversations
			if len(rows.Entries) != 1 || !reflect.DeepEqual(rows.Entries[0].LastMessage, &m) {
				t.Fatal("directory")
			}
			stop := errors.New("stop after first page")
			got := 0
			_, err := h.Read(ctx, bridgeRead(), func(ReadPage) error { got++; return stop })
			if err != stop || got != 1 {
				t.Fatal("callback error lost", got, err)
			}
			var pages []ReadPage
			rr, err := h.Read(ctx, bridgeRead(), func(p ReadPage) error { pages = append(pages, p); return nil })
			if err != nil || !rr.LocalBuffer || !rr.HoldAutomation || !rr.Skipped.Equal(moment) || rr.Cursor != "older" || rr.BatchID != rows.BatchID || len(pages) != 2 {
				t.Fatal("read", err, len(pages))
			}
			if len(pages[0].Messages) != 1 || !reflect.DeepEqual(pages[0].Messages[0], m) || !pages[0].ThreadCoveredThrough.Equal(moment) || pages[1].Listed.IDs[0] != largeID || !pages[1].CoveredThrough.Equal(moment) {
				t.Fatal("page evidence")
			}
			ack := &AckRequest{Profile: "other", BatchID: rr.BatchID}
			if call(t, h, ack).Mutation.Outcome != Rejected {
				t.Fatal("cross-account acknowledgment")
			}
			ack.Profile = "work"
			if call(t, h, ack).Mutation.Outcome != Confirmed || call(t, h, ack).Mutation.Outcome != Rejected {
				t.Fatal("acknowledgment replay")
			}
			older := call(t, h, &HistoryRequest{Source: source(), Cursor: rr.Cursor}).Page
			if !older.Start || !reflect.DeepEqual(older.Messages[0], m) {
				t.Fatal("history")
			}
			if _, err = h.Call(ctx, &HistoryRequest{Source: source(), Cursor: "expired"}, nil); err != ErrCursor {
				t.Fatal(err)
			}
			target := RecallRequest{Source: source(), MessageID: m.ID, OperationID: "add"}
			reaction := ReactRequest{RecallRequest: target, Original: &m, Emoji: "ok"}
			if call(t, h, &reaction).Mutation.Outcome != Confirmed {
				t.Fatal("reaction")
			}
			reaction.OperationID, reaction.Remove = "remove", true
			if call(t, h, &reaction).Mutation.Outcome != Rejected {
				t.Fatal("rejection")
			}
			reaction.OperationID, reaction.Emoji, reaction.Text, reaction.Remove = "text", "", "hi", false
			if call(t, h, &reaction).Mutation.Outcome != Unknown {
				t.Fatal("uncertain reaction")
			}
			target.OperationID = "recall"
			if call(t, h, &target).Mutation.Outcome != Confirmed {
				t.Fatal("recall")
			}
			var events []Event
			_, err = h.Call(ctx, &StreamRequest{Source: source()}, func(e Event) error { events = append(events, e); return nil })
			if err != nil || len(events) != 2 || !events[0].Revised || !reflect.DeepEqual(events[0].Message, &m) || events[1].Reaction.MessageID != largeID {
				t.Fatal("stream", err)
			}
			dest := filepath.Join(t.TempDir(), "result")
			if err = h.DownloadMedia(ctx, mediaRequest(), dest); err != nil {
				t.Fatal("media", err)
			}
			if b, e := os.ReadFile(dest); e != nil || !bytes.Equal(b, mediaBytes()) {
				t.Fatal(len(b), e)
			}
			if err = h.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func mediaRequest() MediaRequest {
	m := richMessage()
	return MediaRequest{Source: source(), MessageID: m.ID, Message: &m, ResourceID: "file"}
}

func TestTransportBridgeCrash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calls")
	h := bridgeHost(t, "stdio", path)
	if call(t, h, delivery("op")).Mutation.Outcome != Unknown {
		t.Fatal("uncertain delivery")
	}
	if b, e := os.ReadFile(path); e != nil || string(b) != "x" {
		t.Fatal("replay", e)
	}
}

func TestTransportValidation(t *testing.T) {
	for _, bad := range []string{`{"metadata":{"raw":{}}}`, `{"attachments":[{"local_path":"private"}]}`, `{"raw":{}}`} {
		if decode([]byte(bad), new(Message)) == nil {
			t.Fatal("untyped metadata")
		}
	}
	if decode([]byte(`{"file_path":"private"}`), new(Outbound)) == nil {
		t.Fatal("unbound path")
	}
	for _, q := range []Request{&IdentityRequest{Profile: " "}, &ConversationsRequest{Profile: "\t"}, &AckRequest{Profile: " ", BatchID: "batch"}} {
		if q.valid() {
			t.Fatal(q.Method())
		}
	}
	if (Page{Pages: []ReadBoundary{{End: 1}}}).validPages() {
		t.Fatal("unproven page")
	}
	if (Result{Media: &MediaChunk{Data: make([]byte, MediaChunkSize+1), Provenance: UntrustedExternal}}).valid(&MediaRequest{}) {
		t.Fatal("oversized chunk")
	}
	q := PrepareRequest(outbound("op"))
	for _, v := range []Outbound{{OriginalID: "other"}, {MediaType: "video", ResourceID: "other"}, {PosterID: "other"}} {
		v.Source, v.Text, v.OperationID = q.Source, q.Text, q.OperationID
		if (Result{Prepared: &v}).valid(&q) {
			t.Fatal("changed resource or original")
		}
	}
}

func TestMediaCursorScope(t *testing.T) {
	h := bridgeHost(t, "inproc", "")
	for _, change := range []func(*MediaRequest){
		func(q *MediaRequest) { q.Source.Profile = "other" },
		func(q *MediaRequest) { q.Source.ConversationID = "other" },
		func(q *MediaRequest) { q.MessageID = "other" },
		func(q *MediaRequest) { q.ResourceID = "other" },
	} {
		q := mediaRequest()
		chunk := call(t, h, &q).Media
		if chunk.Cursor == "" {
			t.Fatal("missing continuation")
		}
		q.Message, q.Cursor = nil, chunk.Cursor
		bad := q
		change(&bad)
		if _, err := h.Call(t.Context(), &bad, nil); err == nil {
			t.Fatal("cross-scope continuation")
		}
		if _, err := h.Call(t.Context(), &q, nil); err == nil {
			t.Fatal("cursor reused")
		}
	}
}
