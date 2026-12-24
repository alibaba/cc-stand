package bridge

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// 交接：把一件事已授权的工作交给本人自己启动的执行体。见 docs/mission-continuity-prototype.md。
const (
	handoffCodeTTL             = 10 * time.Minute
	handoffCodeMaxRejects      = 5
	handoffMaxOpenQuestions    = 3
	handoffMaxQuestionsPerHour = 6
	handoffProgressInterval    = time.Minute
	handoffTextMaxRunes        = 8000
	handoffStatusLines         = 200
	handoffStaleAfter          = 30 * time.Minute // 执行体这么久没有调用，且不在等，就说「很久没有动静」
)

// 交接结束的原因。
const (
	handoffDone      = "done"
	handoffCancelled = "cancelled"
	handoffReplaced  = "replaced"
	handoffRevoked   = "revoked"
	handoffReleased  = "released"
	handoffLost      = "lost"
)

const (
	effectiveByOwner     = "owner"
	effectiveByCCSetting = "cc_setting"
)

type MissionHandoff struct {
	ID            string          `json:"id"`
	MissionID     string          `json:"mission_id"`
	Ordinal       int             `json:"ordinal"`
	Open          bool            `json:"open"`
	Grant         MissionGrantPin `json:"grant"`
	CreatedAt     time.Time       `json:"created_at"`
	CodeExpiresAt time.Time       `json:"code_expires_at,omitzero"`
	CodeRejects   int             `json:"code_rejects,omitempty"`
	ClaimedAt     time.Time       `json:"claimed_at,omitzero"`
	ClaimedDir    string          `json:"claimed_dir,omitempty"`
	Delivered     int64           `json:"delivered,omitempty"` // 送达序号：执行体已经读到台账的第几条
	LastCallAt    time.Time       `json:"last_call_at,omitzero"`
	WaitingUntil  time.Time       `json:"waiting_until,omitzero"`
	Lease         *MissionLease   `json:"lease,omitempty"`
	EndedAt       time.Time       `json:"ended_at,omitzero"`
	EndReason     string          `json:"end_reason,omitempty"`

	codeDigest string
	dirty      bool
}

// MissionGrantPin 是交接时冻结的授权。之后授权的目录、级别、状态变了，这次交接就结束。
type MissionGrantPin struct {
	ID         string `json:"id"`
	Generation int64  `json:"generation"`
	Dir        string `json:"dir"`
	Access     string `json:"access"`
}

// MissionRepoState 是执行体一侧的 CLI 取到的仓库现状；bridge 不打开这个目录。
type MissionRepoState struct {
	Root   string   `json:"root"`
	Branch string   `json:"branch,omitempty"`
	Head   string   `json:"head,omitempty"`
	Status []string `json:"status,omitempty"`
	More   int      `json:"more,omitempty"`
}

// HandoffRequest 是执行体和值守进程的请求。它们没有轮次身份，只凭接手码、交接 ID 或租约标识说明自己。
type HandoffRequest struct {
	Handoff    string             `json:"handoff,omitempty"`
	Code       string             `json:"code,omitempty"`
	Event      string             `json:"event,omitempty"`
	Kind       string             `json:"kind,omitempty"`
	Text       string             `json:"text,omitempty"`
	Effect     string             `json:"effect,omitempty"`
	RunID      string             `json:"run_id,omitempty"`
	After      *int64             `json:"after,omitempty"`
	TimeoutMS  int64              `json:"timeout_ms,omitempty"`
	Dir        string             `json:"dir,omitempty"`
	Repos      []MissionRepoState `json:"repos,omitempty"`
	Lease      string             `json:"lease,omitempty"`
	Holder     string             `json:"holder,omitempty"`
	Outcome    string             `json:"outcome,omitempty"`
	ExitCode   *int               `json:"exit_code,omitempty"`
	DurationMS int64              `json:"duration_ms,omitempty"`
}

// HandoffResponse：Status 说这次调用怎么样了，Control 说接下来该不该停。
type HandoffResponse struct {
	Status          string       `json:"status"`
	Reason          string       `json:"reason,omitempty"`
	Control         string       `json:"control,omitempty"` // 空、reload、stop
	CurrentSequence int64        `json:"current_sequence"`
	HandoffID       string       `json:"handoff_id,omitempty"`
	RunID           string       `json:"run_id,omitempty"`
	Message         string       `json:"message,omitempty"`
	Pack            *HandoffPack `json:"pack,omitempty"`

	// 以下只给值守进程。
	Lease         string `json:"lease,omitempty"`
	LeaseSeconds  int    `json:"lease_seconds,omitempty"`
	Run           bool   `json:"run,omitempty"` // 有该起的回合
	Recovers      string `json:"recovers,omitempty"`
	Prompt        string `json:"prompt,omitempty"`
	RetryAfterSec int    `json:"retry_after_seconds,omitempty"`
}

const (
	handoffStopMessage      = "这次交接已经结束，请停止手上的工作，不要再改动任何文件。"
	handoffRunClosedMessage = "这个回合已经结束，它的上报不再接收。请立即停止，不要再改动任何文件。"
)

func readMissionHandoffs(ctx context.Context, q missionQuerier, missionID string) ([]*MissionHandoff, error) {
	rows, err := q.QueryContext(ctx, "SELECT code_digest,data FROM mission_handoffs WHERE mission_id=? ORDER BY ordinal", missionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*MissionHandoff
	for rows.Next() {
		h := &MissionHandoff{}
		var data string
		if err := rows.Scan(&h.codeDigest, &data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(data), h); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func writeMissionHandoff(ctx context.Context, tx *sql.Tx, h *MissionHandoff) error {
	if !h.dirty {
		return nil
	}
	data, err := json.Marshal(h)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO mission_handoffs(handoff_id,mission_id,ordinal,open,code_digest,data) VALUES(?,?,?,?,?,?)
 ON CONFLICT(handoff_id) DO UPDATE SET open=excluded.open,code_digest=excluded.code_digest,data=excluded.data`,
		h.ID, h.MissionID, h.Ordinal, h.Open, h.codeDigest, string(data))
	return err
}

// findHandoff 按接手码或交接 ID 找到它属于哪件事。
func (s *Store) findHandoff(ctx context.Context, req HandoffRequest) (missionID, handoffID string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return "", "", ErrStoreClosed
	}
	query, key := "SELECT mission_id,handoff_id FROM mission_handoffs WHERE handoff_id=?", req.Handoff
	if req.Code != "" {
		query, key = "SELECT mission_id,handoff_id FROM mission_handoffs WHERE code_digest=?", handoffCodeDigest(req.Code)
	}
	err = s.db.db.QueryRowContext(ctx, query, key).Scan(&missionID, &handoffID)
	if errors.Is(err, sql.ErrNoRows) {
		err = errors.New("handoff_not_found")
		if req.Code != "" {
			err = errors.New("code_invalid")
		}
	}
	return missionID, handoffID, err
}

func handoffCodeDigest(code string) string {
	return missionDigest("handoff-code", strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), "-", "")))
}

func (l missionLedger) openHandoffID() string {
	open := ""
	for i := range l {
		switch {
		case l[i].Kind == missionKindHandoffSubmitted:
			open = l[i].HandoffID
		case l[i].Kind == missionKindHandoffClosed && l[i].HandoffID == open:
			open = ""
		}
	}
	return open
}

func openHandoff(handoffs []*MissionHandoff) *MissionHandoff {
	for _, h := range handoffs {
		if h.Open {
			return h
		}
	}
	return nil
}

func (m *missionTx) handoff(id string) *MissionHandoff {
	for _, h := range m.handoffs {
		if h.ID == id {
			return h
		}
	}
	return nil
}

func (l missionLedger) seq() int64 {
	if last := l.last(); last != nil {
		return last.Seq
	}
	return 0
}

// news 是执行体在 after 之后还没读到的内容：说明、回答、撤回和事项状态的变化。它自己写的不算。
func (l missionLedger) news(after int64) []*MissionLedgerEntry {
	var out []*MissionLedgerEntry
	for i := range l {
		if l[i].Seq <= after || l[i].By == missionByExecutor {
			continue
		}
		switch l[i].Kind {
		case missionKindInstruction, missionKindAnswer, missionKindAnswerRetracted, missionKindStateChanged:
			out = append(out, &l[i])
		}
	}
	return out
}

func (l missionLedger) instructions() []*MissionLedgerEntry {
	var out []*MissionLedgerEntry
	for i := range l {
		if l[i].Kind == missionKindInstruction {
			out = append(out, &l[i])
		}
	}
	return out
}

// pendingInstructions 是还在等本人确认的说明。
func (l missionLedger) pendingInstructions() []*MissionLedgerEntry {
	var out []*MissionLedgerEntry
	for i := range l {
		if l[i].Kind == missionKindPending && l[i].Purpose == missionPurposeInstruction && !l.settled(l[i].Seq) {
			out = append(out, &l[i])
		}
	}
	return out
}

func (l missionLedger) settled(seq int64) bool {
	return slices.ContainsFunc(l, func(e MissionLedgerEntry) bool {
		return e.Kind == missionKindInstruction && e.Adopted == seq || e.Kind == missionKindDismissed && e.Ref == seq
	})
}

// awaitingReview 返回等本人验收的那份结果：在它之后没有新说明、没有新提问，事项也没有结束重开过。
func (l missionLedger) awaitingReview() *MissionLedgerEntry {
	var result *MissionLedgerEntry
	for i := range l {
		switch e := &l[i]; e.Kind {
		case missionKindResult:
			result = e
		case missionKindInstruction, missionKindStateChanged:
			result = nil
		case missionKindQuestion:
			if e.By == missionByExecutor {
				result = nil
			}
		}
	}
	return result
}

// missionCommand 在一次提交里先查交接还成不成立，再做这次的改动。调用方不能持有配置锁。
func (e *Engine) missionCommand(ctx context.Context, turn missionTurn, missionID string, fn func(*missionTx) error) error {
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	_, err := e.mutateMissionLocked(ctx, turn, missionID, fn)
	return err
}

// mutateMissionLocked：调用方持有配置读锁。提交之后派发这次写下的事件、通知值守暂停，另起一个
// goroutine 做，因为开轮次还要拿同一把锁。
func (e *Engine) mutateMissionLocked(ctx context.Context, turn missionTurn, missionID string, fn func(*missionTx) error) (*MissionRecord, error) {
	var done *missionTx
	record, _, err := e.store.mutateMission(ctx, turn, missionID, func(m *missionTx) error {
		sub, ok := e.subscriptionWithConfigLockHeld(m.record.OriginSubscriptionID)
		m.rebound = !ok || m.record.Endpoints[m.record.OriginSubscriptionID] != missionEndpointRef(sub)
		m.noSend = ok && !sub.IsEnabled()
		if err := m.reconcile(); err != nil {
			return err
		}
		done = m
		return fn(m)
	})
	if err != nil || done == nil || !done.dirty() {
		return record, err
	}
	e.missionChanged.notify()
	raised, paused, title, subID := done.raised, done.paused, record.Goal, record.OriginSubscriptionID
	if len(raised) != 0 || paused != "" {
		go func() {
			for _, id := range raised {
				e.dispatchMissionEvent(id)
			}
			if paused != "" {
				e.notifyBrowser(subID, "failed", "值守已暂停", title+"："+watchPauseText(paused), "mission-watch-"+missionID)
			}
		}()
	}
	return record, nil
}

// reconcile 结束已经不成立的交接：授权没了或变了、来源 CC 没了或改派、对话改绑。
func (m *missionTx) reconcile() error {
	h := openHandoff(m.handoffs)
	if h == nil {
		return nil
	}
	grant, refused, err := m.grant()
	if err != nil {
		return err
	}
	if refused != "" || grant.ID != h.Grant.ID || grant.Generation != h.Grant.Generation {
		return m.closeHandoff(h, handoffRevoked, "")
	}
	return m.checkOutbound()
}

func (m *missionTx) createHandoff(grant *ExecutionGrant, by string) (*MissionHandoff, error) {
	h := &MissionHandoff{
		ID: randomMissionID("handoff_"), MissionID: m.record.ID, Ordinal: len(m.handoffs) + 1, Open: true,
		Grant:     MissionGrantPin{ID: grant.ID, Generation: grant.Generation, Dir: grant.Dir, Access: grant.Access},
		CreatedAt: m.now.UTC(), dirty: true,
	}
	m.handoffs = append(m.handoffs, h)
	_, err := m.appendTo(h.ID, missionKindHandoffSubmitted, "submitted", MissionLedgerData{By: by, Dir: grant.Dir})
	return h, err
}

// issueCode 换一个新的接手码，旧的立即作废。明文只在这一次返回里出现，不落库。
func (m *missionTx) issueCode(h *MissionHandoff) string {
	var raw [10]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(err)
	}
	code := base32.StdEncoding.EncodeToString(raw[:])
	h.codeDigest, h.CodeExpiresAt, h.CodeRejects, h.dirty = handoffCodeDigest(code), m.now.Add(handoffCodeTTL).UTC(), 0, true
	return code[:4] + "-" + code[4:8] + "-" + code[8:12] + "-" + code[12:]
}

func (m *missionTx) closeHandoff(h *MissionHandoff, reason, by string) error {
	if h == nil || !h.Open {
		return nil
	}
	if by == "" {
		by = missionByBridge
	}
	h.Open, h.EndedAt, h.EndReason, h.dirty = false, m.now.UTC(), reason, true
	if _, err := m.appendTo(h.ID, missionKindHandoffClosed, "closed", MissionLedgerData{By: by, Reason: reason}); err != nil {
		return err
	}
	// 值守起的回合还活着，等它自己上报；自己接手的没有人会来上报，在这里记完。
	if run := m.ledger.openRun(h.ID); run != nil && run.Origin == runOriginAttended {
		outcome := runUnknown
		if run.result != nil || m.ledger.unanswered(run) {
			outcome = runSuperseded
		}
		if err := m.endRun(h, run, runEnd{outcome: outcome}); err != nil {
			return err
		}
	}
	return m.watchHandoffClosed(reason)
}

// unresolvedEffects 是说了要做、没说做完的不可重复动作。handoffID 为空看整件事。
func (l missionLedger) unresolvedEffects(handoffID string) []*MissionLedgerEntry {
	open, _ := l.effects(handoffID)
	return open
}

// effects 把没说做完的动作分成两份：还没有人核对过的，和本人核对过现场、让执行体接着做的。
func (l missionLedger) effects(handoffID string) (open, verified []*MissionLedgerEntry) {
	for i := range l {
		e := &l[i]
		if handoffID != "" && e.HandoffID != handoffID && e.Kind != missionKindWatchChanged {
			continue
		}
		switch e.Kind {
		case missionKindEffectIntent:
			open = append(open, e)
		case missionKindEffectDone:
			same := func(o *MissionLedgerEntry) bool { return o.Effect == e.Effect }
			open, verified = slices.DeleteFunc(open, same), slices.DeleteFunc(verified, same)
		case missionKindWatchChanged:
			if e.Change == "verified" {
				open, verified = nil, append(verified, open...)
			}
		}
	}
	return open, verified
}

// HandoffCommand 是执行体的六条命令和值守进程的几条。
func (e *Engine) HandoffCommand(ctx context.Context, op string, req HandoffRequest) (*HandoffResponse, error) {
	if op == "claim" || op == "lease" && req.Code != "" {
		if req.Code == "" {
			return nil, errors.New("code_required")
		}
	} else if req.Handoff == "" {
		return nil, errors.New("handoff_required")
	}
	missionID, handoffID, err := e.store.findHandoff(ctx, req)
	if err != nil {
		return nil, err
	}
	switch op {
	case "wait":
		return e.waitHandoff(ctx, missionID, handoffID, req)
	case "renew":
		return e.renewLease(ctx, missionID, handoffID, req)
	}
	var response *HandoffResponse
	err = e.missionCommand(ctx, missionTurn{}, missionID, func(m *missionTx) error {
		h := m.handoff(handoffID)
		var err error
		switch op {
		case "claim":
			response, err = m.claim(h, req)
		case "show":
			response, err = m.show(h, req)
		case "ask":
			response, err = m.ask(h, req)
		case "report":
			response, err = m.report(h, req)
		case "done":
			response, err = m.finish(h, req)
		case "lease":
			response, err = m.acquireLease(h, req, e.leaseSeconds())
		case "run-start":
			response, err = m.startRun(h, req)
		case "run-end":
			response, err = m.reportRunEnd(h, req)
		case "lease-release":
			response, err = m.releaseLease(h, req)
		default:
			err = errors.New("unknown handoff operation")
		}
		if response != nil {
			response.HandoffID, response.CurrentSequence = h.ID, m.ledger.seq()
		}
		return err
	})
	return response, err
}

func stopped(h *MissionHandoff, status string) *HandoffResponse {
	return &HandoffResponse{Status: status, Control: "stop", Reason: h.EndReason, Message: handoffStopMessage}
}

func runClosed() *HandoffResponse {
	return &HandoffResponse{Status: "run_closed", Control: "stop", Reason: "run_closed", Message: handoffRunClosedMessage}
}

func refused(reason string) *HandoffResponse {
	return &HandoffResponse{Status: "refused", Reason: reason}
}

// checkCode 判断接手码还能不能用。目录不对不消耗它，但连着错几次就作废。
func (m *missionTx) checkCode(h *MissionHandoff, code, dir string) (*HandoffResponse, string) {
	switch {
	case !h.Open:
		return stopped(h, "fenced"), ""
	case !h.ClaimedAt.IsZero():
		return refused("code_used"), ""
	case h.codeDigest != handoffCodeDigest(code) || h.CodeRejects >= handoffCodeMaxRejects:
		return refused("code_invalid"), ""
	case m.now.After(h.CodeExpiresAt):
		return refused("code_expired"), ""
	}
	real, err := realDir(dir)
	if err != nil || !dirWithin(h.Grant.Dir, real) {
		h.CodeRejects++
		h.dirty = true
		return refused("outside_grant"), ""
	}
	return nil, real
}

func (m *missionTx) markClaimed(h *MissionHandoff, dir string, req HandoffRequest) error {
	h.ClaimedAt, h.ClaimedDir, h.LastCallAt, h.dirty = m.now.UTC(), dir, m.now.UTC(), true
	_, err := m.appendTo(h.ID, missionKindHandoffClaimed, "claimed:"+req.Event, MissionLedgerData{By: missionByExecutor, Dir: dir, Repos: req.Repos})
	return err
}

func (m *missionTx) claim(h *MissionHandoff, req HandoffRequest) (*HandoffResponse, error) {
	if req.Event != "" && h.Open && m.ledger.handoffEvent(h.ID, "claimed:"+req.Event) != nil {
		return m.deliver(h, "", nil) // 上一次认领记下了、回应没有送到，重试的还是同一次
	}
	response, dir := m.checkCode(h, req.Code, req.Dir)
	if response != nil {
		return response, nil
	}
	if err := m.markClaimed(h, dir, req); err != nil {
		return nil, err
	}
	return m.deliver(h, "", nil)
}

// show 给完整的交接包；带 --after 只给那之后的。
func (m *missionTx) show(h *MissionHandoff, req HandoffRequest) (*HandoffResponse, error) {
	response, run := m.caller(h, req.RunID)
	if response != nil {
		return response, nil
	}
	runID := ""
	if run != nil {
		runID = run.ID
	}
	return m.deliver(h, runID, req.After)
}

// caller 认出是谁在调用：交接还在不在、它说的回合还开不开着。没带回合标识时，恰好有一个没结束的就归它。
func (m *missionTx) caller(h *MissionHandoff, runID string) (*HandoffResponse, *missionRun) {
	if !h.Open {
		return stopped(h, "fenced"), nil
	}
	if h.ClaimedAt.IsZero() {
		return refused("not_claimed"), nil
	}
	h.LastCallAt, h.WaitingUntil, h.dirty = m.now.UTC(), time.Time{}, true
	if runID == "" {
		return nil, m.ledger.openRun(h.ID)
	}
	run := m.ledger.run(h.ID, runID)
	if run == nil || run.ended != nil {
		return runClosed(), nil
	}
	return nil, run
}

// deliver 把内容交给执行体：送达序号前移，回合记「已读取」。没有值守的执行体，每取到一批新内容就算
// 新的一个回合。
func (m *missionTx) deliver(h *MissionHandoff, runID string, after *int64) (*HandoffResponse, error) {
	news := m.ledger.news(h.Delivered)
	run := m.ledger.openRun(h.ID)
	from, to := int64(0), m.ledger.seq()
	if len(news) != 0 {
		from = news[0].Seq
	}
	switch {
	case run != nil && run.Origin != runOriginAttended:
		if run.fetched == nil {
			if _, err := m.appendTo(h.ID, missionKindRunFetched, "fetched:"+run.ID, MissionLedgerData{By: missionByBridge, RunID: run.ID, FromSeq: from, ToSeq: to}); err != nil {
				return nil, err
			}
		}
	case h.Lease.alive(m.now) && run == nil:
		// 值守开着、眼下没有回合：谁来看一眼都行，但不能替下一个回合把内容取走。
		return &HandoffResponse{Status: "accepted", Pack: m.pack(h, nil, after)}, nil
	case len(news) != 0:
		if run != nil {
			if err := m.endRun(h, run, runEnd{outcome: runSuperseded}); err != nil {
				return nil, err
			}
		}
		runID = randomMissionID("run_")
		if _, err := m.appendTo(h.ID, missionKindRunStarted, "started:"+runID, MissionLedgerData{By: missionByBridge, RunID: runID, Origin: runOriginAttended, FromSeq: from, ToSeq: news[len(news)-1].Seq}); err != nil {
			return nil, err
		}
		if _, err := m.appendTo(h.ID, missionKindRunFetched, "fetched:"+runID, MissionLedgerData{By: missionByBridge, RunID: runID, FromSeq: from, ToSeq: to}); err != nil {
			return nil, err
		}
	}
	pack := m.pack(h, m.ledger.openRun(h.ID), after)
	h.Delivered, h.dirty = max(h.Delivered, to), true
	return &HandoffResponse{Status: "accepted", Pack: pack}, nil
}

// replay：同一个事件 ID 只收一次。内容不同是冲突，不覆盖。
func (m *missionTx) replay(h *MissionHandoff, req HandoffRequest, text string) *HandoffResponse {
	old := m.ledger.handoffEvent(h.ID, req.Event)
	if old == nil {
		return nil
	}
	response := &HandoffResponse{Status: "duplicate"}
	if old.bodyDigest != missionDigest(text) {
		response.Status, response.Reason = "conflict", "event_id_reused"
	}
	if !h.Open {
		response.Control, response.Reason = "stop", h.EndReason
	}
	if old.Kind == missionKindLateResult && response.Status == "duplicate" {
		return stopped(h, "fenced") // 只存着，没有收下；重试也不能说成交上了
	}
	return response
}

func handoffText(req HandoffRequest) (string, error) {
	text := strings.TrimSpace(req.Text)
	switch {
	case req.Event == "":
		return "", errors.New("event_required")
	case text == "":
		return "", errors.New("mission text is required")
	case utf8.RuneCountInString(text) > handoffTextMaxRunes:
		return "", errors.New("mission note is too long")
	}
	return text, nil
}

func (m *missionTx) executorData(req HandoffRequest, run *missionRun, text string) MissionLedgerData {
	data := MissionLedgerData{By: missionByExecutor, Text: text, Repos: req.Repos}
	if run != nil {
		data.RunID = run.ID
	}
	return data
}

// ask 提一个问题。执行体手上的内容已经旧了就先不收：那个问题可能刚刚有了答案。
func (m *missionTx) ask(h *MissionHandoff, req HandoffRequest) (*HandoffResponse, error) {
	text, err := handoffText(req)
	if err != nil {
		return nil, err
	}
	if response := m.replay(h, req, text); response != nil {
		return response, nil
	}
	response, run := m.caller(h, req.RunID)
	if response != nil {
		return response, nil
	}
	if len(m.ledger.news(h.Delivered)) != 0 {
		return &HandoffResponse{Status: "stale", Control: "reload"}, nil
	}
	saved, open, recent := false, 0, 0
	for i := range m.ledger {
		e := &m.ledger[i]
		switch {
		case e.HandoffID == h.ID && e.Kind == missionKindCheckpoint:
			saved = true
		case e.HandoffID == h.ID && e.Kind == missionKindQuestion:
			saved = false
		}
		if e.Kind == missionKindQuestion && e.By == missionByExecutor && m.now.Sub(e.CreatedAt) < time.Hour {
			recent++
		}
	}
	if !saved {
		return &HandoffResponse{Status: "checkpoint_required"}, nil
	}
	for _, c := range m.ledger.openConditions() {
		if c.question.By == missionByExecutor {
			open++
		}
	}
	if open >= handoffMaxOpenQuestions || recent >= handoffMaxQuestionsPerHour {
		return &HandoffResponse{Status: "throttled"}, nil
	}
	data := m.executorData(req, run, text)
	data.Expects, data.WaitFor = missionExpectsAnswer, &MissionWaitFor{Who: missionWaitOwner}
	if m.record.Requester != nil {
		data.WaitFor = &MissionWaitFor{Who: missionWaitRequester, MissionPerson: m.record.Requester.MissionPerson}
	}
	return m.accept(h, missionKindQuestion, req.Event, data, true)
}

// accept 落一条执行体的记录；要告诉来源 CC 的，在同一次提交里排进事件收件箱。
func (m *missionTx) accept(h *MissionHandoff, kind, event string, data MissionLedgerData, raise bool) (*HandoffResponse, error) {
	entry, err := m.appendTo(h.ID, kind, event, data)
	if err != nil {
		return nil, err
	}
	if raise {
		if err := m.raise(entry.Seq); err != nil {
			return nil, err
		}
	}
	response := &HandoffResponse{Status: "accepted"}
	if len(m.ledger.news(h.Delivered)) != 0 {
		response.Control = "reload"
	}
	return response, nil
}

func (m *missionTx) report(h *MissionHandoff, req HandoffRequest) (*HandoffResponse, error) {
	kinds := map[string]string{
		"progress": missionKindProgress, "checkpoint": missionKindCheckpoint,
		"effect-intent": missionKindEffectIntent, "effect-done": missionKindEffectDone,
	}
	kind, ok := kinds[req.Kind]
	if !ok {
		return nil, errors.New("invalid report kind")
	}
	text, err := handoffText(req)
	if err != nil {
		return nil, err
	}
	effect := strings.TrimSpace(req.Effect)
	if (kind == missionKindEffectIntent || kind == missionKindEffectDone) && effect == "" {
		return nil, errors.New("effect_required")
	}
	if response := m.replay(h, req, text); response != nil {
		return response, nil
	}
	response, run := m.caller(h, req.RunID)
	if response != nil {
		return response, nil
	}
	data := m.executorData(req, run, text)
	data.Effect = effect
	visible := kind == missionKindProgress
	if visible {
		for i := range m.ledger {
			e := &m.ledger[i]
			if e.HandoffID == h.ID && e.Kind == missionKindProgress && e.Status != "throttled" && m.now.Sub(e.CreatedAt) < handoffProgressInterval {
				visible, data.Status = false, "throttled"
			}
		}
	}
	response, err = m.accept(h, kind, req.Event, data, visible)
	if err == nil && data.Status != "" {
		response.Status = data.Status
	}
	return response, err
}

// finish 交结果。交接不因此结束：发起人还可能有话说，本人也还没验收。
func (m *missionTx) finish(h *MissionHandoff, req HandoffRequest) (*HandoffResponse, error) {
	text, err := handoffText(req)
	if err != nil {
		return nil, err
	}
	if response := m.replay(h, req, text); response != nil {
		return response, nil
	}
	if !h.Open {
		if _, err := m.appendTo(h.ID, missionKindLateResult, req.Event, m.executorData(req, nil, text)); err != nil {
			return nil, err
		}
		return stopped(h, "fenced"), nil
	}
	response, run := m.caller(h, req.RunID)
	if response != nil {
		return response, nil
	}
	if len(m.ledger.news(h.Delivered)) != 0 {
		return &HandoffResponse{Status: "stale", Control: "reload"}, nil
	}
	if result := m.ledger.awaitingReview(); result != nil && !slices.ContainsFunc(m.ledger.news(result.Seq), func(e *MissionLedgerEntry) bool { return e.Kind == missionKindAnswer }) {
		return &HandoffResponse{Status: "finished"}, nil
	}
	response, err = m.accept(h, missionKindResult, req.Event, m.executorData(req, run, text), true)
	if err != nil || run == nil || run.Origin != runOriginAttended {
		return response, err
	}
	return response, m.endRun(h, m.ledger.run(h.ID, run.ID), runEnd{outcome: runSuperseded})
}

// waitHandoff 等到有新内容、交接结束或到时限。返回的就是增量，算送达。
func (e *Engine) waitHandoff(ctx context.Context, missionID, handoffID string, req HandoffRequest) (*HandoffResponse, error) {
	timeout := min(max(time.Duration(req.TimeoutMS)*time.Millisecond, 0), 60*time.Second)
	deadline := time.Now().Add(timeout)
	marked := false
	for {
		changed := e.missionChanged.wait()
		var response *HandoffResponse
		err := e.missionPeek(ctx, missionID, func(m *missionTx) (bool, error) {
			h := m.handoff(handoffID)
			stop, run := m.caller(h, req.RunID)
			if stop != nil {
				response = stop
			} else if len(m.ledger.news(h.Delivered)) != 0 {
				after, runID := h.Delivered, ""
				if run != nil {
					runID = run.ID
				}
				var err error
				if response, err = m.deliver(h, runID, &after); err != nil {
					return false, err
				}
			} else if !marked {
				h.WaitingUntil, marked = m.now.Add(timeout).UTC(), true
			} else {
				return false, nil
			}
			if response != nil {
				response.HandoffID, response.CurrentSequence = h.ID, m.ledger.seq()
			}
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

// missionPeek 是长轮询用的 missionCommand：fn 返回 false 就当作只读，不提交。
func (e *Engine) missionPeek(ctx context.Context, missionID string, fn func(*missionTx) (bool, error)) error {
	err := e.missionCommand(ctx, missionTurn{}, missionID, func(m *missionTx) error {
		reconciled := m.dirty()
		write, err := fn(m)
		if err == nil && !write && !reconciled {
			err = errNothingToWrite
		}
		return err
	})
	if errors.Is(err, errNothingToWrite) {
		return nil
	}
	return err
}

var errNothingToWrite = errors.New("nothing to write")

// handoff submit、写说明、确认说明、重新交接。

// instruct 是本人直接写一份说明，立即生效。
func (c *missionChange) instruct(req MissionRecordRequest) (*MissionCommandResult, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return nil, errors.New("mission text is required")
	}
	if utf8.RuneCountInString(text) > handoffTextMaxRunes {
		return nil, errors.New("mission note is too long")
	}
	return c.takeEffect(MissionLedgerData{By: missionByOwner, Text: text, EffectiveBy: effectiveByOwner}, "")
}

// takeEffect 让一份说明生效，没有没结束的交接就建一次。授权不成立时不生效，返回原因。
func (c *missionChange) takeEffect(data MissionLedgerData, eventID string) (*MissionCommandResult, error) {
	grant, refused, err := c.grant()
	if err != nil {
		return nil, err
	}
	if refused != "" {
		return nil, errors.New(refused)
	}
	entry, err := c.append(missionKindInstruction, eventID, data)
	if err != nil {
		return nil, err
	}
	result := &MissionCommandResult{Seq: entry.Seq, Status: "effective"}
	h := openHandoff(c.handoffs)
	if h == nil {
		if h, err = c.createHandoff(grant, c.by()); err != nil {
			return nil, err
		}
	}
	result.HandoffID = h.ID
	if c.owner && h.ClaimedAt.IsZero() {
		result.Code = c.issueCode(h)
	}
	return result, nil
}

// submit 是 Stand 提一份说明。默认要本人确认；确认之前不建交接，执行体也读不到。
func (c *missionChange) submit(req MissionRecordRequest) (*MissionCommandResult, error) {
	if c.owner {
		return nil, errors.New("use instruct")
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return nil, errors.New("mission text is required")
	}
	if utf8.RuneCountInString(text) > handoffTextMaxRunes {
		return nil, errors.New("mission note is too long")
	}
	grant, refused, err := c.grant()
	if err != nil {
		return nil, err
	}
	if refused != "" {
		return nil, errors.New(refused)
	}
	eventID := c.eventID("submit", text)
	if old := c.ledger.event(eventID); old != nil {
		return c.submitReplay(old), nil
	}
	data := c.data()
	data.Text = text
	triggers := missionTriggerMessages(c.item)
	for _, id := range req.MessageIDs {
		message, err := c.trigger(id)
		if err != nil {
			return nil, err
		}
		data.Basis = append(data.Basis, *missionQuote(message))
	}
	if len(req.MessageIDs) == 0 {
		for _, message := range triggers {
			data.Basis = append(data.Basis, *missionQuote(message))
		}
	}
	reason := c.submitNeedsOwner(grant, triggers)
	if reason == "" {
		if reason, err = c.exchange(&data); err != nil {
			return nil, err
		}
	}
	if reason == "" {
		data.EffectiveBy = effectiveByCCSetting
		return c.takeEffect(data, eventID)
	}
	data.Purpose, data.Reason = missionPurposeInstruction, reason
	entry, err := c.append(missionKindPending, eventID, data)
	if err != nil {
		return nil, err
	}
	return &MissionCommandResult{Seq: entry.Seq, Status: "pending", Reason: reason}, nil
}

func (c *missionChange) submitReplay(old *MissionLedgerEntry) *MissionCommandResult {
	result := &MissionCommandResult{Seq: old.Seq, Status: "effective", Reason: old.Reason}
	if old.Kind == missionKindPending {
		result.Status = "pending"
		if c.ledger.settled(old.Seq) {
			result.Status = "dismissed"
			for _, i := range c.ledger.instructions() {
				if i.Adopted == old.Seq {
					result.Status, result.Seq = "effective", i.Seq
				}
			}
		}
	}
	return result
}

// submitNeedsOwner：哪些情况下 Stand 写的说明一律等本人确认，不看 CC 关没关确认。
func (c *missionChange) submitNeedsOwner(grant *ExecutionGrant, triggers []platformapi.Message) string {
	switch {
	case grant.ConfirmHandoff:
		return "confirm_handoff"
	case grant.ConfirmAgentSent && agentOrUnlabelled(triggers):
		return "agent_sent"
	case c.item.MissionEvent != nil:
		return "mission_event_round"
	case len(triggers) == 0 && len(queuedOwnerInstructions(c.item)) == 0:
		return "not_requester" // 没有触发消息，也不是本人在控制台打的字：别的 Stand 接力过来的、内部消息、定时轮次
	case slices.ContainsFunc(triggers, func(m platformapi.Message) bool { return !c.record.requesterIs(strings.TrimSpace(m.SenderUserID)) }):
		return "not_requester"
	case c.dirBusy(grant.Dir):
		return "dir_busy"
	}
	return ""
}

func agentOrUnlabelled(messages []platformapi.Message) bool {
	return slices.ContainsFunc(messages, func(m platformapi.Message) bool { return m.AgentSent != platformapi.AgentSentNo })
}

// dirBusy：同一个目录上还有别的事项没结束的交接。
func (m *missionTx) dirBusy(dir string) bool {
	rows, err := m.tx.QueryContext(m.ctx, "SELECT data FROM mission_handoffs WHERE open=1 AND mission_id<>?", m.record.ID)
	if err != nil {
		return true
	}
	defer rows.Close()
	for rows.Next() {
		var data string
		other := MissionHandoff{}
		if rows.Scan(&data) != nil || json.Unmarshal([]byte(data), &other) != nil {
			return true
		}
		if dirWithin(dir, other.Grant.Dir) || dirWithin(other.Grant.Dir, dir) {
			return true
		}
	}
	return rows.Err() != nil
}

// adoptInstruction 是本人确认一份待确认的说明；可以顺手改正文。生效时重查授权，不过就留在待确认。
func (c *missionChange) adoptInstruction(pending *MissionLedgerEntry, text string) (*MissionCommandResult, error) {
	if c.ledger.settled(pending.Seq) {
		return nil, errors.New("pending_settled")
	}
	data := MissionLedgerData{By: missionByOwner, Text: pending.Text, Basis: pending.Basis, Adopted: pending.Seq, EffectiveBy: effectiveByOwner, Listening: pending.Listening}
	if text = strings.TrimSpace(text); text != "" {
		data.Text = text
	}
	_, refused, err := c.grant()
	if err != nil {
		return nil, err
	}
	if refused != "" {
		blocked := c.data()
		blocked.Ref, blocked.Reason = pending.Seq, refused
		if _, err := c.append(missionKindBlocked, "", blocked); err != nil {
			return nil, err
		}
		return &MissionCommandResult{Seq: pending.Seq, Status: "pending", Reason: refused}, nil
	}
	return c.takeEffect(data, "")
}

// rehandoff 结束这一次交接、另开一次。新的执行体从完整的交接包开始。
func (c *missionChange) rehandoff() (*MissionCommandResult, error) {
	if len(c.ledger.instructions()) == 0 {
		return nil, errors.New("instruction_required")
	}
	grant, refused, err := c.grant()
	if err != nil {
		return nil, err
	}
	if refused != "" {
		return nil, errors.New(refused)
	}
	if err := c.closeHandoff(openHandoff(c.handoffs), handoffReplaced, missionByOwner); err != nil {
		return nil, err
	}
	h, err := c.createHandoff(grant, missionByOwner)
	if err != nil {
		return nil, err
	}
	return &MissionCommandResult{Seq: c.ledger.seq(), Status: "handed_off", HandoffID: h.ID, Code: c.issueCode(h)}, nil
}

func (c *missionChange) newCode() (*MissionCommandResult, error) {
	h := openHandoff(c.handoffs)
	if h == nil {
		return nil, errors.New("handoff_not_found")
	}
	if !h.ClaimedAt.IsZero() {
		return nil, errors.New("already_claimed")
	}
	return &MissionCommandResult{Status: "code_issued", HandoffID: h.ID, Code: c.issueCode(h)}, nil
}

// release 是本人收回，或者认定执行体丢了。
func (c *missionChange) release(req MissionRecordRequest) (*MissionCommandResult, error) {
	h := openHandoff(c.handoffs)
	if h == nil {
		return nil, errors.New("handoff_not_found")
	}
	reason := handoffReleased
	if req.Reason == handoffLost {
		reason = handoffLost
	}
	return &MissionCommandResult{Status: reason, HandoffID: h.ID}, c.closeHandoff(h, reason, missionByOwner)
}

func seqRef(seq int64) string { return "#" + strconv.FormatInt(seq, 10) }
