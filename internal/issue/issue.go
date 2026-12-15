// Package issue selects where `cc-stand issue` submits a report. The report
// itself (diagnostics, markdown) stays in cmd/cc-stand; this package only
// decides the backend, which is a runtime choice rather than a build tag.
//
// The public source ships only LocalBackend (print for manual submission).
// Additional backends register through RegisterBackend; the internal
// repository's overlay drops an issue_aone.go whose init() registers the
// "aone"/"code" backend (mcporter bridge). An unregistered name resolves to
// LocalBackend, so a public build degrades to the manual report instead of
// failing.
package issue

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/alibaba/cc-stand/internal/distribution"
)

// Request is one issue report ready to submit.
type Request struct {
	Repo        string
	Title       string
	IssueType   string
	Description string
	Assignee    string
}

// Backend submits a report. Result is backend-specific and is printed as-is.
type Backend interface {
	Name() string
	Submit(Request) (Result, error)
}

// Result is a successfully submitted report.
type Result struct {
	Summary string
	Raw     []byte
}

// ErrNoBackend means the selected backend is not usable here (missing tooling,
// credentials, or disabled by build configuration) and the caller should print
// the report for manual submission.
var ErrNoBackend = errors.New("issue backend not available")

// CommandRunner executes an external command and returns stdout.
type CommandRunner func(name string, args ...string) ([]byte, error)

// ExecRunner runs commands on the local PATH.
func ExecRunner(name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return out, fmt.Errorf("%w: %s", err, msg)
		}
		return out, err
	}
	return out, nil
}

// LocalBackend never submits. It is the OSS default: the caller prints the
// report and points the user at the public tracker.
type LocalBackend struct{}

func (LocalBackend) Name() string { return "local" }

func (LocalBackend) Submit(Request) (Result, error) {
	return Result{}, fmt.Errorf("%w: reports are printed for manual submission", ErrNoBackend)
}

// registry holds overlay-registered backends, keyed by lowercased name.
var registry = map[string]func(CommandRunner) Backend{}

// RegisterBackend adds a named backend factory. Overlays call it from init();
// registering the same name twice replaces the factory (last sync wins).
func RegisterBackend(name string, factory func(CommandRunner) Backend) {
	registry[strings.ToLower(strings.TrimSpace(name))] = factory
}

// Registered reports whether a backend name is available in this build.
func Registered(name string) bool {
	_, ok := registry[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

// localAliases are the always-available "print it myself" names.
func localAlias(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "local", "none", "print":
		return true
	}
	return false
}

// Resolve picks a backend by explicit name. Unknown or unregistered names fall
// back to LocalBackend so the caller still prints a submittable report.
func Resolve(name string, runner CommandRunner) Backend {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return Default(runner)
	}
	if localAlias(name) {
		return LocalBackend{}
	}
	if factory, ok := registry[name]; ok {
		return factory(runner)
	}
	return LocalBackend{}
}

// Default picks the backend for this build. Internal builds use the overlay's
// registered "aone" backend when present; OSS builds and public-source-only
// internal builds use LocalBackend. CC_STAND_ISSUE_BACKEND overrides the
// choice, resolved through the same registry.
func Default(runner CommandRunner) Backend {
	if env := strings.TrimSpace(os.Getenv("CC_STAND_ISSUE_BACKEND")); env != "" {
		return Resolve(env, runner)
	}
	if !distribution.IsOSS() {
		if factory, ok := registry["aone"]; ok {
			return factory(runner)
		}
	}
	return LocalBackend{}
}
