//go:build !windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSubscriptionCleanupExecPreservesPIDAndEnvironment(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestSubscriptionCleanupExecHelper$")
	cmd.Env = append(os.Environ(), "CC_STAND_TEST_CLEANUP_EXEC=before")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("exec helper: %v: %s", err, output)
	}
	if !strings.Contains(string(output), "same-pid-and-environment") {
		t.Fatalf("exec helper did not confirm process identity: %s", output)
	}
}

func TestSubscriptionCleanupExecHelper(t *testing.T) {
	switch os.Getenv("CC_STAND_TEST_CLEANUP_EXEC") {
	case "before":
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Setenv("CC_STAND_TEST_CLEANUP_EXEC", "after"); err != nil {
			t.Fatal(err)
		}
		if err := os.Setenv("CC_STAND_TEST_CLEANUP_PID", strconv.Itoa(os.Getpid())); err != nil {
			t.Fatal(err)
		}
		if err := restartServerProcess(executable, []string{"-test.run=^TestSubscriptionCleanupExecHelper$"}); err != nil {
			t.Fatal(err)
		}
		t.Fatal("exec unexpectedly returned")
	case "after":
		if os.Getenv("CC_STAND_TEST_CLEANUP_PID") != strconv.Itoa(os.Getpid()) {
			t.Fatal("restart changed the supervisor-owned PID")
		}
		fmt.Println("same-pid-and-environment")
	default:
		t.Skip("subprocess helper")
	}
}
