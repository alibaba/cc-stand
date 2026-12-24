//go:build integration

package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/alibaba/cc-stand/bridge"
)

// c0Watch 是本人在自己终端里起的一个值守进程。
type c0Watch struct {
	w      *c0World
	cmd    *exec.Cmd
	exited chan struct{}
	out    *c0SyncWriter
}

// watch 在 dir 里起值守；args 是 handoff watch 之后的那一截，不带 -- 就用假执行体。
func (w *c0World) watch(dir string, args ...string) *c0Watch {
	w.t.Helper()
	if !slices.Contains(args, "--") {
		args = append(args, "--", filepath.Join(w.dir, "executor"))
	}
	watch := &c0Watch{w: w, cmd: exec.Command(ccStandBin, append([]string{"handoff", "watch"}, args...)...), exited: make(chan struct{}), out: &c0SyncWriter{buf: &bytes.Buffer{}}}
	watch.cmd.Env, watch.cmd.Dir = w.terminalEnv(), dir
	watch.cmd.Stdout, watch.cmd.Stderr = watch.out, watch.out
	watch.cmd.WaitDelay = time.Second // 值守被 kill -9 之后，它起的回合还占着输出管道
	if err := watch.cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	go func() { _ = watch.cmd.Wait(); close(watch.exited) }()
	w.watches = append(w.watches, watch)
	return watch
}

// terminalEnv 是普通终端的环境：没有本人的控制令牌，也不写提交日志。
func (w *c0World) terminalEnv() []string {
	return slices.DeleteFunc(w.baseEnv(), func(kv string) bool {
		return strings.HasPrefix(kv, "CC_STAND_OWNER_CONTROL_TOKEN=") || strings.HasPrefix(kv, c0CommitEnv+"=")
	})
}

func (p *c0Watch) signal(s syscall.Signal) {
	p.w.t.Helper()
	if err := p.cmd.Process.Signal(s); err != nil {
		p.w.t.Fatal(err)
	}
}

func (p *c0Watch) running() bool {
	select {
	case <-p.exited:
		return false
	default:
		return true
	}
}

// code 等值守进程自己退出，返回退出码。
func (p *c0Watch) code() int {
	p.w.t.Helper()
	select {
	case <-p.exited:
	case <-time.After(30 * time.Second):
		p.w.t.Fatalf("值守进程没有退出：\n%s", p.log())
	}
	return p.cmd.ProcessState.ExitCode()
}

// kill 只杀值守进程，它起的回合还活着。
func (p *c0Watch) kill() {
	p.w.t.Helper()
	p.signal(syscall.SIGKILL)
	<-p.exited
}

func (p *c0Watch) log() string {
	p.out.mu.Lock()
	defer p.out.mu.Unlock()
	return p.out.buf.String()
}

func (w *c0World) execs(events ...string) []c0Exec {
	w.t.Helper()
	return slices.DeleteFunc(c0Lines[c0Exec](w, "execs.jsonl"), func(e c0Exec) bool { return len(events) != 0 && !slices.Contains(events, e.Event) })
}

// halted 等假执行体停在安排好的地方，返回它。
func (w *c0World) halted() c0Exec {
	w.t.Helper()
	before := w.halts
	var halts []c0Exec
	w.eventually("执行体停在安排好的地方", func() bool {
		halts = w.execs("halt")
		return len(halts) > before
	})
	w.halts = len(halts)
	return halts[len(halts)-1]
}

func (w *c0World) haltAt(at string)      { w.t.Helper(); w.save("halt.json", c0Halt{At: at}) }
func (w *c0World) releaseExecutor()      { w.t.Helper(); w.save("halt-release", true) }
func (w *c0World) work(u ...c0Unit)      { w.t.Helper(); w.save("work.json", u) }
func (e c0Exec) alive() bool             { return syscall.Kill(e.PID, 0) == nil }
func (w *c0World) killRun(e c0Exec)      { w.t.Helper(); w.killPID(-e.PID) } // 每个回合在自己的进程组里
func (w *c0World) pause(d time.Duration) { time.Sleep(d) }

func (w *c0World) killPID(pid int) {
	w.t.Helper()
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		w.t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			w.t.Fatalf("进程 %d 杀不掉", pid)
		}
	}
}

// stopExecutors 收摊：值守进程照 Ctrl-C 退出，剩下的假执行体看到 stop-all 自己退出。
func (w *c0World) stopExecutors() {
	for _, p := range w.watches {
		if p.running() {
			_ = p.cmd.Process.Signal(syscall.SIGCONT)
			_ = p.cmd.Process.Signal(syscall.SIGINT)
		}
	}
	for _, p := range w.watches {
		select {
		case <-p.exited:
		case <-time.After(15 * time.Second):
			w.t.Error("值守进程收不掉")
			_ = p.cmd.Process.Kill()
		}
	}
	w.save("stop-all", true)
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		left := w.helperRunning("executor") || w.helperRunning("worker")
		if !left {
			return
		}
		if time.Now().After(deadline) {
			w.t.Error("还有假执行体没有退出")
			return
		}
	}
}

// newRepo 建一个临时代码仓库，里面有一次提交。
func (w *c0World) newRepo(name string) string {
	w.t.Helper()
	dir := filepath.Join(w.dir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("合成的导出项目\n"), 0o600); err != nil {
		w.t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=c0", "-c", "user.email=c0@example.invalid", "commit", "-q", "-m", "init"}} {
		cmd := exec.Command("/usr/bin/git", args...)
		cmd.Dir, cmd.Env = dir, append(w.terminalEnv(), "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			w.t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

// lines 是仓库里一个文件的每一行。export.txt 里出现两行一样的，就是重做了。
func (w *c0World) lines(repo, name string) []string {
	return (&c0Executor{repo: repo}).lines(name)
}

func (w *c0World) script(key string, steps ...c0Step) {
	w.t.Helper()
	w.scripts[key] = steps
	w.save("script.json", w.scripts)
}

// eventRound 等执行体的这条上报引出的那一轮停下来。
func (w *c0World) eventRound(m string, seq int64) c0Item {
	w.t.Helper()
	var got c0Item
	w.eventually(fmt.Sprintf("上报 #%d 的轮次停下来", seq), func() bool {
		for _, item := range w.inbox() {
			if item.MissionEvent != nil && item.MissionEvent.MissionID == m && item.MissionEvent.Seq == seq {
				got = item
				return item.stopped() && !w.standRunning()
			}
		}
		return false
	})
	return got
}

func (w *c0World) grant(ccID, dir string) {
	w.t.Helper()
	w.do("PUT", "/api/cc/"+ccID+"/grant", map[string]any{"dir": dir}, nil)
}

func (w *c0World) runs(m string) []bridge.MissionRunView {
	w.t.Helper()
	h := w.mission(m).Continuity.Handoff
	if h == nil {
		return nil
	}
	return h.Runs
}

// run 等第 n 个回合走到某个状态。
func (w *c0World) run(m string, n int, state string) bridge.MissionRunView {
	w.t.Helper()
	var got bridge.MissionRunView
	w.eventually(fmt.Sprintf("第 %d 个回合「%s」", n, state), func() bool {
		runs := w.runs(m)
		if len(runs) < n {
			return false
		}
		got = runs[n-1]
		return got.State == state
	})
	return got
}

// noMoreRuns 确认值守没有再起回合：最短间隔设成 0 时，该起的回合一秒之内就起来了。
func (w *c0World) noMoreRuns(m string, n int) {
	w.t.Helper()
	w.pause(1500 * time.Millisecond)
	if runs := w.runs(m); len(runs) != n {
		w.t.Fatalf("应该还是 %d 个回合：%+v", n, runs)
	}
}

// pack 是某个回合（按出现的先后）第一次读到的交接包，照执行体自己看到的。
func (w *c0World) pack(runID string) bridge.HandoffPack {
	w.t.Helper()
	for _, e := range w.execs("read") {
		if e.Run == runID {
			var pack bridge.HandoffPack
			if err := json.Unmarshal([]byte(e.Text), &pack); err != nil {
				w.t.Fatal(err)
			}
			return pack
		}
	}
	w.t.Fatalf("回合 %s 没有读到交接包", runID)
	return bridge.HandoffPack{}
}

func c0Section(pack bridge.HandoffPack, key string) string {
	for _, s := range pack.Sections {
		if s.Key == key {
			return c0JSON(s)
		}
	}
	return ""
}
