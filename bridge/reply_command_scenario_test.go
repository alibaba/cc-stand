package bridge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	shellExampleHelperEnv     = "CC_STAND_SHELL_EXAMPLE_HELPER"
	shellExampleHelperBodyEnv = "CC_STAND_SHELL_EXAMPLE_BODY"
	shellExampleCaptureEnv    = "CC_STAND_SHELL_EXAMPLE_CAPTURE"
)

type replyCommandScenario struct {
	Name    string                      `yaml:"name"`
	Message replyCommandScenarioMessage `yaml:"message"`
	Expect  replyCommandScenarioExpect  `yaml:"expect"`
}

type replyCommandScenarioMessage struct {
	ID           string `yaml:"id"`
	Sender       string `yaml:"sender"`
	SenderOpenID string `yaml:"sender_open_id"`
	Content      string `yaml:"content"`
}

type replyCommandScenarioExpect struct {
	DraftContains string `yaml:"draft_contains"`
}

func loadReplyCommandScenario(t *testing.T) replyCommandScenario {
	t.Helper()
	path := filepath.Join("testdata", "proxy_scenarios", "windows_reply_command.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var scenario replyCommandScenario
	if err := yaml.Unmarshal(data, &scenario); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(scenario.Name) == "" || strings.TrimSpace(scenario.Message.ID) == "" ||
		strings.TrimSpace(scenario.Message.SenderOpenID) == "" || strings.TrimSpace(scenario.Expect.DraftContains) == "" {
		t.Fatalf("reply command scenario is incomplete: %#v", scenario)
	}
	return scenario
}

func TestReplyCommandScenarioWindowsProtocol(t *testing.T) {
	scenario := loadReplyCommandScenario(t)
	script := replyStdinExample(
		"windows",
		`C:\Program Files\cc-stand\cc-stand.exe`,
		"",
		"",
		scenario.Expect.DraftContains,
	)
	for _, want := range []string{
		`$replyFile = Join-Path $env:TEMP ('cc-stand-reply-' + $PID + '.txt')`,
		`Set-Content -LiteralPath $replyFile`,
		`-Encoding UTF8 -NoNewline`,
		`Start-Process -FilePath 'C:\Program Files\cc-stand\cc-stand.exe'`,
		`$replyArgs = @('reply', '-stdin')`,
		`-RedirectStandardInput $replyFile`,
		`-Wait -PassThru`,
		`$replyProcess.ExitCode`,
		scenario.Expect.DraftContains,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("Windows reply scenario command missing %q:\n%s", want, script)
		}
	}
	for _, forbidden := range []string{"cmd.exe", "[System.IO.", "New-Object", scenario.Message.ID, "<item_id>"} {
		if strings.Contains(script, forbidden) {
			t.Fatalf("Windows reply scenario contains Constrained Language-incompatible %q:\n%s", forbidden, script)
		}
	}
}
