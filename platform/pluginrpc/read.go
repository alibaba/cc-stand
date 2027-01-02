package pluginrpc

import (
	"context"
	"time"
)

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339Nano)
}

func parsed(s string) time.Time { v, _ := time.Parse(time.RFC3339Nano, s); return v }

type ThreadState struct {
	ID   string     `json:"id"`
	Root *string    `json:"root,omitempty"`
	From *time.Time `json:"from,omitempty"`
	Seen *time.Time `json:"seen,omitempty"`
}

type ReadOptions struct {
	Probe       bool          `json:"probe,omitempty"`
	ColdStart   bool          `json:"cold_start,omitempty"`
	ThreadOnly  bool          `json:"thread_only,omitempty"`
	Buffered    bool          `json:"buffered,omitempty"`
	MissingRoot bool          `json:"missing_root,omitempty"`
	Threads     []string      `json:"threads,omitempty"`
	ThreadHints []string      `json:"thread_hints,omitempty"`
	State       []ThreadState `json:"state,omitempty"`
	Recheck     bool          `json:"recheck,omitempty"`
	RecheckFrom string        `json:"recheck_from,omitempty"`
	PageSize    int           `json:"page_size,omitempty"`
	ThreadLimit int           `json:"thread_limit,omitempty"`
}

func (o *ReadOptions) valid() bool {
	if o == nil {
		return true
	}
	seen := map[string]bool{}
	for _, v := range o.State {
		if !present(v.ID) || seen[v.ID] {
			return false
		}
		seen[v.ID] = true
	}
	return timestamp(o.RecheckFrom) && allPresent(o.Threads) && allPresent(o.ThreadHints)
}

// End is the exclusive index into Page.Messages. Empty pages may advance
// coverage or prove a deletion, so they must survive the round trip.
type ReadBoundary struct {
	End                  int      `json:"end"`
	DiscoveredThreads    []string `json:"discovered_threads,omitempty"`
	ThreadID             string   `json:"thread_id,omitempty"`
	ThreadCoveredThrough string   `json:"thread_covered_through,omitempty"`
	CoveredThrough       string   `json:"covered_through,omitempty"`
	Listed               *Listing `json:"listed,omitempty"`
}

type Listing struct {
	Thread  string    `json:"thread,omitempty"`
	From    time.Time `json:"from"`
	Through time.Time `json:"through"`
	IDs     []string  `json:"ids,omitempty"`
}

func (v Page) validPages() bool {
	if len(v.Pages) == 0 {
		return true
	}
	end := 0
	for _, b := range v.Pages {
		if b.End < end || b.End > len(v.Messages) || !timestamp(b.ThreadCoveredThrough) || !timestamp(b.CoveredThrough) || !allPresent(b.DiscoveredThreads) || b.Listed != nil && !allPresent(b.Listed.IDs) {
			return false
		}
		end = b.End
	}
	return end == len(v.Messages)
}

func validOriginal(m *Message, s Source, id string) bool {
	return m == nil || m.valid() && m.ID == id && (s.ConversationID == "" || s.ConversationID == m.ConversationID)
}

// ReadPage is a single logical page, possibly an empty coverage proof.
// When split, only the final fragment carries the proof.
type ReadPage struct {
	Messages                             []Message
	DiscoveredThreads                    []string
	ThreadID                             string
	ThreadCoveredThrough, CoveredThrough time.Time
	Listed                               *Listing
}

// ReadResult describes the scan as a whole. A cursor is opaque.
type ReadResult struct {
	Complete, Start, LocalBuffer, HoldAutomation bool
	Skipped                                      time.Time
	Cursor, BatchID                              string
}

// ReadPages is the connector side of a paged Read. Call read's yield function
// synchronously, in order, and stop at its first error. Without push_pages the
// entire response must fit into one frame.
func (q *ReadRequest) ReadPages(ctx context.Context, read func(yield func(ReadPage) error) (ReadResult, error)) (Result, error) {
	if read == nil {
		return Result{}, ErrProtocol
	}
	v := &Page{Messages: []Message{}}
	const budget = MaxFrame - 1024 // RPC envelope, array brackets and page fields
	size := 0
	flush := func() error {
		if q.onPage == nil {
			return ErrOversize
		}
		page := v
		v, size = &Page{Messages: []Message{}}, 0
		return q.onPage(page)
	}
	rr, err := read(func(page ReadPage) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Budget the complete boundary before its messages. End cannot
		// exceed MaxFrame; marshalFrame's LF pays for the array comma.
		b := ReadBoundary{End: MaxFrame, DiscoveredThreads: page.DiscoveredThreads, ThreadID: page.ThreadID, ThreadCoveredThrough: stamp(page.ThreadCoveredThrough), CoveredThrough: stamp(page.CoveredThrough)}
		b.Listed = page.Listed
		boundary, e := marshalFrame(b)
		if e != nil {
			return e
		}
		boundaryBytes := len(boundary)
		if boundaryBytes > budget {
			return ErrOversize
		}
		if size+boundaryBytes > budget {
			if e := flush(); e != nil {
				return e
			}
		}
		start := len(v.Messages)
		for _, w := range page.Messages {
			data, e := marshalFrame(w)
			if e != nil {
				return e
			}
			if size+len(data)+boundaryBytes > budget && size > 0 {
				// Completed native pages keep their own boundaries. Only
				// the unfinished page needs a fragment without proof.
				if len(v.Messages) > start {
					v.Pages = append(v.Pages, ReadBoundary{End: len(v.Messages), ThreadID: page.ThreadID})
				}
				if e := flush(); e != nil {
					return e
				}
				start = 0
			}
			size += len(data)
			v.Messages = append(v.Messages, w)
			if size+boundaryBytes > budget {
				// The last message alone may fit without its proof. Emit
				// that proof in a subsequent (possibly empty) page.
				v.Pages = []ReadBoundary{{End: 1, ThreadID: page.ThreadID}}
				if e := flush(); e != nil {
					return e
				}
			}
		}
		b.End = len(v.Messages)
		v.Pages = append(v.Pages, b)
		size += boundaryBytes
		if b.CoveredThrough != "" {
			v.CoveredThrough = b.CoveredThrough
		}
		return nil
	})
	// Deliver completed pages even if a later fetch failed. Keep the final
	// ReadResult (notably its opaque history cursor) in its own frame.
	if q.onPage != nil && len(v.Pages) > 0 && v.Pages[len(v.Pages)-1].End == len(v.Messages) {
		if e := flush(); e != nil {
			return Result{}, e
		}
	}
	if err != nil {
		return Result{}, err
	}
	v.LocalBuffer, v.HoldAutomation, v.Start, v.Complete = rr.LocalBuffer, rr.HoldAutomation, rr.Start, rr.Complete
	v.Cursor, v.Skipped = rr.Cursor, stamp(rr.Skipped)
	v.BatchID = rr.BatchID
	return Result{Page: v}, nil
}

// Read delivers logical pages synchronously. A callback failure cancels this
// read without acknowledging the failed frame or affecting other calls.
func (h *Host) Read(ctx context.Context, q ReadRequest, consume func(ReadPage) error) (ReadResult, error) {
	if consume == nil {
		return ReadResult{}, ErrProtocol
	}
	q.PushPages = h.info.Transport
	q.onPage = func(p *Page) error { return consumePages(ctx, p, consume) }
	v, err := h.Call(ctx, &q, nil)
	if err != nil {
		return ReadResult{}, err
	}
	page := v.Page
	if !q.PushPages || len(page.Pages) > 0 || len(page.Messages) > 0 || page.CoveredThrough != "" {
		if err := q.onPage(page); err != nil {
			return ReadResult{}, err
		}
	}
	return ReadResult{LocalBuffer: page.LocalBuffer, HoldAutomation: page.HoldAutomation, Complete: page.Complete, Start: page.Start, Skipped: parsed(page.Skipped), Cursor: page.Cursor, BatchID: page.BatchID}, nil
}

func consumePages(ctx context.Context, page *Page, consume func(ReadPage) error) error {
	bounds := page.Pages
	if len(bounds) == 0 {
		bounds = []ReadBoundary{{End: len(page.Messages), CoveredThrough: page.CoveredThrough}}
	}
	start := 0
	for _, b := range bounds {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		row := ReadPage{Messages: page.Messages[start:b.End:b.End], DiscoveredThreads: b.DiscoveredThreads, ThreadID: b.ThreadID, ThreadCoveredThrough: parsed(b.ThreadCoveredThrough), CoveredThrough: parsed(b.CoveredThrough)}
		row.Listed = b.Listed
		if err := consume(row); err != nil {
			return err
		}
		start = b.End
	}
	return nil
}
