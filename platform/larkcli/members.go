package larkcli

import (
	"context"
	"time"

	p "github.com/alibaba/cc-stand/platform"
)

type memberCache struct {
	expires time.Time
	names   map[string]string
	avatars map[string]string
}

func (a *Adapter) memberNames(ctx context.Context, s p.Source, self string) memberCache {
	key := p.AccountKey(p.AccountKey(s.Profile, self), s.ConversationID)
	a.mu.Lock()
	cached := a.members[key]
	a.mu.Unlock()
	if time.Now().Before(cached.expires) {
		return cached
	}
	names := map[string]string{}
	avatars := map[string]string{}
	err := pages(func(token string) (pagination, error) {
		args := []string{"im", "+chat-members-list", "--as", "user", "--chat-id", s.ConversationID, "--member-id-type", "open_id"}
		if token != "" {
			args = append(args, "--page-token", token)
		}
		var page struct {
			pagination
			Bots []struct {
				ID    string `json:"member_id"`
				AppID string `json:"app_id"`
				Name  string
			}
			Users []struct {
				ID     string `json:"member_id"`
				Name   string
				Avatar string
				URL    string `json:"avatar_url"`
			}
		}
		if e := a.call(ctx, s.Profile, "", &page, args...); e != nil {
			return pagination{}, e
		}
		for _, u := range page.Users {
			if openID.MatchString(u.ID) && u.Name != "" {
				names[u.ID] = u.Name
				avatars[u.ID] = firstNonEmpty(u.URL, u.Avatar)
			}
		}
		for _, bot := range page.Bots {
			if bot.AppID != "" {
				names["app:"+bot.AppID] = bot.Name
			}
			if bot.ID != "" {
				names["app:"+bot.ID] = bot.Name
			}
		}
		return page.pagination, nil
	})
	if err != nil {
		// A missing scope or rate limit must not cause a lookup per message.
		if cached.names != nil {
			return cached
		}
		return memberCache{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.members == nil {
		a.members = map[string]memberCache{}
	}
	a.members[key] = memberCache{time.Now().Add(10 * time.Minute), names, avatars}
	return a.members[key]
}
