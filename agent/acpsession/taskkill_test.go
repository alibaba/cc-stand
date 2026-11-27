package acpsession

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"testing"
)

// taskkillHelperExitEnv turns this test binary into a process that exits with a
// chosen status. It is how exitErrorWithCode gets a real *exec.ExitError WITHOUT
// depending on a shell: the classification under test is Windows behaviour, so
// its test has to be runnable on Windows, where /bin/sh does not exist.
// Faking a syscall.WaitStatus directly is not portable either — re-executing the
// test binary is (the pattern os/exec's own tests use).
const taskkillHelperExitEnv = "HERMES_TASKKILL_HELPER_EXIT_CODE"

func TestTaskkillHelperProcess(t *testing.T) {
	raw := os.Getenv(taskkillHelperExitEnv)
	if raw == "" {
		t.Skip("helper process: only runs when re-executed by exitErrorWithCode")
	}
	code, err := strconv.Atoi(raw)
	if err != nil {
		os.Exit(97) // an unmistakable "harness is broken" status
	}
	os.Exit(code)
}

func exitErrorWithCode(t *testing.T, code int) error {
	t.Helper()
	helper := exec.Command(os.Args[0], "-test.run=^TestTaskkillHelperProcess$")
	helper.Env = append(os.Environ(), taskkillHelperExitEnv+"="+strconv.Itoa(code))
	err := helper.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected an *exec.ExitError for exit %d, got %v", code, err)
	}
	if exitErr.ExitCode() != code {
		t.Fatalf("helper produced exit code %d, want %d", exitErr.ExitCode(), code)
	}
	return err
}

// TestIsTaskkillNotRunning pins the Windows kill-result classification: 128 is
// the only "already gone" status, and anything that is not an ExitError means
// the kill never ran, so it must stay a failure instead of being swallowed as
// success while a hermes tree keeps running.
func TestIsTaskkillNotRunning(t *testing.T) {
	if got := isTaskkillNotRunning(exitErrorWithCode(t, taskkillNotFoundExitCode)); !got {
		t.Errorf("exit code %d must be accepted as 'process already gone'", taskkillNotFoundExitCode)
	}
	for _, code := range []int{1, 2, 127, 255} {
		if got := isTaskkillNotRunning(exitErrorWithCode(t, code)); got {
			t.Errorf("exit code %d must stay a termination failure", code)
		}
	}
	if got := isTaskkillNotRunning(errors.New(`exec: "taskkill": executable file not found in %PATH%`)); got {
		t.Error("a non-ExitError means the kill never ran and must stay a failure")
	}
	if got := isTaskkillNotRunning(fmt.Errorf("wrapped: %w", exitErrorWithCode(t, taskkillNotFoundExitCode))); !got {
		t.Error("a wrapped ExitError must still be unwrapped to its exit code")
	}
	if got := isTaskkillNotRunning(nil); got {
		t.Error("nil error must not be classified as 'process already gone'")
	}
}

func TestProcessKillOutput(t *testing.T) {
	if got := processKillOutput([]byte("  \n")); got != "(empty output)" {
		t.Errorf("processKillOutput(blank) = %q, want %q", got, "(empty output)")
	}
	if got := processKillOutput([]byte("  ERROR: something\n")); got != "ERROR: something" {
		t.Errorf("processKillOutput = %q, want trimmed text", got)
	}
}
