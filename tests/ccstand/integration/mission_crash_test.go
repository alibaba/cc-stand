//go:build integration

package integration

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// missionServer 是一个真的 cc-stand 进程，可以随时 SIGKILL，再在同一个数据目录上起来。
type missionServer struct {
	t                     *testing.T
	config, dataDir, addr string
	cmd                   *exec.Cmd
}

func (s *missionServer) start() {
	s.t.Helper()
	var log bytes.Buffer
	s.cmd = exec.Command(ccStandBin, "server", "--config", s.config, "--data-dir", s.dataDir, "--addr", s.addr)
	s.cmd.Env, s.cmd.Stdout, s.cmd.Stderr = cleanEnv(s.config, s.dataDir), &log, &log
	if err := s.cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	waitForHTTP(s.t, "http://"+s.addr+"/healthz", &log)
}

// kill 不给进程任何收尾的机会；只杀自己起的这一个。
func (s *missionServer) kill() {
	s.t.Helper()
	if err := s.cmd.Process.Kill(); err != nil {
		s.t.Fatal(err)
	}
	_ = s.cmd.Wait()
}

// send 返回状态码；连接断了（进程被杀）返回 0。
func (s *missionServer) send(method, path string, body, out any) int {
	data, err := json.Marshal(body)
	if err != nil {
		s.t.Error(err)
		return 0
	}
	req, err := http.NewRequest(method, "http://"+s.addr+path, bytes.NewReader(data))
	if err != nil {
		s.t.Error(err)
		return 0
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(out) != nil {
		return 0
	}
	return resp.StatusCode
}

type missionEntry struct {
	Seq  int64  `json:"seq"`
	Kind string `json:"kind"`
	Part string `json:"part"`
	Text string `json:"text"`
}

type missionState struct {
	Record struct {
		Progress   string          `json:"progress"`
		ArchivedAt *string         `json:"archived_at"`
		Follow     json.RawMessage `json:"follow"`
		Members    []struct {
			UserID string `json:"user_id"`
		} `json:"members"`
		Assignment struct {
			State   string `json:"state"`
			StandID string `json:"stand_id"`
		} `json:"assignment"`
		Work struct {
			Status  string `json:"status"`
			Waiting []struct {
				Seq int64 `json:"seq"`
			} `json:"waiting"`
		} `json:"work"`
	} `json:"record"`
	Ledger []missionEntry `json:"ledger"`
}

func (s *missionServer) mission(id string) missionState {
	s.t.Helper()
	var state missionState
	getJSON(s.t, "http://"+s.addr+"/api/missions/"+id, &state)
	return state
}

// startOwnedMission 起一个空的服务，让它给对话建好接管 CC，再放进一件归这条 CC 的事。
// 这样的事平时由 Agent 的一轮建出来，这里不起 Agent，直接写进停着的库。
func startOwnedMission(t *testing.T, id string) *missionServer {
	t.Helper()
	dir := t.TempDir()
	s := &missionServer{t: t, dataDir: filepath.Join(dir, "data"), addr: freeAddr(t)}
	s.config = writeConfig(t, dir, s.dataDir, writeFakeDWS(t, filepath.Join(dir, "dws.log")), s.addr)
	s.start()
	t.Cleanup(func() { _ = s.cmd.Process.Kill(); _ = s.cmd.Wait() })
	var list struct {
		CC []struct {
			ID      string `json:"id"`
			StandID string `json:"stand_id"`
			Source  struct {
				Ref string `json:"ref"`
			} `json:"source"`
		} `json:"cc"`
	}
	getJSON(t, "http://"+s.addr+"/api/cc?source_kind=conversation&takeover=true", &list)
	if len(list.CC) != 1 {
		t.Fatalf("takeover CC: %+v", list.CC)
	}
	s.kill()
	db, err := sql.Open("sqlite", filepath.Join(s.dataDir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	cc := list.CC[0]
	record := fmt.Sprintf(`{"id":%q,"origin_subscription_id":%q,"participants":[%q],"goal":"对齐口径","progress":"",
 "origin_cc_id":%q,"origin_stand_id":%q,"created_at":"2026-12-01T09:00:00Z","updated_at":"2026-12-01T09:00:00Z"}`, id, cc.Source.Ref, cc.Source.Ref, cc.ID, cc.StandID)
	if _, err := db.Exec("INSERT INTO mission_records(id,data) VALUES(?,?)", id, record); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s.start()
	return s
}

// 每做完一步就 SIGKILL，再起来接着做：确认过的都在，没有多出来的，现算的状态也接得上。
func TestMissionSurvivesProcessKillAfterEachStep(t *testing.T) {
	const id = "mission_crash"
	s := startOwnedMission(t, id)
	base := "/api/missions/" + id + "/"
	var kinds []string
	step := func(op string, body any, kind string, check func(missionState) bool) {
		t.Helper()
		if code := s.send(http.MethodPost, base+op, body, nil); code != http.StatusOK {
			t.Fatalf("%s: status %d", op, code)
		}
		if kind != "" {
			kinds = append(kinds, kind)
		}
		s.kill()
		s.start()
		state := s.mission(id)
		var got []string
		for i, e := range state.Ledger {
			if e.Seq != int64(i+1) {
				t.Fatalf("after %s, sequence %d at %d", op, e.Seq, i+1)
			}
			got = append(got, e.Kind)
		}
		if strings.Join(got, ",") != strings.Join(kinds, ",") {
			t.Fatalf("after %s, ledger %v, want %v", op, got, kinds)
		}
		if !check(state) {
			t.Fatalf("after %s: %+v", op, state.Record)
		}
	}
	step("follow", map[string]any{"on": true, "reminder_days": 3}, "follow_changed", func(m missionState) bool { return strings.Contains(string(m.Record.Follow), `"reminder_days":3`) })
	step("members", map[string]any{"change": "add", "user_id": "u-yi", "name": "乙"}, "members_changed", func(m missionState) bool { return len(m.Record.Members) == 1 && m.Record.Members[0].UserID == "u-yi" })
	step("note", map[string]any{"text": "说定用下划线"}, "followup", func(m missionState) bool { return m.Ledger[2].Text == "说定用下划线" })
	step("expect", map[string]any{"text": "给样例", "wait_for": map[string]any{"who": "member", "user_id": "u-yi"}}, "question", func(m missionState) bool { return m.Record.Work.Status == "waiting" })
	step("update", map[string]any{"progress": "等样例"}, "followup", func(m missionState) bool { return m.Record.Progress == "等样例" && m.Ledger[4].Text == "等样例" })
	step("drop", map[string]any{"seq": 4}, "dismissed", func(m missionState) bool { return m.Record.Work.Status == "following" })

	// 改派之后先停，本人确认了才接着跟；停住和确认都经得起重启。
	var stand struct {
		ID string `json:"id"`
	}
	if code := s.send(http.MethodPost, "/api/tree/nodes", map[string]any{"parent": "", "name": "接任", "kind": "stand"}, &stand); code != http.StatusOK || stand.ID == "" {
		t.Fatalf("create stand: %d %+v", code, stand)
	}
	var list struct {
		CC []map[string]any `json:"cc"`
	}
	getJSON(t, "http://"+s.addr+"/api/cc?source_kind=conversation&takeover=true", &list)
	rule := list.CC[0]
	rule["stand_id"] = stand.ID
	if code := s.send(http.MethodPut, fmt.Sprintf("/api/cc/%v", rule["id"]), rule, nil); code != http.StatusOK {
		t.Fatalf("reassign: %d", code)
	}
	step("note", map[string]any{}, "followup", func(m missionState) bool {
		return m.Record.Assignment.State == "unconfirmed" && m.Record.Assignment.StandID == stand.ID
	})
	step("confirm-stand", map[string]any{"stand_id": stand.ID}, "stand_confirmed", func(m missionState) bool { return m.Record.Assignment.State == "active" })
	step("confirm-stand", map[string]any{"stand_id": stand.ID}, "", func(m missionState) bool { return m.Record.Assignment.State == "active" }) // 重启之后再点一次，不多记
	step("archive", map[string]any{"reason": "done"}, "state_changed", func(m missionState) bool { return m.Record.ArchivedAt != nil && m.Record.Follow == nil })
	step("reopen", map[string]any{}, "state_changed", func(m missionState) bool { return m.Record.ArchivedAt == nil && m.Record.Follow == nil })
}

// 正写着的时候 SIGKILL：回了成功的一条不少，没回的要么整条在、要么整条不在，事项和台账不会各说各的。
func TestMissionSurvivesProcessKillWhileWriting(t *testing.T) {
	const id, writers = "mission_race", 6
	s := startOwnedMission(t, id)
	acked := map[int64]string{}
	for round := range 5 {
		var wg sync.WaitGroup
		var mu sync.Mutex
		first := make(chan struct{}, 1)
		for w := range writers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; ; i++ {
					text := fmt.Sprintf("第 %d 次 %d-%d", round, w, i)
					var got struct {
						Seq int64 `json:"seq"`
					}
					op, body := "note", map[string]any{"text": text}
					if w == 0 {
						op, body = "update", map[string]any{"progress": text}
					}
					if s.send(http.MethodPost, "/api/missions/"+id+"/"+op, body, &got) != http.StatusOK {
						return
					}
					mu.Lock()
					if op == "note" {
						acked[got.Seq] = text
					}
					mu.Unlock()
					select {
					case first <- struct{}{}:
					default:
					}
				}
			}()
		}
		select {
		case <-first:
		case <-time.After(30 * time.Second):
			t.Fatal("nothing was written")
		}
		time.Sleep(time.Duration(20+round*35) * time.Millisecond)
		s.kill()
		wg.Wait()

		db, err := sql.Open("sqlite", filepath.Join(s.dataDir, "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		rows, err := db.Query("SELECT seq,json_extract(data,'$.text'),coalesce(json_extract(data,'$.part'),'') FROM mission_ledger WHERE mission_id=? ORDER BY seq", id)
		if err != nil {
			t.Fatal(err)
		}
		stored, progress := map[int64]string{}, ""
		for rows.Next() {
			var e missionEntry
			if err := rows.Scan(&e.Seq, &e.Text, &e.Part); err != nil {
				t.Fatal(err)
			}
			if e.Seq != int64(len(stored)+1) {
				t.Fatalf("round %d: sequence %d at %d", round, e.Seq, len(stored)+1)
			}
			stored[e.Seq] = e.Text
			if e.Part == "progress" {
				progress = e.Text
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		for seq, text := range acked {
			if stored[seq] != text {
				t.Fatalf("round %d: acknowledged %d %q, stored %q", round, seq, text, stored[seq])
			}
		}
		s.start()
		if state := s.mission(id); state.Record.Progress != progress {
			t.Fatalf("round %d: record says %q, ledger says %q", round, state.Record.Progress, progress)
		}
	}
	if len(acked) < writers {
		t.Fatalf("only %d writes were acknowledged", len(acked))
	}
	t.Logf("%d acknowledged notes survived 5 kills", len(acked))
}
