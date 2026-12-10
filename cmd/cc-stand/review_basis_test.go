package main

import (
	"github.com/alibaba/cc-stand/bridge"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReviewBasisCLI(t *testing.T) {
	basis := strings.Repeat("日志\n🌏", bridge.MaxReviewBasisChars/4)
	rawBasis, err := json.Marshal("  " + basis + "  ")
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"reply", "act"} {
		t.Run(kind, func(t *testing.T) {
			var got map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/internal/"+kind {
					t.Errorf("path %s", r.URL.Path)
				}
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Error(err)
				}
				io.WriteString(w, `{"status":"draft_created"}`)
			}))
			defer server.Close()
			cfg := writeExecuteTestConfig(t, server.URL)
			args := []string{"-config", cfg, "-stdin", "--item", "item-synthetic"}
			var err error
			if kind == "reply" {
				args = append(args, "--review-basis", "  "+basis+"  ")
				err = runReplyCommand(args, strings.NewReader("CUSTOMER"), io.Discard)
			} else {
				err = runActCommand(args, strings.NewReader(`{"revision":1,"actions":[{"ref":"a","type":"reply","content":"CUSTOMER","review_basis":`+string(rawBasis)+`}]}`), io.Discard)
			}
			if err != nil {
				t.Fatal(err)
			}
			if kind == "act" {
				got = got["actions"].([]any)[0].(map[string]any)
			}
			if got["content"] != "CUSTOMER" || got["review_basis"] != basis {
				t.Fatalf("payload %#v", got)
			}
		})
	}
}

func TestReviewBasisCLIRejectsInvalidBeforePost(t *testing.T) {
	for _, raw := range []string{`123`, `"\ud800"`, `"` + strings.Repeat("中", bridge.MaxReviewBasisChars+1) + `"`} {
		input := `{"actions":[{"ref":"a","type":"reply","content":"CUSTOMER","review_basis":` + raw + `}]}`
		if err := runActCommand([]string{"-stdin", "--item", "synthetic"}, strings.NewReader(input), io.Discard); err == nil || !strings.Contains(err.Error(), "review_basis") {
			t.Fatalf("error %v", err)
		}
	}
	for _, basis := range []string{"\xff", strings.Repeat("🌏", bridge.MaxReviewBasisChars+1)} {
		if err := runReplyCommand([]string{"-stdin", "--item", "synthetic", "--review-basis", basis}, strings.NewReader("CUSTOMER"), io.Discard); err == nil || !strings.Contains(err.Error(), "review_basis") {
			t.Fatalf("error %v", err)
		}
	}
}

func TestReviewBasisNotInMetadata(t *testing.T) {
	item := metadataTestItem()
	item.ActionPlan = &bridge.ActionPlan{Actions: []bridge.Action{{ActionID: "a", ActionRequest: bridge.ActionRequest{Ref: "a", Type: bridge.ActionTypeReply, Content: "CUSTOMER", ReviewBasis: "INTERNAL_BASIS_MARKER"}}}}
	data, err := json.Marshal(inboxItemMetadataOf(item))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "INTERNAL_BASIS_MARKER") || strings.Contains(string(data), "review_basis") {
		t.Fatal("internal review notes in metadata")
	}
}
