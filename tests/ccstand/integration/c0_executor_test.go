//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge"
)

// c0Unit 是假执行体的一块活：往仓库的 export.txt 追加一行。那一行已经在了就是做过，所以重做会看得出来。
// 它不理解说明，只在该看到的话都看到了之后才动手；看不到就停在这里。
type c0Unit struct {
	Line   string
	Needs  []string // 说明和「已定的事」里要有的话
	Ask    string   // 做完之后要问的问题
	Effect string   // 这块活是一个不能重做的动作
	Quiet  bool     // 做完只存检查点，不报进度
	Done   bool     // 做完就交结果
}

func (u c0Unit) progress() string { return "做完了：" + u.Line }
func (u c0Unit) result() string   { return "交结果：" + u.Line }

// c0Halt 让假执行体在走到某处时停住一次，停着的时候每 100 毫秒往仓库的 stray.log 写一行。
// 测试放一个 halt-release 文件，它就接着走。
type c0Halt struct {
	At         string // start、fetched、checkpoint、effect
	Checkpoint bool   // 停着的时候每半秒存一条检查点
}

type c0Exec struct {
	Run, Handoff string
	PID          int
	Event        string // start、read、did、halt、stop、refused、exit
	Text         string
	AtMS         int64
}

type c0Executor struct {
	dir, repo string
	units     []c0Unit
}

// c0HandoffExecutor 是值守起的那条无头命令。每次都是新进程，自己不留任何状态，
// 要做什么、做到哪了，只看交接包和仓库。
func c0HandoffExecutor(dir string) error {
	repo, err := os.Getwd()
	if err != nil {
		return err
	}
	x := &c0Executor{dir: dir, repo: repo}
	marker := filepath.Join(dir, fmt.Sprintf("executor-%d.running", os.Getpid()))
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		return err
	}
	defer os.Remove(marker)
	prompt, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	x.log("start", string(prompt))
	defer x.log("exit", "")
	if err := c0ReadJSON(filepath.Join(dir, "work.json"), &x.units); err != nil {
		return err
	}
	x.halt("start")
	for {
		response, err := x.call("show", "")
		if err != nil || response == nil {
			return err
		}
		x.log("read", c0JSON(response.Pack))
		x.halt("fetched")
		if reread, err := x.work(response.Pack); err != nil || !reread {
			return err
		}
	}
}

// work 照交接包做一遍。返回 true 表示中途来了新内容，要重新读。
func (x *c0Executor) work(pack *bridge.HandoffPack) (reread bool, err error) {
	sections := map[string]string{}
	for _, s := range pack.Sections {
		sections[s.Key] = c0JSON(s)
	}
	report := func(kind, text string, more ...string) (ok bool, err error) {
		op := []string{"report", "--kind", kind}
		if kind == "ask" || kind == "done" {
			op = []string{kind}
		}
		response, err := x.call(strings.Join(append(op, more...), " "), text)
		if response == nil || response.Status == "stale" {
			reread = response != nil
			return false, err
		}
		return true, nil
	}
	if strings.Contains(sections["header"], "先核对仓库现状和检查点") {
		if ok, err := report("checkpoint", fmt.Sprintf("核对过了：仓库里有 %d 行", len(x.lines("export.txt")))); !ok {
			return reread, err
		}
	}
	known := sections["instructions"] + sections["settled"]
	for _, u := range x.units {
		if slices.ContainsFunc(u.Needs, func(need string) bool { return !strings.Contains(known, need) }) {
			return false, nil
		}
		did := !slices.Contains(x.lines("export.txt"), u.Line)
		if did {
			if u.Effect != "" {
				if ok, err := report("effect-intent", "要做："+u.Line, "--effect", u.Effect); !ok {
					return reread, err
				}
				x.halt("effect")
			}
			if err := c0AppendLine(filepath.Join(x.repo, "export.txt"), u.Line); err != nil {
				return false, err
			}
			x.log("did", u.Line)
		}
		if u.Effect != "" && (did || strings.Contains(sections["done"], "动作 "+u.Effect+"：")) {
			if ok, err := report("effect-done", "做完了动作："+u.Line, "--effect", u.Effect); !ok {
				return reread, err
			}
		}
		if did {
			if ok, err := report("checkpoint", "存在这里："+u.Line); !ok {
				return reread, err
			}
			x.halt("checkpoint")
		}
		switch {
		case u.Ask != "" && !strings.Contains(sections["open"]+sections["settled"], u.Ask):
			ok, err := report("ask", u.Ask)
			return !ok && reread, err
		case u.Done && !strings.Contains(sections["done"], u.result()):
			ok, err := report("done", u.result())
			return !ok && reread, err
		case did && !u.Quiet:
			if ok, err := report("progress", u.progress()); !ok {
				return reread, err
			}
		}
	}
	return false, nil
}

// call 跑一条 handoff 命令。得到停止指示或者被拒绝时返回 nil，这个回合到此为止。
func (x *c0Executor) call(op, text string) (*bridge.HandoffResponse, error) {
	args := append([]string{"handoff"}, strings.Fields(op)...)
	args = append(args, "--json")
	if text != "" {
		args = append(args, "--stdin")
	}
	cmd := exec.Command(os.Getenv(c0CLIEnv), args...)
	cmd.Dir, cmd.Stdin = x.repo, strings.NewReader(text)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, runErr := cmd.Output()
	var response bridge.HandoffResponse
	if err := json.Unmarshal(out, &response); err != nil {
		return nil, fmt.Errorf("handoff %s: %v: %s%s", op, runErr, out, stderr.String())
	}
	switch {
	case response.Control == "stop":
		x.log("stop", op+" "+response.Status+"/"+response.Reason)
		return nil, nil
	case runErr != nil && response.Status != "stale":
		x.log("refused", op+" "+response.Status+"/"+response.Reason)
		return nil, nil
	}
	return &response, nil
}

func (x *c0Executor) log(event, text string) {
	line := c0JSON(c0Exec{
		Run: os.Getenv("CC_STAND_RUN_ID"), Handoff: os.Getenv("CC_STAND_HANDOFF_ID"), PID: os.Getpid(),
		Event: event, Text: text, AtMS: time.Now().UnixMilli(),
	})
	if err := c0AppendLine(filepath.Join(x.dir, "execs.jsonl"), line); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
}

func (x *c0Executor) lines(name string) []string {
	data, _ := os.ReadFile(filepath.Join(x.repo, name))
	return strings.FieldsFunc(string(data), func(r rune) bool { return r == '\n' })
}

func (x *c0Executor) halt(at string) {
	path := filepath.Join(x.dir, "halt.json")
	var h c0Halt
	if err := c0ReadJSON(path, &h); err != nil || h.At != at || os.Remove(path) != nil {
		return
	}
	x.log("halt", at)
	release := filepath.Join(x.dir, "halt-release")
	for i := 1; ; i++ {
		time.Sleep(100 * time.Millisecond)
		if os.Remove(release) == nil {
			return
		}
		if _, err := os.Stat(filepath.Join(x.dir, "stop-all")); err == nil {
			os.Exit(0) // 测试在收摊
		}
		_ = c0AppendLine(filepath.Join(x.repo, "stray.log"), strconv.Itoa(os.Getpid()))
		if h.Checkpoint && i%5 == 0 {
			if response, err := x.call("report --kind checkpoint", fmt.Sprintf("还在做，第 %d 次", i/5)); response == nil {
				x.log("exit", fmt.Sprint(err))
				os.Exit(0)
			}
		}
	}
}

// c0Task 是假的委托执行 Agent 一次启动看到的：这次的任务，和它凭会话记得的以前的任务。
type c0Task struct {
	PID     int
	Session string
	Resumed bool
	Prompt  string
	Did     []string
	Result  string
}

// c0DelegatedExecutor 冒充现有委托执行里的 Agent CLI，做同一份活。给了 --resume 就接着读自己的
// 会话文件（真 Agent 的原生会话），没给就只知道这一次的任务里写了什么；做过没有看仓库。
func c0DelegatedExecutor(dir string) error {
	prompt, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	repo, err := os.Getwd()
	if err != nil {
		return err
	}
	x := &c0Executor{dir: dir, repo: repo}
	marker := filepath.Join(dir, fmt.Sprintf("worker-%d.running", os.Getpid()))
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		return err
	}
	defer os.Remove(marker)
	if err := c0ReadJSON(filepath.Join(dir, "work.json"), &x.units); err != nil {
		return err
	}
	task := c0Task{PID: os.Getpid(), Session: c0Arg(os.Args[1:], "--resume"), Prompt: string(prompt)}
	task.Resumed = task.Session != ""
	if !task.Resumed {
		task.Session = "c0-worker-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	session := filepath.Join(dir, task.Session+".session")
	before, _ := os.ReadFile(session)
	known := string(before) + task.Prompt
	x.log("start", task.Prompt)
	x.halt("start")
	for _, u := range x.units {
		if slices.ContainsFunc(u.Needs, func(need string) bool { return !strings.Contains(known, need) }) {
			break
		}
		if !slices.Contains(x.lines("export.txt"), u.Line) {
			if err := c0AppendLine(filepath.Join(repo, "export.txt"), u.Line); err != nil {
				return err
			}
			task.Did = append(task.Did, u.Line)
			task.Result = u.progress()
			x.halt("checkpoint")
		}
		if u.Ask != "" && !strings.Contains(known, u.Ask) {
			task.Result = u.Ask
			break
		}
	}
	if task.Result == "" {
		task.Result = "没有新的可以做"
	}
	if err := c0AppendLine(session, task.Prompt+"\n"+task.Result); err != nil {
		return err
	}
	if err := c0AppendLine(filepath.Join(dir, "tasks.jsonl"), c0JSON(task)); err != nil {
		return err
	}
	x.log("exit", task.Result)
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"type": "result", "result": task.Result, "session_id": task.Session})
}
