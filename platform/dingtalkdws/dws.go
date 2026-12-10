package dingtalkdws

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	platformapi "github.com/alibaba/cc-stand/platform"
)

const (
	defaultDWSChannel   = "7fc02261ecddc57e5e7d9a0616353407aea0b891"
	defaultDWSAgentCode = "qwenwork"
)

// ErrPaginationLimit reports that a time-range collector still had more data
// after its bounded page budget. Callers may safely retry a smaller time
// window; other DWS errors must keep their existing backoff behavior.
var ErrPaginationLimit = errors.New("DWS pagination page limit exceeded")

// DWSCommandEnv returns the environment shared by every DWS subprocess.
// Explicit non-empty application identity values win; missing or empty values
// use cc-stand's established DWS defaults on every operating system.
func DWSCommandEnv(base []string) []string {
	env := append([]string(nil), base...)
	if environmentValue(env, "DWS_CHANNEL") == "" {
		env = append(env, "DWS_CHANNEL="+defaultDWSChannel)
	}
	if environmentValue(env, "DINGTALK_DWS_AGENTCODE") == "" {
		env = append(env, "DINGTALK_DWS_AGENTCODE="+defaultDWSAgentCode)
	}
	return env
}

func environmentValue(env []string, name string) string {
	prefix := name + "="
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], prefix) {
			return strings.TrimSpace(strings.TrimPrefix(env[i], prefix))
		}
	}
	return ""
}

type Message = platformapi.Message

type SendReceipt = platformapi.SendReceipt

// SendStatusResult is the result of the DWS server-side send receipt query
// (`chat +messages-query-send-status --open-task-id`). SendStatus is the delivery
// state reported by the DingTalk server; a value of "SUCCESS" means the server
// accepted the message (delivery boundary), not that the recipient read it.
type SendStatusResult struct {
	SendStatus         string `json:"sendStatus"`
	OpenMessageID      string `json:"openMessageId"`
	OpenConversationID string `json:"openConversationId"`
}

type RichRef = platformapi.RichRef

type RichContent = platformapi.RichContent

type RichSearchResult = platformapi.RichSearchResult

type Attachment = platformapi.Attachment

type Contact = platformapi.Contact

type Group = platformapi.Group

type ActiveConversation = platformapi.ActiveConversation

// ConversationMessages is one conversation returned by DWS list-all. Profile
// uses the same source tag as subscriptions and Message: primary stays blank
// for compatibility, while secondary profiles use their stable selector.
type ConversationMessages = platformapi.ConversationMessages

type Adapter struct {
	DWSBin           string
	Profiles         []string
	DiscoverProfiles bool
	// MessageEvents enables daemon-owned personal Stream consumers. One-shot
	// reads never start background processes. Disable for polling-only setups.
	MessageEvents bool
	profile       string
	singleProfile bool
	profileCache  *profileDiscoveryCache
	// CachedSelf is installed before the adapter is published. It returns an
	// owner-managed snapshot for a canonical profile tag, without DWS calls.
	CachedSelf func(profile string) *SelfInfo
	// writeRetryDelay is overridden by tests. Ordinary sends retry one explicit
	// DWS rate-limit rejection so a short read burst does not drop an approved reply.
	writeRetryDelay time.Duration
	// SendAttempts bounds the total attempts for one outbound message send
	// (classification + backoff live in send_retry.go). Zero applies the default.
	SendAttempts int
	// SendRetryBackoff is the base delay between send retries; it doubles per
	// attempt (2s -> 8s -> 30s style with the default base). Overridden by tests.
	SendRetryBackoff time.Duration
	// SendIdempotentReplay allows retrying uncertain (timeout/interrupt) send
	// failures. It is only safe because the DWS server dedupes by delivery
	// uuid; a replayed send either delivers the never-sent message or is
	// rejected as a repeated uuid, which proves original delivery.
	SendIdempotentReplay bool
	// textEmotionRetryDelay is overridden by tests. DingTalk's text-emotion
	// endpoint uses a stricter write quota than ordinary emoji reactions.
	textEmotionRetryDelay time.Duration
	// HistoryRoundTimeout bounds each single DWS paging call inside multi-pass
	// history fetches. It is deliberately independent of the caller's overall
	// context so one hung channel cannot consume the whole history budget.
	HistoryRoundTimeout time.Duration
	// HistoryRoundRetries is the bounded retry count for transient
	// (timeout/network) failures of a single paging round. Business errors are
	// never retried.
	HistoryRoundRetries int
	// HistoryRetryBackoff is the base backoff between paging round retries;
	// it doubles per attempt. Overridden by tests.
	HistoryRetryBackoff time.Duration
	// SearchResolveTimeout bounds each DWS call in the single-chat peer
	// identity resolve chain (chat-messages, search-advanced fallback and the
	// GetSelf lookup). Independent per call so one slow endpoint cannot stall
	// the poll loop. Zero applies defaultSearchResolveTimeout.
	SearchResolveTimeout time.Duration
	// blankPollWarn throttles the blank-profile empty poll warning per
	// source. It is pointer-held so withProfile's value clone shares the
	// state instead of copying a mutex.
	blankPollWarn *blankPollWarnState
}

// defaultSearchResolveTimeout 是单聊身份反推链路每次 DWS 调用的独立超时。
// search-advanced 在 DWS 1.0.58 上可能扫几十页全局消息流(实测 28s+),
// 必须用短超时放弃,不能拖垮轮询。
const defaultSearchResolveTimeout = 4 * time.Second

func (a *Adapter) searchResolveTimeout() time.Duration {
	if a.SearchResolveTimeout > 0 {
		return a.SearchResolveTimeout
	}
	return defaultSearchResolveTimeout
}

// blankPollWarnState rate-limits the "poll empty with blank profile" warning
// per source key so idle legacy subscriptions do not spam the log.
type blankPollWarnState struct {
	mu      sync.Mutex
	lastAt  map[string]time.Time
	minGap  time.Duration
	nowFunc func() time.Time
}

type profileDiscoveryCache struct {
	mu        sync.Mutex
	profiles  []string
	primary   string
	current   string
	names     map[string]string
	aliases   map[string]string
	ambiguous map[string]struct{}
	expiresAt time.Time
	err       error
}

func New(opts map[string]any) *Adapter {
	bin, _ := opts["dws_bin"].(string)
	discoverProfiles := true
	if configured, ok := opts["discover_profiles"].(bool); ok {
		discoverProfiles = configured
	}
	return &Adapter{
		DWSBin:               ResolveBinPath(bin),
		Profiles:             parseProfilesOption(opts["profiles"]),
		DiscoverProfiles:     discoverProfiles,
		MessageEvents:        boolOptionDefaultTrue(opts["message_events"]),
		profileCache:         &profileDiscoveryCache{},
		blankPollWarn:        &blankPollWarnState{minGap: 10 * time.Minute, nowFunc: time.Now},
		HistoryRoundTimeout:  60 * time.Second,
		HistoryRoundRetries:  2,
		HistoryRetryBackoff:  time.Second,
		SendAttempts:         intOption(opts["send_attempts"]),
		SendRetryBackoff:     durationOption(opts["send_retry_backoff"]),
		SendIdempotentReplay: boolOptionDefaultTrue(opts["send_idempotent_replay"]),
	}
}

func intOption(raw any) int {
	switch value := raw.(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(value))
		if err == nil {
			return parsed
		}
	}
	return 0
}

func boolOption(raw any) bool {
	switch value := raw.(type) {
	case bool:
		return value
	case string:
		parsed, err := strconv.ParseBool(strings.TrimSpace(value))
		return err == nil && parsed
	}
	return false
}

// boolOptionDefaultTrue treats an absent option key as true. Uncertain sends
// replay by default because the DWS server dedupes by delivery uuid (issue
// #688837 probe); an explicit false restores the reconcile-only path.
func boolOptionDefaultTrue(raw any) bool {
	if raw == nil {
		return true
	}
	return boolOption(raw)
}

func durationOption(raw any) time.Duration {
	switch value := raw.(type) {
	case time.Duration:
		return value
	case string:
		if parsed, err := time.ParseDuration(strings.TrimSpace(value)); err == nil {
			return parsed
		}
	case int:
		return time.Duration(value) * time.Second
	case float64:
		return time.Duration(value * float64(time.Second))
	}
	return 0
}

// ResolveBinPath expands a configured DWS path and applies the native Windows
// executable suffix. Existing YAML commonly contains ~/.local/bin/dws; the
// official PowerShell installer writes dws.exe at the corresponding location.
func ResolveBinPath(bin string) string {
	return resolveBinPathForGOOS(bin, runtime.GOOS)
}

func resolveBinPathForGOOS(bin, goos string) string {
	if bin == "" {
		bin = "~/.local/bin/dws"
	}
	bin = expandPath(bin)
	defaultBin := filepath.Clean(expandPath("~/.local/bin/dws"))
	if goos == "windows" && filepath.Ext(bin) == "" && strings.EqualFold(filepath.Clean(bin), defaultBin) {
		bin += ".exe"
	}
	return filepath.Clean(bin)
}

func parseProfilesOption(raw any) []string {
	var values []string
	appendValues := func(value string) {
		values = append(values, strings.Split(value, ",")...)
	}
	switch v := raw.(type) {
	case string:
		appendValues(v)
	case []string:
		for _, value := range v {
			appendValues(value)
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				appendValues(s)
			}
		}
	}
	seen := make(map[string]struct{}, len(values))
	profiles := make([]string, 0, len(values))
	for _, value := range values {
		profile := strings.TrimSpace(value)
		if profile == "" {
			continue
		}
		if _, ok := seen[profile]; ok {
			continue
		}
		seen[profile] = struct{}{}
		profiles = append(profiles, profile)
	}
	return profiles
}

func (a *Adapter) configuredProfiles(ctx context.Context) ([]string, error) {
	if a.singleProfile || a.profile != "" || (len(a.Profiles) == 0 && !a.DiscoverProfiles) {
		return []string{a.profile}, nil
	}
	configured := append([]string(nil), a.Profiles...)
	if a.DiscoverProfiles {
		discovered, err := a.discoverProfiles(ctx)
		if err != nil {
			slog.Warn("dws profile discovery failed", "using_last_known", len(discovered) > 0, "error", err)
			if len(discovered) == 0 {
				return nil, fmt.Errorf("discover DWS profiles: %w", err)
			}
		}
		configured, canonicalErr := a.canonicalProfileSelectors(configured)
		if canonicalErr != nil {
			return nil, canonicalErr
		}
		profiles := mergeProfiles(discovered, configured)
		if err != nil || len(profiles) > 1 {
			// A stale single-profile snapshot is kept explicit after a refresh
			// failure so a blank legacy source cannot follow DWS current profile.
			return profiles, nil
		}
		if len(profiles) == 0 {
			// An empty snapshot must not masquerade as legacy single-profile
			// mode; callers fail fast instead of reading through a blank selector.
			return nil, nil
		}
		// Preserve legacy IDs and cursors while DWS has only one profile.
		return []string{""}, nil
	}
	return configured, nil
}

func mergeProfiles(groups ...[]string) []string {
	profiles := make([]string, 0)
	seen := make(map[string]struct{})
	appendProfile := func(profile string) {
		profile = strings.TrimSpace(profile)
		if _, ok := seen[profile]; ok {
			return
		}
		seen[profile] = struct{}{}
		profiles = append(profiles, profile)
	}
	for _, group := range groups {
		for _, profile := range group {
			appendProfile(profile)
		}
	}
	return profiles
}

func (a *Adapter) discoverProfiles(ctx context.Context) ([]string, error) {
	if a.profileCache == nil {
		a.profileCache = &profileDiscoveryCache{}
	}
	cache := a.profileCache
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if time.Now().Before(cache.expiresAt) {
		return append([]string(nil), cache.profiles...), cache.err
	}
	out, err := a.run(ctx, "profile", "list", "--format", "json")
	if err != nil {
		cache.err = err
		cache.expiresAt = time.Now().Add(time.Minute)
		return append([]string(nil), cache.profiles...), err
	}
	var response struct {
		Success        bool   `json:"success"`
		PrimaryProfile string `json:"primaryProfile"`
		CurrentProfile string `json:"currentProfile"`
		Profiles       []struct {
			CorpID   string `json:"corpId"`
			CorpName string `json:"corpName"`
			Name     string `json:"name"`
			Status   string `json:"status"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(out, &response); err != nil {
		cache.err = err
		cache.expiresAt = time.Now().Add(time.Minute)
		return append([]string(nil), cache.profiles...), err
	}
	if !response.Success {
		err := fmt.Errorf("dws profile list returned success=false")
		cache.err = err
		cache.expiresAt = time.Now().Add(time.Minute)
		return append([]string(nil), cache.profiles...), err
	}
	active := make(map[string]struct{}, len(response.Profiles))
	names := make(map[string]string, len(response.Profiles))
	aliases := make(map[string]string, len(response.Profiles)*3)
	ambiguousAliases := make(map[string]struct{})
	addAlias := func(alias, corpID string) {
		alias = strings.TrimSpace(alias)
		if alias == "" {
			return
		}
		if existing, ok := aliases[alias]; ok && existing != corpID {
			delete(aliases, alias)
			ambiguousAliases[alias] = struct{}{}
			return
		}
		if _, ambiguous := ambiguousAliases[alias]; !ambiguous {
			aliases[alias] = corpID
		}
	}
	for _, profile := range response.Profiles {
		corpID := strings.TrimSpace(profile.CorpID)
		status := strings.TrimSpace(profile.Status)
		if corpID == "" || (status != "" && status != "active") {
			continue
		}
		active[corpID] = struct{}{}
		displayName := strings.TrimSpace(profile.CorpName)
		if displayName == "" {
			displayName = strings.TrimSpace(profile.Name)
		}
		if displayName != "" {
			names[corpID] = displayName
		}
		addAlias(corpID, corpID)
		addAlias(profile.CorpName, corpID)
		addAlias(profile.Name, corpID)
	}
	reportedPrimary := primaryProfileCorpID(response.PrimaryProfile)
	primary := reportedPrimary
	if _, ok := active[primary]; !ok {
		if cache.primary != "" {
			if _, cached := active[cache.primary]; !cached {
				err := fmt.Errorf("DWS profile list has no stable active primary")
				cache.err = err
				cache.expiresAt = time.Now().Add(time.Minute)
				return append([]string(nil), cache.profiles...), err
			}
			primary = cache.primary
		} else if reportedPrimary == "" && len(active) == 1 {
			for only := range active {
				primary = only
			}
		} else {
			err := fmt.Errorf("DWS profile list has no stable active primary")
			cache.err = err
			cache.expiresAt = time.Now().Add(time.Minute)
			return append([]string(nil), cache.profiles...), err
		}
	}
	profiles := make([]string, 0, len(active))
	if _, ok := active[primary]; ok {
		profiles = append(profiles, primary)
	}
	current := primaryProfileCorpID(response.CurrentProfile)
	if _, ok := active[current]; ok && current != primary {
		profiles = append(profiles, current)
	}
	for _, profile := range response.Profiles {
		corpID := strings.TrimSpace(profile.CorpID)
		if _, ok := active[corpID]; !ok || corpID == primary || corpID == current {
			continue
		}
		profiles = append(profiles, corpID)
	}
	cache.profiles = append([]string(nil), profiles...)
	cache.primary = primary
	cache.current = current
	cache.names = names
	cache.aliases = aliases
	cache.ambiguous = ambiguousAliases
	cache.err = nil
	cache.expiresAt = time.Now().Add(time.Minute)
	return profiles, nil
}

func primaryProfileCorpID(selector string) string {
	selector = strings.TrimSpace(selector)
	if strings.Count(selector, ":") != 1 {
		return selector
	}
	corpID, userID, _ := strings.Cut(selector, ":")
	if strings.TrimSpace(corpID) == "" || strings.TrimSpace(userID) == "" {
		return selector
	}
	return strings.TrimSpace(corpID)
}

func (a *Adapter) canonicalProfileSelectors(profiles []string) ([]string, error) {
	if a.profileCache == nil {
		return append([]string(nil), profiles...), nil
	}
	a.profileCache.mu.Lock()
	aliases := make(map[string]string, len(a.profileCache.aliases))
	for alias, corpID := range a.profileCache.aliases {
		aliases[alias] = corpID
	}
	ambiguous := make(map[string]struct{}, len(a.profileCache.ambiguous))
	for alias := range a.profileCache.ambiguous {
		ambiguous[alias] = struct{}{}
	}
	a.profileCache.mu.Unlock()
	canonical := make([]string, 0, len(profiles))
	for _, profile := range profiles {
		profile = strings.TrimSpace(profile)
		if _, conflict := ambiguous[profile]; conflict {
			return nil, fmt.Errorf("DWS profile name %q is ambiguous; use corpId", profile)
		}
		if corpID := aliases[profile]; corpID != "" {
			profile = corpID
		}
		canonical = append(canonical, profile)
	}
	return canonical, nil
}

func (a *Adapter) canonicalProfileSelector(ctx context.Context, profile string) (string, error) {
	profile, err := singleProfileSelector(profile)
	if err != nil || profile == "" || !a.DiscoverProfiles {
		return profile, err
	}
	_, discoveryErr := a.discoverProfiles(ctx)
	canonicalProfiles, canonicalErr := a.canonicalProfileSelectors([]string{profile})
	if canonicalErr != nil {
		return "", canonicalErr
	}
	canonical := canonicalProfiles[0]
	if canonical != profile || discoveryErr == nil {
		return canonical, nil
	}
	// A stable corpId can still be used while discovery is temporarily down.
	// Keeping the explicit selector preserves partial profile availability.
	return profile, nil
}

// CanonicalProfileTag resolves a DWS profile name/corpId to the stable source
// tag used by bridge state. The primary organization keeps the legacy blank
// tag; secondary organizations use their corpId.
func (a *Adapter) CanonicalProfileTag(ctx context.Context, profile string) (string, error) {
	canonical, err := a.canonicalProfileSelector(ctx, profile)
	if err != nil {
		return "", err
	}
	return a.sourceTagForProfile(canonical), nil
}

// CanonicalProfileSelector resolves a DWS profile name/corpId to the stable
// explicit selector without collapsing the primary organization to the legacy
// blank tag. It degrades gracefully while discovery is down, like
// CanonicalProfileTag; callers persisting subscription profiles use it so a
// newly created subscription never loses its explicit organization.
func (a *Adapter) CanonicalProfileSelector(ctx context.Context, profile string) (string, error) {
	return a.canonicalProfileSelector(ctx, profile)
}

// VerifyProfileTag resolves a profile selector to the stable source tag and
// verifies the target organization is currently active in DWS. Unlike
// CanonicalProfileTag (which degrades gracefully while discovery is down),
// it fails closed for unknown selectors and discovery errors: it is meant for
// config validation before commit, where accepting an invalid organization
// would bind subscriptions to a profile that cannot read or send.
func (a *Adapter) VerifyProfileTag(ctx context.Context, profile string) (string, error) {
	canonical, err := a.VerifyProfileSelector(ctx, profile)
	if err != nil {
		return "", err
	}
	return a.sourceTagForProfile(canonical), nil
}

// VerifyProfileSelector is the selector form of VerifyProfileTag: it verifies
// the organization is active and returns the stable explicit selector,
// keeping the primary organization's corpId instead of the legacy blank tag.
func (a *Adapter) VerifyProfileSelector(ctx context.Context, profile string) (string, error) {
	profile = strings.TrimSpace(profile)
	if profile == "" {
		return "", nil
	}
	selector, err := singleProfileSelector(profile)
	if err != nil {
		return "", err
	}
	if selector == "" || !a.DiscoverProfiles {
		return selector, nil
	}
	profiles, err := a.discoverProfiles(ctx)
	if err != nil {
		return "", fmt.Errorf("dingtalkdws: verify profile %q: %w", profile, err)
	}
	canonical, err := a.canonicalProfileSelectors([]string{selector})
	if err != nil {
		return "", err
	}
	canonicalSelector := canonical[0]
	tag := a.sourceTagForProfile(canonicalSelector)
	if tag == "" {
		// Primary organization: canonicalProfileSelectors already proved the
		// selector resolves to a known organization.
		return canonicalSelector, nil
	}
	for _, active := range profiles {
		if a.sourceTagForProfile(active) == tag {
			return canonicalSelector, nil
		}
	}
	return "", fmt.Errorf("dingtalkdws: profile %q is not an active DWS organization", profile)
}

// InvalidateProfileCache forces the next profile-aware operation to refresh
// DWS profile state while retaining the last-known primary for fail-closed
// routing if that refresh fails.
func (a *Adapter) InvalidateProfileCache() {
	if a.profileCache == nil {
		return
	}
	a.profileCache.mu.Lock()
	a.profileCache.expiresAt = time.Time{}
	a.profileCache.mu.Unlock()
}

// directChatProbeWindow bounds how far back ProbeDirectChatEvidence scans for
// conversation evidence. A single returned message is enough as evidence, so
// the read stays lightweight regardless of the window size.
var directChatProbeWindow = 365 * 24 * time.Hour

// ActiveProfileSelectors returns the canonical corpId selector of every active
// DWS profile, stable primary first. Unlike ProfileTags it keeps the primary
// selector explicit instead of the legacy blank tag, so callers can pin a
// probe or command to one exact organization.
func (a *Adapter) ActiveProfileSelectors(ctx context.Context) ([]string, error) {
	if !a.DiscoverProfiles {
		return nil, fmt.Errorf("DWS active profile discovery is disabled")
	}
	return a.discoverProfiles(ctx)
}

// ProbeDirectChatEvidence performs one lightweight list-direct read pinned to
// profileSelector and reports whether that organization can read the direct
// conversation with the target user. An empty result is not an error: it
// means the organization has no conversation evidence for that user.
func (a *Adapter) ProbeDirectChatEvidence(ctx context.Context, profileSelector, target, targetOpenID string) (bool, error) {
	selector, err := a.canonicalProfileSelector(ctx, profileSelector)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(target) == "" && strings.TrimSpace(targetOpenID) == "" {
		return false, fmt.Errorf("dingtalkdws: probe direct chat: target identity is empty")
	}
	worker := a.withProfile(selector)
	args := []string{
		"chat", "message", "list-direct",
		"--time", time.Now().Add(-directChatProbeWindow).Format("2006-01-02 15:04:05"),
		"--forward=true",
		"--limit", "1",
		"--format", "json",
	}
	if strings.TrimSpace(targetOpenID) != "" {
		args = append(args, "--open-dingtalk-id", strings.TrimSpace(targetOpenID))
	} else {
		args = append(args, "--user", strings.TrimSpace(target))
	}
	out, err := worker.run(ctx, args...)
	if err != nil {
		return false, err
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return false, fmt.Errorf("dingtalkdws: probe direct chat: %w", err)
	}
	for _, item := range asSlice(path(root, "result", "messages")) {
		m := normalizeMessage(item)
		if m.Content != "" || m.ConversationID != "" {
			return true, nil
		}
	}
	for _, item := range asSlice(root["messages"]) {
		m := normalizeMessage(item)
		if m.Content != "" || m.ConversationID != "" {
			return true, nil
		}
	}
	return false, nil
}

func (a *Adapter) withProfile(profile string) *Adapter {
	clone := *a
	clone.Profiles = nil
	clone.profile = strings.TrimSpace(profile)
	clone.singleProfile = true
	return &clone
}

func (a *Adapter) sourceProfile(ctx context.Context, source platformapi.Source, original Message) (string, error) {
	if profile := strings.TrimSpace(source.Profile); profile != "" {
		return a.canonicalProfileSelector(ctx, profile)
	}
	if profile := strings.TrimSpace(original.Profile); profile != "" {
		return a.canonicalProfileSelector(ctx, profile)
	}
	if a.singleProfile || a.profile != "" {
		return singleProfileSelector(a.profile)
	}
	profiles, err := a.configuredProfiles(ctx)
	if err != nil {
		return "", err
	}
	if len(profiles) > 0 && profiles[0] != "" {
		// In multi-profile mode, legacy blank sources belong to the stable
		// primary profile rather than whichever profile is currently selected.
		return singleProfileSelector(profiles[0])
	}
	if len(profiles) == 0 {
		// A blank selector with no configured profile would read through
		// whatever DWS current profile happens to be and return empty results
		// without errors. Fail fast so callers surface the misconfiguration
		// instead of silently polling with an uncontrolled identity.
		return "", fmt.Errorf("dingtalkdws: no DWS profile available to serve a blank source profile")
	}
	return "", nil
}

// writeProfile resolves an outbound route from source.profile only. The
// message profile is evidence about where the triggering message came from,
// never a fallback destination for a send/reply/reaction.
func (a *Adapter) writeProfile(ctx context.Context, source platformapi.Source, original Message) (string, error) {
	sourceTag, err := a.CanonicalProfileTag(ctx, source.Profile)
	if err != nil {
		return "", err
	}
	if messageProfile := strings.TrimSpace(original.Profile); messageProfile != "" {
		messageTag, canonicalErr := a.CanonicalProfileTag(ctx, messageProfile)
		if canonicalErr != nil {
			return "", canonicalErr
		}
		if messageTag != sourceTag {
			return "", fmt.Errorf("DWS source profile %q does not match message profile %q", sourceTag, messageTag)
		}
	}
	if profile := strings.TrimSpace(source.Profile); profile != "" {
		return a.canonicalProfileSelector(ctx, profile)
	}
	if !a.DiscoverProfiles && len(a.Profiles) > 0 {
		return "", fmt.Errorf("blank DWS source profile is ambiguous when discover_profiles is false and profiles are configured")
	}
	if a.singleProfile || a.profile != "" {
		if tag := a.sourceTagForProfile(a.profile); tag != "" {
			return "", fmt.Errorf("blank DWS source profile cannot route to secondary profile %q", tag)
		}
		return singleProfileSelector(a.profile)
	}
	profiles, err := a.configuredProfiles(ctx)
	if err != nil {
		return "", err
	}
	if len(profiles) > 0 && profiles[0] != "" {
		return singleProfileSelector(profiles[0])
	}
	return "", nil
}

// ResolveWriteProfile returns the exact canonical DWS selector that a
// subsequent write must use. Callers that persist outbound intent use this
// before invoking DWS so crash recovery retains the sending identity.
func (a *Adapter) ResolveWriteProfile(ctx context.Context, source platformapi.Source, original Message) (string, error) {
	return a.writeProfile(ctx, source, original)
}

// messageProfile resolves media access from message.profile only. A blank
// profile remains valid for the legacy/discovered primary, but never in the
// explicit profiles-only mode where no implicit primary exists.
func (a *Adapter) messageProfile(ctx context.Context, message Message) (string, error) {
	if profile := strings.TrimSpace(message.Profile); profile != "" {
		return a.canonicalProfileSelector(ctx, profile)
	}
	if !a.DiscoverProfiles && len(a.Profiles) > 0 {
		return "", fmt.Errorf("blank DWS message profile is ambiguous when discover_profiles is false and profiles are configured")
	}
	if a.singleProfile || a.profile != "" {
		if tag := a.sourceTagForProfile(a.profile); tag != "" {
			return "", fmt.Errorf("blank DWS message profile cannot route to secondary profile %q", tag)
		}
		return singleProfileSelector(a.profile)
	}
	profiles, err := a.configuredProfiles(ctx)
	if err != nil {
		return "", err
	}
	if len(profiles) > 0 && profiles[0] != "" {
		return singleProfileSelector(profiles[0])
	}
	return "", nil
}

// AllowsBlankProfileSource reports whether a blank source.profile has stable
// primary semantics. Explicit profiles with discovery disabled intentionally
// have no implicit primary.
func (a *Adapter) AllowsBlankProfileSource() bool {
	return a.DiscoverProfiles || len(a.Profiles) == 0
}

func singleProfileSelector(profile string) (string, error) {
	profile = strings.TrimSpace(profile)
	if strings.Contains(profile, ",") {
		return "", fmt.Errorf("DWS profile selector must identify exactly one profile")
	}
	return profile, nil
}

func (a *Adapter) sourceTagForProfile(profile string) string {
	return a.CachedProfileTag(profile)
}

// CachedProfileTag resolves identity-cache keys using only previously discovered
// organization bindings. It never calls DWS. Unknown/ambiguous selectors and
// explicit-only configurations cannot acquire the primary account's identity.
func (a *Adapter) CachedProfileTag(profile string) string {
	profile = strings.TrimSpace(profile)
	if profile == "" || !a.DiscoverProfiles || a.profileCache == nil {
		return profile
	}
	a.profileCache.mu.Lock()
	defer a.profileCache.mu.Unlock()
	if _, ambiguous := a.profileCache.ambiguous[profile]; ambiguous {
		return profile
	}
	if canonical := a.profileCache.aliases[profile]; canonical != "" {
		profile = canonical
	}
	if a.profileCache.primary != "" && profile == a.profileCache.primary {
		// Keep the primary profile's legacy subscription IDs and cursors while
		// DWS commands still use the explicit primary selector internally.
		return ""
	}
	return profile
}

func tagMessages(messages []Message, profile string) []Message {
	for i := range messages {
		messages[i].Profile = profile
	}
	return messages
}

func tagConversations(conversations []ActiveConversation, profile string) []ActiveConversation {
	for i := range conversations {
		conversations[i].Source.Profile = profile
		conversations[i].LastMessage.Profile = profile
	}
	return conversations
}

func fanOutProfiles[T any](
	ctx context.Context,
	adapter *Adapter,
	operation string,
	limit int,
	fetch func(*Adapter) ([]T, error),
	tag func(T, string) T,
	key func(T, string) string,
) ([]T, error) {
	profiles, err := adapter.configuredProfiles(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]T, 0)
	failures := make([]error, 0)
	succeeded := 0
	seen := make(map[string]struct{})
	for _, profile := range profiles {
		profileItems, profileErr := fetch(adapter.withProfile(profile))
		if profileErr != nil {
			failures = append(failures, fmt.Errorf("profile %q: %w", profile, profileErr))
			slog.Warn("dws profile query failed", "operation", operation, "profile", profile, "error", profileErr)
			continue
		}
		succeeded++
		sourceProfile := adapter.sourceTagForProfile(profile)
		for _, item := range profileItems {
			item = tag(item, sourceProfile)
			itemKey := key(item, sourceProfile)
			if _, ok := seen[itemKey]; ok {
				continue
			}
			seen[itemKey] = struct{}{}
			items = append(items, item)
		}
	}
	if succeeded == 0 && len(failures) > 0 {
		return nil, errors.Join(failures...)
	}
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}

// SelfInfo 当前登录用户的基本信息。
type SelfInfo = platformapi.SelfInfo

// GetSelf 调用 dws contact user get-self 获取当前登录用户信息。
// DWS 返回格式: {"result": [{"orgEmployeeModel": {"orgUserName": "庄潮丰", "userId": "340282"}}]}
// 注意: get-self 不返回花名(nick)，需额外调用 aisearch search 补全。
//
// Fallback: 当 get-self 接口不可用（业务错误或服务端问题）时，
// 改调 dws chat message list-unread-conversations 验证登录态。
// 在未读单聊中有界采集双向消息，以唯一共同参与者补全身份。
// 证据不足时返回 (nil, nil)——认证 OK 但无身份。调用方应:
//   - 标记 self_degraded(认证 OK 但身份未知)
//   - 不用 nil 覆盖缓存(保留已有 override 数据)
//   - 用缓存或让用户走 /api/self/override 补全
func (a *Adapter) GetSelf(ctx context.Context) (*SelfInfo, error) {
	contactCtx, contactCancel := context.WithTimeout(ctx, a.searchResolveTimeout())
	info, contactErr := a.getSelfFromContact(contactCtx)
	contactCancel()
	if contactErr == nil && info.HasIdentity() {
		return info, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	callCtx, cancel := context.WithTimeout(ctx, a.searchResolveTimeout())
	out, fallbackErr := a.run(callCtx, "chat", "message", "list-unread-conversations", "--format", "json")
	cancel()
	if fallbackErr == nil && selfFromUnreadConversations(out) {
		return a.recoverSelfFromUnread(ctx, out), nil
	}
	if contactErr != nil {
		return nil, contactErr
	}
	return nil, fmt.Errorf("DWS returned no usable account identity")
}

func (a *Adapter) getSelfFromContact(ctx context.Context) (*SelfInfo, error) {
	out, err := a.run(ctx, "contact", "user", "get-self", "--format", "json")
	if err != nil {
		return nil, err
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return nil, err
	}
	// result 是数组 [{orgEmployeeModel: {...}}]
	info := &SelfInfo{Source: "dws"}
	if arr, ok := root["result"].([]any); ok && len(arr) > 0 {
		if item, ok := arr[0].(map[string]any); ok {
			if model, ok := item["orgEmployeeModel"].(map[string]any); ok {
				info.Name = firstString(model, "orgUserName", "name", "nick")
				info.Nick = firstString(model, "nick", "orgUserName", "name")
				info.UserID = firstString(model, "userId", "userid", "jobNumber", "user_id")
				info.OpenID = firstString(model, "openId", "open_id", "openDingTalkId")
			}
		}
	} else if result, ok := root["result"].(map[string]any); ok {
		info.Name = firstString(result, "nick", "name")
		info.Nick = firstString(result, "nick", "name")
		info.UserID = firstString(result, "userid", "userId", "user_id")
		info.OpenID = firstString(result, "openId", "open_id", "openDingTalkId")
	}

	// get-self 不返回花名和 openDingTalkId，用 contact user search 按工号补全。
	if info.ComparableUserID() != "" && (info.Nick == "" || info.Nick == info.Name || info.OpenID == "") {
		sup := a.supplementSelfInfo(ctx, info.UserID)
		if sup.Nick != "" && sup.Nick != info.Name {
			info.Nick = sup.Nick
		}
		if sup.OpenID != "" && info.OpenID == "" {
			info.OpenID = sup.OpenID
		}
	}
	return info, nil
}

// GetSelfProfiles resolves the current account identity independently for each
// enabled DWS profile. Returned keys use the same source tags as messages:
// primary is blank for compatibility and secondary profiles use their selector.
func (a *Adapter) GetSelfProfiles(ctx context.Context) (map[string]*SelfInfo, error) {
	return a.ResolveSelfProfiles(ctx, nil)
}

// ResolveSelfProfiles reuses identities already bound to the same profile.
// Call GetSelfProfiles without a cache for an explicit account refresh.
func (a *Adapter) ResolveSelfProfiles(ctx context.Context, cached map[string]*SelfInfo) (map[string]*SelfInfo, error) {
	profiles, err := a.configuredProfiles(ctx)
	if err != nil {
		return nil, err
	}
	infos := make(map[string]*SelfInfo, len(profiles))
	var failures []error
	succeeded := 0
	for _, profile := range profiles {
		tag := a.sourceTagForProfile(profile)
		if info := cached[tag]; info.HasIdentity() {
			copy := *info
			infos[tag] = &copy
			succeeded++
			continue
		}
		info, getErr := a.withProfile(profile).GetSelf(ctx)
		if getErr != nil {
			failures = append(failures, fmt.Errorf("profile %q: %w", profile, getErr))
			slog.Warn("dws profile self detection failed", "profile", profile, "error", getErr)
			continue
		}
		succeeded++
		if info.HasIdentity() {
			infos[tag] = info
		}
	}
	if succeeded == 0 && len(failures) > 0 {
		return nil, errors.Join(failures...)
	}
	return infos, nil
}

// GetSelfProfile resolves the current account identity for exactly one stable
// bridge profile tag without changing DWS' global current profile.
func (a *Adapter) GetSelfProfile(ctx context.Context, profileTag string) (*SelfInfo, error) {
	profile, err := a.sourceProfile(ctx, platformapi.Source{Profile: strings.TrimSpace(profileTag)}, Message{})
	if err != nil {
		return nil, err
	}
	return a.withProfile(profile).GetSelf(ctx)
}

// selfFromUnreadConversations 检查 list-unread-conversations 输出是否表示认证 OK。
// 该接口不返回用户身份字段，仅用于 get-self 失败时的 fallback 验证。
func selfFromUnreadConversations(out []byte) bool {
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return false
	}
	if !successTrue(root["success"]) {
		return false
	}
	result, ok := root["result"].(map[string]any)
	if !ok {
		return false
	}
	// conversations 必须是非 null 数组才算认证 OK。空数组 [] 也算 OK
	// (用户认证成功但无未读会话);只排除 null(DWS 未拉取/出错)。
	arr, ok := result["conversations"].([]any)
	return ok && arr != nil
}

func successTrue(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(t, "true")
	default:
		return false
	}
}

type selfSupplement struct {
	Nick   string
	OpenID string
}

// supplementSelfInfo 通过 contact user search 按工号查询补全花名和 openDingTalkId。
func (a *Adapter) supplementSelfInfo(ctx context.Context, userID string) selfSupplement {
	out, err := a.run(ctx, "contact", "user", "search", "--query", userID, "--format", "json")
	if err != nil {
		return selfSupplement{}
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return selfSupplement{}
	}
	for _, item := range asSlice(root["result"]) {
		mm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if firstString(mm, "userId", "user_id") != userID {
			continue
		}
		var s selfSupplement
		s.OpenID = firstString(mm, "openDingTalkId", "openDingTalkID", "open_dingtalk_id")
		s.Nick = firstString(mm, "flowerName", "nick")
		return s
	}
	return selfSupplement{}
}

func (a *Adapter) Poll(ctx context.Context, source platformapi.Source, start, end time.Time, limit int) ([]Message, error) {
	if limit <= 0 {
		limit = 50
	}
	profile, err := a.sourceProfile(ctx, source, Message{})
	if err != nil {
		return nil, fmt.Errorf("resolve DWS profile for poll: %w", err)
	}
	worker := a.withProfile(profile)
	var messages []Message
	err = nil
	switch source.Type {
	case "user":
		messages, err = worker.pollUser(ctx, source, start, end, limit)
	case "group":
		messages, err = worker.pollGroup(ctx, source, start, end, limit)
	default:
		return nil, fmt.Errorf("unsupported source type %q", source.Type)
	}
	if err == nil && len(messages) == 0 {
		a.warnBlankProfilePoll(source, profile)
	}
	return tagMessages(messages, a.sourceTagForProfile(profile)), err
}

// warnBlankProfilePoll flags empty poll results that were read through a blank
// DWS selector. A blank selector is legitimate in single-profile modes, but it
// also hides login or profile-state problems: DWS returns empty results without
// errors when the identity cannot see the conversation. The warning is
// throttled per source so idle subscriptions do not spam the log.
func (a *Adapter) warnBlankProfilePoll(source platformapi.Source, profile string) {
	if strings.TrimSpace(profile) != "" || a.singleProfile {
		return
	}
	state := a.blankPollWarn
	if state == nil {
		return
	}
	now := time.Now
	if state.nowFunc != nil {
		now = state.nowFunc
	}
	key := strings.TrimSpace(source.Type) + "|" + strings.TrimSpace(source.Target) + "|" + strings.TrimSpace(source.TargetOpenID)
	state.mu.Lock()
	if state.lastAt == nil {
		state.lastAt = make(map[string]time.Time)
	}
	current := now()
	if last, ok := state.lastAt[key]; ok && current.Sub(last) < state.minGap {
		state.mu.Unlock()
		return
	}
	state.lastAt[key] = current
	state.mu.Unlock()
	slog.Warn("poll returned no messages while bound to a blank DWS profile selector; this may be a quiet window or a DWS login/profile problem",
		"source_type", source.Type,
		"target", strings.TrimSpace(source.Target),
		"has_target_open_id", strings.TrimSpace(source.TargetOpenID) != "",
		"source_profile_bound", strings.TrimSpace(source.Profile) != "",
		"discover_profiles", a.DiscoverProfiles,
		"configured_profiles", len(a.Profiles),
	)
}

func (a *Adapter) History(ctx context.Context, source platformapi.Source, start, end time.Time, limit int) ([]Message, error) {
	if limit <= 0 {
		limit = 50
	}
	profile, err := a.sourceProfile(ctx, source, Message{})
	if err != nil {
		return nil, fmt.Errorf("resolve DWS profile for history: %w", err)
	}
	worker := a.withProfile(profile)
	var messages []Message
	err = nil
	switch source.Type {
	case "user":
		messages, err = worker.historyUser(ctx, source, start, end, limit)
	case "group":
		messages, err = worker.historyGroup(ctx, source, start, end, limit)
	default:
		return nil, fmt.Errorf("unsupported source type %q", source.Type)
	}
	return tagMessages(messages, a.sourceTagForProfile(profile)), err
}

// ProfileTags returns the stable source tags used by bridge routing. It does
// not expose or copy DWS tokens. In multi-profile mode the primary tag remains
// empty even though commands are internally pinned to its corpId.
func (a *Adapter) ProfileTags(ctx context.Context) ([]string, error) {
	profiles, err := a.configuredProfiles(ctx)
	if err != nil {
		return nil, err
	}
	return a.profileTags(profiles), nil
}

// ActiveProfileTags returns only profiles confirmed active by DWS discovery.
// Callers use this narrower set for routing repairs where configured or stale
// selectors are not sufficient evidence that an organization is accessible.
func (a *Adapter) ActiveProfileTags(ctx context.Context) ([]string, error) {
	if !a.DiscoverProfiles {
		return nil, fmt.Errorf("DWS active profile discovery is disabled")
	}
	profiles, err := a.discoverProfiles(ctx)
	if err != nil {
		return nil, err
	}
	return a.profileTags(profiles), nil
}

func (a *Adapter) profileTags(profiles []string) []string {
	tags := make([]string, 0, len(profiles))
	seen := make(map[string]struct{}, len(profiles))
	for _, profile := range profiles {
		tag := a.sourceTagForProfile(profile)
		if _, ok := seen[tag]; ok {
			continue
		}
		seen[tag] = struct{}{}
		tags = append(tags, tag)
	}
	return tags
}

// ListAllProfile incrementally lists messages for every conversation visible
// to exactly one DWS profile. Callers route and persist the returned messages
// locally; this method only performs profile-pinned reads.
func (a *Adapter) ListAllProfile(ctx context.Context, profileTag string, start, end time.Time, limit int) ([]ConversationMessages, error) {
	if limit <= 0 {
		limit = 50
	}
	profile, err := a.sourceProfile(ctx, platformapi.Source{Profile: strings.TrimSpace(profileTag)}, Message{})
	if err != nil {
		return nil, fmt.Errorf("resolve DWS profile for list-all: %w", err)
	}
	worker := a.withProfile(profile)
	conversations, err := worker.listAll(ctx, start, end, limit)
	if err != nil {
		return nil, err
	}
	tag := a.sourceTagForProfile(profile)
	for i := range conversations {
		conversations[i].Profile = tag
		conversations[i].Messages = tagMessages(conversations[i].Messages, tag)
	}
	return conversations, nil
}

// ListMentionsProfile lists messages that mention the current user for exactly
// one DWS profile. It is intentionally separate from ListAllProfile so bridge
// can run mention discovery at a lower cadence than unread polling.
func (a *Adapter) ListMentionsProfile(ctx context.Context, profileTag string, start, end time.Time, limit int) ([]ConversationMessages, error) {
	if limit <= 0 {
		limit = 50
	}
	profile, err := a.sourceProfile(ctx, platformapi.Source{Profile: strings.TrimSpace(profileTag)}, Message{})
	if err != nil {
		return nil, fmt.Errorf("resolve DWS profile for list-mentions: %w", err)
	}
	worker := a.withProfile(profile)
	conversations, err := worker.listConversationMessages(ctx, "list-mentions", start, end, limit)
	if err != nil {
		return nil, err
	}
	tag := a.sourceTagForProfile(profile)
	for i := range conversations {
		conversations[i].Profile = tag
		conversations[i].Messages = tagMessages(conversations[i].Messages, tag)
	}
	return conversations, nil
}

// UnreadConversationsProfile returns unread conversations for exactly one DWS
// profile. The public aggregate method remains available for search/UI callers;
// bridge uses this scoped form to isolate backoff and routing by profile.
func (a *Adapter) UnreadConversationsProfile(ctx context.Context, profileTag string, limit int, excludeMuted bool) ([]ActiveConversation, error) {
	profile, err := a.sourceProfile(ctx, platformapi.Source{Profile: strings.TrimSpace(profileTag)}, Message{})
	if err != nil {
		return nil, fmt.Errorf("resolve DWS profile for unread conversations: %w", err)
	}
	items, err := a.withProfile(profile).unreadConversationsSingle(ctx, limit, excludeMuted)
	if err != nil {
		return nil, err
	}
	return tagConversations(items, a.sourceTagForProfile(profile)), nil
}

func (a *Adapter) listAll(ctx context.Context, start, end time.Time, limit int) ([]ConversationMessages, error) {
	return a.listConversationMessages(ctx, "list-all", start, end, limit)
}

func (a *Adapter) listConversationMessages(ctx context.Context, command string, start, end time.Time, limit int) ([]ConversationMessages, error) {
	byConversation := make(map[string]*ConversationMessages)
	order := make([]string, 0)
	cursor := ""
	for page := 0; page < 20; page++ {
		args := []string{
			"chat", "message", command,
			"--start", start.Format(time.RFC3339),
			"--end", end.Format(time.RFC3339),
			"--limit", strconv.Itoa(limit),
			"--format", "json",
		}
		if cursor != "" {
			args = append(args, "--cursor", cursor)
		}
		out, err := a.run(ctx, args...)
		if err != nil {
			return nil, err
		}
		var root map[string]any
		if err := json.Unmarshal(out, &root); err != nil {
			return nil, fmt.Errorf("decode DWS %s response: %w", command, err)
		}
		if success, ok := firstBool(root, "success"); ok && !success {
			code := firstString(root, "errorCode", "error_code", "code")
			message := firstString(root, "errorMessage", "errorMsg", "error_message", "message")
			return nil, fmt.Errorf("dws %s returned %s: %s", command, code, message)
		}
		for _, item := range asSlice(path(root, "result", "conversationMessagesList")) {
			mm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			conversationID := firstString(mm, "openConversationId", "open_conversation_id", "conversationId", "conversation_id")
			if conversationID == "" {
				continue
			}
			conversation := byConversation[conversationID]
			if conversation == nil {
				singleChat, _ := firstBool(mm, "singleChat", "single_chat", "isSingleChat", "is_single_chat")
				conversation = &ConversationMessages{
					ConversationID: conversationID,
					Title:          firstString(mm, "title", "name", "conversationTitle", "conversation_title"),
					SingleChat:     singleChat,
				}
				byConversation[conversationID] = conversation
				order = append(order, conversationID)
			}
			for _, raw := range asSlice(mm["messages"]) {
				msg := normalizeMessage(raw)
				if msg.ID == "" && msg.Content == "" {
					continue
				}
				if msg.ConversationID == "" {
					msg.ConversationID = conversationID
				}
				conversation.Messages = append(conversation.Messages, msg)
			}
		}
		result, _ := root["result"].(map[string]any)
		hasMore, _ := firstBool(result, "hasMore", "has_more")
		next := firstString(result, "nextCursor", "next_cursor", "cursor")
		if !hasMore {
			hasMore, _ = firstBool(root, "hasMore", "has_more")
		}
		if next == "" {
			next = firstString(root, "nextCursor", "next_cursor", "cursor")
		}
		if !hasMore {
			break
		}
		if next == "" || next == cursor {
			return nil, fmt.Errorf("dws %s pagination did not advance", command)
		}
		if page == 19 {
			return nil, fmt.Errorf("dws %s pagination exceeded 20 pages: %w", command, ErrPaginationLimit)
		}
		cursor = next
	}

	conversations := make([]ConversationMessages, 0, len(order))
	for _, conversationID := range order {
		conversation := byConversation[conversationID]
		conversation.Messages = dedup(conversation.Messages)
		sort.SliceStable(conversation.Messages, func(i, j int) bool {
			if conversation.Messages[i].CreateTimeUnixMilli == conversation.Messages[j].CreateTimeUnixMilli {
				return conversation.Messages[i].ID < conversation.Messages[j].ID
			}
			return conversation.Messages[i].CreateTimeUnixMilli < conversation.Messages[j].CreateTimeUnixMilli
		})
		conversations = append(conversations, *conversation)
	}
	return conversations, nil
}

func (a *Adapter) Send(ctx context.Context, source platformapi.Source, original Message, text string, atOpenIDs []string, aiTag bool) error {
	_, err := a.SendTracked(ctx, source, original, text, atOpenIDs, aiTag, "")
	return err
}

func (a *Adapter) SendTracked(ctx context.Context, source platformapi.Source, original Message, text string, atOpenIDs []string, aiTag bool, deliveryUUID string) (SendReceipt, error) {
	profile, err := a.writeProfile(ctx, source, original)
	if err != nil {
		return SendReceipt{}, fmt.Errorf("resolve DWS profile for send: %w", err)
	}
	worker := a.withProfile(profile)
	text = strings.TrimSpace(text)
	if text == "" {
		return SendReceipt{}, fmt.Errorf("empty reply text")
	}
	var args []string
	if source.Type == "user" {
		openID := original.SenderOpenID
		if openID == "" || original.IsSelf {
			openID = source.TargetOpenID
		}
		if openID == "" {
			return SendReceipt{}, fmt.Errorf("missing open_dingtalk_id for direct reply")
		}
		args = []string{"chat", "message", "send", "--open-dingtalk-id", openID, "--title", "回复", "--text", text}
	} else {
		groupID := source.Target
		if groupID == "" {
			return SendReceipt{}, fmt.Errorf("missing group conversation id for group reply")
		}
		args = []string{"chat", "message", "send", "--group", groupID, "--title", "回复", "--text", text}
		if len(atOpenIDs) > 0 {
			args = append(args, "--at-open-dingtalk-ids", strings.Join(atOpenIDs, ","))
		}
	}
	if !aiTag {
		args = append(args, "--ai-tag=false")
	}
	if strings.TrimSpace(deliveryUUID) != "" {
		args = append(args, "--uuid", strings.TrimSpace(deliveryUUID))
	}
	args = append(args, "--format", "json")
	hasUUID := strings.TrimSpace(deliveryUUID) != ""
	out, err := worker.runSendCommand(ctx, hasUUID && a.SendIdempotentReplay, "chat message send", args...)
	if err != nil {
		return SendReceipt{}, err
	}
	if rejectErr := outboundSendError(out); rejectErr != nil {
		return SendReceipt{}, fmt.Errorf("dingtalkdws: chat message send: %w", rejectErr)
	}
	conversationID := firstNonEmptyString(original.ConversationID, source.ConversationID)
	if source.Type == "group" {
		conversationID = firstNonEmptyString(conversationID, source.Target)
	}
	return sendReceiptFromJSON(out, deliveryUUID, conversationID, profile), nil
}

func (a *Adapter) SendAttachmentTracked(ctx context.Context, source platformapi.Source, original Message, mediaType, filePath, deliveryUUID string) (SendReceipt, error) {
	profile, err := a.writeProfile(ctx, source, original)
	if err != nil {
		return SendReceipt{}, fmt.Errorf("resolve DWS profile for attachment: %w", err)
	}
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	switch mediaType {
	case "file":
	default:
		return SendReceipt{}, fmt.Errorf("unsupported attachment media type %q", mediaType)
	}
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return SendReceipt{}, fmt.Errorf("empty attachment file path")
	}
	var args []string
	if source.Type == "user" {
		openID := original.SenderOpenID
		if openID == "" || original.IsSelf {
			openID = source.TargetOpenID
		}
		if openID == "" {
			return SendReceipt{}, fmt.Errorf("missing open_dingtalk_id for direct attachment")
		}
		args = []string{"chat", "message", "send", "--open-dingtalk-id", openID}
	} else {
		groupID := source.Target
		if groupID == "" {
			return SendReceipt{}, fmt.Errorf("missing group conversation id for attachment")
		}
		args = []string{"chat", "message", "send", "--group", groupID}
	}
	args = append(args, "--msg-type", mediaType, "--file-path", filePath)
	if strings.TrimSpace(deliveryUUID) != "" {
		args = append(args, "--uuid", strings.TrimSpace(deliveryUUID))
	}
	args = append(args, "--format", "json")
	hasUUID := strings.TrimSpace(deliveryUUID) != ""
	out, err := a.withProfile(profile).runSendCommand(ctx, hasUUID && a.SendIdempotentReplay, "chat attachment send", args...)
	if err != nil {
		return SendReceipt{}, err
	}
	if rejectErr := outboundSendError(out); rejectErr != nil {
		return SendReceipt{}, fmt.Errorf("dingtalkdws: attachment send: %w", rejectErr)
	}
	conversationID := firstNonEmptyString(original.ConversationID, source.ConversationID)
	if source.Type == "group" {
		conversationID = firstNonEmptyString(conversationID, source.Target)
	}
	return sendReceiptFromJSON(out, deliveryUUID, conversationID, profile), nil
}

func (a *Adapter) SendWithAITag(ctx context.Context, source platformapi.Source, original Message, text string, atOpenIDs []string, aiTag bool) error {
	return a.Send(ctx, source, original, text, atOpenIDs, aiTag)
}

func (a *Adapter) Reply(ctx context.Context, source platformapi.Source, original Message, text string) error {
	return a.ReplyWithAITag(ctx, source, original, text, true)
}

func (a *Adapter) ReplyWithAITag(ctx context.Context, source platformapi.Source, original Message, text string, aiTag bool) error {
	_, err := a.ReplyTracked(ctx, source, original, text, nil, aiTag, "")
	return err
}

func (a *Adapter) ReplyTracked(ctx context.Context, source platformapi.Source, original Message, text string, atOpenIDs []string, aiTag bool, deliveryUUID string) (SendReceipt, error) {
	profile, err := a.writeProfile(ctx, source, original)
	if err != nil {
		return SendReceipt{}, fmt.Errorf("resolve DWS profile for reply: %w", err)
	}
	worker := a.withProfile(profile)
	text = strings.TrimSpace(text)
	if text == "" {
		return SendReceipt{}, fmt.Errorf("empty reply text")
	}
	conversationID := firstNonEmptyString(original.ConversationID, source.ConversationID, source.Target)
	if source.Type == "group" {
		// A group subscription has one fixed outbound destination. The quoted
		// message supplies the reference IDs, not a replacement destination.
		conversationID = firstNonEmptyString(source.Target, source.ConversationID, original.ConversationID)
	}
	commandConversationID := conversationID
	if commandConversationID == "" {
		return SendReceipt{}, fmt.Errorf("missing conversation id for quoted reply")
	}
	if original.OpenMessageID == "" {
		return SendReceipt{}, fmt.Errorf("missing reference message id for quoted reply")
	}
	if original.SenderOpenID == "" {
		return SendReceipt{}, fmt.Errorf("missing reference sender open id for quoted reply")
	}
	args := []string{
		"chat", "message", "reply",
		"--conversation-id", commandConversationID,
		"--ref-msg-id", original.OpenMessageID,
		"--ref-sender", original.SenderOpenID,
		"--text", text,
		"--format", "json",
	}
	// Prepare supplies native mention tokens for both send and reply. DWS reply
	// also fills missing tokens for callers of the legacy direct adapter method.
	if source.Type == "group" && len(atOpenIDs) > 0 {
		args = append(args, "--at-open-dingtalk-ids", strings.Join(atOpenIDs, ","))
	}
	if !aiTag {
		args = append(args, "--ai-tag=false")
	}
	if strings.TrimSpace(deliveryUUID) != "" {
		args = append(args, "--uuid", strings.TrimSpace(deliveryUUID))
	}
	hasUUID := strings.TrimSpace(deliveryUUID) != ""
	out, err := worker.runSendCommand(ctx, hasUUID && a.SendIdempotentReplay, "chat message reply", args...)
	if err != nil {
		return SendReceipt{}, err
	}
	if rejectErr := outboundSendError(out); rejectErr != nil {
		return SendReceipt{}, fmt.Errorf("dingtalkdws: chat message reply: %w", rejectErr)
	}
	return sendReceiptFromJSON(out, deliveryUUID, conversationID, profile), nil
}

func (a *Adapter) Recall(ctx context.Context, profile, conversationID, messageID string) error {
	conversationID = strings.TrimSpace(conversationID)
	messageID = strings.TrimSpace(messageID)
	if conversationID == "" || messageID == "" {
		return &recallRejectedError{message: "conversation id and message id are required for recall"}
	}
	worker := a.withProfile(strings.TrimSpace(profile))
	_, err := worker.runWriteCommand(ctx, "chat", "message", "recall", "--conversation-id", conversationID, "--msg-id", messageID, "--format", "json")
	return normalizeRecallError(err)
}

// QuerySendStatus queries the DWS server-side send receipt for an openTaskId via
// `chat +messages-query-send-status`. It is read-only, so it uses run (no
// write-rate-limit retry). The returned SendStatusResult.SendStatus of "SUCCESS"
// means the DingTalk server accepted the message (delivery boundary), not that the
// recipient read it. Any failure (unknown task, unsupported command, timeout,
// transport error) is returned as an error so the caller can degrade or fall back
// to echo reconciliation.
func (a *Adapter) QuerySendStatus(ctx context.Context, profile, openTaskID string) (SendStatusResult, error) {
	openTaskID = strings.TrimSpace(openTaskID)
	if openTaskID == "" {
		return SendStatusResult{}, fmt.Errorf("missing open task id for send status query")
	}
	worker := a.withProfile(strings.TrimSpace(profile))
	out, err := worker.run(ctx, "chat", "+messages-query-send-status", "--open-task-id", openTaskID, "--format", "json")
	if err != nil {
		return SendStatusResult{}, fmt.Errorf("dingtalkdws: query send status: %w", err)
	}
	return parseSendStatus(out)
}

func parseSendStatus(data []byte) (SendStatusResult, error) {
	var payload struct {
		Result  SendStatusResult `json:"result"`
		Success bool             `json:"success"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return SendStatusResult{}, fmt.Errorf("dingtalkdws: parse send status: %w", err)
	}
	return payload.Result, nil
}

func sendReceiptFromJSON(data []byte, deliveryUUID, conversationID, profile string) SendReceipt {
	var payload any
	_ = json.Unmarshal(data, &payload)
	// chat message send returns openTaskId. openMessageId is a different id and
	// is copied only when this payload actually contains it. taskId is a task
	// handle, never a message id.
	return SendReceipt{
		OpenTaskID:         recursiveString(payload, "openTaskId", "open_task_id", "taskId"),
		OpenMessageID:      recursiveString(payload, "openMessageId", "open_message_id"),
		OpenConversationID: recursiveString(payload, "openConversationId", "open_conversation_id"),
		UUID:               strings.TrimSpace(deliveryUUID),
		ConversationID:     strings.TrimSpace(conversationID),
		Profile:            strings.TrimSpace(profile),
	}
}

// SendRejectedError reports an outbound dws write whose CLI process exited 0
// while the JSON payload itself carries an explicit business failure. Exit
// code 0 alone is never proof of delivery; callers must treat this error as a
// definite send failure rather than an unknown result.
type SendRejectedError struct {
	Reason string
}

func (e *SendRejectedError) Error() string {
	if strings.TrimSpace(e.Reason) == "" {
		return "DWS send was rejected"
	}
	return "DWS send was rejected: " + e.Reason
}

// outboundSendError detects exit-0 business failures in a send payload. Only
// explicit failure markers count as rejection; empty or non-JSON output stays
// nil so delivery certainty is left to the history reconciliation window
// instead of being guessed here.
func outboundSendError(out []byte) error {
	trimmed := bytes.TrimSpace(out)
	if len(trimmed) == 0 {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(trimmed, &root); err != nil {
		return nil
	}
	if v, ok := root["success"]; ok {
		if successTrue(v) {
			return nil
		}
		return &SendRejectedError{Reason: sendRejectionReason(root)}
	}
	if reason := firstString(root, "errorMsg", "errMsg", "errorMessage", "error_message"); reason != "" {
		return &SendRejectedError{Reason: reason}
	}
	if errValue, ok := root["error"]; ok && errValue != nil {
		switch typed := errValue.(type) {
		case string:
			if strings.TrimSpace(typed) != "" {
				return &SendRejectedError{Reason: typed}
			}
		case map[string]any:
			return &SendRejectedError{Reason: sendRejectionReason(typed)}
		}
	}
	if code := firstString(root, "errorCode", "error_code"); code != "" {
		return &SendRejectedError{Reason: "error code " + code}
	}
	return nil
}

func sendRejectionReason(root map[string]any) string {
	if reason := firstString(root, "errorMsg", "errMsg", "errorMessage", "error_message", "message", "msg"); reason != "" {
		return reason
	}
	if nested, ok := root["error"].(map[string]any); ok {
		if reason := firstString(nested, "message", "msg", "errorMsg", "code"); reason != "" {
			return reason
		}
	}
	if code := firstString(root, "errorCode", "error_code", "code"); code != "" {
		return "error code " + code
	}
	return ""
}

func recursiveString(value any, keys ...string) string {
	switch typed := value.(type) {
	case map[string]any:
		if found := firstString(typed, keys...); found != "" {
			return found
		}
		for _, child := range typed {
			if found := recursiveString(child, keys...); found != "" {
				return found
			}
		}
	case []any:
		for _, child := range typed {
			if found := recursiveString(child, keys...); found != "" {
				return found
			}
		}
	}
	return ""
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

const (
	defaultWriteRetryDelay  = 30 * time.Second
	dwsRateLimitErrorMarker = "RATE_LIMIT_ERROR"
)

func (a *Adapter) runWriteCommand(ctx context.Context, args ...string) ([]byte, error) {
	out, err := a.run(ctx, args...)
	if err == nil || !strings.Contains(strings.ToUpper(err.Error()), dwsRateLimitErrorMarker) {
		return out, err
	}
	delay := a.writeRetryDelay
	if delay <= 0 {
		delay = defaultWriteRetryDelay
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
	}
	return a.run(ctx, args...)
}

func (a *Adapter) AddEmoji(ctx context.Context, source platformapi.Source, original Message, emoji string) error {
	return a.emoji(ctx, source, original, emoji, "add-emoji")
}

func (a *Adapter) RemoveEmoji(ctx context.Context, source platformapi.Source, original Message, emoji string) error {
	return a.emoji(ctx, source, original, emoji, "remove-emoji")
}

const (
	defaultTextEmotionName       = "文字评论"
	maxTextEmotionRunes          = 9
	defaultTextEmotionRetryDelay = 20 * time.Second
)

// AddTextEmotion adds DingTalk's inline text-emotion chip to the original
// message. Text emotions are created first; the returned emotion/background
// identifiers must then be attached to the source message.
func (a *Adapter) AddTextEmotion(ctx context.Context, source platformapi.Source, original Message, text string) error {
	profile, err := a.writeProfile(ctx, source, original)
	if err != nil {
		return fmt.Errorf("resolve DWS profile for text emotion: %w", err)
	}
	worker := a.withProfile(profile)
	text = compactTextEmotion(text)
	if text == "" {
		return fmt.Errorf("empty text emotion")
	}
	conversationID := source.Target
	if source.Type == "user" && original.ConversationID != "" {
		conversationID = original.ConversationID
	}
	if conversationID == "" {
		return fmt.Errorf("missing conversation id for text emotion")
	}
	if original.OpenMessageID == "" {
		return fmt.Errorf("missing message id for text emotion")
	}

	created, err := worker.runTextEmotionCommand(ctx,
		"chat", "message", "create-text-emotion",
		"--emotion-name", defaultTextEmotionName,
		"--text", text,
		"--format", "json",
	)
	if err != nil {
		return fmt.Errorf("create text emotion: %w", err)
	}
	emotionID, backgroundID, err := parseCreatedTextEmotion(created)
	if err != nil {
		return err
	}
	_, err = worker.runTextEmotionCommand(ctx,
		"chat", "message", "add-text-emotion",
		"--conversation-id", conversationID,
		"--msg-id", original.OpenMessageID,
		"--emotion-id", emotionID,
		"--emotion-name", defaultTextEmotionName,
		"--text", text,
		"--background-id", backgroundID,
		"--format", "json",
	)
	if err != nil {
		return fmt.Errorf("add text emotion: %w", err)
	}
	return nil
}

// compactTextEmotion keeps text-emotion chips inside the conservative limit
// verified against DingTalk's im/create_text_emotion endpoint. Prefer the last
// short clause when a longer agent response includes one.
func compactTextEmotion(text string) string {
	trimmed := strings.TrimSpace(text)
	text = strings.Join(strings.Fields(trimmed), " ")
	collapsedWhitespace := text != trimmed
	runes := []rune(text)
	if len(runes) <= maxTextEmotionRunes && !collapsedWhitespace {
		return text
	}
	for i := len(runes) - 2; i >= 0; i-- {
		if !strings.ContainsRune("，,、；;。.!！?？", runes[i]) {
			continue
		}
		candidate := strings.TrimSpace(string(runes[i+1:]))
		if candidateRunes := []rune(candidate); len(candidateRunes) > 0 && len(candidateRunes) <= maxTextEmotionRunes {
			return candidate
		}
	}
	if len(runes) <= maxTextEmotionRunes {
		return text
	}

	last := runes[len(runes)-1]
	if unicode.IsSymbol(last) {
		return string(runes[:maxTextEmotionRunes-1]) + string(last)
	}
	return string(runes[:maxTextEmotionRunes])
}

func (a *Adapter) runTextEmotionCommand(ctx context.Context, args ...string) ([]byte, error) {
	out, err := a.run(ctx, args...)
	if err == nil || !strings.Contains(strings.ToUpper(err.Error()), dwsRateLimitErrorMarker) {
		return out, err
	}
	delay := a.textEmotionRetryDelay
	if delay <= 0 {
		delay = defaultTextEmotionRetryDelay
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
	}
	return a.run(ctx, args...)
}

func parseCreatedTextEmotion(data []byte) (string, string, error) {
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return "", "", fmt.Errorf("decode DWS create-text-emotion response: %w", err)
	}
	if success, ok := firstBool(root, "success"); ok && !success {
		return "", "", fmt.Errorf("create text emotion returned %s: %s",
			firstString(root, "errorCode", "error_code", "code"),
			firstString(root, "errorMsg", "errorMessage", "error_message", "message"))
	}
	result, _ := path(root, "result").(map[string]any)
	emotionID := firstString(result, "emotionId", "emotion_id")
	backgroundID := firstString(result, "backgroundId", "background_id")
	if emotionID == "" || backgroundID == "" {
		return "", "", fmt.Errorf("create text emotion response missing emotionId or backgroundId")
	}
	return emotionID, backgroundID, nil
}

func (a *Adapter) emoji(ctx context.Context, source platformapi.Source, original Message, emoji, command string) error {
	profile, err := a.writeProfile(ctx, source, original)
	if err != nil {
		return fmt.Errorf("resolve DWS profile for emoji: %w", err)
	}
	worker := a.withProfile(profile)
	emoji = strings.TrimSpace(emoji)
	if emoji == "" {
		return fmt.Errorf("empty emoji")
	}
	if !IsDefaultEmojiName(emoji) {
		return fmt.Errorf("unsupported emoji %q; use one of the default DingTalk emoji names", emoji)
	}
	groupID := source.Target
	if source.Type == "user" && original.ConversationID != "" {
		groupID = original.ConversationID
	}
	if groupID == "" {
		return fmt.Errorf("missing group conversation id for emoji reaction")
	}
	if original.OpenMessageID == "" {
		return fmt.Errorf("missing message id for emoji reaction")
	}
	args := []string{
		"chat", "message", command,
		"--group", groupID,
		"--msg-id", original.OpenMessageID,
		"--emoji", emoji,
		"--format", "json",
	}
	_, err = worker.run(ctx, args...)
	return err
}

func (a *Adapter) SearchPeople(ctx context.Context, keyword string, limit int) ([]Contact, error) {
	if limit <= 0 {
		limit = 10
	}
	return fanOutProfiles(ctx, a, "search_people", limit,
		func(scoped *Adapter) ([]Contact, error) {
			return scoped.searchPeopleSingle(ctx, keyword, limit)
		},
		func(contact Contact, profile string) Contact {
			contact.Profile = profile
			return contact
		},
		func(contact Contact, profile string) string {
			return profile + "\x00" + contact.OpenDingTalkID + "\x00" + contact.UserID
		},
	)
}

func (a *Adapter) searchPeopleSingle(ctx context.Context, keyword string, limit int) ([]Contact, error) {
	keyword = sanitizeSearchQuery(keyword)
	if keyword == "" {
		return nil, nil
	}
	args := []string{"aisearch", "search", "--keyword", keyword, "--format", "json"}
	if isDigits(keyword) {
		args = append(args, "--dimension", "jobNumber")
	} else {
		args = append(args, "--dimension", "all")
	}
	out, err := a.run(ctx, args...)
	if err != nil {
		return nil, err
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 10
	}
	contacts := make([]Contact, 0, limit)
	for _, item := range asSlice(root["result"]) {
		mm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		meta, _ := mm["meta"].(map[string]any)
		contact := Contact{
			Name:           firstString(meta, "name", "author"),
			Nick:           firstString(mm, "title", "nick"),
			UserID:         firstString(mm, "userId", "user_id"),
			OpenDingTalkID: firstString(mm, "openDingTalkId", "openDingTalkID", "open_dingtalk_id"),
			Department:     firstString(meta, "department", "orgName", "position"),
		}
		if contact.Name == "" {
			contact.Name = firstString(mm, "author", "name")
		}
		if contact.Nick == "" {
			contact.Nick = firstString(meta, "nick")
		}
		if contact.UserID == "" && contact.OpenDingTalkID == "" {
			continue
		}
		contacts = append(contacts, contact)
		if len(contacts) >= limit {
			break
		}
	}
	// fallback: aisearch 搜不到 + 纯数字 keyword,当作 userId 用 list-direct +
	// conversation-info 反推对方身份。contact user get/search 接口当前坏掉,
	// 这条路径是唯一能从 userId 反查到姓名 + openDingTalkId 的方式。
	if len(contacts) == 0 && isDigits(keyword) {
		if c, ok := a.lookupContactByUserID(ctx, keyword); ok {
			contacts = append(contacts, c)
		}
	}
	return contacts, nil
}

// lookupContactByUserID 在 aisearch 搜不到时,把纯数字 keyword 当作 userId,
// 用 chat message list-direct 拉消息 + chat conversation-info 拿 title 反推对方身份。
// 返回 Contact{UserID: keyword, Name: title, OpenDingTalkID: peerOpenID}。
// edge case: 对方从没发过消息时反推不到 openDingTalkId,只返回 UserID+Name;
// list-direct 拉不到消息(对方不存在或 30 天内无对话)时整个 fallback 失败。
func (a *Adapter) lookupContactByUserID(ctx context.Context, userID string) (Contact, bool) {
	// list-direct 接受 "yyyy-MM-dd HH:mm:ss" 格式(非 ISO-8609);search-advanced 用 RFC3339。
	// 两种 DWS 子命令时间格式不同,这里是 list-direct 的要求。
	start := time.Now().AddDate(0, 0, -30).Format("2006-01-02 15:04:05")
	args := []string{
		"chat", "message", "list-direct",
		"--user", userID,
		"--time", start,
		"--forward=true",
		"--limit", "10",
		"--format", "json",
	}
	out, err := a.run(ctx, args...)
	if err != nil {
		return Contact{}, false
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return Contact{}, false
	}
	var msgs []Message
	for _, item := range asSlice(path(root, "result", "messages")) {
		m := normalizeMessage(item)
		if m.ID == "" && m.Content == "" {
			continue
		}
		msgs = append(msgs, m)
	}
	if len(msgs) == 0 {
		return Contact{}, false
	}
	cid := msgs[0].ConversationID
	// 用 conversation-info 拿对方姓名(title)
	title := ""
	if cid != "" {
		infoOut, err := a.run(ctx, "chat", "conversation-info", "--group", cid, "--format", "json")
		if err == nil {
			var infoRoot map[string]any
			if json.Unmarshal(infoOut, &infoRoot) == nil {
				if conv, ok := infoRoot["result"].(map[string]any); ok {
					if info, ok := conv["conversationInfo"].(map[string]any); ok {
						title = firstString(info, "title", "name")
					}
				}
			}
		}
	}
	// 找 sender == title 的消息,取其 openDingTalkId(对方身份)
	var peerOpenID string
	if title != "" {
		for _, m := range msgs {
			if m.Sender == title {
				peerOpenID = m.SenderOpenID
				break
			}
		}
	}
	c := Contact{UserID: userID, Name: title}
	if title == "" {
		// conversation-info 失败时用第一条消息的 sender 作 fallback name
		c.Name = msgs[0].Sender
	}
	c.OpenDingTalkID = peerOpenID
	return c, true
}

// LookupSelfByUserID 用户手动填自己工号,反推当前登录用户的 openDingTalkId + 姓名。
// 用于 GetSelf 接口失败时让用户自救:用户填自己工号 → cc-stand 从置顶/未读会话
// 找一个 singleChat=true 的会话(cid + title=对方姓名) → search-advanced 拉消息
// → 找 sender != title 的消息(当前用户发的) → 取 senderOpenDingTalkId 作 OpenID。
// userID 只用来填 SelfInfo.UserID(用户自己工号),不参与反推链路;填错工号不影响
// OpenID 反推,但 SelfInfo.UserID 会错(下游 classifySelfMessage 不读 UserID,无功能影响)。
// edge case: 用户没有任何置顶/未读单聊 → 反推失败返回 error;
// 用户在所有单聊里都没发过消息 → 反推失败返回 error;
// 同名场景(对方和当前用户同名,sender == title 误判)→ 反推到错的 openId,
// 用户应在 override 后核对 toast 显示的 name 是否正确,不对则重启 daemon 重新反推。
func (a *Adapter) LookupSelfByUserID(ctx context.Context, userID string) (SelfInfo, error) {
	chats, err := a.findSingleChats(ctx)
	if err != nil {
		return SelfInfo{}, err
	}
	// 遍历所有单聊,对每个会话尝试反推 sender != title 的 openId。
	// 某个会话里当前用户没发过消息时跳过,试下一个;全部都没发过才失败。
	var lastErr error
	for _, chat := range chats {
		name, openID, ok := a.lookupSelfInChat(ctx, chat.CID, chat.Title)
		if ok {
			return SelfInfo{
				UserID: userID,
				Name:   name,
				OpenID: openID,
			}, nil
		}
		// 记录最后一个错误,全部失败时返回
		lastErr = fmt.Errorf("cannot derive self openDingTalkId: user never sent messages in conversation with %q", chat.Title)
	}
	if lastErr != nil {
		return SelfInfo{}, lastErr
	}
	return SelfInfo{}, fmt.Errorf("no single-chat with messages from current user")
}

// LookupPrimarySelfByUserID pins the manual identity fallback to the stable
// primary organization. It must not inherit DWS' current profile, because that
// could persist a secondary organization's identity as the legacy primary.
func (a *Adapter) LookupPrimarySelfByUserID(ctx context.Context, userID string) (SelfInfo, error) {
	if !a.DiscoverProfiles {
		if len(a.Profiles) > 0 {
			return SelfInfo{}, fmt.Errorf("cannot determine a stable primary DWS profile when discover_profiles is false")
		}
		return a.withProfile("").LookupSelfByUserID(ctx, userID)
	}
	profiles, err := a.discoverProfiles(ctx)
	if err != nil && len(profiles) == 0 {
		return SelfInfo{}, fmt.Errorf("discover primary DWS profile: %w", err)
	}
	if len(profiles) == 0 || strings.TrimSpace(profiles[0]) == "" {
		return SelfInfo{}, fmt.Errorf("DWS did not report a stable primary profile")
	}
	return a.withProfile(profiles[0]).LookupSelfByUserID(ctx, userID)
}

func (a *Adapter) LookupSelfProfileByUserID(ctx context.Context, profile, userID string) (SelfInfo, error) {
	if strings.TrimSpace(profile) == "" {
		return a.LookupPrimarySelfByUserID(ctx, userID)
	}
	selector, err := a.VerifyProfileSelector(ctx, profile)
	if err != nil {
		return SelfInfo{}, err
	}
	return a.withProfile(selector).LookupSelfByUserID(ctx, userID)
}

// lookupSelfInChat 在指定单聊会话里找 sender != title 的消息(当前用户发的),
// 返回 (senderName, senderOpenDingTalkId, ok)。ok=false 表示该会话里当前用户没发过消息。
func (a *Adapter) lookupSelfInChat(ctx context.Context, cid, title string) (string, string, bool) {
	start := time.Now().AddDate(0, 0, -30).Format(time.RFC3339)
	end := time.Now().Format(time.RFC3339)
	out, err := a.run(ctx, "chat", "message", "search-advanced",
		"--conversation-ids", cid,
		"--start", start, "--end", end,
		"--limit", "20", "--format", "json")
	if err != nil {
		return "", "", false
	}
	var root map[string]any
	if json.Unmarshal(out, &root) != nil {
		return "", "", false
	}
	// search-advanced 不一定按 cid 过滤,必须二次过滤 openConversationId == cid
	for _, item := range asSlice(path(root, "result", "conversationMessagesList")) {
		mm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if firstString(mm, "openConversationId", "open_conversation_id") != cid {
			continue
		}
		for _, mItem := range asSlice(mm["messages"]) {
			m := normalizeMessage(mItem)
			if m.Sender != "" && m.Sender != title && m.SenderOpenID != "" {
				return m.Sender, m.SenderOpenID, true
			}
		}
	}
	return "", "", false
}

// findSingleChats 从置顶/未读会话找所有 singleChat=true 的会话,返回 cid + title 列表。
// 先试置顶,再试未读。LookupSelfByUserID 遍历列表,对每个会话尝试反推,
// 跳过当前用户没发过消息的会话(避免单个会话无消息导致整体失败)。
func (a *Adapter) findSingleChats(ctx context.Context) ([]struct{ CID, Title string }, error) {
	var out []struct{ CID, Title string }
	for _, args := range [][]string{
		{"chat", "list-top-conversations", "--limit", "50", "--format", "json"},
		{"chat", "message", "list-unread-conversations", "--count", "50", "--format", "json"},
	} {
		resp, runErr := a.run(ctx, args...)
		if runErr != nil {
			continue
		}
		var root map[string]any
		if json.Unmarshal(resp, &root) != nil {
			continue
		}
		for _, c := range parseUnreadConversations(root) {
			if c.Source.Type == "user" && c.ID != "" && c.Title != "" {
				out = append(out, struct{ CID, Title string }{c.ID, c.Title})
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no single-chat found in top/unread conversations")
	}
	return out, nil
}

func (a *Adapter) SearchGroups(ctx context.Context, keyword string, limit int) ([]Group, error) {
	if limit <= 0 {
		limit = 20
	}
	return fanOutProfiles(ctx, a, "search_groups", limit,
		func(scoped *Adapter) ([]Group, error) {
			return scoped.searchGroupsSingle(ctx, keyword, limit)
		},
		func(group Group, profile string) Group {
			group.Profile = profile
			return group
		},
		func(group Group, profile string) string {
			return profile + "\x00" + group.OpenConversationID
		},
	)
}

func (a *Adapter) searchGroupsSingle(ctx context.Context, keyword string, limit int) ([]Group, error) {
	keyword = sanitizeSearchQuery(keyword)
	if limit <= 0 {
		limit = 20
	}

	// 有关键词时用 `dws chat search`（服务端搜索，覆盖所有群）；
	// 无关键词时 fallback 到 `list-my-groups`（仅群主/管理员的群）。
	var args []string
	if keyword != "" {
		args = []string{
			"chat", "search",
			"--query", keyword,
			"--limit", strconv.Itoa(limit),
			"--format", "json",
		}
	} else {
		args = []string{
			"chat", "group", "list-my-groups",
			"--limit", strconv.Itoa(limit),
			"--format", "json",
		}
	}

	out, err := a.run(ctx, args...)
	if err != nil {
		return nil, err
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return nil, err
	}
	groups := make([]Group, 0, limit)
	for _, item := range asSlice(path(root, "result", "groups")) {
		mm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		group := Group{
			Title:              firstString(mm, "title", "name"),
			OpenConversationID: firstString(mm, "openConversationId", "open_conversation_id", "cid"),
			MemberCount:        int(firstInt64(mm, "memberCount", "member_count")),
			MyRole:             firstString(mm, "myRole", "role"),
			GroupType:          firstString(mm, "groupType", "type"),
			CreateAt:           firstString(mm, "createAt", "create_at"),
		}
		if group.OpenConversationID == "" {
			continue
		}
		groups = append(groups, group)
		if len(groups) >= limit {
			break
		}
	}
	return groups, nil
}

func (a *Adapter) UnreadConversations(ctx context.Context, limit int, excludeMuted bool) ([]ActiveConversation, error) {
	if limit <= 0 {
		limit = 50
	}
	return fanOutProfiles(ctx, a, "unread_conversations", limit,
		func(scoped *Adapter) ([]ActiveConversation, error) {
			return scoped.unreadConversationsSingle(ctx, limit, excludeMuted)
		},
		func(conversation ActiveConversation, profile string) ActiveConversation {
			conversation.Source.Profile = profile
			conversation.LastMessage.Profile = profile
			return conversation
		},
		func(conversation ActiveConversation, profile string) string {
			return profile + "\x00" + conversation.ID
		},
	)
}

func (a *Adapter) unreadConversationsSingle(ctx context.Context, limit int, excludeMuted bool) ([]ActiveConversation, error) {
	if limit <= 0 {
		limit = 50
	}
	args := []string{
		"chat", "message", "list-unread-conversations",
		"--count", strconv.Itoa(limit),
		"--format", "json",
	}
	if excludeMuted {
		args = append(args, "--exclude-muted")
	}
	out, err := a.run(ctx, args...)
	if err != nil {
		return nil, err
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return nil, err
	}
	conversations := parseUnreadConversations(root)
	a.resolveUnreadDirectConversations(ctx, conversations)
	return conversations, nil
}

func (a *Adapter) UnreadGroupMessages(ctx context.Context, conv ActiveConversation, limit int) ([]Message, error) {
	profile, err := a.sourceProfile(ctx, conv.Source, conv.LastMessage)
	if err != nil {
		return nil, fmt.Errorf("resolve DWS profile for unread group messages: %w", err)
	}
	worker := a.withProfile(profile)
	if limit <= 0 {
		limit = conv.UnreadCount
	}
	if limit <= 0 {
		limit = 1
	}
	if limit > 50 {
		limit = 50
	}
	if conv.Source.Type != "group" || conv.Source.Target == "" {
		return nil, fmt.Errorf("unread group messages: source must be group")
	}
	if conv.LastMessageCreateUnixMilli <= 0 {
		return nil, fmt.Errorf("unread group messages: last message time missing")
	}
	out, err := worker.run(ctx,
		"chat", "message", "list",
		"--group", conv.Source.Target,
		"--time", time.UnixMilli(conv.LastMessageCreateUnixMilli).Add(time.Second).Format("2006-01-02 15:04:05"),
		"--forward=false",
		"--limit", strconv.Itoa(limit),
		"--format", "json",
	)
	if err != nil {
		return nil, err
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return nil, err
	}
	msgs := parseMessages(root, conv.LastMessageCreateUnixMilli)
	sort.Slice(msgs, func(i, j int) bool {
		return msgs[i].CreateTimeUnixMilli < msgs[j].CreateTimeUnixMilli
	})
	return tagMessages(msgs, a.sourceTagForProfile(profile)), nil
}

// TopConversations 拉取当前用户的置顶会话列表,复用 parseUnreadConversations 解析
// (list-top-conversations 与 list-unread-conversations 返回字段一致) 和
// resolveUnreadDirectConversations 补全单聊对方 userId/openDingTalkId。
// 注意 list-top-conversations 用 --limit (string),不是 --count (int)。
func (a *Adapter) TopConversations(ctx context.Context, limit int, excludeMuted bool) ([]ActiveConversation, error) {
	if limit <= 0 {
		limit = 50
	}
	return fanOutProfiles(ctx, a, "top_conversations", limit,
		func(scoped *Adapter) ([]ActiveConversation, error) {
			return scoped.topConversationsSingle(ctx, limit, excludeMuted)
		},
		func(conversation ActiveConversation, profile string) ActiveConversation {
			conversation.Source.Profile = profile
			conversation.LastMessage.Profile = profile
			return conversation
		},
		func(conversation ActiveConversation, profile string) string {
			return profile + "\x00" + conversation.ID
		},
	)
}

func (a *Adapter) topConversationsSingle(ctx context.Context, limit int, excludeMuted bool) ([]ActiveConversation, error) {
	if limit <= 0 {
		limit = 50
	}
	// dws list-top-conversations 的 --limit 参数在边界会少返回(实测 limit=50 返回 4 条,
	// limit=100/200 返回 5 条全部),疑似 dws/钉钉 OpenAPI 的 bug。不传 --limit 让 dws
	// 用默认值(1000)返回全部,cc-stand 按 limit 截断。置顶数量通常 < 20,不会性能问题。
	args := []string{
		"chat", "list-top-conversations",
		"--format", "json",
	}
	if excludeMuted {
		args = append(args, "--exclude-muted")
	}
	out, err := a.run(ctx, args...)
	if err != nil {
		return nil, err
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return nil, err
	}
	conversations := parseUnreadConversations(root)
	a.resolveUnreadDirectConversations(ctx, conversations)
	if len(conversations) > limit {
		conversations = conversations[:limit]
	}
	return conversations, nil
}

func (a *Adapter) resolveUnreadDirectConversations(ctx context.Context, conversations []ActiveConversation) {
	// 自身 openDingTalkId 每批只解析一次(带独立超时),供 chat-messages 路径排除自己的消息。
	// 拿不到时为空串,chat-messages 路径谨慎跳过,回落 search-advanced 兜底。
	selfOpenID := ""
	selfResolved := false
	for i := range conversations {
		conv := &conversations[i]
		// 跳过条件:type 不是 user,或 target 和 target_open_id 都已非空(无需反推)。
		// 加括号明确意图:任一非空时若另一个空,仍需继续反推(只跳过两者都非空的)。
		if conv.Source.Type != "user" || (conv.Source.Target != "" && conv.Source.TargetOpenID != "") {
			continue
		}
		keyword := strings.TrimSpace(conv.Title)
		if keyword == "" {
			continue
		}
		// 先用 cid fallback 反推本会话语境的 openId(最可靠,因为是从本会话消息里取的)。
		// aisearch 返回的 openId 可能是 per-conversation 或索引不准,跨会话用时拉不到消息。
		// 所以即使 SearchPeople 搜到,也用 cid fallback 覆盖 openId。
		if conv.ID != "" {
			if !selfResolved {
				selfOpenID = a.resolveSelfOpenIDForLookup(ctx)
				selfResolved = true
			}
			if peerOpenID, ok := a.lookupPeerOpenIDByCID(ctx, conv.ID, keyword, selfOpenID); ok {
				conv.Source.TargetOpenID = peerOpenID
			}
		}
		// cid fallback 没拿到 openId,或还需要 userId,再调 SearchPeople。
		// aisearch 套独立超时(与 chat-messages/search-advanced 同等语义):
		// aisearch hang 住时放弃该次解析,不能吃光 poll-cycle 预算。
		if conv.Source.TargetOpenID == "" || conv.Source.Target == "" {
			searchCtx, cancel := context.WithTimeout(ctx, a.searchResolveTimeout())
			contacts, err := a.SearchPeople(searchCtx, keyword, 5)
			cancel()
			if err == nil && len(contacts) > 0 {
				if contact, ok := bestUnreadDirectContact(keyword, contacts); ok {
					if conv.Source.Target == "" {
						conv.Source.Target = contact.UserID
					}
					// 只在 cid fallback 没拿到 openId 时才用 SearchPeople 的(可能不可靠)
					if conv.Source.TargetOpenID == "" {
						conv.Source.TargetOpenID = contact.OpenDingTalkID
					}
					if conv.Title == "" {
						conv.Title = contactDisplayName(contact)
					}
				}
			}
		}
	}
}

// resolveSelfOpenIDForLookup 为单聊身份反推解析当前账号的 openDingTalkId(带独立超时)。
// GetSelf 失败、降级返回 nil、或 OpenID 为空时返回 ""——此时无法区分自己和对方的消息,
// chat-messages 路径会被谨慎跳过(宁可回落 search-advanced 兜底,也不猜身份)。
func (a *Adapter) resolveSelfOpenIDForLookup(ctx context.Context) string {
	if a.CachedSelf != nil {
		if info := a.CachedSelf(a.sourceTagForProfile(a.profile)); info != nil && strings.TrimSpace(info.OpenID) != "" {
			return strings.TrimSpace(info.OpenID)
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, a.searchResolveTimeout())
	defer cancel()
	info, err := a.GetSelf(callCtx)
	if err != nil || info == nil {
		return ""
	}
	return strings.TrimSpace(info.OpenID)
}

// lookupPeerOpenIDByCID 反推单聊对方的 openDingTalkId(不返回 userId)。
// 优先用 chat +chat-messages 拉本会话最近消息,排除自己的消息后取对方 senderId
// (DWS 1.0.57/1.0.58 实测:该接口的 senderId 即 openDingTalkId,且按 cid 精确过滤,
// 比 search-advanced 快且准)。chat-messages 失败/无对方消息/拿不到自身身份时,
// 回落 search-advanced 兜底。每次 DWS 调用套独立超时,超时放弃不拖垮轮询。
// edge case: 对方从没发过消息,或两条路径都失败 → 返回 ok=false。
func (a *Adapter) lookupPeerOpenIDByCID(ctx context.Context, cid, title, selfOpenID string) (string, bool) {
	if peerOpenID, ok := a.lookupPeerOpenIDViaChatMessages(ctx, cid, selfOpenID); ok {
		return peerOpenID, true
	}
	return a.lookupPeerOpenIDViaSearchAdvanced(ctx, cid, title)
}

// lookupPeerOpenIDViaChatMessages 调 `chat +chat-messages --conversation-id <cid>` 拉本会话
// 最近消息,取 senderId != 自己 的第一条消息,该 senderId 即对方 openDingTalkId。
// selfOpenID 为空时无法排除自己的消息(单聊里最近 5 条可能全是我发的,也可能对方发的
// 被我误判),直接返回 false 让调用方走兜底,不做身份猜测。
func (a *Adapter) lookupPeerOpenIDViaChatMessages(ctx context.Context, cid, selfOpenID string) (string, bool) {
	if strings.TrimSpace(cid) == "" || strings.TrimSpace(selfOpenID) == "" {
		return "", false
	}
	callCtx, cancel := context.WithTimeout(ctx, a.searchResolveTimeout())
	defer cancel()
	out, err := a.run(callCtx, "chat", "+chat-messages",
		"--conversation-id", cid,
		"--limit", "5", "--format", "json")
	if err != nil {
		return "", false
	}
	var root map[string]any
	if json.Unmarshal(out, &root) != nil {
		return "", false
	}
	items := asSlice(path(root, "result", "messages"))
	if items == nil {
		items = asSlice(root["messages"])
	}
	for _, item := range items {
		mm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		// +chat-messages 出参的消息发送者标识字段是 senderId(值即 openDingTalkId);
		// 兼容个别版本返回 senderOpenDingTalkId 的情况。
		senderID := firstString(mm, "senderId", "sender_id", "senderOpenDingTalkId", "senderOpenDingtalkId")
		if senderID != "" && senderID != selfOpenID {
			return senderID, true
		}
	}
	return "", false
}

// lookupPeerOpenIDViaSearchAdvanced 用 cid 调 search-advanced 拉本会话消息,找 sender == title 的取对方 openId。
// search-advanced 不返回 senderUserId,所以只返回 openDingTalkId(不返回 userId)。
// 注意:实测 dws search-advanced --conversation-ids <cid> 不按 cid 过滤,会返回所有会话消息。
// 所以必须按 openConversationId == cid 二次过滤,否则会取到别的会话同名 sender 的错 openId。
// DWS 1.0.58 下该接口可能扫几十页全局消息流(实测 28s+ 且可能 0 命中),只作兜底并套独立超时。
func (a *Adapter) lookupPeerOpenIDViaSearchAdvanced(ctx context.Context, cid, title string) (string, bool) {
	callCtx, cancel := context.WithTimeout(ctx, a.searchResolveTimeout())
	defer cancel()
	start := time.Now().AddDate(0, 0, -30).Format(time.RFC3339)
	end := time.Now().Format(time.RFC3339)
	out, err := a.run(callCtx, "chat", "message", "search-advanced",
		"--conversation-ids", cid,
		"--start", start, "--end", end,
		"--limit", "50", "--format", "json")
	if err != nil {
		return "", false
	}
	var root map[string]any
	if json.Unmarshal(out, &root) != nil {
		return "", false
	}
	for _, item := range asSlice(path(root, "result", "conversationMessagesList")) {
		mm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		// search-advanced 不按 cid 过滤,必须二次过滤 openConversationId == cid
		if firstString(mm, "openConversationId", "open_conversation_id") != cid {
			continue
		}
		for _, mItem := range asSlice(mm["messages"]) {
			m := normalizeMessage(mItem)
			if m.Sender == title && m.SenderOpenID != "" {
				return m.SenderOpenID, true
			}
		}
	}
	return "", false
}

func bestUnreadDirectContact(keyword string, contacts []Contact) (Contact, bool) {
	keyword = strings.TrimSpace(keyword)
	for _, contact := range contacts {
		if strings.TrimSpace(contact.Name) == keyword || strings.TrimSpace(contact.Nick) == keyword || strings.TrimSpace(contactDisplayName(contact)) == keyword {
			return contact, true
		}
	}
	if len(contacts) == 1 {
		return contacts[0], true
	}
	return Contact{}, false
}

func contactDisplayName(contact Contact) string {
	if strings.TrimSpace(contact.Nick) != "" {
		return contact.Nick
	}
	return contact.Name
}

// historyUser 多轮 forward 拉取单聊消息直到追上 end，返回最近 limit 条（时间升序）。
func (a *Adapter) historyUser(ctx context.Context, source platformapi.Source, start time.Time, end time.Time, limit int) ([]Message, error) {
	var all []Message
	if _, err := a.historyUserPages(ctx, source, start, end, func(page []Message, _ time.Time) error {
		all = append(all, page...)
		return nil
	}); err != nil {
		return nil, err
	}
	return finalizeHistoryMessages(all, limit), nil
}

// historyUserPages 逐页回调单聊历史。每轮 DWS 调用使用独立超时 ctx，并给
// dws CLI 传 --timeout 双层设防。
func (a *Adapter) historyUserPages(ctx context.Context, source platformapi.Source, start, end time.Time, onPage HistoryPageHandler) (bool, error) {
	userFlag := "--user"
	userVal := source.Target
	if source.TargetOpenID != "" {
		userFlag = "--open-dingtalk-id"
		userVal = source.TargetOpenID
	}
	dwsTimeout := strconv.Itoa(a.historyDWSTimeoutSeconds())
	return a.multiPassFetch(ctx, func(roundCtx context.Context, cursor time.Time) ([]byte, error) {
		return a.run(roundCtx, "chat", "message", "list-direct",
			"--time", cursor.Format("2006-01-02 15:04:05"),
			"--forward=true",
			"--limit", "200",
			"--format", "json",
			"--timeout", dwsTimeout,
			userFlag, userVal,
		)
	}, start, end, onPage)
}

// pollUser 用 list-direct 拉取 P2P 单聊消息（只返回与指定用户的私聊），
// 不用 list-by-sender（会跨所有会话返回该用户发的消息，群聊也混进来）。
func (a *Adapter) pollUser(ctx context.Context, source platformapi.Source, start, end time.Time, limit int) ([]Message, error) {
	args := []string{
		"chat", "message", "list-direct",
		"--time", start.Format("2006-01-02 15:04:05"),
		"--forward=true",
		"--limit", strconv.Itoa(limit),
		"--format", "json",
	}
	if source.TargetOpenID != "" {
		args = append(args, "--open-dingtalk-id", source.TargetOpenID)
	} else {
		args = append(args, "--user", source.Target)
	}
	out, err := a.run(ctx, args...)
	if err != nil {
		return nil, err
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return nil, err
	}
	var messages []Message
	for _, item := range asSlice(path(root, "result", "messages")) {
		m := normalizeMessage(item)
		if m.ID == "" && m.Content == "" {
			continue
		}
		// 不再过滤自己的消息——EnqueueMessage 通过 trigger_scope 控制
		// 是否触发 agent，同时保留所有消息作为上下文。
		// 时间窗过滤（list-direct 的 --time 是起点，没有 end 参数）
		if m.CreateTimeUnixMilli > 0 && m.CreateTimeUnixMilli > end.UnixMilli() {
			continue
		}
		messages = append(messages, m)
	}
	for _, item := range asSlice(root["messages"]) {
		m := normalizeMessage(item)
		if m.ID == "" && m.Content == "" {
			continue
		}
		if m.CreateTimeUnixMilli > 0 && m.CreateTimeUnixMilli > end.UnixMilli() {
			continue
		}
		messages = append(messages, m)
	}
	return messages, nil
}

// historyGroup 多轮 forward 拉取群聊消息直到追上 end，返回最近 limit 条（时间升序）。
func (a *Adapter) historyGroup(ctx context.Context, source platformapi.Source, start, end time.Time, limit int) ([]Message, error) {
	var all []Message
	if _, err := a.historyGroupPages(ctx, source, start, end, func(page []Message, _ time.Time) error {
		all = append(all, page...)
		return nil
	}); err != nil {
		return nil, err
	}
	return finalizeHistoryMessages(all, limit), nil
}

// historyGroupPages 逐页回调群聊历史。每轮 DWS 调用使用独立超时 ctx，并给
// dws CLI 传 --timeout 双层设防。
func (a *Adapter) historyGroupPages(ctx context.Context, source platformapi.Source, start, end time.Time, onPage HistoryPageHandler) (bool, error) {
	dwsTimeout := strconv.Itoa(a.historyDWSTimeoutSeconds())
	return a.multiPassFetch(ctx, func(roundCtx context.Context, cursor time.Time) ([]byte, error) {
		return a.run(roundCtx, "chat", "message", "list",
			"--group", source.Target,
			"--time", cursor.Format("2006-01-02 15:04:05"),
			"--forward=true",
			"--limit", "200",
			"--format", "json",
			"--timeout", dwsTimeout,
		)
	}, start, end, onPage)
}

// pollGroup 从 start 往前取新消息（用于轮询检测新消息）。
func (a *Adapter) pollGroup(ctx context.Context, source platformapi.Source, start, end time.Time, limit int) ([]Message, error) {
	args := []string{
		"chat", "message", "list",
		"--group", source.Target,
		"--time", start.Format("2006-01-02 15:04:05"),
		"--forward=true",
		"--limit", strconv.Itoa(limit),
		"--format", "json",
	}
	out, err := a.run(ctx, args...)
	if err != nil {
		return nil, err
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return nil, err
	}
	endMs := end.UnixMilli()
	var messages []Message
	for _, item := range asSlice(path(root, "result", "messages")) {
		m := normalizeMessage(item)
		if m.ID == "" && m.Content == "" {
			continue
		}
		if m.CreateTimeUnixMilli > 0 && m.CreateTimeUnixMilli > endMs {
			continue
		}
		messages = append(messages, m)
	}
	for _, item := range asSlice(root["messages"]) {
		m := normalizeMessage(item)
		if m.ID == "" && m.Content == "" {
			continue
		}
		if m.CreateTimeUnixMilli > 0 && m.CreateTimeUnixMilli > endMs {
			continue
		}
		messages = append(messages, m)
	}
	return messages, nil
}

// HistoryPageHandler 接收一轮拉取到的消息页（已按 end 过滤，跨轮可能有重复，
// 由调用方负责幂等落盘）和本页最新消息时间。返回错误会中止分页。
type HistoryPageHandler func(page []Message, latest time.Time) error

// FetchHistoryPages 前向分页拉取 [start, end] 历史，每拉到一页立即回调，
// 供调用方分段落盘和推进断点游标，避免整段拉取攒在内存里、超时全部作废。
// 返回值 caughtUp 表示本次调用是否已追到 end；caughtUp == false 且 err == nil
// 表示达到单次调用的轮数上限，调用方可凭已保存的游标再次续拉。
func (a *Adapter) FetchHistoryPages(ctx context.Context, source platformapi.Source, start, end time.Time, onPage HistoryPageHandler) (bool, error) {
	if onPage == nil {
		return false, fmt.Errorf("dingtalkdws: history page handler is nil")
	}
	profile, err := a.sourceProfile(ctx, source, Message{})
	if err != nil {
		return false, fmt.Errorf("resolve DWS profile for history: %w", err)
	}
	worker := a.withProfile(profile)
	tag := a.sourceTagForProfile(profile)
	wrapped := func(page []Message, latest time.Time) error {
		return onPage(tagMessages(page, tag), latest)
	}
	switch source.Type {
	case "user":
		return worker.historyUserPages(ctx, source, start, end, wrapped)
	case "group":
		return worker.historyGroupPages(ctx, source, start, end, wrapped)
	default:
		return false, fmt.Errorf("unsupported source type %q", source.Type)
	}
}

// multiPassFetch 反复调用 fetcher 前向拉取消息，直到追上 end 或没有新数据。
// DWS API 内部分页上限可能远小于我们传的 --limit，所以不能依赖 len < pageSize 判断结束。
// 每一轮 fetcher 调用都套独立的 HistoryRoundTimeout：慢通道单轮挂死只触发该轮
// 超时和有界重试，不会继承总 ctx 的剩余时间决定单轮生死，也不会耗尽总预算。
func (a *Adapter) multiPassFetch(
	ctx context.Context,
	fetcher func(roundCtx context.Context, cursor time.Time) ([]byte, error),
	start, end time.Time,
	onPage HistoryPageHandler,
) (caughtUp bool, err error) {
	cursor := start
	endMs := end.UnixMilli()
	for i := 0; i < 20; i++ {
		out, err := a.fetchHistoryRound(ctx, fetcher, cursor)
		if err != nil {
			return false, err
		}
		var root map[string]any
		if err := json.Unmarshal(out, &root); err != nil {
			return false, fmt.Errorf("parse history page: %w", err)
		}
		page := parseMessages(root, endMs)
		if len(page) == 0 {
			return true, nil
		}
		latest := latestTime(page)
		if err := onPage(page, latest); err != nil {
			return false, err
		}
		if latest.IsZero() || !latest.After(cursor) {
			return true, nil
		}
		if end.Sub(latest) < 2*time.Second {
			return true, nil
		}
		cursor = latest.Add(time.Millisecond)
	}
	// 轮数上限耗尽但窗口还没追平：调用方凭游标续拉。
	return false, nil
}

// fetchHistoryRound 执行单轮拉取：独立超时 + 瞬态错误有界重试（短退避）。
// 业务类错误（权限、鉴权、参数等）重试无意义，直接返回。
func (a *Adapter) fetchHistoryRound(ctx context.Context, fetcher func(context.Context, time.Time) ([]byte, error), cursor time.Time) ([]byte, error) {
	roundTimeout := a.HistoryRoundTimeout
	if roundTimeout <= 0 {
		roundTimeout = 60 * time.Second
	}
	retries := a.HistoryRoundRetries
	if retries < 0 {
		retries = 0
	}
	backoff := a.HistoryRetryBackoff
	if backoff <= 0 {
		backoff = time.Second
	}
	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		if err := ctx.Err(); err != nil {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, err
		}
		roundCtx, cancel := context.WithTimeout(ctx, roundTimeout)
		out, err := fetcher(roundCtx, cursor)
		cancel()
		if err == nil {
			return out, nil
		}
		lastErr = err
		if errors.Is(err, context.Canceled) || isBusinessDWSFailure(err) {
			return nil, err
		}
		if attempt == retries {
			break
		}
		timer := time.NewTimer(backoff << uint(attempt))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, lastErr
		case <-timer.C:
		}
	}
	return nil, lastErr
}

// isBusinessDWSFailure 判断是否为业务类 DWS 错误（权限、鉴权、参数非法等）。
// 这类错误重试也不会成功；单轮重试只覆盖超时和网络类瞬态故障。
func isBusinessDWSFailure(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToUpper(err.Error())
	for _, marker := range []string{
		"PAT_MEDIUM_RISK_NO_PERMISSION",
		"MISSING_SCOPE",
		"NO_PERMISSION",
		"PERMISSION_DENIED",
		"UNAUTHORIZED",
		"FORBIDDEN",
		"INVALID_PARAMETER",
		"INVALID PARAMETER",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// historyDWSTimeoutSeconds 计算传给 dws CLI 的 --timeout（秒），比进程级
// 单轮超时略短，让 HTTP 层先失败、进程级 ctx 兜底。
func (a *Adapter) historyDWSTimeoutSeconds() int {
	secs := int(a.HistoryRoundTimeout.Seconds()) - 15
	if secs < 1 {
		secs = 1
	}
	return secs
}

// finalizeHistoryMessages 对跨轮累积的消息做去重、按时间升序排序并截取最近 limit 条。
func finalizeHistoryMessages(all []Message, limit int) []Message {
	all = dedup(all)
	sort.Slice(all, func(i, j int) bool {
		return all[i].CreateTimeUnixMilli < all[j].CreateTimeUnixMilli
	})
	if limit > 0 && len(all) > limit {
		all = all[len(all)-limit:]
	}
	return all
}

func parseMessages(root map[string]any, endMs int64) []Message {
	var msgs []Message
	for _, src := range []any{path(root, "result", "messages"), root["messages"]} {
		for _, item := range asSlice(src) {
			m := normalizeMessage(item)
			if m.ID == "" && m.Content == "" {
				continue
			}
			if endMs > 0 && m.CreateTimeUnixMilli > 0 && m.CreateTimeUnixMilli > endMs {
				continue
			}
			msgs = append(msgs, m)
		}
	}
	return msgs
}

func latestTime(msgs []Message) time.Time {
	var latest int64
	for _, m := range msgs {
		if m.CreateTimeUnixMilli > latest {
			latest = m.CreateTimeUnixMilli
		}
	}
	if latest == 0 {
		return time.Time{}
	}
	return time.UnixMilli(latest)
}

func dedup(msgs []Message) []Message {
	seen := make(map[string]bool, len(msgs))
	out := msgs[:0]
	for _, m := range msgs {
		if seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		out = append(out, m)
	}
	return out
}

func parseUnreadConversations(root map[string]any) []ActiveConversation {
	var out []ActiveConversation
	for _, item := range unreadConversationItems(root) {
		mm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		conv := normalizeUnreadConversation(mm)
		if conv.Source.Type == "" {
			continue
		}
		if conv.Source.Target == "" && conv.Source.TargetOpenID == "" && !(conv.Source.Type == "user" && conv.Title != "") {
			continue
		}
		out = append(out, conv)
	}
	return out
}

func unreadConversationItems(root map[string]any) []any {
	candidates := []any{
		path(root, "result", "conversations"),
		path(root, "result", "items"),
		path(root, "result", "list"),
		path(root, "result", "data"),
		root["conversations"],
		root["items"],
		root["list"],
	}
	if result := root["result"]; result != nil {
		candidates = append(candidates, result)
	}
	for _, c := range candidates {
		if items := asSlice(c); len(items) > 0 {
			return items
		}
	}
	return nil
}

func normalizeUnreadConversation(m map[string]any) ActiveConversation {
	conv := ActiveConversation{
		ID:                         firstString(m, "openConversationId", "open_conversation_id", "conversationId", "conversation_id", "cid", "id"),
		Title:                      firstString(m, "title", "name", "conversationTitle", "conversation_title", "displayName", "display_name"),
		Type:                       strings.ToLower(firstString(m, "type", "conversationType", "conversation_type", "chatType", "chat_type")),
		UnreadCount:                int(firstInt64(m, "unreadCount", "unread_count", "unreadPoint", "unread_point", "count")),
		LastMessageCreateUnixMilli: firstInt64(m, "lastMsgCreateAt", "last_msg_create_at", "lastMessageCreateAt", "last_message_create_at"),
		Raw:                        m,
	}
	if conv.Type == "" {
		if b, ok := firstBool(m, "singleChat", "single_chat", "isSingleChat", "is_single_chat"); ok {
			if b {
				conv.Type = "single"
			} else {
				conv.Type = "group"
			}
		}
	}
	if msg := normalizeMessage(firstAny(m, "lastMessage", "last_message", "message")); msg.ID != "" || msg.Content != "" {
		conv.LastMessage = msg
		if conv.ID == "" {
			conv.ID = msg.ConversationID
		}
		if conv.Title == "" {
			conv.Title = msg.Sender
		}
	}

	userID := firstString(m, "userId", "userid", "user_id", "peerUserId", "peer_user_id", "senderUserId", "sender_user_id")
	openID := firstString(m, "openDingTalkId", "openDingTalkID", "open_dingtalk_id", "openId", "open_id", "peerOpenId", "peer_open_id", "peerOpenDingTalkId")
	groupID := firstString(m, "openConversationId", "open_conversation_id", "conversationId", "conversation_id", "cid")

	if conv.Type == "single" || conv.Type == "singlechat" || conv.Type == "user" || conv.Type == "direct" || (openID != "" && userID != "" && !looksLikeGroupConversation(groupID)) {
		conv.Source = platformapi.Source{Type: "user", Target: userID, TargetOpenID: openID, ConversationID: conv.ID}
	} else if groupID != "" {
		conv.Source = platformapi.Source{Type: "group", Target: groupID}
	}
	if conv.ID == "" {
		if conv.Source.TargetOpenID != "" {
			conv.ID = conv.Source.TargetOpenID
		} else {
			conv.ID = conv.Source.Target
		}
	}
	if conv.Title == "" {
		conv.Title = firstString(m, "sender", "nick", "nickname")
	}
	if conv.Title == "" {
		conv.Title = conv.ID
	}
	return conv
}

func looksLikeGroupConversation(id string) bool {
	id = strings.ToLower(strings.TrimSpace(id))
	return strings.HasPrefix(id, "cid") || strings.Contains(id, "$") || strings.Contains(id, "group")
}

// commandWaitDelay bounds the extra time Cmd.Wait/Output blocks after the
// context is cancelled before exec force-releases I/O pipes. Without it an
// orphaned grandchild holding stdout could make cmd.Output() block indefinitely
// past ctx cancellation, defeating callers that rely on context timeouts.
const commandWaitDelay = 2 * time.Second

func (a *Adapter) run(ctx context.Context, args ...string) ([]byte, error) {
	return RunCommand(ctx, a.DWSBin, a.argsWithProfile(args)...)
}

func (a *Adapter) argsWithProfile(args []string) []string {
	if a.profile == "" {
		return args
	}
	withProfile := append([]string(nil), args...)
	return append(withProfile, "--profile", a.profile)
}

// deviceVerifyRe 从 `dws auth login --device` 的输出里抓取设备码验证链接，
// 形如 https://login.dingtalk.com/oauth2/device/verify.htm?user_code=JLQH-TGFR
var deviceVerifyRe = regexp.MustCompile(`verify\.htm\?user_code=([A-Za-z0-9\-]+)`)

// RunDeviceLogin 运行 `dws auth login --device`（OAuth 设备码流，专为无头机/容器设计，
// 无需本地 127.0.0.1 回调）。这是一个长驻进程：先打印 user_code + 验证链接，
// 随后每隔几秒轮询服务端，直到用户在钉钉里确认（进程成功退出）或授权码过期。
//
// 解析到验证链接后立即回调 onCode（供前端渲染二维码），然后阻塞直到进程结束：
// 返回 nil 表示登录成功；返回非 nil 表示失败（含「授权超时」）。
func (a *Adapter) RunDeviceLogin(ctx context.Context, onCode func(userCode, verifyURL string)) error {
	cmd := exec.CommandContext(ctx, a.DWSBin, "auth", "login", "--device", "--format", "json")
	cmd.Env = DWSCommandEnv(os.Environ())
	// dws 把「验证链接 + 授权码」提示框打到 stderr，JSON 结果打到 stdout，
	// 因此合流到同一个 pipe 一起扫描，避免漏掉验证链接。
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("dws device login: start: %w", err)
	}
	waitCh := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		_ = pw.Close() // 收尾，让 scanner 取到 EOF
		waitCh <- err
	}()

	var combined bytes.Buffer
	fired := false
	scanner := bufio.NewScanner(pr)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		combined.WriteString(line)
		combined.WriteByte('\n')
		if !fired && onCode != nil {
			if m := deviceVerifyRe.FindStringSubmatch(line); m != nil {
				code := m[1]
				url := "https://login.dingtalk.com/oauth2/device/verify.htm?user_code=" + code
				fired = true
				onCode(code, url)
			}
		}
	}
	waitErr := <-waitCh
	out := combined.String()
	if strings.Contains(out, "授权超时") || strings.Contains(out, "expired") {
		return fmt.Errorf("授权超时，请重新发起扫码登录")
	}
	if waitErr != nil {
		return fmt.Errorf("dws device login failed: %s", deviceLoginFailureMessage(out, waitErr))
	}
	return nil
}

func deviceLoginFailureMessage(out string, waitErr error) string {
	lines := strings.Split(out, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if !strings.HasPrefix(strings.TrimSpace(lines[i]), "{") {
			continue
		}
		var payload struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(strings.Join(lines[i:], "\n")), &payload) == nil && strings.TrimSpace(payload.Error.Message) != "" {
			return strings.TrimSpace(payload.Error.Message)
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.Contains(line, "user_code") || strings.Contains(line, "authorization code") ||
			strings.Contains(line, "verify.htm") || strings.Contains(line, "Step ") || strings.Contains(line, "polling") {
			continue
		}
		if len(line) > 500 {
			line = line[:500]
		}
		return line
	}
	if waitErr != nil {
		return waitErr.Error()
	}
	return "unknown device login error"
}

func (a *Adapter) runCapture(ctx context.Context, args ...string) ([]byte, []byte, error) {
	args = a.argsWithProfile(args)
	cmd := exec.CommandContext(ctx, a.DWSBin, args...)
	cmd.Env = append(DWSCommandEnv(os.Environ()), "GODEBUG=netdns=go")
	cmd.WaitDelay = commandWaitDelay // see run(): unblock past ctx cancel if a grandchild holds the pipe
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		return stdout.Bytes(), stderr.Bytes(), dwsCommandError(args, stderr.Bytes(), err)
	}
	return stdout.Bytes(), stderr.Bytes(), nil
}

func (a *Adapter) DownloadMedia(ctx context.Context, msg Message, resourceID, outputPath string) error {
	profile, err := a.messageProfile(ctx, msg)
	if err != nil {
		return fmt.Errorf("resolve DWS profile for media download: %w", err)
	}
	worker := a.withProfile(profile)
	if strings.TrimSpace(resourceID) == "" {
		return fmt.Errorf("empty media resource id")
	}
	if msg.OpenMessageID == "" {
		return fmt.Errorf("missing message id for media download")
	}
	if msg.ConversationID == "" {
		return fmt.Errorf("missing conversation id for media download")
	}
	if outputPath == "" {
		return fmt.Errorf("missing media output path")
	}
	if err := os.MkdirAll(filepath.Dir(outputPath), 0o755); err != nil {
		return fmt.Errorf("create media output dir: %w", err)
	}
	args := []string{
		"chat", "message", "download-media",
		"--type", "mediaId",
		"--resource-id", resourceID,
		"--message-id", msg.OpenMessageID,
		"--open-conversation-id", msg.ConversationID,
		"--output", outputPath,
		"--format", "json",
	}
	stdout, stderr, err := worker.runCapture(ctx, args...)
	if err == nil {
		return nil
	}
	if url := extractDownloadURL(string(stdout) + "\n" + string(stderr) + "\n" + err.Error()); url != "" {
		if dlErr := downloadURL(ctx, url, outputPath); dlErr == nil {
			return nil
		} else {
			return fmt.Errorf("%v; fallback download: %w", err, dlErr)
		}
	}
	return err
}

func extractDownloadURL(text string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if after, ok := strings.CutPrefix(line, "downloadUrl:"); ok {
			return strings.TrimSpace(after)
		}
	}
	return ""
}

func downloadURL(ctx context.Context, url, outputPath string) error {
	if err := downloadURLHTTP(ctx, url, outputPath); err == nil {
		return nil
	} else if curlErr := downloadURLCurl(ctx, url, outputPath); curlErr != nil {
		return fmt.Errorf("http download: %v; curl download: %w", err, curlErr)
	}
	return nil
}

func downloadURLHTTP(ctx context.Context, url, outputPath string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP GET %s returned %s", url, resp.Status)
	}
	tmp := outputPath + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return closeErr
	}
	return os.Rename(tmp, outputPath)
}

func downloadURLCurl(ctx context.Context, url, outputPath string) error {
	tmp := outputPath + ".tmp"
	_ = os.Remove(tmp)
	curlPath, err := exec.LookPath("curl")
	if err != nil {
		for _, candidate := range []string{"/usr/bin/curl", "/opt/homebrew/bin/curl"} {
			if _, statErr := os.Stat(candidate); statErr == nil {
				curlPath = candidate
				break
			}
		}
		if curlPath == "" {
			return fmt.Errorf("curl not found: %w", err)
		}
	}
	cmd := exec.CommandContext(ctx, curlPath, "-fsSL", url, "-o", tmp)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		_ = os.Remove(tmp)
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s", msg)
	}
	return os.Rename(tmp, outputPath)
}

func (a *Adapter) ReadRich(ctx context.Context, ref RichRef, full bool, maxChars int) (RichContent, error) {
	switch ref.Kind {
	case "doc":
		return a.ReadDoc(ctx, ref, maxChars)
	case "minutes":
		return a.ReadMinutes(ctx, ref, full, maxChars)
	default:
		return RichContent{Ref: ref, Error: "unsupported rich media kind"}, fmt.Errorf("unsupported rich media kind %q", ref.Kind)
	}
}

// ReadRichForSource reads rich content with the same single-profile routing as
// the subscription that carried the reference.
func (a *Adapter) ReadRichForSource(ctx context.Context, source platformapi.Source, ref RichRef, full bool, maxChars int) (RichContent, error) {
	profile, err := a.sourceProfile(ctx, source, Message{})
	if err != nil {
		return RichContent{Ref: ref, Error: err.Error()}, fmt.Errorf("resolve DWS profile for rich content: %w", err)
	}
	return a.withProfile(profile).ReadRich(ctx, ref, full, maxChars)
}

func (a *Adapter) ReadDoc(ctx context.Context, ref RichRef, maxChars int) (RichContent, error) {
	node := firstNonEmpty(ref.NodeID, ref.URL)
	if node == "" {
		return RichContent{Ref: ref, Error: "missing doc node or url"}, fmt.Errorf("missing doc node or url")
	}
	out, err := a.run(ctx, "doc", "read", "--node", node, "--content-format", "markdown", "--format", "json")
	if err != nil {
		return RichContent{Ref: ref, Error: err.Error()}, err
	}
	text, title := richTextFromJSON(out)
	text, truncated := truncateRichText(text, maxChars)
	if title == "" {
		title = ref.Title
	}
	return RichContent{Ref: ref, Title: title, Text: text, Truncated: truncated}, nil
}

func (a *Adapter) ReadMinutes(ctx context.Context, ref RichRef, full bool, maxChars int) (RichContent, error) {
	id := strings.TrimSpace(ref.MinutesID)
	if id == "" {
		return RichContent{Ref: ref, Error: "missing minutes id"}, fmt.Errorf("missing minutes id")
	}
	var sections []string
	title := ref.Title
	for _, part := range []struct {
		name string
		args []string
	}{
		{"summary", []string{"minutes", "get", "summary", "--id", id, "--format", "json"}},
		{"todos", []string{"minutes", "get", "todos", "--id", id, "--format", "json"}},
	} {
		out, err := a.run(ctx, part.args...)
		if err != nil {
			sections = append(sections, "## "+part.name+"\n读取失败: "+err.Error())
			continue
		}
		text, gotTitle := richTextFromJSON(out)
		if title == "" {
			title = gotTitle
		}
		if strings.TrimSpace(text) != "" {
			sections = append(sections, "## "+part.name+"\n"+strings.TrimSpace(text))
		}
	}
	pages := 1
	if full {
		pages = 5
	}
	next := ""
	var transcriptionParts []string
	for i := 0; i < pages; i++ {
		args := []string{"minutes", "get", "transcription", "--id", id, "--format", "json"}
		if next != "" {
			args = append(args, "--next-token", next)
		}
		out, err := a.run(ctx, args...)
		if err != nil {
			if i == 0 {
				sections = append(sections, "## transcription\n读取失败: "+err.Error())
			}
			break
		}
		text, gotTitle := richTextFromJSON(out)
		if title == "" {
			title = gotTitle
		}
		if strings.TrimSpace(text) != "" {
			transcriptionParts = append(transcriptionParts, strings.TrimSpace(text))
		}
		next = nextTokenFromJSON(out)
		if next == "" {
			break
		}
	}
	if len(transcriptionParts) > 0 {
		sections = append(sections, "## transcription\n"+strings.Join(transcriptionParts, "\n\n"))
	}
	text, truncated := truncateRichText(strings.Join(sections, "\n\n"), maxChars)
	return RichContent{Ref: ref, Title: title, Text: text, Truncated: truncated || next != ""}, nil
}

func (a *Adapter) SearchRich(ctx context.Context, kind, query string, limit int) ([]RichSearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}
	switch kind {
	case "doc":
		out, err := a.run(ctx, "drive", "search", "--query", query, "--extensions", "adoc", "--target", "all", "--limit", strconv.Itoa(limit), "--format", "json")
		if err != nil {
			return nil, err
		}
		return richSearchResultsFromJSON("doc", out, limit)
	case "minutes":
		out, err := a.run(ctx, "minutes", "list", "all", "--query", query, "--limit", strconv.Itoa(limit), "--format", "json")
		if err != nil {
			return nil, err
		}
		return richSearchResultsFromJSON("minutes", out, limit)
	default:
		return nil, fmt.Errorf("unsupported rich media kind %q", kind)
	}
}

// parseMessageCreateTime keeps event hints and authoritative history on the same
// clock. DWS emits zone-less local datetimes as well as RFC3339 and epoch millis.
func parseMessageCreateTime(value string) time.Time {
	value = strings.TrimSpace(value)
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339Nano} {
		if parsed, err := time.ParseInLocation(layout, value, time.Local); err == nil {
			return parsed
		}
	}
	if millis, err := strconv.ParseInt(value, 10, 64); err == nil {
		return time.UnixMilli(millis)
	}
	return time.Time{}
}

func normalizeMessage(v any) Message {
	mm, ok := v.(map[string]any)
	if !ok {
		return Message{}
	}
	id := firstString(mm, "openMessageId", "open_message_id", "messageId", "msgId", "id")
	senderOpenID := firstString(mm, "senderOpenDingtalkId", "senderOpenDingTalkId", "senderOpenId", "senderOpenID", "sender_open_dingtalk_id", "sender_open_id", "openDingTalkId")
	msg := Message{
		ID:                  id,
		OpenMessageID:       id,
		ConversationID:      firstString(mm, "openConversationId", "conversationId", "cid", "open_conversation_id"),
		Sender:              firstString(mm, "sender", "senderName", "senderNick", "name"),
		SenderUserID:        firstString(mm, "senderUserId", "senderUserID", "sender_user_id", "senderId", "sender_id", "fromUserId", "from_user_id", "userId"),
		SenderOpenID:        senderOpenID,
		Content:             extractContent(mm),
		CreateTime:          firstString(mm, "createTime", "create_time", "time"),
		CreateTimeUnixMilli: firstInt64(mm, "createAt", "createTimeMillis", "timestamp"),
		AgentSent:           agentSentFromRaw(mm),
		Raw:                 mm,
	}
	for _, key := range []string{"quotedMessage", "replyMessage", "quoted", "replyToMessage", "quoted_message"} {
		quote, ok := mm[key].(map[string]any)
		if !ok || quote == nil {
			continue
		}
		msg.QuotedMessage = &platformapi.QuotedMessage{
			ID:         firstString(quote, "openMessageId", "messageId", "id"),
			Sender:     firstString(quote, "sender"),
			Content:    stripImageMarkup(extractContent(quote)),
			CreateTime: firstString(quote, "createTime", "create_time"),
		}
		break
	}
	if msg.CreateTimeUnixMilli == 0 && msg.CreateTime != "" {
		if created := parseMessageCreateTime(msg.CreateTime); !created.IsZero() {
			msg.CreateTimeUnixMilli = created.UnixMilli()
		}
	}
	if msg.ID == "" {
		msg.ID = fmt.Sprintf("%s:%s:%d", msg.ConversationID, msg.Content, msg.CreateTimeUnixMilli)
	}
	msg.Attachments = extractAttachments(msg.Content)
	msg.RichRefs = extractRichRefs(mm, msg.Content)
	msg.Content = stripImageMarkup(msg.Content)
	return msg
}

// aiSendFlagKeys are the observed DWS spellings of the "an agent sent this"
// marker. DingTalk stamps messageAiSendFlag=DWS on messages an AI sent through
// the account and omits the field entirely for messages a human typed in the
// client, so on this platform absence is a positive "human" answer rather than a
// missing signal — which is why this adapter reports AgentSentNo instead of
// AgentSentUnknown.
//
// The measurement behind that claim, named so nobody reads it as a platform spec:
// 2026-09-16, the author's own deployment machine (one DingTalk account, cc-stand
// built from this repo), read-only over ~/.cc-stand/messages/*.json — 31 subscription
// message files, 1225 messages, "self" = the stored is_self flag, "carries the flag" =
// any of the three spellings below present and non-empty in the message's raw payload:
// 62 self messages carried it, 20 did not. The counts are a snapshot of one growing
// store and are NOT reproducible elsewhere: re-measured 2026-09-18 on the same machine
// the same slice gives 33 files / 1513 messages / 154 self / 112 carrying / 42 not,
// and a reviewer's deployment (a different account and history) measured the opposite
// ratio, 57 carrying versus 965 not. Only the value domain has held: {'DWS'}.
// The design conclusion does not rest on the ratios — absence-only detection is what
// the code does either way — and the fuller table, including the non-self rows, is in
// docs/owner-reply-skip-design.md.
//
// What the ratios do bound is the blind spot: an agent-sent message whose flag was
// renamed or dropped maps to AgentSentNo, i.e. to the same verdict, label and (absence
// of) logging as a genuine human reply. bridge can only detect that when the message
// also matches a locally recorded outbound id (outboundProvenanceConflict); when it
// cannot — a peer instance of the same account — the misclassification is silent, and
// a store where most self messages lack the flag is exactly where one false absence
// stays buried.
//
// Keeping the platform-specific key names here (and not in bridge) is the point:
// bridge consumes the generic AgentSent bit and stays platform-neutral.
var aiSendFlagKeys = []string{"messageAiSendFlag", "messageAISendFlag", "message_ai_send_flag"}

func agentSentFromRaw(mm map[string]any) platformapi.AgentSentState {
	if strings.TrimSpace(firstString(mm, aiSendFlagKeys...)) != "" {
		return platformapi.AgentSentYes
	}
	return platformapi.AgentSentNo
}

func extractContent(m map[string]any) string {
	if s := firstString(m, "content", "text", "message"); s != "" {
		return s
	}
	if body, ok := m["body"].(map[string]any); ok {
		if s := firstString(body, "content", "text"); s != "" {
			return s
		}
	}
	if content, ok := m["content"].(map[string]any); ok {
		if s := firstString(content, "text", "content"); s != "" {
			return s
		}
	}
	return ""
}

var imageMediaPattern = regexp.MustCompile(`\[图片消息\]\(mediaId=([^)]+)\)`)
var imageHintPattern = regexp.MustCompile(`(?:\s*注意：如需下载使用dws chat message download-media命令下载)`)

func stripImageMarkup(content string) string {
	content = imageMediaPattern.ReplaceAllString(content, "")
	content = imageHintPattern.ReplaceAllString(content, "")
	return strings.TrimSpace(content)
}

func extractAttachments(content string) []Attachment {
	matches := imageMediaPattern.FindAllStringSubmatch(content, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]Attachment, 0, len(matches))
	seen := map[string]bool{}
	for _, match := range matches {
		if len(match) < 2 {
			continue
		}
		id := strings.TrimSpace(match[1])
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, Attachment{
			Kind:       "image",
			Type:       "mediaId",
			ResourceID: id,
			FileName:   fmt.Sprintf("image_%d.jpg", len(out)+1),
		})
	}
	return out
}

var richURLPattern = regexp.MustCompile(`https?://[^\s\])"'<]+`)

func extractRichRefs(raw map[string]any, content string) []RichRef {
	candidates := collectRichCandidates(raw)
	for _, u := range richURLPattern.FindAllString(content, -1) {
		candidates = append(candidates, richCandidate{URL: strings.TrimSpace(u), Source: "content"})
	}
	var out []RichRef
	seen := map[string]bool{}
	counts := map[string]int{}
	for _, c := range candidates {
		ref, ok := richRefFromCandidate(c)
		if !ok {
			continue
		}
		key := ref.Kind + "|" + ref.URL + "|" + ref.NodeID + "|" + ref.MinutesID
		if seen[key] {
			continue
		}
		seen[key] = true
		counts[ref.Kind]++
		ref.ID = fmt.Sprintf("%s_%d", ref.Kind, counts[ref.Kind])
		out = append(out, ref)
	}
	return out
}

type richCandidate struct {
	URL       string
	Title     string
	NodeID    string
	MinutesID string
	Source    string
}

func collectRichCandidates(v any) []richCandidate {
	var out []richCandidate
	var walk func(any, string)
	walk = func(x any, source string) {
		switch t := x.(type) {
		case map[string]any:
			title := firstString(t, "title", "name", "fileName", "file_name", "text")
			c := richCandidate{
				URL:       firstString(t, "url", "linkUrl", "linkURL", "link_url", "href", "jumpUrl", "jump_url"),
				Title:     title,
				NodeID:    firstString(t, "nodeId", "nodeID", "node_id", "docId", "doc_id"),
				MinutesID: firstString(t, "taskUuid", "taskUUID", "task_uuid", "minutesId", "minutesID", "minutes_id"),
				Source:    source,
			}
			if c.URL != "" || c.NodeID != "" || c.MinutesID != "" {
				out = append(out, c)
			}
			for k, v := range t {
				switch k {
				case "quotedMessage", "replyMessage", "quoted", "replyToMessage", "quoted_message":
					// Quoted URLs/resources cannot grant current-message rich capabilities.
					continue
				}
				walk(v, k)
			}
		case []any:
			for _, it := range t {
				walk(it, source)
			}
		case string:
			for _, u := range richURLPattern.FindAllString(t, -1) {
				out = append(out, richCandidate{URL: strings.TrimSpace(u), Source: source})
			}
		}
	}
	walk(v, "raw")
	return out
}

func richRefFromCandidate(c richCandidate) (RichRef, bool) {
	ref := RichRef{Title: c.Title, URL: c.URL, NodeID: c.NodeID, MinutesID: c.MinutesID, Source: c.Source}
	if ref.NodeID != "" || isDingDocURL(ref.URL) {
		ref.Kind = "doc"
		if ref.NodeID == "" {
			ref.NodeID = docNodeFromURL(ref.URL)
		}
		return ref, ref.NodeID != "" || ref.URL != ""
	}
	if ref.MinutesID != "" || isMinutesURL(ref.URL) {
		ref.Kind = "minutes"
		if ref.MinutesID == "" {
			ref.MinutesID = minutesIDFromURL(ref.URL)
		}
		return ref, ref.MinutesID != "" || ref.URL != ""
	}
	return RichRef{}, false
}

func isDingDocURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && isHTTPURLScheme(u.Scheme) && matchesURLHost(u.Hostname(), "alidocs.dingtalk.com")
}

func isMinutesURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if isHTTPURLScheme(u.Scheme) && matchesURLHost(u.Hostname(), "shanji.dingtalk.com") {
		return true
	}
	if u.Scheme == "dingtalk" && (strings.Contains(strings.ToLower(u.Path), "flash_minutes") || u.Query().Get("minutesId") != "") {
		return true
	}
	return false
}

func isHTTPURLScheme(scheme string) bool {
	scheme = strings.ToLower(scheme)
	return scheme == "http" || scheme == "https"
}

func matchesURLHost(host, domain string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	domain = strings.ToLower(strings.TrimSuffix(domain, "."))
	return host == domain || strings.HasSuffix(host, "."+domain)
}

func docNodeFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	for _, key := range []string{"nodeId", "node_id", "node"} {
		if v := strings.TrimSpace(u.Query().Get(key)); v != "" {
			return v
		}
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i, p := range parts {
		if p == "nodes" && i+1 < len(parts) {
			return parts[i+1]
		}
	}
	return ""
}

func minutesIDFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	for _, key := range []string{"taskUuid", "task_uuid", "minutesId", "minutes_id", "id"} {
		if v := strings.TrimSpace(u.Query().Get(key)); v != "" {
			return v
		}
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		p := strings.TrimSpace(parts[i])
		if p != "" && p != "pages" && p != "minutes" {
			return p
		}
	}
	return ""
}

func richTextFromJSON(data []byte) (string, string) {
	var root any
	if err := json.Unmarshal(data, &root); err != nil {
		return strings.TrimSpace(string(data)), ""
	}
	title := firstTitle(root)
	text := firstRichText(root)
	if strings.TrimSpace(text) != "" {
		return strings.TrimSpace(text), title
	}
	var parts []string
	collectTextStrings(root, &parts)
	return strings.TrimSpace(strings.Join(parts, "\n")), title
}

func firstTitle(v any) string {
	if m, ok := v.(map[string]any); ok {
		for _, key := range []string{"title", "name", "fileName", "file_name", "subject"} {
			if s := strings.TrimSpace(firstString(m, key)); s != "" {
				return s
			}
		}
		for _, child := range m {
			if s := firstTitle(child); s != "" {
				return s
			}
		}
	}
	for _, child := range asSlice(v) {
		if s := firstTitle(child); s != "" {
			return s
		}
	}
	return ""
}

func firstRichText(v any) string {
	if m, ok := v.(map[string]any); ok {
		for _, key := range []string{"markdown", "content", "text", "transcription", "summary", "todo", "todos", "result"} {
			if s := strings.TrimSpace(stringValue(m[key])); s != "" && !looksLikeJSONOnly(s) {
				return s
			}
		}
		for _, child := range m {
			if s := firstRichText(child); s != "" {
				return s
			}
		}
	}
	return ""
}

func collectTextStrings(v any, out *[]string) {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if strings.Contains(strings.ToLower(k), "token") || strings.Contains(strings.ToLower(k), "url") {
				continue
			}
			collectTextStrings(child, out)
		}
	case []any:
		for _, child := range t {
			collectTextStrings(child, out)
		}
	case string:
		s := strings.TrimSpace(t)
		if s != "" && !looksLikeJSONOnly(s) {
			*out = append(*out, s)
		}
	}
}

func stringValue(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var parts []string
		for _, item := range t {
			if s := stringValue(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		if s := firstString(t, "markdown", "content", "text", "value"); s != "" {
			return s
		}
	}
	return ""
}

func looksLikeJSONOnly(s string) bool {
	s = strings.TrimSpace(s)
	return (strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}")) || (strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]"))
}

func nextTokenFromJSON(data []byte) string {
	var root any
	if err := json.Unmarshal(data, &root); err != nil {
		return ""
	}
	var walk func(any) string
	walk = func(v any) string {
		if m, ok := v.(map[string]any); ok {
			if s := firstString(m, "nextToken", "next_token", "nextPageToken", "cursor"); s != "" {
				return s
			}
			for _, child := range m {
				if s := walk(child); s != "" {
					return s
				}
			}
		}
		for _, child := range asSlice(v) {
			if s := walk(child); s != "" {
				return s
			}
		}
		return ""
	}
	return walk(root)
}

func richSearchResultsFromJSON(kind string, data []byte, limit int) ([]RichSearchResult, error) {
	var root any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, nil
	}
	var results []RichSearchResult
	incompleteCandidates := 0
	var walk func(any)
	walk = func(v any) {
		if len(results) >= limit {
			return
		}
		if m, ok := v.(map[string]any); ok {
			r := RichSearchResult{
				Kind:      kind,
				Title:     firstString(m, "title", "name", "fileName", "file_name"),
				URL:       firstString(m, "url", "linkUrl", "link_url"),
				NodeID:    firstString(m, "nodeId", "nodeID", "node_id", "docId", "doc_id"),
				MinutesID: firstString(m, "taskUuid", "taskUUID", "task_uuid", "minutesId", "minutesID", "minutes_id"),
				UpdatedAt: firstString(m, "updatedAt", "updateTime", "modifiedTime", "gmtModified"),
				Owner:     firstString(m, "owner", "creator", "creatorName", "userName"),
			}
			if kind == "doc" {
				if r.NodeID == "" && isDingDocURL(r.URL) {
					r.NodeID = docNodeFromURL(r.URL)
				}
				if r.NodeID != "" {
					results = append(results, r)
				} else if r.Title != "" {
					incompleteCandidates++
				}
			} else if kind == "minutes" {
				if r.MinutesID == "" && isMinutesURL(r.URL) {
					r.MinutesID = minutesIDFromURL(r.URL)
				}
				if r.MinutesID != "" {
					results = append(results, r)
				} else if r.Title != "" {
					incompleteCandidates++
				}
			}
			for _, child := range m {
				walk(child)
			}
			return
		}
		for _, child := range asSlice(v) {
			walk(child)
		}
	}
	walk(root)
	if len(results) == 0 && incompleteCandidates > 0 {
		if kind == "minutes" {
			return nil, fmt.Errorf("dingtalkdws: minutes search returned candidates without taskUuid or a recognized minutes URL")
		}
		return nil, fmt.Errorf("dingtalkdws: doc search returned candidates without nodeId or a recognized document URL")
	}
	return results, nil
}

func truncateRichText(text string, maxChars int) (string, bool) {
	text = strings.TrimSpace(text)
	if maxChars <= 0 || len([]rune(text)) <= maxChars {
		return text, false
	}
	runes := []rune(text)
	return string(runes[:maxChars]) + "\n...（富媒体内容已截断）", true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch t := v.(type) {
			case string:
				return t
			case float64:
				return strconv.FormatInt(int64(t), 10)
			case json.Number:
				return t.String()
			}
		}
	}
	return ""
}

func firstAny(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v
		}
	}
	return nil
}

func firstBool(m map[string]any, keys ...string) (bool, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch t := v.(type) {
			case bool:
				return t, true
			case float64:
				switch t {
				case 1:
					return true, true
				case 0:
					return false, true
				}
			case string:
				switch strings.ToLower(strings.TrimSpace(t)) {
				case "true", "1", "yes":
					return true, true
				case "false", "0", "no":
					return false, true
				}
			}
		}
	}
	return false, false
}

func firstInt64(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch t := v.(type) {
			case int64:
				return t
			case int:
				return int64(t)
			case float64:
				return int64(t)
			case string:
				n, _ := strconv.ParseInt(t, 10, 64)
				return n
			}
		}
	}
	return 0
}

var reCollapseSpaces = regexp.MustCompile(`\s{2,}`)

// sanitizeSearchQuery replaces characters that the DWS search API cannot handle
// (brackets, parentheses, and other punctuation that trigger server errors)
// with spaces so that word boundaries are preserved.
func sanitizeSearchQuery(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsSpace(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	return strings.TrimSpace(reCollapseSpaces.ReplaceAllString(b.String(), " "))
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

func path(v any, keys ...string) any {
	cur := v
	for _, k := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[k]
	}
	return cur
}

func asSlice(v any) []any {
	if v == nil {
		return nil
	}
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}
