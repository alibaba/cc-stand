// Package handoffwatch 是前台值守进程的循环：取得租约，等 bridge 说该起了，起一个新进程做一个回合，
// 把开始和结束报回去。该不该起、起几次、停不停，全部由 bridge 说了算；这里不判断，也不看回合的输出。
//
// 本包不依赖 bridge：它在另一个进程里跑，两边只靠请求和响应的字段对上。
package handoffwatch

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/internal/procgroup"
)

const (
	DefaultRunTimeout  = 60 * time.Minute
	DefaultMinInterval = time.Minute
	defaultGrace       = 5 * time.Second
	defaultConnect     = 15 * time.Second

	renewWait     = 25 * time.Second // bridge 还会按租约长短收窄
	retryInterval = time.Second
	finalReport   = 3 * time.Second // 要退出时，最后一次上报最多等多久

	OutcomeExit    = "exit"
	OutcomeTimeout = "timeout"
	OutcomeAborted = "aborted"

	exitNotStarted = 127 // 子进程没起来，同 shell 的「命令不存在」
)

// ErrUnavailable：cc-stand 没在运行，或者正在重启。值守进程会一直重连。
var ErrUnavailable = errors.New("cc-stand 没有响应")

// Repo 是启动目录所在仓库的状态，字段与 bridge 的一致。
type Repo struct {
	Root   string   `json:"root"`
	Branch string   `json:"branch,omitempty"`
	Head   string   `json:"head,omitempty"`
	Status []string `json:"status,omitempty"`
	More   int      `json:"more,omitempty"`
}

type Request struct {
	Handoff    string `json:"handoff,omitempty"`
	Code       string `json:"code,omitempty"`
	Event      string `json:"event,omitempty"`
	RunID      string `json:"run_id,omitempty"`
	TimeoutMS  int64  `json:"timeout_ms,omitempty"`
	Dir        string `json:"dir,omitempty"`
	Repos      []Repo `json:"repos,omitempty"`
	Lease      string `json:"lease,omitempty"`
	Holder     string `json:"holder,omitempty"`
	Outcome    string `json:"outcome,omitempty"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
}

type Response struct {
	Status       string `json:"status"`
	Reason       string `json:"reason"`
	Control      string `json:"control"`
	HandoffID    string `json:"handoff_id"`
	RunID        string `json:"run_id"`
	Message      string `json:"message"`
	Lease        string `json:"lease"`
	LeaseSeconds int    `json:"lease_seconds"`
	Run          bool   `json:"run"`
	Recovers     string `json:"recovers"`
	Prompt       string `json:"prompt"`
}

type Bridge interface {
	// Call 连不上时返回包着 ErrUnavailable 的错误；别的错误值守进程不重试。
	Call(ctx context.Context, op string, req Request) (*Response, error)
}

// Stopped 是值守进程自己停下的原因。
type Stopped struct {
	Reason  string
	Message string
}

func (s *Stopped) Error() string {
	text := reasonText[s.Reason]
	if text == "" {
		text = strings.TrimSpace(s.Message)
	}
	if text == "" {
		text = "cc-stand 让值守进程停下"
	}
	return fmt.Sprintf("%s（%s）", text, s.Reason)
}

// Failed：不是交接正常结束，要本人处理。CLI 用它决定退出码。
func (s *Stopped) Failed() bool {
	switch s.Reason {
	case "watcher_active", "code_required", "code_used", "code_invalid", "code_expired", "outside_grant",
		"watch_off", "watch_paused", "lease_lost", "empty_runs", "refused":
		return true
	}
	return false
}

var reasonText = map[string]string{
	"watcher_active": "这次交接已经有一个值守进程在跑",
	"code_required":  "第一次要带接手码：cc-stand handoff watch <接手码> -- <命令>",
	"code_used":      "接手码已经用过了，改用 --handoff <交接 ID>",
	"code_invalid":   "接手码不对，请到事项详情里重新取",
	"code_expired":   "接手码过期了，请到事项详情里重新取",
	"outside_grant":  "当前目录不在这次交接的授权目录里",
	"watch_off":      "这件事的值守关着，请到事项详情里打开之后再起",
	"fenced":         "这次交接已经结束",
}

type Watcher struct {
	Bridge  Bridge
	Handoff string // 与 Code 二选一
	Code    string
	Holder  string // 一个值守进程一个；空着就生成
	Dir     string
	Repos   []Repo

	Command []string // 参数数组，不经过 shell，不替换占位符，也不上报
	Env     func(handoffID, runID string) []string

	RunTimeout  time.Duration
	MinInterval time.Duration
	Grace       time.Duration
	Connect     time.Duration // 刚起来就连不上 cc-stand，最多等多久

	Stdout, Stderr *os.File
	Log            io.Writer // 值守进程自己的话

	lease  string
	prompt string
}

// Run 一直跑到被 bridge 停下（返回 *Stopped）、ctx 取消（返回 nil）或者碰到不能重试的错误。
func (w *Watcher) Run(ctx context.Context) error {
	if len(w.Command) == 0 {
		return errors.New("handoffwatch: command is required")
	}
	if w.Holder == "" {
		w.Holder = "watch_" + randomID()
	}
	if w.Grace <= 0 {
		w.Grace = defaultGrace
	}
	if w.Connect <= 0 {
		w.Connect = defaultConnect
	}
	// cc-stand 可能正好在重启。同一个 Holder 重试拿到的是同一份租约，接手码也不会白用掉；
	// 一直连不上就退出，让本人先把它起来。
	connectCtx, cancel := context.WithTimeout(ctx, w.Connect)
	response, err := w.call(connectCtx, "lease", Request{Code: w.Code, Holder: w.Holder, Dir: w.Dir, Repos: w.Repos})
	cancel()
	if err != nil {
		return ignoreCanceled(ctx, err)
	}
	if response.Lease == "" {
		return &Stopped{Reason: firstNonEmpty(response.Reason, response.Status), Message: response.Message}
	}
	w.Handoff, w.lease, w.prompt = response.HandoffID, response.Lease, response.Prompt
	w.logf("值守已经开始，交接 %s。按 Ctrl-C 停止", w.Handoff)
	defer w.release(ctx)
	for {
		stop, err := w.waitForRun(ctx)
		if stop != nil {
			return stop
		}
		if err != nil {
			return ignoreCanceled(ctx, err)
		}
		runID, stop, err := w.startRun(ctx)
		switch {
		case stop != nil:
			return stop
		case err != nil:
			return ignoreCanceled(ctx, err)
		case runID == "":
			if !sleep(ctx, retryInterval) {
				return nil
			}
			continue
		}
		if stop := w.run(ctx, runID); stop != nil {
			return stop
		}
		if ctx.Err() != nil {
			return nil
		}
		if stop, err := w.rest(ctx, runID); stop != nil {
			return stop
		} else if err != nil {
			return ignoreCanceled(ctx, err)
		}
	}
}

func (w *Watcher) waitForRun(ctx context.Context) (*Stopped, error) {
	for {
		response, err := w.call(ctx, "renew", Request{TimeoutMS: renewWait.Milliseconds()})
		if err != nil {
			return nil, err
		}
		if stop := stopped(response); stop != nil {
			return stop, nil
		}
		if response.Run {
			return nil, nil
		}
	}
}

// startRun 在起子进程之前先让 bridge 记下「开始」。连不上就用同一个事件 ID 重试，不会多记一个回合。
func (w *Watcher) startRun(ctx context.Context) (string, *Stopped, error) {
	response, err := w.call(ctx, "run-start", Request{Event: "run_" + randomID()})
	if err != nil {
		return "", nil, err
	}
	if stop := stopped(response); stop != nil {
		return "", stop, nil
	}
	return response.RunID, nil, nil
}

// run 起一个新进程做一个回合。回合进行中照常续租、听停止指示。
func (w *Watcher) run(ctx context.Context, runID string) *Stopped {
	w.logf("起一个新回合 %s", runID)
	started := time.Now()
	end := Request{RunID: runID, Outcome: OutcomeExit}
	stop, code := w.runCommand(ctx, runID, &end)
	end.ExitCode, end.DurationMS = &code, time.Since(started).Milliseconds()
	w.logf("回合结束：%s，退出码 %d，用时 %s", outcomeText[end.Outcome], code, time.Since(started).Round(time.Second))
	reportCtx := ctx
	if stop != nil || ctx.Err() != nil {
		// 要退出了：尽力报一次。报不上也没关系，下次取得租约时 bridge 会补记。
		var cancel context.CancelFunc
		reportCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), finalReport)
		defer cancel()
	}
	response, err := w.call(reportCtx, "run-end", end)
	if err != nil {
		w.logf("回合结束没有报上去：%v", err)
		return stop
	}
	if stop == nil {
		stop = stopped(response)
	}
	return stop
}

var outcomeText = map[string]string{OutcomeExit: "自己退出", OutcomeTimeout: "超过时限，已结束", OutcomeAborted: "被停止"}

func (w *Watcher) runCommand(ctx context.Context, runID string, end *Request) (*Stopped, int) {
	cmd := exec.Command(w.Command[0], w.Command[1:]...) //nolint:gosec // 本人在自己终端里写下的命令
	cmd.Dir, cmd.Stdin = w.Dir, strings.NewReader(w.prompt)
	cmd.Stdout, cmd.Stderr = w.Stdout, w.Stderr
	if w.Env != nil {
		cmd.Env = w.Env(w.Handoff, runID)
	}
	procgroup.Prepare(cmd)
	if err := cmd.Start(); err != nil {
		w.logf("命令起不来：%v", err)
		return nil, exitNotStarted
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	listenCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stops := make(chan *Stopped, 1)
	go func() {
		if stop := w.listen(listenCtx, runID); stop != nil {
			stops <- stop
		}
	}()
	var limit <-chan time.Time
	if w.RunTimeout > 0 {
		timer := time.NewTimer(w.RunTimeout)
		defer timer.Stop()
		limit = timer.C
	}
	var stop *Stopped
	select {
	case <-done:
		return nil, cmd.ProcessState.ExitCode()
	case stop = <-stops:
		end.Outcome = OutcomeAborted
	case <-limit:
		end.Outcome = OutcomeTimeout
	case <-ctx.Done():
		end.Outcome = OutcomeAborted
	}
	w.terminate(cmd, done)
	return stop, cmd.ProcessState.ExitCode()
}

// terminate 先请整个进程组退出，等一小会儿，再强行结束还留在组里的。只结束自己起的这一组。
func (w *Watcher) terminate(cmd *exec.Cmd, done <-chan struct{}) {
	_ = procgroup.Terminate(cmd)
	timer := time.NewTimer(w.Grace)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
	_ = procgroup.ForceKill(cmd)
	<-done
}

// listen 在回合进行中续租，直到 bridge 说停或者回合结束。连不上不影响正在跑的回合。
func (w *Watcher) listen(ctx context.Context, runID string) *Stopped {
	for ctx.Err() == nil {
		response, err := w.call(ctx, "renew", Request{RunID: runID, TimeoutMS: renewWait.Milliseconds()})
		if err != nil {
			if ctx.Err() == nil {
				w.logf("续租失败：%v", err)
				sleep(ctx, retryInterval)
			}
			continue
		}
		if stop := stopped(response); stop != nil {
			return stop
		}
	}
	return nil
}

// rest 隔够两个回合之间的最短间隔，其间照常续租、听停止指示。
func (w *Watcher) rest(ctx context.Context, runID string) (*Stopped, error) {
	until := time.Now().Add(w.MinInterval)
	for {
		left := time.Until(until)
		if left <= 0 {
			return nil, nil
		}
		response, err := w.call(ctx, "renew", Request{RunID: runID, TimeoutMS: min(left, renewWait).Milliseconds()})
		if err != nil {
			return nil, err
		}
		if stop := stopped(response); stop != nil {
			return stop, nil
		}
	}
}

func (w *Watcher) release(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalReport)
	defer cancel()
	_, _ = w.Bridge.Call(ctx, "lease-release", Request{Handoff: w.Handoff, Lease: w.lease})
}

// call 带上交接和租约，连不上就一直重试；同一次调用用同一个事件 ID。
func (w *Watcher) call(ctx context.Context, op string, req Request) (*Response, error) {
	req.Handoff, req.Lease = w.Handoff, w.lease
	told := false
	for {
		response, err := w.Bridge.Call(ctx, op, req)
		if err == nil {
			if told {
				w.logf("重新连上了 cc-stand")
			}
			return response, nil
		}
		if !errors.Is(err, ErrUnavailable) || ctx.Err() != nil {
			return nil, err
		}
		if !told {
			told = true
			w.logf("连不上 cc-stand，每秒重试一次")
		}
		if !sleep(ctx, retryInterval) {
			return nil, err
		}
	}
}

func (w *Watcher) logf(format string, args ...any) {
	if w.Log != nil {
		_, _ = fmt.Fprintf(w.Log, "[值守] "+format+"\n", args...)
	}
}

func stopped(response *Response) *Stopped {
	if response.Control != "stop" && response.Status != "fenced" {
		return nil
	}
	return &Stopped{Reason: firstNonEmpty(response.Reason, response.Status), Message: response.Message}
}

func ignoreCanceled(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func randomID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
