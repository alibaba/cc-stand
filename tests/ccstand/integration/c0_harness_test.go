//go:build integration

package integration

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge"
)

const (
	c0Sub        = "sub_c0_export"
	c0OwnerToken = "c0-synthetic-owner-control-token-000000"

	// 原型代码自己读的两个环境变量：事项判断用的时钟偏移、提交日志。
	c0ClockEnv  = "CC_STAND_C0_CLOCK_OFFSET_SECONDS"
	c0CommitEnv = "CC_STAND_C0_COMMIT_LOG"
)

// c0World 是一次运行的全部外界：临时目录、配置、端口、时钟、群里的消息和脚本 Stand。
// 它只连自己起的 server，只杀自己起的 PID。
type c0World struct {
	t       *testing.T
	dir     string
	config  string
	addr    string
	offset  time.Duration
	cmd     *exec.Cmd
	exited  chan struct{}
	output  *bytes.Buffer
	booted  int // 这个进程启动之前，提交日志已经有几行
	msgs    []c0Message
	scripts map[string][]c0Step

	agentSends bool // 接下来的消息由说话人的 Agent 代发

	// 第二段的几样，改了之后要重写配置、重新启动才生效。
	everyMessage bool   // 触发条件覆盖群里的每一条消息，不要求 @
	delegateTo   string // 打开现有的委托执行，执行目录是它
	leaseSeconds int    // 值守租约多长，0 是默认的 90 秒
	sendPolicy   string // 空着是请求批准
	watches      []*c0Watch
	halts        int // 假执行体已经停过几次，见 halted

	crashing bool     // 这一段里 server 可能按安排崩溃，见 act
	crashes  int      // 实际崩溃了几次
	repairs  []string // 崩溃之后本人补做的操作

	crashAfterSend string // 这一轮的消息发出之后、cc-stand 记下结果之前崩溃
}

// c0Crashed 从断掉的那次调用一路退回 act。
type c0Crashed struct{}

// act 跑一段操作。中途 server 按安排崩溃就再启动，把这一段从头来一次，所以每一段都要先看现状、
// 只补没做成的，和一个人重启之后接着用控制台一样。
func (w *c0World) act(fn func()) {
	w.t.Helper()
	if w.survives(fn) {
		return
	}
	w.crashes++
	w.kill()
	sends, ledger := len(w.sends()), w.ledgerRows()
	w.start()
	w.poll()
	time.Sleep(200 * time.Millisecond)
	if lost := c0Missing(ledger, w.ledgerRows()); len(lost) != 0 {
		w.t.Fatalf("重启改动了崩溃前的台账：%v", lost)
	}
	if n := len(w.sends()); n != sends {
		w.t.Fatalf("重启之后没有人动手，却多发了 %d 次", n-sends)
	}
	if !w.survives(fn) {
		w.t.Fatal("只安排了一次崩溃，server 却又退出了")
	}
}

func (w *c0World) survives(fn func()) (ok bool) {
	w.crashing = true
	defer func() {
		w.crashing = false
		if r := recover(); r != nil {
			if _, crashed := r.(c0Crashed); !crashed {
				panic(r)
			}
			ok = false
		}
	}()
	fn()
	return !w.dead()
}

// lost 在 server 没有应答时调用：是安排好的崩溃就退回 act，不是就照常报错。
func (w *c0World) lost() {
	if !w.crashing {
		return
	}
	select {
	case <-w.exited:
		panic(c0Crashed{})
	case <-time.After(2 * time.Second):
	}
}

func newC0World(t *testing.T) *c0World {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("C0 原型用 SIGKILL 做崩溃注入，只在 Unix 上跑")
	}
	dir := t.TempDir()
	w := &c0World{t: t, dir: dir, addr: freeAddr(t), config: filepath.Join(dir, "config.yaml"), scripts: map[string][]c0Step{}}
	if strings.HasSuffix(w.addr, ":8420") {
		t.Fatal("端口撞上了默认实例的 8420")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"dws", "stand", "tripwire", "executor", "worker"} {
		body := fmt.Sprintf("#!/bin/sh\nexport C0_HELPER=%s C0_DIR=%s C0_CLI=%s\n", mode, shellQuote(dir), shellQuote(ccStandBin))
		if mode == "stand" || mode == "executor" || mode == "worker" { // 标记文件先写，等测试程序起来再写就晚了，见 kill
			body += fmt.Sprintf(": >\"$C0_DIR/%s-$$.running\"\n", mode)
		}
		body += fmt.Sprintf("exec %s \"$@\"\n", shellQuote(self))
		if err := os.WriteFile(filepath.Join(dir, mode), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w.writeConfig(filepath.Join(dir, "dws"))
	t.Cleanup(func() {
		w.t = t
		w.stopExecutors()
		w.kill()
		if t.Failed() {
			t.Logf("server output:\n%s", c0ServerTail(w.output.String()))
			steps, _ := os.ReadFile(filepath.Join(dir, "steps.jsonl"))
			t.Logf("stand steps:\n%s", c0Tail(string(steps), 6000))
			execs, _ := os.ReadFile(filepath.Join(dir, "execs.jsonl"))
			t.Logf("executors:\n%s", c0Tail(string(execs), 4000))
			for i, watch := range w.watches {
				t.Logf("watch %d:\n%s", i+1, c0Tail(watch.log(), 3000))
			}
		}
	})
	w.output = &bytes.Buffer{}
	return w
}

// sub 是这个群的订阅。启动时配置里写的 ID 会迁成按账号和来源算出来的那个。
func (w *c0World) sub() string {
	w.t.Helper()
	var subs []struct {
		ID     string `json:"id"`
		Source struct {
			Type string `json:"type"`
		} `json:"source"`
	}
	w.do("GET", "/api/subscriptions", nil, &subs)
	for _, s := range subs {
		if s.Source.Type == "group" {
			return s.ID
		}
	}
	w.t.Fatalf("没有这个群的订阅：%+v", subs)
	return ""
}

func c0Tail(s string, n int) string {
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}

// c0ServerTail 是 server 输出的末尾；它自己崩了的话，先给出为什么崩和崩在哪。
func c0ServerTail(s string) string {
	if at := strings.Index(s, "\ngoroutine "); at >= 0 {
		return c0Tail(s[:at], 2000) + s[at:min(at+8000, len(s))]
	}
	return c0Tail(s, 6000)
}

func (w *c0World) writeConfig(dws string) {
	w.t.Helper()
	policy, keywords, executor := "disabled", `["{me}"]`, "bin: "+yamlQuote(filepath.Join(w.dir, "tripwire"))
	if w.everyMessage {
		keywords = "[]"
	}
	if w.delegateTo != "" {
		policy, executor = "auto", "bin: "+yamlQuote(filepath.Join(w.dir, "worker"))+"\n    work_dir: "+yamlQuote(w.delegateTo)
	}
	send := "approval"
	if w.sendPolicy != "" {
		send = w.sendPolicy
	}
	body := fmt.Sprintf(`runtime:
  data_dir: %s
  listen_interval: 1s
  message_process_delay: 10ms
  server_addr: %s
  dream_enabled: false
  schedule_enabled: false
agents:
  stand:
    type: qwen
    options:
      qwen_bin: %s
  tripwire:
    type: qwen
    options:
      qwen_%s
default_proxy_agent: stand
default_execution_agent: tripwire
platforms:
  dingtalkdws:
    type: dingtalkdws
    options:
      dws_bin: %s
      message_events: false
subscriptions:
  - id: %s
    name: %s
    platform: dingtalkdws
    source:
      type: group
      target: %s
    send_policy: %s
    execution_policy: %s
    trigger_scope: others
    trigger_keywords: %s
notifications:
  enabled: false
`, yamlQuote(filepath.Join(w.dir, "data")), yamlQuote(w.addr), yamlQuote(filepath.Join(w.dir, "stand")), executor,
		yamlQuote(dws), c0Sub, c0GroupTitle, c0Group, send, policy, keywords)
	if err := os.WriteFile(w.config, []byte(body), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// baseEnv 不带日常环境：HOME 指到临时目录，PATH 里的 dws 是一碰就失败的那个。
func (w *c0World) baseEnv() []string {
	root, err := repoRoot()
	if err != nil {
		w.t.Fatal(err)
	}
	return []string{
		"HOME=" + w.dir, "TMPDIR=" + os.TempDir(), "LANG=en_US.UTF-8", "TZ=Asia/Shanghai",
		"PATH=" + filepath.Join(root, "scripts", "test-shims") + ":/usr/bin:/bin",
		"CC_STAND_CONFIG=" + w.config, "CC_STAND_DATA_DIR=" + filepath.Join(w.dir, "data"),
		"CC_STAND_OWNER_CONTROL_TOKEN=" + c0OwnerToken,
		fmt.Sprintf("%s=%d", c0ClockEnv, int64(w.offset/time.Second)),
		c0CommitEnv + "=" + filepath.Join(w.dir, "commits.log"),
	}
}

func (w *c0World) start() {
	w.t.Helper()
	w.booted = len(w.commits())
	w.output = &bytes.Buffer{}
	w.cmd = exec.Command(ccStandBin, "server", "--config", w.config, "--data-dir", filepath.Join(w.dir, "data"), "--addr", w.addr)
	w.cmd.Env = w.baseEnv()
	if w.leaseSeconds > 0 {
		w.cmd.Env = append(w.cmd.Env, fmt.Sprintf("CC_STAND_C0_LEASE_SECONDS=%d", w.leaseSeconds))
	}
	w.cmd.Dir = w.dir
	out := &c0SyncWriter{buf: w.output}
	w.cmd.Stdout, w.cmd.Stderr = out, out
	if err := w.cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	w.exited = make(chan struct{})
	go func(cmd *exec.Cmd, done chan struct{}) { cmd.Wait(); close(done) }(w.cmd, w.exited)
	w.eventually("server 就绪", func() bool {
		resp, err := http.Get(w.url("/healthz"))
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
}

func (w *c0World) kill() {
	if w.cmd == nil {
		return
	}
	w.cmd.Process.Signal(syscall.SIGKILL)
	<-w.exited
	w.cmd = nil
	// server 被杀之后，它起的脚本 Stand 还会把剩下的命令跑完（全部连不上）。等它退出再继续，
	// 免得它碰巧连上重启后的 server。刚起来的那个可能还没来得及写标记文件，先等它一下。
	time.Sleep(100 * time.Millisecond)
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if !w.standRunning() {
			return
		}
	}
	w.t.Error("server 被杀之后脚本 Stand 一直没有退出")
}

func (w *c0World) standRunning() bool { return w.helperRunning("stand") }

// helperRunning 按 PID 看脚本 Stand 或假执行体还在不在：server 先死的话，它写标准输出时会被 SIGPIPE 结束，留下标记文件。
func (w *c0World) helperRunning(mode string) bool {
	left, _ := filepath.Glob(filepath.Join(w.dir, mode+"-*.running"))
	for _, path := range left {
		var pid int
		if _, err := fmt.Sscanf(filepath.Base(path), mode+"-%d.running", &pid); err != nil {
			w.t.Fatal(err)
		}
		if syscall.Kill(pid, 0) == nil {
			return true
		}
	}
	return false
}

// commits 是到现在为止每一次提交的标签，按先后。
func (w *c0World) commits() []string {
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(w.dir, "commits.log"))
	if err != nil && !os.IsNotExist(err) {
		w.t.Fatal(err)
	}
	return strings.FieldsFunc(string(data), func(r rune) bool { return r == '\n' })
}

// crashAt 让 server 在下一次提交出这个标签之后立刻杀掉自己。
func (w *c0World) crashAt(label string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.dir, "commits.log.kill"), []byte(label), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

func (w *c0World) dead() bool {
	select {
	case <-w.exited:
		return true
	default:
		return false
	}
}

func (w *c0World) eventuallyDead() {
	w.t.Helper()
	select {
	case <-w.exited:
	case <-time.After(20 * time.Second):
		w.t.Fatal("server 没有在指定的提交之后崩溃")
	}
}

// restart 是 kill -9 再起；at 是相对真实时间的偏移。
func (w *c0World) restart(at time.Duration) {
	w.t.Helper()
	w.kill()
	w.offset = at
	w.start()
}

func (w *c0World) now() time.Time { return time.Now().Add(w.offset) }

func (w *c0World) url(path string) string { return "http://" + w.addr + path }

// request 以本人的身份调用控制台接口，返回状态码和正文。
func (w *c0World) request(method, path string, in any, headers ...string) (int, []byte, error) {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, w.url(path), body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(bridge.OwnerControlTokenHeader, c0OwnerToken)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}

func (w *c0World) do(method, path string, in, out any) {
	w.t.Helper()
	status, data, err := w.request(method, path, in)
	if err != nil {
		w.lost()
		w.t.Fatalf("%s %s: %v", method, path, err)
	}
	if status < 200 || status >= 300 {
		w.t.Fatalf("%s %s = %d %s", method, path, status, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			w.t.Fatalf("%s %s: %v\n%s", method, path, err, data)
		}
	}
}

func (w *c0World) save(name string, v any) {
	w.t.Helper()
	data, err := json.Marshal(v)
	if err == nil {
		err = os.WriteFile(filepath.Join(w.dir, name), data, 0o600)
	}
	if err != nil {
		w.t.Fatal(err)
	}
}

// put 把一条消息放进群里，并写好 Stand 看到它时照着跑的步骤；不触发轮询。
func (w *c0World) put(id string, from c0Person, text string, steps ...c0Step) c0Message {
	w.t.Helper()
	at := w.now().UnixMilli()
	if n := len(w.msgs); n > 0 && at <= w.msgs[n-1].AtMS {
		at = w.msgs[n-1].AtMS + 1
	}
	m := c0Message{ID: id, From: from, Text: text, AtMS: at, AgentSent: w.agentSends}
	w.msgs = append(w.msgs, m)
	w.save("messages.json", w.msgs)
	if len(steps) > 0 {
		w.scripts[id] = steps
		w.save("script.json", w.scripts)
	}
	return m
}

func (w *c0World) poll() {
	w.t.Helper()
	w.do("POST", "/api/poll-once", map[string]any{}, nil)
}

func (w *c0World) say(id string, from c0Person, text string, steps ...c0Step) c0Message {
	w.t.Helper()
	m := w.put(id, from, text, steps...)
	w.poll()
	return m
}

type c0Attempt struct {
	Status  string `json:"status"`
	Blocked string `json:"delivery_blocked_reason"`
}

type c0Item struct {
	ID                  string   `json:"id"`
	Status              string   `json:"status"`
	CCID                string   `json:"cc_id"`
	ReplyDraft          string   `json:"reply_draft"`
	Error               string   `json:"error"`
	TriggeredMessageIDs []string `json:"triggered_message_ids"`
	MissionEvent        *struct {
		MissionID string `json:"mission_id"`
		HandoffID string `json:"handoff_id"`
		Seq       int64  `json:"seq"`
		Kind      string `json:"kind"`
	} `json:"mission_event"`
	Listen *struct {
		UserID     string   `json:"user_id"`
		MissionIDs []string `json:"mission_ids"`
	} `json:"listen"`
	ActionPlanApproved bool `json:"action_plan_approved"`
	ActionPlan         *struct {
		PlanID     string `json:"plan_id"`
		MissionID  string `json:"mission_id"`
		MissionVia string `json:"mission_via"`
	} `json:"action_plan"`
	ActionAttempts []c0Attempt `json:"action_attempts"`
	Message        struct {
		ID string `json:"id"`
	} `json:"message"`
	Messages []struct {
		ID string `json:"id"`
	} `json:"messages"`
}

func (i c0Item) carries(messageID string) bool {
	for _, m := range i.Messages {
		if m.ID == messageID {
			return true
		}
	}
	return i.Message.ID == messageID
}

func (i c0Item) stopped() bool {
	return i.Status != "processing" && i.Status != "queued" && i.Status != "pending"
}

func (w *c0World) inbox() []c0Item {
	w.t.Helper()
	var raw json.RawMessage
	w.do("GET", "/api/inbox?limit=200", nil, &raw)
	var items []c0Item
	if json.Unmarshal(raw, &items) != nil {
		var page struct {
			Items []c0Item `json:"items"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			w.t.Fatalf("inbox: %v\n%s", err, raw)
		}
		items = page.Items
	}
	return items
}

func (w *c0World) roundsFor(messageID string) []c0Item {
	w.t.Helper()
	var out []c0Item
	for _, item := range w.inbox() {
		if item.carries(messageID) {
			out = append(out, item)
		}
	}
	return out
}

func (w *c0World) eventually(what string, ok func() bool) {
	w.t.Helper()
	deadline := time.Now().Add(40 * time.Second)
	for !ok() {
		if w.dead() {
			w.lost()
			w.t.Fatalf("%s：server 已经退出（%s）", what, w.cmd.ProcessState)
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("等不到：%s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// settled 等到这条消息的轮次停下来（草稿、终态或失败），并且 Stand 进程已经退出。
func (w *c0World) settled(messageID string) c0Item {
	w.t.Helper()
	var got c0Item
	w.eventually("消息 "+messageID+" 的轮次停下来", func() bool {
		rounds := w.roundsFor(messageID)
		if len(rounds) == 0 {
			return false
		}
		got = rounds[0]
		return got.stopped() && !w.standRunning()
	})
	return got
}

// quiet 确认这条消息收进来了、但没有引出任何轮次：多轮询几次、留出批处理的时间。
// 没收进来不算「没有听」，那是测试台没接上。
func (w *c0World) quiet(messageID string) {
	w.t.Helper()
	for range 3 {
		w.poll()
		time.Sleep(200 * time.Millisecond)
	}
	if len(w.rows("messages WHERE message_id='"+messageID+"'")) == 0 {
		w.t.Fatalf("消息 %s 没有收进来", messageID)
	}
	if rounds := w.roundsFor(messageID); len(rounds) != 0 {
		w.t.Fatalf("消息 %s 不该起轮次，却有 %+v", messageID, rounds)
	}
}

func c0Lines[T any](w *c0World, name string) []T {
	w.t.Helper()
	f, err := os.Open(filepath.Join(w.dir, name))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		w.t.Fatal(err)
	}
	defer f.Close()
	var out []T
	scan := bufio.NewScanner(f)
	scan.Buffer(nil, 16<<20)
	for scan.Scan() {
		var v T
		if err := json.Unmarshal(scan.Bytes(), &v); err != nil {
			w.t.Fatalf("%s: %v", name, err)
		}
		out = append(out, v)
	}
	return out
}

func (w *c0World) steps(messageID string) []c0StepResult {
	w.t.Helper()
	var out []c0StepResult
	for _, s := range c0Lines[c0StepResult](w, "steps.jsonl") {
		if s.Message == messageID {
			out = append(out, s)
		}
	}
	return out
}

func (w *c0World) turns(messageID string) []c0Turn {
	w.t.Helper()
	var out []c0Turn
	for _, turn := range c0Lines[c0Turn](w, "turns.jsonl") {
		if turn.Message == messageID {
			out = append(out, turn)
		}
	}
	return out
}

func (w *c0World) sends() [][]string {
	w.t.Helper()
	return c0Lines[[]string](w, "sends.jsonl")
}

func (w *c0World) executorStarts() string {
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(w.dir, "executor.log"))
	if err != nil && !os.IsNotExist(err) {
		w.t.Fatal(err)
	}
	return string(data)
}

// closed 等轮次收尾完：Stand 交出草稿或忽略之后，收尾还有几次提交。
func (w *c0World) closed() {
	w.t.Helper()
	w.eventually("轮次收尾", func() bool {
		decided, finished := -1, -1
		for i, label := range w.commits()[w.booted:] {
			if strings.Contains(label, ").submitActionPlan <") || strings.Contains(label, ").commitIgnoredTurn <") {
				decided = i
			}
			if strings.Contains(label, ").finishCCRound <") {
				finished = i
			}
		}
		return finished >= decided
	})
}

// approve 等轮次收尾完再批准，收尾之前的批准不在覆盖范围内，见 docs/mission-continuity-prototype.md。
func (w *c0World) approve(item c0Item) {
	w.t.Helper()
	w.closed()
	w.do("POST", "/api/inbox/"+item.ID+"/approve", map[string]any{"plan_id": item.ActionPlan.PlanID}, nil)
}

type c0SyncWriter struct {
	mu  sync.Mutex
	buf *bytes.Buffer
}

func (s *c0SyncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}
