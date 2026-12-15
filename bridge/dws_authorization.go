package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

const dwsAuthorizationNotCheckedMessage = "行为授权状态不检测；需要时可按 profile 手动授权"

func dwsAuthorizationPrerequisiteSummary(authenticated, versionOK bool) DWSAuthorizationSummary {
	summary := DWSAuthorizationSummary{
		State:                 "unavailable",
		Login:                 "required",
		OrganizationPolicy:    "unknown",
		ApplicationPermission: "unknown",
		BehaviorAuthorization: "unknown",
	}
	if authenticated {
		summary.Login = "ready"
	}
	if authenticated && !versionOK {
		summary.Message = fmt.Sprintf("DWS 行为授权需要 %s 或更高版本", dingtalkdws.MinimumVersion)
	}
	return summary
}

func dwsAuthorizationReadySummary(profileCount int) DWSAuthorizationSummary {
	return DWSAuthorizationSummary{
		State:                 "available",
		ProfileCount:          profileCount,
		Login:                 "ready",
		OrganizationPolicy:    "unknown",
		ApplicationPermission: "unknown",
		BehaviorAuthorization: "unknown",
		Message:               dwsAuthorizationNotCheckedMessage,
	}
}

func newDWSAdapter(cfg *dingconfig.Config) *dingtalkdws.Adapter {
	pcfg := cfg.Platforms["dingtalkdws"]
	opts := make(map[string]any, len(pcfg.Options)+1)
	for key, value := range pcfg.Options {
		opts[key] = value
	}
	opts["dws_bin"] = dwsBinFromConfig(cfg)
	return dingtalkdws.New(opts)
}

// dwsAuthorizationDetails returns profile management data only. It never
// calls PAT plan or grant commands; authorization is an explicit POST-only
// action while GET/status/health remain zero-write and zero-PAT-probe.
func dwsAuthorizationDetails(ctx context.Context, cfg *dingconfig.Config) DWSAuthorizationDetails {
	bin := dwsBinFromConfig(cfg)
	if !dingtalkdws.ExecutableExists(bin) {
		return emptyDWSAuthorizationDetails(dwsAuthorizationPrerequisiteSummary(false, false))
	}
	checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	authenticated, err := dingtalkdws.AuthStatus(checkCtx, bin)
	if err != nil || !authenticated {
		return emptyDWSAuthorizationDetails(dwsAuthorizationPrerequisiteSummary(false, false))
	}
	version, err := dingtalkdws.Version(checkCtx, bin)
	if err != nil {
		return emptyDWSAuthorizationDetails(dwsAuthorizationPrerequisiteSummary(true, false))
	}
	if !dingtalkdws.VersionAtLeast(dingtalkdws.VersionString(version), dingtalkdws.MinimumVersion) {
		return emptyDWSAuthorizationDetails(dwsAuthorizationPrerequisiteSummary(true, false))
	}
	return collectDWSProfiles(checkCtx, newDWSAdapter(cfg), cfg)
}

func emptyDWSAuthorizationDetails(summary DWSAuthorizationSummary) DWSAuthorizationDetails {
	return DWSAuthorizationDetails{
		Summary:  summary,
		Profiles: make([]DWSAuthorizationProfile, 0),
	}
}

func collectDWSProfiles(ctx context.Context, adapter *dingtalkdws.Adapter, cfg *dingconfig.Config) DWSAuthorizationDetails {
	managed, err := adapter.ManagedProfiles(ctx)
	if err != nil {
		details := emptyDWSAuthorizationDetails(dwsAuthorizationPrerequisiteSummary(true, true))
		details.Summary.Message = err.Error()
		return details
	}
	details := DWSAuthorizationDetails{
		Summary:  dwsAuthorizationReadySummary(len(managed)),
		Profiles: make([]DWSAuthorizationProfile, 0, len(managed)),
	}
	for _, item := range managed {
		referenceCount := dwsProfileReferenceCount(cfg, item)
		details.Profiles = append(details.Profiles, DWSAuthorizationProfile{
			Profile:                 item.Selector,
			CorpID:                  item.CorpID,
			Organization:            item.Organization,
			Account:                 item.Account,
			Status:                  item.Status,
			Active:                  item.Status == "active",
			Primary:                 item.Primary,
			Current:                 item.Current,
			ExactProfile:            item.Exact,
			Deletable:               item.Deletable && referenceCount == 0,
			ReferencedSubscriptions: referenceCount,
			State:                   "available",
			Items:                   make([]dingtalkdws.AuthorizationItem, 0),
			SelectedScopes:          make([]string, 0),
			SkippedScopes:           make([]string, 0),
			PendingScopes:           make([]string, 0),
		})
	}
	return details
}

func dwsProfileReferenceCount(cfg *dingconfig.Config, profile dingtalkdws.ManagedProfile) int {
	if cfg == nil {
		return 0
	}
	count := 0
	for _, subscription := range cfg.Subscriptions {
		if subscription.Platform != "dingtalkdws" {
			continue
		}
		selector := strings.TrimSpace(subscription.Source.Profile)
		if (profile.Primary && selector == "") || selector == profile.CorpID || selector == profile.Selector {
			count++
		}
	}
	return count
}

func (s *Server) handleDWSAuthorization(_ http.ResponseWriter, r *http.Request) (any, error) {
	switch r.Method {
	case http.MethodGet:
		return dwsAuthorizationDetails(r.Context(), s.configSnapshot()), nil
	case http.MethodPost:
		return s.grantDWSAuthorization(r)
	default:
		return nil, methodNotAllowed()
	}
}

func (s *Server) grantDWSAuthorization(r *http.Request) (any, error) {
	var body struct {
		Profile   string `json:"profile"`
		GrantType string `json:"grant_type"`
		Confirmed bool   `json:"confirmed"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "DWS 授权请求格式无效"}
	}
	if !body.Confirmed {
		return nil, httpError{status: http.StatusBadRequest, msg: "必须先确认 DWS 授权风险说明"}
	}
	if body.GrantType != dingtalkdws.AuthorizationGrantTypePermanent {
		return nil, httpError{status: http.StatusBadRequest, msg: "grant_type 只允许 permanent"}
	}
	bodyProfile := strings.TrimSpace(body.Profile)
	if bodyProfile == "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "DWS 授权必须指定 profile"}
	}

	cfg := s.configSnapshot()
	adapter := newDWSAdapter(cfg)
	profiles, err := adapter.ManagedProfiles(r.Context())
	if err != nil {
		return nil, httpError{status: http.StatusConflict, msg: err.Error()}
	}
	var target *dingtalkdws.ManagedProfile
	for index := range profiles {
		if profiles[index].Selector == bodyProfile && profiles[index].Status == "active" && profiles[index].Exact {
			target = &profiles[index]
			break
		}
	}
	if target == nil {
		return nil, httpError{status: http.StatusConflict, msg: "DWS profile 已变化或不可用；请刷新后重新确认"}
	}

	grantCtx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	result, grantErr := adapter.GrantRecommendedAuthorization(grantCtx, target.Selector)
	profileResult := DWSAuthorizationGrantProfileResult{
		Profile:      target.Selector,
		Organization: target.Organization,
		Scopes:       make([]string, 0),
	}
	responseStatus := "completed"
	if grantErr != nil {
		profileResult.Status = "failed"
		profileResult.Message = grantErr.Error()
		responseStatus = "partial"
	} else {
		profileResult.Status = result.Status
		profileResult.Code = result.Code
		profileResult.Message = result.Message
		profileResult.AuthorizationURL = result.AuthorizationURL
		if result.Status == "pending" {
			responseStatus = "pending"
		}
	}
	return DWSAuthorizationGrantResponse{
		Status:  responseStatus,
		Results: []DWSAuthorizationGrantProfileResult{profileResult},
		Details: dwsAuthorizationDetails(r.Context(), cfg),
	}, nil
}

func (s *Server) handleDWSProfileDelete(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		Profile   string `json:"profile"`
		Confirmed bool   `json:"confirmed"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "DWS profile 删除请求格式无效"}
	}
	if !body.Confirmed {
		return nil, httpError{status: http.StatusBadRequest, msg: "必须先确认删除 DWS profile"}
	}
	bodyProfile := strings.TrimSpace(body.Profile)
	if bodyProfile == "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "必须指定要删除的 DWS profile"}
	}

	cfg := s.configSnapshot()
	adapter := newDWSAdapter(cfg)
	profiles, err := adapter.ManagedProfiles(r.Context())
	if err != nil {
		return nil, httpError{status: http.StatusConflict, msg: err.Error()}
	}
	var target *dingtalkdws.ManagedProfile
	for index := range profiles {
		if profiles[index].Selector == bodyProfile {
			target = &profiles[index]
			break
		}
	}
	if target == nil || !target.Deletable {
		return nil, httpError{status: http.StatusConflict, msg: "DWS profile 已变化或不是可删除的精确账号；请刷新后重试"}
	}
	if count := dwsProfileReferenceCount(cfg, *target); count > 0 {
		return nil, httpError{status: http.StatusConflict, msg: fmt.Sprintf("该 profile 仍被 %d 个订阅使用；请先删除或迁移这些订阅", count)}
	}

	deleteCtx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	if err := adapter.DeleteProfile(deleteCtx, target.Selector); err != nil {
		return nil, httpError{status: http.StatusConflict, msg: err.Error()}
	}
	s.engine.RefreshDWSProfiles()
	return DWSProfileDeleteResponse{
		Status:  "deleted",
		Details: dwsAuthorizationDetails(r.Context(), cfg),
	}, nil
}

// handleDWSCrossOrgAuthorization grants the cross-organization data
// authorization that lets DWS read conversations owned by another organization,
// then unblocks the subscriptions that were quarantined for lacking it.
//
// The DWS grant is account-scoped (`--all`), not conversation-scoped, so the
// console must collect an explicit confirmation before calling this endpoint.
func (s *Server) handleDWSCrossOrgAuthorization(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var body struct {
		SubscriptionID string `json:"subscription_id"`
		Profile        string `json:"profile"`
		GrantType      string `json:"grant_type"`
		TTL            string `json:"ttl"`
		Confirmed      bool   `json:"confirmed"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "跨组织授权请求格式无效"}
	}
	if !body.Confirmed {
		return nil, httpError{status: http.StatusBadRequest, msg: "跨组织授权对整个账号生效，必须先确认风险说明"}
	}
	grantType := strings.TrimSpace(body.GrantType)
	if grantType != dingtalkdws.CrossOrgGrantTypeTimed && grantType != dingtalkdws.CrossOrgGrantTypePermanent {
		return nil, httpError{status: http.StatusBadRequest, msg: "grant_type 只允许 timed 或 permanent"}
	}
	ttl := strings.TrimSpace(body.TTL)
	if grantType == dingtalkdws.CrossOrgGrantTypeTimed {
		normalized, _, err := dingtalkdws.NormalizeCrossOrgTTL(ttl)
		if err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: err.Error()}
		}
		ttl = normalized
	} else {
		ttl = ""
	}

	cfg := s.configSnapshot()
	// A subscription pins the organization whose authorization is missing, so it
	// takes precedence over an explicit profile: the tag stored on the
	// subscription is the one the quarantine rows were written with. The blank
	// primary tag is resolved to its exact account below.
	profileTag := strings.TrimSpace(body.Profile)
	subscriptionID := strings.TrimSpace(body.SubscriptionID)
	if subscriptionID != "" {
		found := false
		for _, sub := range cfg.Subscriptions {
			if sub.ID != subscriptionID {
				continue
			}
			profileTag = strings.TrimSpace(sub.Source.Profile)
			found = true
			break
		}
		if !found {
			return nil, httpError{status: http.StatusNotFound, msg: "订阅不存在"}
		}
	}

	adapter := newDWSAdapter(cfg)
	profiles, err := adapter.ManagedProfiles(r.Context())
	if err != nil {
		return nil, httpError{status: http.StatusConflict, msg: err.Error()}
	}
	target := resolveCrossOrgTarget(profiles, profileTag)
	if target == nil {
		return nil, httpError{status: http.StatusConflict, msg: "DWS 账号已变化或不可用；请刷新后重新确认"}
	}

	grantCtx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	result, grantErr := adapter.GrantCrossOrgDataAuth(grantCtx, target.Selector, grantType, ttl)
	if grantErr != nil {
		return nil, httpError{status: http.StatusConflict, msg: grantErr.Error()}
	}

	response := DWSCrossOrgAuthorizationResponse{
		Status:       result.Status,
		Profile:      target.Selector,
		Organization: target.Organization,
		GrantType:    result.GrantType,
		TTL:          result.TTL,
		ExpiresAt:    result.ExpiresAt,
		Message:      result.Message,
	}
	// The grant covers the whole account, so lift every quarantine recorded for
	// it — matching all three spellings a subscription may use, and no other
	// account, whose subscriptions this grant does not unblock. Clear... always
	// returns a non-nil slice, matching the spec's non-optional string[].
	response.ResolvedSubscriptions = s.engine.ClearCrossOrgIngestQuarantine(CrossOrgProfileTarget{
		Selector: target.Selector,
		CorpID:   target.CorpID,
		Primary:  target.Primary,
	}, time.Now())
	// If the caller named a subscription that still carries an active cross-org
	// issue yet the account-scoped clear did not cover it, its stored profile tag
	// has drifted from the account we just granted (e.g. a rebind moved it). The
	// request still succeeds, but a bare "200 + empty resolved_subscriptions"
	// would hide that the row the caller cared about was not lifted.
	if subscriptionID != "" && !slices.Contains(response.ResolvedSubscriptions, subscriptionID) {
		if issue, ok := s.engine.store.SubscriptionIngestIssue(subscriptionID); ok && issue.Active() &&
			issue.Kind == SubscriptionIngestIssueCrossOrgUnauthorized {
			slog.Warn("cross-org grant did not clear the requested subscription; its profile tag no longer matches this account",
				"subscription", subscriptionID,
				"issue_profile", issue.Profile,
				"granted_account", target.Selector,
			)
		}
	}
	// Replay in the background: PollOnce waits on a context-unaware mutex, so a
	// cycle that is already running would hold this request open well past its own
	// timeout.
	response.ReplayScheduled = s.engine.SchedulePostGrantReplay()
	return response, nil
}
