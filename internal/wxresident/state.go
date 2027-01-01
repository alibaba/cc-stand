// Package wxresident implements the per-user control channel between the native
// desktop's two children. Only the host publishes consent; the receiver only reads it.
package wxresident

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/alibaba/cc-stand/internal/privatefile"
)

var ErrBusy = errors.New("receiver lock held")

const File = "desktop-receiver.json"
const Online = "desktop-online.lock"
const Running = "desktop-receiver.lock"

type Grant struct {
	ID, Account, Queue, Addr, Config string
	Stopping                         bool
}

// Choice is a single atomic record. Revision changes on every explicit
// choice, independent of the live CLI's ticket. A zero Grant with a revision
// is a durable off selection, never a launch credential. Legacy grants have
// no revision and remain usable until the next change.
type Choice struct {
	Grant
	Revision     string
	StoppedOwner string `json:",omitempty"`
}

func Read(dir string) (Grant, error) {
	c, err := ReadChoice(dir)
	if err == nil && c.Grant == (Grant{}) {
		return Grant{}, os.ErrNotExist
	}
	return c.Grant, err
}

func ReadChoice(dir string) (g Choice, err error) {
	p := filepath.Join(dir, File)
	fi, err := os.Lstat(p)
	if err != nil {
		return g, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > 4096 || !privatefile.OwnerRW(p, fi) {
		return g, os.ErrPermission
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return g, err
	}
	if json.Unmarshal(raw, &g) != nil || (g.Revision != "" && len(g.Revision) < 24) {
		return Choice{}, os.ErrInvalid
	}
	if g.Revision != "" && g.Grant == (Grant{}) {
		return g, nil
	}
	if len(g.ID) < 24 || g.Queue == "" || g.Account == "" || g.Config == "" {
		return Choice{}, os.ErrInvalid
	}
	return g, nil
}

func Fingerprint(dir string) (string, error) {
	p := filepath.Join(dir, "config.yaml")
	fi, e := os.Lstat(p)
	if e != nil || !fi.Mode().IsRegular() || fi.Size() > 1<<20 || !privatefile.Private(p, fi) {
		return "", os.ErrPermission
	}
	raw, e := os.ReadFile(p)
	if e != nil {
		return "", e
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:]), nil
}

// Locks are never unlinked. The kernel releases them on either clean exit or
// crash. Permission errors must not be confused with evidence of a live peer.
func Acquire(dir, name string) (*os.File, error) {
	return acquire(dir, name, false)
}

func acquire(dir, name string, shared bool) (*os.File, error) {
	p := filepath.Join(dir, name)
	fi, e := os.Lstat(p)
	if os.IsNotExist(e) {
		f, err := privatefile.Create(p)
		if err != nil && !os.IsExist(err) {
			return nil, err
		}
		if err == nil {
			_ = f.Close()
		}
		fi, e = os.Lstat(p)
	}
	if e != nil || !fi.Mode().IsRegular() || !privatefile.OwnerRW(p, fi) {
		return nil, os.ErrPermission
	}
	f, e := os.OpenFile(p, os.O_RDWR, 0)
	if e != nil {
		return nil, e
	}
	if e = tryLock(f, shared); e != nil {
		_ = f.Close()
		return nil, e
	}
	return f, nil
}

func Held(dir, name string) bool {
	// Concurrent probes must never look like an online media lease.
	f, e := acquire(dir, name, true)
	if e == nil {
		_ = f.Close()
	}
	return errors.Is(e, ErrBusy)
}

// The parent is cc-stand's private data directory. A revocation here can still
// reach a running CLI when the managed subdirectory has become read-only.
// The name identifies one exact grant without disclosing its ticket.
func (g Grant) Owner() string {
	g.Stopping = false
	raw, _ := json.Marshal(g)
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

func (g Grant) RevokePath(dir string) string {
	return filepath.Join(filepath.Dir(dir), ".wechat-revoke-"+g.Owner())
}

func (g Grant) Revoked(dir string) bool {
	_, err := os.Lstat(g.RevokePath(dir))
	return !os.IsNotExist(err)
}
