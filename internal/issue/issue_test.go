package issue

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/alibaba/cc-stand/internal/distribution"
)

type fakeBackend struct{ runner CommandRunner }

func (fakeBackend) Name() string { return "fake" }

func (b fakeBackend) Submit(Request) (Result, error) {
	out, err := b.runner("fake-tool", "submit")
	if err != nil {
		return Result{}, err
	}
	return Result{Summary: "created: " + string(out), Raw: out}, nil
}

func TestDefaultFollowsDistributionAndRegistry(t *testing.T) {
	original := distribution.Distribution
	t.Cleanup(func() { distribution.Distribution = original })
	t.Setenv("CC_STAND_ISSUE_BACKEND", "")

	RegisterBackend("fake", func(r CommandRunner) Backend { return fakeBackend{runner: r} })
	t.Cleanup(func() { registry = map[string]func(CommandRunner) Backend{} })

	// Public source only registers what tests add: the production default is
	// local for both distributions until an overlay registers "aone".
	distribution.Distribution = distribution.OSS
	if _, ok := Default(ExecRunner).(LocalBackend); !ok {
		t.Fatal("oss default must be the local backend")
	}
	distribution.Distribution = distribution.Internal
	if !Registered("aone") {
		// Public tree: nothing registers "aone", so the internal default must
		// fall back to local. An overlay-synced tree skips this branch; the
		// overlay's own test pins the registered-aone default there.
		if _, ok := Default(ExecRunner).(LocalBackend); !ok {
			t.Fatal("internal default without the aone overlay must fall back to local")
		}
	}

	// An overlay-registered backend becomes the internal default.
	RegisterBackend("aone", func(r CommandRunner) Backend { return fakeBackend{runner: r} })
	if _, ok := Default(ExecRunner).(fakeBackend); !ok {
		t.Fatal("internal default must use the registered aone backend")
	}
	// ...but never the OSS default.
	distribution.Distribution = distribution.OSS
	if _, ok := Default(ExecRunner).(LocalBackend); !ok {
		t.Fatal("oss default must stay local even with an aone backend registered")
	}
}

func TestResolveEnvAndNameFallbacks(t *testing.T) {
	RegisterBackend("fake", func(r CommandRunner) Backend { return fakeBackend{runner: r} })
	t.Cleanup(func() { registry = map[string]func(CommandRunner) Backend{} })

	t.Setenv("CC_STAND_ISSUE_BACKEND", "fake")
	if _, ok := Default(ExecRunner).(fakeBackend); !ok {
		t.Fatal("env override must select the registered backend")
	}
	if _, ok := Resolve(" FAKE ", ExecRunner).(fakeBackend); !ok {
		t.Fatal("resolve must normalise case and spaces")
	}
	if _, ok := Resolve("local", ExecRunner).(LocalBackend); !ok {
		t.Fatal("local alias must select the local backend")
	}
	// An unregistered name degrades to the printable report, not an error.
	if _, ok := Resolve("aone", ExecRunner).(LocalBackend); !ok {
		t.Fatal("unregistered backend must fall back to local")
	}
}

func TestLocalBackendReportsNoBackend(t *testing.T) {
	_, err := LocalBackend{}.Submit(Request{Title: "t"})
	if !errors.Is(err, ErrNoBackend) {
		t.Fatalf("local submit error = %v, want ErrNoBackend", err)
	}
}

func TestExecRunnerCollectsStderr(t *testing.T) {
	_, err := ExecRunner("definitely-missing-binary-xyz")
	if !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("runner error = %v, want exec.ErrNotFound", err)
	}
}
