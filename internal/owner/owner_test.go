package owner

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// What a service said is kept for support, in one line, short and without credentials.
func TestDetailHoldsNoCredential(t *testing.T) {
	said := Say("x.y", "It failed.")
	for _, raw := range []string{
		"token xoxp-1234567890-abcdef is bad", "xoxe.xoxp-1-abcdefgh expired", "use xapp-1-A1-12345678", "Authorization: Bearer abcdefghijk",
		"refresh 1//0abcdefghijk", "ya29.abcdefghijk", "secret GOCSPX-abcdefghijk", "key sk-ant-api03-abcdefgh", "jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIi",
	} {
		if d := said.With(raw).Detail; !strings.Contains(d, "[redacted]") || strings.Contains(d, "abcdefgh") || strings.Contains(d, "12345678") || strings.Contains(d, "eyJ") {
			t.Error(raw, "->", d)
		}
	}
	got := said.With("  first\n\tline " + strings.Repeat("飞", 400))
	if utf8.RuneCountInString(got.Detail) != 300 || !strings.HasPrefix(got.Detail, "first line 飞") || got.Text != "It failed." || said.Detail != "" {
		t.Error(got)
	}
	if d := said.With("HTTP 403 missing_scope files:write").Detail; d != "HTTP 403 missing_scope files:write" {
		t.Error(d)
	}
	found, ok := Find(fmt.Errorf("connect: %w", error(got)))
	if !ok || found.ID != "x.y" || found.Record()["detail"] != got.Detail {
		t.Error(found)
	}
	if _, ok := Find(errors.New("plain")); ok {
		t.Error("a plain error is no sentence")
	}
}
