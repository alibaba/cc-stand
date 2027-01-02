package imagefile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRejectInvalidImageSource(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "fake.png")
	if err := os.WriteFile(file, []byte("not an image"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"https://example.invalid/photo.png", "file:///tmp/photo.png", "../a", root, link, file} {
		if _, err := Read(path); err == nil {
			t.Fatal("accepted unsafe input")
		}
	}
	if err := os.Truncate(file, MaxSize+1); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(file); err == nil {
		t.Fatal("accepted oversized input")
	}
}
