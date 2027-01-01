package linkedin

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/internal/owner"
	"github.com/alibaba/cc-stand/internal/privatefile"
)

// The connector allows each account 100 calls a day on each route, and ten a
// minute. Other clients may use the same account and spend from the same
// count, so the shares below leave it room.
const (
	readEvery   = time.Hour
	readJitter  = 10 * time.Minute
	askedGap    = 2 * time.Minute // Least time between two lists the owner asks for.
	openGap     = 5 * time.Minute // Opening a chat again sooner shows what is stored.
	batchGap    = 70 * time.Second
	listOverlap = 2 * time.Minute
	coldAge     = 14 * 24 * time.Hour

	chatsPerPage   = 20
	maxListPages   = 5
	readsPerBatch  = 8
	namesPerList   = 5
	listsPerDay    = 90
	autoReads      = 40 // Message reads the clock may spend.
	openReads      = 70 // Opening chats stops here, so a send can still read first.
	viewsPerDay    = 40
	automaticViews = 15
	filesPerDay    = 40
)

// Intervals are the choices for how often the clock reads.
var Intervals = []int{30, 60, 120, 240}

type Options struct {
	Dir, Key, API, Domain string
	Transport             http.RoundTripper
	Now                   func() time.Time
	Jitter                func(time.Duration) time.Duration
}

type shared struct {
	dir, domain string
	env         bool
	mu          sync.Mutex
	key         string
	every       time.Duration
	api         *client
	now         func() time.Time
	jitter      func(time.Duration) time.Duration
}

// Person is what LinkedIn shows of a member.
type Person struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	Slug   string `json:"slug,omitempty"`
	Title  string `json:"title,omitempty"`
	Avatar string `json:"avatar,omitempty"`
}

// Outreach says how a first message to someone would travel. LinkedIn takes a
// plain message only for a connection or an existing conversation.
type Outreach struct {
	Kind  string `json:"kind"` // message, inmail, invite or pending
	Limit int    `json:"limit,omitempty"`
	Chat  string `json:"-"`
}

type savedRoute struct {
	Outreach
	Chat string `json:"chat,omitempty"`
	At   int64  `json:"at"`
}

// state is one account's file. It holds no secret: the session lives at the
// connector and only the service key opens it.
type state struct {
	Account     string                `json:"account"`
	Self        Person                `json:"self"`
	Status      string                `json:"status,omitempty"` // Empty while the session works.
	ConnectedAt int64                 `json:"connectedAt,omitempty"`
	ListedAt    int64                 `json:"listedAt,omitempty"`
	NextList    int64                 `json:"nextList,omitempty"`
	Backoff     int64                 `json:"backoff,omitempty"` // LinkedIn or the connector asked to wait.
	Quiet       int64                 `json:"quiet,omitempty"`   // The connector failed: only the owner's own actions go on.
	Day         string                `json:"day,omitempty"`
	Used        map[string]int        `json:"used,omitempty"`
	Read        map[string]int64      `json:"read,omitempty"` // Chat to the last message time already read.
	People      map[string]Person     `json:"people,omitempty"`
	Routes      map[string]savedRoute `json:"routes,omitempty"`
}

type listed struct {
	chat
	inbox string
}

type Adapter struct {
	*shared
	path string

	op      sync.Mutex // One list at a time.
	mu      sync.Mutex // Guards everything below, never held during a call.
	st      state
	problem owner.Said
	unsaved bool // The file is older than st.
	list    []listed
	asked   bool
	batch   int
	batchAt time.Time
	opened  map[string]time.Time
	recent  map[string][]time.Time
}

var memberPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{2,128}$`)
var accountPattern = regexp.MustCompile(`(?i)^acc_[0-9a-z]{8,64}$`)

// KeyVariables name the service key in the environment: this app's own name
// first, then the generic service setting.
var KeyVariables = []string{"CC_STAND_UNIPILE_SERVICE_KEY", "UNIPILE_SERVICE_KEY"}

// New reads the owner's settings from the environment. The registry uses the
// private-file constructor instead, so the key stays outside the process environment.
func New(dir string) *Adapter {
	key := first(strings.TrimSpace(os.Getenv(KeyVariables[0])), os.Getenv(KeyVariables[1]))
	return NewWith(Options{Dir: dir, Key: key, API: first(os.Getenv("CC_STAND_UNIPILE_API_URL"), os.Getenv("UNIPILE_API_URL")), Domain: first(os.Getenv("CC_STAND_UNIPILE_AUTH_DOMAIN"), os.Getenv("UNIPILE_AUTH_DOMAIN"))})
}

func NewWith(o Options) *Adapter {
	s := &shared{dir: o.Dir, key: strings.TrimSpace(o.Key), domain: strings.TrimSpace(o.Domain), now: o.Now, jitter: o.Jitter}
	s.env = s.key != ""
	if !s.env {
		var saved struct{ Key string }
		if readPrivate(s.keyPath(), &saved) {
			s.key = saved.Key
		}
	}
	var pace struct{ Minutes int }
	readPrivate(s.pacePath(), &pace)
	s.every = interval(pace.Minutes)
	if s.now == nil {
		s.now = time.Now
	}
	if s.jitter == nil {
		s.jitter = func(d time.Duration) time.Duration { return rand.N(d) }
	}
	transport := o.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	s.api = newClient(o.API, s.serviceKey, transport)
	return s.adapter("linkedin.json")
}

func (s *shared) adapter(file string) *Adapter {
	a := &Adapter{shared: s, path: filepath.Join(s.dir, file), opened: map[string]time.Time{}, recent: map[string][]time.Time{}}
	readPrivate(a.path, &a.st)
	return a
}

// Member is the adapter of a further account, kept by its LinkedIn member ID.
func (a *Adapter) Member(id string) *Adapter {
	if !memberPattern.MatchString(id) {
		return nil
	}
	return a.adapter("linkedin-" + id + ".json")
}

func interval(minutes int) time.Duration {
	if !slices.Contains(Intervals, minutes) {
		return readEvery
	}
	return time.Duration(minutes) * time.Minute
}

func (s *shared) pacePath() string { return filepath.Join(s.dir, "linkedin-settings.json") }
func (s *shared) Interval() int    { return int(s.period() / time.Minute) }
func (s *shared) period() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.every
}

var notStored = owner.Say("linkedin.setting_not_stored", "The change could not be stored on this device. Check disk space and permissions, then try again.")

func unchecked(err error) owner.Said {
	why, _ := owner.Find(err)
	s := owner.Say("linkedin.key_unchecked", "The key could not be checked. {why}", "why", why)
	return s.With(why.Detail)
}

// SetInterval changes how often the clock reads, for every account.
func (s *shared) SetInterval(minutes int) error {
	if !slices.Contains(Intervals, minutes) {
		return refuse(owner.Say("linkedin.interval", "Choose one of the offered intervals."))
	}
	if writePrivate(s.pacePath(), map[string]int{"minutes": minutes}) != nil {
		return refuse(notStored)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.every = time.Duration(minutes) * time.Minute
	return nil
}

func (s *shared) keyPath() string    { return filepath.Join(s.dir, "linkedin-key.secret") }
func (s *shared) serviceKey() string { s.mu.Lock(); defer s.mu.Unlock(); return s.key }

func (s *shared) KeyConfigured() bool      { return s.serviceKey() != "" }
func (s *shared) EnvironmentManaged() bool { return s.env }

// SetKey checks the key against the connector and stores it. An empty key
// removes the stored one.
func (s *shared) SetKey(ctx context.Context, key string) error {
	if s.env {
		return refuse(owner.Say("linkedin.key_env", "The key comes from the environment. Change it there and restart."))
	}
	key = strings.TrimSpace(key)
	if key == "" {
		if err := os.Remove(s.keyPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return refuse(notStored)
		}
		s.mu.Lock()
		s.key = ""
		s.mu.Unlock()
		return nil
	}
	if len(key) > 1024 || strings.ContainsFunc(key, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return refuse(owner.Say("linkedin.key_form", "That does not look like a Unipile service key. Copy it from your Unipile account."))
	}
	probe := *s.api
	probe.key = func() string { return key }
	// No account has this ID, so a good key is answered with "not found".
	_, err := probe.account(ctx, "acc_00000000000000000000000000")
	switch code := status(err); {
	case err == nil:
	case code == 401 || code == 403:
		return refuse(owner.Say("linkedin.key_refused", "Unipile did not accept this key. Compare it with your Unipile account."))
	default:
		return refuse(unchecked(err))
	}
	if writePrivate(s.keyPath(), map[string]string{"key": key}) != nil {
		return refuse(notStored)
	}
	s.mu.Lock()
	s.key = key
	s.mu.Unlock()
	return nil
}

func readPrivate(path string, v any) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || !privatefile.Private(path, info) || info.Size() > 8<<20 {
		return false
	}
	b, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(b, v) == nil
}

func writePrivate(path string, v any) error {
	f, err := privatefile.CreateTemp(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	err = json.NewEncoder(f).Encode(v)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// update changes the account's state and stores it. When it cannot be stored
// the last file stays, and the state goes on in memory until a write succeeds.
func (a *Adapter) update(change func(*state)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	change(&a.st)
	if a.st.Account != "" {
		a.unsaved = writePrivate(a.path, a.st) != nil
	}
}

// trust drops stored times this app could not have set with today's clock.
// They come from a clock that was wrong and ahead, and would stop all reads
// until then.
func (s *state) trust(now time.Time) {
	ahead := func(ms int64, longest time.Duration) bool { return ms > now.Add(longest+time.Minute).UnixMilli() }
	if ahead(s.ListedAt, 0) {
		s.ListedAt = 0
	}
	if ahead(s.NextList, 24*time.Hour+readEvery) { // The day's share is used up.
		s.NextList = 0
	}
	if ahead(s.Backoff, 24*time.Hour) { // The longest retryAfter.
		s.Backoff = 0
	}
	if ahead(s.Quiet, 3*time.Hour) {
		s.Quiet = 0
	}
}

func (a *Adapter) snapshot() (string, Person) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.st.Account, a.st.Self
}

// spend takes one call from the day's share of a route. Forced calls are the
// owner's own sends: they are counted, and refused by nobody but LinkedIn.
func (a *Adapter) spend(route string, limit int, forced bool) bool {
	now := a.now()
	ok := false
	a.update(func(s *state) {
		if day := now.UTC().Format(time.DateOnly); s.Day != day || s.Used == nil {
			s.Day, s.Used = day, map[string]int{}
		}
		calls := a.recent[route]
		for len(calls) > 0 && now.Sub(calls[0]) >= time.Minute {
			calls = calls[1:]
		}
		if ok = forced || s.Used[route] < limit && len(calls) < 9; ok {
			s.Used[route]++
			calls = append(calls, now)
		}
		a.recent[route] = calls
	})
	return ok
}

// Used counts today's calls by route: chats, messages, views and files.
func (a *Adapter) Used() map[string]int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.st.Day != a.now().UTC().Format(time.DateOnly) {
		return map[string]int{}
	}
	return maps.Clone(a.st.Used)
}

func (a *Adapter) clock(ms int64) string { return time.UnixMilli(ms).Local().Format("15:04") }

// paused is why nothing may be asked of LinkedIn now, even for the owner.
func (a *Adapter) paused() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.st.trust(a.now())
	if until := a.st.Backoff; a.now().UnixMilli() < until {
		return refuse(owner.Say("linkedin.pause", "LinkedIn asked for a pause until {time}.", "time", a.clock(until)))
	}
	return nil
}

// failed records what a refusal means for the calls after it.
func (a *Adapter) failed(ctx context.Context, err error) {
	var e *Error
	if !errors.As(err, &e) || e.local {
		return
	}
	now := a.now()
	long := func() int64 { return now.Add(2*time.Hour + a.jitter(time.Hour)).UnixMilli() }
	switch {
	case e.Status == 429:
		a.update(func(s *state) {
			if e.Wait > 0 && !strings.HasPrefix(e.Type, "provider/") {
				s.Backoff = now.Add(e.Wait + a.jitter(30*time.Second)).UnixMilli()
			} else {
				s.Backoff = long()
			}
		})
	case e.Status >= 500:
		a.update(func(s *state) { s.Quiet = long() })
	case e.Status == 0:
		a.update(func(s *state) { s.NextList = max(s.NextList, now.Add(5*time.Minute).UnixMilli()) })
	default:
		// A refusal can mean LinkedIn ended the session.
		_ = a.refreshStatus(ctx) // Keep the original failure if the status probe also fails.
	}
}

func (a *Adapter) refreshStatus(ctx context.Context) error {
	id, _ := a.snapshot()
	if id == "" {
		return nil
	}
	found, err := a.api.account(ctx, id)
	if err != nil {
		return err
	}
	a.update(func(s *state) {
		switch {
		case s.Account != id:
		case found == nil:
			s.Status = "gone"
		case strings.EqualFold(string(found.Status), "disconnected"):
			s.Status = "disconnected"
		default:
			s.Status = ""
		}
	})
	return nil
}

// Ended is what is left of an account whose session LinkedIn closed.
var Ended = owner.Say("linkedin.ended", "LinkedIn ended this session. Sign in again. Your chats stay.")

func (a *Adapter) ready() error {
	if !a.KeyConfigured() {
		return refuse(noKey)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.st.Account == "":
		return refuse(owner.Say("linkedin.sign_in", "Sign in to LinkedIn to connect."))
	case a.st.Status != "":
		return refuse(Ended)
	}
	return nil
}

func (a *Adapter) note(err error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.problem = owner.Said{}
	if s, ok := owner.Find(err); ok {
		a.problem = s
	}
	return err
}
