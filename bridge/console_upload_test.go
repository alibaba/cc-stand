package bridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// Shared by deterministic delivery and production-adapter replay.
var consoleImageScenarios = []struct{ name, content string }{
	{"image_only", ""},
	{"image_with_text", "请描述附图的主要颜色，只在控制台回答，不调用工具。"},
}

func consoleTestImage(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			img.SetRGBA(x, y, color.RGBA{R: 240, G: 12, B: 12, A: 255})
		}
	}
	var data bytes.Buffer
	if err := png.Encode(&data, img); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func consoleUploadRequest(t *testing.T, path, content string, images ...[]byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("content", content); err != nil {
		t.Fatal(err)
	}
	for index, data := range images {
		part, err := writer.CreateFormFile("images", fmt.Sprintf("screenshot_%d.png", index+1))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, path, &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	return request
}

func uploadedFileCount(t *testing.T, dir string) int {
	t.Helper()
	count := 0
	_ = filepath.WalkDir(filepath.Join(dir, "attachments", "console"), func(_ string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			count++
		}
		return nil
	})
	return count
}

func TestConsoleImageUploadPrivateRoundAndPersistence(t *testing.T) {
	for _, scenario := range consoleImageScenarios {
		t.Run(scenario.name, func(t *testing.T) {
			engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
			engine.skipProactiveProcessingForTest = true
			server := mustNewServer(t, "", engine.cfg, engine)
			recorder := httptest.NewRecorder()
			data := consoleTestImage(t)
			server.Handler().ServeHTTP(recorder, consoleUploadRequest(t, "/api/subscriptions/"+sub.ID+"/agent", scenario.content, data))
			if recorder.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
			var item InboxItem
			if err := json.Unmarshal(recorder.Body.Bytes(), &item); err != nil {
				t.Fatal(err)
			}
			if !item.ConsoleOrigin || len(item.AllMessages()) != 0 || len(item.Instructions) != 1 || item.ActionPlan != nil || item.SentAt != nil {
				t.Fatalf("unexpected round: %#v", item)
			}
			instruction := item.Instructions[0]
			if !instruction.OwnerAuthored || instruction.Content != scenario.content || len(instruction.Attachments) != 1 {
				t.Fatalf("instruction = %#v", instruction)
			}
			images := imageAttachmentsFromInstructions(item.Instructions)
			if len(images) != 1 || images[0].MimeType != "image/png" || !bytes.Equal(images[0].Data, data) {
				t.Fatal("Agent did not receive the uploaded bytes")
			}
			item.Instructions[0].Attachments[0].LocalPath = "changed-snapshot"
			if engine.store.ItemSnapshot(item.ID).Instructions[0].Attachments[0].LocalPath == "changed-snapshot" {
				t.Fatal("attachment snapshot aliases Store")
			}
			dir := engine.cfg.Runtime.DataDir
			if err := engine.store.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			restored := reopened.ItemSnapshot(item.ID)
			if restored == nil || len(imageAttachmentsFromInstructions(restored.Instructions)) != 1 || len(restored.AllMessages()) != 0 {
				t.Fatal("private image lost or became an IM message after restart")
			}
		})
	}
}

func TestConsoleImageUploadRejectsAndRollsBack(t *testing.T) {
	image := consoleTestImage(t)
	for _, scenario := range []string{"not_image", "empty_image", "too_large", "too_many", "unknown_subscription", "agent_authority", "persist_failure", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
			engine.skipProactiveProcessingForTest = true
			server := mustNewServer(t, "", engine.cfg, engine)
			files := [][]byte{image, []byte("<html>not an image</html>")}
			want := http.StatusBadRequest
			path := "/api/subscriptions/" + sub.ID + "/agent"
			switch scenario {
			case "empty_image":
				files[1] = nil
			case "too_large":
				files[1] = bytes.Repeat([]byte("a"), consoleMaxImageBytes+1)
				want = http.StatusRequestEntityTooLarge
			case "too_many":
				files = nil
				for range consoleMaxImages + 1 {
					files = append(files, image)
				}
			case "unknown_subscription":
				path = "/api/subscriptions/missing/agent"
				want = http.StatusNotFound
			case "agent_authority":
				files = [][]byte{image}
				want = http.StatusForbidden
			case "persist_failure":
				files = [][]byte{image}
				want = http.StatusInternalServerError
				engine.store.faultPersist = func() error { return errors.New("synthetic disk failure") }
				defer func() { engine.store.faultPersist = nil }()
			case "cancelled":
				files = [][]byte{image}
				want = http.StatusInternalServerError
			}
			request := consoleUploadRequest(t, path, "描述这张图", files...)
			if scenario == "agent_authority" {
				request.Header.Set(ProxySubscriptionHeader, sub.ID)
			}
			if scenario == "cancelled" {
				ctx, cancel := context.WithCancel(request.Context())
				cancel()
				request = request.WithContext(ctx)
			}
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, request)
			if recorder.Code != want {
				t.Fatalf("status=%d want=%d body=%s", recorder.Code, want, recorder.Body.String())
			}
			if len(engine.store.ListInbox()) != 1 || uploadedFileCount(t, engine.cfg.Runtime.DataDir) != 0 {
				t.Fatal("rejected upload left a round or staged files")
			}
		})
	}
}

func TestConsoleInputJSONCompatibilityAndPathRejection(t *testing.T) {
	for _, scenario := range []struct {
		name, body string
		status     int
	}{
		{"legacy_text", `{"content":"分析任务"}`, http.StatusOK},
		{"empty", `{"content":" "}`, http.StatusBadRequest},
		{"client_path", `{"content":"分析任务","attachments":[{"local_path":"/outside/image.png"}]}`, http.StatusBadRequest},
		{"trailing_json", `{"content":"分析任务"}{}`, http.StatusBadRequest},
		{"oversized", `{"content":"` + strings.Repeat("a", consoleMaxContentBytes+1) + `"}`, http.StatusRequestEntityTooLarge},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
			engine.skipProactiveProcessingForTest = true
			server := mustNewServer(t, "", engine.cfg, engine)
			request := httptest.NewRequest(http.MethodPost, "/api/subscriptions/"+sub.ID+"/agent", strings.NewReader(scenario.body))
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, request)
			if recorder.Code != scenario.status {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
			want := 1
			if scenario.status == http.StatusOK {
				want++
			}
			if len(engine.store.ListInbox()) != want || uploadedFileCount(t, engine.cfg.Runtime.DataDir) != 0 {
				t.Fatal("JSON request caused unexpected state or file changes")
			}
		})
	}
}

func TestConsoleImageInputReachesProxyAndExecution(t *testing.T) {
	for _, scenario := range consoleImageScenarios {
		t.Run(scenario.name, func(t *testing.T) {
			agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "这是红色图片" }}}}
			engine, sub := newRoundTestEngine(t, agent)
			engine.skipProactiveProcessingForTest = true
			server := mustNewServer(t, "", engine.cfg, engine)
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, consoleUploadRequest(t, "/api/subscriptions/"+sub.ID+"/agent", scenario.content, consoleTestImage(t)))
			if recorder.Code != http.StatusOK {
				t.Fatal(recorder.Body.String())
			}
			var item InboxItem
			if err := json.Unmarshal(recorder.Body.Bytes(), &item); err != nil {
				t.Fatal(err)
			}
			if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
				t.Fatal(err)
			}
			// 轮次归对话的接管 CC：执行用的是按这条 CC 叠加出来的配置
			roundSub, _ := engine.subscriptionForItem(engine.store.ItemSnapshot(item.ID))
			if _, err := engine.runExecution(context.Background(), roundSub, item.ID, "读取图片颜色"); err != nil {
				t.Fatal(err)
			}
			agent.mu.Lock()
			defer agent.mu.Unlock()
			if !reflect.DeepEqual(agent.imageLens, []int{1, 1}) || !strings.Contains(agent.prompts[0], "图片1已附加给 agent") {
				t.Fatalf("image deliveries = %v", agent.imageLens)
			}
			result := engine.store.ItemSnapshot(item.ID)
			if result.ActionPlan != nil || result.SentAt != nil || len(result.AllMessages()) != 0 {
				t.Fatal("private image created an outbound action")
			}
		})
	}
}

func TestConsoleImageQueueSteerKeepsAttachmentsOnce(t *testing.T) {
	engine, _, targetID, queuedID := queueFixture(t)
	server := &Server{engine: engine, config: engine.cfg}
	input, err := server.readConsoleSubmission(httptest.NewRecorder(), consoleUploadRequest(t, "/", "", consoleTestImage(t)))
	if err != nil {
		t.Fatal(err)
	}
	engine.updateItem(queuedID, func(item *InboxItem) { item.Instructions[0].Attachments = input.Attachments })
	for range 2 {
		if err := engine.SteerQueuedConsoleInstruction(queuedID, targetID); err != nil {
			t.Fatal(err)
		}
	}
	target := engine.store.ItemSnapshot(targetID)
	if len(target.Instructions) != 1 || len(imageAttachmentsFromInstructions(target.Instructions)) != 1 {
		t.Fatal("steer duplicated or dropped the image")
	}
	target.DeliveredInstrCount = 1
	if prompt := buildIncomingUserMessage(engine.cfg.Subscriptions[0], target); strings.Contains(prompt, "图片1已附加") {
		t.Fatal("consumed image was advertised again")
	}
	if err := os.Remove(input.Attachments[0].LocalPath); err != nil {
		t.Fatal(err)
	}
	if prompt := formatInstructionForPrompt(target.Instructions[0]); !strings.Contains(prompt, "不可用") || strings.Contains(prompt, "已附加") {
		t.Fatal("missing image was advertised as delivered")
	}
}

func TestConsoleImageDirectSendUsesDurableFileActions(t *testing.T) {
	for _, failSecond := range []bool{false, true} {
		t.Run(fmt.Sprint(failSecond), func(t *testing.T) {
			engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
			calls := filepath.Join(t.TempDir(), "calls")
			bin := filepath.Join(t.TempDir(), "dws")
			failure := ""
			if failSecond {
				failure = `case "$*" in *image_2.png*) echo 'AUTH_PERMISSION_DENIED: synthetic permission rejection' >&2; exit 1 ;; esac`
			}
			script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nif [ \"$1 $2\" = \"profile list\" ]; then\n echo '{\"success\":true,\"primaryProfile\":\"corp-test\",\"profiles\":[{\"corpId\":\"corp-test\",\"status\":\"active\"}]}'\n exit 0\nfi\n%s\necho '{\"success\":true,\"result\":{\"openTaskId\":\"synthetic-task\"}}'\n", calls, failure)
			if err := os.WriteFile(bin, []byte(script), 0755); err != nil {
				t.Fatal(err)
			}
			engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": bin})
			server := mustNewServer(t, "", engine.cfg, engine)
			recorder := httptest.NewRecorder()
			data := consoleTestImage(t)
			server.Handler().ServeHTTP(recorder, consoleUploadRequest(t, "/api/subscriptions/"+sub.ID+"/send", "附图说明", data, data))
			want := http.StatusOK
			if failSecond {
				want = http.StatusConflict
			}
			if recorder.Code != want {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
			var direct *InboxItem
			for _, item := range engine.store.ListInbox() {
				if item.Direct {
					direct = item
				}
			}
			if direct == nil || direct.ActionPlan == nil || !direct.ActionPlanApproved || len(direct.ActionPlan.Actions) != 3 {
				t.Fatal("missing authorized durable plan")
			}
			for index, action := range direct.ActionPlan.Actions[:2] {
				if action.Type != ActionTypeAttachment || action.MediaType != "file" || action.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) || direct.ActionAttempts[index].DeliveryUUID == "" {
					t.Fatalf("image action %d = %#v", index, action)
				}
			}
			if len(direct.ActionPlan.Actions[2].DependsOn) != 1 {
				t.Fatal("text does not wait for images")
			}
			logged, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(logged), "--msg-type file --file-path") != 2 || strings.Contains(string(logged), "--msg-type image") {
				t.Fatalf("wrong file routing: %s", logged)
			}
			if failSecond {
				if !strings.Contains(recorder.Body.String(), `"accepted":true`) || direct.Status == StatusSent || direct.ActionAttempts[0].Status != ActionDeliverySent || strings.Contains(string(logged), "--text") {
					t.Fatal("partial failure was lost or later text was sent")
				}
			} else if direct.Status != StatusSent || direct.SentAt == nil || !strings.Contains(string(logged), "--text") {
				t.Fatal("image+text plan did not complete")
			}
			if uploadedFileCount(t, engine.cfg.Runtime.DataDir) != 2 {
				t.Fatal("accepted image files were removed")
			}
		})
	}
}
