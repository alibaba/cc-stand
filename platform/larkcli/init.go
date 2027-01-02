package larkcli

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"strings"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	"github.com/alibaba/cc-stand/internal/owner"
)

var appIDPattern = regexp.MustCompile("^cli_[A-Za-z0-9_-]+$")

// --new prints the registration link on its own stderr line before polling.
// exec.Cmd drains stderr concurrently, including when the user cancels.
type registrationOutput struct {
	buf   bytes.Buffer
	start int
	visit func(string)
}

func (o *registrationOutput) Write(p []byte) (int, error) {
	o.buf.Write(p)
	for o.visit != nil {
		line, _, ok := bytes.Cut(o.buf.Bytes()[o.start:], []byte{'\n'})
		if !ok {
			break
		}
		o.start += len(line) + 1
		if link := strings.TrimSpace(string(line)); verificationURL(link) {
			o.visit(link)
			o.visit = nil
		}
	}
	return len(p), nil
}

func (a *Adapter) InitApp(ctx context.Context, brand, appID, secret string, visit func(string)) (string, error) {
	// An unnamed config init deletes all other profiles and credentials.
	if strings.TrimSpace(a.profile) == "" || strings.HasPrefix(a.profile, "-") || brand != "feishu" && brand != "lark" {
		return "", owner.Say("lark.region", "Enter a profile name and choose Feishu or Lark.")
	}
	args := []string{"config", "init", "--name", a.profile, "--brand", brand}
	if visit != nil {
		args = append(args, "--new")
	} else {
		if !appIDPattern.MatchString(appID) || strings.TrimSpace(secret) == "" || strings.ContainsAny(secret, "\r\n") {
			return "", owner.Say("lark.app_id", "That does not look like a Lark app. Copy the App ID (it starts with cli_) and the App Secret from the Lark developer console.")
		}
		args = append(args, "--app-id", appID, "--app-secret-stdin")
	}
	cmd, err := cli.Command(ctx, firstNonEmpty(a.binPath, "lark-cli"), "", a.environment(), args...)
	if err != nil {
		return "", Silent
	}
	if visit == nil {
		cmd.Stdin = strings.NewReader(secret + "\n")
	}
	stderr := &registrationOutput{visit: visit}
	cmd.Stderr = stderr
	stdout, err := cmd.Output()
	var result struct{ AppID string }
	raw, _ := cli.Decode(stdout)
	if err != nil || json.Unmarshal(raw, &result) != nil || !appIDPattern.MatchString(result.AppID) || appID != "" && result.AppID != appID {
		return "", loginError(stderr.buf.Bytes(), stdout, owner.Say("lark.app_failed", "The Lark app could not be set up. Check the App ID, the App Secret and the profile name."))
	}
	return result.AppID, nil
}
