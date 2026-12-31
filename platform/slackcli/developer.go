package slackcli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/internal/owner"
	"github.com/alibaba/cc-stand/internal/privatefile"
)

type developer struct {
	Team    string `json:"team_id"`
	Name    string `json:"team_domain"`
	User    string `json:"user_id"`
	Token   string `json:"token"`
	Refresh string `json:"refresh_token"`
	Expires int64  `json:"exp"`
	key     string
}

type Team struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	NeedsLogin bool   `json:"needsLogin,omitempty"`
}

const cliFile = "credentials.json"

var unsafeCLI error = cliExpired.With("Could not safely update Slack CLI credentials.")

func openCLI() (*os.Root, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, unsafeCLI
	}
	dir := filepath.Join(home, ".slack")
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || !privatefile.Protected(dir, info) {
		return nil, unsafeCLI
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, unsafeCLI
	}
	if actual, err := root.Stat("."); err != nil || !os.SameFile(info, actual) {
		_ = root.Close()
		return nil, unsafeCLI
	}
	return root, nil
}

type cliEntries map[string]json.RawMessage

func readCLI(root *os.Root) (cliEntries, map[string]developer) {
	info, err := root.Lstat(cliFile)
	if err != nil || !info.Mode().IsRegular() || !privatefile.Protected(filepath.Join(root.Name(), cliFile), info) || info.Size() > 2<<20 {
		return nil, nil
	}
	f, err := root.Open(cliFile)
	if err != nil {
		return nil, nil
	}
	defer func() { _ = f.Close() }()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil, nil
	}
	b, err := io.ReadAll(io.LimitReader(f, (2<<20)+1))
	var entries cliEntries
	if err != nil || len(b) > 2<<20 || json.Unmarshal(b, &entries) != nil {
		return nil, nil
	}
	result := map[string]developer{}
	for key, raw := range entries {
		var d developer
		if json.Unmarshal(raw, &d) != nil {
			continue
		}
		d.Team = first(d.Team, key)
		if ValidTeam(d.Team) && d.Token != "" && !strings.Contains(d.Name, "xox") {
			d.key = key
			result[d.Team] = d
		}
	}
	return entries, result
}

func developers() map[string]developer {
	root, err := openCLI()
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	_, teams := readCLI(root)
	return teams
}

func (d developer) due() bool {
	return (d.Expires > 0 || d.Refresh != "") && d.Expires <= time.Now().Unix()+60
}

func Teams() []Team {
	list := []Team{}
	for id, d := range developers() {
		list = append(list, Team{ID: id, Name: first(d.Name, id), NeedsLogin: d.due() && d.Refresh == ""})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return list
}

// Both the desktop and standalone daemon can use the same CLI login. Lock
// a stable inode across the whole read/exchange/rename, not credentials.json
// itself, which is replaced on success. Closing the file releases the OS lock.
func lockCLI(ctx context.Context, root *os.Root) (*os.File, error) {
	const name = ".cc-stand-rotation.lock"
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if errors.Is(err, os.ErrExist) {
		info, e := root.Lstat(name)
		if e != nil || !info.Mode().IsRegular() || !privatefile.Protected(filepath.Join(root.Name(), name), info) {
			return nil, unsafeCLI
		}
		f, err = root.OpenFile(name, os.O_RDWR, 0)
		if err == nil {
			if opened, e := f.Stat(); e != nil || !os.SameFile(info, opened) {
				_ = f.Close()
				return nil, unsafeCLI
			}
		}
	}
	if err != nil {
		return nil, unsafeCLI
	}
	for {
		locked, err := tryLockCLI(f)
		if err != nil {
			_ = f.Close()
			return nil, unsafeCLI
		}
		if locked {
			return f, nil
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, owner.Say("slack.renewing", "The Slack sign-in on this Mac is being renewed. Try again in a moment.")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (a *Adapter) rotateDeveloper(ctx context.Context, old developer) (string, error) {
	if old.Refresh == "" {
		return "", manifestRejection("credential check", "token_expired", "", 0)
	}
	root, err := openCLI()
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	lock, err := lockCLI(ctx, root)
	if err != nil {
		return "", err
	}
	defer func() { _ = lock.Close() }()
	_, teams := readCLI(root)
	current := teams[old.Team]
	if current.key != old.key || current.User != old.User || current.Token == "" {
		return "", unsafeCLI
	}
	if current.Token != old.Token && !current.due() {
		return current.Token, nil
	}
	if current.Refresh == "" {
		return "", unsafeCLI
	}

	// Reserve a private staging file before consuming a single-use refresh token.
	name := ".cc-stand-" + rand.Text() + ".tmp"
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", unsafeCLI
	}
	defer func() { _ = root.Remove(name) }()
	defer func() { _ = f.Close() }()
	var next developer
	err = a.post(ctx, "tooling.tokens.rotate", "", url.Values{"refresh_token": {current.Refresh}}, &next)
	if err != nil {
		why, _ := owner.Find(err)
		return "", cliExpired.With(why.Detail)
	}
	if next.Token == "" || next.Refresh == "" || next.Expires <= time.Now().Unix()+60 || next.Team != "" && next.Team != old.Team || next.User != "" && old.User != "" && next.User != old.User {
		return "", unsafeCLI
	}

	// The official CLI need not observe our lock. Merge any unrelated changes
	// made during the request and never overwrite another login or a symlink.
	entries, teams := readCLI(root)
	saved := teams[old.Team]
	var fields cliEntries
	if saved.key != current.key || saved.User != current.User || saved.Token != current.Token || saved.Refresh != current.Refresh || json.Unmarshal(entries[current.key], &fields) != nil {
		return "", unsafeCLI
	}
	fields["token"], _ = json.Marshal(next.Token)
	fields["refresh_token"], _ = json.Marshal(next.Refresh)
	fields["exp"], _ = json.Marshal(next.Expires)
	fields["last_updated"], _ = json.Marshal(time.Now().Format(time.RFC3339Nano))
	entries[current.key], err = json.Marshal(fields)
	if err != nil || json.NewEncoder(f).Encode(entries) != nil || f.Sync() != nil || f.Close() != nil || root.Rename(name, cliFile) != nil {
		return "", unsafeCLI
	}
	return next.Token, nil
}
