package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/robfig/cron/v3"
)

const (
	ScheduleTargetSubscription = "subscription"
	ScheduleTargetSelf         = "self"

	ScheduleTriggerAuto   = "auto"
	ScheduleTriggerManual = "manual"

	ScheduleRunSuccess = "success"
	ScheduleRunFailed  = "failed"

	maxSchedulePromptBytes = 8 * 1024
	maxScheduleDescRunes   = 200
	maxScheduleRunsPerJob  = 100
	onceAutomaticRunGrace  = time.Minute
)

type ScheduleJob struct {
	ID            string     `json:"id"`
	CronExpr      string     `json:"cron_expr,omitempty"`
	OnceAt        *time.Time `json:"once_at,omitempty"`
	TargetType    string     `json:"target_type"`
	TargetID      string     `json:"target_id"`
	Prompt        string     `json:"prompt"`
	Description   string     `json:"description,omitempty"`
	Enabled       bool       `json:"enabled"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	LastRunAt     time.Time  `json:"last_run_at,omitempty"`
	LastSuccessAt time.Time  `json:"last_success_at,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
	LastItemID    string     `json:"last_item_id,omitempty"`
}

type ScheduleRun struct {
	RunID       string     `json:"run_id"`
	ScheduleID  string     `json:"schedule_id"`
	Trigger     string     `json:"trigger"`
	StartedAt   time.Time  `json:"started_at"`
	FinishedAt  time.Time  `json:"finished_at"`
	Status      string     `json:"status"`
	Error       string     `json:"error,omitempty"`
	ItemID      string     `json:"item_id,omitempty"`
	CronExpr    string     `json:"cron_expr,omitempty"`
	OnceAt      *time.Time `json:"once_at,omitempty"`
	TargetType  string     `json:"target_type"`
	TargetID    string     `json:"target_id"`
	Prompt      string     `json:"prompt"`
	Description string     `json:"description,omitempty"`
}

type ScheduleView struct {
	*ScheduleJob
	NextRunAt      *time.Time `json:"next_run_at,omitempty"`
	DisabledReason string     `json:"disabled_reason,omitempty"`
}

type ScheduleStatus struct {
	ScheduleEnabled bool       `json:"schedule_enabled"`
	DaemonRunning   bool       `json:"daemon_running"`
	Total           int        `json:"total"`
	EnabledJobs     int        `json:"enabled_jobs"`
	ActiveJobs      int        `json:"active_jobs"`
	DisabledJobs    int        `json:"disabled_jobs"`
	JobsWithError   int        `json:"jobs_with_error"`
	NextRunAt       *time.Time `json:"next_run_at,omitempty"`
	NextScheduleID  string     `json:"next_schedule_id,omitempty"`
}

type ScheduleStore struct {
	dir      string
	jobsPath string
	runsPath string
	mu       sync.Mutex
	jobs     []*ScheduleJob
	runs     []*ScheduleRun
}

func NewScheduleStore(dataDir string) (*ScheduleStore, error) {
	dir := filepath.Join(dataDir, "schedules")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &ScheduleStore{
		dir:      dir,
		jobsPath: filepath.Join(dir, "jobs.json"),
		runsPath: filepath.Join(dir, "runs.json"),
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *ScheduleStore) load() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if data, err := os.ReadFile(s.jobsPath); err == nil {
		if err := json.Unmarshal(data, &s.jobs); err != nil {
			return fmt.Errorf("load schedule jobs: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read schedule jobs: %w", err)
	}
	if data, err := os.ReadFile(s.runsPath); err == nil {
		if err := json.Unmarshal(data, &s.runs); err != nil {
			return fmt.Errorf("load schedule runs: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read schedule runs: %w", err)
	}
	return nil
}

func (s *ScheduleStore) saveJobsLocked(jobs []*ScheduleJob) error {
	data, err := json.MarshalIndent(jobs, "", "  ")
	if err != nil {
		return err
	}
	return agentruntime.AtomicWriteFile(s.jobsPath, data, 0o644)
}

func (s *ScheduleStore) saveRunsLocked(runs []*ScheduleRun) error {
	data, err := json.MarshalIndent(runs, "", "  ")
	if err != nil {
		return err
	}
	return agentruntime.AtomicWriteFile(s.runsPath, data, 0o644)
}

func (s *ScheduleStore) ListJobs() []*ScheduleJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*ScheduleJob, len(s.jobs))
	for i, job := range s.jobs {
		out[i] = cloneScheduleJob(job)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (s *ScheduleStore) GetJob(id string) *ScheduleJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, job := range s.jobs {
		if job.ID == id {
			return cloneScheduleJob(job)
		}
	}
	return nil
}

func (s *ScheduleStore) AddJob(job *ScheduleJob) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := append(cloneScheduleJobs(s.jobs), cloneScheduleJob(job))
	if err := s.saveJobsLocked(next); err != nil {
		return err
	}
	s.jobs = next
	return nil
}

func (s *ScheduleStore) UpdateJob(id string, fn func(*ScheduleJob) error) (*ScheduleJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, job := range s.jobs {
		if job.ID == id {
			cp := cloneScheduleJob(job)
			if err := fn(cp); err != nil {
				return nil, err
			}
			next := cloneScheduleJobs(s.jobs)
			next[i] = cp
			if err := s.saveJobsLocked(next); err != nil {
				return nil, err
			}
			s.jobs = next
			return cloneScheduleJob(cp), nil
		}
	}
	return nil, httpError{status: http.StatusNotFound, msg: "schedule not found"}
}

func (s *ScheduleStore) ConsumeOnce(id string, now time.Time) (*ScheduleJob, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, job := range s.jobs {
		if job.ID != id {
			continue
		}
		if job.OnceAt == nil || !job.Enabled || now.Before(*job.OnceAt) {
			return nil, false, nil
		}
		cp := cloneScheduleJob(job)
		cp.Enabled = false
		cp.UpdatedAt = now
		next := cloneScheduleJobs(s.jobs)
		next[i] = cp
		if err := s.saveJobsLocked(next); err != nil {
			return nil, false, err
		}
		s.jobs = next
		return cloneScheduleJob(cp), true, nil
	}
	return nil, false, httpError{status: http.StatusNotFound, msg: "schedule not found"}
}

func (s *ScheduleStore) UpdateConsumedOnce(id string, consumed *ScheduleJob, fn func(*ScheduleJob)) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, job := range s.jobs {
		if job.ID != id {
			continue
		}
		if !sameConsumedOnceDefinition(job, consumed) {
			return false, nil
		}
		cp := cloneScheduleJob(job)
		fn(cp)
		next := cloneScheduleJobs(s.jobs)
		next[i] = cp
		if err := s.saveJobsLocked(next); err != nil {
			return false, err
		}
		s.jobs = next
		return true, nil
	}
	return false, nil
}

func (s *ScheduleStore) UpdateAutomaticCronStatus(id string, fn func(*ScheduleJob)) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, job := range s.jobs {
		if job.ID != id {
			continue
		}
		if job.OnceAt != nil || job.CronExpr == "" {
			return false, nil
		}
		cp := cloneScheduleJob(job)
		fn(cp)
		next := cloneScheduleJobs(s.jobs)
		next[i] = cp
		if err := s.saveJobsLocked(next); err != nil {
			return false, err
		}
		s.jobs = next
		return true, nil
	}
	return false, nil
}

func (s *ScheduleStore) DeleteJob(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	filtered := make([]*ScheduleJob, 0, len(s.jobs))
	for _, job := range s.jobs {
		if job.ID == id {
			found = true
			continue
		}
		filtered = append(filtered, cloneScheduleJob(job))
	}
	if !found {
		return httpError{status: http.StatusNotFound, msg: "schedule not found"}
	}
	runFiltered := make([]*ScheduleRun, 0, len(s.runs))
	for _, run := range s.runs {
		if run.ScheduleID != id {
			runFiltered = append(runFiltered, cloneScheduleRun(run))
		}
	}
	previousRunsBytes, previousRunsErr := os.ReadFile(s.runsPath)
	if previousRunsErr != nil && !os.IsNotExist(previousRunsErr) {
		return fmt.Errorf("backup schedule runs before delete: %w", previousRunsErr)
	}
	if err := s.saveRunsLocked(runFiltered); err != nil {
		return err
	}
	if err := s.saveJobsLocked(filtered); err != nil {
		if previousRunsErr == nil {
			if restoreErr := agentruntime.AtomicWriteFile(s.runsPath, previousRunsBytes, 0o644); restoreErr != nil {
				return fmt.Errorf("%w; restore schedule runs failed: %v", err, restoreErr)
			}
		} else if os.IsNotExist(previousRunsErr) {
			if removeErr := os.Remove(s.runsPath); removeErr != nil && !os.IsNotExist(removeErr) {
				return fmt.Errorf("%w; remove restored schedule runs failed: %v", err, removeErr)
			}
		}
		return err
	}
	s.runs = runFiltered
	s.jobs = filtered
	return nil
}

func (s *ScheduleStore) AppendRun(run *ScheduleRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := append(cloneScheduleRuns(s.runs), cloneScheduleRun(run))
	var keep []*ScheduleRun
	for _, r := range next {
		if r.ScheduleID == run.ScheduleID {
			keep = append(keep, r)
		}
	}
	if len(keep) > maxScheduleRunsPerJob {
		drop := len(keep) - maxScheduleRunsPerJob
		dropped := 0
		filtered := next[:0]
		for _, r := range next {
			if r.ScheduleID == run.ScheduleID && dropped < drop {
				dropped++
				continue
			}
			filtered = append(filtered, r)
		}
		next = filtered
	}
	if err := s.saveRunsLocked(next); err != nil {
		return err
	}
	s.runs = next
	return nil
}

func (s *ScheduleStore) ListRuns(scheduleID string, limit int) []*ScheduleRun {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 || limit > maxScheduleRunsPerJob {
		limit = maxScheduleRunsPerJob
	}
	var matches []*ScheduleRun
	for _, run := range s.runs {
		if run.ScheduleID == scheduleID {
			matches = append(matches, cloneScheduleRun(run))
		}
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].StartedAt.After(matches[j].StartedAt) })
	if len(matches) > limit {
		matches = matches[:limit]
	}
	return matches
}

type scheduleEntryID int

type scheduleRunner interface {
	Start()
	Stop()
	AddFunc(expr string, fn func()) (scheduleEntryID, error)
	AddOnce(at time.Time, fn func(), missed func(time.Time)) scheduleEntryID
	Remove(id scheduleEntryID)
	NextRun(id scheduleEntryID) time.Time
}

type cronScheduleRunner struct {
	c  *cron.Cron
	mu sync.Mutex
}

func newCronScheduleRunner() *cronScheduleRunner {
	return &cronScheduleRunner{c: cron.New()}
}

func (r *cronScheduleRunner) Start() { r.c.Start() }

func (r *cronScheduleRunner) Stop() {
	ctx := r.c.Stop()
	<-ctx.Done()
	r.mu.Lock()
	r.c = cron.New()
	r.mu.Unlock()
}

func (r *cronScheduleRunner) AddFunc(expr string, fn func()) (scheduleEntryID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id, err := r.c.AddFunc(expr, fn)
	return scheduleEntryID(id), err
}

func (r *cronScheduleRunner) AddOnce(at time.Time, fn func(), missed func(time.Time)) scheduleEntryID {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := r.c.Schedule(&onceSchedule{at: at, missed: missed}, cron.FuncJob(fn))
	return scheduleEntryID(id)
}

type onceSchedule struct {
	at        time.Time
	missed    func(time.Time)
	mu        sync.Mutex
	scheduled bool
}

func (s *onceSchedule) Next(now time.Time) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.scheduled {
		return time.Time{}
	}
	s.scheduled = true
	if !s.at.After(now) {
		if s.missed != nil {
			s.missed(now)
		}
		return time.Time{}
	}
	return s.at
}

func (r *cronScheduleRunner) Remove(id scheduleEntryID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.c.Remove(cron.EntryID(id))
}

func (r *cronScheduleRunner) NextRun(id scheduleEntryID) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, entry := range r.c.Entries() {
		if entry.ID == cron.EntryID(id) {
			return entry.Next
		}
	}
	return time.Time{}
}

type ScheduleScheduler struct {
	store  *ScheduleStore
	engine *Engine
	cfg    *dingconfig.Config
	now    func() time.Time

	mu      sync.Mutex
	runner  scheduleRunner
	running bool
	entries map[string]scheduleEntryID

	afterOnceConsumedForTest func()
}

func NewScheduleScheduler(store *ScheduleStore, engine *Engine, cfg *dingconfig.Config) *ScheduleScheduler {
	return &ScheduleScheduler{
		store:   store,
		engine:  engine,
		cfg:     cfg,
		now:     time.Now,
		runner:  newCronScheduleRunner(),
		entries: map[string]scheduleEntryID{},
	}
}

func (s *ScheduleScheduler) SetRunnerForTest(r scheduleRunner) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runner = r
	s.entries = map[string]scheduleEntryID{}
	s.running = false
}

func (s *ScheduleScheduler) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return nil
	}
	if !s.cfg.Runtime.ScheduleEnabled {
		return nil
	}
	for _, job := range s.store.ListJobs() {
		if !job.Enabled {
			continue
		}
		if job.OnceAt != nil {
			if !s.now().Before(*job.OnceAt) {
				s.consumeExpiredOnce(job.ID, s.now())
				continue
			}
			if err := s.scheduleJobLocked(job); err != nil {
				slog.Warn("schedule: failed to register job", "schedule", job.ID, "error", err)
			}
			continue
		}
		if reason := s.disabledReasonLocked(job, true); reason != "" {
			continue
		}
		if err := s.scheduleJobLocked(job); err != nil {
			slog.Warn("schedule: failed to register job", "schedule", job.ID, "error", err)
		}
	}
	s.runner.Start()
	s.running = true
	return nil
}

func (s *ScheduleScheduler) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running {
		return
	}
	s.runner.Stop()
	s.entries = map[string]scheduleEntryID{}
	s.running = false
}

func (s *ScheduleScheduler) scheduleJobLocked(job *ScheduleJob) error {
	if old, ok := s.entries[job.ID]; ok {
		s.runner.Remove(old)
		delete(s.entries, job.ID)
	}
	var entryID scheduleEntryID
	if job.OnceAt != nil {
		run := func() {
			if err := s.runAutomaticOnce(job.ID); err != nil {
				slog.Warn("schedule: automatic run failed", "schedule", job.ID, "error", err)
			}
		}
		entryID = s.runner.AddOnce(*job.OnceAt, run, func(now time.Time) {
			s.consumeExpiredOnce(job.ID, now)
		})
	} else {
		entryID, err := s.runner.AddFunc(job.CronExpr, func() {
			if err := s.runAutomaticCron(job.ID); err != nil {
				slog.Warn("schedule: automatic run failed", "schedule", job.ID, "error", err)
			}
		})
		if err != nil {
			return err
		}
		s.entries[job.ID] = entryID
		return nil
	}
	s.entries[job.ID] = entryID
	return nil
}

func (s *ScheduleScheduler) runAutomaticOnce(id string) error {
	triggeredAt := s.now()
	consumedJob, consumed, err := s.store.ConsumeOnce(id, triggeredAt)
	if err != nil {
		return fmt.Errorf("consume one-time schedule: %w", err)
	}
	if !consumed {
		return nil
	}
	s.broadcastSchedulesChanged()
	if triggeredAt.After(consumedJob.OnceAt.Add(onceAutomaticRunGrace)) {
		return nil
	}
	if s.afterOnceConsumedForTest != nil {
		s.afterOnceConsumedForTest()
	}
	_, err = s.runDefinition(context.Background(), consumedJob, ScheduleTriggerAuto)
	return err
}

func (s *ScheduleScheduler) runAutomaticCron(id string) error {
	job := s.store.GetJob(id)
	if job == nil {
		return httpError{status: http.StatusNotFound, msg: "schedule not found"}
	}
	if job.OnceAt != nil || job.CronExpr == "" {
		return nil
	}
	_, err := s.runDefinition(context.Background(), job, ScheduleTriggerAuto)
	return err
}

func (s *ScheduleScheduler) consumeExpiredOnce(id string, now time.Time) {
	_, consumed, err := s.store.ConsumeOnce(id, now)
	if err != nil {
		slog.Error("schedule: disable expired one-time job failed", "schedule", id, "error", err)
		return
	}
	if consumed {
		s.broadcastSchedulesChanged()
	}
}

func (s *ScheduleScheduler) Reschedule(job *ScheduleJob) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.entries[job.ID]; ok {
		s.runner.Remove(old)
		delete(s.entries, job.ID)
	}
	if !s.running || !s.cfg.Runtime.ScheduleEnabled || !job.Enabled {
		return nil
	}
	if job.OnceAt != nil && !s.now().Before(*job.OnceAt) {
		s.consumeExpiredOnce(job.ID, s.now())
		return nil
	}
	if job.OnceAt != nil {
		return s.scheduleJobLocked(job)
	}
	if reason := s.disabledReasonLocked(job, true); reason != "" {
		return nil
	}
	return s.scheduleJobLocked(job)
}

func (s *ScheduleScheduler) Create(req ScheduleCreateRequest) (*ScheduleView, error) {
	now := s.now()
	job := &ScheduleJob{
		ID:          "",
		CronExpr:    strings.TrimSpace(req.CronExpr),
		OnceAt:      cloneTime(req.OnceAt),
		TargetType:  strings.TrimSpace(req.TargetType),
		TargetID:    strings.TrimSpace(req.TargetID),
		Prompt:      strings.TrimSpace(req.Prompt),
		Description: trimDescription(req.Description),
		Enabled:     true,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if req.Enabled != nil {
		job.Enabled = *req.Enabled
	}
	id, err := scheduleID("sch")
	if err != nil {
		return nil, err
	}
	job.ID = id
	if err := s.prepareAndValidateJob(job, false); err != nil {
		return nil, err
	}
	if job.OnceAt != nil && !now.Before(*job.OnceAt) {
		return nil, httpError{status: http.StatusBadRequest, msg: "once_at must be in the future"}
	}
	if err := s.store.AddJob(job); err != nil {
		return nil, err
	}
	if err := s.Reschedule(job); err != nil {
		return nil, err
	}
	s.broadcastSchedulesChanged()
	if persisted := s.store.GetJob(job.ID); persisted != nil {
		job = persisted
	}
	return s.view(job), nil
}

func (s *ScheduleScheduler) Patch(id string, req SchedulePatchRequest) (*ScheduleView, error) {
	if req.CronExpr != nil && req.OnceAt != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "cron_expr and once_at are mutually exclusive"}
	}
	if req.OnceAt != nil && !s.now().Before(*req.OnceAt) {
		return nil, httpError{status: http.StatusBadRequest, msg: "once_at must be in the future"}
	}
	updated, err := s.store.UpdateJob(id, func(job *ScheduleJob) error {
		if req.CronExpr != nil {
			job.CronExpr = strings.TrimSpace(*req.CronExpr)
			job.OnceAt = nil
		}
		if req.OnceAt != nil {
			job.OnceAt = cloneTime(req.OnceAt)
			job.CronExpr = ""
		}
		if req.TargetType != nil {
			job.TargetType = strings.TrimSpace(*req.TargetType)
		}
		if req.TargetID != nil {
			job.TargetID = strings.TrimSpace(*req.TargetID)
		}
		if req.Prompt != nil {
			job.Prompt = strings.TrimSpace(*req.Prompt)
		}
		if req.Description != nil {
			job.Description = trimDescription(*req.Description)
		}
		if req.Enabled != nil {
			job.Enabled = *req.Enabled
		}
		if err := s.prepareAndValidateJob(job, true); err != nil {
			return err
		}
		job.UpdatedAt = s.now()
		job.LastError = ""
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := s.Reschedule(updated); err != nil {
		return nil, err
	}
	s.broadcastSchedulesChanged()
	if persisted := s.store.GetJob(updated.ID); persisted != nil {
		updated = persisted
	}
	return s.view(updated), nil
}

func (s *ScheduleScheduler) Delete(id string) error {
	if err := s.store.DeleteJob(id); err != nil {
		return err
	}
	s.mu.Lock()
	if entryID, ok := s.entries[id]; ok {
		s.runner.Remove(entryID)
		delete(s.entries, id)
	}
	s.mu.Unlock()
	s.broadcastSchedulesChanged()
	s.broadcastScheduleRunsChanged()
	return nil
}

func (s *ScheduleScheduler) Run(ctx context.Context, id, trigger string) (*ScheduleRunResult, error) {
	job := s.store.GetJob(id)
	if job == nil {
		return nil, httpError{status: http.StatusNotFound, msg: "schedule not found"}
	}
	return s.runDefinition(ctx, job, trigger)
}

func (s *ScheduleScheduler) runDefinition(ctx context.Context, job *ScheduleJob, trigger string) (*ScheduleRunResult, error) {
	started := s.now()
	run := &ScheduleRun{
		RunID:       "",
		ScheduleID:  job.ID,
		Trigger:     trigger,
		StartedAt:   started,
		CronExpr:    job.CronExpr,
		OnceAt:      cloneTime(job.OnceAt),
		TargetType:  job.TargetType,
		TargetID:    job.TargetID,
		Prompt:      job.Prompt,
		Description: job.Description,
	}
	runID, idErr := scheduleID("sr")
	if idErr != nil {
		return nil, idErr
	}
	run.RunID = runID
	warning := ""
	if trigger == ScheduleTriggerManual && !s.cfg.Runtime.ScheduleEnabled {
		warning = "schedules are globally paused; manual run is still allowed"
	}
	item, runErr := s.runJob(ctx, job)
	finished := s.now()
	run.FinishedAt = finished
	if runErr != nil {
		run.Status = ScheduleRunFailed
		run.Error = runErr.Error()
	} else {
		run.Status = ScheduleRunSuccess
		run.ItemID = item.ID
	}
	if err := s.store.AppendRun(run); err != nil {
		if trigger == ScheduleTriggerManual {
			return nil, err
		}
		slog.Error("schedule: save run history failed", "schedule", job.ID, "error", err)
	}
	updateStatus := func(j *ScheduleJob) {
		j.LastRunAt = started
		j.UpdatedAt = finished
		if runErr != nil {
			j.LastError = runErr.Error()
		} else {
			j.LastError = ""
			j.LastSuccessAt = finished
			j.LastItemID = item.ID
		}
	}
	var updateErr error
	if trigger == ScheduleTriggerAuto {
		if job.OnceAt != nil {
			_, updateErr = s.store.UpdateConsumedOnce(job.ID, job, updateStatus)
		} else {
			_, updateErr = s.store.UpdateAutomaticCronStatus(job.ID, updateStatus)
		}
	} else {
		_, updateErr = s.store.UpdateJob(job.ID, func(j *ScheduleJob) error {
			updateStatus(j)
			return nil
		})
	}
	if updateErr != nil {
		if trigger == ScheduleTriggerManual {
			return nil, updateErr
		}
		slog.Error("schedule: update job status failed", "schedule", job.ID, "error", updateErr)
	}
	s.broadcastSchedulesChanged()
	s.broadcastScheduleRunsChanged()
	if runErr != nil {
		if trigger == ScheduleTriggerAuto {
			slog.Warn("schedule run failed", "schedule", job.ID, "trigger", trigger, "target_type", job.TargetType, "target_id", job.TargetID, "error", runErr)
		}
		return &ScheduleRunResult{Run: run, Warning: warning}, runErr
	}
	slog.Info("schedule run triggered", "schedule", job.ID, "trigger", trigger, "target_type", job.TargetType, "target_id", job.TargetID, "item", item.ID)
	return &ScheduleRunResult{Run: run, Item: item, Warning: warning}, nil
}

func (s *ScheduleScheduler) runJob(ctx context.Context, job *ScheduleJob) (*InboxItem, error) {
	if err := s.validateRunnableTarget(job); err != nil {
		return nil, err
	}
	return s.engine.StartProactiveWithOptions(ctx, job.TargetID, job.Prompt, ProactiveOptions{
		Source:              "schedule",
		ScheduleID:          job.ID,
		ScheduleDescription: job.Description,
		TriggeredAt:         s.now(),
	})
}

func (s *ScheduleScheduler) prepareAndValidateJob(job *ScheduleJob, keepExplicitSelfTarget bool) error {
	if (job.CronExpr == "") == (job.OnceAt == nil) {
		return httpError{status: http.StatusBadRequest, msg: "exactly one of cron_expr or once_at is required"}
	}
	if job.CronExpr != "" {
		if _, err := cron.ParseStandard(job.CronExpr); err != nil {
			return httpError{status: http.StatusBadRequest, msg: "invalid cron expression"}
		}
	} else if job.OnceAt.IsZero() {
		return httpError{status: http.StatusBadRequest, msg: "invalid once_at"}
	}
	if len([]byte(job.Prompt)) > maxSchedulePromptBytes {
		return httpError{status: http.StatusBadRequest, msg: "prompt exceeds 8192 bytes"}
	}
	if strings.TrimSpace(job.Prompt) == "" {
		return httpError{status: http.StatusBadRequest, msg: "prompt is required"}
	}
	switch job.TargetType {
	case ScheduleTargetSubscription:
		if job.TargetID == "" {
			return httpError{status: http.StatusBadRequest, msg: "target_id is required"}
		}
		if _, ok := s.engine.subscription(job.TargetID); !ok {
			return httpError{status: http.StatusNotFound, msg: "target subscription not found"}
		}
	case ScheduleTargetSelf:
		if job.TargetID == "" {
			id, err := s.resolveSelfSubscription()
			if err != nil {
				return err
			}
			job.TargetID = id
		}
		sub, ok := s.engine.subscription(job.TargetID)
		if !ok {
			return httpError{status: http.StatusNotFound, msg: "target subscription not found"}
		}
		if strings.TrimSpace(sub.OwnerName) == "" {
			return httpError{status: http.StatusBadRequest, msg: "target subscription is not a self subscription"}
		}
	default:
		return httpError{status: http.StatusBadRequest, msg: "target_type must be subscription or self"}
	}
	_ = keepExplicitSelfTarget
	return nil
}

func (s *ScheduleScheduler) resolveSelfSubscription() (string, error) {
	var ids []string
	for _, sub := range s.cfg.Subscriptions {
		if strings.TrimSpace(sub.OwnerName) != "" {
			ids = append(ids, sub.ID)
		}
	}
	switch len(ids) {
	case 0:
		return "", httpError{status: http.StatusBadRequest, msg: "self subscription not found"}
	case 1:
		return ids[0], nil
	default:
		return "", httpError{status: http.StatusBadRequest, msg: "multiple self subscriptions found; specify target_id"}
	}
}

func (s *ScheduleScheduler) validateRunnableTarget(job *ScheduleJob) error {
	sub, ok := s.engine.subscription(job.TargetID)
	if !ok {
		return httpError{status: http.StatusNotFound, msg: "target subscription not found"}
	}
	if !sub.IsEnabled() {
		return httpError{status: http.StatusBadRequest, msg: "target subscription is disabled"}
	}
	if job.TargetType == ScheduleTargetSelf && strings.TrimSpace(sub.OwnerName) == "" {
		return httpError{status: http.StatusBadRequest, msg: "target subscription is not a self subscription"}
	}
	return nil
}

func (s *ScheduleScheduler) ListViews() []*ScheduleView {
	jobs := s.store.ListJobs()
	out := make([]*ScheduleView, 0, len(jobs))
	for _, job := range jobs {
		out = append(out, s.view(job))
	}
	return out
}

func (s *ScheduleScheduler) View(id string) (*ScheduleView, error) {
	job := s.store.GetJob(id)
	if job == nil {
		return nil, httpError{status: http.StatusNotFound, msg: "schedule not found"}
	}
	return s.view(job), nil
}

func (s *ScheduleScheduler) view(job *ScheduleJob) *ScheduleView {
	v := &ScheduleView{ScheduleJob: job}
	reason := s.DisabledReason(job)
	v.DisabledReason = reason
	if reason == "" {
		if next := s.NextRun(job.ID); !next.IsZero() {
			v.NextRunAt = &next
		}
	}
	return v
}

func (s *ScheduleScheduler) DisabledReason(job *ScheduleJob) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.disabledReasonLocked(job, false)
}

func (s *ScheduleScheduler) disabledReasonLocked(job *ScheduleJob, ignoreDaemon bool) string {
	if !job.Enabled {
		return "job_disabled"
	}
	if !s.cfg.Runtime.ScheduleEnabled {
		return "global_paused"
	}
	if job.OnceAt != nil && !s.now().Before(*job.OnceAt) {
		return "once_expired"
	}
	if !ignoreDaemon && !s.running {
		return "daemon_stopped"
	}
	if job.OnceAt != nil {
		return ""
	}
	sub, ok := s.engine.subscription(job.TargetID)
	if !ok {
		return "target_missing"
	}
	if !sub.IsEnabled() {
		return "target_disabled"
	}
	if job.TargetType == ScheduleTargetSelf && strings.TrimSpace(sub.OwnerName) == "" {
		return "target_invalid"
	}
	return ""
}

func (s *ScheduleScheduler) NextRun(id string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	entryID, ok := s.entries[id]
	if !ok {
		return time.Time{}
	}
	return s.runner.NextRun(entryID)
}

func (s *ScheduleScheduler) Status(daemonRunning bool) ScheduleStatus {
	views := s.ListViews()
	st := ScheduleStatus{ScheduleEnabled: s.cfg.Runtime.ScheduleEnabled, DaemonRunning: daemonRunning, Total: len(views)}
	for _, v := range views {
		if v.Enabled {
			st.EnabledJobs++
		} else {
			st.DisabledJobs++
		}
		if v.LastError != "" {
			st.JobsWithError++
		}
		if v.Enabled && v.DisabledReason == "" {
			st.ActiveJobs++
		}
		if v.NextRunAt != nil && (st.NextRunAt == nil || v.NextRunAt.Before(*st.NextRunAt)) {
			next := *v.NextRunAt
			st.NextRunAt = &next
			st.NextScheduleID = v.ID
		}
	}
	return st
}

func (s *ScheduleScheduler) Runs(id string, limit int) ([]*ScheduleRun, error) {
	if s.store.GetJob(id) == nil {
		return nil, httpError{status: http.StatusNotFound, msg: "schedule not found"}
	}
	return s.store.ListRuns(id, limit), nil
}

func (s *ScheduleScheduler) broadcastSchedulesChanged() {
	if s.engine != nil {
		s.engine.emit("schedules_changed", nil)
	}
}

func (s *ScheduleScheduler) broadcastScheduleRunsChanged() {
	if s.engine != nil {
		s.engine.emit("schedule_runs_changed", nil)
	}
}

type ScheduleCreateRequest struct {
	CronExpr    string     `json:"cron_expr,omitempty"`
	OnceAt      *time.Time `json:"once_at,omitempty"`
	TargetType  string     `json:"target_type"`
	TargetID    string     `json:"target_id"`
	Prompt      string     `json:"prompt"`
	Description string     `json:"description"`
	Enabled     *bool      `json:"enabled,omitempty"`
}

type SchedulePatchRequest struct {
	CronExpr    *string    `json:"cron_expr,omitempty"`
	OnceAt      *time.Time `json:"once_at,omitempty"`
	TargetType  *string    `json:"target_type,omitempty"`
	TargetID    *string    `json:"target_id,omitempty"`
	Prompt      *string    `json:"prompt,omitempty"`
	Description *string    `json:"description,omitempty"`
	Enabled     *bool      `json:"enabled,omitempty"`
}

type ScheduleRunResult struct {
	Run     *ScheduleRun `json:"run"`
	Item    *InboxItem   `json:"item,omitempty"`
	Warning string       `json:"warning,omitempty"`
}

func trimDescription(s string) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > maxScheduleDescRunes {
		return string(r[:maxScheduleDescRunes])
	}
	return s
}

func cloneScheduleJob(job *ScheduleJob) *ScheduleJob {
	if job == nil {
		return nil
	}
	cp := *job
	cp.OnceAt = cloneTime(job.OnceAt)
	return &cp
}

func cloneScheduleJobs(jobs []*ScheduleJob) []*ScheduleJob {
	out := make([]*ScheduleJob, len(jobs))
	for i, job := range jobs {
		out[i] = cloneScheduleJob(job)
	}
	return out
}

func cloneScheduleRun(run *ScheduleRun) *ScheduleRun {
	if run == nil {
		return nil
	}
	cp := *run
	cp.OnceAt = cloneTime(run.OnceAt)
	return &cp
}

func sameConsumedOnceDefinition(current, consumed *ScheduleJob) bool {
	if current == nil || consumed == nil || current.Enabled || current.OnceAt == nil || consumed.OnceAt == nil {
		return false
	}
	return current.OnceAt.Equal(*consumed.OnceAt) &&
		current.CronExpr == consumed.CronExpr &&
		current.TargetType == consumed.TargetType &&
		current.TargetID == consumed.TargetID &&
		current.Prompt == consumed.Prompt &&
		current.Description == consumed.Description
}

func cloneTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	cp := *t
	return &cp
}

func cloneScheduleRuns(runs []*ScheduleRun) []*ScheduleRun {
	out := make([]*ScheduleRun, len(runs))
	for i, run := range runs {
		out[i] = cloneScheduleRun(run)
	}
	return out
}

func scheduleID(prefix string) (string, error) {
	id, err := randomHex(6)
	if err != nil {
		return "", fmt.Errorf("generate schedule id: %w", err)
	}
	return prefix + "_" + id, nil
}
