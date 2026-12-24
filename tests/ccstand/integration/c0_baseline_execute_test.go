//go:build integration

package integration

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge"
)

// 乙-0：现有的 cc-stand execute 原样走一遍，只看，不改它，也不替它补东西。
// 断言只保证测试台接上了；看到的现象写进测试日志（「现象：」开头），抄到记录里去比。
// 执行体是假的，凭任务里写了什么和仓库里有什么做事，所以这里说的「接得上」只到机制为止。
//
// CC 的轮次里发起的执行一次一个会话、用完就丢（bridge/engine.go 的 BeginExternalExecuteContext），
// 所以这里每次都是新会话，前情靠 Stand 在任务里写全。

// newC0Baseline 打开委托执行，执行目录是临时仓库。没有交接，也没有执行授权。
func newC0Baseline(t *testing.T, tune func(*c0World)) *c0Circle {
	t.Helper()
	c := newC0CircleDown(t, func(w *c0World) {
		w.delegateTo = filepath.Join(w.dir, "repo")
		if tune != nil {
			tune(w)
		}
	})
	c.start()
	return c
}

func (c *c0Circle) seen(format string, args ...any) {
	c.t.Helper()
	c.t.Logf("现象："+format, args...)
}

// c0Delegate 是 Stand 在一轮里发起一次委托执行。
func c0Delegate(task string) c0Step {
	return c0Step{Args: []string{"execute", "--detach", "--new", "--name", "export", task}}.save("execution")
}

func (c *c0Circle) tasks() []c0Task { c.t.Helper(); return c0Lines[c0Task](c.c0World, "tasks.jsonl") }

// worked 等第 n 次委托执行做完，结果要是 result，不然就是测试台没接上。
func (c *c0Circle) worked(n int, result string) c0Task {
	c.t.Helper()
	c.eventually("委托执行做完："+result, func() bool { return len(c.tasks()) >= n })
	task := c.tasks()[n-1]
	if len(c.tasks()) != n || task.Result != result {
		c.t.Fatalf("第 %d 次委托执行 = %+v，应该交回 %s", n, task, result)
	}
	c.seen("第 %d 次委托执行，接着用原来的会话=%v，做了 %v，交回「%s」", n, task.Resumed, task.Did, task.Result)
	return task
}

// draft 等一条写着这句话的草稿。委托执行的结果轮次也带着原来那条消息，按消息找会找错。
func (c *c0Circle) draft(reply string) c0Item {
	c.t.Helper()
	var got c0Item
	c.eventually("草稿："+reply, func() bool {
		for _, item := range c.inbox() {
			if item.Status == "draft" && item.ReplyDraft == reply {
				got = item
				return !c.standRunning()
			}
		}
		return false
	})
	return got
}

// letGo 是本人批准一条草稿。执行还没做完时，发出去之后那一轮不会读成 sent，所以只数发送。
func (c *c0Circle) letGo(item c0Item) {
	c.t.Helper()
	sends := len(c.sends())
	c.approve(item)
	c.hand("批准对外回复")
	blocked := false
	c.eventually("批准的回复发出或者被拦下", func() bool {
		blocked = slices.ContainsFunc(c.inbox(), func(i c0Item) bool {
			return i.ID == item.ID && slices.ContainsFunc(i.ActionAttempts, func(a c0Attempt) bool { return a.Blocked != "" })
		})
		return blocked || len(c.sends()) > sends
	})
	if blocked {
		c.seen("批准「%s」之后没有发出去：同一条消息引出的上一轮已经发过一条回复，这一条被拦下", item.ReplyDraft)
		c.do("POST", "/api/inbox/"+item.ID+"/action-plan/retry", map[string]any{}, nil)
		c.hand("点重发被拦下的回复")
		c.eventually("重发的回复发出", func() bool { return len(c.sends()) > sends })
	}
	if n := len(c.sends()); n != sends+1 {
		c.t.Fatalf("批准一次发了 %d 次", n-sends)
	}
}

// registered 看两处：执行登记表里有几个会话，控制台「执行会话」列得出几个。
func (c *c0Circle) registered(when string) {
	c.t.Helper()
	saved := 0
	err := filepath.WalkDir(filepath.Join(c.dir, "data"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Name() != ".cc-stand-execution.json" {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var reg bridge.ExecutionRegistry
		if err := json.Unmarshal(data, &reg); err != nil {
			return err
		}
		saved += len(reg.Sessions)
		return nil
	})
	if err != nil {
		c.t.Fatal(err)
	}
	var all []bridge.ExecutionSessionInfo
	c.do("GET", "/api/execution-sessions", nil, &all)
	all = slices.DeleteFunc(all, func(s bridge.ExecutionSessionInfo) bool { return s.Kind != "managed" })
	c.seen("%s：登记表里 %d 个执行会话，控制台「执行会话」列出 %d 个；收件箱 %q", when, saved, len(all), c.rounds())
}

func (c *c0Circle) rounds() (out []string) {
	for _, item := range c.inbox() {
		out = append(out, strings.TrimSpace(item.Status+" "+item.Error))
	}
	return out
}

// 乙-0a 和乙-0c：照圈-1 到圈-10 的对话走一遍，发送策略是请求批准。
func TestC0BaselineCircle(t *testing.T) {
	t.Parallel()
	c := newC0Baseline(t, nil)
	c.work(c0CircleWork...)
	brief := c0Instruction
	pass := func(id, text, task string, result, reply string) {
		c.t.Helper()
		n := len(c.tasks()) + 1
		brief += "\n" + task
		c.onReport(result, reply)
		c.say(id, c0Jia, text, c0Delegate(brief))
		c.worked(n, result)
		c.letGo(c.draft(reply))
	}

	c.step(t, "01_02_03_delegate_and_ask", func(t *testing.T) {
		c.haltAt("start")
		c.onReport(c0AskCurrency, "想确认一下，币种列要三位字母代码，还是数字代码？")
		c.say("j1", c0Jia, "导出要跟我们这边对接，先把币种列加上，样例文件我放出来你再照着核对",
			c0Delegate(c0Instruction), c0Cmd("reply --stdin", "好，我这就安排。"))
		c.halted()
		start := c.execs("start")[0]
		c.seen("执行体起来的时候，本人动过 %d 次手；它拿到的第一段话是 Stand 写的，本人没看过", len(c.hands))
		if !strings.Contains(start.Text, c0Instruction) {
			t.Fatalf("执行体没有拿到任务：%s", start.Text)
		}
		c.letGo(c.draft("好，我这就安排。"))
		c.registered("执行体在跑")
		c.releaseExecutor()
		c.worked(1, c0AskCurrency)
		c.letGo(c.draft("想确认一下，币种列要三位字母代码，还是数字代码？"))
	})
	c.step(t, "04_05_answer", func(t *testing.T) {
		pass("j2", "三位字母代码", "已经问过「"+c0AskCurrency+"」，甲回答：用三位字母代码。接着做。", c0CircleWork[1].progress(), "币种列加好了，填的是三位字母代码。样例什么时候能给？")
	})
	c.step(t, "06_wait_for_sample", func(t *testing.T) {
		n := len(c.tasks())
		c.say("j3", c0Jia, "样例文件周三放出来", c0Cmd("ignore 等样例"))
		c.settled("j3")
		c.poll()
		c.pause(500 * time.Millisecond)
		c.seen("「周三放出来」之后又起了 %d 次委托执行；在等什么只有 Stand 那一轮自己知道", len(c.tasks())-n)
	})
	c.step(t, "07_sample_ready", func(t *testing.T) {
		pass("j4", "样例放好了", "甲说样例放好了，照样例核对修正。", c0CircleWork[2].progress(), "照你的样例核对过了，有两列的顺序改了。")
	})
	c.step(t, "08_09_10_new_requirement", func(t *testing.T) {
		hands := len(c.hands)
		n := len(c.tasks()) + 1
		c.onReport(c0CircleWork[3].progress(), "金额也改成以分为单位了，都弄好了，你看看。")
		c.say("j5", c0Jia, "顺便把金额改成以分为单位", c0Delegate(brief+"\n甲追加：金额改成以分为单位。"))
		c.worked(n, c0CircleWork[3].progress())
		c.seen("追加的要求做进仓库之前，本人动过 %d 次手", len(c.hands)-hands)
		c.letGo(c.draft("金额也改成以分为单位了，都弄好了，你看看。"))
	})

	c.built("币种列", "币种列填三位字母代码", "照样例核对修正", "金额"+c0FromNow)
	c.registered("十圈走完")
	c.seen("一共 %d 轮 Stand、%d 次委托执行、%d 次发出", len(c0Lines[c0Turn](c.c0World, "turns.jsonl")), len(c.tasks()), len(c.sends()))
	c.seen("本人动手 %d 次：%s", len(c.hands), strings.Join(c.hands, "；"))
}

// 乙-0c 的另一半：委托执行的开关关着时，同样的一轮发起不了。
func TestC0BaselineSwitchedOff(t *testing.T) {
	t.Parallel()
	c := newC0Circle(t, nil)
	c.say("j1", c0Jia, "导出加币种列", c0Delegate(c0Instruction), c0Cmd("ignore 没有起来"))
	c.settled("j1")
	steps := c.steps("j1")
	if len(steps) != 2 || steps[0].OK || c.executorStarts() != "" {
		t.Fatalf("开关关着还是起了委托执行：%+v", steps)
	}
	c.seen("开关关着：%s", steps[0].Output)
}

// 乙-0b：触发条件只有「@我」，甲的 Agent 不 @ 回答。
func TestC0BaselineNotMentioned(t *testing.T) {
	t.Parallel()
	c := newC0Baseline(t, func(w *c0World) { w.everyMessage = false })
	c.work(c0CircleWork...)
	c.script(c0EventKey(c0AskCurrency),
		c0Cmd("mission expect ${m} --stdin", c0Expect("币种代码")), c0Cmd("reply --stdin", "币种列要哪种代码？"))
	c.say("j1", c0Jia, "@本人 导出先把币种列加上",
		c0Cmd("mission start --stdin", c0JSON(map[string]any{"goal": "把导出格式跟甲对上", "request_id": "export"})).save("m"),
		c0Delegate(c0Instruction))
	c.worked(1, c0AskCurrency)
	c.letGo(c.draft("币种列要哪种代码？"))

	next := c0Instruction + "\n已经问过「" + c0AskCurrency + "」，回答：用三位字母代码。接着做。"
	c.say("j2", c0Jia, "三位字母代码", c0Delegate(next), c0Cmd("ignore 起不来"))
	item := c.settled("j2")
	steps := c.steps("j2")
	if item.Listen == nil || len(steps) != 2 || steps[0].OK || len(c.tasks()) != 1 {
		t.Fatalf("没有 @ 的回答引出的轮次 = %+v，步骤 %+v", item, steps)
	}
	c.seen("没有 @ 的回答只起了多听轮次，在里面发起委托执行：%s", steps[0].Output)
	c.seen("停在这里：事项 %s", c.mission(c.saved("m")).Continuity.Status)
	c.registered("停在这里")

	c.script(c0EventKey(c0CircleWork[1].progress()), c0Cmd("reply --stdin", "币种列加好了。"))
	c.script(c0ConsoleKey, c0Delegate(next))
	c.do("POST", "/api/subscriptions/"+c.sub()+"/proactive", map[string]any{"content": "甲说用三位字母代码，接着做"}, nil)
	c.hand("在控制台把答案告诉 Stand")
	c.worked(2, c0CircleWork[1].progress())
	c.eventually("结果轮次走完", func() bool {
		return len(c.steps(c0EventKey(c0CircleWork[1].progress()))) == 1 && !c.standRunning()
	})
	told := c.steps(c0EventKey(c0CircleWork[1].progress()))[0]
	c.seen("本人在控制台把答案告诉 Stand 之后又起了一次；要把结果回给甲：ok=%v %s", told.OK, told.Output)
	c.seen("本人动手 %d 次：%s", len(c.hands), strings.Join(c.hands, "；"))
}

// 乙-0d：执行进行中杀掉执行进程；另一次杀掉 cc-stand 再启动。
func TestC0BaselineKilled(t *testing.T) {
	t.Parallel()
	begin := func(t *testing.T) (*c0Circle, c0Exec) {
		t.Helper()
		c := newC0Baseline(t, nil)
		c.work(c0CircleWork...)
		c.haltAt("checkpoint")
		c.say("j1", c0Jia, "导出先把币种列加上", c0Delegate(c0Instruction))
		at := c.halted()
		c.registered("执行体在跑")
		return c, at
	}
	// told 等这次执行的结局回到 Stand 那里。
	told := func(c *c0Circle) {
		c.t.Helper()
		c.eventually("执行的结局回到 Stand", func() bool {
			return slices.ContainsFunc(c0Lines[c0Turn](c.c0World, "turns.jsonl"), func(t c0Turn) bool { return strings.HasPrefix(t.Message, "event:") }) && !c.standRunning()
		})
		c.poll()
		c.pause(2 * time.Second)
		for _, turn := range c0Lines[c0Turn](c.c0World, "turns.jsonl") {
			c.seen("  Stand 的一轮：%s", turn.Message)
		}
		c.registered("执行断了，没有人动手")
		c.seen("没有人动手时，执行体一共起过 %d 次", len(c.execs("start")))
		c.built("币种列")
	}

	t.Run("agent", func(t *testing.T) {
		t.Parallel()
		c, at := begin(t)
		c.killPID(at.PID)
		told(c)
		c.say("j2", c0Jia, "进展怎么样", c0Delegate(c0Instruction))
		c.eventually("又做完了一次", func() bool { return len(c.tasks()) == 1 })
		c.seen("甲再来问，Stand 照原来的任务又起一次：做了 %v，交回「%s」", c.tasks()[0].Did, c.tasks()[0].Result)
		c.seen("仓库 %v", c.lines(c.repo, "export.txt"))
	})
	t.Run("server", func(t *testing.T) {
		t.Parallel()
		c, at := begin(t)
		c.restart(0)
		told(c)
		stray := len(c.lines(c.repo, "stray.log"))
		c.pause(8 * time.Second)
		c.seen("cc-stand 起来 10 秒之后，原来那个执行体还活着=%v，这 8 秒里又往仓库写了 %d 次", at.alive(), len(c.lines(c.repo, "stray.log"))-stray)

		item := c.roundsFor("j1")
		i := slices.IndexFunc(item, func(i c0Item) bool { return i.Status == "failed" })
		if i < 0 {
			t.Fatalf("没有读成失败的轮次可以点重跑：%+v", item)
		}
		c.do("POST", "/api/inbox/"+item[i].ID+"/reprocess", map[string]any{}, nil)
		c.hand("在控制台点重跑")
		c.eventually("点重跑之后又起了一个执行体", func() bool { return len(c.execs("start")) == 2 && len(c.tasks()) == 1 })
		c.seen("本人点重跑之后：做了 %v，交回「%s」；这时原来那个执行体还活着=%v", c.tasks()[0].Did, c.tasks()[0].Result, at.alive())
		c.releaseExecutor()
		c.pause(time.Second)
		c.seen("放开原来那个执行体之后，做完过的执行 %d 次，仓库 %v，收件箱 %q", len(c.tasks()), c.lines(c.repo, "export.txt"), c.rounds())
		c.seen("本人动手 %d 次：%s", len(c.hands), strings.Join(c.hands, "；"))
	})
}

// 乙-0e：保存下来的执行会话没了，再接着做。CC 的轮次里本来就没有保存下来的会话，
// 所以这里看两样：拿上一次的会话 ID 接着做会怎样；再起一次时任务里写了多少，差别在哪。
func TestC0BaselineSessionLost(t *testing.T) {
	t.Parallel()
	for _, task := range []struct{ name, text string }{
		{"answer_only", "甲回答：用三位字母代码。接着做。"},
		{"everything_again", c0Instruction + " 已经问过「" + c0AskCurrency + "」，甲回答：用三位字母代码。"},
	} {
		t.Run(task.name, func(t *testing.T) {
			t.Parallel()
			c := newC0Baseline(t, nil)
			c.work(c0CircleWork...)
			c.say("j1", c0Jia, "导出先把币种列加上", c0Delegate(c0Instruction))
			c.worked(1, c0AskCurrency)
			c.settled("j1")
			c.say("j2", c0Jia, "三位字母代码",
				c0Step{Args: []string{"execute", "--detach", "--id", "${execution}", task.text}}, c0Delegate(task.text))
			c.eventually("又做完了一次", func() bool { return len(c.tasks()) == 2 })
			c.seen("拿上一次的会话 ID 接着做：ok=%v %s", c.steps("j2")[0].OK, c.steps("j2")[0].Output)
			second := c.tasks()[1]
			c.seen("另起一次，任务里只写「%s」：做了 %v，交回「%s」", task.text, second.Did, second.Result)
			c.seen("仓库 %v", c.lines(c.repo, "export.txt"))
		})
	}
}

// 乙-0f：发送策略是自动发送，甲的 Agent 连着说十句，本人一直不在。
func TestC0BaselineTenRounds(t *testing.T) {
	t.Parallel()
	c := newC0Baseline(t, func(w *c0World) { w.sendPolicy = "auto" })
	var work []c0Unit
	for _, n := range []string{"一", "二", "三", "四", "五", "六", "七", "八", "九", "十"} {
		work = append(work, c0Unit{Line: "第" + n + "处", Needs: []string{"改第" + n + "处"}})
	}
	c.work(work...)
	brief := ""
	for i, u := range work {
		brief += u.Needs[0] + "。"
		c.onReport(u.progress(), "改好了，"+u.Line+"。")
		c.say("j"+u.Line, c0Jia, "再"+u.Needs[0], c0Delegate(brief))
		c.worked(i+1, u.progress())
		c.eventually("第几句的回复发出", func() bool { return c.sentTimes("改好了，"+u.Line+"。") == 1 })
	}
	c.seen("连着十圈：%d 次委托执行、%d 次发出，本人动手 %d 次，没有东西把它拦下来", len(c.tasks()), len(c.sends()), len(c.hands))
}
