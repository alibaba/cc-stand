package wechatcli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	p "github.com/alibaba/cc-stand/platform"
	"gopkg.in/yaml.v3"
)

// LegacySource only inspects routing metadata. Never open the other receiver's
// database (even SQLite readers can create journal files), env or credentials.
func LegacySource(app, self string) (string, int) {
	home, err := os.UserHomeDir()
	if err != nil || app == "" || self == "" {
		return "", 0
	}
	dir := filepath.Join(home, ".cc-stand-wechat")
	b, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	var cfg struct {
		Runtime struct {
			Addr string `yaml:"server_addr"`
		} `yaml:"runtime"`
		Platforms map[string]struct {
			Type    string
			Options struct {
				App  string `yaml:"app_id"`
				Self string `yaml:"self_wxid"`
			}
		}
	}
	if err != nil || yaml.Unmarshal(b, &cfg) != nil {
		return "", 0
	}
	c := cfg.Platforms["wechatwtapi"]
	if c.Type != "wechatwtapi" || c.Options.App != app || c.Options.Self != self {
		return "", 0
	}
	port := 18421
	if raw, ok := strings.CutPrefix(cfg.Runtime.Addr, "127.0.0.1:"); ok {
		if n, e := strconv.Atoi(raw); e == nil && n > 0 && n < 65536 {
			port = n
		}
	}
	return filepath.Join(dir, "messages"), port
}

type fileCursor struct {
	mtime time.Time
	size  int64
	ids   map[string]bool
}
type localCursor struct {
	partial     bool
	account     string
	initialized bool
	bootPending map[string]bool
	files       map[string]fileCursor
}

// A malformed/half-written file is retried on the next tick. Track IDs, not
// just timestamps or a sequence watermark: rewrites can insert older rows.
func (l *localCursor) scan(ctx context.Context, dir string, st Status, consume func([]p.Message, bool) error) error {
	l.partial = false
	if dir == "" {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if l.files == nil || l.account != st.Account {
		*l = localCursor{account: st.Account, files: map[string]fileCursor{}}
	}
	if !l.initialized {
		l.bootPending = map[string]bool{}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".json") && e.Type().IsRegular() {
				l.bootPending[e.Name()] = true
			}
		}
		// Freeze membership before consuming: a failed transaction or timeout
		// must not make files created after startup part of the baseline.
		l.initialized = true
	}
	cutoff := time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
	prefix := "wechatwtapi:" + st.AppID + ":"
	for _, e := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".json") || !e.Type().IsRegular() {
			continue
		}
		file, err := root.Open(name)
		if err != nil {
			l.partial = true
			continue
		}
		fi, err := file.Stat()
		old := l.files[name]
		if err != nil || !fi.Mode().IsRegular() {
			l.partial = true
			_ = file.Close()
			continue
		}
		if old.mtime.Equal(fi.ModTime()) && old.size == fi.Size() {
			_ = file.Close()
			continue
		}
		var f struct {
			Messages []struct {
				p.Message
				NewMsgID json.RawMessage
				SvrID    json.RawMessage
			} `json:"messages"`
		}
		b, err := io.ReadAll(file)
		_ = file.Close()
		if err != nil || int64(len(b)) != fi.Size() || json.Unmarshal(b, &f) != nil || f.Messages == nil {
			l.partial = true
			continue
		}
		next := fileCursor{fi.ModTime(), fi.Size(), map[string]bool{}}
		var rows []p.Message
		for _, row := range f.Messages {
			m := row.Message
			if m.Profile != st.SelfWxid || m.Platform != "wechatwtapi" || !strings.HasPrefix(m.ID, prefix) || m.CreateTimeUnixMilli < cutoff || m.ConversationID == "" {
				continue
			}
			id := strings.TrimPrefix(m.ID, prefix)
			if id == "" || m.OpenMessageID != "" && m.OpenMessageID != id {
				continue
			}
			// Some old exports kept only a local key in the envelope. Take
			// explicit server IDs as decimal strings, never through float64.
			server, invalid := historyServerID(row.NewMsgID, row.SvrID)
			unavailable := m.Raw["wechatQuote"] == "unavailable"
			delete(m.Raw, "wechatQuote")
			if server != "" {
				if m.OpenMessageID != "" && server != id {
					continue
				}
				id = server
			} else if n, err := strconv.ParseUint(m.OpenMessageID, 10, 64); invalid || unavailable || err != nil || n == 0 {
				// The envelope key is still needed for deduplication below.
				// Even an all-digit local key is not proof of a server ID.
				if m.Raw == nil {
					m.Raw = map[string]any{}
				}
				m.Raw["wechatQuote"] = "unavailable"
				if !invalid && !unavailable && m.OpenMessageID == "" {
					m.Raw["wechatQuote"] = "legacy"
				}
			}
			event := m.ConversationID + "\x00" + id
			if m.Deleted {
				event += ":recalled"
			}
			if next.ids[event] {
				continue
			}
			next.ids[event] = true
			if old.ids[event] {
				continue
			}
			m.OpenMessageID = id
			m.Platform = "wechat"
			m.Profile = st.Account
			m.IsSelf = m.IsSelf || m.SenderOpenID == st.SelfWxid
			normalizeImage(&m)
			rows = append(rows, m)
		}
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].CreateTimeUnixMilli < rows[j].CreateTimeUnixMilli })
		if len(rows) > 0 {
			if err := consume(rows, l.bootPending[name]); err != nil {
				return err
			}
		}
		l.files[name] = next
		delete(l.bootPending, name)
	}
	return nil
}

const LegacyImage = "[图片未保存，请在微信中查看]"

func normalizeImage(m *p.Message) {
	if m.Content == "[未读取：视频]" && m.Raw["wechat_unread_media"] == "视频" {
		m.Content = "[视频]"
		m.Attachments = []p.Attachment{{Kind: "video", FileName: "视频消息", Video: &p.VideoInfo{}}}
		return
	}
	if m.Content != "[图片]" && m.Content != "[未读取：图片]" {
		return
	}
	for _, a := range m.Attachments {
		if a.Kind == "image" && a.ResourceID != "" {
			m.Content = ""
			return
		}
	}
	if m.Raw["wechat_unread_media"] == "图片" {
		m.Content = LegacyImage
	}
}

// ReadLocal is used by standalone consumers with no source generation.
func (a *Adapter) ReadLocal(ctx context.Context, consume func(Status, []p.Message, bool) error) error {
	_, err := a.SyncLocal(ctx, -1, false, consume)
	return err
}

// InterruptLocal is safe on the wake path even while a page is committing.
// The next snapshot fences ambiguous deliveries, never starting the receiver.
func (a *Adapter) InterruptLocal() { a.interrupted.Store(true) }

// FreezeLocal snapshots the existing queue before advertising a newly bound
// listener. Traffic between this point and the first tick must stay live.
func (a *Adapter) FreezeLocal(ctx context.Context, gen int64) (Status, error) {
	for !a.localMu.TryLock() {
		select {
		case <-ctx.Done():
			return Status{}, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	defer a.localMu.Unlock()
	if gen < a.localGen {
		return Status{}, errors.New("obsolete WeChat reader")
	}
	st, err := a.Status(ctx, false)
	if err != nil {
		return st, err
	}
	a.setBoundary(&st, gen, time.Now())
	return st, nil
}

func (a *Adapter) setBoundary(st *Status, gen int64, now time.Time) bool {
	reset := st.Account != a.imageAccount || gen != a.localGen || st.QueueID != a.localQueue
	if reset {
		a.imageAccount, a.localGen, a.localQueue = st.Account, gen, st.QueueID
		if a.imageSeq != 0 {
			st.Images = nil
		}
		a.imageSeq = 0
		a.local = localCursor{}
		a.quietThrough = 0
	}
	interrupted := a.interrupted.Swap(false)
	// Drop the monotonic clock component, which stops during Mac sleep.
	restarted := !reset && a.lastReceiverPID != 0 && st.Hook && st.HookPID != a.lastReceiverPID
	if reset {
		a.lastReceiverPID = 0
	}
	if st.Hook {
		a.lastReceiverPID = st.HookPID
	}
	baseline := reset || interrupted || restarted || now.Round(0).Sub(a.localChecked.Round(0)) > 30*time.Second
	if baseline {
		a.quietThrough = max(a.quietThrough, st.High)
		a.localChecked = now
	}
	return baseline
}

// SyncLocal serializes snapshots through ACK, independent of network directory
// lookups. A snapshot never consumes arrivals beyond its high-water mark.
func (a *Adapter) SyncLocal(ctx context.Context, gen int64, manual bool, consume func(Status, []p.Message, bool) error) (Status, error) {
	a.localMu.Lock()
	defer a.localMu.Unlock()
	st, err := a.status(ctx, false, a.imageSeq)
	if err != nil {
		a.InterruptLocal()
		return st, err
	}
	now := time.Now()
	if gen < 0 {
		gen = a.localGen
	}
	if gen < a.localGen {
		return st, errors.New("obsolete WeChat reader")
	}
	baseline := a.setBoundary(&st, gen, now)
	if manual {
		// Recheck same-size rewrites without resetting the live boundary or
		// losing IDs already observed by the automatic consumer.
		for name, file := range a.local.files {
			file.mtime = time.Time{}
			a.local.files[name] = file
		}
	}
	if len(st.Images) > 0 {
		if err = consume(st, nil, true); err != nil {
			return st, err
		}
		a.imageSeq = st.Images[len(st.Images)-1].Seq
		st.Images = nil
	}
	queueErr := a.readPending(ctx, st, consume)
	dir, _ := LegacySource(st.AppID, st.SelfWxid)
	legacyErr := a.local.scan(ctx, dir, st, func(rows []p.Message, initial bool) error {
		var old, live []p.Message
		for _, m := range rows {
			if initial || baseline || a.delayed(m, now.Unix()) {
				old = append(old, m)
			} else {
				live = append(live, m)
			}
		}
		return deliver(st, old, live, consume)
	})
	st.LegacyIncomplete = a.local.partial
	if queueErr == nil && legacyErr == nil {
		a.localChecked = now
	}
	return st, errors.Join(queueErr, legacyErr)
}

// WTAPI creation times are seconds. A delayed replay or an implausible clock
// must not open a live turn. Also check wall time for stale bridge imports.
func (a *Adapter) delayed(m p.Message, received int64) bool {
	// After a successful poll the message must also be newer than that poll,
	// allowing two seconds for the service timestamp and clock granularity.
	created := m.CreateTimeUnixMilli / 1000
	return created < a.localChecked.Unix()-2 || created < received-30 || created > received+30 || created < time.Now().Unix()-30
}
func deliver(st Status, old, live []p.Message, consume func(Status, []p.Message, bool) error) error {
	if len(old) > 0 {
		if err := consume(st, old, true); err != nil {
			return err
		}
	}
	if len(live) > 0 {
		return consume(st, live, false)
	}
	return nil
}
func (a *Adapter) readPending(ctx context.Context, st Status, consume func(Status, []p.Message, bool) error) error {
	if st.Pending == 0 {
		return nil
	}
	cursor := st.start()
	for {
		page, err := a.page(ctx, st, "", cursor)
		if err != nil {
			return err
		}
		var old, live []p.Message
		for _, row := range page.Items {
			if st.QueueID != "" && row.Seq > st.High {
				break
			}
			m := row.Message
			if a.interrupted.Load() || row.Seq <= a.quietThrough || !st.Hook || st.QueueID == "" || row.Received == 0 || a.delayed(m, row.Received) {
				old = append(old, m)
			} else {
				live = append(live, m)
			}
			cursor = row.Seq
		}
		if len(old)+len(live) == 0 {
			return nil
		}
		if err = deliver(st, old, live, consume); err != nil {
			return err
		}
		if err = a.call(ctx, st.Account, nil, queueArgs(st, "ack", "--up-to-seq", strconv.FormatInt(cursor, 10))...); err != nil {
			return err
		}
		if !page.More || cursor >= st.High && st.QueueID != "" {
			return nil
		}
	}
}
