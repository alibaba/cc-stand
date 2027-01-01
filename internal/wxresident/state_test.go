//go:build unix

package wxresident

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReceiverConsentStaysPrivateAndScoped(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "profile")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, File)
	write := func(c Choice) {
		t.Helper()
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	c := Choice{Revision: strings.Repeat("r", 24)}
	write(c)
	if _, err := Read(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("off state gave access")
	}
	c.Grant = Grant{ID: strings.Repeat("a", 24), Account: "local", Queue: "queue", Config: "config"}
	write(c)
	grant, err := Read(dir)
	if err != nil || grant != c.Grant || grant.Revoked(dir) {
		t.Fatal("valid consent missing")
	}
	if err := os.Chmod(name, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir); !errors.Is(err, os.ErrPermission) {
		t.Fatal("public state accepted")
	}
	if err := os.WriteFile(grant.RevokePath(dir), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if !grant.Revoked(dir) {
		t.Fatal("missing revocation")
	}
	grant.Queue = "next"
	if grant.Revoked(dir) {
		t.Fatal("revoked an unrelated grant")
	}
}
