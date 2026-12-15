package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

// Exercise the actual fatal command exits, rather than returning from a helper:
// a missed hook would skip defer and omit the writer's stopped receipt.
func TestUsageExitMemoryCommandsPreserveFailure(t *testing.T) {
	if config := os.Getenv("CC_STAND_TEST_USAGE_EXIT_CONFIG"); config != "" {
		args := []string{"--config", config, "missing-review-subscription"}
		switch os.Getenv("CC_STAND_TEST_USAGE_EXIT_COMMAND") {
		case "dream":
			runDream(args)
		case "init-memory":
			runInitMemory(args)
		default:
			t.Fatal("unknown child command")
		}
		t.Fatal("failure command returned success")
	}
	shim, err := filepath.Abs("../../scripts/test-shims")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, command := range []string{"dream", "init-memory"} {
		t.Run(command, func(t *testing.T) {
			dir := t.TempDir()
			cfg := dingconfig.DefaultConfig()
			cfg.Runtime.DataDir = filepath.Join(dir, "data")
			config := filepath.Join(dir, "config.yaml")
			if err := dingconfig.Save(config, cfg); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestUsageExitMemoryCommandsPreserveFailure$")
			cmd.Env = append(os.Environ(), "CC_STAND_TEST_USAGE_EXIT_CONFIG="+config, "CC_STAND_TEST_USAGE_EXIT_COMMAND="+command)
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("exit code changed: %v\n%s", err, output)
			}
			text := string(output)
			stopped := strings.Index(text, "event=stopped")
			failure := strings.Index(text, `subscription "missing-review-subscription" not found`)
			if stopped < 0 || failure < stopped {
				t.Fatalf("usage was not drained before original failure: %s", text)
			}
		})
	}
}
