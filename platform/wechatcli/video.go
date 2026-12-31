package wechatcli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/alibaba/cc-stand/internal/privatefile"
	"github.com/alibaba/cc-stand/platform"
)

type videoKey struct {
	profile, dir, account, resource, chat, path, variant string
	sessionDone                                          <-chan struct{}
}
type videoFlight struct {
	done chan struct{}
	refs int // one for the worker and one for each waiting or linking caller
	dir  string
	err  error
}

// Keep the CLI output independent of any Range probe's staging directory.
// A disconnected probe can leave zero waiters before the next request joins.
func (a *Adapter) downloadVideo(ctx context.Context, account, resource, out string) error {
	return a.sharedMedia(ctx, context.Background(), videoKey{account: account, resource: resource}, out)
}

// Individual Range probes may disappear while a download is shared. The
// worker may outlive a probe, but never the receiver session that started it.
func (a *Adapter) DownloadRecordMedia(ctx, session context.Context, account, chat, parent, path, variant, out string) error {
	if !platform.ValidRecordPath(path) {
		return os.ErrInvalid
	}
	return a.sharedMedia(ctx, session, videoKey{account: account, resource: parent, chat: chat, path: path, variant: variant}, out)
}
func (a *Adapter) sharedMedia(ctx, session context.Context, key videoKey, out string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := session.Err(); err != nil {
		return err
	}
	key.sessionDone = session.Done()
	a.mu.Lock()
	key.profile, key.dir = a.profile, a.configDir
	f := a.videos[key]
	if f == nil {
		if a.videos == nil {
			a.videos = make(map[videoKey]*videoFlight)
		}
		f = &videoFlight{done: make(chan struct{}), refs: 1}
		a.videos[key] = f
		go a.fetchVideo(session, key, f)
	}
	f.refs++
	a.mu.Unlock()
	defer a.releaseVideo(f)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-session.Done():
		return session.Err()
	case <-f.done:
	}
	if err := session.Err(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.err != nil {
		return f.err
	}
	path := filepath.Join(f.dir, "media")
	if err := os.Link(path, out); err == nil {
		return nil
	}
	// A caller may stage on another volume.
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := privatefile.Create(out)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	if e := dst.Close(); err == nil {
		err = e
	}
	if err != nil {
		_ = os.Remove(out)
	}
	return err
}

func (a *Adapter) fetchVideo(session context.Context, key videoKey, f *videoFlight) {
	defer a.releaseVideo(f)
	timeout := 60 * time.Second
	if key.path != "" {
		// Allow the full 60s gateway step plus the object download.
		timeout = 90 * time.Second
	}
	ctx, cancel := context.WithTimeout(session, timeout)
	defer cancel()
	f.dir, f.err = os.MkdirTemp("", "cc-stand-wechat-video-")
	if f.err == nil {
		args := []string{"media", "download", "--id", key.resource, "--out", filepath.Join(f.dir, "media")}
		if key.path != "" {
			args[0] = "record-media"
			args = append(args, "--chat-id", key.chat, "--path", key.path, "--kind", key.variant)
		}
		f.err = callCLI(ctx, key.profile, key.dir, key.account, nil, args...)
	}
	a.mu.Lock()
	delete(a.videos, key)
	close(f.done)
	a.mu.Unlock()
}

func (a *Adapter) releaseVideo(f *videoFlight) {
	a.mu.Lock()
	f.refs--
	last := f.refs == 0
	a.mu.Unlock()
	if last && f.dir != "" {
		_ = os.RemoveAll(f.dir)
	}
}
