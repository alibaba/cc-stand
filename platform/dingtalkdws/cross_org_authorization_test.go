package dingtalkdws

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A timed grant must reach DWS as the documented account-scoped command with the
// canonical TTL, pinned to the exact profile selector.
func TestGrantCrossOrgDataAuthTimedUsesOfficialCommand(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(calls) + "\necho '{\"success\":true,\"data\":{\"expireTime\":\"2026-08-28 17:00:00\"}}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	result, err := New(map[string]any{"dws_bin": bin}).GrantCrossOrgDataAuth(context.Background(), "corp-a:user-a", CrossOrgGrantTypeTimed, "24h")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "completed" || result.GrantType != CrossOrgGrantTypeTimed || result.TTL != "24h" {
		t.Fatalf("result = %#v", result)
	}
	if result.ExpiresAt != "2026-08-28 17:00:00" {
		t.Fatalf("expires_at = %q", result.ExpiresAt)
	}
	want := "chat data-auth cross-org --all --grant-type timed --ttl 24h --yes --format json --profile corp-a:user-a"
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(data)); got != want {
		t.Fatalf("call = %q, want %q", got, want)
	}
}

// A permanent grant carries no --ttl flag.
func TestGrantCrossOrgDataAuthPermanentOmitsTTL(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(calls) + "\necho '{\"success\":true}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	result, err := New(map[string]any{"dws_bin": bin}).GrantCrossOrgDataAuth(context.Background(), "corp-a:user-a", CrossOrgGrantTypePermanent, "24h")
	if err != nil {
		t.Fatal(err)
	}
	if result.TTL != "" {
		t.Fatalf("ttl = %q, want empty for a permanent grant", result.TTL)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.TrimSpace(string(data))
	if strings.Contains(got, "--ttl") {
		t.Fatalf("call = %q must not carry --ttl", got)
	}
	if !strings.Contains(got, "--grant-type permanent") {
		t.Fatalf("call = %q", got)
	}
}

// Invalid input is rejected before any DWS process starts.
func TestGrantCrossOrgDataAuthRejectsInvalidInput(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	marker := filepath.Join(dir, "ran")
	script := "#!/bin/sh\ntouch " + shellQuote(marker) + "\necho '{\"success\":true}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	for name, ttl := range map[string]string{
		"empty":     "",
		"malformed": "1day",
		"too short": "5m",
		"too long":  "2000h",
	} {
		if _, err := adapter.GrantCrossOrgDataAuth(context.Background(), "corp-a:user-a", CrossOrgGrantTypeTimed, ttl); err == nil {
			t.Fatalf("ttl %s (%q) was accepted", name, ttl)
		}
	}
	if _, err := adapter.GrantCrossOrgDataAuth(context.Background(), "corp-a:user-a", "forever", ""); err == nil {
		t.Fatal("unknown grant type was accepted")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("invalid input must not invoke dws")
	}
}

// DWS answers this command in several shapes and each one must be classified,
// not guessed at: reporting a grant as completed when it was not would let the
// console lift a quarantine that DWS still enforces.
func TestGrantCrossOrgDataAuthClassifiesDWSResponses(t *testing.T) {
	newAdapter := func(t *testing.T, body string, exit int, toStderr bool) *Adapter {
		t.Helper()
		dir := t.TempDir()
		bin := filepath.Join(dir, "dws")
		redirect := ""
		if toStderr {
			redirect = " >&2"
		}
		script := "#!/bin/sh\necho " + shellQuote(body) + redirect + "\nexit " + strconv.Itoa(exit) + "\n"
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return New(map[string]any{"dws_bin": bin})
	}

	t.Run("failed command is sanitized", func(t *testing.T) {
		adapter := newAdapter(t, `{"success":false,"message":"denied","traceId":"trace-1"}`, 1, true)
		_, err := adapter.GrantCrossOrgDataAuth(context.Background(), "corp-a:user-a", CrossOrgGrantTypePermanent, "")
		if err == nil {
			t.Fatal("want an error")
		}
		if strings.Contains(err.Error(), "trace-1") {
			t.Fatalf("error %q must not carry the DWS trace id", err)
		}
	})

	// dws signals a missing behaviour authorization with exit code 4 and the
	// payload on stderr; that case belongs in the DWS authorization centre, not in
	// the generic failure message.
	t.Run("authorization error is surfaced as such", func(t *testing.T) {
		adapter := newAdapter(t, `{"code":"PAT_NO_PERMISSION","data":{"scope":"chat.data:cross-org"}}`, 4, true)
		_, err := adapter.GrantCrossOrgDataAuth(context.Background(), "corp-a:user-a", CrossOrgGrantTypePermanent, "")
		var authErr *AuthorizationError
		if !errors.As(err, &authErr) {
			t.Fatalf("error = %v, want an *AuthorizationError so the console can route it", err)
		}
	})

	t.Run("empty output still completes", func(t *testing.T) {
		adapter := newAdapter(t, "", 0, false)
		result, err := adapter.GrantCrossOrgDataAuth(context.Background(), "corp-a:user-a", CrossOrgGrantTypeTimed, "24h")
		if err != nil {
			t.Fatal(err)
		}
		if result.Status != "completed" || result.ExpiresAt != "" {
			t.Fatalf("result = %#v", result)
		}
	})

	t.Run("unparsable output is a format error", func(t *testing.T) {
		adapter := newAdapter(t, "not json", 0, false)
		if _, err := adapter.GrantCrossOrgDataAuth(context.Background(), "corp-a:user-a", CrossOrgGrantTypePermanent, ""); err == nil {
			t.Fatal("want a format error")
		}
	})

	t.Run("success false is never reported as completed", func(t *testing.T) {
		adapter := newAdapter(t, `{"success":false}`, 0, false)
		if _, err := adapter.GrantCrossOrgDataAuth(context.Background(), "corp-a:user-a", CrossOrgGrantTypePermanent, ""); err == nil {
			t.Fatal("want an error")
		}
		withCode := newAdapter(t, `{"success":false,"errorCode":"PAT_SCOPE_AUTH_REQUIRED"}`, 0, false)
		_, err := withCode.GrantCrossOrgDataAuth(context.Background(), "corp-a:user-a", CrossOrgGrantTypePermanent, "")
		var authErr *AuthorizationError
		if !errors.As(err, &authErr) {
			t.Fatalf("error = %v, want an *AuthorizationError", err)
		}
	})
}

func TestNormalizeCrossOrgTTLBounds(t *testing.T) {
	canonical, parsed, err := NormalizeCrossOrgTTL(" 168h ")
	if err != nil {
		t.Fatal(err)
	}
	if canonical != "168h" || parsed != 168*time.Hour {
		t.Fatalf("canonical=%q parsed=%s", canonical, parsed)
	}
	if _, _, err := NormalizeCrossOrgTTL(CrossOrgTTLMax.String()); err != nil {
		t.Fatalf("upper bound rejected: %v", err)
	}
	if _, _, err := NormalizeCrossOrgTTL((CrossOrgTTLMin - time.Minute).String()); err == nil {
		t.Fatal("below lower bound accepted")
	}
}
