//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// 测试二进制换个环境变量再执行一次自己，就成了假 dws、脚本 Stand、假执行体，或者「谁也不该启动」的绊线。
// 几样都只读写自己那次运行的临时目录。

const (
	c0HelperEnv = "C0_HELPER"
	c0DirEnv    = "C0_DIR"
	c0CLIEnv    = "C0_CLI"
)

const (
	c0Group      = "cid-c0-export"
	c0GroupTitle = "导出对接群"
	c0Profile    = "corp-c0"
	c0OwnerName  = "本人"
)

type c0Person struct{ Name, UserID, OpenID string }

var (
	c0Owner = c0Person{c0OwnerName, "u-owner", "open-owner"}
	c0Jia   = c0Person{"甲", "u-jia", "open-jia"}
	c0Yi    = c0Person{"乙", "u-yi", "open-yi"}
	c0Bing  = c0Person{"丙", "u-bing", "open-bing"}
)

type c0Message struct {
	ID        string
	From      c0Person
	Text      string
	AtMS      int64
	AgentSent bool
	Quote     *c0Message
}

func (m c0Message) dws() map[string]any {
	out := map[string]any{
		"openMessageId": m.ID, "openConversationId": c0Group, "content": m.Text, "createAt": m.AtMS,
		"sender": m.From.Name, "senderUserId": m.From.UserID, "senderOpenDingtalkId": m.From.OpenID,
	}
	if m.AgentSent {
		out["messageAiSendFlag"] = "DWS"
	}
	if m.Quote != nil {
		out["quotedMessage"] = map[string]any{"openMessageId": m.Quote.ID, "sender": m.Quote.From.Name, "content": m.Quote.Text}
	}
	return out
}

// c0Step 是脚本 Stand 在一轮里跑的一条 cc-stand 命令。Save 把返回里的 id、session_id 或 seq 存成变量，
// 之后的步骤用 ${名字} 取。
type c0Step struct {
	Args  []string
	Stdin string
	Save  string
}

type c0StepResult struct {
	Message string   `json:"message"`
	Args    []string `json:"args"`
	OK      bool     `json:"ok"`
	Output  string   `json:"output"`
}

func runC0Helper() bool {
	mode := os.Getenv(c0HelperEnv)
	if mode == "" {
		return false
	}
	dir := os.Getenv(c0DirEnv)
	var err error
	switch mode {
	case "dws":
		err = c0FakeDWS(dir, os.Args[1:])
	case "stand":
		err = c0ScriptedStand(dir)
	case "executor":
		err = c0HandoffExecutor(dir)
	case "worker":
		err = c0DelegatedExecutor(dir)
	case "tripwire":
		err = c0AppendLine(filepath.Join(dir, "executor.log"), strings.Join(os.Args[1:], " "))
		if err == nil {
			err = fmt.Errorf("本段禁用委托执行，执行 Agent 不该被启动")
		}
	default:
		err = fmt.Errorf("unknown helper %q", mode)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return true
}

func c0AppendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(line + "\n")
	return err
}

func c0ReadJSON(path string, out any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return json.Unmarshal(data, out)
}

func c0Arg(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func c0FakeDWS(dir string, args []string) error {
	line := strings.Join(args, " ")
	var messages []c0Message
	if err := c0ReadJSON(filepath.Join(dir, "messages.json"), &messages); err != nil {
		return err
	}
	sort.SliceStable(messages, func(i, j int) bool { return messages[i].AtMS < messages[j].AtMS })
	reply := func(v any) error {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"success": true, "result": v})
	}
	switch {
	case strings.Contains(line, "profile list"):
		return json.NewEncoder(os.Stdout).Encode(map[string]any{
			"success": true, "primaryProfile": c0Profile, "currentProfile": c0Profile,
			"profiles": []any{map[string]any{"corpId": c0Profile, "status": "active"}},
		})
	case strings.Contains(line, "contact user get-self"):
		return reply([]any{map[string]any{"orgEmployeeModel": map[string]any{
			"orgUserName": c0Owner.Name, "nick": c0Owner.Name + "的昵称", "userId": c0Owner.UserID, "openId": c0Owner.OpenID,
		}}})
	case strings.Contains(line, "chat message list-unread-conversations"):
		if len(messages) == 0 {
			return reply(map[string]any{"conversations": []any{}})
		}
		last := messages[len(messages)-1]
		return reply(map[string]any{"conversations": []any{map[string]any{
			"openConversationId": c0Group, "title": c0GroupTitle, "singleChat": false,
			"unreadCount": len(messages), "lastMsgCreateAt": last.AtMS, "lastMessage": last.dws(),
		}}})
	case strings.Contains(line, "chat message list ") && c0Arg(args, "--group") == c0Group:
		out := []any{}
		for _, m := range messages {
			out = append(out, m.dws())
		}
		return reply(map[string]any{"messages": out, "hasMore": false})
	case strings.Contains(line, "chat message send ") || strings.Contains(line, "chat message reply "):
		record, err := json.Marshal(args)
		if err != nil {
			return err
		}
		if err := c0AppendLine(filepath.Join(dir, "sends.jsonl"), string(record)); err != nil {
			return err
		}
		// 消息已经发出、cc-stand 还没来得及记下结果：只杀启动这条命令的那个进程，就是测试自己起的 server。
		if _, err := os.Stat(filepath.Join(dir, "kill-after-send")); err == nil {
			os.Remove(filepath.Join(dir, "kill-after-send"))
			if err := syscall.Kill(os.Getppid(), syscall.SIGKILL); err != nil {
				return err
			}
			time.Sleep(time.Second)
		}
		return reply(map[string]any{"openTaskId": "task-" + strconv.FormatInt(time.Now().UnixNano(), 36), "openConversationId": c0Group})
	}
	return reply(map[string]any{})
}

var c0VarPattern = regexp.MustCompile(`\$\{([a-z0-9_]+)\}`)

// c0ScriptedStand 冒充一次性的 Agent CLI：从标准输入读这一轮的提示，找到触发消息，
// 照测试写好的步骤跑真的 cc-stand 命令。它不理解消息，只证明机制。
func c0ScriptedStand(dir string) error {
	running := filepath.Join(dir, fmt.Sprintf("stand-%d.running", os.Getpid()))
	if err := os.WriteFile(running, nil, 0o600); err != nil {
		return err
	}
	defer os.Remove(running)
	prompt, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	input, err := c0TurnInput(string(prompt))
	if err != nil {
		return err
	}
	var scripts map[string][]c0Step
	if err := c0ReadJSON(filepath.Join(dir, "script.json"), &scripts); err != nil {
		return err
	}
	messageID := ""
	for _, m := range input.ConversationMessages.Messages {
		if len(scripts[m.MessageID]) > 0 && (m.Triggered || messageID == "") {
			messageID = m.MessageID
		}
	}
	for _, d := range input.TurnDirectives.Directives {
		if d.Kind == "proactive_instruction" {
			messageID = c0ConsoleKey // 本人在控制台说的话，消息 ID 是现编的
		}
	}
	var missions c0MissionInput
	if len(input.MissionContext) != 0 {
		if err := json.Unmarshal(input.MissionContext, &missions); err != nil {
			return err
		}
	}
	// 没有新消息的那几种轮次，脚本按引出它的内容找：执行体的上报，或者委托执行的结果。
	if missions.Event != nil {
		messageID = c0EventKey(missions.Event.Text)
	}
	vars := map[string]string{}
	varsPath := filepath.Join(dir, "vars.json")
	if err := c0ReadJSON(varsPath, &vars); err != nil {
		return err
	}
	for _, ev := range input.ExecutionEvents.Events {
		messageID = c0EventKey(ev.Content)
	}
	// ${waiting} 取自这一轮的输入，不从测试那边拿：最近一条还在等的事项条件。
	for _, m := range missions.Missions {
		for _, wait := range m.View.Waiting {
			vars["waiting"] = strconv.FormatInt(wait.Seq, 10)
		}
	}
	resume := c0Arg(os.Args[1:], "--resume")
	session := resume
	if session == "" {
		session = "c0-session-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	record, err := json.Marshal(c0Turn{Message: messageID, Session: session, Resumed: resume != "", Prompt: string(prompt)})
	if err != nil {
		return err
	}
	if err := c0AppendLine(filepath.Join(dir, "turns.jsonl"), string(record)); err != nil {
		return err
	}
	expand := func(s string) string {
		return c0VarPattern.ReplaceAllStringFunc(s, func(ref string) string { return vars[ref[2:len(ref)-1]] })
	}
	steps := scripts[messageID]
	if len(steps) == 0 {
		steps = []c0Step{{Args: []string{"ignore", "脚本里没有这条消息"}}}
	}
	for _, step := range steps {
		args := make([]string, len(step.Args))
		for i, a := range step.Args {
			args[i] = expand(a)
		}
		cmd := exec.Command(os.Getenv(c0CLIEnv), args...)
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, c0CommitEnv+"=") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		if step.Stdin != "" {
			cmd.Stdin = strings.NewReader(expand(step.Stdin))
		}
		out, runErr := cmd.CombinedOutput()
		result, err := json.Marshal(c0StepResult{Message: messageID, Args: args, OK: runErr == nil, Output: strings.TrimSpace(string(out))})
		if err != nil {
			return err
		}
		if err := c0AppendLine(filepath.Join(dir, "steps.jsonl"), string(result)); err != nil {
			return err
		}
		if step.Save == "" || runErr != nil {
			continue
		}
		var saved struct {
			ID        string `json:"id"`
			SessionID string `json:"session_id"`
			Seq       int64  `json:"seq"`
		}
		if err := json.Unmarshal(out, &saved); err != nil {
			return fmt.Errorf("save %s: %w", step.Save, err)
		}
		vars[step.Save] = saved.ID + saved.SessionID
		if vars[step.Save] == "" {
			vars[step.Save] = strconv.FormatInt(saved.Seq, 10)
		}
		data, err := json.Marshal(vars)
		if err != nil {
			return err
		}
		if err := os.WriteFile(varsPath, data, 0o600); err != nil {
			return err
		}
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"type": "result", "result": "done", "session_id": session})
}

type c0Turn struct {
	Message string `json:"message"`
	Session string `json:"session"`
	Resumed bool   `json:"resumed"`
	Prompt  string `json:"prompt"`
}

// c0MissionInput 是脚本 Stand 从 mission_context 里看的那几样。
type c0MissionInput struct {
	Event *struct {
		Seq  int64  `json:"seq"`
		Kind string `json:"kind"`
		Text string `json:"text"`
	} `json:"event"`
	Missions []struct {
		ID   string `json:"id"`
		View struct {
			Waiting []struct {
				Seq int64 `json:"seq"`
			} `json:"waiting"`
		} `json:"view"`
	} `json:"missions"`
}

const c0ConsoleKey = "console"

func c0EventKey(text string) string { return "event:" + text }

// c0Input 只取测试要断言的部分；mission_context 原样留着。
type c0Input struct {
	Protocol             string          `json:"protocol"`
	MissionContext       json.RawMessage `json:"mission_context"`
	ConversationMessages struct {
		Messages []struct {
			MessageID string `json:"message_id"`
			Triggered bool   `json:"triggered"`
			Content   string `json:"content"`
		} `json:"messages"`
	} `json:"conversation_messages"`
	ExecutionEvents struct {
		Events []struct {
			Content string `json:"content"`
		} `json:"events"`
	} `json:"execution_events"`
	TurnDirectives struct {
		Directives []struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		} `json:"directives"`
	} `json:"turn_directives"`
}

func c0TurnInput(prompt string) (c0Input, error) {
	var in c0Input
	at := strings.LastIndex(prompt, `{"protocol":"cc-stand/turn-input-`)
	for i := len(prompt); at < 0 && i > 0; {
		i = strings.LastIndex(prompt[:i], "{")
		if i < 0 {
			break
		}
		var probe c0Input
		if json.NewDecoder(strings.NewReader(prompt[i:])).Decode(&probe) == nil && strings.HasPrefix(probe.Protocol, "cc-stand/turn-input-") {
			at = i
		}
	}
	if at < 0 {
		return in, fmt.Errorf("prompt carries no turn input")
	}
	return in, json.NewDecoder(strings.NewReader(prompt[at:])).Decode(&in)
}
