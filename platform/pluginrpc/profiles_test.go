package pluginrpc

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

// Synthetic profiles exercise independent combinations of capabilities.
type profileConnector struct {
	id string
	*fixture
}

func (p profileConnector) Call(ctx context.Context, q Request, emit Emit) (Result, error) {
	m := message()
	switch p.id {
	case "threaded":
		m.ThreadID = "123.456"
		m.ClientMessageID = "echo"
	case "attachments":
		m.OpenMessageID = "open"
		m.SenderOpenID = "person"
		m.Attachments = []Attachment{{Kind: "image", ResourceID: "image"}}
	case "buffered":
		m.QuotedMessage = &QuotedMessage{ID: largeID, Content: "reference"}
	case "mail":
		m.Metadata = &Metadata{Mail: &MailEnvelope{Subject: "Test", From: MailAddress{Email: "from@example.org"}, To: []MailAddress{{Email: "to@example.org"}}, CC: []MailAddress{{Email: "cc@example.org"}}}}
	}
	switch v := q.(type) {
	case *ReadRequest:
		if p.id == "paged" && (v.Options == nil || v.Options.PageSize > 50) {
			return Result{}, ErrRemote
		}
		return Result{Page: &Page{Messages: []Message{m}, LocalBuffer: p.id == "buffered", HoldAutomation: p.id == "buffered"}}, nil
	case *RosterRequest:
		var entries []Contact
		for i := range 16 {
			entries = append(entries, Contact{ID: fmt.Sprint(i), Kind: "user", Provenance: UntrustedExternal})
		}
		return Result{Roster: &RosterPage{Entries: entries}}, nil
	case *StreamRequest:
		for i := range 2 {
			k := largeID
			if p.id == "paged" {
				k = fmt.Sprint(i)
			}
			if err := emit(Event{Cursor: k, DedupKey: k, Message: &m}); err != nil {
				return Result{}, err
			}
		}
		return Result{}, nil
	default:
		return p.fixture.Call(ctx, q, emit)
	}
}

func TestCapabilityProfiles(t *testing.T) {
	for _, id := range []string{"threaded", "attachments", "buffered", "paged", "mail"} {
		t.Run(id, func(t *testing.T) {
			info := manifest()
			info.ConnectorID = id
			info.Transport = true
			info.PageAck = true
			info.Capabilities = []Method{Read, Prepare, Deliver, Identity}
			switch id {
			case "buffered":
				info.Capabilities = append(info.Capabilities, Roster, Stream)
			case "paged":
				info.Capabilities = append(info.Capabilities, Stream)
			case "mail":
				info.Capabilities = append(info.Capabilities, Ack)
			case "threaded":
				info.Capabilities = append(info.Capabilities, History)
			case "attachments":
				info.Capabilities = append(info.Capabilities, Media)
			}
			var registry Registry
			if err := registry.Register(info, func() (Connector, error) { return profileConnector{id, newFixture()}, nil }); err != nil {
				t.Fatal(err)
			}
			opts := options()
			opts.Offer.ConnectorID = id
			host, e := registry.Open(t.Context(), opts)
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = host.Close() }()
			if !reflect.DeepEqual(host.Hello(), info) {
				t.Fatal("handshake")
			}
			page := call(t, host, &ReadRequest{Source: source(), Options: &ReadOptions{PageSize: 50}}).Page
			msg := page.Messages[0]
			if msg.ID != largeID {
				t.Fatal("precision")
			}
			o := outbound(string(Confirmed))
			o.OriginalID, o.Original = msg.ID, &msg
			switch id {
			case "threaded":
				o.Thread = true
				if msg.ThreadID != "123.456" || msg.ClientMessageID != "echo" || !call(t, host, &HistoryRequest{Source: source()}).Page.Start {
					t.Fatal("thread evidence")
				}
			case "attachments":
				if msg.OpenMessageID != "open" || msg.SenderOpenID != "person" || msg.Attachments[0].ResourceID != "image" {
					t.Fatal("open IDs")
				}
			case "buffered":
				o.Quote = true
				if !page.LocalBuffer || !page.HoldAutomation || msg.QuotedMessage.ID != largeID || len(call(t, host, &RosterRequest{Profile: "work"}).Roster.Entries) != 16 {
					t.Fatal("buffered page")
				}
			case "paged":
				if _, err := host.Call(t.Context(), &ReadRequest{Source: source(), Options: &ReadOptions{PageSize: 51}}, nil); err == nil {
					t.Fatal("limit")
				}
				o.Source.Profile = "alias"
			case "mail":
				mail := msg.Metadata.Mail
				if mail.To[0].Email != "to@example.org" || mail.CC[0].Email != "cc@example.org" || call(t, host, &AckRequest{Profile: "work", BatchID: largeID}).Mutation.Outcome != Confirmed {
					t.Fatal("mail binding")
				}
			}
			if info.Supports(Stream) {
				n := 0
				_, e := host.Call(t.Context(), &StreamRequest{Source: source()}, func(event Event) error { n++; return nil })
				if e != nil || id == "buffered" && n != 1 || id == "paged" && n != 2 {
					t.Fatal(n, e)
				}
			}
			prepared := call(t, host, (*PrepareRequest)(&o)).Prepared
			if id == "paged" {
				o.Source.Profile = "canonical"
			}
			if !reflect.DeepEqual(*prepared, o) || call(t, host, (*DeliverRequest)(prepared)).Mutation.Outcome != Confirmed {
				t.Fatal("review binding")
			}
			if _, err := host.Call(t.Context(), &RecallRequest{Source: source(), OperationID: "r", MessageID: largeID}, nil); !errors.Is(err, ErrUnsupported) {
				t.Fatal("capability drift")
			}
		})
	}
}
