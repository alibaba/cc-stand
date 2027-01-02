// Package wechatcli consumes a local push buffer. It never opens WTAPI
// credentials, performs HTTP requests or claims remote history coverage.
package wechatcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/wechatcli/imagefile"
	"github.com/alibaba/cc-stand/platform/wechatcli/videofile"
)

const DefaultAIDisclosure = "— CC-Stand AI 助手代拟"

// NormalizeAIDisclosureTag leaves the saved setting intact and gives rendered
// prefixes exactly one ASCII space between the marker and the message.
func NormalizeAIDisclosureTag(tag string) string {
	tag = strings.ReplaceAll(tag, "\r\n", "\n")
	core := strings.TrimSpace(tag)
	if core != "" && disclosurePrefix(tag) {
		return core + " "
	}
	return core
}

func disclosurePrefix(tag string) bool {
	return strings.HasSuffix(tag, " ") && !strings.HasPrefix(tag, "\n")
}

func HasAIDisclosure(body, tag string) bool {
	if strings.TrimSpace(tag) == "" {
		return false
	}
	if disclosurePrefix(tag) {
		return strings.HasPrefix(body, tag)
	}
	return strings.HasSuffix(body, "\n"+tag)
}

// Strip only rendered tags. A custom signature can itself be an ordinary
// word in the reply. Never strip inline words or consume the entire reply.
func StripAIDisclosure(body string, tags ...string) string {
	for _, tag := range tags {
		if strings.TrimSpace(tag) == "" {
			continue
		}
		if disclosurePrefix(tag) {
			body = strings.TrimPrefix(body, tag)
			continue
		}
		if bare, ok := strings.CutSuffix(body, "\n"+tag); ok {
			body = bare
			continue
		}
		// The user may have continued typing below the old suffix line.
		body = strings.ReplaceAll(body, "\n"+tag+"\n", "\n")
	}
	return strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
}

func ApplyAIDisclosure(body, tag string) string {
	if strings.TrimSpace(body) == "" || strings.TrimSpace(tag) == "" || HasAIDisclosure(body, tag) {
		return body
	}
	if disclosurePrefix(tag) {
		return tag + body
	}
	return body + "\n" + tag
}

type ImageUpdate struct {
	Video          *p.Attachment
	Sticker        bool
	Width, Height  int
	Seq, Size      int64
	Chat, ID, Mime string
}

type Status struct {
	DesktopGeneration string `json:"desktop_generation"`
	LastQueued        int64  `json:"last_queued"`
	QueueID           string `json:"queue_id"`
	High              int64  `json:"high"`
	Lost              int64  `json:"lost"`
	Refused           int64  `json:"refused"`
	LegacyIncomplete  bool   `json:"-"`

	FilesHost          string `json:"files_host"`
	FilesCallbackReady bool   `json:"files_callback_ready"`
	Since              *int64 `json:"since,omitempty"`
	BridgePort         int    `json:"bridge_port"`
	ImageRouteBlocked  bool   `json:"image_route_blocked"`
	ImageSendReady     bool   `json:"image_send_ready"`

	Images             []ImageUpdate `json:"images,omitempty"`
	Account            string        `json:"account"`
	AppID              string        `json:"appId"`
	SelfWxid           string        `json:"selfWxid"`
	Endpoint           string        `json:"endpoint"`
	MaskedPath         string        `json:"masked_path"`
	Ack                int64         `json:"ack"`
	Floor              int64         `json:"floor"`
	Pending            int64         `json:"pending"`
	Capacity           int64         `json:"capacity"`
	LastInboundTs      int64         `json:"last_inbound_ts"`
	BufferComplete     bool          `json:"buffer_complete"`
	Ready              bool          `json:"buffer_ready"`
	Hook               bool          `json:"hook_active"`
	HookPID            int           `json:"hook_pid"`
	HookAddr           string        `json:"hook_addr"`
	DirectoryReachable *bool         `json:"directory_reachable,omitempty"`
}

type ContactDetail struct {
	Alias          string `json:"alias,omitempty"`
	AutoGroupTitle bool   `json:"autoGroupTitle,omitempty"`
	HasRemark      bool   `json:"hasRemark,omitempty"`
	DisplayName    string `json:"displayName,omitempty"`
	ID             string `json:"id"`
	Name           string `json:"name"`
	Avatar         string `json:"avatar"`
}

type profileEntry struct {
	detail  ContactDetail
	expires time.Time
}

type Adapter struct {
	kindsMu      sync.Mutex
	kindsAccount string
	kindsUntil   time.Time
	kinds        map[string]bool
	videos       map[videoKey]*videoFlight
	profileMu    sync.Mutex
	profiles     map[string]profileEntry

	p.ConversationDirectory
	localOnly        bool
	interrupted      atomic.Bool
	lastReceiverPID  int
	localMu          sync.Mutex
	localGen         int64
	localQueue       string
	localChecked     time.Time
	quietThrough     int64
	imageAccount     string
	imageSeq         int64
	local            localCursor // owned by the single local polling loop
	profile          string
	configDir        string
	mu               sync.Mutex
	active           Status
	selfName         string
	selfAvatar       string
	selfChecked      time.Time
	batch            map[string][]p.Message
	high             int64
	refresh, partial bool
}

func New(profile string) *Adapter {
	return NewWithDir(profile, "")
}
func NewWithDir(profile, configDir string) *Adapter {
	if profile == "" {
		profile = "default"
	}
	a := &Adapter{profile: profile, configDir: strings.TrimSpace(configDir)}
	a.List = a.Conversations
	return a
}
func (a *Adapter) Profile() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.profile
}
func (a *Adapter) ConfigDir() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.configDir
}
func (a *Adapter) SetConfigDir(dir string) {
	a.mu.Lock()
	a.configDir = strings.TrimSpace(dir)
	a.active = Status{}
	a.selfName = ""
	a.selfAvatar = ""
	a.selfChecked = time.Time{}
	a.refresh = true
	a.mu.Unlock()
}
func init() { p.DefaultRegistry.MustRegister(Definition()) }

func Definition() p.Definition {
	return p.Definition{Type: "wechat", DisplayName: "个人微信", New: func(opts map[string]any) (p.Transport, error) {
		profile, _ := opts["profile"].(string)
		configDir, _ := opts["config_dir"].(string)
		return NewWithDir(profile, configDir), nil
	}, ValidateSource: func(s p.Source) error {
		if strings.TrimSpace(s.Profile) == "" || strings.TrimSpace(s.ConversationID) == "" || !validChatRoute(s.ConversationID) {
			return errors.New("个人微信需要填写账号 profile 和有效的 conversation_id")
		}
		return nil
	}}
}

func (a *Adapter) call(ctx context.Context, account string, out any, args ...string) error {
	a.mu.Lock()
	profile := a.profile
	configDir := a.configDir
	a.mu.Unlock()
	return callCLI(ctx, profile, configDir, account, out, args...)
}

func callCLI(ctx context.Context, profile, configDir, account string, out any, args ...string) error {
	return runCLI(ctx, profile, configDir, account, nil, out, args...)
}

func runCLI(ctx context.Context, profile, configDir, account string, input []byte, out any, args ...string) error {
	return runCLIFor(ctx, 90*time.Second, profile, configDir, account, input, out, args...)
}

func runCLIFor(ctx context.Context, timeout time.Duration, profile, configDir, account string, input []byte, out any, args ...string) error {
	args = append(args, "--profile", profile)
	if configDir != "" {
		args = append(args, "--config-dir", configDir)
	}
	if account != "" {
		args = append(args, "--account", account)
	}
	bin := strings.TrimSpace(os.Getenv("CC_STAND_WECHAT_CLI_BIN"))
	if bin == "" {
		bin = "wechat-cli"
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd, err := cli.Command(ctx, bin, "", nil, args...)
	if err != nil {
		return err
	}
	cmd.Env = slices.DeleteFunc(cmd.Env, func(pair string) bool {
		name, _, _ := strings.Cut(pair, "=")
		name = strings.ToUpper(name)
		return strings.HasPrefix(name, "CC_STAND_WECHAT_") || strings.HasPrefix(name, "CC_STAND_UNIPILE_") || strings.HasPrefix(name, "UNIPILE_")
	})
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	raw, e := cmd.Output()
	if e != nil && cmd.Process == nil {
		return cli.Reject()
	}
	if e != nil && (len(raw) == 0 || ctx.Err() != nil) {
		return cli.Unknown()
	}
	var doc struct {
		OK    bool
		Data  json.RawMessage
		Error struct{ Type string }
	}
	if json.Unmarshal(raw, &doc) != nil {
		return cli.Unknown()
	}
	if !doc.OK {
		switch doc.Error.Type {
		case "files_off", "unreachable", "unfetched":
			return cli.Failure{Kind: doc.Error.Type}
		case "wechat_video_unavailable":
			return videofile.ErrUnavailable
		case "wechat_file_unavailable":
			return ErrFileUnavailable
		case "file_too_large":
			return ErrFileTooLarge
		case "auth", "validation", "rejected":
			return cli.Reject()
		}
		return cli.Unknown()
	}
	if e != nil || out != nil && json.Unmarshal(doc.Data, out) != nil {
		return cli.Unknown()
	}
	return nil
}
func (a *Adapter) Status(ctx context.Context, online bool) (Status, error) {
	return a.status(ctx, online, -1)
}
func (a *Adapter) status(ctx context.Context, online bool, imagesAfter int64) (Status, error) {
	var st Status
	args := []string{"auth", "status"}
	if imagesAfter >= 0 {
		args = append(args, "--detailed", "--since-seq", strconv.FormatInt(imagesAfter, 10))
	}
	if online {
		args = append(args, "--online")
	}
	err := a.call(ctx, "", &st, args...)
	if err != nil || st.SelfWxid == "" || st.Account == "" || !st.Ready {
		return Status{}, cli.Reject()
	}
	if st.Capacity == 0 {
		st.Capacity = 1024
	}
	return st, nil
}
func (a *Adapter) probe(ctx context.Context) (Status, error) {
	return a.Status(ctx, false)
}
func (a *Adapter) ActiveProfileSelectors(ctx context.Context) ([]string, error) {
	st, e := a.probe(ctx)
	if e != nil {
		return nil, e
	}
	a.mu.Lock()
	a.active = st
	a.mu.Unlock()
	return []string{st.Account}, nil
}

// ResolveProfiles shares positive and negative results across short-lived CLI
// processes. Never hold the receiver/status mutex during a directory lookup.
func (a *Adapter) ResolveProfiles(ctx context.Context, account string, ids []string) map[string]ContactDetail {
	a.profileMu.Lock()
	defer a.profileMu.Unlock()
	now := time.Now()
	if a.profiles == nil || len(a.profiles) > 8192 {
		a.profiles = make(map[string]profileEntry)
	}
	out := map[string]ContactDetail{}
	missing := []string{}
	prefix := account + "\x00"
	for _, id := range ids {
		if id == "" || strings.Contains(id, ",") {
			continue
		}
		if entry := a.profiles[prefix+id]; now.Before(entry.expires) {
			if entry.detail.Name != "" || entry.detail.Avatar != "" {
				out[id] = entry.detail
			}
		} else {
			missing = append(missing, id)
		}
	}
	for len(missing) > 0 && ctx.Err() == nil {
		n := min(100, len(missing))
		batch := missing[:n]
		missing = missing[n:]
		details := a.resolveProfiles(ctx, account, batch)
		for _, id := range batch {
			detail := details[id]
			ttl := time.Minute
			if detail.Name != "" || detail.Avatar != "" {
				out[id] = detail
				ttl = 30 * time.Minute
			}
			a.profiles[prefix+id] = profileEntry{detail, time.Now().Add(ttl)}
		}
	}
	return out
}

func (a *Adapter) resolveProfiles(ctx context.Context, account string, ids []string) map[string]ContactDetail {
	out := map[string]ContactDetail{}
	if len(ids) == 0 {
		return out
	}
	joined := strings.Join(ids, ",")
	if a.call(ctx, account, &out, "contacts", "resolve", "--detailed", "--ids", joined) == nil {
		return out
	}
	names := map[string]string{}
	if a.call(ctx, account, &names, "contacts", "resolve", "--ids", joined) == nil {
		for id, name := range names {
			out[id] = ContactDetail{ID: id, Name: name}
		}
	}
	return out
}
func (a *Adapter) CachedIdentity() (string, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.selfName, a.selfAvatar
}
func (a *Adapter) Identity(ctx context.Context, profile string) (*p.SelfInfo, error) {
	st, e := a.probe(ctx)
	if e != nil || profile != st.Account {
		return nil, cli.Reject()
	}
	a.mu.Lock()
	name, avatar, checked := a.selfName, a.selfAvatar, a.selfChecked
	a.mu.Unlock()
	if time.Since(checked) > 5*time.Minute {
		profs := a.resolveProfiles(ctx, st.Account, []string{st.SelfWxid})
		if prof, ok := profs[st.SelfWxid]; ok {
			name, avatar = prof.Name, prof.Avatar
		}
		a.mu.Lock()
		a.selfName, a.selfAvatar, a.selfChecked = name, avatar, time.Now()
		a.mu.Unlock()
	}
	return &p.SelfInfo{
		OpenID:    st.SelfWxid,
		UserID:    st.SelfWxid,
		Name:      name,
		Nick:      name,
		Avatar:    avatar,
		Workspace: a.Profile(),
	}, nil
}
func (a *Adapter) Diagnostic() owner.Said {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.active.Account == "" {
		return owner.Say("wechat.intro", "请先在本机配置 wechat-cli 并启动已授权的推送接收器。")
	}
	msg := owner.Say("wechat.receives", "Receives what arrives after you connected it. Text and images can be sent.")
	if !a.active.Hook {
		msg = owner.Say("wechat.not_listening", "Receives what arrives after you connected it. It is not listening for new messages right now. Wait for it to start, or check the callback setup.")
	}
	if a.partial {
		msg = owner.Say("wechat.partial", "{state} Some messages or names are missing.", "state", msg)
	}
	return msg
}
func (a *Adapter) InvalidateProfileCache() { a.mu.Lock(); a.refresh = true; a.mu.Unlock() }

type queuePage struct {
	Items []struct {
		Seq, Received int64
		Official      bool `json:"wechatOfficial"`
		Message       p.Message
	}
	Next         int64 `json:"next_cursor"`
	More         bool  `json:"has_more"`
	Complete     bool  `json:"buffer_complete"`
	PageComplete bool  `json:"page_complete"`
}

func queueArgs(st Status, args ...string) []string {
	if st.QueueID != "" {
		args = append(args, "--queue-id", st.QueueID)
	}
	return args
}
func (a *Adapter) page(ctx context.Context, st Status, chat string, cursor int64) (queuePage, error) {
	args := queueArgs(st, "messages", "list", "--since-seq", strconv.FormatInt(cursor, 10), "--limit", "100")
	if chat != "" {
		args = append(args, "--chat-id", chat)
	}
	var page queuePage
	if err := a.call(ctx, st.Account, &page, args...); err != nil {
		return page, err
	}
	if page.Items == nil || !page.More && !page.Complete && !page.PageComplete || page.More && page.Next <= cursor {
		return page, cli.Unknown()
	}
	for i := range page.Items {
		row := &page.Items[i]
		m := &row.Message
		if row.Seq <= cursor || m.Profile != st.SelfWxid || m.ConversationID == "" || chat != "" && chat != m.ConversationID {
			return page, cli.Unknown()
		}
		if row.Official {
			if m.Raw == nil {
				m.Raw = map[string]any{}
			}
			m.Raw["wechatOfficial"] = true
		}
		m.Profile = st.Account
		m.Platform = "wechat"
		normalizeImage(m)
		cursor = row.Seq
	}
	if page.Next != cursor {
		return page, cli.Unknown()
	}
	return page, nil
}
func (a *Adapter) drain(ctx context.Context, st Status, chat string) (map[string][]p.Message, int64, error) {
	byChat := map[string][]p.Message{}
	cursor := st.start()
	for {
		page, e := a.page(ctx, st, chat, cursor)
		if e != nil {
			return nil, 0, e
		}
		for _, row := range page.Items {
			m := row.Message
			byChat[m.ConversationID] = append(byChat[m.ConversationID], m)
		}
		cursor = page.Next
		if !page.More {
			return byChat, cursor, nil
		}
	}
}

// PeerKinds coalesces a burst of new DMs without taking the receiver lock.
// Bound even failed requests. The normal directory sweep retries later.
func (a *Adapter) PeerKinds(ctx context.Context, account string) map[string]bool {
	a.kindsMu.Lock()
	defer a.kindsMu.Unlock()
	if a.kindsAccount != account || time.Now().After(a.kindsUntil) {
		var rows map[string]bool
		if a.call(ctx, account, &rows, "contacts", "kinds") != nil {
			rows = nil
		}
		a.kinds, a.kindsAccount, a.kindsUntil = rows, account, time.Now().Add(15*time.Second)
	}
	return a.kinds
}

// UseLocalReader reserves message reads and ACKs for cc-stand's serialized local
// reader. The standalone directory API is still used outside cc-stand.
func (a *Adapter) UseLocalReader() {
	a.localOnly = true
	a.localGen = 0
	a.imageAccount = ""
}

func (a *Adapter) Conversations(ctx context.Context) ([]p.ActiveConversation, error) {
	st, e := a.probe(ctx)
	if e != nil {
		return nil, e
	}
	a.mu.Lock()
	refresh := a.refresh
	a.refresh = false
	a.mu.Unlock()
	var batch map[string][]p.Message
	var high int64
	if !a.localOnly {
		batch, high, e = a.drain(ctx, st, "")
		if e != nil {
			return nil, e
		}
	}
	facts := map[string]map[string]any{}
	titles := map[string]string{}
	aliases := map[string]string{}
	remarks := map[string]bool{}
	avatars := map[string]string{}
	partial := st.Floor > st.Ack
	for _, kind := range []string{"contacts", "groups"} {
		var rows []struct {
			ID, Name, Avatar, Alias                   string
			HasRemark                                 *bool
			WechatOfficial, WechatFolded, WechatMuted *bool
		}
		args := []string{kind, "list"}
		if refresh {
			args = append(args, "--refresh")
		}
		if err := a.call(ctx, st.Account, &rows, args...); err != nil {
			partial = true
			continue
		}
		for _, r := range rows {
			if r.ID != "" && r.ID != st.SelfWxid {
				row := map[string]any{}
				if kind == "contacts" && r.WechatOfficial != nil {
					row["wechatOfficial"] = *r.WechatOfficial
				}
				if kind == "groups" {
					if r.WechatFolded != nil {
						row["wechatFolded"] = *r.WechatFolded
					}
					if r.WechatMuted != nil {
						row["wechatMuted"] = *r.WechatMuted
					}
				}
				facts[r.ID] = row
				titles[r.ID] = r.Name
				aliases[r.ID] = r.Alias
				if r.HasRemark != nil {
					remarks[r.ID] = *r.HasRemark
				}
				if r.Avatar != "" {
					avatars[r.ID] = r.Avatar
				}
			}
		}
	}
	missing := []string{}
	seen := map[string]bool{}
	need := func(id string) {
		if id != "" && id != st.SelfWxid && !seen[id] && (titles[id] == "" || titles[id] == id) {
			seen[id] = true
			missing = append(missing, id)
		}
	}
	for id, msgs := range batch {
		need(id)
		for _, m := range msgs {
			if !m.IsSelf {
				need(m.SenderOpenID)
			}
		}
	}
	resolved := map[string]ContactDetail{}
	if len(missing) > 0 {
		resolved = a.ResolveProfiles(ctx, st.Account, missing)
	}
	for id, msgs := range batch {
		if titles[id] == "" || titles[id] == id {
			if prof, ok := resolved[id]; ok && prof.Name != "" {
				titles[id] = prof.Name
				aliases[id] = prof.Alias
				remarks[id] = prof.HasRemark
			}
			if titles[id] == "" {
				titles[id] = id
			}
		}
		if avatars[id] == "" {
			if prof, ok := resolved[id]; ok && prof.Avatar != "" {
				avatars[id] = prof.Avatar
			}
		}
		for i, m := range msgs {
			if name := titles[m.SenderOpenID]; name != "" && name != m.SenderOpenID {
				msgs[i].Sender = name
			} else if prof, ok := resolved[m.SenderOpenID]; ok && prof.Name != "" {
				msgs[i].Sender = prof.Name
			}
			if av := avatars[m.SenderOpenID]; av != "" {
				msgs[i].Avatar = av
			} else if prof, ok := resolved[m.SenderOpenID]; ok && prof.Avatar != "" {
				msgs[i].Avatar = prof.Avatar
			}
		}
	}
	var list []p.ActiveConversation
	for id, title := range titles {
		src := p.Source{Type: "user", Target: id, TargetOpenID: id, ConversationID: id, Profile: st.Account}
		if strings.HasSuffix(id, "@chatroom") {
			src.Type = "group"
			src.TargetOpenID = ""
		}
		raw := facts[id]
		if raw == nil {
			raw = map[string]any{}
		}
		raw["buffered"] = len(batch[id]) > 0
		if remark, ok := remarks[id]; ok {
			raw["hasRemark"] = remark
		}
		if aliases[id] != "" {
			raw["alias"] = aliases[id]
		}
		if av := avatars[id]; av != "" {
			raw["avatar"] = av
		}
		list = append(list, p.ActiveConversation{ID: id, Title: title, Source: src, Raw: raw})
	}
	a.mu.Lock()
	a.active = st
	a.batch = batch
	a.high = high
	a.partial = partial
	a.mu.Unlock()
	return list, nil
}
func (a *Adapter) Ack(ctx context.Context) error {
	if a.localOnly {
		return nil
	}
	a.mu.Lock()
	st, n := a.active, a.high
	a.mu.Unlock()
	if n <= st.start() {
		return nil
	}
	return a.call(ctx, st.Account, nil, queueArgs(st, "ack", "--up-to-seq", strconv.FormatInt(n, 10))...)
}
func (a *Adapter) Read(ctx context.Context, r p.ReadRequest, onPage func(p.ReadPage) error) (p.ReadResult, error) {
	a.mu.Lock()
	st, batch := a.active, a.batch
	a.mu.Unlock()
	var err error
	if !r.Buffered {
		st, err = a.probe(ctx)
		if !a.localOnly && err == nil && st.Account == r.Source.Profile {
			batch, _, err = a.drain(ctx, st, r.Source.ConversationID)
		}
	}
	if err != nil || st.Account == "" || st.Account != r.Source.Profile {
		return p.ReadResult{}, cli.Unknown()
	}
	if !r.Buffered && (!st.Hook || st.Floor > st.Ack) {
		// The bridge cannot act on HoldAutomation yet. Do not open a turn
		// from a stopped receiver or a queue with a known gap.
		return p.ReadResult{LocalBuffer: true, HoldAutomation: true}, cli.Reject()
	}
	if msgs := batch[r.Source.ConversationID]; len(msgs) > 0 {
		if !r.Buffered {
			msgs = slices.DeleteFunc(slices.Clone(msgs), func(m p.Message) bool {
				at := time.UnixMilli(m.CreateTimeUnixMilli)
				return at.Before(r.From) || (!r.Through.IsZero() && at.After(r.Through))
			})
			if len(msgs) == 0 {
				return p.ReadResult{LocalBuffer: true}, nil
			}
		}
		if err = onPage(p.ReadPage{Messages: msgs}); err != nil {
			return p.ReadResult{}, err
		}
	}
	return p.ReadResult{LocalBuffer: true, HoldAutomation: !st.Hook || st.Floor > st.Ack || (a.localOnly && !r.Buffered && st.Pending > 0)}, nil
}
func (a *Adapter) DownloadMedia(ctx context.Context, msg p.Message, resourceID, outPath string) error {
	if msg.Profile == "" || resourceID == "" || outPath == "" {
		return cli.Reject()
	}
	prefix, id, _ := strings.Cut(resourceID, ":")
	if prefix == "wxvoice" || prefix == "wxshare" {
		if msg.ConversationID == "" || msg.OpenMessageID == "" || id != msg.OpenMessageID {
			return cli.Reject()
		}
		return a.call(ctx, msg.Profile, nil, "media", "download", "--id", resourceID, "--chat-id", msg.ConversationID, "--out", outPath)
	}
	if strings.HasPrefix(resourceID, "wxfile:") {
		return a.downloadFile(ctx, msg, resourceID, outPath, nil)
	}
	if strings.HasPrefix(resourceID, "wxvid:") || strings.HasPrefix(resourceID, "wxposter:") {
		return a.downloadVideo(ctx, msg.Profile, resourceID, outPath)
	}
	return a.call(ctx, msg.Profile, nil, "media", "download", "--id", resourceID, "--out", outPath)
}
func (a *Adapter) SetCallbackURL(ctx context.Context, account, publicBaseURL string) error {
	publicBaseURL = strings.TrimSpace(publicBaseURL)
	if publicBaseURL == "" || strings.Contains(publicBaseURL, "/hooks/wechat/") {
		return cli.Reject()
	}
	return a.call(ctx, account, nil, "hook", "set-callback", "--public-base", publicBaseURL)
}
func (a *Adapter) OpenDirect(ctx context.Context, profile, handle string) (string, error) {
	st, err := a.probe(ctx)
	if err != nil || st.Account != profile || handle == "" || strings.ContainsAny(handle, "@/ \n\t") || handle == st.SelfWxid {
		return "", cli.Reject()
	}
	return handle, nil
}
func (*Adapter) DeliveryFeatures() p.DeliveryFeatures {
	return p.DeliveryFeatures{Quotes: true, Attachments: true}
}

type ImageBridgeError struct{ Port int }

func (e ImageBridgeError) said() owner.Said {
	return owner.Say("wechat.image_port", "The old WeChat process on this computer still holds the tunnel port {port}. Stop it, and this app takes over. Then images can be sent and received.", "port", strconv.Itoa(e.Port))
}
func (e ImageBridgeError) Error() string   { return e.said().Text }
func (e ImageBridgeError) Unwrap() []error { return []error{ErrImageHook, e.said()} }

// imageError can be compared, and carries what the owner reads.
type imageError struct{ said owner.Said }

func (e *imageError) Error() string { return e.said.Text }
func (e *imageError) Unwrap() error { return e.said }

var ErrImageRoute error = &imageError{owner.Say("wechat.image_route", "The public tunnel does not let /hooks/wechat/image/* through. Forward the image path to the WeChat receiver port on this computer and reload the tunnel.")}
var ErrImageHook error = &imageError{owner.Say("wechat.image_hook", "First set a public callback address in the WeChat connection, and make sure that the WeChat service can reach image links.")}
var ErrImageFile error = &imageError{owner.Say("wechat.image_file", "Choose a PNG, JPEG, GIF or WebP image of up to 10 MiB.")}

func (a *Adapter) Prepare(ctx context.Context, o p.Outbound) (p.Outbound, error) {
	if o.Source.Profile == "" || o.Source.ConversationID == "" || o.Thread || len(o.Mentions) > 0 {
		return o, cli.Reject()
	}
	if o.Quote && !validQuote(o) {
		return o, cli.Reject()
	}
	if a.useRelay(o) {
		return o, prepareFile(o)
	}
	if o.FilePath != "" || o.MediaType != "" {
		if (o.MediaType != "image" && o.MediaType != "sticker") || o.AITag || o.Text != "" || o.DisclosureText != "" {
			return o, cli.Reject()
		}
		data, err := imagefile.Read(o.FilePath)
		if err != nil {
			return o, ErrImageFile
		}
		st, err := a.probe(ctx)
		if err == nil && st.Account == o.Source.Profile {
			if st.BridgePort > 0 {
				return o, ImageBridgeError{st.BridgePort}
			}
			if (o.MediaType == "sticker" || http.DetectContentType(data) == "image/gif") && st.Hook {
				return o, nil
			}
			if st.ImageRouteBlocked {
				return o, ErrImageRoute
			}
		}
		if err != nil || st.Account != o.Source.Profile || !st.ImageSendReady {
			return o, ErrImageHook
		}
		return o, nil
	}
	if strings.TrimSpace(o.Text) == "" || !o.AITag && o.DisclosureText != "" {
		return o, cli.Reject()
	}
	if o.AITag {
		tag := o.DisclosureText
		if strings.TrimSpace(tag) == "" {
			tag = DefaultAIDisclosure
		}
		// The bridge persists the normalized body before assigning an operation ID.
		if o.OperationID == "" {
			o.Text = ApplyAIDisclosure(o.Text, tag)
		}
		if !HasAIDisclosure(o.Text, tag) {
			return o, cli.Reject()
		}
	}
	return o, nil
}
func (a *Adapter) Deliver(ctx context.Context, o p.Outbound) (p.Delivery, error) {
	rejected := p.Delivery{State: p.DeliveryRejected}
	if strings.TrimSpace(o.OperationID) == "" {
		return rejected, cli.Reject()
	}
	if _, e := a.Prepare(ctx, o); e != nil {
		return rejected, e
	}
	if a.useRelay(o) {
		return a.deliverFile(ctx, o)
	}
	// Never rewrite o.Text after boundDigest approval; Prepare has already
	// verified the authoritative AI disclosure is present when o.AITag is true.
	var res struct{ NewMsgID, FileID string }
	action, option, value := "send", "--text", o.Text
	switch o.MediaType {
	case "sticker":
		action, option, value = "send-sticker", "--file", o.FilePath
	case "image":
		action, option, value = "send-image", "--file", o.FilePath
	}
	var e error
	if o.Quote {
		e = a.sendQuote(ctx, o, &res)
	} else {
		e = a.call(ctx, o.Source.Profile, &res, "messages", action, "--operation-id", o.OperationID, option, value, "--to", o.Source.ConversationID)
	}
	if e == nil && res.NewMsgID == "" {
		e = cli.Unknown()
	}
	if e != nil {
		nativeQuote := o.Quote && o.Original.OpenMessageID != ""
		if p.IsUnknownMutation(e) {
			var unknown p.Delivery
			if nativeQuote {
				unknown.Explain(owner.Say("wechat.quote_unconfirmed", "WTAPI did not confirm the quote. Check WeChat before sending again."))
			}
			return unknown, e
		}
		if nativeQuote {
			rejected.Explain(owner.Say("wechat.quote_rejected", "WeChat quote rejected. Check WTAPI postAppMsg support or cancel the quote before sending."))
		}
		return rejected, e
	}
	return p.Delivery{State: p.DeliveryConfirmed, MessageID: res.NewMsgID, Receipt: p.SendReceipt{FileID: res.FileID, Profile: o.Source.Profile, ConversationID: o.Source.ConversationID, OpenMessageID: res.NewMsgID}}, nil
}

// ResolveRoom keeps room aliases scoped to both the account and the room.
func (a *Adapter) ResolveRoom(ctx context.Context, account, room string, peers []string, needTitle bool) map[string]ContactDetail {
	a.profileMu.Lock()
	defer a.profileMu.Unlock()
	if a.profiles == nil || len(a.profiles) > 8192 {
		a.profiles = map[string]profileEntry{}
	}
	prefix := account + "\x00" + room + "\x00"
	out := map[string]ContactDetail{}
	var missing []string
	cached := func(id string) bool {
		entry := a.profiles[prefix+id]
		if time.Now().Before(entry.expires) {
			if entry.detail.ID != "" {
				out[id] = entry.detail
			}
			return true
		}
		return false
	}
	needTitle = needTitle && !cached(room)
	for _, id := range peers {
		if id != "" && !strings.ContainsAny(id, ",@") && !cached(id) {
			missing = append(missing, id)
		}
	}
	if (!needTitle && len(missing) == 0) || ctx.Err() != nil {
		return out
	}
	args := []string{"groups", "resolve", "--chat-id", room, "--ids", strings.Join(missing, ",")}
	if needTitle {
		args = append(args, "--detailed")
		missing = append(missing, room)
	}
	var rows map[string]ContactDetail
	if a.call(ctx, account, &rows, args...) != nil || ctx.Err() != nil {
		return out
	}
	for _, id := range missing {
		detail := rows[id]
		ttl := time.Minute
		if detail.ID == id && (detail.Name != "" || detail.DisplayName != "" || detail.Avatar != "") {
			out[id] = detail
			ttl = 30 * time.Minute
		}
		a.profiles[prefix+id] = profileEntry{detail, time.Now().Add(ttl)}
	}
	return out
}

func (st Status) start() int64 {
	if st.Since != nil {
		return *st.Since
	}
	return max(st.Ack, st.Floor)
}

func (a *Adapter) callFor(ctx context.Context, timeout time.Duration, account string, out any, args ...string) error {
	a.mu.Lock()
	profile := a.profile
	configDir := a.configDir
	a.mu.Unlock()
	return runCLIFor(ctx, timeout, profile, configDir, account, nil, out, args...)
}

func (a *Adapter) useRelay(o p.Outbound) bool {
	if o.MediaType == "video" || o.MediaType == "file" {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return o.MediaType == "image" && a.active.FilesHost != "" && a.active.Account == o.Source.Profile
}
