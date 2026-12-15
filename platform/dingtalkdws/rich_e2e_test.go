package dingtalkdws

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestRichMediaDwsE2E(t *testing.T) {
	if os.Getenv("CC_STAND_E2E_RICH") != "1" {
		t.Skip("set CC_STAND_E2E_RICH=1 to run real DWS rich media E2E")
	}
	adapter := New(map[string]any{"dws_bin": firstNonEmpty(os.Getenv("CC_STAND_E2E_DWS_BIN"), "dws")})
	ctx := context.Background()
	if docURL := strings.TrimSpace(os.Getenv("CC_STAND_E2E_DOC_URL")); docURL != "" {
		got, err := adapter.ReadDoc(ctx, RichRef{Kind: "doc", URL: docURL}, 5000)
		if err != nil {
			t.Fatalf("ReadDoc real DWS: %v", err)
		}
		if strings.TrimSpace(got.Text) == "" {
			t.Fatal("ReadDoc returned empty text")
		}
		t.Logf("doc title=%q chars=%d truncated=%v", got.Title, len([]rune(got.Text)), got.Truncated)
	}
	if minutesID := strings.TrimSpace(os.Getenv("CC_STAND_E2E_MINUTES_ID")); minutesID != "" {
		got, err := adapter.ReadMinutes(ctx, RichRef{Kind: "minutes", MinutesID: minutesID}, false, 5000)
		if err != nil {
			t.Fatalf("ReadMinutes real DWS: %v", err)
		}
		if strings.TrimSpace(got.Text) == "" {
			t.Fatal("ReadMinutes returned empty text")
		}
		t.Logf("minutes title=%q chars=%d truncated=%v", got.Title, len([]rune(got.Text)), got.Truncated)
	}
	if os.Getenv("CC_STAND_E2E_DOC_URL") == "" && os.Getenv("CC_STAND_E2E_MINUTES_ID") == "" {
		t.Skip("set CC_STAND_E2E_DOC_URL or CC_STAND_E2E_MINUTES_ID")
	}
}
