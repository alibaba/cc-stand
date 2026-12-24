package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// handoffFixture 在 continuityFixture 上加一份执行授权和一件由 amy 交代的事；默认「说明要我确认」。
type handoffFixture struct {
	*continuityFixture
	dir, id        string
	handoff, code  string
	lease, holder  string
	events, spoken int
}

func newHandoffFixture(t *testing.T) *handoffFixture {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &handoffFixture{continuityFixture: newContinuityFixture(t), dir: dir, holder: "watcher-1"}
	f.act = func(string) {} // 事项事件轮次照样真跑，只是 Stand 什么都不做
	f.grant(ExecutionGrantRequest{Dir: dir})
	f.id = f.start("导出加币种列", f.says("amy", "@我 导出加一列币种", platformapi.AgentSentNo)).ID
	return f
}

func (f *handoffFixture) grant(req ExecutionGrantRequest) *ExecutionGrant {
	f.t.Helper()
	grant, err := f.e.store.putExecutionGrant(context.Background(), f.cc.ID, req)
	if err != nil {
		f.t.Fatal(err)
	}
	f.e.reconcileHandoffs(context.Background())
	return grant
}

func (f *handoffFixture) says(user, text string, agentSent platformapi.AgentSentState) platformapi.Message {
	f.spoken++
	m := f.msg(fmt.Sprintf("said-%d", f.spoken), user, text)
	m.AgentSent, m.SenderOpenID = agentSent, "open-"+user
	return m
}

func (f *handoffFixture) instruct(text string) int64 {
	f.t.Helper()
	result := f.owner("instruct", MissionRecordRequest{ID: f.id, Text: text})
	f.handoff = result.HandoffID
	if result.Code != "" {
		f.code = result.Code
	}
	return result.Seq
}

func (f *handoffFixture) watch(change string) {
	f.t.Helper()
	f.owner("watch", MissionRecordRequest{ID: f.id, Change: change})
}

// call 是执行体或值守进程的一次调用；每次都是新的事件 ID，除非调用方给了。
func (f *handoffFixture) call(op string, req HandoffRequest) *HandoffResponse {
	f.t.Helper()
	response, err := f.try(op, req)
	if err != nil {
		f.t.Fatalf("handoff %s: %v", op, err)
	}
	f.idle()
	return response
}

// idle 等上报引出的事项事件轮次都收尾。它们在后台跑，还没收尾时会占着 Stand 的轮次身份。
func (f *handoffFixture) idle() {
	f.t.Helper()
	pending := func() (id string, waiting bool) {
		_, ledger := f.read(f.id)
		for i := range ledger {
			if e := &ledger[i]; e.Kind == missionKindQuestion && e.By == missionByExecutor || e.Kind == missionKindResult || e.Kind == missionKindProgress && e.Status != "throttled" {
				if e.RoundItemID == "" {
					return "", true
				}
				id = e.RoundItemID
			}
		}
		return id, false
	}
	last := ""
	waitFor(f.t, roundTestTimeout, func() bool { id, waiting := pending(); last = id; return !waiting }, "the executor's report to open its round")
	if last != "" {
		f.settled(last)
	}
}

func (f *handoffFixture) try(op string, req HandoffRequest) (*HandoffResponse, error) {
	if req.Handoff == "" && req.Code == "" {
		req.Handoff = f.handoff
	}
	if req.Event == "" {
		f.events++
		req.Event = fmt.Sprintf("event-%d", f.events)
	}
	if req.Dir == "" {
		req.Dir = f.dir
	}
	if req.Lease == "" {
		req.Lease = f.lease
	}
	return f.e.HandoffCommand(context.Background(), op, req)
}

func (f *handoffFixture) want(op string, req HandoffRequest, status, reason string) *HandoffResponse {
	f.t.Helper()
	response := f.call(op, req)
	if response.Status != status || response.Reason != reason {
		f.t.Fatalf("handoff %s = %s/%s, want %s/%s", op, response.Status, response.Reason, status, reason)
	}
	return response
}

func (f *handoffFixture) claim() {
	f.t.Helper()
	f.want("claim", HandoffRequest{Code: f.code}, "accepted", "")
}

// attach 让一个值守进程取得租约；没认领过的顺带认领。
func (f *handoffFixture) attach(holder string) {
	f.t.Helper()
	req := HandoffRequest{Holder: holder}
	if len(f.view(f.id).Handoff.Runs) == 0 && f.view(f.id).Handoff.ClaimedAt == nil {
		req.Code = f.code
	}
	f.holder, f.lease = holder, f.want("lease", req, "accepted", "").Lease
}

// watched 是交接、开值守、值守进程在线的起点；第一份说明还没被取走。
func watchedHandoff(t *testing.T) *handoffFixture {
	f := newHandoffFixture(t)
	f.instruct("第一段：导出加币种列。第二段：等样例放出来，照样例核对修正。")
	f.watch("on")
	f.attach("watcher-1")
	return f
}

// due 问 bridge 该不该起下一个回合。
func (f *handoffFixture) due() (run bool, recovers string) {
	f.t.Helper()
	response := f.call("renew", HandoffRequest{})
	return response.Run, response.Recovers
}

func (f *handoffFixture) startRun() string {
	f.t.Helper()
	return f.want("run-start", HandoffRequest{}, "accepted", "").RunID
}

func (f *handoffFixture) report(run, kind, text string) *HandoffResponse {
	f.t.Helper()
	req := HandoffRequest{RunID: run, Kind: kind, Text: text}
	if strings.HasPrefix(kind, "effect") {
		req.Effect = "建单"
	}
	return f.call("report", req)
}

func (f *handoffFixture) endRun(run, outcome string) *HandoffResponse {
	f.t.Helper()
	return f.call("run-end", HandoffRequest{RunID: run, Outcome: outcome})
}

// asks 走一个「读、存检查点、提问、结束」的回合，返回提问的序号。
func (f *handoffFixture) asks(question string) int64 {
	f.t.Helper()
	run := f.startRun()
	f.want("show", HandoffRequest{RunID: run}, "accepted", "")
	f.report(run, "checkpoint", "停在提问之前")
	f.want("ask", HandoffRequest{RunID: run, Text: question}, "accepted", "")
	f.endRun(run, runExit)
	return f.lastSeq(missionKindQuestion)
}

func (f *handoffFixture) lastSeq(kind string) int64 {
	f.t.Helper()
	_, ledger := f.read(f.id)
	for i := len(ledger) - 1; i >= 0; i-- {
		if ledger[i].Kind == kind {
			return ledger[i].Seq
		}
	}
	f.t.Fatalf("no %s in the ledger", kind)
	return 0
}

// answers 是 Stand 在一轮里把一条群消息指认成回答。
func (f *handoffFixture) answers(question int64, m platformapi.Message) MissionCommandResult {
	f.t.Helper()
	f.round(nil, m)
	return f.stand("answer", MissionRecordRequest{ID: f.id, Question: question, MessageID: m.ID})
}

// leaseGone 让租约过期，等于值守进程不见了。
func (f *handoffFixture) leaseGone() { f.setClock(f.offset + 2*missionLeaseSeconds*time.Second) }

func (f *handoffFixture) lastRun() MissionRunView {
	f.t.Helper()
	runs := f.view(f.id).Handoff.Runs
	return runs[len(runs)-1]
}

func (f *handoffFixture) pause() string {
	f.t.Helper()
	if w := f.view(f.id).Watch; w != nil {
		return w.PauseReason
	}
	return "off"
}

func packText(t *testing.T, r *HandoffResponse) string {
	t.Helper()
	if r.Pack == nil {
		t.Fatalf("no pack in %+v", r)
	}
	return r.Pack.Text()
}

func contains(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Fatalf("missing %q in:\n%s", part, text)
		}
	}
}

func TestHandoffCode(t *testing.T) {
	f := newHandoffFixture(t)
	f.instruct("导出加币种列")
	first := f.code
	elsewhere := t.TempDir()
	f.want("claim", HandoffRequest{Code: first, Dir: elsewhere}, "refused", "outside_grant")
	f.want("show", HandoffRequest{}, "refused", "not_claimed")
	f.code = f.owner("code", MissionRecordRequest{ID: f.id}).Code
	if _, err := f.try("claim", HandoffRequest{Code: first}); err == nil || err.Error() != "code_invalid" {
		t.Fatalf("the replaced code = %v", err)
	}
	f.setClock(handoffCodeTTL + time.Second)
	f.want("claim", HandoffRequest{Code: f.code}, "refused", "code_expired")
	f.code = f.owner("code", MissionRecordRequest{ID: f.id}).Code
	for range handoffCodeMaxRejects {
		f.want("claim", HandoffRequest{Code: f.code, Dir: elsewhere}, "refused", "outside_grant")
	}
	f.want("claim", HandoffRequest{Code: f.code}, "refused", "code_invalid")
	f.code = f.owner("code", MissionRecordRequest{ID: f.id}).Code

	sub := filepath.Join(f.dir, "repo")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	once := HandoffRequest{Code: strings.ToLower(f.code), Dir: sub, Event: "c1"}
	pack := packText(t, f.want("claim", once, "accepted", ""))
	contains(t, pack, "导出加币种列", packOnlyThis, packSummaryNote)
	rows := f.rows()
	if again := packText(t, f.want("claim", once, "accepted", "")); !strings.Contains(again, "导出加币种列") || f.count(f.id, missionKindHandoffClaimed)+f.count(f.id, missionKindRunStarted) != 2 {
		t.Fatalf("a retried claim must get the same handoff without a second record: %s\n%s", rows, f.rows())
	}
	f.want("claim", HandoffRequest{Code: f.code}, "refused", "code_used")
	if data := f.rows() + fmt.Sprint(f.view(f.id)); strings.Contains(data, strings.ReplaceAll(f.code, "-", "")) || strings.Contains(data, f.code) {
		t.Fatal("the plain code must not be stored or shown again")
	}
	f.refused("code", MissionRecordRequest{ID: f.id}, true, "already_claimed")
}

func TestHandoffReportsAreIdempotentAndFenced(t *testing.T) {
	f := newHandoffFixture(t)
	f.instruct("导出加币种列")
	f.claim()

	f.want("ask", HandoffRequest{Text: "三位字母还是数字？"}, "checkpoint_required", "")
	once := HandoffRequest{Event: "e1", Kind: "checkpoint", Text: "加了列"}
	f.want("report", once, "accepted", "")
	f.want("report", once, "duplicate", "")
	once.Text = "别的话"
	f.want("report", once, "conflict", "event_id_reused")
	if n := f.count(f.id, missionKindCheckpoint); n != 1 {
		t.Fatalf("%d checkpoints", n)
	}

	// 手上的内容旧了：不收提问，也不收结果；重新读过之后才收。
	f.instruct("表头用中文")
	f.want("ask", HandoffRequest{Text: "三位字母还是数字？"}, "stale", "")
	f.want("done", HandoffRequest{Text: "做完了"}, "stale", "")
	if r := f.report("", "progress", "做到一半"); r.Status != "accepted" || r.Control != "reload" {
		t.Fatalf("a report with unread news = %+v", r)
	}
	if r := f.report("", "progress", "又做了一点"); r.Status != "throttled" {
		t.Fatalf("progress within a minute = %+v", r)
	}
	f.want("show", HandoffRequest{}, "accepted", "")
	for i := range handoffMaxOpenQuestions {
		f.report("", "checkpoint", fmt.Sprintf("检查点 %d", i))
		f.want("ask", HandoffRequest{Text: fmt.Sprintf("问题 %d", i)}, "accepted", "")
	}
	f.report("", "checkpoint", "再问一个之前")
	f.want("ask", HandoffRequest{Text: "第四个"}, "throttled", "")

	f.want("done", HandoffRequest{Event: "d1", Text: "做完了"}, "accepted", "")
	f.want("done", HandoffRequest{Text: "再交一次"}, "finished", "")

	// 收回之后：重复的上报还认得出来，新的一律拒绝，迟到的结果只存着。
	f.owner("release", MissionRecordRequest{ID: f.id})
	if r := f.want("done", HandoffRequest{Event: "d1", Text: "做完了"}, "duplicate", handoffReleased); r.Control != "stop" {
		t.Fatalf("replay after release = %+v", r)
	}
	before := f.rows()
	for op, req := range map[string]HandoffRequest{
		"show": {}, "wait": {}, "ask": {Text: "还在吗"}, "report": {Kind: "progress", Text: "还在做"},
	} {
		if r := f.want(op, req, "fenced", handoffReleased); r.Control != "stop" || r.Pack != nil {
			t.Fatalf("%s after release = %+v", op, r)
		}
	}
	if f.rows() != before {
		t.Fatal("a fenced call wrote to the ledger")
	}
	late := HandoffRequest{Event: "late", Text: "迟到的结果"}
	f.want("done", late, "fenced", handoffReleased)
	f.want("done", late, "fenced", handoffReleased) // 回应丢了再交一次，不能变成「已经收过」
	if f.count(f.id, missionKindLateResult) != 1 || f.count(f.id, missionKindResult) != 1 {
		t.Fatal("a late result must be kept apart")
	}
}

// 回-1、回-2：来历记在 run_started 上；五种状态都是读的时候算出来的。
func TestHandoffRunStates(t *testing.T) {
	f := watchedHandoff(t)
	if run, recovers := f.due(); !run || recovers != "" {
		t.Fatalf("the first instruction should start a run: %v %q", run, recovers)
	}
	run := f.startRun()
	at := func(state string, interim bool) {
		t.Helper()
		if r := f.lastRun(); r.State != state || r.Interim != interim || r.Origin != runOriginWatch {
			t.Fatalf("run = %+v, want %s interim=%v", r, state, interim)
		}
	}
	at(runStateNotFetched, false)
	if due, _ := f.due(); due {
		t.Fatal("one run at a time")
	}
	f.want("show", HandoffRequest{RunID: run}, "accepted", "")
	at(runStateFetched, false)
	f.report(run, "checkpoint", "加了列")
	at(runStateWorking, false)
	f.leaseGone()
	at(runStateUnknown, true) // 只是眼下看着不在，续上租约就变回来
	f.want("renew", HandoffRequest{RunID: run}, "timeout", "")
	at(runStateWorking, false)
	f.leaseGone()
	f.attach("watcher-2")
	at(runStateUnknown, false)
	if n := f.count(f.id, missionKindRunEnded); n != 1 {
		t.Fatalf("%d run_ended", n)
	}
	if strings.Contains(f.rows(), runStateWorking) || strings.Contains(f.rows(), runStateFetched) {
		t.Fatal("run states must not be stored")
	}
	_, ledger := f.read(f.id)
	started := ledger.runs(f.handoff)[0].started
	if started.LeaseID == "" || started.FromSeq == 0 || started.ToSeq < started.FromSeq {
		t.Fatalf("run_started = %+v", started)
	}

	f.want("report", HandoffRequest{RunID: run, Kind: "progress", Text: "我还在写"}, "run_closed", "run_closed") // 回-7
	next := f.startRun()
	f.want("show", HandoffRequest{RunID: next}, "accepted", "")
	f.want("done", HandoffRequest{RunID: next, Text: "做完了"}, "accepted", "")
	f.endRun(next, runExit)
	at(runStateDone, false)

	attended := newHandoffFixture(t)
	attended.instruct("导出加币种列")
	attended.claim()
	_, ledger = attended.read(attended.id)
	if started := ledger.runs(attended.handoff)[0].started; started.Origin != runOriginAttended || started.LeaseID != "" {
		t.Fatalf("a claimed run = %+v", started)
	}
}

// 回-3、回-5、回-6：值守进程那一栏，每一行怎么断、断完该不该补起、为什么停。
func TestWatchRecoveryTable(t *testing.T) {
	fetched := func(f *handoffFixture) string {
		run := f.startRun()
		f.want("show", HandoffRequest{RunID: run}, "accepted", "")
		return run
	}
	die := func(f *handoffFixture) { f.leaseGone(); f.attach(f.holder + "+") }
	for _, tc := range []struct {
		name           string
		play           func(*handoffFixture)
		run, recovers  bool
		pause, stopped string
	}{
		{name: "both died before reading", run: true, play: func(f *handoffFixture) { f.startRun(); die(f) }},
		{name: "both died after reading", run: true, recovers: true, play: func(f *handoffFixture) { fetched(f); die(f) }},
		{name: "both died after a checkpoint", run: true, recovers: true, play: func(f *handoffFixture) { f.report(fetched(f), "checkpoint", "加了列"); die(f) }},
		{name: "both died twice", pause: watchPauseRunUnknown, stopped: missionMarkWatchPaused, play: func(f *handoffFixture) { fetched(f); die(f); fetched(f); die(f) }},
		{name: "died with an unfinished effect", pause: watchPauseRunUnknown, stopped: missionMarkWatchPaused, play: func(f *handoffFixture) { f.report(fetched(f), "effect-intent", "去建一张单"); die(f) }},
		{name: "exited with an unfinished effect", pause: watchPauseRunUnknown, stopped: missionMarkWatchPaused, play: func(f *handoffFixture) {
			run := fetched(f)
			f.report(run, "effect-intent", "去建一张单")
			f.endRun(run, runExit)
		}},
		{name: "finished effect", run: true, recovers: true, play: func(f *handoffFixture) {
			run := fetched(f)
			f.report(run, "effect-intent", "去建一张单")
			f.report(run, "effect-done", "建好了")
			die(f)
		}},
		{name: "died after asking", play: func(f *handoffFixture) {
			run := fetched(f)
			f.report(run, "checkpoint", "问之前")
			f.want("ask", HandoffRequest{RunID: run, Text: "三位字母还是数字？"}, "accepted", "")
			die(f)
		}},
		{name: "died after the result", stopped: missionMarkUntold, play: func(f *handoffFixture) {
			f.want("done", HandoffRequest{RunID: fetched(f), Text: "做完了"}, "accepted", "")
			die(f)
		}},
		{name: "one empty run", run: true, recovers: true, play: func(f *handoffFixture) { f.endRun(fetched(f), runExit) }},
		{name: "never read", run: true, play: func(f *handoffFixture) { f.endRun(f.startRun(), runExit) }},
		{name: "two empty runs", pause: watchPauseEmptyRuns, stopped: missionMarkWatchPaused, play: func(f *handoffFixture) { f.endRun(fetched(f), runExit); f.endRun(fetched(f), runExit) }},
		{name: "the retry left nothing", pause: watchPauseEmptyRuns, stopped: missionMarkWatchPaused, play: func(f *handoffFixture) { fetched(f); die(f); f.endRun(fetched(f), runExit) }},
		{name: "two unread runs", pause: watchPauseEmptyRuns, stopped: missionMarkWatchPaused, play: func(f *handoffFixture) { f.endRun(f.startRun(), runExit); f.endRun(f.startRun(), runTimeout) }},
		{name: "exited with only a checkpoint", stopped: missionMarkRunStopped, play: func(f *handoffFixture) {
			run := fetched(f)
			f.report(run, "checkpoint", "加了列")
			f.endRun(run, runExit)
		}},
		{name: "timed out with only a checkpoint", stopped: missionMarkRunStopped, play: func(f *handoffFixture) {
			run := fetched(f)
			f.report(run, "checkpoint", "加了列")
			f.endRun(run, runTimeout)
		}},
		{name: "aborted by the owner", run: true, recovers: true, play: func(f *handoffFixture) { f.endRun(fetched(f), runAborted) }},
		{name: "aborts do not count as empty", run: true, play: func(f *handoffFixture) {
			f.endRun(f.startRun(), runExit)
			f.endRun(f.startRun(), runAborted)
			if _, l := f.read(f.id); l.emptyStreak(f.openHandoff()) != 1 {
				f.t.Fatal("an aborted run neither counts nor clears")
			}
		}},
		{name: "a new lease clears the empty streak", run: true, play: func(f *handoffFixture) {
			f.endRun(f.startRun(), runExit)
			die(f)
			f.endRun(f.startRun(), runExit)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := watchedHandoff(t)
			tc.play(f)
			today, streak := f.view(f.id).Watch.Today, f.view(f.id).Watch.Streak
			if today != 0 || streak != 0 {
				t.Fatalf("recovery must not use up the budget: %d %d", today, streak)
			}
			if got := f.pause(); got != tc.pause {
				t.Fatalf("pause = %q, want %q", got, tc.pause)
			}
			v := f.view(f.id)
			if stopped := slices.IndexFunc(v.Stopped, func(s MissionStopped) bool { return s.Kind == tc.stopped }); tc.stopped != "" && stopped < 0 || tc.stopped == "" && len(v.Stopped) != 0 {
				t.Fatalf("stopped = %+v, want %q", v.Stopped, tc.stopped)
			}
			if tc.pause == watchPauseEmptyRuns {
				if r := f.call("renew", HandoffRequest{}); r.Control != "stop" || r.Reason != watchPauseEmptyRuns {
					t.Fatalf("the watcher should be told to leave: %+v", r)
				}
				f.lease = ""
				f.want("lease", HandoffRequest{Holder: "again"}, "refused", "watch_paused")
				return
			}
			run, recovers := f.due()
			if run != tc.run || (recovers != "") != tc.recovers {
				t.Fatalf("due = %v %q", run, recovers)
			}
			if !tc.recovers {
				return
			}
			id := f.startRun()
			text := packText(t, f.want("show", HandoffRequest{RunID: id}, "accepted", ""))
			contains(t, text, "上一回合", "这一回合是接着它的", packVerifyFirst)
		})
	}
}

func (f *handoffFixture) openHandoff() *MissionHandoff {
	m, err := f.e.store.missionWithLedger(context.Background(), f.id)
	if err != nil {
		f.t.Fatal(err)
	}
	return openHandoff(m.handoffs)
}

// 悬空动作先停下来，本人说核对过了才补起一次；换成重新交接也能接上。
func TestWatchVerifiedAfterUnknown(t *testing.T) {
	hang := func() *handoffFixture {
		f := watchedHandoff(t)
		run := f.startRun()
		f.want("show", HandoffRequest{RunID: run}, "accepted", "")
		f.report(run, "effect-intent", "去建一张单")
		f.leaseGone()
		f.attach("watcher-2")
		return f
	}
	f := hang()
	contains(t, f.view(f.id).Stopped[0].Text, "建单", "结果未知")
	f.refused("watch", MissionRecordRequest{ID: f.id, Change: "resume"}, true, "verify_required")
	f.instruct("另外把表头改成中文") // 有新说明也不起：先核对现场
	if run, _ := f.due(); run {
		t.Fatal("nothing may start before the owner verified")
	}
	f.watch("verified")
	run, _ := f.due()
	if !run || f.pause() != "" {
		t.Fatalf("after verified: run=%v pause=%q", run, f.pause())
	}
	id := f.startRun()
	f.want("show", HandoffRequest{RunID: id}, "accepted", "")
	f.leaseGone()
	f.attach("watcher-3")
	if run, recovers := f.due(); !run || recovers != id {
		t.Fatalf("the run after verified is an ordinary one, it gets its own retry: %v %q", run, recovers)
	}

	f = hang()
	again := f.owner("rehandoff", MissionRecordRequest{ID: f.id})
	if f.pause() != "" {
		t.Fatalf("a new handoff lifts run_unknown: %q", f.pause())
	}
	old := f.handoff
	f.want("renew", HandoffRequest{Handoff: old}, "accepted", handoffReplaced)
	f.handoff, f.code, f.lease = again.HandoffID, again.Code, ""
	f.want("lease", HandoffRequest{Holder: "watcher-4"}, "refused", "code_required")
	f.lease = f.want("lease", HandoffRequest{Holder: "watcher-4", Code: f.code}, "accepted", "").Lease
	text := packText(t, f.want("show", HandoffRequest{RunID: f.startRun()}, "accepted", ""))
	contains(t, text, "第 2 次交接", "本人重新交接", "先核对，不要直接重做")
}

// 停在「先核对」的，值守关掉再开也绕不过去，换个值守进程来接也一样。
func TestWatchOffAndOnStillNeedsVerifying(t *testing.T) {
	read := func(f *handoffFixture) string {
		run := f.startRun()
		f.want("show", HandoffRequest{RunID: run}, "accepted", "")
		return run
	}
	leave := func(f *handoffFixture) {
		f.want("lease-release", HandoffRequest{}, "accepted", "")
		f.lease = ""
	}
	for _, tc := range []struct {
		name string
		play func(*handoffFixture)
	}{
		{"paused before it was switched off", func(f *handoffFixture) {
			run := read(f)
			f.report(run, "effect-intent", "去建一张单")
			f.endRun(run, runExit)
			f.watch("off")
			leave(f)
		}},
		{"switched off during the run", func(f *handoffFixture) {
			run := read(f)
			f.report(run, "effect-intent", "去建一张单")
			f.watch("off")
			f.endRun(run, runAborted)
			leave(f)
		}},
		{"the retry broke too", func(f *handoffFixture) {
			f.endRun(read(f), runAborted)
			f.endRun(read(f), runAborted)
			f.watch("off")
			leave(f)
		}},
		{"the retry was cut by switching off", func(f *handoffFixture) {
			f.endRun(read(f), runAborted)
			run := read(f)
			f.watch("off")
			f.endRun(run, runAborted)
			leave(f)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := watchedHandoff(t)
			tc.play(f)
			last := f.lastRun().ID
			if v := f.view(f.id); len(v.Stopped) != 1 {
				t.Fatalf("stopped = %+v", v.Stopped)
			} else {
				contains(t, v.Stopped[0].Text, "请先核对现场", "我核对过了接着做")
			}
			f.refused("watch", MissionRecordRequest{ID: f.id, Change: "on"}, true, "verify_required")
			f.instruct("另外把表头改成中文") // 有新说明也一样
			f.refused("watch", MissionRecordRequest{ID: f.id, Change: "on"}, true, "verify_required")
			f.watch("verified")
			f.refused("watch", MissionRecordRequest{ID: f.id, Change: "verified"}, true, "nothing_to_verify")
			f.watch("on")
			f.attach("watcher-2")
			if run, _ := f.due(); !run || f.pause() != "" {
				t.Fatalf("after verified: run=%v pause=%q", run, f.pause())
			}
			id := f.startRun()
			if id == last {
				t.Fatal("a new run")
			}
			contains(t, packText(t, f.want("show", HandoffRequest{RunID: id}, "accepted", "")), "本人已经核对过现场")
		})
	}

	// 开着的时候没有回合在跑，本人贴命令起的执行体却留下了悬空的动作：值守来接手也先停。
	f := newHandoffFixture(t)
	f.instruct("导出加币种列")
	f.claim()
	f.report("", "effect-intent", "去建一张单")
	f.watch("on") // 它还在做，这时还说不上断
	f.attach("watcher-1")
	f.want("run-start", HandoffRequest{}, "refused", "nothing_to_run")
	if run, _ := f.due(); run || f.pause() != watchPauseRunUnknown {
		t.Fatalf("run=%v pause=%q", run, f.pause())
	}
	f.watch("verified")
	run := read(f)
	text := packText(t, f.want("show", HandoffRequest{RunID: run}, "accepted", ""))
	contains(t, text, "动作 建单", "先看清做没做成")
	f.report(run, "effect-done", "已经建好了")
	if text := packText(t, f.want("show", HandoffRequest{RunID: run}, "accepted", "")); strings.Contains(text, "先看清做没做成") {
		t.Fatalf("a finished effect is still listed:\n%s", text)
	}

	// 补起的回合提了问才断，不算断得不清楚；问题后来有了回答，也不能反过来要人核对。
	f = watchedHandoff(t)
	f.endRun(read(f), runAborted)
	retry := read(f)
	f.report(retry, "checkpoint", "停在提问之前")
	f.want("ask", HandoffRequest{RunID: retry, Text: "三位字母还是数字？"}, "accepted", "")
	f.endRun(retry, runAborted)
	f.answers(f.lastSeq(missionKindQuestion), f.says("amy", "三位字母", platformapi.AgentSentNo))
	if run, recovers := f.due(); !run || recovers != "" || f.pause() != "" {
		t.Fatalf("run=%v recovers=%q pause=%q", run, recovers, f.pause())
	}
}

// 补起的那个又是空回合，本人恢复之后也不再补：要接着做得有新的内容。
func TestWatchRetriesOnce(t *testing.T) {
	f := watchedHandoff(t)
	for range 2 {
		run := f.startRun()
		f.want("show", HandoffRequest{RunID: run}, "accepted", "")
		f.endRun(run, runExit)
	}
	if f.pause() != watchPauseEmptyRuns {
		t.Fatalf("pause = %q", f.pause())
	}
	f.watch("resume")
	if run, recovers := f.due(); run {
		t.Fatalf("a second retry, recovers %q", recovers)
	}
	if v := f.view(f.id); len(v.Stopped) != 1 || v.Stopped[0].Kind != missionMarkRunStopped {
		t.Fatalf("stopped = %+v", v.Stopped)
	}
	f.instruct("接着做")
	if run, recovers := f.due(); !run || recovers != "" {
		t.Fatalf("run=%v recovers=%q", run, recovers)
	}
}

// 回合因为一条回答而起，没读就断了，这时本人撤回了那条回答：已经没有要交给它的东西，不补起。
func TestUnreadRunIsNotRetriedAfterRetraction(t *testing.T) {
	f := watchedHandoff(t)
	question := f.asks("三位字母还是数字？")
	f.answers(question, f.says("amy", "三位字母", platformapi.AgentSentNo))
	run := f.startRun()
	f.owner("retract", MissionRecordRequest{ID: f.id, Question: question})
	f.endRun(run, runAborted)
	if run, recovers := f.due(); run {
		t.Fatalf("started again, recovers %q", recovers)
	}
}

// 回-4、回-8、回-9：没有值守，执行体是本人贴命令起的。bridge 不起任何东西，只写明停在哪。
func TestAttendedRuns(t *testing.T) {
	silent := func(f *handoffFixture) string {
		f.setClock(f.offset + handoffStaleAfter + time.Minute)
		v := f.view(f.id)
		i := slices.IndexFunc(v.Stopped, func(s MissionStopped) bool { return s.Kind == missionStatusSilent })
		if i < 0 || v.Status != missionStatusSilent {
			t.Fatalf("status %s, stopped %+v", v.Status, v.Stopped)
		}
		if r := f.lastRun(); r.State != runStateUnknown || !r.Interim {
			t.Fatalf("run = %+v", r)
		}
		return v.Stopped[i].Text
	}
	claimed := func() *handoffFixture {
		f := newHandoffFixture(t)
		f.instruct("导出加币种列")
		f.claim()
		return f
	}

	f := claimed()
	contains(t, silent(f), "取走了台账", "之后没有任何记录")
	f.report("", "checkpoint", "加了列")
	if v := f.view(f.id); v.Status != missionStatusRunning || len(v.Stopped) != 0 {
		t.Fatalf("calling again clears it: %s %+v", v.Status, v.Stopped)
	}
	contains(t, silent(f), "最后留下的是", "检查点")
	f.report("", "effect-intent", "去建一张单")
	contains(t, silent(f), "建单", "结果未知")
	if n := f.count(f.id, missionKindRunStarted); n != 1 {
		t.Fatalf("bridge started something: %d runs", n)
	}

	ends := func(f *handoffFixture, status string) {
		t.Helper()
		if n := f.count(f.id, missionKindRunEnded); n != 1 {
			t.Fatalf("%d run_ended, want 1", n)
		}
		if _, l := f.read(f.id); l.runs(f.handoff)[0].ended.Status != status {
			t.Fatalf("ended as %s, want %s", l.runs(f.handoff)[0].ended.Status, status)
		}
	}
	f = claimed() // 交结果
	f.want("done", HandoffRequest{Text: "做完了"}, "accepted", "")
	ends(f, runSuperseded)

	f = claimed() // 自己取到下一批
	f.instruct("表头用中文")
	f.want("show", HandoffRequest{}, "accepted", "")
	ends(f, runSuperseded)
	if n := f.count(f.id, missionKindRunStarted); n != 2 {
		t.Fatalf("reading new content opens the next run: %d", n)
	}

	f = claimed() // 交接结束，什么交代都没有
	f.owner("release", MissionRecordRequest{ID: f.id, Reason: handoffLost})
	ends(f, runUnknown)

	f = claimed() // 交接结束，留着没回答的问题
	f.report("", "checkpoint", "问之前")
	f.want("ask", HandoffRequest{Text: "三位字母还是数字？"}, "accepted", "")
	f.owner("release", MissionRecordRequest{ID: f.id})
	ends(f, runSuperseded)
}

// 回-9：不带回合标识。恰好一个开着的归它；值守开着而没有回合时，内容给看，但不算取走。
func TestCallsWithoutRunID(t *testing.T) {
	f := watchedHandoff(t)
	packText(t, f.want("show", HandoffRequest{}, "accepted", ""))
	if run, _ := f.due(); !run || f.count(f.id, missionKindRunFetched) != 0 {
		t.Fatal("a look from outside must not take the content away from the next run")
	}
	run := f.startRun()
	f.want("show", HandoffRequest{}, "accepted", "")
	f.report("", "checkpoint", "没带标识")
	if r := f.lastRun(); r.ID != run || len(r.Records) != 1 {
		t.Fatalf("the record belongs to the only open run: %+v", r)
	}
	f.endRun(run, runExit)
	f.report("", "checkpoint", "没有回合开着")
	_, ledger := f.read(f.id)
	if last := ledger.last(); last.Kind != missionKindCheckpoint || last.RunID != "" {
		t.Fatalf("with no open run the record belongs to none: %+v", last)
	}
}

// 回-10、分-7：撤销执行授权。值守开着和没开着，结果一样；关注的人和长期跟进不变。
func TestGrantRevoked(t *testing.T) {
	for _, watching := range []bool{true, false} {
		t.Run(fmt.Sprintf("watch=%v", watching), func(t *testing.T) {
			f := newHandoffFixture(t)
			f.follow(f.id, true)
			f.owner("members", MissionRecordRequest{ID: f.id, Change: "add", Person: &MissionPerson{UserID: "bob", Name: "乙"}})
			f.instruct("导出加币种列")
			run := ""
			if watching {
				f.watch("on")
				f.attach("watcher-1")
				run = f.startRun()
				f.want("show", HandoffRequest{RunID: run}, "accepted", "")
			} else {
				f.claim()
			}
			f.grant(ExecutionGrantRequest{State: grantRevoked})
			v := f.view(f.id)
			if v.Handoff.Open || v.Handoff.EndReason != handoffRevoked || !slices.Contains(v.Marks, missionMarkGrant) {
				t.Fatalf("handoff = %+v, marks %v", v.Handoff, v.Marks)
			}
			f.want("show", HandoffRequest{RunID: run}, "fenced", handoffRevoked)
			if watching {
				if r := f.call("renew", HandoffRequest{RunID: run}); r.Control != "stop" || r.Reason != handoffRevoked {
					t.Fatalf("renew = %+v", r)
				}
				f.want("run-end", HandoffRequest{RunID: run, Outcome: runAborted}, "accepted", handoffRevoked)
				if f.pause() != watchPauseHandoffEnded {
					t.Fatalf("pause = %s", f.pause())
				}
			}
			if n := f.count(f.id, missionKindRunEnded); n != 1 {
				t.Fatalf("%d run_ended", n)
			}
			if record, _ := f.read(f.id); record.Follow == nil || len(record.Members) != 1 {
				t.Fatalf("follow and members must stay: %+v", record)
			}
			if got := f.listeners("bob"); !slices.Equal(got, []string{f.id}) {
				t.Fatalf("still listening to members: %v", got)
			}
			f.refused("instruct", MissionRecordRequest{ID: f.id, Text: "接着做"}, true, "grant_required")
		})
	}
}

// 权-1、权-2：开值守的条件。
func TestWatchNeedsAReviewedInstruction(t *testing.T) {
	f := newHandoffFixture(t)
	f.refused("watch", MissionRecordRequest{ID: f.id, Change: "on"}, true, "instruction_required")
	f.grant(ExecutionGrantRequest{ConfirmHandoff: boolPtr(false)})
	f.round(nil, f.says("amy", "@我 再加一列", platformapi.AgentSentNo))
	submitted := f.stand("submit", MissionRecordRequest{ID: f.id, Text: "再加一列"})
	if submitted.Status != "effective" || submitted.Code != "" {
		t.Fatalf("submit with confirmation off = %+v", submitted)
	}
	_, ledger := f.read(f.id)
	if got := ledger.entry(submitted.Seq); got.EffectiveBy != effectiveByCCSetting || len(got.Basis) != 1 {
		t.Fatalf("instruction = %+v", got)
	}
	f.refused("watch", MissionRecordRequest{ID: f.id, Change: "on"}, true, "instructions_unreviewed")
	f.owner("watch", MissionRecordRequest{ID: f.id, Change: "on", Reviewed: []int64{submitted.Seq}})
	_, ledger = f.read(f.id)
	if last := ledger.last(); last.Change != "on" || !slices.Equal(last.Reviewed, []int64{submitted.Seq}) {
		t.Fatalf("watch_changed = %+v", last)
	}
	f.cc.Boundary = &CCBoundary{AllowedActions: []string{string(ActionTypeReact)}}
	f.putCC()
	f.watch("off")
	f.refused("watch", MissionRecordRequest{ID: f.id, Change: "on"}, true, "no_outbound")
}

// 开着值守的时候变得不能外发，就停下来；能外发了也要本人恢复。
func TestWatchPausesWhenNothingCanBeSent(t *testing.T) {
	for name, allow := range map[string]func(*handoffFixture, bool){
		"conversation": func(f *handoffFixture, on bool) {
			f.e.pollMu.Lock()
			f.e.cfg.Subscriptions[0].Enabled = boolPtr(on)
			f.e.pollMu.Unlock()
		},
		"boundary": func(f *handoffFixture, on bool) {
			f.cc.Boundary = nil
			if !on {
				f.cc.Boundary = &CCBoundary{AllowedActions: []string{string(ActionTypeReact)}}
			}
			f.putCC()
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := watchedHandoff(t)
			question := f.asks("三位字母还是数字？")
			allow(f, false)
			if run, _ := f.due(); run || f.pause() != watchPauseNoOutbound {
				t.Fatalf("run %v, paused for %q", run, f.pause())
			}
			allow(f, true)
			if run, _ := f.due(); run || f.pause() != watchPauseNoOutbound {
				t.Fatalf("resumed by itself: run %v, paused for %q", run, f.pause())
			}
			if got := f.answers(question, f.says("amy", "三位字母", platformapi.AgentSentNo)); got.Status != "pending" {
				t.Fatalf("an answer while paused = %+v", got)
			}
			f.watch("resume")
			if f.pause() != "" {
				t.Fatalf("still paused for %q", f.pause())
			}
		})
	}
}

// 权-3、权-5、权-6、权-7：等到了条件直接往下做，说明之外的要求停下来等本人。
func TestWhatWakesTheNextRun(t *testing.T) {
	f := watchedHandoff(t)
	question := f.asks("三位字母还是数字？")
	if run, _ := f.due(); run {
		t.Fatal("waiting for the answer")
	}
	if f.view(f.id).Status != missionStatusAnswer {
		t.Fatalf("status = %s", f.view(f.id).Status)
	}

	unsure := f.says("amy", "大概是三位字母吧", platformapi.AgentSentYes)
	f.round(nil, unsure)
	pending := f.stand("answer", MissionRecordRequest{ID: f.id, Question: question, MessageID: unsure.ID, Unsure: true})
	if run, _ := f.due(); run || pending.Status != "pending" {
		t.Fatalf("an unsure answer must wait: %+v", pending)
	}
	f.owner("settle", MissionRecordRequest{ID: f.id, Seq: pending.Seq, Change: "adopt"})
	if run, _ := f.due(); !run {
		t.Fatal("the adopted answer is a reason to go on")
	}
	run := f.startRun()
	text := packText(t, f.want("show", HandoffRequest{RunID: run}, "accepted", ""))
	contains(t, text, "三位字母还是数字？", "大概是三位字母吧", "Agent 代发", packQuoteNote)
	f.want("done", HandoffRequest{RunID: run, Text: "第一段做完了"}, "accepted", "")
	f.endRun(run, runExit)

	// 对方一句话既让条件成立，又提了新要求：前半句叫醒，后半句等本人。
	f.round(nil, f.says("amy", "样例周三放出来", platformapi.AgentSentYes))
	condition := f.expect(f.id, "样例放出来")
	mixed := f.says("amy", "样例放好了，另外把文件名也改成带日期的", platformapi.AgentSentYes)
	f.round(nil, mixed)
	if got := f.stand("answer", MissionRecordRequest{ID: f.id, Question: condition, MessageID: mixed.ID}); got.Status != "answered" {
		t.Fatalf("condition = %+v", got)
	}
	extra := f.stand("submit", MissionRecordRequest{ID: f.id, Text: "文件名带日期", MessageIDs: []string{mixed.ID}})
	if extra.Status != "pending" || extra.Reason != "confirm_handoff" {
		t.Fatalf("submit = %+v", extra)
	}
	if due, _ := f.due(); !due {
		t.Fatal("the condition alone starts the run")
	}
	if v := f.view(f.id); v.Watch.Today != 1 || v.Watch.Streak != 1 {
		t.Fatalf("only the condition counts against the budget: %+v", v.Watch)
	}
	run = f.startRun()
	text = packText(t, f.want("show", HandoffRequest{RunID: run}, "accepted", ""))
	contains(t, text, "已满足", "另有 1 份说明在等本人确认")
	if strings.Contains(text, "文件名带日期") {
		t.Fatal("an unconfirmed instruction reached the executor")
	}
	f.want("done", HandoffRequest{RunID: run, Text: "第二段做完了"}, "accepted", "")
	f.endRun(run, runExit)
	if due, _ := f.due(); due {
		t.Fatal("nothing is due before the owner confirms")
	}
	settled := f.owner("settle", MissionRecordRequest{ID: f.id, Seq: extra.Seq, Change: "adopt"})
	_, ledger := f.read(f.id)
	if got := ledger.entry(settled.Seq); got.EffectiveBy != effectiveByOwner || got.Adopted != extra.Seq {
		t.Fatalf("instruction = %+v", got)
	}
	if due, _ := f.due(); !due {
		t.Fatal("the confirmed instruction starts the run")
	}
	if v := f.view(f.id); v.Watch.Today != 1 || v.Watch.Streak != 0 {
		t.Fatalf("the owner's confirmation is not an automatic exchange, and clears the streak: %+v", v.Watch)
	}

	// 摘-7：写在「下一步」里的话不叫醒任何人。
	run = f.startRun()
	f.want("show", HandoffRequest{RunID: run}, "accepted", "")
	f.want("done", HandoffRequest{RunID: run, Text: "改好了"}, "accepted", "")
	f.endRun(run, runExit)
	f.round(nil, f.says("amy", "@我 知道了", platformapi.AgentSentNo))
	f.stand("update", MissionRecordRequest{ID: f.id, Brief: &MissionBriefRequest{Next: stringPointer("让执行体把金额改成以分为单位")}})
	if due, _ := f.due(); due {
		t.Fatal("a summary is not an instruction")
	}
	for _, section := range f.want("show", HandoffRequest{}, "accepted", "").Pack.Sections {
		has := slices.ContainsFunc(section.Items, func(i HandoffItem) bool { return strings.Contains(i.Text, "以分为单位") })
		if has != (section.Key == packMission) || has && section.Note != packSummaryNote {
			t.Fatalf("section %s holds the summary line: %v (%s)", section.Key, has, section.Note)
		}
	}
}

// 权-4、权-9、权-10、权-11：预算从台账现算，到了就停，不自己恢复。
func TestWatchBudget(t *testing.T) {
	exchange := func(f *handoffFixture, agentSent platformapi.AgentSentState) MissionCommandResult {
		f.t.Helper()
		question := f.asks(fmt.Sprintf("第 %d 个问题", f.spoken))
		got := f.answers(question, f.says("amy", "答一句", agentSent))
		f.setClock(f.offset + 11*time.Minute) // 避开一小时六问的上限
		f.want("renew", HandoffRequest{}, map[bool]string{true: "accepted", false: "timeout"}[got.Status == "answered"], "")
		return got
	}
	t.Run("no human", func(t *testing.T) {
		f := watchedHandoff(t)
		for i := range watchDefaultStreak {
			if got := exchange(f, platformapi.AgentSentYes); got.Status != "answered" {
				t.Fatalf("exchange %d = %+v", i, got)
			}
		}
		got := exchange(f, platformapi.AgentSentUnknown) // 没标明的也不算真人
		if got.Status != "pending" || got.Reason != watchPauseNoHuman || f.pause() != watchPauseNoHuman {
			t.Fatalf("the fourth = %+v, pause %s", got, f.pause())
		}
		f.watch("resume")
		if v := f.view(f.id).Watch; v.Today != 0 || v.Streak != 0 || v.State != watchOn {
			t.Fatalf("resuming starts over: %+v", v)
		}
		f.owner("settle", MissionRecordRequest{ID: f.id, Seq: got.Seq, Change: "adopt"})
		if run, _ := f.due(); !run {
			t.Fatal("the adopted answer goes on")
		}
	})
	t.Run("a person speaks", func(t *testing.T) {
		f := watchedHandoff(t)
		exchange(f, platformapi.AgentSentYes)
		exchange(f, platformapi.AgentSentYes)
		if v := f.view(f.id).Watch; v.Streak != 2 {
			t.Fatalf("streak = %d", v.Streak)
		}
		exchange(f, platformapi.AgentSentNo)
		if v := f.view(f.id).Watch; v.Streak != 0 || v.Today != 3 {
			t.Fatalf("after a person: %+v", v)
		}
	})
	t.Run("daily", func(t *testing.T) {
		f := watchedHandoff(t)
		f.owner("watch", MissionRecordRequest{ID: f.id, Change: "limits", DailyLimit: 2, StreakLimit: 100})
		exchange(f, platformapi.AgentSentNo)
		exchange(f, platformapi.AgentSentNo)
		got := exchange(f, platformapi.AgentSentNo)
		if _, ledger := f.read(f.id); got.Reason != watchPauseDailyBudget || f.pause() != watchPauseDailyBudget || ledger.last().Reason != watchPauseDailyBudget && f.count(f.id, missionKindPending) != 1 {
			t.Fatalf("the third = %+v, pause %s", got, f.pause())
		}
		f.days(1)
		if v := f.view(f.id).Watch; v.PauseReason != watchPauseDailyBudget || v.Today != 0 {
			t.Fatalf("midnight must not resume by itself: %+v", v)
		}
		f.watch("resume")
		if f.pause() != "" {
			t.Fatal("resume")
		}
	})
}

// 权-8：值守关着，三种继续条件各到一次，都只留在台账里等人来接。
func TestWatchOffStartsNothing(t *testing.T) {
	f := watchedHandoff(t)
	question := f.asks("三位字母还是数字？")
	f.watch("off")
	if r := f.call("renew", HandoffRequest{}); r.Control != "stop" || r.Reason != "watch_off" {
		t.Fatalf("renew = %+v", r)
	}
	f.want("lease-release", HandoffRequest{}, "accepted", "")
	f.lease = ""
	f.want("lease", HandoffRequest{Holder: "watcher-2"}, "refused", "watch_off")
	unread := func(n int) {
		t.Helper()
		if h := f.view(f.id).Handoff; len(h.Unread) != n || h.Attention == "" {
			t.Fatalf("unread = %v %q, want %d", h.Unread, h.Attention, n)
		}
	}
	f.answers(question, f.says("amy", "三位字母", platformapi.AgentSentYes))
	unread(1)
	condition := f.expect(f.id, "样例放出来")
	f.answers(condition, f.says("amy", "样例放好了", platformapi.AgentSentYes))
	unread(2)
	f.instruct("金额以分为单位")
	unread(3)
	if n := f.count(f.id, missionKindRunStarted); n != 1 {
		t.Fatalf("%d runs", n)
	}
	f.watch("on") // 再开起来，三条一起交给同一个回合
	f.attach("watcher-2")
	run := f.startRun()
	f.want("show", HandoffRequest{RunID: run}, "accepted", "")
	if due, _ := f.due(); due {
		t.Fatal("one run takes them all")
	}
	if h := f.view(f.id).Handoff; len(h.Unread) != 0 || h.Attention != "" {
		t.Fatalf("after reading: %+v", h)
	}
}

// 分-1～6：授权和事项各管各的；关注的人说什么都要本人看过。
func TestMembersNeverAuthorize(t *testing.T) {
	f := watchedHandoff(t)
	before := f.grant(ExecutionGrantRequest{ConfirmHandoff: boolPtr(false)})
	person := func(id string) MissionRecordRequest {
		return MissionRecordRequest{ID: f.id, Change: "add", Person: &MissionPerson{UserID: id, Name: id}}
	}
	f.owner("members", person("bob"))
	question := f.asks("三位字母还是数字？")
	due := func(why string) {
		t.Helper()
		if run, _ := f.due(); run {
			t.Fatal(why)
		}
	}
	theirs := f.says("bob", "三位字母", platformapi.AgentSentNo)
	f.round(nil, theirs)
	candidate := MissionRecordRequest{ID: f.id, Question: question, MessageID: theirs.ID}
	f.refused("answer", candidate, false, "answer_needs_unsure")
	candidate.Unsure = true
	if got := f.stand("answer", candidate); got.Status != "pending" {
		t.Fatalf("a member's answer = %+v", got)
	}
	due("a member's answer started a run")
	f.round(nil, f.says("bob", "再加一列汇率", platformapi.AgentSentNo))
	if got := f.stand("submit", MissionRecordRequest{ID: f.id, Text: "再加一列汇率"}); got.Status != "pending" || got.Reason != "not_requester" {
		t.Fatalf("a member's request = %+v", got)
	}
	due("a member's request started a run")
	if v := f.view(f.id).Watch; v.Today != 0 {
		t.Fatalf("members use no budget: %+v", v)
	}
	if got := f.listeners("carol"); len(got) != 0 {
		t.Fatalf("a grant must not widen who is heard: %v", got)
	}

	after, err := f.e.store.ExecutionGrant(context.Background(), f.cc.ID)
	if err != nil || *after != *before {
		t.Fatalf("members changed the grant: %+v %v", after, err)
	}
	for i := range 4 {
		f.owner("members", person(fmt.Sprintf("p%d", i)))
	}
	f.refused("members", person("sixth"), true, "too_many_members")
	record, _ := f.read(f.id)
	sub := filepath.Join(f.dir, "repo")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if changed := f.grant(ExecutionGrantRequest{Dir: sub}); changed.Generation != before.Generation+1 {
		t.Fatalf("a new directory is a new generation: %+v", changed)
	}
	if now, _ := f.read(f.id); len(now.Members) != len(record.Members) || now.Follow != nil {
		t.Fatalf("the grant changed the mission: %+v", now)
	}

	// 分-1：两边的请求体没有同名字段。
	fields := func(v any) map[string]bool {
		data, _ := json.Marshal(v)
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		out := map[string]bool{}
		for k := range m {
			out[k] = true
		}
		return out
	}
	on := true
	mission := fields(MissionRecordRequest{On: &on, Change: "x", Person: &MissionPerson{}, DailyLimit: 1, StreakLimit: 1, Reserved: []string{"x"}, ReminderDays: 1})
	for k := range fields(ExecutionGrantRequest{State: "x", Dir: "x", Access: "x", ConfirmHandoff: &on, AnswerBinding: "x", ConfirmAgentSent: &on}) {
		if mission[k] {
			t.Fatalf("%q is in both requests", k)
		}
	}
}

// 关了确认，也只有发起人的消息和本人在控制台打的字能直接生效；没有触发消息的轮次一律等本人。
func TestSubmitWaitsWithoutARequesterMessage(t *testing.T) {
	f := newHandoffFixture(t)
	f.grant(ExecutionGrantRequest{ConfirmHandoff: boolPtr(false)})
	for _, c := range []struct {
		name, status, reason string
		set                  func(*InboxItem)
	}{
		{"relayed", "pending", "not_requester", func(i *InboxItem) {
			i.SubscriptionMessage = &SubscriptionMessage{ID: "relayed", Content: "再加一列"}
		}},
		{"scheduled", "pending", "not_requester", func(*InboxItem) {}},
		{"console_not_owner", "pending", "not_requester", func(i *InboxItem) {
			i.ConsoleOrigin, i.Instructions = true, []UserInstruction{{Content: "再加一列"}}
		}},
		{"console_owner", "effective", "", func(i *InboxItem) {
			i.ConsoleOrigin, i.Instructions = true, []UserInstruction{{Content: "再加一列", OwnerAuthored: true}}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			item := f.round(nil)
			c.set(item)
			if err := f.e.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			got := f.stand("submit", MissionRecordRequest{ID: f.id, Text: "再加一列 " + c.name})
			if got.Status != c.status || got.Reason != c.reason {
				t.Fatalf("submit = %+v", got)
			}
		})
	}
}

// 两件事交到同一个目录：后一件由 Stand 提的说明要本人看过才生效。
func TestSubmitWaitsWhenTheDirectoryIsBusy(t *testing.T) {
	f := newHandoffFixture(t)
	f.instruct("第一件")
	f.grant(ExecutionGrantRequest{ConfirmHandoff: boolPtr(false)})
	second := f.start("第二件", f.says("amy", "@我 第二件", platformapi.AgentSentNo))
	if got := f.stand("submit", MissionRecordRequest{ID: second.ID, Text: "第二件"}); got.Status != "pending" || got.Reason != "dir_busy" {
		t.Fatalf("submit = %+v", got)
	}
	if v := f.view(second.ID); v.Handoff != nil || len(v.Pending) != 1 || v.Pending[0].Hint == "" {
		t.Fatalf("view = %+v", v.Pending)
	}
	f.grant(ExecutionGrantRequest{ConfirmAgentSent: boolPtr(true)})
	f.round(nil, f.says("amy", "再来一条", platformapi.AgentSentYes))
	if got := f.stand("submit", MissionRecordRequest{ID: f.id, Text: "再来一条"}); got.Reason != "agent_sent" {
		t.Fatalf("submit = %+v", got)
	}
}

// 同一次交接同一时刻只有一个值守进程；请求丢了响应再来一次，不多起一个回合。
func TestWatchLease(t *testing.T) {
	f := watchedHandoff(t)
	f.want("lease", HandoffRequest{Holder: "other"}, "refused", "watcher_active")
	f.want("lease", HandoffRequest{Holder: "watcher-1"}, "accepted", "")
	start := HandoffRequest{Event: "start-1"}
	run := f.want("run-start", start, "accepted", "").RunID
	if again := f.want("run-start", start, "duplicate", "").RunID; again != run {
		t.Fatalf("replayed start gave %s, want %s", again, run)
	}
	f.want("run-start", HandoffRequest{}, "refused", "nothing_to_run")
	f.want("run-end", HandoffRequest{RunID: run, Outcome: runExit}, "accepted", "")
	f.want("run-end", HandoffRequest{RunID: run, Outcome: runExit}, "duplicate", "")
	if n := f.count(f.id, missionKindRunEnded); n != 1 {
		t.Fatalf("%d run_ended", n)
	}
	old := f.lease
	f.want("lease-release", HandoffRequest{}, "accepted", "")
	f.attach("other") // 正常退出的不用等过期
	if r := f.call("renew", HandoffRequest{Lease: old}); r.Control != "stop" || r.Reason != "lease_lost" {
		t.Fatalf("the old lease = %+v", r)
	}
	f.want("run-start", HandoffRequest{Lease: old}, "accepted", "lease_lost")
	outside := HandoffRequest{Holder: "third", Dir: t.TempDir()}
	f.want("lease-release", HandoffRequest{}, "accepted", "")
	f.want("lease", outside, "refused", "outside_grant")
}

// 长轮询在内容生效时马上返回，不等到时限。
func TestWaitAndRenewWakeUp(t *testing.T) {
	f := watchedHandoff(t)
	question := f.asks("三位字母还是数字？")
	woke := make(chan *HandoffResponse, 1)
	go func() {
		r, _ := f.e.HandoffCommand(context.Background(), "renew", HandoffRequest{Handoff: f.handoff, Lease: f.lease, TimeoutMS: 20000})
		woke <- r
	}()
	time.Sleep(50 * time.Millisecond)
	began := time.Now()
	f.answers(question, f.says("amy", "三位字母", platformapi.AgentSentYes))
	select {
	case r := <-woke:
		if r == nil || !r.Run || time.Since(began) > missionPollInterval {
			t.Fatalf("renew = %+v after %s", r, time.Since(began))
		}
	case <-time.After(roundTestTimeout):
		t.Fatal("renew did not return")
	}

	attended := newHandoffFixture(t)
	attended.instruct("导出加币种列")
	attended.claim()
	if r := attended.want("wait", HandoffRequest{}, "timeout", ""); r.Pack != nil {
		t.Fatalf("wait = %+v", r)
	}
	attended.instruct("表头用中文")
	text := packText(t, attended.want("wait", HandoffRequest{TimeoutMS: 1000}, "accepted", ""))
	if contains(t, text, "表头用中文"); strings.Contains(text, "导出加币种列") {
		t.Fatal("wait returns only what is new")
	}
}

// 执行体的入口只认交接 ID、接手码和租约；带着轮次身份来的一律拒绝。授权只有本人能改。
func TestHandoffHTTPIdentities(t *testing.T) {
	f := newHandoffFixture(t)
	f.instruct("导出加币种列")
	server := &Server{engine: f.e, config: f.e.cfg, clients: map[chan sseMessage]bool{}, ownerControlToken: strings.Repeat("o", 32)}
	send := func(method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
		data, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(data))
		r.RemoteAddr = "127.0.0.1:1"
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, r)
		return w
	}
	stand := map[string]string{ProxyTurnCapabilityHeader: f.turn, ProxySubscriptionHeader: f.sub.ID}
	owner := map[string]string{OwnerControlTokenHeader: server.ownerControlToken}
	before := f.rows()
	for _, op := range []string{"claim", "show", "ask", "report", "done", "wait", "lease", "renew", "run-start", "run-end", "lease-release"} {
		if w := send(http.MethodPost, "/api/internal/handoff/"+op, HandoffRequest{Handoff: f.handoff, Code: f.code, Dir: f.dir}, stand); w.Code != http.StatusForbidden {
			t.Fatalf("%s from a round = %d %s", op, w.Code, w.Body)
		}
	}
	if w := send(http.MethodPut, "/api/cc/"+f.cc.ID+"/grant", ExecutionGrantRequest{Access: grantAccessRead}, stand); w.Code != http.StatusForbidden {
		t.Fatalf("a round changed the grant: %d %s", w.Code, w.Body)
	}
	if f.rows() != before {
		t.Fatal("a refused request wrote something")
	}
	w := send(http.MethodPost, "/api/internal/handoff/claim", HandoffRequest{Code: f.code, Dir: f.dir}, nil)
	var response HandoffResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK || response.Status != "accepted" || response.HandoffID != f.handoff {
		t.Fatalf("claim = %d %s", w.Code, w.Body)
	}
	if w := send(http.MethodPut, "/api/cc/"+f.cc.ID+"/grant", ExecutionGrantRequest{Access: grantAccessRead}, owner); w.Code != http.StatusOK {
		t.Fatalf("the owner's grant = %d %s", w.Code, w.Body)
	}
	if v := f.view(f.id); v.Handoff.Open || v.Handoff.EndReason != handoffRevoked {
		t.Fatalf("a changed grant ends the handoff: %+v", v.Handoff)
	}
}

// 结束一件事：值守开着时 Stand 只能提议；本人结束时交接一并结束、值守关掉，重开不恢复。
func TestArchiveWithAnOpenHandoff(t *testing.T) {
	f := watchedHandoff(t)
	if got := f.stand("archive", MissionRecordRequest{ID: f.id}); got.Reason != "end_proposed" {
		t.Fatalf("archive while watching = %+v", got)
	}
	f.watch("off")
	f.grant(ExecutionGrantRequest{ConfirmAgentSent: boolPtr(true)})
	f.round(nil, f.says("amy", "这一阶段没问题了", platformapi.AgentSentYes))
	if got := f.stand("archive", MissionRecordRequest{ID: f.id}); got.Reason != "end_proposed" {
		t.Fatalf("archive on an agent's word = %+v", got)
	}
	f.watch("on")
	f.owner("archive", MissionRecordRequest{ID: f.id, Reason: "done"})
	v := f.view(f.id)
	if v.Handoff.Open || v.Handoff.EndReason != handoffDone || v.Watch != nil || v.Status != missionStatusEnded {
		t.Fatalf("after the end: %+v %+v %s", v.Handoff, v.Watch, v.Status)
	}
	f.owner("reopen", MissionRecordRequest{ID: f.id})
	if v := f.view(f.id); v.Handoff.Open || v.Watch != nil || v.Status != missionStatusPickup {
		t.Fatalf("after reopening: %+v %+v %s", v.Handoff, v.Watch, v.Status)
	}
}

func TestHandoffPackStaysWithinItsLimit(t *testing.T) {
	f := newHandoffFixture(t)
	first := f.instruct(strings.Repeat("说", handoffTextMaxRunes))
	for i := range 30 {
		f.owner("note", MissionRecordRequest{ID: f.id, Text: fmt.Sprintf("第 %d 条 ", i) + strings.Repeat("记", 1900)})
	}
	for range 4 {
		f.instruct(strings.Repeat("明", handoffTextMaxRunes))
	}
	pack := f.want("claim", HandoffRequest{Code: f.code}, "accepted", "").Pack
	if n := len([]rune(pack.Text())); n > packMaxRunes+2000 {
		t.Fatalf("pack has %d runes", n)
	}
	for _, s := range pack.Sections {
		switch s.Key {
		case packInstructions:
			if len(s.Items) != 5 || s.Items[0].Seq != first {
				t.Fatalf("instructions must never be dropped: %d", len(s.Items))
			}
		case packFollowups:
			if len(s.Items) == 0 || len(s.Items) > packMaxItems || !strings.Contains(s.Items[len(s.Items)-1].Text, "第 29 条") {
				t.Fatalf("the newest notes stay: %d", len(s.Items))
			}
		}
	}
}
