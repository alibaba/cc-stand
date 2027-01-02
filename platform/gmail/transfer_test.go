package gmail_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	p "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/gmail"
	"github.com/alibaba/cc-stand/platform/gmail/gmailtest"
)

type watched struct {
	http.RoundTripper
	see func(*http.Request)
}

func (t watched) RoundTrip(r *http.Request) (*http.Response, error) {
	t.see(r)
	return t.RoundTripper.RoundTrip(r)
}

func (w world) file(text string) p.Outbound {
	w.Helper()
	route, err := w.a.NewMail("1", []gmail.Person{{Email: "maya@north.example"}}, nil, "Plan")
	if err != nil {
		w.Fatal(err)
	}
	o := w.out(route, "")
	o.FilePath, o.MediaType, o.Note = filepath.Join(w.dir, "plan.pdf"), "file", text
	if err := os.WriteFile(o.FilePath, []byte("%PDF-made-up"), 0600); err != nil {
		w.Fatal(err)
	}
	return o
}

func TestMailWithAFileHasTheWholeTransferTime(t *testing.T) {
	both(t, func(w world) {
		if w.a.Method() != "oauth" {
			return // SMTP has no request to look at.
		}
		at, asked := w.s.Endpoints(), false
		at.HTTP = watched{at.HTTP, func(r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/upload/") {
				asked = true
				if limit, _ := r.Context().Deadline(); time.Until(limit) < 29*time.Minute {
					w.Error("time left", time.Until(limit))
				}
			}
		}}
		w.a = gmail.NewWithEndpoints(w.dir, at)
		ctx, transfer := p.WithTransfer(context.Background(), 12)
		defer transfer.Close()
		if d, err := w.a.Deliver(ctx, w.file("Here")); err != nil || d.State != p.DeliveryConfirmed || !asked {
			w.Fatal(d, err, asked)
		}
	})
}

func TestMailTakenAtTheLastMomentIsConfirmed(t *testing.T) {
	both(t, func(w world) {
		w.box.With(func(b *gmailtest.Box) { b.SlowAnswer = 1500 * time.Millisecond })
		transferring, transfer := p.WithTransfer(context.Background(), 12)
		defer transfer.Close()
		ctx, stop := context.WithTimeout(transferring, time.Second)
		defer stop()
		if d, err := w.a.Deliver(ctx, w.file("Here")); err != nil || d.State != p.DeliveryConfirmed {
			w.Fatal(d, err)
		}
	})
}

// The wait counts from the start of a send, and a file may take long to hand
// over. Saying too early that a mail is not out makes the owner send it twice.
func TestLostMailWithAFileIsNotCalledUnsentEarly(t *testing.T) {
	both(t, func(w world) {
		if w.a.Method() != "oauth" {
			return // SMTP never proves that a mail is not out.
		}
		o := w.file("Here")
		w.box.With(func(b *gmailtest.Box) { b.SendFault = "drop" })
		d, err := w.a.Deliver(context.Background(), o)
		if err == nil || d.State != p.DeliveryUnknown {
			w.Fatal(d, err)
		}
		w.box.With(func(b *gmailtest.Box) { b.SendFault = "" })
		for minutes, want := range map[float64]bool{25: false, 41: true} {
			var q map[string]any
			if err := json.Unmarshal([]byte(d.Receipt.OpenTaskID), &q); err != nil {
				t.Fatal(err)
			}
			q["since"] = q["since"].(float64) - minutes*60*1000
			b, _ := json.Marshal(q)
			if _, absent, err := w.a.FindSent(context.Background(), p.SendReceipt{Profile: me, OpenTaskID: string(b)}, func(string) bool { return false }); err != nil || absent != want {
				w.Error(minutes, "minutes after the start:", absent, err)
			}
		}
	})
}
