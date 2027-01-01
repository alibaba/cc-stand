package linkedin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/internal/unipiletest"
	p "github.com/alibaba/cc-stand/platform"
)

func TestRegistryBindsExistingAccountAndChat(t *testing.T) {
	r := newRig(t)
	t.Setenv("CC_STAND_UNIPILE_API_URL", r.api)
	r.fake.Accounts = []*unipiletest.Account{r.fake.SignIn}
	opts := map[string]any{"config_dir": r.dir, "account_id": r.fake.SignIn.ID}
	if err := os.Chmod(r.dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := configured(opts); err == nil {
		t.Fatal("missing key accepted")
	}
	if err := writePrivate(filepath.Join(r.dir, "linkedin-key.secret"), map[string]string{"key": unipiletest.Key}); err != nil {
		t.Fatal(err)
	}
	tr, err := p.DefaultRegistry.Create("linkedin", opts)
	if err != nil {
		t.Fatal(err)
	}
	o := out(anaChat, anaID, "hello")
	o.OperationID = ""
	o.AITag = true
	prepared, err := tr.Prepare(t.Context(), o)
	if err != nil || !strings.Contains(prepared.Text, "CC-Stand") {
		t.Fatal(err)
	}
	if d, err := tr.Deliver(t.Context(), prepared); err == nil || d.State != p.DeliveryRejected {
		t.Fatal("missing operation ID accepted")
	}
	if len(r.fake.Calls("", "")) != 0 {
		t.Fatal("factory or preflight performed I/O")
	}
	source := o.Source
	source.Profile = "other"
	emit := func(page p.ReadPage) error {
		if len(page.Messages) != 3 {
			t.Errorf("got %d messages", len(page.Messages))
		}
		return nil
	}
	req := p.ReadRequest{Source: source, From: r.at.Add(-4 * time.Hour), Through: r.at}
	if _, err := tr.Read(t.Context(), req, emit); err == nil || len(r.fake.Calls("GET", "/messages")) != 0 {
		t.Fatal("wrong member could read chat")
	}
	req.Source = o.Source
	if result, err := tr.Read(t.Context(), req, emit); err != nil || !result.Complete {
		t.Fatal(result, err)
	}
	if result, err := tr.Read(t.Context(), req, emit); err != nil || result.Complete || len(r.fake.Calls("GET", "/messages")) != 1 {
		t.Fatal("paced tick claimed coverage or called API", err)
	}
	recent, err := tr.(*connection).Poll(t.Context(), req.Source, req.From, req.Through, 50)
	if err != nil || len(recent) != 3 || !recent[1].IsSelf || len(r.fake.Calls("GET", "/messages")) != 2 {
		t.Fatal("scheduled read suppressed the owner-reply guard", err)
	}
	prepared.OperationID = "operation"
	if d, err := tr.Deliver(t.Context(), prepared); err != nil || d.State != p.DeliveryConfirmed {
		t.Fatal(d.State, err)
	}
	prepared.Source.ConversationID = anaID
	if d, err := tr.Deliver(t.Context(), prepared); err == nil || d.State != p.DeliveryRejected {
		t.Fatal("attempted a new outreach")
	}
	if len(r.fake.Calls("POST", "")) != 1 {
		t.Fatal("unexpected external write count")
	}
	opts["account_id"] = "acc_11111111111111"
	if _, err := configured(opts); err == nil {
		t.Fatal("account change reused state")
	}
}

func TestBoundedReadNeverClaimsCoverageAcrossGap(t *testing.T) {
	r := newRig(t)
	r.signIn()
	r.fake.Do(func() {
		chat := r.fake.Accounts[0].Chats[0]
		chat.Messages = nil
		for i := range 130 {
			at := r.at.Add(time.Duration(i-129) * time.Minute)
			chat.Messages = append(chat.Messages, unipiletest.Message{ID: at.String(), SenderID: anaID, Timestamp: at.UTC().Format(time.RFC3339Nano), Text: "test"})
		}
	})
	req := p.ReadRequest{Source: out(anaChat, anaID, "").Source, From: r.at.Add(-3 * time.Hour), Through: r.at.Add(-2 * time.Minute), Buffered: true}
	result, err := r.a.Read(t.Context(), req, func(page p.ReadPage) error {
		if len(page.Messages) != 118 || !page.CoveredThrough.IsZero() {
			t.Fatalf("unexpected page size %d or coverage %v", len(page.Messages), page.CoveredThrough)
		}
		return nil
	})
	if err != nil || result.Complete || result.Cursor == "" || result.Skipped.IsZero() {
		t.Fatal(result, err)
	}
}
