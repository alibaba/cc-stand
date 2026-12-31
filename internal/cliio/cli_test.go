package cliio

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestCommandIsolatesAgentEnvironment(t *testing.T) {
	for _, key := range []string{"OPENCLAW_HOME", "OPENCLAW_CONFIG_PATH", "HERMES_HOME", "HERMES_OTHER"} {
		t.Setenv(key, "host")
	}
	t.Setenv("HERMESLIKE", "keep")
	t.Setenv("LARKSUITE_CLI_CONFIG_DIR", "host")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := Command(t.Context(), exe, "", []string{"LARKSUITE_CLI_CONFIG_DIR=selected"})
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range cmd.Env {
		key, _, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(key, "OPENCLAW_") || strings.HasPrefix(key, "HERMES_") || pair == "LARKSUITE_CLI_CONFIG_DIR=host" {
			t.Fatalf("inherited host variable %s", key)
		}
	}
	if !slices.Contains(cmd.Env, "HERMESLIKE=keep") || !slices.Contains(cmd.Env, "LARKSUITE_CLI_CONFIG_DIR=selected") {
		t.Fatal("unrelated environment or explicit config was dropped")
	}
}
