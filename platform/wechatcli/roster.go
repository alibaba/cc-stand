package wechatcli

import "context"

// RoomMember keeps room-only display names separate from account-wide
// nicknames and remarks. A failed contact lookup cannot erase a saved remark.
type RoomMember struct {
	ID           string `json:"id"`
	NickName     string `json:"nickName,omitempty"`
	DisplayName  string `json:"displayName,omitempty"`
	Remark       string `json:"remark,omitempty"`
	Avatar       string `json:"avatar,omitempty"`
	ContactKnown bool   `json:"contactKnown,omitempty"`
}

func (a *Adapter) RoomMembers(ctx context.Context, account, room string) ([]RoomMember, error) {
	var members []RoomMember
	err := a.call(ctx, account, &members, "groups", "members", "--chat-id", room)
	return members, err
}
