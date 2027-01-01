package larkcli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	"github.com/alibaba/cc-stand/internal/cliresolve"
	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

const approvalScopes = "approval:approval:read,approval:instance:read,approval:task:read,approval:task:write"

type Adapter struct {
	p.ConversationDirectory
	profile                            string
	appID                              string
	configDir, binPath, workspace      string
	mu                                 sync.Mutex
	active                             string
	readOnly                           map[string]bool
	oa                                 bool
	expires, historyRetry              time.Time
	chats                              []p.ActiveConversation
	self                               map[string]string
	members                            map[string]memberCache
	displayName                        string
	selfPhoto, photoAccount, photoName string
	photoUntil                         time.Time
	spent                              map[string]int64
	order                              []string
}

func New(profile string) *Adapter {
	a := &Adapter{profile: profile, self: map[string]string{}, readOnly: map[string]bool{}}
	a.List = a.Conversations
	return a
}
func init() {
	p.DefaultRegistry.MustRegister(p.Definition{Type: "lark", DisplayName: "Lark", New: func(opts map[string]any) (p.Transport, error) {
		profile, _ := opts["profile"].(string)
		dir, _ := opts["configDir"].(string)
		bin, _ := opts["binPath"].(string)
		return NewInstance(profile, dir, bin), nil
	}})
}

type object = map[string]any

func firstNonEmpty(v ...string) string {
	for _, x := range v {
		if x != "" {
			return x
		}
	}
	return ""
}
func NewInstance(profile, configDir, binPath string) *Adapter {
	a := New(profile)
	a.configDir = cliresolve.ExpandTilde(configDir)
	a.binPath = cliresolve.ExpandTilde(binPath)
	return a
}

// ReadOnly reflects the last verified user grant, never the app catalog.
func (a *Adapter) ReadOnly(profile string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.readOnly[profile]
}

func (a *Adapter) Installed() bool {
	_, err := cli.ResolveBinary(firstNonEmpty(a.binPath, "lark-cli"))
	return err == nil
}
func (a *Adapter) Profile() string { return a.profile }
func (a *Adapter) WithProfile(profile string) *Adapter {
	return NewInstance(profile, a.configDir, a.binPath)
}
func (a *Adapter) environment() []string {
	env := []string{"LARKSUITE_CLI_NO_UPDATE_NOTIFIER=1", "LARKSUITE_CLI_NO_SKILLS_NOTIFIER=1"}
	if os.Getenv("LARK_CLI_NO_PROXY") == "1" {
		env = append(env, "LARK_CLI_NO_PROXY=1", "NO_PROXY=*", "no_proxy=*", "HTTPS_PROXY=", "HTTP_PROXY=", "ALL_PROXY=", "https_proxy=", "http_proxy=", "all_proxy=")
	} else {
		env = append(env, proxyEnvironment()...)
	}
	if a.configDir != "" {
		env = append(env, "LARKSUITE_CLI_CONFIG_DIR="+a.configDir)
	}
	return env
}
func (a *Adapter) call(ctx context.Context, profile, dir string, out any, args ...string) error {
	return a.callFor(ctx, 40*time.Second, profile, dir, out, args...)
}
func (a *Adapter) callFor(ctx context.Context, timeout time.Duration, profile, dir string, out any, args ...string) error {
	if profile != "" && a.profile != "" && profile != a.profile {
		return cli.Reject()
	}
	if profile != "" {
		args = append(args, "--profile", profile)
	}
	a.mu.Lock()
	a.spend(args)
	a.mu.Unlock()
	raw, execErr := cli.Run(ctx, firstNonEmpty(a.binPath, "lark-cli"), dir, a.environment(), timeout, args...)
	if len(raw) == 0 && execErr != nil {
		return execErr
	}
	v, err := cli.Decode(raw)
	if err != nil {
		return err
	}
	if v[0] == '{' {
		var doc struct {
			OK    *bool
			Code  int
			Msg   string
			Data  json.RawMessage
			Error larkProblem
		}
		if json.Unmarshal(v, &doc) != nil {
			return cli.Unknown()
		}
		if doc.OK != nil && !*doc.OK || doc.Code != 0 || doc.OK == nil && (doc.Error.Code != 0 || doc.Error.Type != "" || doc.Error.Subtype != "") {
			if doc.Error.Code == 0 {
				doc.Error.Code = doc.Code
			}
			// The user-scope preflight in lark-cli can reject a create
			// without a numeric API code. Classify before discarding stderr.
			if _, upload := out.(*uploadResult); upload {
				problem := doc.Error
				problem.Message = firstNonEmpty(problem.Message, doc.Msg)
				if problem.missingScope() || problem.denied() || problem.Subtype == "permission_denied" || problem.resourceScope() {
					return errUploadPermission
				}
			}
			if doc.Error.rateLimited() {
				a.mu.Lock()
				a.historyRetry = time.Now().Add(time.Minute)
				a.mu.Unlock()
			}
			f := doc.Error.failure()
			f.Code = doc.Error.Code
			return f
		}
		if len(doc.Data) > 0 {
			v = doc.Data
		} else if doc.Code == 0 && doc.OK == nil && out == nil && !strings.Contains(string(v), "\"code\"") {
			return cli.Unknown()
		}
	}
	if execErr != nil {
		return execErr
	}
	if out != nil && json.Unmarshal(v, out) != nil {
		return cli.Unknown()
	}
	return nil
}
func (a *Adapter) Identity(ctx context.Context, profile string) (*p.SelfInfo, error) {
	return a.identity(ctx, profile, &loginStatus{})
}
func (a *Adapter) identity(ctx context.Context, profile string, status *loginStatus) (*p.SelfInfo, error) {
	if profile == "" {
		return nil, cli.Reject()
	}
	if err := a.call(ctx, profile, "", status, "auth", "status", "--json"); err != nil {
		return nil, err
	}
	u := status.Identities.User
	if !u.Available || u.Status == "expired" || len(missingReadScopes(strings.Fields(u.Scope))) > 0 {
		return nil, cli.Reject()
	}
	id := firstNonEmpty(u.OpenID, status.OpenID)
	if id == "" {
		var res struct {
			User struct {
				ID string `json:"open_id"`
			}
			ID string `json:"open_id"`
		}
		if err := a.call(ctx, profile, "", &res, "contact", "+get-user", "--as", "user"); err != nil {
			return nil, err
		}
		id = firstNonEmpty(res.User.ID, res.ID)
	}
	if !strings.HasPrefix(id, "ou_") {
		return nil, cli.Reject()
	}
	a.mu.Lock()
	if a.profile != "" && a.appID != "" && status.AppID != a.appID {
		a.mu.Unlock()
		return nil, cli.Reject()
	}
	if a.profile != "" && status.AppID != "" {
		a.appID = status.AppID
	}
	if a.self[profile] != id {
		a.members = nil
		a.displayName = ""
		a.selfPhoto = ""
		a.photoUntil = time.Time{}
		a.expires = time.Time{}
	}
	a.self[profile] = id
	a.readOnly[profile] = !hasScope(strings.Fields(u.Scope), SendScope)
	var name string
	if profile == a.active {
		name = a.displayName
	}
	workspace := a.workspace
	account := p.AccountKey(profile, id)
	if a.photoAccount != account {
		a.photoAccount = account
		a.selfPhoto = ""
		a.photoName = ""
		a.photoUntil = time.Time{}
	}
	photo := firstNonEmpty(u.Photo, u.AvatarURL, u.Avatar)
	lookup := photo == "" && time.Now().After(a.photoUntil)
	photo = firstNonEmpty(photo, a.selfPhoto)
	name = firstNonEmpty(a.photoName, name)
	if lookup {
		a.photoUntil = time.Now().Add(10 * time.Minute)
	}
	a.mu.Unlock()
	if lookup {
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		var profileInfo struct {
			User struct {
				ID     string `json:"open_id"`
				Name   string
				Avatar struct {
					Large string `json:"avatar_240"`
					Small string `json:"avatar_72"`
				}
				URL string `json:"avatar_url"`
			}
		}
		if a.call(probe, profile, "", &profileInfo, "contact", "+get-user", "--as", "user") == nil && profileInfo.User.ID == id {
			person := profileInfo.User
			name = firstNonEmpty(person.Name, name)
			photo = firstNonEmpty(person.Avatar.Large, person.Avatar.Small, person.URL)
			a.mu.Lock()
			if a.self[profile] == id && a.photoAccount == account {
				a.photoName = person.Name
				a.selfPhoto = photo
			}
			a.mu.Unlock()
		}
	}
	return &p.SelfInfo{Avatar: photo, OpenID: id, Workspace: firstNonEmpty(workspace, profile), Name: firstNonEmpty(u.UserName, name)}, nil
}

type Profile struct {
	Name, AppID, TokenStatus, User, TenantName, DisplayName string
	Active, Effective                                       bool
}

func (a *Adapter) Profiles(ctx context.Context) ([]Profile, error) {
	var list []Profile
	err := a.call(ctx, "", "", &list, "profile", "list")
	return list, err
}
func (a *Adapter) ActiveProfileSelectors(ctx context.Context) ([]string, error) {
	profiles, e := a.Profiles(ctx)
	if e != nil {
		return nil, e
	}
	for _, entry := range profiles {
		if a.profile != "" && a.profile != entry.Name || a.profile == "" && !entry.Active && !entry.Effective {
			continue
		}
		profile := entry.Name
		if a.profile != "" && entry.AppID != "" {
			a.mu.Lock()
			if a.appID == "" {
				a.appID = entry.AppID
			}
			matches := a.appID == entry.AppID
			a.mu.Unlock()
			if !matches {
				return nil, cli.Reject()
			}
		}
		var status loginStatus
		if _, e := a.identity(ctx, profile, &status); e != nil {
			a.mu.Lock()
			a.active = ""
			a.oa = false
			a.mu.Unlock()
			return nil, e
		}
		// The token grant is authoritative for optional user operations.
		// auth scopes reports the app's permissions and costs a network call.
		granted := strings.Fields(status.Identities.User.Scope)
		ready := true
		for _, scope := range strings.Split(approvalScopes, ",") {
			ready = ready && hasScope(granted, scope)
		}
		a.mu.Lock()
		resolve := a.active != profile || a.workspace == ""
		a.mu.Unlock()
		workspace := firstNonEmpty(entry.TenantName, entry.DisplayName)
		if resolve && workspace == "" {
			// Most apps do not have tenant read permission. Resolve once per connection.
			var res struct{ Tenant struct{ Name string } }
			probe, cancel := context.WithTimeout(ctx, 2*time.Second)
			if a.call(probe, profile, "", &res, "api", "GET", "/open-apis/tenant/v2/tenant/query", "--as", "bot") == nil {
				workspace = res.Tenant.Name
			}
			cancel()
		}
		a.mu.Lock()
		if resolve {
			a.workspace = firstNonEmpty(workspace, profile)
		}
		if a.active != profile {
			a.expires = time.Time{}
		}
		a.active = profile
		a.displayName = entry.User
		a.oa = ready
		a.mu.Unlock()
		return []string{profile}, nil
	}
	return nil, errors.New("select a signed-in lark-cli profile")
}
func (a *Adapter) Diagnostic() owner.Said {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.active == "" {
		return owner.Say("lark.signed_out", "Sign in to this Lark profile to sync conversations.")
	}
	if !a.oa {
		return owner.Say("lark.no_approvals", "{profile} · Messages are ready. To use Lark approvals too, sign in again and allow them.", "profile", a.active).With(approvalScopes)
	}
	return owner.Say("lark.all_ready", "{profile} · Messages and approvals are ready.", "profile", a.active)
}
func (a *Adapter) HistoryLimited() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return time.Now().Before(a.historyRetry)
}

func (a *Adapter) InvalidateProfileCache() { a.mu.Lock(); a.expires = time.Time{}; a.mu.Unlock() }

type pagination struct {
	More  bool   `json:"has_more"`
	Token string `json:"page_token"`
}

func pages(fetch func(string) (pagination, error)) error {
	seen := map[string]bool{"": true}
	token := ""
	for {
		page, e := fetch(token)
		if e != nil {
			return e
		}
		if !page.More {
			return nil
		}
		if seen[page.Token] {
			return errors.New("incomplete pagination")
		}
		token = page.Token
		seen[token] = true
	}
}
func (a *Adapter) Conversations(ctx context.Context) ([]p.ActiveConversation, error) {
	profiles, e := a.ActiveProfileSelectors(ctx)
	if e != nil {
		return nil, e
	}
	profile := profiles[0]
	a.mu.Lock()
	cached, expires := a.chats, a.expires
	a.mu.Unlock()
	if time.Now().Before(expires) {
		return cached, nil
	}
	var rows []p.ActiveConversation
	e = pages(func(token string) (pagination, error) {
		var page struct {
			pagination
			Chats []struct {
				ID         string `json:"chat_id"`
				Name       string
				Mode       string `json:"chat_mode"`
				Peer       string `json:"peer_id"`
				Target     string `json:"p2p_target_id"`
				TargetType string `json:"p2p_target_type"`
				Avatar     string
				User       string `json:"user_id"`
				External   bool
			}
		}
		args := []string{"im", "+chat-list", "--as", "user", "--types", "group,p2p", "--page-size", "100", "--sort", "active_time"}
		if token != "" {
			args = append(args, "--page-token", token)
		}
		if err := a.call(ctx, profile, "", &page, args...); err != nil {
			return pagination{}, err
		}
		if page.Chats == nil {
			return pagination{}, cli.Unknown()
		}
		for _, c := range page.Chats {
			if !strings.HasPrefix(c.ID, "oc_") {
				return pagination{}, cli.Unknown()
			}
			src := p.Source{Type: "group", Target: c.ID, ConversationID: c.ID, Profile: profile}
			if c.Mode == "p2p" {
				src.Type = "user"
				src.TargetOpenID = firstNonEmpty(c.Target, c.Peer, c.User)
			}
			// active_time is a server-side ordering, not a message timestamp.
			rows = append(rows, p.ActiveConversation{ID: c.ID, Title: c.Name, Source: src, Raw: object{"activeRank": len(rows) + 1, "external": c.External, "bot": c.TargetType == "bot", "avatar": c.Avatar}})
		}
		return page.pagination, nil
	})
	if e != nil {
		return nil, e
	}
	a.mu.Lock()
	a.chats = rows
	a.expires = time.Now().Add(3 * time.Minute)
	a.mu.Unlock()
	return rows, nil
}
