package acpsession

import (
	"errors"
	"os/exec"
	"strings"
)

// taskkill.go holds the Windows process-kill result classification. It carries
// no build tag on purpose: the classifier is pure logic over an *exec.ExitError,
// so keeping it platform-neutral is what makes it testable on the CI runners
// this repo actually has (macOS/Linux). proc_windows.go owns the calls.

// isTaskkillNotRunning reports whether taskkill failed because the target
// process tree is already gone — the Windows equivalent of Unix ESRCH, which
// proc_unix.go treats the same way.
//
// It keys off the exit code, not the message text: taskkill localizes its
// output on non-English Windows ("没有正在运行的实例", "Es wird keine
// ausgeführte Instanz gefunden"), so a string match silently misclassifies an
// already-exited process as a termination failure. Exit code 128 is
// locale-independent.
//
// Everything else is a real failure and must surface: a non-ExitError (taskkill
// missing from PATH, spawn refused) means the kill never happened at all, so
// swallowing it would report success while a hermes tree keeps running.
func isTaskkillNotRunning(err error) bool {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode() == taskkillNotFoundExitCode
	}
	return false
}

// taskkillNotFoundExitCode is taskkill's "no running instance / process not
// found" status.
const taskkillNotFoundExitCode = 128

func processKillOutput(output []byte) string {
	trimmed := strings.TrimSpace(string(output))
	if trimmed == "" {
		return "(empty output)"
	}
	return trimmed
}
