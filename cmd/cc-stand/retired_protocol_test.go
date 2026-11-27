package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestRespondCommandIsUnknown(t *testing.T) {
	if os.Getenv("CC_STAND_TEST_RETIRED_COMMAND") == "1" {
		os.Args = []string{"cc-stand", "respond"}
		main()
		return
	}

	command := exec.Command(os.Args[0], "-test.run=^TestRespondCommandIsUnknown$")
	command.Env = append(os.Environ(), "CC_STAND_TEST_RETIRED_COMMAND=1")
	var stderr bytes.Buffer
	command.Stderr = &stderr
	err := command.Run()
	exitError, ok := err.(*exec.ExitError)
	if !ok || exitError.ExitCode() != 2 {
		t.Fatalf("respond exit = %v, stderr=%q", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), `unknown command "respond"`) {
		t.Fatalf("respond stderr = %q", stderr.String())
	}
}
