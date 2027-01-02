package platform

import (
	"context"
	"strings"
)

// ConversationDirectory exposes the searchable subset of an indexed directory.
type ConversationDirectory struct {
	List func(context.Context) ([]ActiveConversation, error)
}

func (d ConversationDirectory) TopConversations(ctx context.Context, n int, excludeMuted bool) ([]ActiveConversation, error) {
	rows, e := d.List(ctx)
	if n > 0 && n < len(rows) {
		rows = rows[:n]
	}
	return rows, e
}
func (d ConversationDirectory) SearchPeople(ctx context.Context, q string, n int) (out []Contact, err error) {
	rows, e := d.List(ctx)
	if e != nil {
		return nil, e
	}
	for _, r := range rows {
		if r.Source.Type == "user" && strings.Contains(strings.ToLower(r.Title), strings.ToLower(q)) {
			out = append(out, Contact{Name: r.Title, UserID: r.Source.TargetOpenID, Profile: r.Source.Profile})
			if len(out) == n {
				break
			}
		}
	}
	return
}
func (d ConversationDirectory) SearchGroups(ctx context.Context, q string, n int) (out []Group, err error) {
	rows, e := d.List(ctx)
	if e != nil {
		return nil, e
	}
	for _, r := range rows {
		if r.Source.Type != "user" && strings.Contains(strings.ToLower(r.Title), strings.ToLower(q)) {
			out = append(out, Group{Title: r.Title, OpenConversationID: r.ID, Profile: r.Source.Profile})
			if len(out) == n {
				break
			}
		}
	}
	return
}
