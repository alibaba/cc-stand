package bridge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func ingestTalkProfileMessages(f *talkEngineFixture, messages ...platformapi.Message) (int, error) {
	return f.engine.ingestProfileConversationForSubscription(context.Background(), f.engine.beginPollCycle(), 0, talkEngineProfile, f.transport,
		platformapi.ConversationMessages{ConversationID: "synthetic-direct-chat", SingleChat: true, Messages: messages}, downloadOpts{}, false)
}

func TestTalkProfileIngestKeepsLateReplyForOriginalApp(t *testing.T) {
	f := newTalkEngineFixture(t, dingconfig.SendPolicyAlways)
	status := f.start(t)
	f.poll(t) // The direct talk scan has completed before the profile reads.
	msg := f.peerMessage("profile-after-talk-scan", "正常 profile 轮询晚于 talk 扫描获得的合成回复")
	if _, err := ingestTalkProfileMessages(f, msg); err != nil {
		t.Fatal(err)
	}
	talk := f.engine.store.Talk(status.TalkID)
	if len(talk.Pending) != 1 || talk.Pending[0].ID != msg.ID || !f.engine.store.Seen(talk.HistorySubscriptionID, msg.ID) {
		t.Fatalf("profile ingest consumed an App input without durable ownership: %+v", talk)
	}
	_, err := f.engine.CloseTalk(context.Background(), talk.ID, f.closeRequest("profile-pending-close", status.EventID))
	requireTalkEngineError(t, err, "pending_messages")
	if _, err := ingestTalkProfileMessages(f, msg); err != nil {
		t.Fatal(err)
	}
	f.restart(t)         // The ownership must survive before the next direct read.
	f.transport.add(msg) // The next direct scan must dedup the same message.
	f.poll(t)
	f.poll(t)
	calls := f.app.deliveries()
	if len(calls) != 1 || !strings.Contains(calls[0].Prompt, msg.ID) || len(f.engine.store.Talk(talk.ID).Pending) != 0 || f.engine.store.MessageInInbox(talk.HistorySubscriptionID, msg.ID) {
		t.Fatalf("profile/direct re-ingest duplicated App input or ordinary inbox work: calls=%+v talk=%+v", calls, f.engine.store.Talk(talk.ID))
	}
}

func TestTalkProfileIngestUsesOpeningAndEchoFilters(t *testing.T) {
	f := newTalkEngineFixture(t, dingconfig.SendPolicyApproval)
	status := f.start(t)
	f.engine.ensurePlatformIdentity(context.Background(), "dingtalkdws", talkEngineProfile, f.transport)
	before := f.peerMessage("profile-before-approval", "提问获批前的上下文")
	if _, err := ingestTalkProfileMessages(f, before); err != nil {
		t.Fatal(err)
	}
	talk := f.engine.store.Talk(status.TalkID)
	if len(talk.Buffered) != 1 || talk.Buffered[0].ID != before.ID || len(talk.Pending) != 0 || len(f.app.deliveries()) != 0 {
		t.Fatalf("opening input was lost or triggered an unsent question: %+v", talk)
	}
	f.approve(t, f.startItem(t, talk.ID).ID)
	self := f.peerMessage("profile-self", "本人消息")
	self.SenderOpenID = "owner-open"
	agent := f.peerMessage("profile-agent", "平台 AI 消息")
	agent.AgentSent = platformapi.AgentSentYes
	other := f.peerMessage("profile-wrong-peer", "别人的消息")
	other.SenderOpenID = "another-synthetic-peer"
	echo := f.peerMessage("profile-outbound-echo", f.startRequest().Body)
	peer := f.peerMessage("profile-new-peer", "实际提问后的合成回复")
	if _, err := ingestTalkProfileMessages(f, self, agent, other, echo, peer); err != nil {
		t.Fatal(err)
	}
	f.poll(t)
	calls := f.app.deliveries()
	if len(calls) != 1 || !strings.Contains(calls[0].Prompt, peer.ID) {
		t.Fatalf("eligible reply did not reach original App: %+v", calls)
	}
	for _, msg := range []platformapi.Message{before, self, agent, other, echo} {
		if strings.Contains(calls[0].Prompt, msg.ID) {
			t.Fatalf("ineligible input %s reached original App", msg.ID)
		}
	}
}

func TestTalkProfileIngestFailedReferenceKeepsReplayBoundary(t *testing.T) {
	f := newTalkEngineFixture(t, dingconfig.SendPolicyAlways)
	status := f.start(t)
	f.poll(t)
	subID := f.cfg.Subscriptions[0].ID
	oldPoll, oldSync := f.engine.store.PollCursor(subID), f.engine.store.SyncCursor(subID)
	oldTalkScan := f.engine.store.Talk(status.TalkID).ScanCursor
	msg := f.peerMessage("profile-reference-retry", "引用提交失败后可重放的合成消息")
	fault := errors.New("synthetic talk reference commit failure")
	f.engine.beforeTalkReferenceCommit = func() { f.engine.store.SetFaultPersist(func() error { return fault }) }
	_, err := ingestTalkProfileMessages(f, msg)
	f.engine.store.SetFaultPersist(nil)
	f.engine.beforeTalkReferenceCommit = nil
	if !errors.Is(err, fault) {
		t.Fatalf("reference failure = %v", err)
	}
	talk := f.engine.store.Talk(status.TalkID)
	if f.engine.store.StoredMessages(subID, []string{msg.ID})[msg.ID].Content != msg.Content || len(talk.Pending) != 0 || talk.SeenMessageIDs[msg.ID] || f.engine.store.Seen(subID, msg.ID) || f.engine.store.PollCursor(subID) != oldPoll || f.engine.store.SyncCursor(subID) != oldSync || talk.ScanCursor != oldTalkScan {
		t.Fatalf("failed reference lost archive/replay boundary: %+v", talk)
	}
	if _, err := ingestTalkProfileMessages(f, msg); err != nil {
		t.Fatal(err)
	}
	if got := f.engine.store.Talk(talk.ID); len(got.Pending) != 1 || got.Pending[0].ID != msg.ID || !f.engine.store.Seen(subID, msg.ID) {
		t.Fatalf("retry did not recover the archived App input: %+v", got)
	}
}

func TestTalkProfileIngestCloseWaitsForReferences(t *testing.T) {
	for _, route := range []string{"profile", "default-last-message"} {
		t.Run(route, func(t *testing.T) {
			f := newTalkEngineFixture(t, dingconfig.SendPolicyAlways)
			status := f.start(t)
			f.poll(t)
			msg := f.peerMessage("close-race-"+route, "已归档而引用尚未提交的合成消息")
			archived, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			f.engine.beforeTalkReferenceCommit = func() { close(archived); <-release }
			ingested := make(chan error, 1)
			go func() {
				if route == "profile" {
					_, err := ingestTalkProfileMessages(f, msg)
					ingested <- err
				} else {
					ingested <- f.engine.ingestDefaultSubscriptionLastMessages(context.Background(), []defaultSubscriptionCandidate{{sub: f.cfg.Subscriptions[0], rule: dingconfig.DefaultSubscriptionRule{FirstMatch: dingconfig.FirstMatchCreateAndProcess}, msg: msg}})
				}
			}()
			select {
			case <-archived:
			case <-time.After(roundTestTimeout):
				t.Fatal("ingestion did not reach the archive/reference boundary")
			}
			if got := f.engine.store.StoredMessages(f.cfg.Subscriptions[0].ID, []string{msg.ID}); got[msg.ID].Content != msg.Content {
				t.Fatal("fixture did not archive the input before the reference pause")
			}
			closed := make(chan error, 1)
			go func() {
				_, err := f.engine.CloseTalk(context.Background(), status.TalkID, f.closeRequest("close-race", status.EventID))
				closed <- err
			}()
			select {
			case err := <-closed:
				t.Fatalf("close overtook archived App input: %v", err)
			case <-time.After(50 * time.Millisecond):
			}
			unblock()
			select {
			case err := <-ingested:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(roundTestTimeout):
				t.Fatal("reference commit did not finish")
			}
			select {
			case err := <-closed:
				requireTalkEngineError(t, err, "pending_messages")
			case <-time.After(roundTestTimeout):
				t.Fatal("close did not resume after reference commit")
			}
		})
	}
}

func TestTalkProfileIngestRejectsChangedAccount(t *testing.T) {
	f := newTalkEngineFixture(t, dingconfig.SendPolicyAlways)
	status := f.start(t)
	f.poll(t)
	subID := f.cfg.Subscriptions[0].ID
	oldPoll, oldSync := f.engine.store.PollCursor(subID), f.engine.store.SyncCursor(subID)
	f.transport.mu.Lock()
	f.transport.identity.UserID = "different-synthetic-account"
	f.transport.mu.Unlock()
	msg := f.peerMessage("changed-account-input", "不能归属冻结旧账号的消息")
	_, err := ingestTalkProfileMessages(f, msg)
	requireTalkEngineError(t, err, "not_authorized")
	talk := f.engine.store.Talk(status.TalkID)
	if len(talk.Pending) != 0 || f.engine.store.Seen(subID, msg.ID) || f.engine.store.PollCursor(subID) != oldPoll || f.engine.store.SyncCursor(subID) != oldSync || len(f.engine.store.StoredMessages(subID, []string{msg.ID})) != 0 {
		t.Fatalf("changed account advanced frozen App input: %+v", talk)
	}
}

func TestTalkProfileVerifiedMentionKeepsBodyForNewReference(t *testing.T) {
	f := newTalkEngineFixture(t, dingconfig.SendPolicyAlways)
	status := f.start(t)
	msg := f.peerMessage("verified-mention-reingest", "旧正文被裁剪之后到达的 verified mention")
	// A verified mention can revisit shared Seen even after history trimming.
	if err := f.engine.store.MarkSeen(f.cfg.Subscriptions[0].ID, msg.ID); err != nil {
		t.Fatal(err)
	}
	_, err := f.engine.ingestProfileConversationForSubscription(context.Background(), f.engine.beginPollCycle(), 0, talkEngineProfile, f.transport,
		platformapi.ConversationMessages{ConversationID: "synthetic-direct-chat", SingleChat: true, Messages: []platformapi.Message{msg}}, downloadOpts{}, true)
	if err != nil {
		t.Fatal(err)
	}
	talk := f.engine.store.Talk(status.TalkID)
	stored := f.engine.store.StoredMessages(talk.HistorySubscriptionID, []string{msg.ID})
	if len(talk.Pending) != 1 || talk.Pending[0].ID != msg.ID || stored[msg.ID].Content != msg.Content {
		t.Fatalf("verified mention created no durable reference/body: talk=%+v stored=%+v", talk, stored)
	}
}

func TestTalkProfileIngestPinsLateInputBeyondHistoryRetention(t *testing.T) {
	f := newTalkEngineFixture(t, dingconfig.SendPolicyAlways)
	subID := f.cfg.Subscriptions[0].ID
	// This late-arriving message will sort below the retained history window.
	newer := make([]platformapi.Message, maxStoredMessages)
	for i := range newer {
		newer[i] = f.peerMessage(fmt.Sprintf("newer-history-%d", i), "合成历史占位")
		newer[i].CreateTimeUnixMilli = time.Now().Add(time.Hour).UnixMilli() + int64(i)
	}
	if _, err := f.engine.store.PersistMessages(subID, newer, 0); err != nil {
		t.Fatal(err)
	}
	status := f.start(t)
	msg := f.peerMessage("late-profile-input-to-pin", "归档保留上限之外仍需交付的合成回复")
	if _, err := ingestTalkProfileMessages(f, msg); err != nil {
		t.Fatal(err)
	}
	f.restart(t)
	f.poll(t)
	calls := f.app.deliveries()
	if len(calls) != 1 || !strings.Contains(calls[0].Prompt, msg.ID) || !strings.Contains(calls[0].Prompt, msg.Content) || len(f.engine.store.Talk(status.TalkID).Pending) != 0 {
		t.Fatalf("history trimming lost the profile-owned App input: %+v", calls)
	}
}
