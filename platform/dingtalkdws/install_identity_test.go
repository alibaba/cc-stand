package dingtalkdws

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDWSWrappersApplicationIdentity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX wrapper; Windows login identity is tested separately")
	}
	for _, installer := range []bool{false, true} {
		name := "generated"
		if installer {
			name = "online-install"
		}
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			binDir := filepath.Join(home, ".local", "bin")
			if err := os.MkdirAll(binDir, 0o755); err != nil {
				t.Fatal(err)
			}
			real := filepath.Join(binDir, "dws-official")
			if err := os.WriteFile(real, []byte("#!/bin/sh\nprintf '%s|%s\\n' \"$DWS_CHANNEL\" \"$DINGTALK_DWS_AGENTCODE\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			wrapper := filepath.Join(binDir, "dws")
			env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
			if installer {
				// Replace only the download step; run the production wrapper installer
				// against a fake official binary without network or user credentials.
				cmd := exec.Command("bash", "-c", strings.Replace(InstallCommandUnix, dwsOfficialInstallCommand, ":", 1))
				cmd.Env = env
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("install wrapper: %v: %s", err, out)
				}
			} else if err := os.WriteFile(wrapper, []byte(WrapperScript(real)), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				name string
				env  []string
				want string
			}{
				{"defaults", nil, "7fc02261ecddc57e5e7d9a0616353407aea0b891|qwenwork"},
				{"empty", []string{"DWS_CHANNEL=", "DINGTALK_DWS_AGENTCODE="}, "7fc02261ecddc57e5e7d9a0616353407aea0b891|qwenwork"},
				{"explicit", []string{"DWS_CHANNEL=custom-channel", "DINGTALK_DWS_AGENTCODE=CustomAgent"}, "custom-channel|CustomAgent"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					cmd := exec.Command("bash", wrapper, "probe")
					cmd.Env = append(append([]string(nil), env...), tc.env...)
					out, err := cmd.CombinedOutput()
					if err != nil || strings.TrimSpace(string(out)) != tc.want {
						t.Fatalf("wrapper identity = %q, err = %v, want %q", out, err, tc.want)
					}
				})
			}
		})
	}
}
