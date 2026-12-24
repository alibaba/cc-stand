package bridge

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"
)

// 回合：执行体的一次「起来、读、做、结束」。三条记录（开始、读取、结束）落台账，状态读时现算。
const (
	runOriginAttended = "attended" // 本人自己起的执行体，bridge 不知道它什么时候退出
	runOriginWatch    = "watch"    // 值守进程起的

	runExit       = "exit"       // 自己退出
	runTimeout    = "timeout"    // 到时限，被值守结束
	runAborted    = "aborted"    // 本人中止，或者值守收到了停止指示
	runSuperseded = "superseded" // 自己接手的：交了结果，或者读了下一批
	runUnknown    = "unknown"    // 没有人来上报，由 bridge 补记

	missionLeaseSeconds = 90
	missionPollInterval = 2 * time.Second
)

// 回合的五种状态。
const (
	runStateNotFetched = "还没读取"
	runStateFetched    = "已读取"
	runStateWorking    = "执行中"
	runStateDone       = "已完成"
	runStateUnknown    = "结果未知"
)

// MissionLease：同一次交接同一时刻至多一个值守进程。过没过期读时现算，没有时钟去清它。
type MissionLease struct {
	ID         string    `json:"id"`
	Holder     string    `json:"holder"`
	AcquiredAt time.Time `json:"acquired_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

func (l *MissionLease) alive(now time.Time) bool { return l != nil && now.Before(l.ExpiresAt) }

type missionRun struct {
	ID, Origin, Recovers, LeaseID string

	started, fetched, ended *MissionLedgerEntry
	records                 []*MissionLedgerEntry // 归到这个回合名下的上报
	result                  *MissionLedgerEntry
}

type runEnd struct {
	outcome    string
	exitCode   *int
	durationMS int64
	by         string
}

func (l missionLedger) runs(handoffID string) []*missionRun {
	var runs []*missionRun
	byID := map[string]*missionRun{}
	for i := range l {
		e := &l[i]
		if e.HandoffID != handoffID || e.RunID == "" {
			continue
		}
		if e.Kind == missionKindRunStarted {
			run := &missionRun{ID: e.RunID, Origin: e.Origin, Recovers: e.Recovers, LeaseID: e.LeaseID, started: e}
			runs, byID[e.RunID] = append(runs, run), run
			continue
		}
		run := byID[e.RunID]
		if run == nil {
			continue
		}
		switch e.Kind {
		case missionKindRunFetched:
			run.fetched = e
		case missionKindRunEnded:
			run.ended = e
		default:
			run.records = append(run.records, e)
			if e.Kind == missionKindResult {
				run.result = e
			}
		}
	}
	return runs
}

func (l missionLedger) run(handoffID, runID string) *missionRun {
	for _, run := range l.runs(handoffID) {
		if run.ID == runID {
			return run
		}
	}
	return nil
}

func (l missionLedger) lastRun(handoffID string) *missionRun {
	if runs := l.runs(handoffID); len(runs) != 0 {
		return runs[len(runs)-1]
	}
	return nil
}

func (l missionLedger) openRun(handoffID string) *missionRun {
	if run := l.lastRun(handoffID); run != nil && run.ended == nil {
		return run
	}
	return nil
}

// unanswered：这个回合提过问题，还没有回答。
func (l missionLedger) unanswered(run *missionRun) bool {
	return slices.ContainsFunc(run.records, func(e *MissionLedgerEntry) bool {
		if e.Kind != missionKindQuestion {
			return false
		}
		c := l.condition(e.Seq)
		return c != nil && c.open()
	})
}

// accounted：这个回合有没有交代——交了结果，或者留下了还没回答的提问。有交代的不补起。
func (l missionLedger) accounted(run *missionRun) bool { return run.result != nil || l.unanswered(run) }

// state 只看台账、租约和「很久没有调用」，不落库。interim 表示结果未知只是眼下读到的：
// 租约过期之后又续上，它就变回来。
func (l missionLedger) state(h *MissionHandoff, run *missionRun, now time.Time) (state string, interim bool) {
	if run.ended != nil {
		if run.ended.Status == runUnknown {
			return runStateUnknown, false
		}
		return runStateDone, false
	}
	switch {
	case run.Origin == runOriginAttended && now.Sub(h.LastCallAt) > handoffStaleAfter && now.After(h.WaitingUntil),
		run.Origin != runOriginAttended && !h.Lease.alive(now):
		return runStateUnknown, true
	case run.fetched == nil:
		return runStateNotFetched, false
	case len(run.records) == 0:
		return runStateFetched, false
	}
	return runStateWorking, false
}

// text 是给人看的一句：这个回合怎么结束的、断在哪条之后。
func (l missionLedger) runText(run *missionRun) string {
	last := "什么都没有留下"
	if n := len(run.records); n != 0 {
		last = "最后留下的是" + missionEntryText(run.records[n-1])
	}
	switch {
	case run.ended == nil:
		return "还没有结束，" + last
	case run.result != nil:
		return "交了结果"
	case l.unanswered(run):
		return "提了问，在等回答"
	}
	how := map[string]string{runExit: "自己结束了", runTimeout: "到时限被结束", runAborted: "被中止", runSuperseded: "结束了", runUnknown: "结果未知"}[run.ended.Status]
	return how + "，没有交结果也没有提问，" + last
}

// endRun 记下一个回合的结束，并按恢复表判断值守还能不能往下走。
func (m *missionTx) endRun(h *MissionHandoff, run *missionRun, end runEnd) error {
	by := end.by
	if by == "" {
		by = missionByBridge
	}
	empty := run.Origin != runOriginAttended && len(run.records) == 0 && (end.outcome == runExit || end.outcome == runTimeout)
	if _, err := m.appendTo(h.ID, missionKindRunEnded, "ended:"+run.ID, MissionLedgerData{
		By: by, RunID: run.ID, Status: end.outcome, ExitCode: end.exitCode, DurationMS: end.durationMS, Empty: empty,
	}); err != nil {
		return err
	}
	if run.Origin == runOriginAttended || !h.Open {
		return nil
	}
	switch {
	case m.ledger.unverified(h.ID):
		return m.pauseWatch(watchPauseRunUnknown)
	case run.Recovers != "" && empty:
		return m.pauseWatch(watchPauseEmptyRuns)
	case empty && m.ledger.emptyStreak(h) >= watchEmptyRunLimit:
		return m.pauseWatch(watchPauseEmptyRuns)
	}
	return nil
}

// emptyStreak 从后往前数连续的空回合：换了租约、本人恢复过、或者碰到不空的回合就停。被中止的不算，也不打断。
func (l missionLedger) emptyStreak(h *MissionHandoff) int {
	resumed := l.watchResumedAt()
	runs, n := l.runs(h.ID), 0
	for i := len(runs) - 1; i >= 0; i-- {
		run := runs[i]
		if run.ended == nil {
			continue
		}
		if run.Origin == runOriginAttended || h.Lease == nil || run.LeaseID != h.Lease.ID || run.ended.Seq < resumed {
			break
		}
		if run.ended.Empty {
			n++
		} else if len(run.records) != 0 {
			break
		}
	}
	return n
}

// unverified：停在说不清的地方，本人还没有核对过——不能重做的动作说了要做、没说做完，或者补起的那一次
// 又断了。每次都从台账现看，不靠值守记着的暂停原因：值守关掉再开，那个原因就没有了。
func (l missionLedger) unverified(handoffID string) bool {
	if len(l.unresolvedEffects(handoffID)) != 0 {
		return true
	}
	run := l.lastRun(handoffID)
	if run == nil || run.ended == nil || run.Recovers == "" || run.ended.Status != runAborted && run.ended.Status != runUnknown {
		return false
	}
	// 有没有交代要按断的那一刻看：提的问题后来有了回答，不能反过来说它断得不清楚。
	before := l[:slices.IndexFunc(l, func(e MissionLedgerEntry) bool { return e.Seq == run.ended.Seq })]
	verified := l.lastWatchChange("verified")
	return !before.accounted(run) && (verified == nil || verified.Seq < run.ended.Seq)
}

// needsRecovery 是恢复表左栏：最后这个回合要不要补起一次。
func (l missionLedger) needsRecovery(run *missionRun) bool {
	if run == nil || run.ended == nil || l.accounted(run) || l.unverified(run.ended.HandoffID) {
		return false
	}
	if verified := l.lastWatchChange("verified"); verified != nil && verified.Seq > run.ended.Seq {
		return true // 本人核对过现场，说接着做
	}
	if run.Recovers != "" || run.fetched == nil {
		return false
	}
	switch run.ended.Status {
	case runExit, runTimeout:
		return len(run.records) == 0
	case runAborted, runUnknown:
		return true
	}
	return false
}

type nextRun struct {
	ready    bool
	recovers string
	from, to int64
}

// nextRun 是「该不该起下一个回合」的唯一判断。值守进程只问，不自己定。
func (m *missionTx) nextRun(h *MissionHandoff) nextRun {
	watch := m.record.Watch
	if !h.Open || watch == nil || m.ledger.openRun(h.ID) != nil || watch.State == watchPaused && watch.holdsRuns() || m.ledger.unverified(h.ID) {
		return nextRun{}
	}
	var next nextRun
	for _, e := range m.ledger.news(h.Delivered) {
		if e.Kind == missionKindInstruction || e.Kind == missionKindAnswer && m.ledger.effectiveAnswer(e) {
			next.ready = true
		}
		if next.from == 0 {
			next.from = e.Seq
		}
		next.to = e.Seq
	}
	if next.ready {
		return next
	}
	if last := m.ledger.lastRun(h.ID); m.ledger.needsRecovery(last) {
		return nextRun{ready: true, recovers: last.ID, from: last.started.FromSeq, to: last.started.ToSeq}
	}
	return nextRun{}
}

func (l missionLedger) effectiveAnswer(e *MissionLedgerEntry) bool {
	c := l.condition(e.Ref)
	return c != nil && c.answer != nil && c.answer.Seq == e.Seq
}

func (e *Engine) leaseSeconds() int {
	if n, err := strconv.Atoi(os.Getenv("CC_STAND_C0_LEASE_SECONDS")); err == nil && n > 0 {
		return n
	}
	return missionLeaseSeconds
}

// acquireLease 是值守进程起来的第一步。取得时，上一个没人上报的回合由 bridge 补记结束。
func (m *missionTx) acquireLease(h *MissionHandoff, req HandoffRequest, seconds int) (*HandoffResponse, error) {
	if req.Holder == "" {
		return nil, errors.New("holder_required")
	}
	watch := m.record.Watch
	switch {
	case !h.Open:
		return stopped(h, "fenced"), nil
	case watch == nil:
		return refused("watch_off"), nil
	case watch.State == watchPaused && watch.endsProcess():
		response := refused("watch_paused")
		response.Message = watchPauseText(watch.PauseReason)
		return response, nil
	case h.Lease.alive(m.now) && h.Lease.Holder != req.Holder:
		return refused("watcher_active"), nil
	}
	same := h.Lease != nil && h.Lease.Holder == req.Holder
	if !same {
		if h.ClaimedAt.IsZero() {
			if req.Code == "" {
				return refused("code_required"), nil
			}
			response, dir := m.checkCode(h, req.Code, req.Dir)
			if response != nil {
				return response, nil
			}
			if err := m.markClaimed(h, dir, req); err != nil {
				return nil, err
			}
		} else if req.Code != "" {
			return refused("code_used"), nil
		} else if dir, err := realDir(req.Dir); err != nil || !dirWithin(h.Grant.Dir, dir) {
			return refused("outside_grant"), nil
		}
		h.Lease = &MissionLease{ID: randomMissionID("lease_"), Holder: req.Holder, AcquiredAt: m.now.UTC()}
		if run := m.ledger.openRun(h.ID); run != nil {
			outcome := runUnknown
			if run.Origin == runOriginAttended && m.ledger.accounted(run) {
				outcome = runSuperseded
			}
			if err := m.endRun(h, run, runEnd{outcome: outcome}); err != nil {
				return nil, err
			}
		}
	}
	h.Lease.ExpiresAt, h.dirty = m.now.Add(time.Duration(seconds)*time.Second).UTC(), true
	return &HandoffResponse{Status: "accepted", Lease: h.Lease.ID, LeaseSeconds: seconds, Prompt: handoffRunPrompt(h.ID)}, nil
}

// handoffRunPrompt 是值守进程交给每个回合的固定的话。标题、群名、原文都不在里面，也不在命令行参数里。
func handoffRunPrompt(handoffID string) string {
	return `你在继续一件已经交接给你的工作。这是一个新的回合，你没有之前的上下文。
先运行下面最后一行的命令，读完整的交接包，以它为准。
用 cc-stand handoff report 存检查点和进度，用 cc-stand handoff ask 提问，做完用 cc-stand handoff done 交结果。
提问之后直接结束这一回合；有了回答会另起新的回合。命令返回 stop 时立刻停下，不再改动任何文件。
cc-stand handoff show --handoff ` + handoffID + "\n"
}

// leaseStop 说明值守进程为什么该停：交接结束、值守关了、租约被别人取走。
func (m *missionTx) leaseStop(h *MissionHandoff, lease string) *HandoffResponse {
	stop := func(reason, message string) *HandoffResponse {
		return &HandoffResponse{Status: "accepted", Control: "stop", Reason: reason, Message: message}
	}
	watch := m.record.Watch
	switch {
	case !h.Open:
		return stop(h.EndReason, handoffStopMessage)
	case h.Lease == nil || h.Lease.ID != lease:
		return stop("lease_lost", "租约已经被另一个值守进程取走")
	case watch == nil:
		return stop("watch_off", "这件事的值守关了")
	case watch.State == watchPaused && watch.endsProcess():
		return stop(watch.PauseReason, watchPauseText(watch.PauseReason))
	}
	return nil
}

// renewLease 是值守进程的长轮询：续租，听停止指示，没有回合在跑时还等「该起了」。不带正文，也不算送达。
func (e *Engine) renewLease(ctx context.Context, missionID, handoffID string, req HandoffRequest) (*HandoffResponse, error) {
	ttl := time.Duration(e.leaseSeconds()) * time.Second
	timeout := min(max(time.Duration(req.TimeoutMS)*time.Millisecond, 0), ttl/3)
	deadline := time.Now().Add(timeout)
	renewed := false
	for {
		changed := e.missionChanged.wait()
		var response *HandoffResponse
		err := e.missionPeek(ctx, missionID, func(m *missionTx) (bool, error) {
			h := m.handoff(handoffID)
			write := false
			if response = m.leaseStop(h, req.Lease); response == nil && req.RunID == "" {
				if m.ledger.openRun(h.ID) == nil && m.ledger.unverified(h.ID) { // 不是值守起的回合也会留下悬空的动作
					write = m.record.Watch.PauseReason != watchPauseRunUnknown
					if err := m.pauseWatch(watchPauseRunUnknown); err != nil {
						return false, err
					}
				}
				if next := m.nextRun(h); next.ready {
					response = &HandoffResponse{Status: "accepted", Run: true, Recovers: next.recovers}
				}
			}
			if response != nil {
				response.HandoffID, response.CurrentSequence = h.ID, m.ledger.seq()
				if response.Control == "stop" {
					return false, nil
				}
			}
			if renewed {
				return write, nil
			}
			renewed = true
			h.Lease.ExpiresAt, h.dirty = m.now.Add(ttl).UTC(), true
			return true, nil
		})
		if err != nil || response != nil {
			return response, err
		}
		if !sleepUntilChanged(ctx, changed, deadline) {
			return &HandoffResponse{Status: "timeout", HandoffID: handoffID}, nil
		}
	}
}

func (m *missionTx) startRun(h *MissionHandoff, req HandoffRequest) (*HandoffResponse, error) {
	if req.Event == "" {
		return nil, errors.New("event_required")
	}
	if stop := m.leaseStop(h, req.Lease); stop != nil {
		return stop, nil
	}
	if old := m.ledger.handoffEvent(h.ID, "start:"+req.Event); old != nil {
		return &HandoffResponse{Status: "duplicate", RunID: old.RunID, Recovers: old.Recovers}, nil
	}
	next := m.nextRun(h)
	if !next.ready {
		return refused("nothing_to_run"), nil
	}
	run := randomMissionID("run_")
	_, err := m.appendTo(h.ID, missionKindRunStarted, "start:"+req.Event, MissionLedgerData{
		By: missionByBridge, RunID: run, Origin: runOriginWatch, LeaseID: req.Lease, Recovers: next.recovers, FromSeq: next.from, ToSeq: next.to,
	})
	return &HandoffResponse{Status: "accepted", RunID: run, Recovers: next.recovers}, err
}

// reportRunEnd：交接已经结束也照收，好让回合记录有头有尾。
func (m *missionTx) reportRunEnd(h *MissionHandoff, req HandoffRequest) (*HandoffResponse, error) {
	if req.Outcome != runExit && req.Outcome != runTimeout && req.Outcome != runAborted {
		return nil, errors.New("invalid run outcome")
	}
	run := m.ledger.run(h.ID, req.RunID)
	if run == nil || run.LeaseID != req.Lease {
		return runClosed(), nil
	}
	response := &HandoffResponse{Status: "duplicate"}
	if run.ended == nil {
		response.Status = "accepted"
		if err := m.endRun(h, run, runEnd{outcome: req.Outcome, exitCode: req.ExitCode, durationMS: req.DurationMS, by: missionByExecutor}); err != nil {
			return nil, err
		}
	}
	if stop := m.leaseStop(h, req.Lease); stop != nil {
		response.Control, response.Reason, response.Message = stop.Control, stop.Reason, stop.Message
	}
	return response, nil
}

// releaseLease 让值守进程正常退出之后，下一个不用等租约过期。
func (m *missionTx) releaseLease(h *MissionHandoff, req HandoffRequest) (*HandoffResponse, error) {
	if h.Lease != nil && h.Lease.ID == req.Lease && h.Lease.alive(m.now) {
		h.Lease.ExpiresAt, h.dirty = m.now.UTC(), true
	}
	return &HandoffResponse{Status: "accepted"}, nil
}

// missionSignal 在每次提交之后叫醒长轮询。漏掉一次也不要紧，长轮询每两秒自己看一眼。
type missionSignal struct {
	mu sync.Mutex
	ch chan struct{}
}

func (s *missionSignal) wait() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch == nil {
		s.ch = make(chan struct{})
	}
	return s.ch
}

func (s *missionSignal) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch != nil {
		close(s.ch)
		s.ch = nil
	}
}

func sleepUntilChanged(ctx context.Context, changed <-chan struct{}, deadline time.Time) bool {
	left := time.Until(deadline)
	if left <= 0 {
		return false
	}
	timer := time.NewTimer(min(left, missionPollInterval))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-changed:
	case <-timer.C:
	}
	return true
}
