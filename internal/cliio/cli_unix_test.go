//go:build unix

package cliio

import (
	"context"
	"io"
	"os"
	"testing"
	"time"
)

func TestCommandCancelStopsDescendants(t *testing.T) {
	// A wrapper waits for a child which waits for a grandchild. Keep the
	// grandchild blocked on fd 3 even after its parents die. Closing the
	// test's writer also releases it if the assertion fails.
	block, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = block.Close() }()
	defer func() { _ = release.Close() }()
	out, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	defer func() { _ = writer.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd, err := Command(ctx, "/bin/sh", "", nil, "-c", "( (printf R; read -r line <&3) & wait ) & wait")
	if err != nil {
		t.Fatal(err)
	}
	cmd.ExtraFiles = []*os.File{block}
	cmd.Stdout = writer // test-owned pipe, so WaitDelay cannot manufacture EOF
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	if err := out.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var ready [1]byte
	_, err = io.ReadFull(out, ready[:])
	cancel()
	waitErr := cmd.Wait()
	if err != nil || ready[0] != 'R' {
		t.Fatal("grandchild did not start", err)
	}
	if waitErr == nil {
		t.Fatal("wrapper exited normally")
	}
	if err := out.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := out.Read(ready[:]); err != io.EOF {
		t.Fatal("descendant still owns stdout after cancellation", err)
	}
}
