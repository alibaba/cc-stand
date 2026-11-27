package acptest

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestACPServer(t *testing.T) { Run() }

func TestServerRejectsBrokenEvidenceAndGatewayState(t *testing.T) {
	for _, scenario := range []string{"environment evidence", "malformed state", "unreadable state", "state write failure", "malformed params"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "state.json")
			params := `{"key":"synthetic","cwd":"/synthetic"}`
			env := []string{"ACP_TEST_GATEWAY_STATE=" + path}
			args := []string{"gateway", "call", "sessions.create", "--params", params}
			switch scenario {
			case "environment evidence":
				env = []string{"HERMES_ENV_FILE=" + root}
				args = nil
			case "malformed state":
				if err := os.WriteFile(path, []byte("not-json"), 0600); err != nil {
					t.Fatal(err)
				}
			case "unreadable state":
				env = []string{"ACP_TEST_GATEWAY_STATE=" + root}
			case "state write failure":
				env = []string{"ACP_TEST_GATEWAY_STATE=" + filepath.Join(root, "missing", "state")}
			case "malformed params":
				args[len(args)-1] = "not-json"
			}
			cmd := exec.CommandContext(t.Context(), os.Args[0], append([]string{"-test.run=^TestACPServer$", "--", Marker}, args...)...)
			cmd.Env = append(os.Environ(), env...)
			if out, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("broken fixture returned success: %s", out)
			}
		})
	}
}
