package bridge

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"cc-stand/dingconfig"
	"cc-stand/platform/dingtalkdws"
)

const (
	subscriptionCategoriesTTL          = 5 * time.Minute
	subscriptionCategoriesProbeTimeout = 25 * time.Second
	subscriptionCategoriesErrorMessage = "读取钉钉会话分组失败，显示上次结果；稍后重试可刷新"
	subscriptionCategoryDefaultTitle   = "未命名分组"
	subscriptionCategoriesRefreshQuery = "refresh"
)

// SubscriptionCategoryGroup is one DingTalk custom conversation group in the
// sidebar's read-only grouping API. ID is profile-scoped and keyed by
// CategoryID, never by title (DWS allows duplicate category titles).
type SubscriptionCategoryGroup struct {
	ID              string   `json:"id"`
	Title           string   `json:"title"`
	Organization    string   `json:"organization,omitempty"`
	Profile         string   `json:"profile"`
	SubscriptionIDs []string `json:"subscription_ids"`
}

// SubscriptionCategoriesResponse is the sidebar grouping projection. Groups
// include only profile metadata; UngroupedSubscriptionIDs lists every
// subscription that maps to no DingTalk category (or a non-DWS platform).
type SubscriptionCategoriesResponse struct {
	Groups                   []SubscriptionCategoryGroup `json:"groups"`
	UngroupedSubscriptionIDs []string                    `json:"ungrouped_subscription_ids"`
	SyncedAt                 time.Time                   `json:"synced_at"`
	Stale                    bool                        `json:"stale,omitempty"`
	Warning                  string                      `json:"warning,omitempty"`
}

func (s *Server) handleDWSSubscriptionCategories(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	refresh := r.URL.Query().Get(subscriptionCategoriesRefreshQuery)
	force := refresh == "1" || strings.EqualFold(refresh, "true")
	return s.subscriptionCategories(r.Context(), force)
}

func (s *Server) subscriptionCategories(ctx context.Context, force bool) (*SubscriptionCategoriesResponse, error) {
	s.subscriptionCategoriesMu.Lock()
	defer s.subscriptionCategoriesMu.Unlock()

	cfg := s.configSnapshot()
	if !force && s.subscriptionCategoriesLoaded && time.Since(s.subscriptionCategoriesAt) < subscriptionCategoriesTTL {
		response := buildSubscriptionCategoriesResponse(cfg.Subscriptions, s.subscriptionCategoryMemberships)
		response.SyncedAt = s.subscriptionCategoriesAt
		return &response, nil
	}
	if len(cfg.Subscriptions) == 0 {
		response := SubscriptionCategoriesResponse{
			Groups:                   make([]SubscriptionCategoryGroup, 0),
			UngroupedSubscriptionIDs: make([]string, 0),
			SyncedAt:                 time.Now(),
		}
		return &response, nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, subscriptionCategoriesProbeTimeout)
	defer cancel()
	memberships, err := newDWSAdapter(cfg).ListProfileConversationCategories(probeCtx)
	if err != nil {
		slog.Warn("subscription categories refresh failed", "error", err)
		if s.subscriptionCategoriesLoaded {
			response := buildSubscriptionCategoriesResponse(cfg.Subscriptions, s.subscriptionCategoryMemberships)
			response.SyncedAt = s.subscriptionCategoriesAt
			response.Stale = true
			response.Warning = subscriptionCategoriesErrorMessage
			return &response, nil
		}
		return nil, httpError{
			status: http.StatusBadGateway,
			msg:    "读取钉钉会话分组失败：" + err.Error(),
		}
	}
	now := time.Now()
	s.subscriptionCategoryMemberships = memberships
	s.subscriptionCategoriesAt = now
	s.subscriptionCategoriesLoaded = true
	response := buildSubscriptionCategoriesResponse(cfg.Subscriptions, memberships)
	response.SyncedAt = now
	return &response, nil
}

func buildSubscriptionCategoriesResponse(
	subscriptions []dingconfig.SubscriptionConfig,
	memberships []dingtalkdws.ProfileConversationCategories,
) SubscriptionCategoriesResponse {
	groups := make([]SubscriptionCategoryGroup, 0)
	groupIndex := make(map[string]int)
	for _, membership := range memberships {
		profileKey := categoryProfileKey(membership)
		for _, category := range membership.Categories {
			title := strings.TrimSpace(category.Title)
			if title == "" {
				title = subscriptionCategoryDefaultTitle
			}
			groupID := fmt.Sprintf("%s:%d", profileKey, category.CategoryID)
			if _, exists := groupIndex[groupID]; exists {
				continue
			}
			groupIndex[groupID] = len(groups)
			groups = append(groups, SubscriptionCategoryGroup{
				ID:              groupID,
				Title:           title,
				Organization:    membership.Organization,
				Profile:         membership.Profile,
				SubscriptionIDs: make([]string, 0),
			})
		}
	}
	ungrouped := make([]string, 0)
	for _, sub := range subscriptions {
		platform := strings.TrimSpace(sub.Platform)
		if platform == "" {
			platform = "dingtalkdws"
		}
		if platform != "dingtalkdws" {
			ungrouped = append(ungrouped, sub.ID)
			continue
		}
		membership := findProfileConversationCategories(memberships, sub.Source.Profile)
		conversationID := subscriptionConversationID(sub)
		if membership == nil || conversationID == "" {
			ungrouped = append(ungrouped, sub.ID)
			continue
		}
		categoryIDs := membership.ConversationCategoryIDs[conversationID]
		profileKey := categoryProfileKey(*membership)
		matched := false
		for _, categoryID := range categoryIDs {
			groupID := fmt.Sprintf("%s:%d", profileKey, categoryID)
			index, ok := groupIndex[groupID]
			if !ok {
				continue
			}
			groups[index].SubscriptionIDs = append(groups[index].SubscriptionIDs, sub.ID)
			matched = true
		}
		if !matched {
			ungrouped = append(ungrouped, sub.ID)
		}
	}
	for index := range groups {
		sort.Strings(groups[index].SubscriptionIDs)
	}
	sort.Strings(ungrouped)
	return SubscriptionCategoriesResponse{
		Groups:                   groups,
		UngroupedSubscriptionIDs: ungrouped,
	}
}

func categoryProfileKey(membership dingtalkdws.ProfileConversationCategories) string {
	if selector := strings.TrimSpace(membership.Selector); selector != "" {
		return selector
	}
	if profile := strings.TrimSpace(membership.Profile); profile != "" {
		return profile
	}
	return "default"
}

func subscriptionConversationID(sub dingconfig.SubscriptionConfig) string {
	if conversationID := strings.TrimSpace(sub.Source.ConversationID); conversationID != "" {
		return conversationID
	}
	if strings.TrimSpace(sub.Source.Type) == "group" {
		return strings.TrimSpace(sub.Source.Target)
	}
	return ""
}

func findProfileConversationCategories(
	memberships []dingtalkdws.ProfileConversationCategories,
	rawProfile string,
) *dingtalkdws.ProfileConversationCategories {
	raw := strings.TrimSpace(rawProfile)
	for index := range memberships {
		if strings.TrimSpace(memberships[index].Profile) == raw {
			return &memberships[index]
		}
	}
	if raw == "" {
		return nil
	}
	for index := range memberships {
		if strings.TrimSpace(memberships[index].Selector) == raw {
			return &memberships[index]
		}
	}
	corpID := profileCorpID(raw)
	if corpID == "" {
		return nil
	}
	for index := range memberships {
		selectorCorpID := profileCorpID(memberships[index].Selector)
		profileCorpIDValue := profileCorpID(memberships[index].Profile)
		if selectorCorpID == corpID || profileCorpIDValue == corpID {
			return &memberships[index]
		}
	}
	return nil
}

func profileCorpID(value string) string {
	trimmed := strings.TrimSpace(value)
	corpID, _, found := strings.Cut(trimmed, ":")
	if !found {
		return trimmed
	}
	return strings.TrimSpace(corpID)
}
