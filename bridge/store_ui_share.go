package bridge

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
)

type uiInvitation struct {
	instanceID string
	guestID    string
	token      string
	paths      []string
}

func readUIInvitation(row *sql.Row) (*uiInvitation, error) {
	var invite uiInvitation
	var paths []byte
	err := row.Scan(&invite.instanceID, &invite.guestID, &invite.token, &paths)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(paths, &invite.paths); err != nil {
		return nil, err
	}
	return &invite, nil
}

func (s *Store) uiInvitationByToken(token string) (*uiInvitation, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return nil, err
	}
	defer unlock()
	return readUIInvitation(db.db.QueryRow("SELECT instance_id,guest_id,token,public_paths FROM console_ui_invitations WHERE token=?", token))
}

func (s *Store) revokeUIInvitation(id string) error {
	db, unlock, err := s.lockDB()
	if err != nil {
		return err
	}
	defer unlock()
	_, err = db.db.Exec("DELETE FROM console_ui_invitations WHERE instance_id=?", id)
	return err
}

func newUIShareToken() (string, error) {
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(nonce[:]), nil
}

// 仅在预览版本仍是当前版本时创建。范围相同沿用原链接，改变后更换邀请和参与者空间。
func (s *Store) uiInvitation(u *UISurface, paths []string, create bool, draftToken string) (*uiInvitation, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return nil, err
	}
	defer unlock()
	var version int
	err = db.db.QueryRow("SELECT version FROM console_surfaces WHERE instance_id=?", u.InstanceID).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, uiGone()
	}
	if err != nil {
		return nil, err
	}
	if version != u.Version {
		return nil, uiConflict()
	}
	old, err := readUIInvitation(db.db.QueryRow("SELECT instance_id,guest_id,token,public_paths FROM console_ui_invitations WHERE instance_id=?", u.InstanceID))
	if err != nil || !create || old != nil && slices.Equal(old.paths, paths) {
		return old, err
	}
	if draftToken == "" {
		draftToken, err = newUIShareToken()
		if err != nil {
			return nil, err
		}
	}
	invite := &uiInvitation{instanceID: u.InstanceID, guestID: rand.Text(), token: draftToken, paths: paths}
	raw, err := json.Marshal(paths)
	if err != nil {
		return nil, err
	}
	_, err = db.db.Exec(`INSERT INTO console_ui_invitations(instance_id,guest_id,token,public_paths) VALUES(?,?,?,?)
 ON CONFLICT(instance_id) DO UPDATE SET guest_id=excluded.guest_id,token=excluded.token,public_paths=excluded.public_paths`,
		u.InstanceID, invite.guestID, invite.token, string(raw))
	return invite, err
}

// 检查准确路径，不允许授权 /info/name 后顺带返回 /info 的其他字段。
func (i *uiInvitation) view(u *UISurface) (*UISurface, error) {
	shown, paths, err := publicUI(u)
	if err != nil {
		return nil, err
	}
	for _, path := range paths {
		if !slices.Contains(i.paths, path) {
			return nil, uiInvalid("新增公开字段前请撤销分享，调整后重新确认")
		}
	}
	shown.Submission = u.Submission
	return shown, nil
}

// 邀请解析与请求体读完之间可能已撤销。先复核邀请，再查历史回执。
// 本人或轮次修改公共题面时，在同一事务内确认它仍符合已授权的公开范围。
func checkUIInvitation(tx *sql.Tx, u *UISurface, action *uiAction) error {
	if u.Version == 0 || len(u.Messages) == 0 {
		return nil
	}
	if action != nil && action.guestID != "" {
		var active bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM console_ui_invitations WHERE instance_id=? AND guest_id=?)", u.InstanceID, action.guestID).Scan(&active); err != nil {
			return err
		}
		if !active {
			return uiGone()
		}
		return nil
	}
	invite, err := readUIInvitation(tx.QueryRow("SELECT instance_id,guest_id,token,public_paths FROM console_ui_invitations WHERE instance_id=?", u.InstanceID))
	if err != nil || invite == nil {
		return err
	}
	if u.mcpChanged {
		return httpError{status: 409, msg: "更换应用前请先撤销分享"}
	}
	if _, err = invite.view(u); err != nil {
		return httpError{status: 409, msg: "修改超出已确认的公开范围，请先撤销分享"}
	}
	return nil
}
