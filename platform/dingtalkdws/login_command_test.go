package dingtalkdws

import (
	"strings"
	"testing"
)

func TestLoginCommandForWindowsUsesResolvedBinAndEnv(t *testing.T) {
	command := LoginCommandForOS("windows", `C:\Users\O'Brien\.local\bin\dws.exe`)
	for _, want := range []string{
		"$env:DWS_CHANNEL='7fc02261ecddc57e5e7d9a0616353407aea0b891'",
		"$env:DINGTALK_DWS_AGENTCODE='qwenwork'",
		`& 'C:\Users\O''Brien\.local\bin\dws.exe' auth login --format json`,
	} {
		if !strings.Contains(command, want) {
			t.Fatalf("Windows login command missing %q:\n%s", want, command)
		}
	}
}

func TestLoginCommandForUnixKeepsWrapperSemantics(t *testing.T) {
	if got := LoginCommandForOS("darwin", "/opt/dws"); got != LoginCommand {
		t.Fatalf("darwin login command = %q, want %q", got, LoginCommand)
	}
	if got := LoginCommandForOS("windows", ""); got != LoginCommand {
		t.Fatalf("empty Windows bin should fall back to %q, got %q", LoginCommand, got)
	}
}
