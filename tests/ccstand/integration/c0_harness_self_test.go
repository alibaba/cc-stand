//go:build integration

package integration

import (
	"strings"
	"testing"
	"time"
)

// 测试台自己先要可信：时钟真的拨得动、缺了假 dws 就不收消息、脚本 Stand 真的走了 cc-stand 命令、
// 提交日志认得出写入点。
func TestC0Harness(t *testing.T) {
	t.Parallel()
	t.Run("reply_through_approval", func(t *testing.T) {
		w := newC0World(t)
		w.start()
		w.say("m1", c0Jia, "@本人 导出文件的字段约定想对一下", c0Step{Args: []string{"reply", "--stdin"}, Stdin: "收到，我来对。"})
		item := w.settled("m1")
		if item.Status != "draft" || item.ReplyDraft != "收到，我来对。" || len(w.sends()) != 0 {
			t.Fatalf("回复没有停在等批准：%+v sends=%v", item, w.sends())
		}
		w.approve(item)
		w.eventually("批准后发出", func() bool { return w.settled("m1").Status == "sent" })
		if n := len(w.sends()); n != 1 {
			t.Fatalf("发送次数 = %d", n)
		}
		if item.CCID == "" {
			t.Fatal("轮次没有来源 CC，后面的事项不会有归属")
		}
	})
	t.Run("clock_and_crash", func(t *testing.T) {
		w := newC0World(t)
		w.offset = 8 * 24 * time.Hour
		w.start()
		w.do("POST", "/api/missions/start", map[string]any{"proxy_subscription_id": w.sub(), "goal": "时钟", "request_id": "clock"}, nil)
		commits := w.commits()
		label, first := strings.CutSuffix(commits[len(commits)-1], " #1")
		if !first || !strings.Contains(label, "mission_records") {
			t.Fatalf("提交日志没认出建事项：%v", commits)
		}
		w.crashAt(label + " #2")
		if _, _, err := w.request("POST", "/api/missions/start", map[string]any{"proxy_subscription_id": w.sub(), "goal": "崩溃", "request_id": "crash"}); err == nil {
			t.Fatal("提交之后没有崩溃，调用方收到了返回")
		}
		w.eventuallyDead()
		w.restart(w.offset)
		var page struct {
			Records []struct {
				Goal      string    `json:"goal"`
				CreatedAt time.Time `json:"created_at"`
			} `json:"records"`
		}
		w.do("GET", "/api/missions", nil, &page)
		if len(page.Records) != 2 {
			t.Fatalf("崩溃前提交的事项没有留下：%+v", page)
		}
		for _, r := range page.Records {
			if d := time.Until(r.CreatedAt); d < 7*24*time.Hour {
				t.Fatalf("时钟没有拨动：%v", r.CreatedAt)
			}
		}
	})
	t.Run("missing_fake_dws_fails", func(t *testing.T) {
		w := newC0World(t)
		w.writeConfig("dws")
		w.start()
		w.put("m1", c0Jia, "@本人 在吗")
		status, body, err := w.request("POST", "/api/poll-once", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body)+w.output.String(), "require an explicit fake dws binary") || len(w.inbox()) != 0 {
			t.Fatalf("缺了假 dws 却没有失败：%d %s", status, body)
		}
	})
}
