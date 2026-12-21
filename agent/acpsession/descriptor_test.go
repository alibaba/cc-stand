//go:build !windows

package acpsession

import (
	"os"
	"slices"
	"testing"
)

func TestDescriptorLaunchAndDiscovery(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, delivery := range []ModelDeliveryMode{ModelViaCLI, ModelViaSessionRPC} {
		t.Run(string(delivery), func(t *testing.T) {
			var params SessionLaunchParams
			ag, err := NewDescriptorAgent(Descriptor{
				ID:            "fixture",
				ModelDelivery: delivery,
				ModelConfigID: "model-choice",
				BuildArgs: func(p SessionLaunchParams) []string {
					params = p
					return []string{"acp"}
				},
			}, map[string]any{"bin_path": bin, "system_prompt": "session instructions"})
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			ag.SetWorkDir(dir)
			ag.SetModel("model-A")
			ag.SetMode("bypassPermissions")
			env := []string{"DESCRIPTOR_TEST_ENV=original"}
			ag.SetSessionEnv(env)
			env[0] = "DESCRIPTOR_TEST_ENV=changed"
			for _, discovery := range []bool{true, false} {
				cfg := ag.sessionConfig(discovery)
				cfg.Args(dir, "session-name")
				want := SessionLaunchParams{WorkDir: dir, Name: "session-name", Mode: "default"}
				var rpcModel string
				if !discovery {
					want.Model, want.SystemPrompt, want.Mode = "model-A", "session instructions", "yolo"
					if delivery == ModelViaSessionRPC {
						rpcModel = want.Model
					}
				}
				if params != want || cfg.Command != bin || cfg.WorkDir != dir || cfg.SystemPrompt != want.SystemPrompt ||
					cfg.Mode != want.Mode || cfg.Model != rpcModel || cfg.ModelConfigID != "model-choice" {
					t.Errorf("discovery=%v: args input=%+v, rpc model=%q, mode=%q, prompt=%q", discovery, params, cfg.Model, cfg.Mode, cfg.SystemPrompt)
				}
				if !slices.Contains(cfg.Env, "DESCRIPTOR_TEST_ENV=original") {
					t.Errorf("discovery=%v: session lost its environment snapshot", discovery)
				}
			}
		})
	}
}
