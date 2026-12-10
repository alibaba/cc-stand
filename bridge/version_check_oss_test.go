//go:build ccstand_oss

package bridge

import (
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/internal/distribution"
)

// The public tag must make every default public by itself, without relying on
// the ldflags stamp: the binary this produces must never reach an internal host.
func TestOSSTagDefaultsPublic(t *testing.T) {
	if !distribution.IsOSS() {
		t.Fatalf("ccstand_oss build reports distribution %q", distribution.ID())
	}
	if got := updateManifestURL(); got != distribution.DefaultUpdateManifestURL {
		t.Fatalf("oss manifest = %q, want %q", got, distribution.DefaultUpdateManifestURL)
	}
	for name, got := range map[string]string{
		"manifest":   distribution.UpdateManifestURL(),
		"site":       distribution.BaseURL(),
		"disclaimer": distribution.ReplyDisclaimerText(),
	} {
		if !strings.Contains(got, distribution.DefaultPublicSite) {
			t.Fatalf("%s %q does not point at %q", name, got, distribution.DefaultPublicSite)
		}
		if strings.Contains(got, "//cc-stand.io") {
			t.Fatalf("%s %q points at the internal site", name, got)
		}
	}
}
