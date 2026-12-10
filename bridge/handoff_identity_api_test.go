package bridge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

func TestHandoffIdentityProxyAPI(t *testing.T) {
	engine, _, _ := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	server := mustNewServer(t, filepath.Join(t.TempDir(), "config.yaml"), engine.cfg, engine)
	sub := engine.cfg.Subscriptions[0]
	items := engine.store.ListInbox()
	itemID := items[0].ID
	installTestProxyTurnCapability(t, engine, sub.ID, itemID)
	worker := engine.workerFor(sub)
	worker.setActiveProxy(itemID, 1, 1, 0, 0)
	defer worker.clearActiveProxy(itemID)
	turn, err := engine.ResolveProxyTurnContext(sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	callStable := func(title, description, stableKey, subscription, capability string) (*httptest.ResponseRecorder, HandoffIdentity) {
		payload := map[string]string{"proxy_subscription_id": subscription, "title": title, "description": description}
		if stableKey != "" {
			payload["stable_key"] = stableKey
		}
		body, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/internal/proxy/handoff-id", strings.NewReader(string(body)))
		req.Header.Set(ProxyTurnCapabilityHeader, capability)
		rr := httptest.NewRecorder()
		server.Handler().ServeHTTP(rr, req)
		var identity HandoffIdentity
		_ = json.Unmarshal(rr.Body.Bytes(), &identity)
		return rr, identity
	}
	call := func(title, description, subscription, capability string) (*httptest.ResponseRecorder, HandoffIdentity) {
		return callStable(title, description, "", subscription, capability)
	}
	for _, capability := range []string{"", "expired"} {
		rr, identity := call("任务", "内容", sub.ID, capability)
		if rr.Code == http.StatusOK || identity.RequestID != "" {
			t.Fatalf("invalid capability accepted: %d", rr.Code)
		}
	}
	if _, err := os.Stat(handoffIdentityPath(engine.Config().Runtime.DataDir)); !os.IsNotExist(err) {
		t.Fatalf("rejected request wrote identity store: %v", err)
	}
	rr, first := call("任务", "正文含换行\n和 $(命令)，只作为参数", sub.ID, turn.Capability)
	if rr.Code != http.StatusOK || first.SubscriptionID != sub.ID || first.RequestID == "" {
		t.Fatalf("prepare failed: %d %s", rr.Code, rr.Body.String())
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rr, repeated := call("任务", "正文含换行\n和 $(命令)，只作为参数", sub.ID, turn.Capability)
			if rr.Code != http.StatusOK || repeated != first {
				t.Errorf("retry changed identity: %d %#v", rr.Code, repeated)
			}
		}()
	}
	wg.Wait()
	_, second := call("另一任务", "另一份内容", sub.ID, turn.Capability)
	if second.RequestID == first.RequestID || second.RequestID == "" {
		t.Fatal("different tasks must have different IDs")
	}
	for _, input := range [][3]string{{"", "内容", sub.ID}, {"任务", "", sub.ID}, {"任务", "内容", "other-sub"}} {
		rr, _ := call(input[0], input[1], input[2], turn.Capability)
		if rr.Code == http.StatusOK {
			t.Fatal("invalid task/scope accepted")
		}
	}
	// A new reader must see the same durable ID, without an Execution session.
	task, _ := json.Marshal([2]string{"任务", "正文含换行\n和 $(命令)，只作为参数"})
	id, err := EnsureHandoffIdentity(engine.Config().Runtime.DataDir, sub.ID, itemID, string(task))
	if err != nil || id != first.RequestID {
		t.Fatalf("durable lookup = %q, %v", id, err)
	}
	if len(engine.store.ListInbox()) != len(items) {
		t.Fatal("preparing an ID created a task or reply")
	}

	rr, stable := callStable("任务", "正文含换行\n和 $(命令)，只作为参数", "mr-9", sub.ID, turn.Capability)
	if rr.Code != http.StatusOK || stable.RequestID == "" || stable.RequestID == first.RequestID {
		t.Fatalf("stable key = %d %#v", rr.Code, stable)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rr.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if _, extra := raw["stable_key"]; extra || len(raw) != 2 {
		t.Fatalf("receipt gained fields: %s", rr.Body.String())
	}
	rr, repeated := callStable("任务", "正文含换行\n和 $(命令)，只作为参数", " mr-9 ", sub.ID, turn.Capability)
	if rr.Code != http.StatusOK || repeated != stable {
		t.Fatalf("stable retry = %d %#v", rr.Code, repeated)
	}
	rr, _ = callStable("另一标题", "另一正文", "mr-9", sub.ID, turn.Capability)
	if rr.Code != http.StatusConflict {
		t.Fatalf("fingerprint mismatch = %d %s", rr.Code, rr.Body.String())
	}
	// The refusal is the Proxy's only steer here: it cannot reproduce the first
	// card's text, so the message must send it to "already handed off, check the
	// peer" instead of "retry with the original title".
	if body := rr.Body.String(); !strings.Contains(body, "不换键补交") || strings.Contains(body, "请用首次的标题和内容重试") {
		t.Fatalf("conflict diagnostic lost its steer: %s", body)
	}
	rr, blank := callStable("任务", "内容", "   ", sub.ID, turn.Capability)
	if rr.Code == http.StatusOK || blank.RequestID != "" {
		t.Fatalf("blank stable key accepted: %d", rr.Code)
	}
	// Shape failures classify as 400 even when a caller skips the CLI's own
	// pre-validation; they must not read as a fingerprint conflict.
	rr, invalid := callStable("任务", "内容", "mr 9", sub.ID, turn.Capability)
	if rr.Code != http.StatusBadRequest || invalid.RequestID != "" {
		t.Fatalf("invalid stable key = %d %s", rr.Code, rr.Body.String())
	}
	// `-mr-1` breaks the first-character rule while every one of its characters
	// is in the allowed set, so a charset-only message would send the operator
	// looking at the wrong thing.
	rr, invalid = callStable("任务", "内容", "-mr-1", sub.ID, turn.Capability)
	if rr.Code != http.StatusBadRequest || invalid.RequestID != "" {
		t.Fatalf("leading punctuation key = %d %s", rr.Code, rr.Body.String())
	}
	if body := rr.Body.String(); !strings.Contains(body, "以字母或数字开头") {
		t.Fatalf("400 body does not name the first-character rule: %s", body)
	}

	worker.clearActiveProxy(itemID)
	rr, _ = call("任务", "内容", sub.ID, turn.Capability)
	if rr.Code == http.StatusOK {
		t.Fatal("completed Proxy turn can still prepare submissions")
	}
}

func TestHandoffIdentityCorruptStoreDoesNotReplaceID(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(handoffIdentityPath(dir), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if id, err := EnsureHandoffIdentity(dir, "sub", "item", "task"); err == nil || id != "" {
		t.Fatalf("corrupt store generated replacement: %q %v", id, err)
	}
}
