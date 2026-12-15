package dingtalkdws

import (
	"context"
	"testing"
)

func TestParseSendStatus(t *testing.T) {
	payload := []byte(`{"arguments":[],"errorCode":null,"errorMsg":null,"result":{"openConversationId":"cid/x","openMessageId":"msg-1","sendStatus":"SUCCESS"},"success":true}`)
	got, err := parseSendStatus(payload)
	if err != nil {
		t.Fatalf("parseSendStatus: %v", err)
	}
	if got.SendStatus != "SUCCESS" || got.OpenMessageID != "msg-1" || got.OpenConversationID != "cid/x" {
		t.Fatalf("unexpected result: %+v", got)
	}

	// empty result object still parses (caller treats blank status as inconclusive)
	got, err = parseSendStatus([]byte(`{"result":{},"success":true}`))
	if err != nil || got.SendStatus != "" {
		t.Fatalf("empty result should parse blank, got %+v err %v", got, err)
	}

	// malformed JSON errors
	if _, err := parseSendStatus([]byte(`{not-json`)); err == nil {
		t.Fatalf("malformed json should error")
	}
}

func TestSendReceiptFromJSONDoesNotInventMessageID(t *testing.T) {
	withID := sendReceiptFromJSON([]byte(`{"success":true,"result":{"openTaskId":"task-1","openMessageId":"msg-platform-1","openConversationId":"cid-platform-1"}}`), "uuid-1", "cid-known", "corp")
	if withID.OpenMessageID != "msg-platform-1" || withID.OpenConversationID != "cid-platform-1" || withID.OpenTaskID != "task-1" {
		t.Fatalf("send payload with a message id must keep that id: %+v", withID)
	}
	if withID.OpenMessageID == withID.OpenTaskID || withID.OpenMessageID == withID.UUID {
		t.Fatal("platform message id collapsed into the task id or the request uuid")
	}

	taskOnly := sendReceiptFromJSON([]byte(`{"success":true,"result":{"openTaskId":"task-only"}}`), "uuid-2", "cid-known", "corp")
	if taskOnly.OpenMessageID != "" || taskOnly.OpenConversationID != "" || taskOnly.OpenTaskID != "task-only" {
		t.Fatalf("task id must not be copied into the message id: %+v", taskOnly)
	}

	empty := sendReceiptFromJSON([]byte(`{"success":true,"result":{}}`), "uuid-3", "", "corp")
	if empty.OpenMessageID != "" || empty.OpenTaskID != "" || empty.UUID != "uuid-3" {
		t.Fatalf("empty send payload must not invent ids: %+v", empty)
	}
}

func TestQuerySendStatusGuard(t *testing.T) {
	a := &Adapter{}
	if _, err := a.QuerySendStatus(context.Background(), "", "   "); err == nil {
		t.Fatalf("empty openTaskId should error before any DWS call")
	}
}
