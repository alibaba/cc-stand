//go:build unix

package procgroup

import (
	"os/exec"
	"testing"
)

func TestPrepareAndTerminateProcessGroup(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 30")
	Prepare(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := Terminate(cmd); err != nil {
		t.Fatalf("Terminate: %v", err)
	}
	_ = cmd.Wait()
	if err := ForceKill(cmd); err != nil {
		t.Fatalf("ForceKill after exit should ignore ESRCH: %v", err)
	}
}
