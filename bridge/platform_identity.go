package bridge

import (
	"context"
	"log/slog"
	"strings"

	platformapi "github.com/alibaba/cc-stand/platform"
)

func (e *Engine) selfInfoForPlatform(instance, account string) *platformapi.SelfInfo {
	if instance == "" || instance == "dingtalkdws" {
		return e.selfInfoForProfile(account)
	}
	if adapter := e.dwsAdapterFor(instance); adapter != nil {
		account = adapter.CachedProfileTag(account)
	}
	return e.store.PlatformSelfInfo(platformapi.AccountKey(instance, strings.TrimSpace(account)))
}
func (e *Engine) ensurePlatformIdentity(ctx context.Context, instance, account string, adapter platformapi.Transport) {
	if e.selfInfoForPlatform(instance, account).HasIdentity() {
		return
	}
	reader, ok := adapter.(platformapi.IdentityReader)
	if !ok {
		return
	}
	info, err := reader.Identity(ctx, account)
	if err != nil || !info.HasIdentity() {
		return
	}
	if instance == "" || instance == "dingtalkdws" {
		err = e.saveProfileSelfInfo(account, info)
	} else {
		if dws := e.dwsAdapterFor(instance); dws != nil {
			account = dws.CachedProfileTag(account)
		}
		err = e.store.SetPlatformSelfInfo(platformapi.AccountKey(instance, account), info)
	}
	if err != nil {
		slog.Warn("persist platform identity failed", "platform", instance, "error", err)
	}
}
func (s *Store) PlatformSelfInfo(key string) *platformapi.SelfInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneSelfInfo(s.state.PlatformSelfInfo[key])
}
func (s *Store) SetPlatformSelfInfo(key string, info *platformapi.SelfInfo) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.state.PlatformSelfInfo
	next := cloneProfileSelfInfo(previous)
	next[key] = mergeSelfInfo(next[key], info)
	s.state.PlatformSelfInfo = next
	if err := s.persistSelfInfoLocked(); err != nil {
		s.state.PlatformSelfInfo = previous
		return err
	}
	return nil
}
