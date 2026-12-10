//go:build unix

package pi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOfficialV150IsRejectedBeforeRPCStartup(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	started := filepath.Join(root, "rpc-started")
	cli := filepath.Join(root, "pi")
	script := "#!/bin/sh\n" +
		"if [ \"${1-}\" = \"--version\" ]; then printf '1.5.0\\n'; exit 0; fi\n" +
		": > \"$CC_STAND_PI_TEST_RPC_STARTED\"\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := New(map[string]any{
		"work_dir": work, "cc_data_dir": filepath.Join(root, "data"), "cli_path": cli,
		"env": map[string]string{"CC_STAND_PI_TEST_RPC_STARTED": started},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = raw.StartSession(ctx, "")
	if err == nil || !strings.Contains(err.Error(), "post-ack failure responses") {
		t.Fatalf("official v1.5.0 startup error = %v", err)
	}
	if _, statErr := os.Stat(started); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("unsupported runtime reached RPC startup")
	}
}
