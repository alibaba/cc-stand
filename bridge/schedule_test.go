package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func newScheduleTestEngine(t *testing.T) (*Engine, *dingconfig.Config) {
	t.Helper()
	dir := t.TempDir()
	// 等异步 proactive round 完成，避免 TempDir cleanup 与异步 round 写文件 race
	// (TestScheduleRunCreatesProactiveItemAndHistory 偶发 cleanup: directory not empty)
	t.Cleanup(func() { time.Sleep(500 * time.Millisecond) })
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{
			ID:         "sub_target",
			Name:       "项目群",
			Platform:   "dingtalkdws",
			Source:     dingconfig.SourceConfig{Type: "group", Target: "cid1"},
			SendPolicy: dingconfig.SendPolicyApproval,
		},
		{
			ID:         "sub_self",
			Name:       "我自己",
			OwnerName:  "有怀",
			Platform:   "dingtalkdws",
			Source:     dingconfig.SourceConfig{Type: "user", Target: "u-self"},
			SendPolicy: dingconfig.SendPolicyAuto,
		},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return NewEngine(cfg, store), cfg
}

func newScheduleTestScheduler(t *testing.T) (*ScheduleScheduler, *ScheduleStore, *Engine, *dingconfig.Config) {
	t.Helper()
	engine, cfg := newScheduleTestEngine(t)
	store, err := NewScheduleStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	return NewScheduleScheduler(store, engine, cfg), store, engine, cfg
}

func TestScheduleRunCreatesProactiveItemAndHistory(t *testing.T) {
	scheduler, _, engine, _ := newScheduleTestScheduler(t)
	engine.skipProactiveProcessingForTest = true
	view, err := scheduler.Create(ScheduleCreateRequest{
		CronExpr:   "0 9 * * *",
		TargetType: ScheduleTargetSubscription,
		TargetID:   "sub_target",
		Prompt:     "整理今天进展",
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	res, err := scheduler.Run(context.Background(), view.ID, ScheduleTriggerManual)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if res.Run.Status != ScheduleRunSuccess || res.Run.ItemID == "" {
		t.Fatalf("run = %#v", res.Run)
	}
	item := engine.Store().Item(res.Run.ItemID)
	if item == nil {
		t.Fatalf("item %q not found", res.Run.ItemID)
	}
	if item.Message.Content != "整理今天进展" {
		t.Fatalf("item content = %q", item.Message.Content)
	}
	if len(item.Events) == 0 || item.Events[0].Metadata["schedule_id"] != view.ID {
		t.Fatalf("missing schedule metadata: %+v", item.Events)
	}
	updated := scheduler.store.GetJob(view.ID)
	if updated.LastItemID != item.ID || updated.LastError != "" || updated.LastSuccessAt.IsZero() {
		t.Fatalf("updated job = %#v", updated)
	}
	runs, err := scheduler.Runs(view.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Prompt != "整理今天进展" {
		t.Fatalf("runs = %#v", runs)
	}
}

func TestScheduleRunFailsForDisabledTarget(t *testing.T) {
	scheduler, _, _, cfg := newScheduleTestScheduler(t)
	off := false
	cfg.Subscriptions[0].Enabled = &off
	view, err := scheduler.Create(ScheduleCreateRequest{
		CronExpr:   "0 9 * * *",
		TargetType: ScheduleTargetSubscription,
		TargetID:   "sub_target",
		Prompt:     "整理今天进展",
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := scheduler.Run(context.Background(), view.ID, ScheduleTriggerManual); err == nil {
		t.Fatal("Run() should fail for disabled target")
	}
	updated := scheduler.store.GetJob(view.ID)
	if updated.LastError == "" {
		t.Fatalf("LastError should be set: %#v", updated)
	}
	runs, err := scheduler.Runs(view.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Status != ScheduleRunFailed {
		t.Fatalf("runs = %#v", runs)
	}
}

func TestScheduleManualRunWarnsWhenGloballyPaused(t *testing.T) {
	scheduler, _, engine, cfg := newScheduleTestScheduler(t)
	engine.skipProactiveProcessingForTest = true
	view, err := scheduler.Create(ScheduleCreateRequest{
		CronExpr:   "0 9 * * *",
		TargetType: ScheduleTargetSubscription,
		TargetID:   "sub_target",
		Prompt:     "整理今天进展",
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	cfg.Runtime.SetScheduleEnabled(false)
	res, err := scheduler.Run(context.Background(), view.ID, ScheduleTriggerManual)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if res.Warning == "" {
		t.Fatalf("manual run while paused should include warning: %#v", res)
	}
}

func TestScheduleSelfTargetResolvesAndValidates(t *testing.T) {
	scheduler, _, _, _ := newScheduleTestScheduler(t)
	view, err := scheduler.Create(ScheduleCreateRequest{
		CronExpr:   "0 18 * * *",
		TargetType: ScheduleTargetSelf,
		Prompt:     "检查未处理事项",
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if view.TargetID != "sub_self" {
		t.Fatalf("TargetID = %q, want sub_self", view.TargetID)
	}
}

func TestScheduleValidationRejectsInvalidCronAndPrompt(t *testing.T) {
	scheduler, _, _, _ := newScheduleTestScheduler(t)
	if _, err := scheduler.Create(ScheduleCreateRequest{
		CronExpr:   "bad",
		TargetType: ScheduleTargetSubscription,
		TargetID:   "sub_target",
		Prompt:     "整理",
	}); err == nil {
		t.Fatal("Create should reject invalid cron")
	}
	if _, err := scheduler.Create(ScheduleCreateRequest{
		CronExpr:   "0 9 * * *",
		TargetType: ScheduleTargetSubscription,
		TargetID:   "sub_target",
		Prompt:     strings.Repeat("x", maxSchedulePromptBytes+1),
	}); err == nil {
		t.Fatal("Create should reject oversized prompt")
	}
	if got := scheduler.store.ListJobs(); len(got) != 0 {
		t.Fatalf("invalid creates should not mutate store: %#v", got)
	}
}

func TestScheduleValidationRequiresExactlyOneTimingMode(t *testing.T) {
	scheduler, _, _, _ := newScheduleTestScheduler(t)
	now := time.Date(2026, 7, 15, 10, 0, 0, 0, time.Local)
	scheduler.now = func() time.Time { return now }
	once := now.Add(time.Hour)
	base := ScheduleCreateRequest{
		TargetType: ScheduleTargetSubscription,
		TargetID:   "sub_target",
		Prompt:     "整理",
	}
	for _, req := range []ScheduleCreateRequest{
		base,
		{CronExpr: "0 9 * * *", OnceAt: &once, TargetType: base.TargetType, TargetID: base.TargetID, Prompt: base.Prompt},
		{OnceAt: &now, TargetType: base.TargetType, TargetID: base.TargetID, Prompt: base.Prompt},
	} {
		if _, err := scheduler.Create(req); err == nil {
			t.Fatalf("Create(%#v) should reject timing shape", req)
		}
	}
	if got := scheduler.store.ListJobs(); len(got) != 0 {
		t.Fatalf("invalid timing creates should not mutate store: %#v", got)
	}
}

func TestScheduleValidationRejectsTargetShapes(t *testing.T) {
	scheduler, _, _, cfg := newScheduleTestScheduler(t)
	cases := []ScheduleCreateRequest{
		{CronExpr: "0 9 * * *", TargetType: ScheduleTargetSubscription, Prompt: "整理"},
		{CronExpr: "0 9 * * *", TargetType: "group", TargetID: "sub_target", Prompt: "整理"},
		{CronExpr: "0 9 * * *", TargetType: ScheduleTargetSubscription, TargetID: "sub_target", Prompt: "   "},
		{CronExpr: "0 9 * * *", TargetType: ScheduleTargetSelf, TargetID: "sub_target", Prompt: "整理"},
	}
	for _, req := range cases {
		if _, err := scheduler.Create(req); err == nil {
			t.Fatalf("Create(%#v) should fail", req)
		}
	}

	cfg.Subscriptions = cfg.Subscriptions[:1]
	if _, err := scheduler.Create(ScheduleCreateRequest{
		CronExpr:   "0 9 * * *",
		TargetType: ScheduleTargetSelf,
		Prompt:     "整理",
	}); err == nil {
		t.Fatal("self target should fail when no self subscription exists")
	}
	cfg.Subscriptions = append(cfg.Subscriptions, dingconfig.SubscriptionConfig{
		ID:        "sub_self_a",
		Name:      "我自己 A",
		OwnerName: "有怀",
		Platform:  "dingtalkdws",
		Source:    dingconfig.SourceConfig{Type: "user", Target: "u-a"},
	}, dingconfig.SubscriptionConfig{
		ID:        "sub_self_b",
		Name:      "我自己 B",
		OwnerName: "有怀",
		Platform:  "dingtalkdws",
		Source:    dingconfig.SourceConfig{Type: "user", Target: "u-b"},
	})
	cfg.ApplyDefaults()
	if _, err := scheduler.Create(ScheduleCreateRequest{
		CronExpr:   "0 9 * * *",
		TargetType: ScheduleTargetSelf,
		Prompt:     "整理",
	}); err == nil {
		t.Fatal("self target should fail when multiple self subscriptions exist")
	}
	if got := scheduler.store.ListJobs(); len(got) != 0 {
		t.Fatalf("invalid target creates should not mutate store: %#v", got)
	}
}

func TestScheduleRunsRetainPerJobLimit(t *testing.T) {
	dir := t.TempDir()
	store, err := NewScheduleStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &ScheduleJob{ID: "sch_keep", CronExpr: "0 9 * * *", TargetType: ScheduleTargetSubscription, TargetID: "sub", Prompt: "x", Enabled: true}
	if err := store.AddJob(job); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxScheduleRunsPerJob+5; i++ {
		if err := store.AppendRun(&ScheduleRun{RunID: "run", ScheduleID: job.ID, StartedAt: time.Unix(int64(i), 0)}); err != nil {
			t.Fatal(err)
		}
	}
	runs := store.ListRuns(job.ID, 200)
	if len(runs) != maxScheduleRunsPerJob {
		t.Fatalf("len(runs) = %d", len(runs))
	}
	if !runs[0].StartedAt.After(runs[len(runs)-1].StartedAt) {
		t.Fatalf("runs should be newest first")
	}
	if _, err := os.Stat(filepath.Join(dir, "schedules", "runs.json")); err != nil {
		t.Fatalf("runs file missing: %v", err)
	}
}

func TestScheduleStoreLoadReturnsReadErrors(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "schedules", "jobs.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := NewScheduleStore(dir); err == nil {
		t.Fatal("NewScheduleStore should fail when jobs.json cannot be read")
	}
}

func TestScheduleStoreSaveFailureDoesNotMutateMemory(t *testing.T) {
	store, err := NewScheduleStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	job := &ScheduleJob{ID: "sch_one", CronExpr: "0 9 * * *", TargetType: ScheduleTargetSubscription, TargetID: "sub", Prompt: "x", Enabled: true}
	if err := store.AddJob(job); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(store.jobsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(store.jobsPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := store.AddJob(&ScheduleJob{ID: "sch_two", CronExpr: "0 10 * * *", TargetType: ScheduleTargetSubscription, TargetID: "sub", Prompt: "y", Enabled: true}); err == nil {
		t.Fatal("AddJob should fail when jobs path is not writable")
	}
	if got := store.ListJobs(); len(got) != 1 || got[0].ID != "sch_one" {
		t.Fatalf("AddJob failure mutated memory: %#v", got)
	}
	if _, err := store.UpdateJob("sch_one", func(j *ScheduleJob) error {
		j.Prompt = "changed"
		return nil
	}); err == nil {
		t.Fatal("UpdateJob should fail when jobs path is not writable")
	}
	if got := store.GetJob("sch_one"); got.Prompt != "x" {
		t.Fatalf("UpdateJob failure mutated memory: %#v", got)
	}
	if err := store.DeleteJob("sch_one"); err == nil {
		t.Fatal("DeleteJob should fail when jobs path is not writable")
	}
	if got := store.ListJobs(); len(got) != 1 || got[0].ID != "sch_one" {
		t.Fatalf("DeleteJob failure mutated memory: %#v", got)
	}
}

func TestScheduleStoreOnceAtCopiesAreIsolated(t *testing.T) {
	dir := t.TempDir()
	store, err := NewScheduleStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	original := time.Date(2026, 7, 16, 9, 0, 0, 0, time.Local)
	job := &ScheduleJob{ID: "sch_once", OnceAt: &original, TargetType: ScheduleTargetSubscription, TargetID: "sub", Prompt: "x", Enabled: true}
	if err := store.AddJob(job); err != nil {
		t.Fatal(err)
	}
	run := &ScheduleRun{RunID: "sr_once", ScheduleID: job.ID, OnceAt: &original, StartedAt: original}
	if err := store.AppendRun(run); err != nil {
		t.Fatal(err)
	}

	changed := original.Add(time.Hour)
	*store.GetJob(job.ID).OnceAt = changed
	*store.ListJobs()[0].OnceAt = changed
	*store.ListRuns(job.ID, 10)[0].OnceAt = changed
	if got := store.GetJob(job.ID); got.OnceAt == nil || !got.OnceAt.Equal(original) {
		t.Fatalf("returned jobs leaked OnceAt mutation into store: %#v", got)
	}
	if got := store.ListRuns(job.ID, 10); len(got) != 1 || got[0].OnceAt == nil || !got[0].OnceAt.Equal(original) {
		t.Fatalf("returned runs leaked OnceAt mutation into store: %#v", got)
	}

	updateErr := errors.New("reject update")
	if _, err := store.UpdateJob(job.ID, func(candidate *ScheduleJob) error {
		*candidate.OnceAt = changed
		return updateErr
	}); !errors.Is(err, updateErr) {
		t.Fatalf("UpdateJob() error = %v, want %v", err, updateErr)
	}
	if got := store.GetJob(job.ID); got.OnceAt == nil || !got.OnceAt.Equal(original) {
		t.Fatalf("failed UpdateJob leaked OnceAt mutation into memory: %#v", got)
	}
	reloaded, err := NewScheduleStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.GetJob(job.ID); got.OnceAt == nil || !got.OnceAt.Equal(original) {
		t.Fatalf("failed UpdateJob changed persisted OnceAt: %#v", got)
	}
}

func TestScheduleStoreDeleteJobRestoresRunsWhenJobsSaveFails(t *testing.T) {
	store, err := NewScheduleStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	job := &ScheduleJob{ID: "sch_one", CronExpr: "0 9 * * *", TargetType: ScheduleTargetSubscription, TargetID: "sub", Prompt: "x", Enabled: true}
	if err := store.AddJob(job); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendRun(&ScheduleRun{RunID: "sr_one", ScheduleID: "sch_one", StartedAt: time.Unix(1, 0)}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(store.jobsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(store.jobsPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteJob("sch_one"); err == nil {
		t.Fatal("DeleteJob should fail when jobs path is not writable")
	}
	if got := store.ListJobs(); len(got) != 1 || got[0].ID != "sch_one" {
		t.Fatalf("DeleteJob failure mutated jobs memory: %#v", got)
	}
	if got := store.ListRuns("sch_one", 10); len(got) != 1 || got[0].RunID != "sr_one" {
		t.Fatalf("DeleteJob failure mutated runs memory: %#v", got)
	}
	reloadedRuns := readScheduleRunsFile(t, store.runsPath)
	if len(reloadedRuns) != 1 || reloadedRuns[0].RunID != "sr_one" {
		t.Fatalf("DeleteJob failure should restore runs file, got %#v", reloadedRuns)
	}
}

func readScheduleRunsFile(t *testing.T, path string) []ScheduleRun {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var runs []ScheduleRun
	if err := json.Unmarshal(data, &runs); err != nil {
		t.Fatal(err)
	}
	return runs
}

func TestScheduleStoreAppendRunFailureDoesNotMutateMemory(t *testing.T) {
	store, err := NewScheduleStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AppendRun(&ScheduleRun{RunID: "sr_one", ScheduleID: "sch_one", StartedAt: time.Unix(1, 0)}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(store.runsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(store.runsPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendRun(&ScheduleRun{RunID: "sr_two", ScheduleID: "sch_one", StartedAt: time.Unix(2, 0)}); err == nil {
		t.Fatal("AppendRun should fail when runs path is not writable")
	}
	if got := store.ListRuns("sch_one", 10); len(got) != 1 || got[0].RunID != "sr_one" {
		t.Fatalf("AppendRun failure mutated memory: %#v", got)
	}
}

func TestSchedulePatchDeleteViewStatusAndRuns(t *testing.T) {
	scheduler, _, _, _ := newScheduleTestScheduler(t)
	fake := newFakeScheduleRunner()
	scheduler.SetRunnerForTest(fake)
	view, err := scheduler.Create(ScheduleCreateRequest{
		CronExpr:    "0 9 * * *",
		TargetType:  ScheduleTargetSubscription,
		TargetID:    "sub_target",
		Prompt:      "整理今天进展",
		Description: "每日整理",
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if got, err := scheduler.View(view.ID); err != nil || got.DisabledReason != "daemon_stopped" {
		t.Fatalf("View before start = %#v, err=%v", got, err)
	}
	if err := scheduler.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if !fake.started || len(fake.funcs) != 1 {
		t.Fatalf("Start should register enabled job: started=%v funcs=%d", fake.started, len(fake.funcs))
	}
	if _, err := scheduler.store.UpdateJob(view.ID, func(job *ScheduleJob) error {
		job.LastError = "old error"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	disabled := false
	nextPrompt := "更新整理"
	nextDesc := strings.Repeat("长", maxScheduleDescRunes+5)
	patched, err := scheduler.Patch(view.ID, SchedulePatchRequest{
		Prompt:      &nextPrompt,
		Description: &nextDesc,
		Enabled:     &disabled,
	})
	if err != nil {
		t.Fatalf("Patch disable error = %v", err)
	}
	if patched.Enabled || patched.DisabledReason != "job_disabled" || patched.LastError != "" {
		t.Fatalf("patched disabled view = %#v", patched)
	}
	if len([]rune(patched.Description)) != maxScheduleDescRunes {
		t.Fatalf("description should be trimmed to %d runes, got %d", maxScheduleDescRunes, len([]rune(patched.Description)))
	}
	if len(fake.funcs) != 0 {
		t.Fatalf("disabled patch should remove cron entry, funcs=%d", len(fake.funcs))
	}
	enabled := true
	patched, err = scheduler.Patch(view.ID, SchedulePatchRequest{Enabled: &enabled})
	if err != nil {
		t.Fatalf("Patch enable error = %v", err)
	}
	if patched.DisabledReason != "" || patched.NextRunAt == nil {
		t.Fatalf("patched enabled view = %#v", patched)
	}
	st := scheduler.Status(true)
	if st.Total != 1 || st.ActiveJobs != 1 || st.DisabledJobs != 0 || st.NextScheduleID != view.ID {
		t.Fatalf("status = %#v", st)
	}
	if err := scheduler.store.AppendRun(&ScheduleRun{RunID: "sr_one", ScheduleID: view.ID, StartedAt: time.Unix(10, 0)}); err != nil {
		t.Fatal(err)
	}
	if runs, err := scheduler.Runs(view.ID, 0); err != nil || len(runs) != 1 {
		t.Fatalf("Runs = %#v, err=%v", runs, err)
	}
	if err := scheduler.Delete(view.ID); err != nil {
		t.Fatalf("Delete error = %v", err)
	}
	if len(fake.funcs) != 0 || len(scheduler.store.ListJobs()) != 0 {
		t.Fatalf("Delete should remove job and cron entry: jobs=%#v funcs=%d", scheduler.store.ListJobs(), len(fake.funcs))
	}
	if _, err := scheduler.Runs(view.ID, 1); err == nil {
		t.Fatal("Runs should fail after schedule delete")
	}
	if _, err := scheduler.View(view.ID); err == nil {
		t.Fatal("View should fail after schedule delete")
	}
}

func TestScheduleDisabledReasonsForTargets(t *testing.T) {
	scheduler, store, _, cfg := newScheduleTestScheduler(t)
	valid := &ScheduleJob{ID: "sch_valid", CronExpr: "0 9 * * *", TargetType: ScheduleTargetSubscription, TargetID: "sub_target", Prompt: "x", Enabled: true}
	if err := store.AddJob(valid); err != nil {
		t.Fatal(err)
	}
	cfg.Runtime.SetScheduleEnabled(false)
	if got := scheduler.DisabledReason(valid); got != "global_paused" {
		t.Fatalf("DisabledReason with global pause = %q", got)
	}
	cfg.Runtime.SetScheduleEnabled(true)
	off := false
	cfg.Subscriptions[1].Enabled = &off
	missing := &ScheduleJob{ID: "sch_missing", CronExpr: "0 9 * * *", TargetType: ScheduleTargetSubscription, TargetID: "sub_missing", Prompt: "x", Enabled: true}
	targetDisabled := &ScheduleJob{ID: "sch_target_disabled", CronExpr: "0 9 * * *", TargetType: ScheduleTargetSubscription, TargetID: "sub_self", Prompt: "x", Enabled: true}
	targetInvalid := &ScheduleJob{ID: "sch_target_invalid", CronExpr: "0 9 * * *", TargetType: ScheduleTargetSelf, TargetID: "sub_target", Prompt: "x", Enabled: true}
	for _, job := range []*ScheduleJob{missing, targetDisabled, targetInvalid} {
		if err := store.AddJob(job); err != nil {
			t.Fatal(err)
		}
	}
	scheduler.SetRunnerForTest(newFakeScheduleRunner())
	if err := scheduler.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	cases := map[*ScheduleJob]string{
		missing:        "target_missing",
		targetDisabled: "target_disabled",
		targetInvalid:  "target_invalid",
	}
	for job, want := range cases {
		if got := scheduler.DisabledReason(job); got != want {
			t.Fatalf("DisabledReason(%s) = %q, want %q", job.ID, got, want)
		}
	}
}

type fakeScheduleRunner struct {
	funcs   map[scheduleEntryID]func()
	next    map[scheduleEntryID]time.Time
	once    map[scheduleEntryID]bool
	missed  map[scheduleEntryID]func(time.Time)
	nextID  scheduleEntryID
	started bool
}

func newFakeScheduleRunner() *fakeScheduleRunner {
	return &fakeScheduleRunner{funcs: map[scheduleEntryID]func(){}, next: map[scheduleEntryID]time.Time{}, once: map[scheduleEntryID]bool{}, missed: map[scheduleEntryID]func(time.Time){}}
}

func (r *fakeScheduleRunner) Start() { r.started = true }
func (r *fakeScheduleRunner) Stop() {
	r.started = false
	r.funcs = map[scheduleEntryID]func(){}
	r.next = map[scheduleEntryID]time.Time{}
	r.once = map[scheduleEntryID]bool{}
	r.missed = map[scheduleEntryID]func(time.Time){}
}
func (r *fakeScheduleRunner) AddFunc(_ string, fn func()) (scheduleEntryID, error) {
	r.nextID++
	r.funcs[r.nextID] = fn
	r.next[r.nextID] = time.Date(2026, 7, 9, 9, 0, 0, 0, time.Local)
	return r.nextID, nil
}
func (r *fakeScheduleRunner) AddOnce(at time.Time, fn func(), missed func(time.Time)) scheduleEntryID {
	r.nextID++
	r.funcs[r.nextID] = fn
	r.next[r.nextID] = at
	r.once[r.nextID] = true
	r.missed[r.nextID] = missed
	return r.nextID
}
func (r *fakeScheduleRunner) Remove(id scheduleEntryID) {
	delete(r.funcs, id)
	delete(r.next, id)
	delete(r.once, id)
	delete(r.missed, id)
}
func (r *fakeScheduleRunner) Miss(id scheduleEntryID, now time.Time) {
	if missed := r.missed[id]; missed != nil {
		r.Remove(id)
		missed(now)
	}
}
func (r *fakeScheduleRunner) NextRun(id scheduleEntryID) time.Time {
	return r.next[id]
}
func (r *fakeScheduleRunner) Trigger(id scheduleEntryID) {
	if fn := r.funcs[id]; fn != nil {
		if r.once[id] {
			r.Remove(id)
		}
		fn()
	}
}

func TestScheduleOnceAutomaticRunConsumesBeforeSuccess(t *testing.T) {
	scheduler, _, engine, _ := newScheduleTestScheduler(t)
	engine.skipProactiveProcessingForTest = true
	now := time.Date(2026, 7, 15, 10, 0, 0, 0, time.Local)
	scheduler.now = func() time.Time { return now }
	fake := newFakeScheduleRunner()
	scheduler.SetRunnerForTest(fake)
	once := now.Add(time.Hour)
	view, err := scheduler.Create(ScheduleCreateRequest{
		OnceAt: &once, TargetType: ScheduleTargetSubscription, TargetID: "sub_target", Prompt: "自动整理一次",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := scheduler.Start(); err != nil {
		t.Fatal(err)
	}
	entryID := scheduler.entries[view.ID]
	now = once
	fake.Trigger(entryID)
	job := scheduler.store.GetJob(view.ID)
	if job.Enabled || job.LastItemID == "" || job.LastSuccessAt.IsZero() {
		t.Fatalf("one-time success should persist disabled state and result: %#v", job)
	}
	runs, err := scheduler.Runs(view.ID, 10)
	if err != nil || len(runs) != 1 || runs[0].Status != ScheduleRunSuccess || runs[0].OnceAt == nil {
		t.Fatalf("runs = %#v, err=%v", runs, err)
	}
	fake.Trigger(entryID)
	if got, _ := scheduler.Runs(view.ID, 10); len(got) != 1 {
		t.Fatalf("one-time callback ran more than once: %#v", got)
	}
}

func TestScheduleOnceRegisteredTimerLateness(t *testing.T) {
	for _, tc := range []struct {
		name     string
		delay    time.Duration
		wantRuns int
		wantItem bool
	}{
		{name: "past grace is missed", delay: time.Hour},
		{name: "within grace runs", delay: onceAutomaticRunGrace, wantRuns: 1, wantItem: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scheduler, store, engine, _ := newScheduleTestScheduler(t)
			engine.skipProactiveProcessingForTest = true
			now := time.Date(2026, 7, 15, 10, 0, 0, 0, time.Local)
			scheduler.now = func() time.Time { return now }
			fake := newFakeScheduleRunner()
			scheduler.SetRunnerForTest(fake)
			once := now.Add(time.Hour)
			view, err := scheduler.Create(ScheduleCreateRequest{
				OnceAt: &once, TargetType: ScheduleTargetSubscription, TargetID: "sub_target", Prompt: "延迟回调",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := scheduler.Start(); err != nil {
				t.Fatal(err)
			}
			entryID := scheduler.entries[view.ID]
			if next := fake.NextRun(entryID); !next.Equal(once) {
				t.Fatalf("registered next run = %v, want %v", next, once)
			}
			now = once.Add(tc.delay)
			fake.Trigger(entryID)

			job := store.GetJob(view.ID)
			if job.Enabled {
				t.Fatalf("late one-time job was not consumed: %#v", job)
			}
			runs := store.ListRuns(view.ID, 10)
			if len(runs) != tc.wantRuns {
				t.Fatalf("late one-time runs = %#v, want %d", runs, tc.wantRuns)
			}
			if tc.wantItem {
				if job.LastItemID == "" || job.LastRunAt.IsZero() {
					t.Fatalf("within-grace callback did not run: %#v", job)
				}
			} else {
				if job.LastItemID != "" || !job.LastRunAt.IsZero() {
					t.Fatalf("past-grace callback was backfilled: %#v", job)
				}
				if items := engine.Store().ListInbox(); len(items) != 0 {
					t.Fatalf("past-grace callback created proactive items: %#v", items)
				}
			}
		})
	}
}

func TestOnceScheduleMarksFirstPastNextAsMissed(t *testing.T) {
	at := time.Date(2026, 7, 15, 11, 0, 0, 0, time.Local)
	var missedAt time.Time
	schedule := &onceSchedule{at: at, missed: func(now time.Time) { missedAt = now }}
	now := at.Add(time.Nanosecond)
	if next := schedule.Next(now); !next.IsZero() {
		t.Fatalf("first past Next = %v, want zero", next)
	}
	if !missedAt.Equal(now) {
		t.Fatalf("missed callback time = %v, want %v", missedAt, now)
	}
	if next := schedule.Next(at); !next.IsZero() {
		t.Fatalf("second Next = %v, want zero", next)
	}
	future := &onceSchedule{at: at}
	if next := future.Next(at.Add(-time.Nanosecond)); !next.Equal(at) {
		t.Fatalf("future Next = %v, want %v", next, at)
	}
}

type missOnceOnStartRunner struct {
	at     time.Time
	missed func(time.Time)
}

func (r *missOnceOnStartRunner) Start() {
	if r.missed != nil {
		r.missed(r.at.Add(time.Nanosecond))
	}
}
func (r *missOnceOnStartRunner) Stop() {}
func (r *missOnceOnStartRunner) AddFunc(string, func()) (scheduleEntryID, error) {
	return 1, nil
}
func (r *missOnceOnStartRunner) AddOnce(at time.Time, _ func(), missed func(time.Time)) scheduleEntryID {
	r.at = at
	r.missed = missed
	return 1
}
func (r *missOnceOnStartRunner) Remove(scheduleEntryID) {}
func (r *missOnceOnStartRunner) NextRun(scheduleEntryID) time.Time {
	return time.Time{}
}

func TestScheduleOnceCrossesBoundaryBeforeRunnerStartIsNotBackfilled(t *testing.T) {
	scheduler, store, engine, _ := newScheduleTestScheduler(t)
	engine.skipProactiveProcessingForTest = true
	now := time.Date(2026, 7, 15, 10, 0, 0, 0, time.Local)
	scheduler.now = func() time.Time { return now }
	scheduler.SetRunnerForTest(&missOnceOnStartRunner{})
	once := now.Add(time.Hour)
	view, err := scheduler.Create(ScheduleCreateRequest{
		OnceAt: &once, TargetType: ScheduleTargetSubscription, TargetID: "sub_target", Prompt: "不应补跑",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := scheduler.Start(); err != nil {
		t.Fatal(err)
	}
	job := store.GetJob(view.ID)
	if job.Enabled || !job.LastRunAt.IsZero() || job.LastItemID != "" {
		t.Fatalf("cross-boundary once should be disabled without running: %#v", job)
	}
	if runs := store.ListRuns(view.ID, 10); len(runs) != 0 {
		t.Fatalf("cross-boundary once wrote history: %#v", runs)
	}
}

func TestScheduleOnceAutomaticRunConsumesBeforeFailure(t *testing.T) {
	scheduler, _, _, cfg := newScheduleTestScheduler(t)
	now := time.Date(2026, 7, 15, 10, 0, 0, 0, time.Local)
	scheduler.now = func() time.Time { return now }
	fake := newFakeScheduleRunner()
	scheduler.SetRunnerForTest(fake)
	once := now.Add(time.Hour)
	off := false
	cfg.Subscriptions[0].Enabled = &off
	disabledView, err := scheduler.Create(ScheduleCreateRequest{
		OnceAt: &once, TargetType: ScheduleTargetSubscription, TargetID: "sub_target", Prompt: "目标已禁用",
	})
	if err != nil {
		t.Fatal(err)
	}
	missingView, err := scheduler.Create(ScheduleCreateRequest{
		OnceAt: &once, TargetType: ScheduleTargetSubscription, TargetID: "sub_self", Prompt: "目标已删除",
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Subscriptions = cfg.Subscriptions[:1]
	if err := scheduler.Start(); err != nil {
		t.Fatal(err)
	}
	if _, ok := scheduler.entries[disabledView.ID]; !ok {
		t.Fatal("future once with disabled target was not registered")
	}
	if _, ok := scheduler.entries[missingView.ID]; !ok {
		t.Fatal("future once with missing target was not registered")
	}
	now = once
	for _, view := range []*ScheduleView{disabledView, missingView} {
		fake.Trigger(scheduler.entries[view.ID])
		job := scheduler.store.GetJob(view.ID)
		if job.Enabled || job.LastError == "" {
			t.Fatalf("one-time failure should remain consumed with error: %#v", job)
		}
		runs, err := scheduler.Runs(view.ID, 10)
		if err != nil || len(runs) != 1 || runs[0].Status != ScheduleRunFailed {
			t.Fatalf("runs = %#v, err=%v", runs, err)
		}
	}
	reloaded, err := NewScheduleStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, view := range []*ScheduleView{disabledView, missingView} {
		if persisted := reloaded.GetJob(view.ID); persisted == nil || persisted.Enabled {
			t.Fatalf("failed one-time run was not persisted disabled: %#v", persisted)
		}
	}
}

func TestScheduleOnceConsumedSnapshotSurvivesConcurrentPatch(t *testing.T) {
	scheduler, _, engine, _ := newScheduleTestScheduler(t)
	engine.skipProactiveProcessingForTest = true
	now := time.Date(2026, 7, 15, 10, 0, 0, 0, time.Local)
	scheduler.now = func() time.Time { return now }
	fake := newFakeScheduleRunner()
	scheduler.SetRunnerForTest(fake)
	oldOnce := now.Add(time.Hour)
	view, err := scheduler.Create(ScheduleCreateRequest{
		OnceAt: &oldOnce, TargetType: ScheduleTargetSubscription, TargetID: "sub_target", Prompt: "旧提示",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := scheduler.Start(); err != nil {
		t.Fatal(err)
	}
	oldEntry := scheduler.entries[view.ID]
	consumed := make(chan struct{})
	release := make(chan struct{})
	scheduler.afterOnceConsumedForTest = func() {
		close(consumed)
		<-release
	}
	now = oldOnce
	done := make(chan struct{})
	go func() {
		fake.Trigger(oldEntry)
		close(done)
	}()
	select {
	case <-consumed:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("timed out waiting for one-time job consumption")
	}

	newOnce := oldOnce.Add(time.Hour)
	newPrompt := "新提示"
	enabled := true
	patched, err := scheduler.Patch(view.ID, SchedulePatchRequest{OnceAt: &newOnce, Prompt: &newPrompt, Enabled: &enabled})
	if err != nil {
		t.Fatal(err)
	}
	newEntry := scheduler.entries[view.ID]
	if newEntry == oldEntry || !patched.Enabled || patched.OnceAt == nil || !patched.OnceAt.Equal(newOnce) {
		t.Fatalf("patched future once = %#v, old entry=%d new entry=%d", patched.ScheduleJob, oldEntry, newEntry)
	}
	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for consumed callback completion")
	}
	scheduler.afterOnceConsumedForTest = nil

	runs, err := scheduler.Runs(view.ID, 10)
	if err != nil || len(runs) != 1 || runs[0].Prompt != "旧提示" {
		t.Fatalf("old callback runs = %#v, err=%v", runs, err)
	}
	if item := engine.Store().Item(runs[0].ItemID); item == nil || item.Message.Content != "旧提示" {
		t.Fatalf("old callback item = %#v", item)
	}
	current := scheduler.store.GetJob(view.ID)
	if !current.Enabled || current.OnceAt == nil || !current.OnceAt.Equal(newOnce) || current.Prompt != newPrompt || !current.LastRunAt.IsZero() || current.LastItemID != "" {
		t.Fatalf("old completion overwrote new definition: %#v", current)
	}

	now = newOnce
	fake.Trigger(newEntry)
	current = scheduler.store.GetJob(view.ID)
	if current.Enabled || current.LastItemID == "" {
		t.Fatalf("new future once did not run: %#v", current)
	}
	runs, err = scheduler.Runs(view.ID, 10)
	if err != nil || len(runs) != 2 || runs[0].Prompt != newPrompt {
		t.Fatalf("all runs = %#v, err=%v", runs, err)
	}
}

func TestScheduleQueuedOnceCallbackDoesNotRunCronReplacement(t *testing.T) {
	scheduler, _, engine, _ := newScheduleTestScheduler(t)
	engine.skipProactiveProcessingForTest = true
	now := time.Date(2026, 7, 15, 10, 0, 0, 0, time.Local)
	scheduler.now = func() time.Time { return now }
	fake := newFakeScheduleRunner()
	scheduler.SetRunnerForTest(fake)
	once := now.Add(time.Hour)
	view, err := scheduler.Create(ScheduleCreateRequest{
		OnceAt: &once, TargetType: ScheduleTargetSubscription, TargetID: "sub_target", Prompt: "旧 once",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := scheduler.Start(); err != nil {
		t.Fatal(err)
	}
	oldEntry := scheduler.entries[view.ID]
	queuedOnce := fake.funcs[oldEntry]
	if queuedOnce == nil {
		t.Fatal("once callback was not registered")
	}

	newCron := "0 12 * * *"
	newPrompt := "新 cron"
	patched, err := scheduler.Patch(view.ID, SchedulePatchRequest{CronExpr: &newCron, Prompt: &newPrompt})
	if err != nil {
		t.Fatal(err)
	}
	newEntry := scheduler.entries[view.ID]
	now = once
	queuedOnce()
	if runs, err := scheduler.Runs(view.ID, 10); err != nil || len(runs) != 0 {
		t.Fatalf("queued once ran cron replacement: runs=%#v err=%v", runs, err)
	}
	current := scheduler.store.GetJob(view.ID)
	if !current.Enabled || current.OnceAt != nil || current.CronExpr != newCron || current.Prompt != newPrompt || !current.LastRunAt.IsZero() || current.LastItemID != "" {
		t.Fatalf("queued once mutated cron replacement: %#v", current)
	}
	if !patched.Enabled || patched.OnceAt != nil || patched.CronExpr != newCron {
		t.Fatalf("patched cron = %#v", patched.ScheduleJob)
	}

	fake.Trigger(newEntry)
	runs, err := scheduler.Runs(view.ID, 10)
	if err != nil || len(runs) != 1 || runs[0].Prompt != newPrompt {
		t.Fatalf("replacement cron runs=%#v err=%v", runs, err)
	}
}

func TestScheduleQueuedCronCallbackDoesNotRunFutureOnce(t *testing.T) {
	scheduler, _, engine, _ := newScheduleTestScheduler(t)
	engine.skipProactiveProcessingForTest = true
	now := time.Date(2026, 7, 15, 10, 0, 0, 0, time.Local)
	scheduler.now = func() time.Time { return now }
	fake := newFakeScheduleRunner()
	scheduler.SetRunnerForTest(fake)
	view, err := scheduler.Create(ScheduleCreateRequest{
		CronExpr: "0 9 * * *", TargetType: ScheduleTargetSubscription, TargetID: "sub_target", Prompt: "旧 cron",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := scheduler.Start(); err != nil {
		t.Fatal(err)
	}
	oldEntry := scheduler.entries[view.ID]
	queuedCron := fake.funcs[oldEntry]
	if queuedCron == nil {
		t.Fatal("cron callback was not registered")
	}

	newOnce := now.Add(time.Hour)
	newPrompt := "新 once"
	patched, err := scheduler.Patch(view.ID, SchedulePatchRequest{OnceAt: &newOnce, Prompt: &newPrompt})
	if err != nil {
		t.Fatal(err)
	}
	newEntry := scheduler.entries[view.ID]
	queuedCron()
	if runs, err := scheduler.Runs(view.ID, 10); err != nil || len(runs) != 0 {
		t.Fatalf("queued cron ran future once: runs=%#v err=%v", runs, err)
	}
	current := scheduler.store.GetJob(view.ID)
	if !current.Enabled || current.OnceAt == nil || !current.OnceAt.Equal(newOnce) || current.Prompt != newPrompt || !current.LastRunAt.IsZero() || current.LastItemID != "" {
		t.Fatalf("queued cron mutated future once: %#v", current)
	}
	if !patched.Enabled || patched.OnceAt == nil || !patched.OnceAt.Equal(newOnce) {
		t.Fatalf("patched future once = %#v", patched.ScheduleJob)
	}

	now = newOnce
	fake.Trigger(newEntry)
	current = scheduler.store.GetJob(view.ID)
	if current.Enabled || current.LastItemID == "" {
		t.Fatalf("future once did not run exactly once: %#v", current)
	}
	runs, err := scheduler.Runs(view.ID, 10)
	if err != nil || len(runs) != 1 || runs[0].Prompt != newPrompt {
		t.Fatalf("future once runs=%#v err=%v", runs, err)
	}
}

func TestScheduleOncePreconsumeFailureDoesNotRun(t *testing.T) {
	scheduler, store, engine, _ := newScheduleTestScheduler(t)
	engine.skipProactiveProcessingForTest = true
	now := time.Date(2026, 7, 15, 10, 0, 0, 0, time.Local)
	scheduler.now = func() time.Time { return now }
	fake := newFakeScheduleRunner()
	scheduler.SetRunnerForTest(fake)
	once := now.Add(time.Hour)
	view, err := scheduler.Create(ScheduleCreateRequest{
		OnceAt: &once, TargetType: ScheduleTargetSubscription, TargetID: "sub_target", Prompt: "不得执行",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := scheduler.Start(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(store.jobsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(store.jobsPath, 0o755); err != nil {
		t.Fatal(err)
	}
	now = once
	fake.Trigger(scheduler.entries[view.ID])
	job := store.GetJob(view.ID)
	if !job.Enabled || !job.LastRunAt.IsZero() {
		t.Fatalf("failed preconsume should leave in-memory job unrun: %#v", job)
	}
	if runs := store.ListRuns(view.ID, 10); len(runs) != 0 {
		t.Fatalf("failed preconsume should not write run history: %#v", runs)
	}
}

func TestScheduleStartContinuesAfterExpiredOnceConsumeFailure(t *testing.T) {
	scheduler, store, engine, _ := newScheduleTestScheduler(t)
	engine.skipProactiveProcessingForTest = true
	now := time.Date(2026, 7, 15, 10, 0, 0, 0, time.Local)
	scheduler.now = func() time.Time { return now }
	fake := newFakeScheduleRunner()
	scheduler.SetRunnerForTest(fake)
	once := now.Add(time.Hour)
	expired, err := scheduler.Create(ScheduleCreateRequest{
		OnceAt: &once, TargetType: ScheduleTargetSubscription, TargetID: "sub_target", Prompt: "已过期",
	})
	if err != nil {
		t.Fatal(err)
	}
	cronJob, err := scheduler.Create(ScheduleCreateRequest{
		CronExpr: "0 9 * * *", TargetType: ScheduleTargetSubscription, TargetID: "sub_target", Prompt: "cron 继续运行",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(store.jobsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(store.jobsPath, 0o755); err != nil {
		t.Fatal(err)
	}
	now = once.Add(time.Minute)
	if err := scheduler.Start(); err != nil {
		t.Fatalf("Start should continue after expired once consume failure: %v", err)
	}
	if job := store.GetJob(expired.ID); job == nil || !job.Enabled || !job.LastRunAt.IsZero() {
		t.Fatalf("failed expired consume mutated job: %#v", job)
	}
	if _, ok := scheduler.entries[expired.ID]; ok {
		t.Fatal("expired once with failed consume was registered")
	}
	cronEntry, ok := scheduler.entries[cronJob.ID]
	if !ok {
		t.Fatal("cron job was not registered after expired once consume failure")
	}
	if err := scheduler.Reschedule(store.GetJob(expired.ID)); err != nil {
		t.Fatalf("Reschedule should safely ignore expired consume failure: %v", err)
	}
	if _, ok := scheduler.entries[expired.ID]; ok {
		t.Fatal("Reschedule registered expired once after consume failure")
	}
	fake.Trigger(cronEntry)
	runs, err := scheduler.Runs(cronJob.ID, 10)
	if err != nil || len(runs) != 1 || runs[0].Status != ScheduleRunSuccess {
		t.Fatalf("cron did not trigger after consume failure: runs=%#v err=%v", runs, err)
	}
}

func TestScheduleOnceManualRunDoesNotConsumeFutureTrigger(t *testing.T) {
	scheduler, _, engine, _ := newScheduleTestScheduler(t)
	engine.skipProactiveProcessingForTest = true
	now := time.Date(2026, 7, 15, 10, 0, 0, 0, time.Local)
	scheduler.now = func() time.Time { return now }
	fake := newFakeScheduleRunner()
	scheduler.SetRunnerForTest(fake)
	once := now.Add(time.Hour)
	view, err := scheduler.Create(ScheduleCreateRequest{
		OnceAt: &once, TargetType: ScheduleTargetSubscription, TargetID: "sub_target", Prompt: "手动检查",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := scheduler.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := scheduler.Run(context.Background(), view.ID, ScheduleTriggerManual); err != nil {
		t.Fatal(err)
	}
	if job := scheduler.store.GetJob(view.ID); !job.Enabled {
		t.Fatalf("manual run consumed future one-time trigger: %#v", job)
	}
	if next := scheduler.NextRun(view.ID); !next.Equal(once) {
		t.Fatalf("next run = %v, want %v", next, once)
	}
}

func TestScheduleOnceExpiredOnRestartIsNotBackfilled(t *testing.T) {
	scheduler, store, engine, cfg := newScheduleTestScheduler(t)
	createdAt := time.Date(2026, 7, 15, 10, 0, 0, 0, time.Local)
	scheduler.now = func() time.Time { return createdAt }
	once := createdAt.Add(time.Hour)
	view, err := scheduler.Create(ScheduleCreateRequest{
		OnceAt: &once, TargetType: ScheduleTargetSubscription, TargetID: "sub_target", Prompt: "已错过",
	})
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewScheduleScheduler(store, engine, cfg)
	restarted.now = func() time.Time { return once.Add(time.Minute) }
	fake := newFakeScheduleRunner()
	restarted.SetRunnerForTest(fake)
	if err := restarted.Start(); err != nil {
		t.Fatal(err)
	}
	if len(fake.funcs) != 0 || len(store.ListRuns(view.ID, 10)) != 0 {
		t.Fatalf("expired one-time job was backfilled: funcs=%d runs=%#v", len(fake.funcs), store.ListRuns(view.ID, 10))
	}
	job := store.GetJob(view.ID)
	if job.Enabled || !job.LastRunAt.IsZero() {
		t.Fatalf("expired one-time job should be disabled without a run: %#v", job)
	}
}

func TestScheduleOnceConcurrentCallbacksOnlyConsumeOnce(t *testing.T) {
	scheduler, _, engine, _ := newScheduleTestScheduler(t)
	engine.skipProactiveProcessingForTest = true
	now := time.Date(2026, 7, 15, 10, 0, 0, 0, time.Local)
	scheduler.now = func() time.Time { return now }
	once := now.Add(time.Hour)
	view, err := scheduler.Create(ScheduleCreateRequest{
		OnceAt: &once, TargetType: ScheduleTargetSubscription, TargetID: "sub_target", Prompt: "只执行一次",
	})
	if err != nil {
		t.Fatal(err)
	}
	now = once
	start := make(chan struct{})
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			errs <- scheduler.runAutomaticOnce(view.ID)
		}()
	}
	close(start)
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("runAutomaticOnce() error = %v", err)
		}
	}
	runs, err := scheduler.Runs(view.ID, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("concurrent callbacks produced runs=%#v, err=%v", runs, err)
	}
}

type callbackOnStopRunner struct {
	fn   func()
	next time.Time
}

func (r *callbackOnStopRunner) Start() {}
func (r *callbackOnStopRunner) Stop() {
	if r.fn != nil {
		r.fn()
	}
}
func (r *callbackOnStopRunner) AddFunc(_ string, fn func()) (scheduleEntryID, error) {
	r.fn = fn
	return 1, nil
}
func (r *callbackOnStopRunner) AddOnce(at time.Time, fn func(), _ func(time.Time)) scheduleEntryID {
	r.fn = fn
	r.next = at
	return 1
}
func (r *callbackOnStopRunner) Remove(scheduleEntryID) {}
func (r *callbackOnStopRunner) NextRun(scheduleEntryID) time.Time {
	return r.next
}

func TestScheduleOnceStopRaceDoesNotDeadlock(t *testing.T) {
	scheduler, _, engine, _ := newScheduleTestScheduler(t)
	engine.skipProactiveProcessingForTest = true
	now := time.Date(2026, 7, 15, 10, 0, 0, 0, time.Local)
	scheduler.now = func() time.Time { return now }
	runner := &callbackOnStopRunner{}
	scheduler.SetRunnerForTest(runner)
	once := now.Add(time.Hour)
	if _, err := scheduler.Create(ScheduleCreateRequest{
		OnceAt: &once, TargetType: ScheduleTargetSubscription, TargetID: "sub_target", Prompt: "停止竞态",
	}); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.Start(); err != nil {
		t.Fatal(err)
	}
	now = once
	done := make(chan struct{})
	go func() {
		scheduler.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop deadlocked with a one-time callback")
	}
}

func TestScheduleStoreLoadsLegacyCronJobs(t *testing.T) {
	dir := t.TempDir()
	schedulesDir := filepath.Join(dir, "schedules")
	if err := os.MkdirAll(schedulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := `[{"id":"sch_legacy","cron_expr":"0 9 * * *","target_type":"subscription","target_id":"sub_target","prompt":"整理","enabled":true}]`
	if err := os.WriteFile(filepath.Join(schedulesDir, "jobs.json"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := NewScheduleStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	engine, cfg := newScheduleTestEngine(t)
	scheduler := NewScheduleScheduler(store, engine, cfg)
	fake := newFakeScheduleRunner()
	scheduler.SetRunnerForTest(fake)
	if err := scheduler.Start(); err != nil {
		t.Fatal(err)
	}
	job := store.GetJob("sch_legacy")
	if job == nil || job.CronExpr != "0 9 * * *" || job.OnceAt != nil || len(fake.funcs) != 1 {
		t.Fatalf("legacy cron job = %#v, funcs=%d", job, len(fake.funcs))
	}
}

func TestScheduleSchedulerAutomaticTriggerWithFakeRunner(t *testing.T) {
	scheduler, _, engine, _ := newScheduleTestScheduler(t)
	engine.skipProactiveProcessingForTest = true
	fake := newFakeScheduleRunner()
	scheduler.SetRunnerForTest(fake)
	view, err := scheduler.Create(ScheduleCreateRequest{
		CronExpr:   "0 9 * * *",
		TargetType: ScheduleTargetSubscription,
		TargetID:   "sub_target",
		Prompt:     "自动整理",
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := scheduler.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if !fake.started {
		t.Fatal("fake runner should be started")
	}
	entryID := scheduler.entries[view.ID]
	fake.Trigger(entryID)
	updated := scheduler.store.GetJob(view.ID)
	if updated.LastItemID == "" {
		t.Fatalf("automatic trigger did not create item: %#v", updated)
	}
	if item := engine.Store().Item(updated.LastItemID); item == nil || item.Message.Content != "自动整理" {
		t.Fatalf("created item mismatch: %#v", item)
	}
	scheduler.Stop()
	fake.Trigger(entryID)
	if got := scheduler.store.GetJob(view.ID).LastItemID; got != updated.LastItemID {
		t.Fatalf("trigger after stop changed item: %q -> %q", updated.LastItemID, got)
	}
}

func TestScheduleAPIUsesCurrentServerSchedulerForPauseResume(t *testing.T) {
	engine, cfg := newScheduleTestEngine(t)
	// This test exercises scheduler lifecycle only. Use a fake DWS binary so the
	// in-process daemon cannot issue real DWS requests during the race suite.
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBin(t)})
	cfgPath := filepath.Join(cfg.Runtime.DataDir, "config.yaml")
	if err := dingconfig.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	server := mustNewServer(t, cfgPath, cfg, engine)
	fake := newFakeScheduleRunner()
	server.schedules.SetRunnerForTest(fake)
	ts := httptest.NewServer(server.Handler())
	defer ts.Close()

	body := map[string]any{
		"cron_expr":   "0 9 * * *",
		"target_type": ScheduleTargetSubscription,
		"target_id":   cfg.Subscriptions[0].ID,
		"prompt":      "整理进展",
	}
	data, _ := json.Marshal(body)
	resp, err := http.Post(ts.URL+"/api/schedules", "application/json", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	server.daemonMu.Lock()
	server.daemonRunning = true
	server.daemonMu.Unlock()
	if err := server.schedules.Start(); err != nil {
		t.Fatalf("schedule Start() error = %v", err)
	}
	defer func() {
		server.schedules.Stop()
		server.daemonMu.Lock()
		server.daemonRunning = false
		server.daemonMu.Unlock()
	}()
	if !fake.started || len(fake.funcs) != 1 {
		t.Fatalf("schedule should be registered in server scheduler: started=%v funcs=%d", fake.started, len(fake.funcs))
	}
	resp, err = http.Post(ts.URL+"/api/schedules/pause", "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pause status = %d", resp.StatusCode)
	}
	if fake.started || len(fake.funcs) != 0 {
		t.Fatalf("pause should stop current server scheduler: started=%v funcs=%d", fake.started, len(fake.funcs))
	}
	resp, err = http.Post(ts.URL+"/api/schedules/resume", "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resume status = %d", resp.StatusCode)
	}
	if !fake.started || len(fake.funcs) != 1 {
		t.Fatalf("resume should re-register current server scheduler: started=%v funcs=%d", fake.started, len(fake.funcs))
	}
}

func TestScheduleAPICreatesFutureOnceAndRejectsInvalidTimes(t *testing.T) {
	engine, cfg := newScheduleTestEngine(t)
	engine.skipProactiveProcessingForTest = true
	server := mustNewServer(t, filepath.Join(cfg.Runtime.DataDir, "config.yaml"), cfg, engine)
	now := time.Date(2026, 7, 15, 10, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	server.schedules.now = func() time.Time { return now }
	handler := server.Handler()

	post := func(body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/schedules", bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	base := map[string]any{
		"target_type": ScheduleTargetSubscription,
		"target_id":   cfg.Subscriptions[0].ID,
		"prompt":      "整理一次",
	}
	future := now.Add(time.Hour)
	body := mapsClone(base)
	body["once_at"] = future
	resp := post(body)
	if resp.Code != http.StatusOK {
		t.Fatalf("future once create status = %d", resp.Code)
	}
	var created ScheduleView
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.OnceAt == nil || !created.OnceAt.Equal(future) || created.CronExpr != "" {
		t.Fatalf("created once schedule = %#v", created.ScheduleJob)
	}

	for name, timing := range map[string]map[string]any{
		"past": {"once_at": now},
		"both": {"once_at": future, "cron_expr": "0 9 * * *"},
	} {
		t.Run(name, func(t *testing.T) {
			invalid := mapsClone(base)
			for key, value := range timing {
				invalid[key] = value
			}
			resp := post(invalid)
			if resp.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", resp.Code, http.StatusBadRequest)
			}
		})
	}
}

func mapsClone(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for key, value := range src {
		dst[key] = value
	}
	return dst
}

func TestStartDaemonRestartsStoppedSchedulerWhenDaemonAlreadyRunning(t *testing.T) {
	engine, cfg := newScheduleTestEngine(t)
	cfgPath := filepath.Join(cfg.Runtime.DataDir, "config.yaml")
	if err := dingconfig.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	server := mustNewServer(t, cfgPath, cfg, engine)
	fake := newFakeScheduleRunner()
	server.schedules.SetRunnerForTest(fake)
	if _, err := server.schedules.Create(ScheduleCreateRequest{
		CronExpr:   "0 9 * * *",
		TargetType: ScheduleTargetSubscription,
		TargetID:   cfg.Subscriptions[0].ID,
		Prompt:     "整理进展",
	}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	server.daemonMu.Lock()
	server.daemonRunning = true
	server.daemonMu.Unlock()

	if _, err := server.StartDaemon(); err != nil {
		t.Fatalf("StartDaemon() error = %v", err)
	}
	if !fake.started || len(fake.funcs) != 1 {
		t.Fatalf("StartDaemon should recover stopped scheduler while daemon is running: started=%v funcs=%d", fake.started, len(fake.funcs))
	}
}

func TestSchedulePausePersistsFalseForLegacyConfig(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(`runtime:
  data_dir: `+dir+`
  server_addr: ":8420"
agents: {}
platforms: {}
subscriptions:
  - id: sub_target
    name: 项目群
    platform: dingtalkdws
    source:
      type: group
      target: cid1
    mode: translate_private
    send_policy: approval
`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := dingconfig.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := mustNewServer(t, cfgPath, cfg, NewEngine(cfg, store))
	req := httptest.NewRequest(http.MethodPost, "/api/schedules/pause", nil)
	if _, err := server.handleSchedulePauseResume(httptest.NewRecorder(), req, false); err != nil {
		t.Fatalf("pause failed: %v", err)
	}
	reloaded, err := dingconfig.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Runtime.ScheduleEnabled {
		t.Fatal("pause should persist schedule_enabled=false for legacy config")
	}
	saved := string(mustReadBridgeFile(t, cfgPath))
	if !strings.Contains(saved, "schedule_enabled: false") {
		t.Fatalf("saved config missing explicit false:\n%s", saved)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/schedules/resume", nil)
	if _, err := server.handleSchedulePauseResume(httptest.NewRecorder(), req, true); err != nil {
		t.Fatalf("resume failed: %v", err)
	}
	reloaded, err = dingconfig.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Runtime.ScheduleEnabled {
		t.Fatal("resume should persist schedule_enabled=true")
	}
}

func mustReadBridgeFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
