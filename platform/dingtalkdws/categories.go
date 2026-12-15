package dingtalkdws

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// ConversationCategory is one DingTalk custom conversation group. Identity is
// CategoryID because DingTalk allows duplicate titles within one account.
type ConversationCategory struct {
	CategoryID int64  `json:"category_id"`
	Title      string `json:"title"`
}

// ProfileConversationCategories is the read-only view of one DWS account's
// conversation categories and their conversation memberships.
type ProfileConversationCategories struct {
	Profile                 string                 `json:"profile"`
	Selector                string                 `json:"selector"`
	Organization            string                 `json:"organization"`
	Categories              []ConversationCategory `json:"categories"`
	ConversationCategoryIDs map[string][]int64     `json:"conversation_category_ids"`
	PinnedConversationIDs   []string               `json:"pinned_conversation_ids"`
}

func (a *Adapter) activeCategoryProfiles(ctx context.Context) ([]ActiveProfile, error) {
	if a.DiscoverProfiles {
		return a.ActiveProfiles(ctx)
	}
	profiles, err := a.configuredProfiles(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]ActiveProfile, 0, len(profiles))
	for _, profile := range profiles {
		selector := strings.TrimSpace(profile)
		result = append(result, ActiveProfile{
			Selector:     selector,
			Profile:      a.sourceTagForProfile(selector),
			Organization: "组织名称不可用",
		})
	}
	return result, nil
}

// ListProfileConversationCategories reads DingTalk custom conversation
// categories for every active profile and their conversation membership. All
// DWS calls are read-only.
func (a *Adapter) ListProfileConversationCategories(ctx context.Context) ([]ProfileConversationCategories, error) {
	profiles, err := a.activeCategoryProfiles(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]ProfileConversationCategories, 0, len(profiles))
	for _, profile := range profiles {
		worker := a.withProfile(profile.Selector)
		categories, memberships, pinned, err := worker.listProfileConversationCategories(ctx)
		if err != nil {
			return nil, fmt.Errorf("profile %q: %w", profile.Profile, err)
		}
		result = append(result, ProfileConversationCategories{
			Profile:                 profile.Profile,
			Selector:                profile.Selector,
			Organization:            profile.Organization,
			Categories:              categories,
			ConversationCategoryIDs: memberships,
			PinnedConversationIDs:   pinned,
		})
	}
	return result, nil
}

func (a *Adapter) listProfileConversationCategories(ctx context.Context) ([]ConversationCategory, map[string][]int64, []string, error) {
	out, err := a.run(ctx, "chat", "category", "list", "--format", "json")
	if err != nil {
		return nil, nil, nil, fmt.Errorf("读取 DWS 会话分组失败: %w", err)
	}
	var response struct {
		Success bool `json:"success"`
		Result  struct {
			Categories []struct {
				CategoryID int64  `json:"categoryId"`
				Title      string `json:"title"`
			} `json:"categories"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &response); err != nil || !response.Success {
		return nil, nil, nil, fmt.Errorf("DWS 会话分组响应格式无效")
	}
	categories := make([]ConversationCategory, 0, len(response.Result.Categories))
	for _, raw := range response.Result.Categories {
		if raw.CategoryID == 0 {
			continue
		}
		categories = append(categories, ConversationCategory{
			CategoryID: raw.CategoryID,
			Title:      strings.TrimSpace(raw.Title),
		})
	}
	conversationIDs, err := a.listCategoryConversationIDs(ctx, categories)
	if err != nil {
		return nil, nil, nil, err
	}
	memberships := make(map[string][]int64)
	for index, ids := range conversationIDs {
		categoryID := categories[index].CategoryID
		for _, conversationID := range ids {
			memberships[conversationID] = append(memberships[conversationID], categoryID)
		}
	}
	pinned, err := a.listPinnedConversationIDs(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	return categories, memberships, pinned, nil
}

func (a *Adapter) listPinnedConversationIDs(ctx context.Context) ([]string, error) {
	out, err := a.run(ctx, "chat", "list-top-conversations", "--limit", "1000", "--format", "json")
	if err != nil {
		return nil, fmt.Errorf("读取 DWS 置顶会话失败: %w", err)
	}
	var response struct {
		Success bool `json:"success"`
		Result  struct {
			Conversations []struct {
				OpenConversationID string `json:"openConversationId"`
			} `json:"conversations"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &response); err != nil || !response.Success {
		return nil, fmt.Errorf("DWS 置顶会话响应格式无效")
	}
	seen := make(map[string]struct{}, len(response.Result.Conversations))
	ids := make([]string, 0, len(response.Result.Conversations))
	for _, conversation := range response.Result.Conversations {
		id := strings.TrimSpace(conversation.OpenConversationID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids, nil
}

func (a *Adapter) listCategoryConversationIDs(ctx context.Context, categories []ConversationCategory) ([][]string, error) {
	results := make([][]string, len(categories))
	errs := make([]error, len(categories))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for index, category := range categories {
		wg.Add(1)
		go func(index int, categoryID int64) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				errs[index] = ctx.Err()
				return
			}
			ids, err := a.listCategoryConversationIDsOnce(ctx, categoryID)
			if err != nil {
				errs[index] = err
				return
			}
			results[index] = ids
		}(index, category.CategoryID)
	}
	wg.Wait()
	for index, err := range errs {
		if err != nil {
			return nil, fmt.Errorf("读取分组 %d 的会话失败: %w", categories[index].CategoryID, err)
		}
	}
	return results, nil
}

func (a *Adapter) listCategoryConversationIDsOnce(ctx context.Context, categoryID int64) ([]string, error) {
	out, err := a.run(ctx, "chat", "category", "list-conversations",
		"--category-id", fmt.Sprintf("%d", categoryID),
		"--format", "json",
	)
	if err != nil {
		return nil, err
	}
	var response struct {
		Success bool `json:"success"`
		Result  struct {
			Conversations []struct {
				OpenConversationID string `json:"openConversationId"`
			} `json:"conversations"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &response); err != nil || !response.Success {
		return nil, fmt.Errorf("DWS 分组会话响应格式无效")
	}
	seen := make(map[string]struct{}, len(response.Result.Conversations))
	ids := make([]string, 0, len(response.Result.Conversations))
	for _, conversation := range response.Result.Conversations {
		id := strings.TrimSpace(conversation.OpenConversationID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids, nil
}
