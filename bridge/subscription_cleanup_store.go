package bridge

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

const (
	SubscriptionCleanupMessages      = "messages"
	SubscriptionCleanupProcessing    = "processing"
	SubscriptionCleanupMemory        = "memory"
	SubscriptionCleanupAttachments   = "attachments"
	SubscriptionCleanupAgentSessions = "agent_sessions"
	SubscriptionCleanupBackups       = "backups"
	cleanupLedgerName                = "subscription-cleanup.json"
	cleanupCutoffPrefix              = "subscription_cleanup_cutoff:"
	cleanupProxyPrefix               = "subscription_cleanup_proxy:"
	cleanupItemPrefix                = "subscription_cleanup_item:"
)

// SubscriptionCleanupJob is content-free, durable restart work, not permission
// to mutate a live Engine. Only the config-aware startup path executes it.
type SubscriptionCleanupJob struct {
	ID                string                      `json:"id"`
	SubscriptionID    string                      `json:"subscription_id"`
	Categories        []string                    `json:"categories"`
	Status            string                      `json:"status"`
	RequiresRestart   bool                        `json:"requires_restart"`
	Results           []SubscriptionCleanupResult `json:"results,omitempty"`
	Warnings          []string                    `json:"warnings,omitempty"`
	Error             string                      `json:"error,omitempty"`
	RequestID         string                      `json:"request_id"`
	SourceFingerprint string                      `json:"source_fingerprint"`
	CreatedAt         time.Time                   `json:"created_at"`
	Cutoff            time.Time                   `json:"cutoff"`
	ShutdownConfirmed bool                        `json:"shutdown_confirmed,omitempty"`
}

type SubscriptionCleanupResult struct {
	Category string `json:"category"`
	Status   string `json:"status"`
	Message  string `json:"message"`
}

type subscriptionCleanupLedger struct {
	Version int                      `json:"version"`
	Jobs    []SubscriptionCleanupJob `json:"jobs"`
}

var cleanupIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,199}$`)
var ErrSubscriptionCleanupCutoff = errors.New("bridge: 消息早于订阅清理截止水位")

func SubscriptionCleanupSourceFingerprint(sub dingconfig.SubscriptionConfig) string {
	data, _ := json.Marshal(struct {
		ID       string                  `json:"id"`
		Platform string                  `json:"platform"`
		Source   dingconfig.SourceConfig `json:"source"`
	}{sub.ID, sub.Platform, sub.Source})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func normalizeCleanupJob(job *SubscriptionCleanupJob) error {
	if !cleanupIdentifier.MatchString(job.ID) || !cleanupIdentifier.MatchString(job.SubscriptionID) || !cleanupIdentifier.MatchString(job.RequestID) {
		return errors.New("bridge: 清理任务、订阅和请求 ID 必须是安全的非空标识")
	}
	fingerprint, err := hex.DecodeString(job.SourceFingerprint)
	if err != nil || len(fingerprint) != sha256.Size {
		return errors.New("bridge: 清理来源指纹无效")
	}
	if len(job.Categories) == 0 || len(job.Categories) > 6 {
		return errors.New("bridge: 请至少选择一个清理类别")
	}
	job.Categories = slices.Clone(job.Categories)
	sort.Strings(job.Categories)
	for i, category := range job.Categories {
		switch category {
		case SubscriptionCleanupMessages, SubscriptionCleanupProcessing, SubscriptionCleanupMemory, SubscriptionCleanupAttachments, SubscriptionCleanupAgentSessions, SubscriptionCleanupBackups:
		default:
			return errors.New("bridge: 未知清理类别")
		}
		if i > 0 && job.Categories[i-1] == category {
			return errors.New("bridge: 重复清理类别")
		}
	}
	return nil
}

func readCleanupLedger(root *os.Root) (*subscriptionCleanupLedger, error) {
	data, err := cleanupReadFile(root, cleanupLedgerName)
	if errors.Is(err, os.ErrNotExist) {
		return &subscriptionCleanupLedger{Version: 1}, nil
	}
	if err != nil {
		return nil, err
	}
	var ledger subscriptionCleanupLedger
	if err := json.Unmarshal(data, &ledger); err != nil {
		return nil, errors.New("bridge: 清理任务元数据损坏，拒绝启动")
	}
	if ledger.Version != 1 {
		return nil, errors.New("bridge: 不支持的清理任务版本")
	}
	active := 0
	ids, requests := map[string]bool{}, map[string]bool{}
	for i := range ledger.Jobs {
		job := &ledger.Jobs[i]
		if err := normalizeCleanupJob(job); err != nil {
			return nil, err
		}
		if ids[job.ID] || requests[job.RequestID] || job.Cutoff.IsZero() || job.CreatedAt.IsZero() {
			return nil, errors.New("bridge: 清理任务元数据不一致")
		}
		ids[job.ID], requests[job.RequestID] = true, true
		stages := map[string]bool{}
		for _, result := range job.Results {
			if stages[result.Category] || !slices.Contains(job.Categories, result.Category) || !slices.Contains([]string{"completed", "partial", "failed"}, result.Status) {
				return nil, errors.New("bridge: 清理阶段元数据不一致")
			}
			stages[result.Category] = true
		}
		if job.Status == "queued" && len(job.Results) != 0 {
			return nil, errors.New("bridge: 待执行清理任务携带已完成阶段")
		}
		switch job.Status {
		case "queued", "running":
			active++
		case "completed", "partial", "failed":
		default:
			return nil, errors.New("bridge: 未知清理任务状态")
		}
	}
	if active > 1 {
		return nil, errors.New("bridge: 存在多个未完成清理任务")
	}
	return &ledger, nil
}

func writeCleanupLedger(root *os.Root, ledger *subscriptionCleanupLedger) error {
	data, err := json.Marshal(ledger)
	if err != nil {
		return err
	}
	return cleanupAtomicWrite(root, cleanupLedgerName, data)
}

func (s *Store) QueueSubscriptionCleanup(job SubscriptionCleanupJob) (SubscriptionCleanupJob, error) {
	if err := normalizeCleanupJob(&job); err != nil {
		return SubscriptionCleanupJob{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return SubscriptionCleanupJob{}, ErrStoreClosed
	}
	root, err := os.OpenRoot(s.dataDir)
	if err != nil {
		return SubscriptionCleanupJob{}, err
	}
	defer root.Close()
	ledger, err := readCleanupLedger(root)
	if err != nil {
		return SubscriptionCleanupJob{}, err
	}
	for _, previous := range ledger.Jobs {
		if previous.RequestID == job.RequestID {
			if previous.SubscriptionID == job.SubscriptionID && previous.SourceFingerprint == job.SourceFingerprint && slices.Equal(previous.Categories, job.Categories) {
				return previous, nil
			}
			return SubscriptionCleanupJob{}, errors.New("bridge: request_id 已用于不同清理范围")
		}
	}
	for _, previous := range ledger.Jobs {
		if previous.ID == job.ID {
			return SubscriptionCleanupJob{}, errors.New("bridge: 清理任务 ID 已存在")
		}
		if previous.Status == "queued" || previous.Status == "running" {
			return SubscriptionCleanupJob{}, errors.New("bridge: 已有待重启清理任务")
		}
	}
	// All mutable execution fields and timestamps are owned by the Store, never
	// accepted from HTTP. In particular, callers cannot forge completed stages.
	now := time.Now().UTC()
	job.Status, job.RequiresRestart = "queued", true
	job.CreatedAt, job.Cutoff = now, now
	job.Results, job.Warnings, job.Error = nil, nil, ""
	job.ShutdownConfirmed = false
	ledger.Jobs = append(ledger.Jobs, job)
	if err := writeCleanupLedger(root, ledger); err != nil {
		return SubscriptionCleanupJob{}, err
	}
	return job, nil
}

func (s *Store) finishSubscriptionCleanupShutdown(confirmed bool, reason string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.mu.LockContext(ctx); err != nil {
		return err
	}
	defer s.mu.Unlock()
	if s.lock == nil {
		return ErrStoreClosed
	}
	root, err := os.OpenRoot(s.dataDir)
	if err != nil {
		return err
	}
	defer root.Close()
	ledger, err := readCleanupLedger(root)
	if err != nil {
		return err
	}
	for i := range ledger.Jobs {
		job := &ledger.Jobs[i]
		if job.Status != "queued" {
			continue
		}
		job.ShutdownConfirmed = confirmed
		if !confirmed {
			job.Status, job.RequiresRestart, job.Error = "failed", false, reason
		}
		return writeCleanupLedger(root, ledger)
	}
	return errors.New("bridge: 没有等待关停确认的清理任务")
}

func (s *Store) SubscriptionCleanupJob(subID, jobID string) (*SubscriptionCleanupJob, error) {
	if !cleanupIdentifier.MatchString(subID) || (jobID != "" && !cleanupIdentifier.MatchString(jobID)) {
		return nil, errors.New("bridge: 清理查询 ID 无效")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := os.OpenRoot(s.dataDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	ledger, err := readCleanupLedger(root)
	if err != nil {
		return nil, err
	}
	for i := len(ledger.Jobs) - 1; i >= 0; i-- {
		job := ledger.Jobs[i]
		if job.SubscriptionID == subID && (jobID == "" || job.ID == jobID) {
			return &job, nil
		}
	}
	return nil, nil
}

// NewStoreWithSubscriptionCleanup must be used only before Engine, HTTP and
// background writers are created. The flock is acquired by newStore first.
func NewStoreWithSubscriptionCleanup(dataDir string, cfg *dingconfig.Config, loadRetention ...time.Duration) (*Store, error) {
	if cfg == nil {
		return nil, errors.New("bridge: 启动清理需要当前配置")
	}
	return newStore(dataDir, cfg, loadRetention...)
}

func (s *Store) startupSubscriptionCleanup(cfg *dingconfig.Config, retention time.Duration) error {
	root, err := os.OpenRoot(s.dataDir)
	if err != nil {
		return err
	}
	defer root.Close()
	ledger, err := readCleanupLedger(root)
	if err != nil {
		return err
	}
	for i := range ledger.Jobs {
		job := &ledger.Jobs[i]
		if job.Status != "queued" && job.Status != "running" {
			continue
		}
		if cfg == nil {
			return errors.New("bridge: 存在待执行订阅清理，请使用带配置复核的 server 启动入口")
		}
		if !job.ShutdownConfirmed || len(LoadLeakedProcesses(s.dataDir)) != 0 {
			job.Status, job.RequiresRestart, job.Error = "failed", false, "未能确认上次服务及 Agent 已安全关停，未执行清理"
			if err := writeCleanupLedger(root, ledger); err != nil {
				return err
			}
			continue
		}
		var sub *dingconfig.SubscriptionConfig
		for j := range cfg.Subscriptions {
			if cfg.Subscriptions[j].ID == job.SubscriptionID {
				if sub != nil {
					return errors.New("bridge: 清理订阅 ID 不唯一")
				}
				sub = &cfg.Subscriptions[j]
			}
		}
		if sub == nil || SubscriptionCleanupSourceFingerprint(*sub) != job.SourceFingerprint {
			job.Status, job.RequiresRestart, job.Error = "failed", false, "订阅来源已变更或不存在，未继续清理"
			if err := writeCleanupLedger(root, ledger); err != nil {
				return err
			}
			continue
		}
		if blockers := s.SubscriptionCleanupBlockers(job.SubscriptionID); len(blockers) > 0 {
			job.Status, job.RequiresRestart, job.Error = "failed", false, strings.Join(blockers, "；")
			if err := writeCleanupLedger(root, ledger); err != nil {
				return err
			}
			continue
		}
		job.Status = "running"
		job.Warnings = []string{"保留消息 ID、seen、游标及幂等墓碑；共享 rich/v2 缓存、全局日志、共享 Mission、跨订阅诊断引用不清理"}
		if slices.Contains(job.Categories, SubscriptionCleanupMemory) && !slices.Contains(job.Categories, SubscriptionCleanupAgentSessions) {
			job.Warnings = append(job.Warnings, "未选择 agent_sessions，已有智能体会话仍可能保留上下文")
		}
		if err := writeCleanupLedger(root, ledger); err != nil {
			return err
		}
		// Files/backup/session identities are processed before removing their inbox
		// evidence. Every completed stage is durable; an interrupted running stage
		// is idempotently repeated. No full-state Save is used anywhere here.
		for _, category := range []string{SubscriptionCleanupAttachments, SubscriptionCleanupBackups, SubscriptionCleanupMemory, SubscriptionCleanupAgentSessions, SubscriptionCleanupMessages, SubscriptionCleanupProcessing} {
			// A crash after publishing a failure must not turn a stopped job into
			// permission to run its remaining destructive stages.
			if slices.ContainsFunc(job.Results, func(r SubscriptionCleanupResult) bool { return r.Status == "failed" }) {
				break
			}
			if !slices.Contains(job.Categories, category) {
				continue
			}
			done := false
			for _, result := range job.Results {
				if result.Category == category {
					done = true
				}
			}
			if done {
				continue
			}
			result := SubscriptionCleanupResult{Category: category, Status: "completed", Message: "已清理该订阅的已知本地记录"}
			warnings, stageErr := s.cleanupCategory(root, *sub, *job, category, cfg)
			if len(warnings) > 0 {
				result.Status, result.Message = "partial", strings.Join(warnings, "；")
			}
			if stageErr != nil {
				result.Status, result.Message = "failed", "清理失败，保留未完成资源"
				job.Error = "所选类别清理失败，已停止后续清理；请检查本地存储及文件访问状态"
			}
			job.Results = append(job.Results, result)
			if err := writeCleanupLedger(root, ledger); err != nil {
				return err
			}
			if stageErr != nil {
				break
			}
		}
		job.Status, job.RequiresRestart = "completed", false
		for _, result := range job.Results {
			if result.Status != "completed" {
				job.Status = "partial"
			}
		}
		if len(job.Results) == 1 && job.Results[0].Status == "failed" {
			job.Status = "failed"
		}
		if err := writeCleanupLedger(root, ledger); err != nil {
			return err
		}
		// Drop every derived projection, then rebuild from committed disk state.
		// loadLocked replaces summaries as well as full bodies and proxy identities.
		s.archiveEpoch.Add(1)
		s.readStats = newInboxReadStats()
		s.residentSizes, s.residentBytes = map[string]int{}, 0
		if err := s.loadConfigured(retention, cfg); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) SubscriptionCleanupBlockers(subID string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return []string{"无法读取存储，拒绝清理"}
	}
	tx, err := s.db.beginTx()
	if err != nil {
		return []string{"无法检查全归档状态，拒绝清理"}
	}
	defer tx.Rollback()
	p, err := readProgress(context.Background(), tx, s.archiveRefLocked(subID))
	if err != nil {
		return []string{"无法检查消息归档，拒绝清理"}
	}
	if p.id != 0 {
		if err = exclusiveStreamTx(tx, p.id, p.binding); err != nil {
			return []string{"无法确认该归档仅属于当前订阅，拒绝清理"}
		}
	}
	blockers, err := cleanupBlockersTx(tx, subID, time.Now())
	if err != nil {
		return []string{"无法可靠检查全归档及 Talk 状态，拒绝清理"}
	}
	return blockers
}

func cleanupBlockersTx(tx *sql.Tx, subID string, now time.Time) ([]string, error) {
	rows, err := tx.Query("SELECT data FROM inbox WHERE json_extract(data, '$.subscription_id')=?", subID)
	if err != nil {
		return nil, err
	}
	reasons := map[string]bool{}
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			rows.Close()
			return nil, err
		}
		var item InboxItem
		if err := json.Unmarshal(data, &item); err != nil {
			rows.Close()
			return nil, err
		}
		if _, classified := item.Status.openClass(); !classified {
			reasons["存在无法识别的处理状态，拒绝清理"] = true
		}
		if item.Status == "processing" || item.AsyncExec || len(item.ActiveExecIDs) > 0 {
			reasons["存在进行中的处理或 execution"] = true
		}
		if cleanupUncertain(string(item.Status)) {
			reasons["存在未决外部副作用"] = true
		}
		for _, reaction := range item.TriggerReactions {
			if reaction.RemovedAt == nil && !reaction.ManualOverride {
				reasons["存在未清理 trigger reaction"] = true
			}
		}
		attempts := slices.Clone(item.ActionAttempts)
		for _, history := range item.ActionPlanHistory {
			attempts = append(attempts, history.Attempts...)
		}
		recent := func(t *time.Time) bool { return t != nil && !t.Before(now.Add(-replyBindingWindow)) }
		if recent(item.SentAt) || recent(item.ReactionSentAt) {
			reasons["最近外发尚在 15 分钟回显/撤回保护窗，请稍后清理"] = true
		}
		for _, attempt := range attempts {
			if attempt.Todo != nil && (cleanupUncertain(string(attempt.Todo.Create.Status)) || cleanupUncertain(string(attempt.Todo.BackgroundComment.Status)) || cleanupUncertain(string(attempt.Todo.Reminder.Status))) {
				reasons["存在未决 todo 子步骤"] = true
			}
			if attempt.DeliveryUncertain || cleanupUncertain(string(attempt.Status)) || cleanupUncertain(string(attempt.RecallStatus)) {
				reasons["存在当前或历史未决 action attempt"] = true
			}
			if recent(attempt.SentAt) || recent(attempt.RecallStartedAt) {
				reasons["最近外发尚在 15 分钟回显/撤回保护窗，请稍后清理"] = true
			}
			if attempt.Status == ActionDeliverySent && attempt.SentAt == nil {
				reasons["外发时间不明，不能确认已过回显保护窗"] = true
			}
		}
		if item.Status == "sent" && item.SentAt == nil {
			reasons["外发时间不明，不能确认已过回显保护窗"] = true
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	var outstanding bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM events WHERE scope=? AND status IN ('pending','held'))", subID).Scan(&outstanding); err != nil {
		return nil, err
	}
	if outstanding {
		reasons["有未完成的收件箱事件"] = true
	}
	var data []byte
	err = tx.QueryRow("SELECT value FROM kv WHERE key='talks'").Scan(&data)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil {
		var talks map[string]*TalkRecord
		if err := json.Unmarshal(data, &talks); err != nil {
			return nil, err
		}
		for _, talk := range talks {
			if talk != nil && (talk.Subscription.ID == subID || talk.PolicySubscriptionID == subID || talk.HistorySubscriptionID == subID) && (talk.Active() || talk.Delivery != nil || len(talk.Pending) > 0) {
				reasons["存在活动 Talk 或未决 App 投递"] = true
			}
		}
	}
	out := make([]string, 0, len(reasons))
	for reason := range reasons {
		out = append(out, reason)
	}
	sort.Strings(out)
	return out, nil
}

func cleanupUncertain(status string) bool {
	return status == "sending" || status == "unknown" || status == "recalling" || status == "uncertain"
}

func (s *Store) cleanupCategory(root *os.Root, sub dingconfig.SubscriptionConfig, job SubscriptionCleanupJob, category string, cfg *dingconfig.Config) ([]string, error) {
	switch category {
	case SubscriptionCleanupMessages:
		// Legacy files are upgrade backups and require the backups category.
		return nil, s.cleanupDatabase(job, false, false)
	case SubscriptionCleanupProcessing:
		return nil, s.cleanupDatabase(job, true, false)
	case SubscriptionCleanupAgentSessions:
		if err := s.cleanupDatabase(job, false, true); err != nil {
			return nil, err
		}
		warnings := cleanupWorkspaceFiles(root, sub.ID, []string{"tool-context.json", ".proxy.pid"}, cfg, s.dataDir)
		warnings = append(warnings, "仅移除订阅专属会话映射；外部 provider 历史、共享 execution workspace/registry 保留")
		return warnings, nil
	case SubscriptionCleanupMemory:
		warnings := cleanupWorkspaceFiles(root, sub.ID, []string{"memory", "memory.md", "profile.md", "style.md", "archive", "dreams"}, cfg, s.dataDir)
		if sub.Proxy.WorkDir != "" {
			warnings = append(warnings, "自定义 proxy workdir 不清理；AGENTS.md 等自定义规则保留")
		}
		return warnings, nil
	case SubscriptionCleanupAttachments:
		var warnings []string
		if !cleanupIdentifier.MatchString(sub.Platform) {
			warnings = append(warnings, "平台标识无法确认为安全路径，附件保留")
		} else if err := cleanupRemove(root, filepath.Join("attachments", sub.Platform, sub.ID)); err != nil {
			warnings = append(warnings, "订阅附件存在不安全路径或删除失败，已保留")
		}
		// Execution workspaces may be shared; only delete proven subscription-owned staging.
		warnings = append(warnings, cleanupWorkspaceFiles(root, sub.ID, []string{filepath.Join(".cc-stand", "images"), filepath.Join(".cc-stand", "attachments")}, cfg, s.dataDir)...)
		if strings.TrimSpace(sub.Proxy.WorkDir) != "" {
			warnings = append(warnings, "自定义 proxy workdir 中的附件暂存无法证明独占归属，保留")
		}
		warnings = append(warnings, "自定义/共享 execution workspace 中的附件暂存无法证明订阅独占归属，保留")
		// Inbox references cannot prove exclusive ownership of console uploads.
		if _, err := root.Lstat(filepath.Join("attachments", "console")); !errors.Is(err, os.ErrNotExist) {
			warnings = append(warnings, "console 附件无法证明独占归属，保留")
		}
		return warnings, nil
	case SubscriptionCleanupBackups:
		ref := s.archiveRefLocked(job.SubscriptionID)
		warnings := s.cleanImportedBackups(root, ref)
		return append(warnings, cleanupBackups(root, job, ref)...), nil
	}
	return nil, errors.New("bridge: 未知清理类别")
}

func (s *Store) cleanupDatabase(job SubscriptionCleanupJob, processing, sessions bool) error {
	if s.db == nil || s.db.db == nil {
		return ErrStoreClosed
	}
	if s.db.fileIdentity == nil {
		return errors.New("bridge: SQLite 文件身份未验证，拒绝清理")
	}
	if err := validateCleanupSQLitePaths(s.dataDir, map[string]os.FileInfo{"state.db": s.db.fileIdentity}); err != nil {
		return err
	}
	tx, err := s.db.beginTx()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if !processing && !sessions && slices.Contains(job.Categories, SubscriptionCleanupMessages) {
		if err := clearArchiveTx(tx, s.archiveRefLocked(job.SubscriptionID), job.Cutoff); err != nil {
			return err
		}
	}
	if err := cleanupDatabaseTx(tx, job, processing, sessions); err != nil {
		return err
	}
	return s.commitArchiveBindings(tx)
}

// Shared by the live startup writer and supported, standalone backup DBs.
// meta tombstones are intentionally outside State/full-state Save ownership.
func cleanupDatabaseTx(tx *sql.Tx, job SubscriptionCleanupJob, processing, sessions bool) error {
	sid := job.SubscriptionID
	if processing || slices.Contains(job.Categories, SubscriptionCleanupMessages) {
		if _, err := tx.Exec("INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=MAX(value,excluded.value)", cleanupCutoffPrefix+sid, fmt.Sprintf("%020d", job.Cutoff.UnixMilli())); err != nil {
			return err
		}
	}
	if processing || sessions {
		rows, err := tx.Query("SELECT data FROM inbox WHERE json_extract(data,'$.subscription_id')=?", sid)
		if err != nil {
			return err
		}
		proxy := map[string]struct{}{}
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				rows.Close()
				return err
			}
			var item InboxItem
			if err := json.Unmarshal(raw, &item); err != nil {
				rows.Close()
				return err
			}
			rememberProxyProviderSessionIDs(proxy, &item)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		var raw []byte
		err = tx.QueryRow("SELECT value FROM kv WHERE key='sessions'").Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			var current map[string]string
			if err := json.Unmarshal(raw, &current); err != nil {
				return err
			}
			if id := current["subscription:"+sid+":proxy"]; id != "" {
				proxy[id] = struct{}{}
			}
		}
		for id := range proxy {
			if _, err := tx.Exec("INSERT OR IGNORE INTO meta(key,value) VALUES(?,?)", cleanupProxyPrefix+id, "1"); err != nil {
				return err
			}
		}
	}
	if sessions {
		for _, category := range []string{"sessions", "session_agents", "prompt_hashes", "session_config_hashes"} {
			if err := cleanupKVTx(tx, category, func(key string, _ json.RawMessage) bool { return cleanupSessionKey(key, sid) }); err != nil {
				return err
			}
		}
	}
	if !processing {
		return nil
	}
	// Opaque dedup hashes cannot be re-keyed once their processing bodies are deleted.
	if _, err := tx.Exec(`INSERT OR IGNORE INTO meta(key,value)
SELECT ?, '1' WHERE EXISTS (SELECT 1 FROM program_notifications WHERE subscription_id=?)
OR EXISTS (SELECT 1 FROM todo_intent_index WHERE item_id IN (SELECT id FROM inbox WHERE json_extract(data,'$.subscription_id')=?))`, cleanupIdentityBoundPrefix+sid, sid, sid); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO meta(key,value)
SELECT 'subscription_cleanup_todo:'||intent_key||':'||item_id||':'||action_id,
json_object('item_id',item_id,'action_id',action_id,'payload_hash',payload_hash,'attempt_status',attempt_status,'resource_id',resource_id)
FROM todo_intent_index WHERE item_id IN (SELECT id FROM inbox WHERE json_extract(data,'$.subscription_id')=?)`, sid); err != nil {
		return err
	}
	for _, table := range []string{"todo_intent_index", "action_plan_index", "reaction_pending_index"} {
		if _, err := tx.Exec("DELETE FROM "+table+" WHERE item_id IN (SELECT id FROM inbox WHERE json_extract(data,'$.subscription_id')=?)", sid); err != nil {
			return err
		}
	}
	// Program notifications contain only IDs/hashes/time, but are moved out of
	// the active index so selected processing history is gone without admitting
	// a duplicate delivery. Their original dedup key remains a durable tombstone.
	if _, err := tx.Exec("INSERT OR IGNORE INTO meta(key,value) SELECT 'subscription_cleanup_notification:'||dedup_key, body_hash FROM program_notifications WHERE subscription_id=?", sid); err != nil {
		return err
	}
	for _, table := range []string{"program_notifications", "token_usage"} {
		if _, err := tx.Exec("DELETE FROM "+table+" WHERE subscription_id=?", sid); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("INSERT OR IGNORE INTO meta(key,value) SELECT ?||id, ? FROM inbox WHERE json_extract(data,'$.subscription_id')=?", cleanupItemPrefix, sid, sid); err != nil {
		return err
	}
	// 收件箱里这个对话的事件带着消息正文，和处理记录一起清掉；清理之后重新摄取的消息是新的事件。
	// 旧版备份里可能还没有这两张表。
	for table, column := range map[string]string{"events": "scope", "cc_routes": "sub_id"} {
		var exists int
		if err := tx.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			continue
		}
		if _, err := tx.Exec("DELETE FROM "+table+" WHERE "+column+"=?", sid); err != nil {
			return err
		}
	}
	if err := cleanupMissionLedgerTx(tx, sid, job.Cutoff); err != nil {
		return err
	}
	_, err := tx.Exec("DELETE FROM inbox WHERE json_extract(data,'$.subscription_id')=?", sid)
	return err
}

func cleanupSessionKey(key, sid string) bool {
	// Do not prefix-match sid: subscription:a must never claim a-long's keys,
	// nor execution:<workspace> mappings shared across subscriptions.
	prefix := "subscription:" + sid + ":"
	return strings.HasPrefix(key, prefix)
}

func cleanupKVTx(tx *sql.Tx, category string, remove func(string, json.RawMessage) bool) error {
	var data []byte
	err := tx.QueryRow("SELECT value FROM kv WHERE key=?", category).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(data, &values); err != nil {
		return err
	}
	changed := false
	for key, value := range values {
		if remove(key, value) {
			delete(values, key)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	data, err = json.Marshal(values)
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE kv SET value=? WHERE key=?", string(data), category)
	return err
}

func (s *Store) loadCleanupMetadataLocked() error {
	s.cleanupCutoffs = map[string]time.Time{}
	rows, err := s.db.db.Query("SELECT key,value FROM meta WHERE key GLOB 'subscription_cleanup_cutoff:*' OR key GLOB 'subscription_cleanup_proxy:*'")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return err
		}
		if strings.HasPrefix(key, cleanupProxyPrefix) {
			s.proxyProviderSessionIDs[strings.TrimPrefix(key, cleanupProxyPrefix)] = struct{}{}
			continue
		}
		millis, err := strconv.ParseInt(value, 10, 64)
		if err != nil || millis <= 0 {
			return errors.New("bridge: 清理截止水位损坏")
		}
		s.cleanupCutoffs[strings.TrimPrefix(key, cleanupCutoffPrefix)] = time.UnixMilli(millis)
	}
	return rows.Err()
}

// SubscriptionCleanupCutoff allows Engine to drop old remote input before
// building worker buffers/prompts. Store write barriers remain authoritative.
func (s *Store) SubscriptionCleanupCutoff(subID string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.messageCutoffLocked(subID)
}

func cleanupMessageAllowed(cutoff time.Time, message platformapi.Message) bool {
	if cutoff.IsZero() {
		return true
	}
	at := messageTime(message)
	// Unknown timestamps are not evidence that a remote message is new.
	return !at.IsZero() && at.After(cutoff)
}

func (s *Store) SubscriptionCleanupAllowsMessage(subID string, message platformapi.Message) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cleanupMessageAllowed(s.messageCutoffLocked(subID), message)
}

// checkCleanupItemTx is at the common raw persistence boundary, covering
// Insert/Upsert/Mutate/related inserts/full-state saves with transaction rollback.
func checkCleanupItemTx(tx *sql.Tx, item *InboxItem) error {
	if item == nil {
		return nil
	}
	var value string
	err := tx.QueryRow("SELECT value FROM meta WHERE key=?", cleanupItemPrefix+item.ID).Scan(&value)
	if err == nil {
		return ErrSubscriptionCleanupCutoff
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if item.ProgramNotification != nil {
		key := programNotificationDedupKey(item.ProgramNotification.Source, item.SubscriptionID, item.ProgramNotification.RequestID)
		err = tx.QueryRow("SELECT value FROM meta WHERE key=?", "subscription_cleanup_notification:"+key).Scan(&value)
		if err == nil {
			return ErrSubscriptionCleanupCutoff
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	err = tx.QueryRow("SELECT value FROM meta WHERE key=?", cleanupCutoffPrefix+item.SubscriptionID).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Unselected existing processing rows remain usable when only messages were
	// cleared. Deleted IDs above are never allowed back, even as console input.
	var previousData []byte
	err = tx.QueryRow("SELECT data FROM inbox WHERE id=?", item.ID).Scan(&previousData)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var previous InboxItem
	if err == nil {
		if err := json.Unmarshal(previousData, &previous); err != nil {
			return err
		}
	}
	millis, err := strconv.ParseInt(value, 10, 64)
	if err != nil || millis <= 0 {
		return errors.New("bridge: 清理截止水位损坏")
	}
	cutoff := time.UnixMilli(millis)
	for _, message := range item.AllMessages() {
		if message.ID == "" && message.Content == "" {
			continue
		}
		if item.ConsoleOrigin && message.ID == "" {
			continue
		}
		if !cleanupMessageAllowed(cutoff, message) {
			unchanged := slices.ContainsFunc(previous.AllMessages(), func(old platformapi.Message) bool {
				return previous.SubscriptionID == item.SubscriptionID && messageJSONEqual(old, message)
			})
			if !unchanged {
				return ErrSubscriptionCleanupCutoff
			}
		}
	}
	if len(previousData) == 0 && !item.CreatedAt.IsZero() && !item.CreatedAt.After(cutoff) {
		return ErrSubscriptionCleanupCutoff
	}
	return nil
}

// SQLite's native I/O does not use os.Root. Refuse symlinks and hardlink aliases
// in the trusted, exclusively locked data-dir. An optional snapshot captures
// existing identities and checks them on subsequent calls; absent files may be
// created by SQLite. This detects accidental replacement, not hostile same-UID
// processes continuously swapping files around the native SQLite open.
func validateCleanupSQLitePaths(dataDir string, snapshots ...map[string]os.FileInfo) error {
	var identities map[string]os.FileInfo
	if len(snapshots) > 0 {
		identities = snapshots[0]
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range []string{"state.db", "state.db-wal", "state.db-shm", "state.db-journal"} {
		info, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) && identities[name] == nil {
			continue
		}
		if err != nil {
			return fmt.Errorf("bridge: 检查 SQLite 文件 %s: %w", name, err)
		}
		if !info.Mode().IsRegular() {
			return errors.New("bridge: SQLite 文件路径不是普通文件，拒绝启动")
		}
		file, err := root.Open(name)
		if err != nil {
			return err
		}
		defer file.Close()
		actual, err := statUniqueSQLiteFile(file)
		if err != nil {
			return fmt.Errorf("bridge: 检查 SQLite 文件 %s: %w", name, err)
		}
		if !actual.Mode().IsRegular() || !os.SameFile(info, actual) {
			return fmt.Errorf("bridge: SQLite 文件 %s 身份已变更，拒绝写入", name)
		}
		if previous := identities[name]; previous != nil && !os.SameFile(previous, actual) {
			return fmt.Errorf("bridge: SQLite 文件 %s 身份已变更，拒绝写入", name)
		}
		if identities != nil {
			identities[name] = actual
		}
	}
	return nil
}

func cleanupParent(root *os.Root, path string) (*os.Root, string, error) {
	// 保留清理操作原有的反斜杠限制。迁移读取的路径由 filepath.Join 在本机生成。
	if strings.Contains(path, "\\") {
		return nil, "", errors.New("不安全的清理路径")
	}
	return openLocalParent(root, path)
}

// openLocalParent pins every directory component separately and verifies its
// inode. os.Root bounds traversal; Lstat + SameFile refuses symlink aliases
// even when they point to a different subscription inside the data directory.
func openLocalParent(root *os.Root, path string) (*os.Root, string, error) {
	if !filepath.IsLocal(path) || path == "." || filepath.Clean(path) != path {
		return nil, "", errors.New("不安全的清理路径")
	}
	parts := strings.Split(path, string(filepath.Separator))
	parent, err := root.OpenRoot(".")
	if err != nil {
		return nil, "", err
	}
	for _, part := range parts[:len(parts)-1] {
		info, err := parent.Lstat(part)
		if err != nil {
			parent.Close()
			return nil, "", err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			parent.Close()
			return nil, "", errors.New("清理路径包含符号链接或非目录")
		}
		next, err := parent.OpenRoot(part)
		parent.Close()
		if err != nil {
			return nil, "", err
		}
		actual, err := next.Stat(".")
		if err != nil || !os.SameFile(info, actual) {
			next.Close()
			return nil, "", errors.New("清理路径已变更")
		}
		parent = next
	}
	return parent, parts[len(parts)-1], nil
}

func cleanupReadFile(root *os.Root, path string) ([]byte, error) {
	parent, name, err := cleanupParent(root, path)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	return readRegularFile(parent, name)
}

func readRegularFile(parent *os.Root, name string) ([]byte, error) {
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("清理仅支持普通文件")
	}
	file, err := parent.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil, errors.New("清理文件已变更")
	}
	return io.ReadAll(file)
}

func cleanupAtomicWrite(root *os.Root, path string, data []byte) error {
	parent, name, err := cleanupParent(root, path)
	if err != nil {
		return err
	}
	defer parent.Close()
	if info, err := parent.Lstat(name); err == nil && !info.Mode().IsRegular() {
		return errors.New("清理拒绝覆盖非普通文件")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		return err
	}
	tmp := ".cleanup-" + hex.EncodeToString(token) + ".tmp"
	file, err := parent.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer parent.Remove(tmp)
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	if err := parent.Rename(tmp, name); err != nil {
		return err
	}
	dir, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func cleanupRemove(root *os.Root, path string) error {
	if strings.EqualFold(filepath.Base(path), "AGENTS.md") {
		return errors.New("自定义 AGENTS 规则保留")
	}
	parent, name, err := cleanupParent(root, path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer parent.Close()
	info, err := parent.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("符号链接保留")
	}
	if info.IsDir() {
		child, err := parent.OpenRoot(name)
		if err != nil {
			return err
		}
		actual, err := child.Stat(".")
		if err != nil || !os.SameFile(info, actual) {
			child.Close()
			return errors.New("清理目录已变更")
		}
		dir, err := child.Open(".")
		if err != nil {
			child.Close()
			return err
		}
		entries, err := dir.ReadDir(-1)
		dir.Close()
		if err != nil {
			child.Close()
			return err
		}
		var failures []error
		for _, entry := range entries {
			if err := cleanupRemove(child, entry.Name()); err != nil {
				failures = append(failures, err)
			}
		}
		child.Close()
		if err := errors.Join(failures...); err != nil {
			return err
		}
	} else if !info.Mode().IsRegular() {
		return errors.New("特殊文件保留")
	}
	if err := parent.Remove(name); err != nil {
		return err
	}
	dir, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func cleanupWorkspaceFiles(root *os.Root, sid string, names []string, cfg *dingconfig.Config, dataDir string) []string {
	if cfg == nil {
		return []string{"缺少配置，无法确认独占归属，保留工作目录文件"}
	}
	resolvedDataDir, err := cleanupWorkspacePath(dataDir)
	if err != nil {
		return []string{"无法确认数据目录的真实路径，保留工作目录文件"}
	}
	workspace, err := cleanupWorkspacePath(filepath.Join(resolvedDataDir, "subscriptions", sid))
	if err != nil {
		return []string{"无法确认订阅工作目录的真实路径，保留工作目录文件"}
	}
	// Implicit state directories remain in use even with a custom proxy cwd.
	var configuredDirs []string
	for _, sub := range cfg.Subscriptions {
		configuredDirs = append(configuredDirs, sub.Proxy.WorkDir, sub.Execution.WorkDir)
		if sub.ID != sid {
			configuredDirs = append(configuredDirs, filepath.Join(resolvedDataDir, "subscriptions", sub.ID))
		}
	}
	for _, agent := range cfg.Agents {
		configuredDirs = append(configuredDirs, agent.WorkDir)
	}
	for _, configured := range configuredDirs {
		if strings.TrimSpace(configured) == "" {
			continue
		}
		configured, err := cleanupWorkspacePath(dingconfig.ExpandPath(strings.TrimSpace(configured)))
		if err != nil {
			return []string{"无法确认配置 workdir 的真实路径及独占归属，保留工作目录文件"}
		}
		inside, err1 := cleanupWorkspacePathContains(workspace, configured)
		contains, err2 := cleanupWorkspacePathContains(configured, workspace)
		if err1 != nil || err2 != nil {
			return []string{"无法确认配置 workdir 的边界，保留工作目录文件"}
		}
		if inside || contains {
			return []string{"订阅工作目录与自定义/共享 workdir 重叠，保留工作目录文件"}
		}
	}
	// Resolved paths prove ownership, but deletion must still use the pinned root.
	var warnings []string
	for _, name := range names {
		if err := cleanupRemove(root, filepath.Join("subscriptions", sid, name)); err != nil {
			warnings = append(warnings, "工作目录 "+name+" 存在不安全路径或删除失败，保留未完成资源")
		}
	}
	return warnings
}

// Missing suffixes are allowed; dangling links must not be treated as missing paths.
func cleanupWorkspacePath(path string) (string, error) {
	if path == "" || path == "~" || strings.HasPrefix(path, "~/") {
		return "", errors.New("工作目录路径未解析")
	}
	// Lexical '..' cleanup cannot prove ownership across symlinks.
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == ".." {
			return "", errors.New("工作目录包含无法确认的父目录跳转")
		}
	}
	probe, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	var suffix []string
	for {
		_, err := os.Lstat(probe)
		if err == nil {
			resolved, err := filepath.EvalSymlinks(probe)
			if err != nil {
				return "", err
			}
			info, err := os.Stat(resolved)
			if err != nil {
				return "", err
			}
			if !info.IsDir() {
				return "", errors.New("工作目录路径不是目录")
			}
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return resolved, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return "", err
		}
		suffix = append(suffix, filepath.Base(probe))
		probe = parent
	}
}

// File identity also catches case aliases that EvalSymlinks may leave unchanged.
func cleanupWorkspacePathContains(parent, child string) (bool, error) {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false, err
	}
	if rel == "." || filepath.IsLocal(rel) {
		return true, nil
	}
	parentInfo, err := os.Stat(parent)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for {
		childInfo, err := os.Stat(child)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		if err == nil && os.SameFile(parentInfo, childInfo) {
			return true, nil
		}
		next := filepath.Dir(child)
		if next == child {
			return false, nil
		}
		child = next
	}
}

// Imported JSON stays at its original name even after a subscription rename.
// Only the explicitly selected backups category may remove verified inputs.
func (s *Store) cleanImportedBackups(root *os.Root, ref archiveRef) []string {
	rows, err := s.db.db.Query(`SELECT i.name,i.digest FROM message_imports i JOIN message_streams s USING(stream_id) JOIN message_bindings b USING(stream_id)
 WHERE b.subscription_id=? AND s.source_key=? AND NOT EXISTS(SELECT 1 FROM message_bindings other WHERE other.stream_id=s.stream_id AND other.binding_id<>b.binding_id)`, ref.sub, ref.source)
	if err != nil {
		return []string{"升级前备份归属校验失败，已保留"}
	}
	defer func() { _ = rows.Close() }()
	var warnings []string
	for rows.Next() {
		var name, digest string
		if err := rows.Scan(&name, &digest); err != nil || filepath.Base(name) != name || !filepath.IsLocal(name) || !strings.HasSuffix(name, ".json") {
			warnings = append(warnings, "升级前备份名称无法确认，已保留")
			continue
		}
		if err := removeImportedBackup(root, filepath.Join("messages", name), digest); err != nil && !errors.Is(err, os.ErrNotExist) {
			warnings = append(warnings, "升级前备份已变更或无法安全清理，已保留 "+name)
		}
	}
	if rows.Err() != nil {
		warnings = append(warnings, "升级前备份未全部读取")
	}
	return warnings
}

func removeImportedBackup(root *os.Root, path, digest string) error {
	parent, name, err := cleanupParent(root, path)
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	info, err := parent.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("invalid legacy backup type")
	}
	file, err := parent.Open(name)
	if err != nil {
		return err
	}
	actual, err := statUniqueSQLiteFile(file)
	if err != nil || !os.SameFile(info, actual) {
		return errors.Join(errors.New("unsafe legacy backup"), file.Close())
	}
	hash := sha256.New()
	_, err = io.Copy(hash, file)
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != digest {
		return errors.New("legacy backup has changed")
	}
	current, err := parent.Lstat(name)
	if err != nil || !os.SameFile(info, current) {
		return errors.New("legacy backup replaced")
	}
	return parent.Remove(name)
}

func cleanupMessageFile(root *os.Root, path string) error {
	data, err := cleanupReadFile(root, path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var mf map[string]json.RawMessage
	if err := json.Unmarshal(data, &mf); err != nil || mf == nil {
		return errors.New("消息文件损坏，未清理")
	}
	// An empty backup must not attest to a complete historical interval.
	delete(mf, "history_route")
	delete(mf, "history_coverage")
	delete(mf, "message_sequence")
	mf["messages"] = json.RawMessage(`[]`)
	data, err = json.Marshal(mf)
	if err != nil {
		return err
	}
	return cleanupAtomicWrite(root, path, data)
}

func cleanupBackups(root *os.Root, job SubscriptionCleanupJob, ref archiveRef) []string {
	var warnings []string
	var visit func(string, int)
	visit = func(path string, depth int) {
		info, err := root.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			warnings = append(warnings, "备份不安全路径已保留: "+path)
			return
		}
		if depth > 12 {
			warnings = append(warnings, "备份目录过深，保留: "+path)
			return
		}
		if info.IsDir() {
			parent, name, err := cleanupParent(root, path)
			if err != nil {
				warnings = append(warnings, "备份目录无法读取: "+path)
				return
			}
			child, err := parent.OpenRoot(name)
			parent.Close()
			if err != nil {
				warnings = append(warnings, "备份目录无法读取: "+path)
				return
			}
			actual, statErr := child.Stat(".")
			if statErr != nil || !os.SameFile(info, actual) {
				child.Close()
				warnings = append(warnings, "备份目录已变更: "+path)
				return
			}
			dir, err := child.Open(".")
			if err != nil {
				child.Close()
				warnings = append(warnings, "备份目录无法读取: "+path)
				return
			}
			entries, err := dir.ReadDir(-1)
			dir.Close()
			child.Close()
			if err != nil {
				warnings = append(warnings, "备份目录无法读取: "+path)
				return
			}
			for _, entry := range entries {
				visit(filepath.Join(path, entry.Name()), depth+1)
			}
			return
		}
		base := filepath.Base(path)
		switch {
		case strings.HasPrefix(base, "state.db") && (strings.HasSuffix(base, ".bak") || base == "state.db"):
			err = cleanupBackupDB(root, path, job, ref)
		case base == "state.json" || strings.HasPrefix(base, "state.json.") && strings.HasSuffix(base, ".bak"):
			err = cleanupBackupJSON(root, path, job.SubscriptionID)
		case filepath.Base(filepath.Dir(path)) == "messages" && base == job.SubscriptionID+".json":
			err = cleanupMessageFile(root, path)
		case strings.Contains(filepath.ToSlash(path), "/subscriptions/"):
			// Structured subscription backups admit only the same known memory and
			// runtime names. Never erase arbitrary files or AGENTS rules in a snapshot.
			parts := strings.SplitN(strings.SplitN(filepath.ToSlash(path), "/subscriptions/", 2)[1], "/", 2)
			if len(parts) != 2 || parts[0] != job.SubscriptionID {
				return
			}
			first := strings.Split(parts[1], "/")[0]
			if slices.Contains([]string{"memory", "archive", "dreams", "memory.md", "profile.md", "style.md", "tool-context.json", ".proxy.pid"}, first) {
				err = cleanupRemove(root, path)
			} else if !strings.EqualFold(first, "AGENTS.md") {
				warnings = append(warnings, "未知订阅备份文件保留: "+path)
			}
		case strings.HasSuffix(base, ".json") && filepath.Base(filepath.Dir(path)) == "messages":
			return // Another subscription's structured message shard.
		default:
			warnings = append(warnings, "未知或非结构化备份保留: "+path)
			return
		}
		if err != nil {
			warnings = append(warnings, "备份损坏、格式不支持或清理失败，保留: "+path)
		}
	}
	dir, err := root.Open(".")
	if err != nil {
		return []string{"备份目录无法枚举，保留"}
	}
	entries, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return []string{"备份目录无法枚举，保留"}
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "backups" || name == "state.json" || strings.HasPrefix(name, "state.json.") || strings.HasPrefix(name, "state.db") && strings.Contains(name, ".bak") {
			visit(name, 0)
		}
	}
	return warnings
}

func cleanupBackupDB(root *os.Root, path string, job SubscriptionCleanupJob, ref archiveRef) error {
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := root.Lstat(path + suffix); err == nil {
			return errors.New("备份数据库有 sidecar，无法确认一致性")
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	data, err := cleanupReadFile(root, path)
	if err != nil {
		return err
	}
	// SQLite receives only an isolated private copy, never a caller-controlled
	// filename or symlink. Publish its committed standalone image atomically.
	temp, err := os.MkdirTemp("", "cc-stand-cleanup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	dbPath := filepath.Join(temp, "state.db")
	if err := os.WriteFile(dbPath, data, 0600); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dbPath+"?_pragma=journal_mode(DELETE)&_pragma=synchronous(FULL)")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version string
	if err := tx.QueryRow("SELECT value FROM meta WHERE key='schema_version'").Scan(&version); err != nil {
		return err
	}
	if version != sqliteSchemaVersion && version != sqliteV14SchemaVersion && version != sqliteV13SchemaVersion && version != sqliteV12SchemaVersion && version != sqliteV11SchemaVersion {
		return errors.New("不支持的备份 schema")
	}
	if version != sqliteV11SchemaVersion {
		// Old maintenance snapshots can predate the first binding. Do not
		// claim an ambiguous or differently bound backup as this account's.
		var total, matched int
		if err := tx.QueryRow("SELECT count(*),count(CASE WHEN source_key=? THEN 1 END) FROM message_bindings JOIN message_streams USING(stream_id) WHERE subscription_id=?", ref.source, ref.sub).Scan(&total, &matched); err != nil {
			return err
		}
		if total != matched {
			return errors.New("无法确认备份的对话归属，已保留")
		}
		if err := clearArchiveTx(tx, ref, job.Cutoff); err != nil {
			return err
		}
	}
	if err := cleanupDatabaseTx(tx, job, true, true); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := db.Close(); err != nil {
		return err
	}
	data, err = os.ReadFile(dbPath)
	if err != nil {
		return err
	}
	return cleanupAtomicWrite(root, path, data)
}

func cleanupBackupJSON(root *os.Root, path, sid string) error {
	data, err := cleanupReadFile(root, path)
	if err != nil {
		return err
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal(data, &state); err != nil {
		return err
	}
	if state["inbox"] == nil {
		return errors.New("未知 JSON 备份 schema")
	}
	var inbox map[string]json.RawMessage
	if err := json.Unmarshal(state["inbox"], &inbox); err != nil {
		return err
	}
	for id, raw := range inbox {
		var item struct {
			SubscriptionID string `json:"subscription_id"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			return err
		}
		if item.SubscriptionID == sid {
			delete(inbox, id)
		}
	}
	state["inbox"], err = json.Marshal(inbox)
	if err != nil {
		return err
	}
	for _, key := range []string{"sessions", "session_agents", "prompt_hashes", "session_config_hashes"} {
		if state[key] == nil {
			continue
		}
		var values map[string]json.RawMessage
		if err := json.Unmarshal(state[key], &values); err != nil {
			return err
		}
		for name := range values {
			if cleanupSessionKey(name, sid) {
				delete(values, name)
			}
		}
		state[key], err = json.Marshal(values)
		if err != nil {
			return err
		}
	}
	data, err = json.Marshal(state)
	if err != nil {
		return err
	}
	return cleanupAtomicWrite(root, path, data)
}
