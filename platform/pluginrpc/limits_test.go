package pluginrpc

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type limitDriver struct{ *fixture }

func (d limitDriver) Call(ctx context.Context, q Request, emit Emit) (Result, error) {
	switch r := q.(type) {
	case *MediaRequest:
		return r.chunk(ctx, func(_ context.Context, path string) error {
			if r.ResourceID == "panic" {
				panic("download failed")
			}
			n := MediaChunkSize + 1
			if r.ResourceID == "server" {
				n++
			}
			return os.WriteFile(path, make([]byte, n), 0600)
		}, MediaChunkSize+1)
	case *ReadRequest:
		return r.ReadPages(ctx, func(yield func(ReadPage) error) (ReadResult, error) {
			var content string
			switch r.Source.ConversationID {
			case "many":
				content = strings.Repeat("x", MaxFrame-4096)
			case "boundary":
				var ids []string
				for i := range 300 {
					ids = append(ids, fmt.Sprintf("1733341234.%06d", i))
				}
				m := Message{Provenance: UntrustedExternal, ID: "first", ConversationID: "boundary"}
				next := m
				next.ID = "last"
				// Without the boundary the page would fit comfortably in one frame.
				m.Content = strings.Repeat("x", MaxFrame/2-2048)
				next.Content = m.Content
				return ReadResult{}, yield(ReadPage{Messages: []Message{m, next}, ThreadID: "t",
					ThreadCoveredThrough: moment, DiscoveredThreads: ids, CoveredThrough: moment,
					Listed: &Listing{From: moment.Add(-time.Hour), Through: moment, IDs: ids}})
			}
			for i := range r.Options.PageSize {
				if ctx.Err() != nil {
					return ReadResult{}, ctx.Err()
				}
				id := strconv.Itoa(i)
				page := ReadPage{ThreadID: id, ThreadCoveredThrough: moment.Add(time.Duration(i))}
				if i%2 == 0 || content != "" {
					page.Messages = []Message{{Provenance: UntrustedExternal, ID: id, ConversationID: r.Source.ConversationID, Content: content}}
				}
				if err := yield(page); err != nil {
					return ReadResult{}, err
				}
			}
			return ReadResult{Complete: true}, nil
		})
	}
	return d.fixture.Call(ctx, q, emit)
}

func pagedManifest() Hello {
	info := manifest()
	info.PageAck, info.Transport = true, true
	return info
}

func TestLimitProcess(t *testing.T) {
	args := flag.Args()
	if len(args) != 2 || args[0] != "limit-child" {
		return
	}
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		if os.Setenv(key, args[1]) != nil {
			os.Exit(2)
		}
	}
	c := limitDriver{newFixture()}
	if Serve(context.Background(), os.Stdin, os.Stdout, pagedManifest(), c) != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

func limitHost(t *testing.T, mode, dir string) *Host {
	t.Helper()
	if mode == "inproc" {
		t.Setenv("TMPDIR", dir)
		t.Setenv("TEMP", dir)
		t.Setenv("TMP", dir)
		c := limitDriver{newFixture()}
		return local(t, c, pagedManifest())
	}
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	opts := options()
	// Budget for 22 MiB through two race-instrumented JSON codecs.
	opts.Timeout = 2 * time.Minute
	h, err := Start(t.Context(), path, []string{"-test.run=^TestLimitProcess$", "--", "limit-child", dir}, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func TestMediaTotalLimit(t *testing.T) {
	if mediaLimit(MaxMediaBytes+1) != 500<<20 || mediaLimit(0) != 500<<20 {
		t.Fatal("hard ceiling bypassed")
	}
	for _, mode := range []string{"inproc", "stdio"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			h := limitHost(t, mode, dir)
			path := filepath.Join(dir, "saved")
			if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			for _, side := range []string{"server", "host", "exact"} {
				var limit int64 = MediaChunkSize + 1
				switch side {
				case "server":
					limit = 0 // Only the plugin can reject this size.
				case "host":
					limit--
				}
				err := h.downloadMedia(t.Context(), MediaRequest{Source: source(), MessageID: largeID, ResourceID: side}, path, limit)
				data, e := os.ReadFile(path)
				if e != nil {
					t.Fatal(e)
				}
				if side == "exact" {
					if err != nil || len(data) != MediaChunkSize+1 {
						t.Fatal("exact cap", len(data), err)
					}
				} else if !errors.Is(err, ErrOversize) || string(data) != "old" {
					t.Fatal(side, "oversize or atomic replacement", err, len(data))
				}
				files, e := os.ReadDir(dir)
				if e != nil || len(files) != 1 || files[0].Name() != "saved" {
					t.Fatal(side, "temporary files", files, e)
				}
			}
		})
	}
}

func TestStdioReadFlowControl(t *testing.T) {
	h := limitHost(t, "stdio", t.TempDir())
	if !h.Hello().PageAck {
		t.Fatal("flow control missing")
	}

	for _, tc := range []struct {
		name          string
		count, frames int
	}{{"small", 48, 1}, {"many", 22, 22}} {
		t.Run(tc.name, func(t *testing.T) {
			q := &ReadRequest{Source: Source{Type: "group", ConversationID: tc.name}, Options: &ReadOptions{PageSize: tc.count}}
			q.PushPages = true
			pages, frames := 0, 0
			q.onPage = func(frame *Page) error {
				frames++
				return consumePages(t.Context(), frame, func(page ReadPage) error {
					if pages == 0 {
						time.Sleep(8 * time.Millisecond)
						// A read waiting for its ACK must not tie up the shared
						// reader or writer. Complete a concurrent RPC here.
						if _, err := h.Call(t.Context(), &IdentityRequest{Profile: "work"}, nil); err != nil {
							return err
						}
					}
					id := strconv.Itoa(pages)
					if page.ThreadID != id || !page.ThreadCoveredThrough.Equal(moment.Add(time.Duration(pages))) {
						t.Fatal("thread boundary", pages)
					}
					if tc.name == "many" || pages%2 == 0 {
						if len(page.Messages) != 1 || page.Messages[0].ID != id || tc.name == "many" && len(page.Messages[0].Content) != MaxFrame-4096 {
							t.Fatal("message", pages)
						}
					} else if len(page.Messages) != 0 {
						t.Fatal("empty proof", pages)
					}
					pages++
					return nil
				})
			}
			r, err := h.Call(t.Context(), q, nil)
			if err != nil || !r.Page.Complete || pages != tc.count || frames != tc.frames {
				t.Fatal("read", pages, frames, err)
			}
		})
	}
	t.Run("boundary", func(t *testing.T) {
		n := 0
		_, err := h.Read(t.Context(), ReadRequest{Source: Source{Type: "group", ConversationID: "boundary"}}, func(page ReadPage) error {
			if len(page.Messages) != 1 || page.ThreadID != "t" {
				t.Fatal("fragment", n)
			}
			switch n {
			case 0:
				if page.Messages[0].ID != "first" || !page.CoveredThrough.IsZero() || !page.ThreadCoveredThrough.IsZero() || page.Listed != nil || len(page.DiscoveredThreads) != 0 {
					t.Fatal("premature coverage")
				}
			case 1:
				if page.Messages[0].ID != "last" || !page.CoveredThrough.Equal(moment) || !page.ThreadCoveredThrough.Equal(moment) || page.Listed == nil || len(page.Listed.IDs) != 300 || len(page.DiscoveredThreads) != 300 {
					t.Fatal("missing coverage")
				}
				for i, id := range page.Listed.IDs {
					if id != fmt.Sprintf("1733341234.%06d", i) || page.DiscoveredThreads[i] != id {
						t.Fatal("wrong ID", i)
					}
				}
			}
			n++
			return nil
		})
		if err != nil || n != 2 {
			t.Fatal(n, err)
		}
	})
}

func TestWireOptionalIdentifiers(t *testing.T) {
	m := message()
	m.QuotedMessage = &QuotedMessage{}
	m.Attachments = []Attachment{{Kind: "file", ResourceID: "file"}}
	m.RichRefs = []RichRef{{ID: "ref", Kind: "file"}}
	m.MentionNames = []MentionName{{ID: "a"}}
	o := outbound("op")
	pg := Result{Page: &Page{Messages: []Message{}}}
	rows := Result{Conversations: &ConversationPage{Entries: []ActiveConversation{}}}
	ev := Event{Cursor: "cursor", DedupKey: "key", Hint: &Hint{ConversationID: "chat"}}
	self := Result{Identity: &SelfInfo{UserID: "a", OpenID: "b", Provenance: UntrustedExternal}}
	valid := func() bool {
		return m.valid() && o.valid() && pg.valid(&ReadRequest{}) && rows.valid(&ConversationsRequest{}) && ev.valid() && self.valid(&IdentityRequest{})
	}
	for i, field := range []*string{&m.ClientMessageID, &m.OpenMessageID, &m.SenderUserID, &m.SenderOpenID, &m.ThreadID, &m.QuotedMessage.ID,
		&m.Attachments[0].PosterID, &m.RichRefs[0].NodeID, &m.RichRefs[0].MinutesID, &m.MentionNames[0].ID, &o.PosterID, &pg.Page.BatchID, &rows.Conversations.BatchID, &ev.Hint.MessageID, &ev.Hint.ThreadID, &self.Identity.OpenID, &self.Identity.UserID} {
		if !valid() {
			t.Fatal("valid field", i)
		}
		*field = " \t\n"
		if valid() {
			t.Fatal("blank field", i)
		}
		*field = "id"
	}
	for _, v := range []string{" work", "work\t", "\t", "\nwork"} {
		if (&StreamRequest{Source: Source{Profile: v}}).valid() {
			t.Fatal("untrimmed profile")
		}
	}
	if !(&StreamRequest{Source: Source{Profile: "my work"}}).valid() {
		t.Fatal("significant interior space")
	}
}

func TestReadNegotiation(t *testing.T) {
	h := local(t, newFixture(), manifest())
	for _, r := range []*ReadRequest{
		{Source: source(), PushPages: true},
		{Source: source(), Options: &ReadOptions{PageSize: 1}},
	} {
		if _, err := h.Call(t.Context(), r, nil); err != ErrUnsupported {
			t.Fatal("unnegotiated paging", err)
		}
	}
	for _, info := range []Hello{manifest(), pagedManifest()} {
		info.PageAck = true
		if info.Transport {
			info.Capabilities = []Method{History}
		}
		if info.valid() {
			t.Fatal("page_ack requires transport and read")
		}
	}
	n := 0
	res, err := h.Read(t.Context(), ReadRequest{Source: source()}, func(page ReadPage) error { n += len(page.Messages); return nil })
	if err != nil || !res.Complete || n != 1 {
		t.Fatal("single-frame fallback", err, n)
	}
}

func TestScopedReplies(t *testing.T) {
	s := source()
	for _, bad := range []Source{
		{Type: s.Type, Profile: "other", ConversationID: s.ConversationID},
		{Type: s.Type, Profile: s.Profile, ConversationID: "other"},
	} {
		m := message()
		m.Profile, m.ConversationID = bad.Profile, bad.ConversationID
		r := Result{Page: &Page{Messages: []Message{m}}}
		if r.valid(&ReadRequest{Source: s}) || r.valid(&HistoryRequest{Source: s}) {
			t.Fatal("mismatched read scope")
		}
		event := Event{Message: &m, Cursor: "c", DedupKey: "key"}
		if event.inScope(s) {
			t.Fatal("mismatched event scope")
		}
	}
	for _, e := range []Event{{Hint: &Hint{ConversationID: "other"}}, {Reaction: &ReactionChange{ConversationID: "other"}}} {
		if e.inScope(s) || !e.inScope(Source{Profile: s.Profile}) {
			t.Fatal("incorrect event scope")
		}
	}
	rows := Result{Conversations: &ConversationPage{Entries: []ActiveConversation{{ID: "c", Source: s, Provenance: UntrustedExternal}}}}
	if rows.valid(&ConversationsRequest{Profile: "other"}) {
		t.Fatal("cross-account directory")
	}
}

func TestMediaPanicCleansStage(t *testing.T) {
	dir := t.TempDir()
	h := limitHost(t, "inproc", dir)
	q := MediaRequest{Source: source(), MessageID: largeID, ResourceID: "panic"}
	if err := h.DownloadMedia(t.Context(), q, filepath.Join(dir, "unused")); err != ErrRemote {
		t.Fatal("panic", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal("stage was not cleaned", err, len(files))
	}
}
