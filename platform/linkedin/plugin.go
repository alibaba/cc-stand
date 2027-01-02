package linkedin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/internal/privatefile"
	p "github.com/alibaba/cc-stand/platform"
)

func init() { p.DefaultRegistry.MustRegister(Definition()) }

func Definition() p.Definition {
	return p.Definition{
		Type: "linkedin", DisplayName: "LinkedIn（Unipile）", New: configured,
		ValidateSource: func(s p.Source) error {
			if !memberPattern.MatchString(s.Profile) || strings.TrimSpace(s.ConversationID) == "" || s.ConversationID == s.TargetOpenID {
				return errors.New("LinkedIn 需要本人会员 ID 作为 profile，并填写已有会话的 conversation_id")
			}
			return nil
		},
	}
}

// connection exposes existing chats to the bridge. Account management and
// first-contact operations stay outside the subscription delivery path.
type connection struct {
	p.ConversationDirectory
	adapter  *Adapter
	account  string
	mu       sync.Mutex
	verified bool
	retryAt  time.Time
	next     map[string]time.Time
}

func configured(opts map[string]any) (p.Transport, error) {
	dir, _ := opts["config_dir"].(string)
	account, _ := opts["account_id"].(string)
	if !filepath.IsAbs(dir) || !accountPattern.MatchString(account) {
		return nil, errors.New("LinkedIn 需要绝对路径 config_dir 和已授权的 Unipile account_id")
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || !privatefile.Private(dir, fi) {
		return nil, errors.New("请为 LinkedIn 创建仅本人可访问的独立配置目录")
	}
	// A secret in platform options would be part of the bridge's config.
	// Read a private file instead, keeping the key out of child environments.
	base := strings.TrimSpace(os.Getenv("CC_STAND_UNIPILE_API_URL"))
	if base != "" && apiBase(base) != strings.TrimRight(base, "/") {
		return nil, errors.New("请检查 CC_STAND_UNIPILE_API_URL，远端必须使用 HTTPS")
	}
	a := NewWith(Options{Dir: dir, API: base})
	if !a.KeyConfigured() {
		return nil, errors.New("请在配置目录中提供仅本人可读的 linkedin-key.secret")
	}
	if id, _ := a.snapshot(); id != "" && id != account {
		return nil, refuse(otherAccount)
	}
	c := &connection{adapter: a, account: account, next: make(map[string]time.Time)}
	c.List = func(ctx context.Context) ([]p.ActiveConversation, error) {
		if err := c.verify(ctx); err != nil {
			return nil, err
		}
		return a.Conversations(ctx)
	}
	return c, nil
}

// Only context-bound calls can contact Unipile. A failed verification is
// throttled, and never makes an unverified account available for sending.
func (c *connection) verify(ctx context.Context) error {
	c.mu.Lock()
	if c.verified {
		c.mu.Unlock()
		return c.adapter.ready()
	}
	if c.adapter.now().Before(c.retryAt) {
		c.mu.Unlock()
		return refuse(notDue)
	}
	c.retryAt = c.adapter.now().Add(askedGap)
	c.mu.Unlock()
	grant, err := NewSignIn(c.adapter).confirm(ctx, Grant{Account: c.account})
	if err != nil {
		return err
	}
	if err := c.adapter.Install(grant); err != nil {
		return err
	}
	c.mu.Lock()
	c.verified = true
	c.mu.Unlock()
	return nil
}

func (c *connection) Identity(ctx context.Context, profile string) (*p.SelfInfo, error) {
	if err := c.verify(ctx); err != nil {
		return nil, err
	}
	return c.adapter.Identity(ctx, profile)
}

func (c *connection) Read(ctx context.Context, r p.ReadRequest, emit func(p.ReadPage) error) (p.ReadResult, error) {
	if err := c.verify(ctx); err != nil {
		return p.ReadResult{}, err
	}
	if _, err := c.adapter.bound(r.Source); err != nil {
		return p.ReadResult{}, err
	}
	// A fast daemon tick must not turn into one API call per subscription.
	// A skipped tick proves no coverage and never advances the bridge cursor.
	c.mu.Lock()
	id, now := r.Source.ConversationID, c.adapter.now()
	if now.Before(c.next[id]) {
		c.mu.Unlock()
		return p.ReadResult{}, nil
	}
	c.next[id] = now.Add(c.adapter.period())
	c.mu.Unlock()
	r.Buffered = true
	return c.adapter.Read(ctx, r, emit)
}

// Poll refreshes the bridge's owner-reply guard even between scheduled reads.
// It cannot advance the subscription cursor or bypass the account budget.
func (c *connection) Poll(ctx context.Context, s p.Source, start, end time.Time, limit int) ([]p.Message, error) {
	if err := c.verify(ctx); err != nil {
		return nil, err
	}
	id, err := c.adapter.bound(s)
	if err != nil {
		return nil, err
	}
	if err := c.adapter.paused(); err != nil {
		return nil, err
	}
	if !c.adapter.spend("messages", openReads, false) {
		return nil, refuse(usedUp)
	}
	if limit <= 0 || limit > 50 {
		limit = 50
	}
	rows, _, err := c.adapter.api.messages(ctx, id, s.ConversationID, limit, "")
	if err != nil {
		c.adapter.failed(ctx, err)
		return nil, err
	}
	out := make([]p.Message, 0, len(rows))
	for i := len(rows) - 1; i >= 0; i-- {
		m := rows[i]
		if !m.At.Before(start) && (end.IsZero() || !m.At.After(end)) {
			out = append(out, c.adapter.message(s, m))
		}
	}
	return out, nil
}

func (c *connection) Prepare(ctx context.Context, o p.Outbound) (p.Outbound, error) {
	if o.Source.ConversationID == o.Source.TargetOpenID {
		return o, refuse(unmade)
	}
	out, err := c.adapter.Prepare(ctx, o)
	if err != nil {
		return o, err
	}
	if _, self := c.adapter.snapshot(); self.ID != "" && self.ID != o.Source.Profile {
		return o, refuse(otherAccount)
	}
	return out, err
}

func (c *connection) Deliver(ctx context.Context, o p.Outbound) (p.Delivery, error) {
	if strings.TrimSpace(o.OperationID) == "" {
		return rejected(refuse(unmade))
	}
	if _, err := c.Prepare(ctx, o); err != nil {
		return rejected(err)
	}
	if err := c.verify(ctx); err != nil {
		return rejected(err)
	}
	return c.adapter.Deliver(ctx, o)
}

func (c *connection) DeliveryFeatures() p.DeliveryFeatures { return c.adapter.DeliveryFeatures() }

func (c *connection) DownloadMedia(ctx context.Context, m p.Message, resource, path string) error {
	if err := c.verify(ctx); err != nil {
		return err
	}
	return c.adapter.DownloadMedia(ctx, m, resource, path)
}
