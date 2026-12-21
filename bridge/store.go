package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

type Store struct {
	usageWriter    *usageWriter
	dataDir        string
	path           string // retained for message-file paths (messages/<sub>.json)
	lock           *os.File
	mu             contextMutex
	healthSnapshot atomic.Pointer[InboxResidencyStats]
	state          *State
	db             *sqliteBackend
	// msgLastTime caches the newest message timestamp per subscription.
	// The daemon is the data-dir single writer, and every message-file write
	// goes through saveMsgFile while Store.mu is held, so successful writes can
	// refresh this cache at the same serialization point. A cold read lazily
	// populates the entry; failed writes and failed ID migrations leave the
	// previous cache ownership unchanged.
	msgLastTime map[string]time.Time
	// Durable cleanup admission watermarks; rebuilt from SQLite meta at startup.
	cleanupCutoffs map[string]time.Time
	// Residency observability (docs/inbox-residency-audit-20260820.md):
	// read-path classification counters plus a running estimate of the
	// resident inbox footprint. Observation-only; maintained under mu.
	readStats     *inboxReadStats
	residentSizes map[string]int
	residentBytes int64
	// inboxSummaries holds lightweight projections of rounds whose full body
	// stays archived in SQLite (startup load narrowing, L1b). Resident rounds
	// never have a summary entry; rehydration removes the summary.
	inboxSummaries map[string]inboxSummary
	// proxyProviderSessionIDs is a compact, monotonic projection of every
	// provider-native session id ever recorded by a Proxy EventRecord. It is
	// rebuilt while the SQLite inbox archive is streamed at startup and updated
	// after successful inbox commits, so session discovery never has to decode
	// the full archive on a request path.
	proxyProviderSessionIDs map[string]struct{}
	// faultPersist, when non-nil, is invoked before every persist; a non-nil
	// return aborts the persist with that error (test fault injection only).
	faultPersist func() error

	// Deterministic fault-injection seams for startup subscription migration.
	// Production leaves both nil and uses the SQLite transaction/os.Rename.
	migrationSave   func(*State) error
	migrationRename func(kind, oldPath, newPath string) error
}

// cloneState is an in-memory copy-on-write snapshot. JSON is used only as a
// convenient structural copier; nil map/slice semantics are restored from the
// source so rollback never changes writeability or optional-state meaning.
func cloneState(src *State) *State {
	b, _ := json.Marshal(src)
	var dst State
	_ = json.Unmarshal(b, &dst)
	sv, dv := reflect.ValueOf(src).Elem(), reflect.ValueOf(&dst).Elem()
	for i := 0; i < sv.NumField(); i++ {
		switch sv.Field(i).Kind() {
		case reflect.Map:
			if sv.Field(i).IsNil() {
				dv.Field(i).Set(reflect.Zero(dv.Field(i).Type()))
			} else if dv.Field(i).IsNil() {
				// omitempty drops a non-nil empty map from JSON. Restore the
				// source's writeability as well as its nil/non-nil semantics.
				dv.Field(i).Set(reflect.MakeMap(dv.Field(i).Type()))
			}
		case reflect.Slice:
			if sv.Field(i).IsNil() {
				dv.Field(i).Set(reflect.Zero(dv.Field(i).Type()))
			} else if dv.Field(i).IsNil() {
				dv.Field(i).Set(reflect.MakeSlice(dv.Field(i).Type(), 0, 0))
			}
		}
	}
	return &dst
}

// NewStore opens the data-dir store. An optional terminal-retention duration
// narrows the startup load: terminal rounds whose last activity is older than
// the retention load as lightweight summaries only, with their bodies read
// back from SQLite on demand (L1b residency narrowing). Zero or absent
// retention keeps the legacy full load.
func NewStore(dataDir string, loadRetention ...time.Duration) (*Store, error) {
	return newStore(dataDir, nil, loadRetention...)
}

func newStore(dataDir string, cleanupConfig *dingconfig.Config, loadRetention ...time.Duration) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	lock, err := acquireDirLock(dataDir)
	if err != nil {
		return nil, err
	}
	if err := validateCleanupSQLitePaths(dataDir); err != nil {
		releaseDirLock(lock)
		return nil, err
	}
	backend, err := openSQLiteBackend(dataDir)
	if err != nil {
		releaseDirLock(lock)
		return nil, err
	}
	retention := time.Duration(0)
	if len(loadRetention) > 0 && loadRetention[0] > 0 {
		retention = loadRetention[0]
	}
	s := &Store{
		dataDir:                 dataDir,
		path:                    filepath.Join(dataDir, "state.json"),
		lock:                    lock,
		db:                      backend,
		msgLastTime:             map[string]time.Time{},
		readStats:               newInboxReadStats(),
		residentSizes:           map[string]int{},
		inboxSummaries:          map[string]inboxSummary{},
		proxyProviderSessionIDs: map[string]struct{}{},
	}
	if err := s.load(retention); err != nil {
		backend.close()
		releaseDirLock(lock)
		return nil, err
	}
	if err := s.startupSubscriptionCleanup(cleanupConfig, retention); err != nil {
		backend.close()
		releaseDirLock(lock)
		return nil, err
	}
	s.mu.beforeUnlock = s.publishResidencyStatsLocked
	s.publishResidencyStatsLocked()
	s.usageWriter = newUsageWriter(s)
	return s, nil
}

// Close 释放 data_dir 排他锁。进程退出时 OS 也会自动释放，
// 显式调用主要供测试和优雅关停使用。
//
// db 的关闭与置 nil 在 s.mu 下完成：所有持久化路径（saveStateLocked、
// beginPersistTxLocked）都持 s.mu 后读取 s.db，Close 若不拿同一把锁，
// 一面是 s.db 字段本身的 data race，另一面是 check-then-close 窗口——
// writer 通过判空、事务已开，Close 再关掉底层 sql.DB，在飞写入报
// "database is closed" 而不是可识别的 ErrStoreClosed。判空只覆盖
// 「关闭完成后到达」的写入，这把锁才覆盖竞争本身（见
// docs/sqlite-persistence-design.md 与 TestStoreCloseSerializesWithInFlightPersist）。
//
// 目录锁句柄 s.lock 的摘取与置 nil 也在同一临界区内完成：关停路径会从
// 多处调用 Close，两个并发 Close 若都能读到非 nil 句柄，会双重 unlock/close
// 同一个目录锁，第二次 unlock 还可能释放掉其他进程随后刚获取的锁。锁内
// capture+nil、锁外只 release captured handle，syscall 不占 s.mu
// （见 TestStoreCloseConcurrentIdempotent）。
func (s *Store) Close() error {
	if s.usageWriter != nil {
		s.usageWriter.close()
	}
	s.mu.Lock()
	if s.db != nil {
		closeErr := s.db.close()
		s.db = nil
		if closeErr != nil {
			s.mu.Unlock()
			return closeErr
		}
	}
	lock := s.lock
	s.lock = nil
	s.mu.Unlock()
	releaseDirLock(lock)
	return nil
}

// acquireDirLock 对 data_dir 取排他锁（单写者强制）。
// 任何第二个写进程（旧 server、手动 daemon、poll-once）fail-fast，
// 防止两份内存态并发覆写同一持久化状态（见 docs/architecture-heavy-daemon.md）。
func acquireDirLock(dataDir string) (*os.File, error) {
	path := filepath.Join(dataDir, ".lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := lockFileExclusiveNonblock(f); err != nil {
		owner, _ := os.ReadFile(path)
		_ = f.Close()
		return nil, fmt.Errorf(
			"data_dir %q 已被另一个 cc-stand 进程占用（pid %s）：同一数据目录只允许一个写进程，请先停止它",
			dataDir, strings.TrimSpace(string(owner)))
	}
	_ = f.Truncate(0)
	_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())), 0)
	return f, nil
}

func releaseDirLock(f *os.File) {
	if f == nil {
		return
	}
	_ = unlockFile(f)
	_ = f.Close()
}

func (s *Store) load(retention time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked(retention)
}

func (s *Store) loadLocked(retention time.Duration) error {
	marker, hasMarker, err := s.db.metaGet("migrated")
	if err != nil {
		return err
	}
	if hasMarker {
		if marker != migrationMarkerComplete && marker != migrationMarkerFresh {
			return fmt.Errorf(
				"bridge: state.db 携带未知迁移标记 %q，本进程无法确认其权威性，拒绝启动；"+
					"请保留现有文件，并使用写入该标记的版本或从可验证备份恢复", marker)
		}
		version, hasVersion, err := s.db.metaGet(metaSchemaVersion)
		if err != nil {
			return err
		}
		if !hasVersion {
			return fmt.Errorf(
				"bridge: state.db 缺少 schema_version，本进程无法确认其格式，拒绝启动；" +
					"请保留现有文件，并使用能够识别该数据库的版本或从可验证备份恢复")
		}
		switch version {
		case sqliteSchemaVersion:
			// Current schema.
		case sqliteV11SchemaVersion, sqliteV10SchemaVersion, sqliteV9SchemaVersion, sqliteV8SchemaVersion, sqliteV7SchemaVersion:
			// Upgraded below.
		case sqliteV6SchemaVersion:
			// Upgraded below, together with older schemas.
		case sqliteV5SchemaVersion:
			if err := s.db.migrateSQLiteV5ToV6(); err != nil {
				return err
			}
		case sqliteV4SchemaVersion:
			if err := s.db.migrateSQLiteV4ToV5(); err != nil {
				return err
			}
			if err := s.db.migrateSQLiteV5ToV6(); err != nil {
				return err
			}
		case sqlitePreviousSchemaVersion:
			if err := s.db.migrateSQLiteV3ToV4(); err != nil {
				return err
			}
			if err := s.db.migrateSQLiteV4ToV5(); err != nil {
				return err
			}
			if err := s.db.migrateSQLiteV5ToV6(); err != nil {
				return err
			}
		case sqliteV2SchemaVersion:
			if err := s.db.migrateSQLiteV2ToV3(); err != nil {
				return err
			}
			if err := s.db.migrateSQLiteV3ToV4(); err != nil {
				return err
			}
			if err := s.db.migrateSQLiteV4ToV5(); err != nil {
				return err
			}
			if err := s.db.migrateSQLiteV5ToV6(); err != nil {
				return err
			}
		case sqliteLegacyV1SchemaVersion:
			if err := s.db.migrateSQLiteV1ToV2(); err != nil {
				return err
			}
			if err := s.db.migrateSQLiteV2ToV3(); err != nil {
				return err
			}
			if err := s.db.migrateSQLiteV3ToV4(); err != nil {
				return err
			}
			if err := s.db.migrateSQLiteV4ToV5(); err != nil {
				return err
			}
			if err := s.db.migrateSQLiteV5ToV6(); err != nil {
				return err
			}
		default:
			return fmt.Errorf(
				"bridge: state.db schema_version=%q 不被当前构建支持（需要 %q），拒绝启动；"+
					"请保留现有文件，并升级到写入该 schema 的版本或从可验证备份恢复", version, sqliteSchemaVersion)
		}
		if version == sqliteV9SchemaVersion || version == sqliteV10SchemaVersion || version == sqliteV11SchemaVersion {
			if err := s.db.checkPrototypeRoutes(); err != nil {
				return err
			}
		}
		if version != sqliteSchemaVersion && version != sqliteV11SchemaVersion {
			if version != sqliteV10SchemaVersion {
				if version != sqliteV9SchemaVersion {
					if version != sqliteV8SchemaVersion {
						if version != sqliteV7SchemaVersion {
							if err := s.db.migrateSQLiteV6ToV7(); err != nil {
								return err
							}
						}
						if err := s.db.migrateSQLiteV7ToV8(); err != nil {
							return err
						}
					}
					if err := s.db.migrateSQLiteV8ToV9(); err != nil {
						return err
					}
				}
				if err := s.db.migrateSQLiteV9ToV10(); err != nil {
					return err
				}
			}
			if err := s.db.migrateSQLiteV10ToV11(); err != nil {
				return err
			}
		}
		if version != sqliteSchemaVersion {
			if err := s.db.migrateSQLiteV11ToV12(); err != nil {
				return err
			}
		}
	} else {
		version, hasVersion, err := s.db.metaGet(metaSchemaVersion)
		if err != nil {
			return err
		}
		if hasVersion {
			return fmt.Errorf(
				"bridge: state.db 缺少迁移标记但携带 schema_version=%q，本进程无法确认其权威性，拒绝启动；"+
					"请保留现有文件，并使用能够识别该数据库的版本或从可验证备份恢复", version)
		}
		if evidence, found, err := sqliteAuthorityEvidence(s.dataDir); err != nil {
			return err
		} else if found {
			return fmt.Errorf(
				"bridge: state.db 缺少权威元数据，但发现 %s，表明 SQLite 可能曾是权威存储；"+
					"拒绝从旧 state.json 重新迁移，请保留现有文件并恢复或核验 state.db",
				evidence,
			)
		}
		if _, err := os.Stat(s.path); err == nil {
			if err := migrateStateJSON(s.dataDir, s.db); err != nil {
				return err
			}
		} else if os.IsNotExist(err) {
			if err := s.db.initializeFreshSchema(); err != nil {
				return err
			}
		} else {
			return fmt.Errorf("bridge: inspect legacy state.json: %w", err)
		}
	}
	if err := ensureSQLiteAuthorityFence(s.dataDir); err != nil {
		return err
	}
	if err := s.db.retireLegacyMissions(); err != nil {
		return err
	}
	cutoff := time.Time{}
	if retention > 0 {
		cutoff = time.Now().Add(-retention)
	}
	st, summaries, proxyProviderSessionIDs, err := s.db.loadStateWithMetadata(cutoff)
	if err != nil {
		return err
	}
	if err := s.db.recoverTokenUsage(); err != nil {
		return fmt.Errorf("bridge: recover token usage: %w", err)
	}
	normalizeState(st)
	s.state = st
	s.inboxSummaries = summaries
	s.proxyProviderSessionIDs = proxyProviderSessionIDs
	if err := s.loadCleanupMetadataLocked(); err != nil {
		return err
	}
	if s.readStats != nil {
		s.readStats.startupRowsLoaded = int64(len(st.Inbox) + len(summaries))
	}
	s.syncResidentSizesLocked()
	slog.Info("bridge: state loaded from SQLite",
		"inbox_rows", len(st.Inbox)+len(summaries),
		"inbox_resident", len(st.Inbox),
		"inbox_summaries", len(summaries),
		"missions", len(st.Missions),
		"sessions", len(st.Sessions))
	return nil
}

func (s *Store) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked()
}

// saveLocked persists the full state in one transaction. Only used for batch
// operations (subscription ID migration, orphan adoption) and explicit Save.
func (s *Store) saveLocked() error {
	return s.saveStateLocked(s.state)
}

func (s *Store) saveStateLocked(state *State) error {
	if s.faultPersist != nil {
		if err := s.faultPersist(); err != nil {
			return err
		}
	}
	if err := s.db.persistFullStateGuarded(state); err != nil {
		return err
	}
	for _, item := range state.Inbox {
		rememberProxyProviderSessionIDs(s.proxyProviderSessionIDs, item)
	}
	return nil
}

// beginPersistTxLocked opens a persist transaction after checking the test
// fault-injection hook. All targeted persist helpers go through this.
func (s *Store) beginPersistTxLocked() (*sql.Tx, error) {
	if s.faultPersist != nil {
		if err := s.faultPersist(); err != nil {
			return nil, err
		}
	}
	return s.db.beginTx()
}

// SetFaultPersist installs or clears the test fault-injection hook. It takes
// the store lock so callers may toggle the hook while background goroutines
// (watchdogs, workers) are persisting concurrently.
func (s *Store) SetFaultPersist(fn func() error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faultPersist = fn
}

func (s *Store) persistSessionsLocked() error {
	return s.persistSessionsContextLocked(context.Background())
}
func (s *Store) persistSessionsContextLocked(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.faultPersist != nil {
		if err := s.faultPersist(); err != nil {
			return err
		}
	}
	if s.db == nil || s.db.db == nil {
		return ErrStoreClosed
	}
	tx, err := s.db.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.db.persistKVContext(ctx, tx, "sessions", s.state.Sessions); err != nil {
		return err
	}
	if err := s.db.persistKVContext(ctx, tx, "session_agents", s.state.SessionAgents); err != nil {
		return err
	}
	if err := s.db.persistKVContext(ctx, tx, "prompt_hashes", s.state.PromptHashes); err != nil {
		return err
	}
	if err := s.db.persistKVContext(ctx, tx, "session_config_hashes", s.state.SessionConfigHashes); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) persistCursorsLocked(subID string) error {
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.db.persistCursors(tx, subID, s.state.Cursors[subID]); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) persistVerifiedMentionsLocked(subID string) error {
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.db.persistKV(tx, "verified_mentions", s.state.VerifiedMentions); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) persistPollCursorsLocked() error {
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.db.persistKV(tx, "poll_cursors", s.state.PollCursors); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) persistConversationScanCursorsLocked() error {
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.db.persistKV(tx, "conversation_scan_cursors", s.state.ConversationScanCursors); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) persistProfileIngestCursorsLocked() error {
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.db.persistKV(tx, "profile_ingest_cursors", s.state.ProfileIngestCursors); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) persistSubscriptionIngestIssuesLocked() error {
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.db.persistKV(tx, "subscription_ingest_issues", s.state.SubscriptionIngestIssues); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) persistPendingMentionsLocked() error {
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.db.persistKV(tx, "pending_default_group_mentions", s.state.PendingDefaultGroupMentions); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) persistSelfInfoLocked() error {
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.db.persistKV(tx, "self_info", s.state.SelfInfo); err != nil {
		return err
	}
	if err := s.db.persistKV(tx, "profile_self_info", s.state.ProfileSelfInfo); err != nil {
		return err
	}
	if err := s.db.persistKV(tx, "platform_self_info", s.state.PlatformSelfInfo); err != nil {
		return err
	}
	return tx.Commit()
}

// persistInboxItemLocked persists one resident round and returns the persisted
// payload size for the resident-footprint estimate.
func (s *Store) persistInboxItemLocked(id string) (int, error) {
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	size, err := s.db.persistInboxItem(tx, id, s.state.Inbox[id])
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	rememberProxyProviderSessionIDs(s.proxyProviderSessionIDs, s.state.Inbox[id])
	return size, nil
}

// persistInboxItemsLocked persists a batch of resident rounds in one
// transaction and returns each persisted payload size.
func (s *Store) persistInboxItemsLocked(ids []string) (map[string]int, error) {
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	sizes := make(map[string]int, len(ids))
	for _, id := range ids {
		size, err := s.db.persistInboxItem(tx, id, s.state.Inbox[id])
		if err != nil {
			return nil, err
		}
		sizes[id] = size
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for _, id := range ids {
		rememberProxyProviderSessionIDs(s.proxyProviderSessionIDs, s.state.Inbox[id])
	}
	return sizes, nil
}

// ProxyProviderSessionIDs returns the durable negative identity set used by
// the Execution catalog. Provider ids are opaque, high-entropy identities;
// once an id has been observed on a Proxy turn it must never be adoptable as
// an Execution, even after the subscription rotates to a newer Proxy session.
func (s *Store) ProxyProviderSessionIDs() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]bool, len(s.proxyProviderSessionIDs))
	for id := range s.proxyProviderSessionIDs {
		out[id] = true
	}
	return out
}

func rememberProxyProviderSessionIDs(dst map[string]struct{}, item *InboxItem) {
	if item == nil {
		return
	}
	for _, event := range item.Events {
		if !strings.EqualFold(strings.TrimSpace(event.Role), "proxy") {
			continue
		}
		if id := strings.TrimSpace(event.SessionID); id != "" {
			dst[id] = struct{}{}
		}
	}
}

func (s *Store) Session(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Sessions[key]
}

func (s *Store) SessionAgent(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.SessionAgents[key]
}

// SessionWithHash 返回 session ID，仅当存储的 prompt hash 与给定 hash 一致时。
// hash 不匹配说明 system prompt 已变更，旧 session 不可复用。
func (s *Store) SessionWithHash(key, promptHash string) string {
	return s.SessionWithHashAndAgent(key, promptHash, "")
}

// SessionWithHashAndAgent 返回 session ID，仅当 prompt hash 和 agent type 都匹配时复用。
func (s *Store) SessionWithHashAndAgent(key, promptHash, agentType string) string {
	return s.SessionWithRuntimeMetadata(key, promptHash, agentType, "")
}

// SessionWithRuntimeMetadata returns a persisted session only when every
// supplied compatibility fence matches. A non-empty configHash is strict:
// legacy records without that fingerprint are deliberately rotated once
// rather than resumed under runtime options that cannot be proven compatible.
func (s *Store) SessionWithRuntimeMetadata(key, promptHash, agentType, configHash string) string {
	id, _ := s.SessionWithRuntimeMetadataChecked(key, promptHash, agentType, configHash)
	return id
}

// SessionWithRuntimeMetadataChecked validates the complete persisted runtime
// fence. A mismatch is a durable rotation decision: all metadata is cleared
// in one Store mutation, and a failed save rolls the decision back.
func (s *Store) SessionWithRuntimeMetadataChecked(key, promptHash, agentType, configHash string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	mismatch := false
	if promptHash != "" && s.state.PromptHashes[key] != promptHash {
		mismatch = true
	}
	if agentType != "" {
		storedAgent := s.state.SessionAgents[key]
		if storedAgent == "" {
			storedAgent = legacySessionAgentType(s.state.Sessions[key])
		}
		if storedAgent != "" && storedAgent != agentType {
			mismatch = true
		}
	}
	if configHash != "" && s.state.SessionConfigHashes[key] != configHash {
		mismatch = true
	}
	if mismatch {
		old := s.cloneSessionMetadataLocked(key)
		s.clearSessionMetadataLocked(key)
		if err := s.persistSessionsLocked(); err != nil {
			s.restoreSessionMetadataLocked(key, old)
			return "", err
		}
		return "", nil
	}
	return s.state.Sessions[key], nil
}

type sessionMetadata struct {
	session, agent, prompt, config             string
	hasSession, hasAgent, hasPrompt, hasConfig bool
}

func (s *Store) cloneSessionMetadataLocked(key string) sessionMetadata {
	m := sessionMetadata{}
	m.session, m.hasSession = s.state.Sessions[key]
	m.agent, m.hasAgent = s.state.SessionAgents[key]
	m.prompt, m.hasPrompt = s.state.PromptHashes[key]
	m.config, m.hasConfig = s.state.SessionConfigHashes[key]
	return m
}
func (s *Store) restoreSessionMetadataLocked(key string, m sessionMetadata) {
	s.clearSessionMetadataLocked(key)
	if m.hasSession {
		s.state.Sessions[key] = m.session
	}
	if m.hasAgent {
		s.state.SessionAgents[key] = m.agent
	}
	if m.hasPrompt {
		s.state.PromptHashes[key] = m.prompt
	}
	if m.hasConfig {
		s.state.SessionConfigHashes[key] = m.config
	}
}

func (s *Store) clearSessionMetadataLocked(key string) {
	delete(s.state.Sessions, key)
	delete(s.state.SessionAgents, key)
	delete(s.state.PromptHashes, key)
	delete(s.state.SessionConfigHashes, key)
}

func (s *Store) SetSession(key, sessionID string) error {
	if sessionID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	oldSession, hadSession := s.state.Sessions[key]
	s.state.Sessions[key] = sessionID
	if err := s.persistSessionsLocked(); err != nil {
		if hadSession {
			s.state.Sessions[key] = oldSession
		} else {
			delete(s.state.Sessions, key)
		}
		return err
	}
	return nil
}

// ClearSession removes the stored session ID (and prompt hash) for the given key.
func (s *Store) ClearSession(key string) error {
	return s.clearSessionContext(context.Background(), key)
}
func (s *Store) clearSessionContext(ctx context.Context, key string) error {
	if err := s.mu.LockContext(ctx); err != nil {
		return err
	}
	defer s.mu.Unlock()
	oldSession, hadSession := s.state.Sessions[key]
	oldAgent, hadAgent := s.state.SessionAgents[key]
	oldHash, hadHash := s.state.PromptHashes[key]
	oldConfigHash, hadConfigHash := s.state.SessionConfigHashes[key]
	s.clearSessionMetadataLocked(key)
	if err := s.persistSessionsContextLocked(ctx); err != nil {
		if hadSession {
			s.state.Sessions[key] = oldSession
		}
		if hadAgent {
			s.state.SessionAgents[key] = oldAgent
		}
		if hadHash {
			s.state.PromptHashes[key] = oldHash
		}
		if hadConfigHash {
			s.state.SessionConfigHashes[key] = oldConfigHash
		}
		return err
	}
	return nil
}

// SetSessionWithHash 保存 session ID 及其对应的 prompt hash。
func (s *Store) SetSessionWithHash(key, sessionID, promptHash string) error {
	return s.SetSessionWithHashAndAgent(key, sessionID, promptHash, "")
}

// SetSessionWithHashAndAgent 保存 session ID、prompt hash 和创建该 session 的 agent 类型。
func (s *Store) SetSessionWithHashAndAgent(key, sessionID, promptHash, agentType string) error {
	return s.SetSessionWithRuntimeMetadata(key, sessionID, promptHash, agentType, "")
}

// SetSessionWithRuntimeMetadata atomically persists the complete set of
// session-bound compatibility fences together with the provider session ID.
func (s *Store) SetSessionWithRuntimeMetadata(key, sessionID, promptHash, agentType, configHash string) error {
	return s.setSessionWithRuntimeMetadataContext(context.Background(), key, sessionID, promptHash, agentType, configHash)
}
func (s *Store) setSessionWithRuntimeMetadataContext(ctx context.Context, key, sessionID, promptHash, agentType, configHash string) error {
	if sessionID == "" {
		return nil
	}
	if err := s.mu.LockContext(ctx); err != nil {
		return err
	}
	defer s.mu.Unlock()
	if s.db == nil {
		return ErrStoreClosed
	}
	oldSession, hadSession := s.state.Sessions[key]
	oldAgent, hadAgent := s.state.SessionAgents[key]
	oldHash, hadHash := s.state.PromptHashes[key]
	oldConfigHash, hadConfigHash := s.state.SessionConfigHashes[key]
	// Streaming chunks normally repeat these fences. Keep the identity/close
	// checks under their original locks, but avoid four unchanged KV writes.
	if hadSession && oldSession == sessionID && hadHash && oldHash == promptHash &&
		(agentType == "" || hadAgent && oldAgent == agentType) &&
		(configHash == "" && !hadConfigHash || configHash != "" && hadConfigHash && oldConfigHash == configHash) {
		return nil
	}
	s.state.Sessions[key] = sessionID
	if agentType != "" {
		if s.state.SessionAgents == nil {
			s.state.SessionAgents = map[string]string{}
		}
		s.state.SessionAgents[key] = agentType
	}
	if s.state.PromptHashes == nil {
		s.state.PromptHashes = map[string]string{}
	}
	s.state.PromptHashes[key] = promptHash
	if configHash != "" {
		if s.state.SessionConfigHashes == nil {
			s.state.SessionConfigHashes = map[string]string{}
		}
		s.state.SessionConfigHashes[key] = configHash
	} else {
		delete(s.state.SessionConfigHashes, key)
	}
	if err := s.persistSessionsContextLocked(ctx); err != nil {
		if hadSession {
			s.state.Sessions[key] = oldSession
		} else {
			delete(s.state.Sessions, key)
		}
		if hadAgent {
			s.state.SessionAgents[key] = oldAgent
		} else {
			delete(s.state.SessionAgents, key)
		}
		if hadHash {
			s.state.PromptHashes[key] = oldHash
		} else {
			delete(s.state.PromptHashes, key)
		}
		if hadConfigHash {
			s.state.SessionConfigHashes[key] = oldConfigHash
		} else {
			delete(s.state.SessionConfigHashes, key)
		}
		return err
	}
	return nil
}

func (s *Store) Seen(subscriptionID, messageID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.state.Cursors[subscriptionID] {
		if id == messageID {
			return true
		}
	}
	return false
}

func (s *Store) MarkSeen(subscriptionID, messageID string) error {
	if messageID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	previous, hadPrevious := s.state.Cursors[subscriptionID]
	ids := append(previous, messageID)
	if len(ids) > 1000 {
		ids = ids[len(ids)-1000:]
	}
	s.state.Cursors[subscriptionID] = ids
	if err := s.persistCursorsLocked(subscriptionID); err != nil {
		if hadPrevious {
			s.state.Cursors[subscriptionID] = previous
		} else {
			delete(s.state.Cursors, subscriptionID)
		}
		return err
	}
	return nil
}

func (s *Store) VerifiedMentionSeen(subscriptionID, messageID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.state.VerifiedMentions[subscriptionID] {
		if id == messageID {
			return true
		}
	}
	return false
}

func (s *Store) MarkVerifiedMentionSeen(subscriptionID, messageID string) error {
	if messageID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	previous, hadPrevious := s.state.VerifiedMentions[subscriptionID]
	ids := append(previous, messageID)
	if len(ids) > 1000 {
		ids = ids[len(ids)-1000:]
	}
	s.state.VerifiedMentions[subscriptionID] = ids
	if err := s.persistVerifiedMentionsLocked(subscriptionID); err != nil {
		if hadPrevious {
			s.state.VerifiedMentions[subscriptionID] = previous
		} else {
			delete(s.state.VerifiedMentions, subscriptionID)
		}
		return err
	}
	return nil
}

// MessageInInbox reports whether the message already belongs to any persisted
// round of the subscription. It is backed by the durable round_message_ids
// index (schema v3), so coverage survives terminal-round eviction and
// narrowed startup loads: historical message IDs never leave the queryable
// range (docs/inbox-residency-design.md, invariant 1).
func (s *Store) MessageInInbox(subscriptionID, messageID string) bool {
	if messageID == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.countPurposeReadLocked(InboxReadPurposeDedup)
	found, err := s.db.inboxMessageIDsPresent(subscriptionID, []string{messageID})
	if err != nil {
		slog.Warn("inbox dedup index query failed", "subscription", subscriptionID, "error", err)
		return false
	}
	return found[messageID]
}

// MessagesInInbox is the batch variant of MessageInInbox: one IN query per
// ingest batch instead of one query per message. Ingest is a single-threaded
// serial pipeline (PollOnce processes messages in order and every check plus
// persist happens under Store.mu), so the batch lookup is race-free. Empty
// message IDs are omitted from the result.
func (s *Store) MessagesInInbox(subscriptionID string, messageIDs []string) map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.countPurposeReadLocked(InboxReadPurposeDedup)
	query := make([]string, 0, len(messageIDs))
	for _, id := range messageIDs {
		if id != "" {
			query = append(query, id)
		}
	}
	found, err := s.db.inboxMessageIDsPresent(subscriptionID, query)
	if err != nil {
		slog.Warn("inbox dedup index batch query failed", "subscription", subscriptionID, "count", len(query), "error", err)
		return map[string]bool{}
	}
	return found
}

func (s *Store) PollCursor(subscriptionID string) PollCursor {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.PollCursors[subscriptionID]
}

func (s *Store) SetPollCursor(subscriptionID string, cursor PollCursor) error {
	if subscriptionID == "" || cursor.TimestampUnixMilli <= 0 || cursor.MessageID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.PollCursors == nil {
		s.state.PollCursors = map[string]PollCursor{}
	}
	current, hadCurrent := s.state.PollCursors[subscriptionID]
	if current.TimestampUnixMilli > cursor.TimestampUnixMilli {
		return nil
	}
	if current.TimestampUnixMilli == cursor.TimestampUnixMilli && current.MessageID == cursor.MessageID {
		return nil
	}
	s.state.PollCursors[subscriptionID] = cursor
	if err := s.persistPollCursorsLocked(); err != nil {
		if hadCurrent {
			s.state.PollCursors[subscriptionID] = current
		} else {
			delete(s.state.PollCursors, subscriptionID)
		}
		return err
	}
	return nil
}

// ConversationScanCursor returns the latest timestamp through which the
// subscription-scoped history source has been continuously scanned.
func (s *Store) ConversationScanCursor(subscriptionID string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.ConversationScanCursors[subscriptionID]
}

// SetConversationScanCursor monotonically advances the proven conversation
// history coverage boundary. Message discovery and local cache timestamps must
// never call this setter.
func (s *Store) SetConversationScanCursor(subscriptionID string, timestampUnixMilli int64) error {
	if strings.TrimSpace(subscriptionID) == "" || timestampUnixMilli <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.ConversationScanCursors == nil {
		s.state.ConversationScanCursors = map[string]int64{}
	}
	previous, hadPrevious := s.state.ConversationScanCursors[subscriptionID]
	if previous >= timestampUnixMilli {
		return nil
	}
	s.state.ConversationScanCursors[subscriptionID] = timestampUnixMilli
	if err := s.persistConversationScanCursorsLocked(); err != nil {
		if hadPrevious {
			s.state.ConversationScanCursors[subscriptionID] = previous
		} else {
			delete(s.state.ConversationScanCursors, subscriptionID)
		}
		return err
	}
	return nil
}

func (s *Store) SubscriptionIngestIssue(subscriptionID string) (SubscriptionIngestIssue, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	issue, ok := s.state.SubscriptionIngestIssues[subscriptionID]
	return issue, ok
}

// SubscriptionIngestIssues returns a copy of every recorded ingestion issue so
// HTTP handlers can render them without holding the store lock.
func (s *Store) SubscriptionIngestIssues() map[string]SubscriptionIngestIssue {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]SubscriptionIngestIssue, len(s.state.SubscriptionIngestIssues))
	for id, issue := range s.state.SubscriptionIngestIssues {
		out[id] = issue
	}
	return out
}

// NoteSubscriptionIngestIssue records or refreshes one subscription's durable
// ingestion problem. FirstSeenAt and Failures describe the *current* blocked
// stretch only: a resolved row in between means ingestion recovered, so counting
// on would make the console report one continuous outage. ExternalOrg stays
// sticky because organization membership does not change when a grant expires.
func (s *Store) NoteSubscriptionIngestIssue(subscriptionID string, issue SubscriptionIngestIssue) error {
	subscriptionID = strings.TrimSpace(subscriptionID)
	if subscriptionID == "" || strings.TrimSpace(issue.Kind) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.SubscriptionIngestIssues == nil {
		s.state.SubscriptionIngestIssues = map[string]SubscriptionIngestIssue{}
	}
	previous, hadPrevious := s.state.SubscriptionIngestIssues[subscriptionID]
	next := issue
	// A continuation is the same still-active problem recurring: accumulate the
	// failure count and keep the original FirstSeenAt. A resolved-in-between or
	// different-kind row starts a fresh stretch, so its counters restart.
	continuation := hadPrevious && previous.Active() && previous.Kind == issue.Kind
	if continuation {
		next.Failures = previous.Failures + 1
		// A zero previous FirstSeenAt only happens for a hand-written row; treat
		// this observation as the start of the current stretch below.
		if !previous.FirstSeenAt.IsZero() {
			next.FirstSeenAt = previous.FirstSeenAt
		}
	} else if next.Failures <= 0 {
		next.Failures = 1
	}
	if next.FirstSeenAt.IsZero() {
		next.FirstSeenAt = next.LastSeenAt
	}
	if hadPrevious {
		next.ExternalOrg = next.ExternalOrg || previous.ExternalOrg
	}
	next.ResolvedAt = nil
	s.state.SubscriptionIngestIssues[subscriptionID] = next
	if err := s.persistSubscriptionIngestIssuesLocked(); err != nil {
		if hadPrevious {
			s.state.SubscriptionIngestIssues[subscriptionID] = previous
		} else {
			delete(s.state.SubscriptionIngestIssues, subscriptionID)
		}
		return err
	}
	return nil
}

// ResolveSubscriptionIngestIssue marks the recorded issue as recovered. The row
// is kept instead of deleted: ExternalOrg remains a durable property of the
// conversation even after ingestion works again.
func (s *Store) ResolveSubscriptionIngestIssue(subscriptionID string, at time.Time) error {
	subscriptionID = strings.TrimSpace(subscriptionID)
	if subscriptionID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	previous, ok := s.state.SubscriptionIngestIssues[subscriptionID]
	if !ok || !previous.Active() {
		return nil
	}
	next := previous
	resolved := at
	if resolved.IsZero() {
		resolved = time.Now()
	}
	next.ResolvedAt = &resolved
	s.state.SubscriptionIngestIssues[subscriptionID] = next
	if err := s.persistSubscriptionIngestIssuesLocked(); err != nil {
		s.state.SubscriptionIngestIssues[subscriptionID] = previous
		return err
	}
	return nil
}

func (s *Store) ProfileIngestCursor(profile string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.ProfileIngestCursors[strings.TrimSpace(profile)]
}

func (s *Store) SetProfileIngestCursor(profile string, timestampUnixMilli int64) error {
	if timestampUnixMilli <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.ProfileIngestCursors == nil {
		s.state.ProfileIngestCursors = map[string]int64{}
	}
	profile = strings.TrimSpace(profile)
	previous, hadPrevious := s.state.ProfileIngestCursors[profile]
	if previous >= timestampUnixMilli {
		return nil
	}
	s.state.ProfileIngestCursors[profile] = timestampUnixMilli
	if err := s.persistProfileIngestCursorsLocked(); err != nil {
		if hadPrevious {
			s.state.ProfileIngestCursors[profile] = previous
		} else {
			delete(s.state.ProfileIngestCursors, profile)
		}
		return err
	}
	return nil
}

func (s *Store) PendingDefaultGroupMentions() map[string]PendingDefaultGroupMention {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]PendingDefaultGroupMention, len(s.state.PendingDefaultGroupMentions))
	for key, pending := range s.state.PendingDefaultGroupMentions {
		out[key] = pending
	}
	return out
}

func (s *Store) PutPendingDefaultGroupMention(key string, pending PendingDefaultGroupMention) error {
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("pending default group mention key is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.PendingDefaultGroupMentions == nil {
		s.state.PendingDefaultGroupMentions = map[string]PendingDefaultGroupMention{}
	}
	old, hadOld := s.state.PendingDefaultGroupMentions[key]
	s.state.PendingDefaultGroupMentions[key] = pending
	if err := s.persistPendingMentionsLocked(); err != nil {
		if hadOld {
			s.state.PendingDefaultGroupMentions[key] = old
		} else {
			delete(s.state.PendingDefaultGroupMentions, key)
		}
		return err
	}
	return nil
}

func (s *Store) ClearPendingDefaultGroupMention(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.state.PendingDefaultGroupMentions[key]
	if !ok {
		return nil
	}
	delete(s.state.PendingDefaultGroupMentions, key)
	if err := s.persistPendingMentionsLocked(); err != nil {
		s.state.PendingDefaultGroupMentions[key] = old
		return err
	}
	return nil
}

func cloneSelfInfo(info *platformapi.SelfInfo) *platformapi.SelfInfo {
	if info == nil {
		return nil
	}
	cp := *info
	return &cp
}

func (s *Store) SelfInfo() *platformapi.SelfInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneSelfInfo(s.state.SelfInfo)
}

func cloneProfileSelfInfo(infos map[string]*platformapi.SelfInfo) map[string]*platformapi.SelfInfo {
	cloned := make(map[string]*platformapi.SelfInfo, len(infos))
	for profile, info := range infos {
		cloned[profile] = cloneSelfInfo(info)
	}
	return cloned
}

func (s *Store) ProfileSelfInfo() map[string]*platformapi.SelfInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneProfileSelfInfo(s.state.ProfileSelfInfo)
}

func (s *Store) SetProfileSelfInfo(infos map[string]*platformapi.SelfInfo) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.state.ProfileSelfInfo
	s.state.ProfileSelfInfo = cloneProfileSelfInfo(infos)
	if err := s.persistSelfInfoLocked(); err != nil {
		s.state.ProfileSelfInfo = previous
		return err
	}
	return nil
}

func (s *Store) SetSelfInfo(info *platformapi.SelfInfo) error {
	if info == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := cloneSelfInfo(s.state.SelfInfo)
	s.state.SelfInfo = cloneSelfInfo(info)
	if err := s.persistSelfInfoLocked(); err != nil {
		s.state.SelfInfo = previous
		return err
	}
	return nil
}

func (s *Store) UpsertItem(item *InboxItem) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous, existed := s.state.Inbox[item.ID]
	// Store a clone so the Store owns the stored object. Callers may reuse
	// and mutate their own pointer before a later upsert; aliasing it into
	// state.Inbox would let post-upsert mutation corrupt live state outside
	// Store.mu and desynchronize the persisted row from the observed state.
	stored := cloneInboxItem(item)
	s.state.Inbox[item.ID] = stored
	size, err := s.persistInboxItemLocked(item.ID)
	if err != nil {
		if existed {
			s.state.Inbox[item.ID] = previous
		} else {
			delete(s.state.Inbox, item.ID)
		}
		s.noteResidentItemLocked(item.ID, previous, 0)
		return err
	}
	s.noteResidentItemLocked(item.ID, stored, size)
	return nil
}

func (s *Store) InsertItem(item *InboxItem) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.state.Inbox[item.ID]; exists {
		return false, nil
	}
	if _, archived := s.inboxSummaries[item.ID]; archived {
		// The durable row exists but is not resident; inserting would
		// overwrite archived history. Callers must mutate via rehydration.
		return false, nil
	}
	stored := cloneInboxItem(item)
	s.state.Inbox[item.ID] = stored
	size, err := s.persistInboxItemLocked(item.ID)
	if err != nil {
		delete(s.state.Inbox, item.ID)
		s.noteResidentItemLocked(item.ID, nil, 0)
		return false, err
	}
	s.noteResidentItemLocked(item.ID, stored, size)
	return true, nil
}

// MutateItemAndInsert atomically updates one inbox item and, when fn returns
// true, inserts the related items that do not already exist. This keeps an
// execution terminal transition and its durable result rounds in the same
// persistence commit: a crash can observe both or neither, never a completed
// origin with a missing result.
func (s *Store) MutateItemAndInsert(id string, related []*InboxItem, fn func(*InboxItem) bool) (*InboxItem, []string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	original, err := s.rehydrateItemLocked(id)
	if err != nil {
		return nil, nil, err
	}
	if original == nil {
		return nil, nil, os.ErrNotExist
	}
	candidate := cloneInboxItem(original)
	insertRelated := fn(candidate)
	createdIDs := make([]string, 0, len(related))
	if insertRelated {
		for _, item := range related {
			if item == nil || strings.TrimSpace(item.ID) == "" {
				continue
			}
			if _, exists := s.state.Inbox[item.ID]; exists {
				continue
			}
			s.state.Inbox[item.ID] = cloneInboxItem(item)
			createdIDs = append(createdIDs, item.ID)
		}
	}
	s.state.Inbox[id] = candidate
	allIDs := append([]string{id}, createdIDs...)
	sizes, err := s.persistInboxItemsLocked(allIDs)
	if err != nil {
		s.state.Inbox[id] = original
		for _, relatedID := range createdIDs {
			delete(s.state.Inbox, relatedID)
			s.noteResidentItemLocked(relatedID, nil, 0)
		}
		s.noteResidentItemLocked(id, original, 0)
		return nil, nil, err
	}
	for _, persistedID := range allIDs {
		s.noteResidentItemLocked(persistedID, s.state.Inbox[persistedID], sizes[persistedID])
	}
	return cloneInboxItem(candidate), createdIDs, nil
}

// MutateItemAndRelated atomically updates one primary item, selected existing
// related items, and optional inserts in one persistence commit. Execution
// terminal transitions use this to fence queued Progress Rounds before a final
// Result Round can become observable.
func (s *Store) MutateItemAndRelated(id string, relatedIDs []string, inserts []*InboxItem, fn func(*InboxItem, map[string]*InboxItem) bool) (*InboxItem, []string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	original, err := s.rehydrateItemLocked(id)
	if err != nil {
		return nil, nil, err
	}
	if original == nil {
		return nil, nil, os.ErrNotExist
	}
	primary := cloneInboxItem(original)
	related := make(map[string]*InboxItem, len(relatedIDs))
	originalRelated := make(map[string]*InboxItem, len(relatedIDs))
	for _, relatedID := range relatedIDs {
		if relatedID == "" || relatedID == id {
			continue
		}
		if existing := s.state.Inbox[relatedID]; existing != nil {
			originalRelated[relatedID] = existing
			related[relatedID] = cloneInboxItem(existing)
		}
	}
	insertItems := fn(primary, related)
	createdIDs := make([]string, 0, len(inserts))
	if insertItems {
		for _, item := range inserts {
			if item == nil || strings.TrimSpace(item.ID) == "" {
				continue
			}
			if _, exists := s.state.Inbox[item.ID]; exists {
				continue
			}
			s.state.Inbox[item.ID] = cloneInboxItem(item)
			createdIDs = append(createdIDs, item.ID)
		}
	}
	s.state.Inbox[id] = primary
	for relatedID, candidate := range related {
		s.state.Inbox[relatedID] = candidate
	}
	allIDs := append([]string{id}, createdIDs...)
	for relatedID := range related {
		allIDs = append(allIDs, relatedID)
	}
	sizes, err := s.persistInboxItemsLocked(allIDs)
	if err != nil {
		s.state.Inbox[id] = original
		for relatedID, previous := range originalRelated {
			s.state.Inbox[relatedID] = previous
			s.noteResidentItemLocked(relatedID, previous, 0)
		}
		for _, createdID := range createdIDs {
			delete(s.state.Inbox, createdID)
			s.noteResidentItemLocked(createdID, nil, 0)
		}
		s.noteResidentItemLocked(id, original, 0)
		return nil, nil, err
	}
	for _, persistedID := range allIDs {
		s.noteResidentItemLocked(persistedID, s.state.Inbox[persistedID], sizes[persistedID])
	}
	return cloneInboxItem(primary), createdIDs, nil
}

// Item returns a shallow copy of the round, or nil when it is unknown. Rounds
// evicted from memory (issue #688576) are read back from the SQLite archive,
// so callers see the same answer before and after eviction.
func (s *Store) Item(id string) *InboxItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.countPurposeReadLocked(InboxReadPurposePoint)
	item := s.state.Inbox[id]
	if item == nil {
		var err error
		item, err = s.readArchivedItemLocked(id)
		if err != nil {
			slog.Warn("read archived inbox item failed", "item", id, "error", err)
			return nil
		}
		if item != nil {
			s.readStats.archivedReads++
		}
	}
	if item == nil {
		return nil
	}
	cp := *item
	if item.SubscriptionMessage != nil {
		m := *item.SubscriptionMessage
		cp.SubscriptionMessage = &m
	}
	return &cp
}

// ItemSnapshot returns an immutable-enough deep copy for readers that iterate
// slice fields after releasing Store.mu (for example durable summaries).
// Evicted rounds are read back from the SQLite archive on demand.
func (s *Store) ItemSnapshot(id string) *InboxItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.countPurposeReadLocked(InboxReadPurposePoint)
	if item := s.state.Inbox[id]; item != nil {
		return cloneInboxItem(item)
	}
	item, err := s.readArchivedItemLocked(id)
	if err != nil {
		slog.Warn("read archived inbox item failed", "item", id, "error", err)
		return nil
	}
	if item != nil {
		s.readStats.archivedReads++
	}
	return cloneInboxItem(item)
}

func cloneInboxItem(item *InboxItem) *InboxItem {
	if item == nil {
		return nil
	}
	cp := *item
	cp.ConsoleContext = append([]string(nil), item.ConsoleContext...)
	cp.RoutedContext = append([]routeBackground(nil), item.RoutedContext...)
	cp.RouteIDs = append([]string(nil), item.RouteIDs...)
	if item.OwnerCommand != nil {
		command := *item.OwnerCommand
		cp.OwnerCommand = &command
	}
	if item.MissionLink != nil {
		link := *item.MissionLink
		cp.MissionLink = &link
	}
	if cp.Message.QuotedMessage != nil {
		quote := *cp.Message.QuotedMessage
		cp.Message.QuotedMessage = &quote
	}
	cp.Messages = append([]platformapi.Message(nil), item.Messages...)
	for index := range cp.Messages {
		if cp.Messages[index].QuotedMessage != nil {
			quote := *cp.Messages[index].QuotedMessage
			cp.Messages[index].QuotedMessage = &quote
		}
	}
	cp.TriggerReactions = append([]TriggerReaction(nil), item.TriggerReactions...)
	for index := range cp.TriggerReactions {
		if item.TriggerReactions[index].RemovedAt != nil {
			removedAt := *item.TriggerReactions[index].RemovedAt
			cp.TriggerReactions[index].RemovedAt = &removedAt
		}
	}
	cp.TriggeredMessageIDs = append([]string(nil), item.TriggeredMessageIDs...)
	cp.MissionProjectedAssignmentRefs = append([]string(nil), item.MissionProjectedAssignmentRefs...)
	cp.ReplyAtOpenIDs = append([]string(nil), item.ReplyAtOpenIDs...)
	cp.Instructions = append([]UserInstruction(nil), item.Instructions...)
	for index := range cp.Instructions {
		cp.Instructions[index].ConsoleContext = append([]string(nil), item.Instructions[index].ConsoleContext...)
		cp.Instructions[index].Attachments = append([]platformapi.Attachment(nil), item.Instructions[index].Attachments...)
	}
	cp.Events = append([]EventRecord(nil), item.Events...)
	for index := range cp.Events {
		cp.Events[index].Metadata = cloneAnyMap(item.Events[index].Metadata)
		cp.Events[index].RawToolInput = cloneAnyMap(item.Events[index].RawToolInput)
		cp.Events[index].Questions = append([]agentruntime.UserQuestion(nil), item.Events[index].Questions...)
	}
	cp.ExecResults = append([]ExecResultEvent(nil), item.ExecResults...)
	cp.ExecutionProgress = append([]ExecutionProgressEvent(nil), item.ExecutionProgress...)
	cp.ExecutionProgressStates = append([]ExecutionProgressState(nil), item.ExecutionProgressStates...)
	for index := range cp.ExecutionProgressStates {
		cp.ExecutionProgressStates[index].RoundIDs = append([]string(nil), item.ExecutionProgressStates[index].RoundIDs...)
	}
	cp.ActiveExecIDs = append([]string(nil), item.ActiveExecIDs...)
	cp.ActionPlan = cloneActionPlan(item.ActionPlan)
	cp.ActionAttempts = append([]ActionAttempt(nil), item.ActionAttempts...)
	cp.ActionPlanHistory = make([]ActionPlanRecord, len(item.ActionPlanHistory))
	for index := range item.ActionPlanHistory {
		cp.ActionPlanHistory[index] = item.ActionPlanHistory[index]
		cp.ActionPlanHistory[index].Plan = cloneActionPlan(item.ActionPlanHistory[index].Plan)
		cp.ActionPlanHistory[index].Attempts = cloneActionAttempts(item.ActionPlanHistory[index].Attempts)
	}
	for index := range cp.ActionAttempts {
		if item.ActionAttempts[index].StartedAt != nil {
			startedAt := *item.ActionAttempts[index].StartedAt
			cp.ActionAttempts[index].StartedAt = &startedAt
		}
		if item.ActionAttempts[index].SentAt != nil {
			sentAt := *item.ActionAttempts[index].SentAt
			cp.ActionAttempts[index].SentAt = &sentAt
		}
		if item.ActionAttempts[index].RecallStartedAt != nil {
			startedAt := *item.ActionAttempts[index].RecallStartedAt
			cp.ActionAttempts[index].RecallStartedAt = &startedAt
		}
		if item.ActionAttempts[index].RecalledAt != nil {
			recalledAt := *item.ActionAttempts[index].RecalledAt
			cp.ActionAttempts[index].RecalledAt = &recalledAt
		}
		if item.ActionAttempts[index].Todo != nil {
			progress := *item.ActionAttempts[index].Todo
			cp.ActionAttempts[index].Todo = &progress
		}
	}
	if item.Decision != nil {
		decision := *item.Decision
		cp.Decision = &decision
	}
	if item.SentAt != nil {
		sentAt := *item.SentAt
		cp.SentAt = &sentAt
	}
	if item.ReactionSentAt != nil {
		reactionSentAt := *item.ReactionSentAt
		cp.ReactionSentAt = &reactionSentAt
	}
	return &cp
}

func cloneAnyMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := make(map[string]any, len(src))
	for key, value := range src {
		dst[key] = value
	}
	return dst
}

func (s *Store) MutateItem(id string, fn func(*InboxItem)) (*InboxItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, err := s.rehydrateItemLocked(id)
	if err != nil {
		return nil, err
	}
	if item == nil {
		return nil, os.ErrNotExist
	}
	candidate := cloneInboxItem(item)
	fn(candidate)
	s.state.Inbox[id] = candidate
	size, err := s.persistInboxItemLocked(id)
	if err != nil {
		s.state.Inbox[id] = item
		s.noteResidentItemLocked(id, item, 0)
		return nil, err
	}
	s.noteResidentItemLocked(id, candidate, size)
	return cloneInboxItem(candidate), nil
}

// ChildCountOf 返回 ParentID == parentID 的子 item 数量。
func (s *Store) ChildCountOf(parentID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, item := range s.state.Inbox {
		if item.ParentID == parentID {
			n++
		}
	}
	return n
}

type SubscriptionMigrationStats struct {
	Migrated      int  `json:"migrated"`
	Skipped       int  `json:"skipped"`
	Errors        int  `json:"errors"`
	MessagesMoved bool `json:"messages_moved,omitempty"`
	WorkdirMoved  bool `json:"workdir_moved,omitempty"`
}

type subscriptionMigrationState struct {
	state                *State
	cleanupMetadata      map[string]string
	roundMessageIDs      []subscriptionMigrationMessageID
	programNotifications []subscriptionMigrationNotification
	cleanupCutoffs       map[string]time.Time
	err                  error
}

type subscriptionMigrationMessageID struct {
	messageID, subscriptionID, itemID string
}

type subscriptionMigrationNotification struct {
	dedupKey, source, subscriptionID, requestID, bodyHash, itemID, createdAt string
}

func (s *Store) subscriptionMigrationSnapshot() *subscriptionMigrationState {
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := &subscriptionMigrationState{}
	if err := s.rehydrateAllSummariesLocked(); err != nil {
		snapshot.err = fmt.Errorf("rehydrate archived rounds before migration snapshot: %w", err)
		return snapshot
	}
	tx, err := s.db.beginTx()
	if err != nil {
		snapshot.err = err
		return snapshot
	}
	defer tx.Rollback()
	if err := readSubscriptionMigrationSnapshotTx(tx, snapshot); err != nil {
		snapshot.err = err
		return snapshot
	}
	snapshot.state = cloneState(s.state)
	snapshot.cleanupCutoffs = make(map[string]time.Time, len(s.cleanupCutoffs))
	for sid, cutoff := range s.cleanupCutoffs {
		snapshot.cleanupCutoffs[sid] = cutoff
	}
	return snapshot
}

func (s *Store) restoreSubscriptionMigrationSnapshot(snapshot *subscriptionMigrationState) error {
	if snapshot == nil {
		return fmt.Errorf("restore subscription migration: missing snapshot")
	}
	if snapshot.err != nil {
		return fmt.Errorf("restore subscription migration: invalid snapshot: %w", snapshot.err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	candidate := cloneState(snapshot.state)
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return fmt.Errorf("restore subscription migration: %w", err)
	}
	defer tx.Rollback()
	if err := s.db.restoreSubscriptionMigrationSnapshotTx(tx, snapshot, candidate); err != nil {
		return fmt.Errorf("restore subscription migration state: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit subscription migration rollback: %w", err)
	}
	s.state = candidate
	s.cleanupCutoffs = make(map[string]time.Time, len(snapshot.cleanupCutoffs))
	for sid, cutoff := range snapshot.cleanupCutoffs {
		s.cleanupCutoffs[sid] = cutoff
	}
	s.syncResidentSizesLocked()
	// Resource rollback moves files back, so timestamps must be derived again.
	s.msgLastTime = map[string]time.Time{}
	return nil
}

func (s *Store) rollbackSubscriptionResources(oldID, newID string, messagesMoved, workdirMoved bool) error {
	dir := filepath.Dir(s.path)
	var result error
	for _, entry := range []struct {
		paths [2]string
		moved bool
	}{
		{[2]string{filepath.Join(dir, "messages", oldID+".json"), filepath.Join(dir, "messages", newID+".json")}, messagesMoved},
		{[2]string{filepath.Join(dir, "subscriptions", oldID), filepath.Join(dir, "subscriptions", newID)}, workdirMoved},
	} {
		if !entry.moved {
			continue
		}
		paths := entry.paths
		if _, err := os.Stat(paths[1]); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			result = errors.Join(result, err)
			continue
		}
		if _, err := os.Stat(paths[0]); err == nil {
			result = errors.Join(result, fmt.Errorf("rollback subscription resource %q: source already exists", paths[0]))
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
			continue
		}
		if err := os.Rename(paths[1], paths[0]); err != nil {
			result = errors.Join(result, err)
		}
	}
	return result
}

// errSubscriptionMigrationTargetConflict 表示迁移目标 key/资源已被别的订阅数据占据。
// 这是订阅间确定性 ID 碰撞，调用方应按订阅降级跳过，而不是让整次启动失败。
var errSubscriptionMigrationTargetConflict = errors.New("subscription migration target conflict")

const cleanupIdentityBoundPrefix = "subscription_cleanup_identity_bound:"

var errSubscriptionMigrationIdentityBound = errors.New("subscription migration blocked by identity-bound cleanup tombstones")

// MigrateSubscriptionID 将 inbox items 和消息文件中的旧 subscription ID 替换为新 ID。
// 在启动时调用，用于从随机 ID 迁移到确定性 ID。
func (s *Store) MigrateSubscriptionID(oldID, newID string, derive ...func(dingconfig.SourceConfig) string) (SubscriptionMigrationStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats := SubscriptionMigrationStats{}
	if oldID == "" || newID == "" || oldID == newID {
		return stats, nil
	}
	if s.db == nil || s.db.db == nil {
		return stats, ErrStoreClosed
	}
	for _, sid := range []string{oldID, newID} {
		_, bound, err := s.db.metaGet(cleanupIdentityBoundPrefix + sid)
		if err != nil {
			return stats, err
		}
		if bound {
			stats.Skipped++
			return stats, fmt.Errorf("subscription %q: %w", sid, errSubscriptionMigrationIdentityBound)
		}
	}
	// Migration rewrites every round of the affected subscriptions; archived
	// (summary-only) rounds must be resident first so none are skipped.
	if err := s.rehydrateAllSummariesLocked(); err != nil {
		return stats, fmt.Errorf("rehydrate archived rounds before migration: %w", err)
	}
	candidate := cloneState(s.state)
	stateChanged, recordErr := migrateMissionRecordSubscription(candidate, oldID, newID)
	if recordErr != nil {
		return stats, recordErr
	}
	for _, item := range candidate.Inbox {
		if item.SubscriptionID == oldID {
			item.SubscriptionID = newID
			stats.Migrated++
			stateChanged = true
		}
	}
	for _, aggregate := range candidate.Missions {
		if aggregate == nil {
			continue
		}
		if aggregate.Mission.OriginSubscriptionID == oldID {
			aggregate.Mission.OriginSubscriptionID = newID
			aggregate.Mission.BeginIntentKey = migrateSubscriptionIntentKey(aggregate.Mission.BeginIntentKey, oldID, newID)
			stateChanged = true
		}
		for index := range aggregate.Steps {
			if aggregate.Steps[index].TargetSubscriptionID == oldID {
				aggregate.Steps[index].TargetSubscriptionID = newID
				stateChanged = true
			}
		}
		for index := range aggregate.Observations {
			if aggregate.Observations[index].TargetSubscriptionID == oldID {
				aggregate.Observations[index].TargetSubscriptionID = newID
				aggregate.Observations[index].IntentKey = migrateSubscriptionIntentKey(aggregate.Observations[index].IntentKey, oldID, newID)
				stateChanged = true
			}
		}
	}
	if cursor, ok := candidate.Cursors[oldID]; ok {
		candidate.Cursors[newID] = cursor
		delete(candidate.Cursors, oldID)
		stateChanged = true
	}
	if mentions, ok := candidate.VerifiedMentions[oldID]; ok {
		candidate.VerifiedMentions[newID] = mentions
		delete(candidate.VerifiedMentions, oldID)
		stateChanged = true
	}
	if cursor, ok := candidate.PollCursors[oldID]; ok {
		if candidate.PollCursors == nil {
			candidate.PollCursors = map[string]PollCursor{}
		}
		candidate.PollCursors[newID] = cursor
		delete(candidate.PollCursors, oldID)
		stateChanged = true
	}
	if cursor, ok := candidate.ConversationScanCursors[oldID]; ok {
		if candidate.ConversationScanCursors == nil {
			candidate.ConversationScanCursors = map[string]int64{}
		}
		candidate.ConversationScanCursors[newID] = cursor
		delete(candidate.ConversationScanCursors, oldID)
		stateChanged = true
	}
	if issue, ok := candidate.SubscriptionIngestIssues[oldID]; ok {
		candidate.SubscriptionIngestIssues[newID] = issue
		delete(candidate.SubscriptionIngestIssues, oldID)
		stateChanged = true
	}
	candidateStore := &Store{state: candidate}
	for _, pair := range [][2]string{
		{oldID + ":proxy", newID + ":proxy"},
		{oldID + ":execution", newID + ":execution"},
		{"subscription:" + oldID + ":proxy", "subscription:" + newID + ":proxy"},
		{"subscription:" + oldID + ":execution", "subscription:" + newID + ":execution"},
		{oldID, newID},
	} {
		sourceMetadata := candidateStore.cloneSessionMetadataLocked(pair[0])
		if !sourceMetadata.hasSession && !sourceMetadata.hasAgent && !sourceMetadata.hasPrompt && !sourceMetadata.hasConfig {
			continue
		}
		targetMetadata := candidateStore.cloneSessionMetadataLocked(pair[1])
		if targetMetadata.hasSession || targetMetadata.hasAgent || targetMetadata.hasPrompt || targetMetadata.hasConfig {
			stats.Errors++
			return stats, fmt.Errorf("migrate subscription session key %q: target conflict: %w", pair[1], errSubscriptionMigrationTargetConflict)
		}
		if migrateSessionMetadataRecordLocked(candidateStore, pair[0], pair[1]) {
			stateChanged = true
		}
	}
	dir := filepath.Dir(s.path)
	renames := []struct{ kind, oldPath, newPath string }{
		{"messages", filepath.Join(dir, "messages", oldID+".json"), filepath.Join(dir, "messages", newID+".json")},
		{"workdir", filepath.Join(dir, "subscriptions", oldID), filepath.Join(dir, "subscriptions", newID)},
	}
	completed := make([]struct{ kind, oldPath, newPath string }, 0, len(renames))
	rollback := func() error {
		var rollbackErr error
		for index := len(completed) - 1; index >= 0; index-- {
			rename := completed[index]
			if err := os.Rename(rename.newPath, rename.oldPath); err != nil {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("rollback %s rename: %w", rename.kind, err))
			}
		}
		return rollbackErr
	}
	for _, rename := range renames {
		if _, err := os.Stat(rename.oldPath); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			stats.Errors++
			return stats, errors.Join(fmt.Errorf("stat legacy subscription %s: %w", rename.kind, err), rollback())
		}
		if _, err := os.Stat(rename.newPath); err == nil {
			stats.Errors++
			if rename.kind == "messages" {
				return stats, errors.Join(fmt.Errorf("rename message file: target already exists"), errSubscriptionMigrationTargetConflict, rollback())
			}
			return stats, errors.Join(fmt.Errorf("rename subscription directory: target already exists"), errSubscriptionMigrationTargetConflict, rollback())
		} else if !errors.Is(err, os.ErrNotExist) {
			stats.Errors++
			return stats, errors.Join(fmt.Errorf("stat target subscription %s: %w", rename.kind, err), rollback())
		}
		renameFn := os.Rename
		if s.migrationRename != nil {
			renameFn = func(oldPath, newPath string) error { return s.migrationRename(rename.kind, oldPath, newPath) }
		}
		if err := renameFn(rename.oldPath, rename.newPath); err != nil {
			stats.Errors++
			return stats, errors.Join(fmt.Errorf("migrate subscription %s: %w", rename.kind, err), rollback())
		}
		completed = append(completed, rename)
		if rename.kind == "messages" {
			stats.MessagesMoved = true
		} else if rename.kind == "workdir" {
			stats.WorkdirMoved = true
		}
	}
	// Cleanup fences and message-ID tombstones must migrate even without resident state changes.
	cutoff, err := func() (time.Time, error) {
		tx, err := s.beginPersistTxLocked()
		if err != nil {
			return time.Time{}, err
		}
		defer tx.Rollback()
		cutoff, err := s.db.writeSubscriptionMigrationTx(tx, candidate, oldID, newID)
		if err != nil {
			return time.Time{}, err
		}
		// Injected save failures must roll back state and cleanup metadata together.
		if s.migrationSave != nil {
			if err := s.migrationSave(candidate); err != nil {
				return time.Time{}, err
			}
		}
		if err := tx.Commit(); err != nil {
			return time.Time{}, err
		}
		return cutoff, nil
	}()
	if err != nil {
		stats.Errors++
		return stats, errors.Join(fmt.Errorf("persist subscription migration: %w", err), rollback())
	}
	if !cutoff.IsZero() {
		if s.cleanupCutoffs == nil {
			s.cleanupCutoffs = map[string]time.Time{}
		}
		s.cleanupCutoffs[newID] = cutoff
	}
	for _, item := range candidate.Inbox {
		rememberProxyProviderSessionIDs(s.proxyProviderSessionIDs, item)
	}
	if stateChanged {
		s.state = candidate
		s.syncResidentSizesLocked()
	}
	if stats.MessagesMoved {
		if cached, ok := s.msgLastTime[oldID]; ok {
			s.msgLastTime[newID] = cached
		} else {
			// A pre-existing newID entry may describe a file that the migration
			// just replaced. Force the next read to derive the timestamp from
			// the migrated file instead of returning stale data.
			delete(s.msgLastTime, newID)
		}
		delete(s.msgLastTime, oldID)
	}
	return stats, nil
}

// migrateSubscriptionIntentKey updates only the structured subscription
// component at the beginning of Mission Begin/Observation intent keys. The
// remaining item/revision or assignment suffix is immutable idempotency input;
// a broad string replacement could corrupt it when an unrelated identifier
// happens to contain the old subscription ID.
func migrateSubscriptionIntentKey(key, oldID, newID string) string {
	prefix := oldID + ":"
	if strings.HasPrefix(key, prefix) {
		return newID + key[len(oldID):]
	}
	return key
}

func migrateSessionMetadataRecordLocked(s *Store, from, to string) bool {
	src := s.cloneSessionMetadataLocked(from)
	if !src.hasSession && !src.hasAgent && !src.hasPrompt && !src.hasConfig {
		return false
	}
	dst := s.cloneSessionMetadataLocked(to)
	if dst.hasSession || dst.hasAgent || dst.hasPrompt || dst.hasConfig {
		// Never combine a session ID with fences from another record.
		s.clearSessionMetadataLocked(from)
		s.clearSessionMetadataLocked(to)
		return true
	}
	s.clearSessionMetadataLocked(from)
	s.restoreSessionMetadataLocked(to, src)
	return true
}

// Storage failures must not be mistaken for a skippable cleanup-protection result.
var errSubscriptionMergeCleanupProtected = errors.New("subscription merge blocked by cleanup safety metadata")

// MergeSubscriptionState 把被删除的重复合订状态并入保留订阅（SVIP-5）。
// 与 MigrateSubscriptionID 的整体改名不同，这里允许双方都持有状态：inbox、
// missions、seen 游标、verified mentions 做重键/并集，poll/scan 游标取更
// 新者，session 元数据与消息文件冲突时 keeper 优先（loser 的冲突资源放弃，
// 不覆盖 keeper 的活跃会话与历史）。消息文件在双方都存在时按消息 ID 去重
// 合并，sync cursor 取较大值，防止合并后重放旧消息。
func (s *Store) MergeSubscriptionState(loserID, keeperID string) error {
	if loserID == "" || keeperID == "" || loserID == keeperID {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Cleanup hashes and watermarks cannot safely follow either identity through a merge.
	if s.db == nil || s.db.db == nil {
		return ErrStoreClosed
	}
	var protected bool
	err := s.db.db.QueryRow(`SELECT EXISTS (
		SELECT 1 FROM meta WHERE key IN (?,?,?,?)
		OR (key GLOB ? AND value IN (?,?))
	)`, cleanupIdentityBoundPrefix+loserID, cleanupIdentityBoundPrefix+keeperID,
		cleanupCutoffPrefix+loserID, cleanupCutoffPrefix+keeperID,
		cleanupItemPrefix+"*", loserID, keeperID).Scan(&protected)
	if err != nil {
		return fmt.Errorf("read cleanup metadata before duplicate merge: %w", err)
	}
	if protected {
		return fmt.Errorf("subscriptions %q and %q: %w", loserID, keeperID, errSubscriptionMergeCleanupProtected)
	}
	if err := s.rehydrateAllSummariesLocked(); err != nil {
		return fmt.Errorf("rehydrate archived rounds before duplicate merge: %w", err)
	}
	candidate := cloneState(s.state)
	changed, recordErr := migrateMissionRecordSubscription(candidate, loserID, keeperID)
	if recordErr != nil {
		return recordErr
	}

	for id, item := range candidate.Inbox {
		if item == nil || item.SubscriptionID != loserID {
			continue
		}
		dup := *item
		dup.SubscriptionID = keeperID
		candidate.Inbox[id] = &dup
		changed = true
	}
	for _, aggregate := range candidate.Missions {
		if aggregate == nil {
			continue
		}
		if aggregate.Mission.OriginSubscriptionID == loserID {
			aggregate.Mission.OriginSubscriptionID = keeperID
			aggregate.Mission.BeginIntentKey = migrateSubscriptionIntentKey(aggregate.Mission.BeginIntentKey, loserID, keeperID)
			changed = true
		}
		for index := range aggregate.Steps {
			if aggregate.Steps[index].TargetSubscriptionID == loserID {
				aggregate.Steps[index].TargetSubscriptionID = keeperID
				changed = true
			}
		}
		for index := range aggregate.Observations {
			if aggregate.Observations[index].TargetSubscriptionID == loserID {
				aggregate.Observations[index].TargetSubscriptionID = keeperID
				aggregate.Observations[index].IntentKey = migrateSubscriptionIntentKey(aggregate.Observations[index].IntentKey, loserID, keeperID)
				changed = true
			}
		}
	}
	if seen := candidate.Cursors[loserID]; len(seen) > 0 {
		existing := candidate.Cursors[keeperID]
		have := make(map[string]bool, len(existing))
		for _, id := range existing {
			have[id] = true
		}
		merged := append([]string(nil), existing...)
		for _, id := range seen {
			if have[id] {
				continue
			}
			merged = append(merged, id)
			have[id] = true
		}
		if len(merged) > 1000 {
			merged = merged[len(merged)-1000:]
		}
		if candidate.Cursors == nil {
			candidate.Cursors = map[string][]string{}
		}
		candidate.Cursors[keeperID] = merged
		delete(candidate.Cursors, loserID)
		changed = true
	}
	if mentions := candidate.VerifiedMentions[loserID]; len(mentions) > 0 {
		existing := candidate.VerifiedMentions[keeperID]
		have := make(map[string]bool, len(existing))
		for _, id := range existing {
			have[id] = true
		}
		for _, id := range mentions {
			if !have[id] {
				existing = append(existing, id)
				have[id] = true
			}
		}
		if candidate.VerifiedMentions == nil {
			candidate.VerifiedMentions = map[string][]string{}
		}
		candidate.VerifiedMentions[keeperID] = existing
		delete(candidate.VerifiedMentions, loserID)
		changed = true
	}
	if cursor, ok := candidate.PollCursors[loserID]; ok {
		keeperCursor, hasKeeper := candidate.PollCursors[keeperID]
		if !hasKeeper || cursor.TimestampUnixMilli > keeperCursor.TimestampUnixMilli {
			if candidate.PollCursors == nil {
				candidate.PollCursors = map[string]PollCursor{}
			}
			candidate.PollCursors[keeperID] = cursor
		}
		delete(candidate.PollCursors, loserID)
		changed = true
	}
	if ts, ok := candidate.ConversationScanCursors[loserID]; ok {
		if ts > candidate.ConversationScanCursors[keeperID] {
			if candidate.ConversationScanCursors == nil {
				candidate.ConversationScanCursors = map[string]int64{}
			}
			candidate.ConversationScanCursors[keeperID] = ts
		}
		delete(candidate.ConversationScanCursors, loserID)
		changed = true
	}

	candidateStore := &Store{state: candidate}
	for _, pair := range [][2]string{
		{loserID + ":proxy", keeperID + ":proxy"},
		{loserID + ":execution", keeperID + ":execution"},
		{"subscription:" + loserID + ":proxy", "subscription:" + keeperID + ":proxy"},
		{"subscription:" + loserID + ":execution", "subscription:" + keeperID + ":execution"},
		{loserID, keeperID},
	} {
		sourceMetadata := candidateStore.cloneSessionMetadataLocked(pair[0])
		if !sourceMetadata.hasSession && !sourceMetadata.hasAgent && !sourceMetadata.hasPrompt && !sourceMetadata.hasConfig {
			continue
		}
		targetMetadata := candidateStore.cloneSessionMetadataLocked(pair[1])
		if targetMetadata.hasSession || targetMetadata.hasAgent || targetMetadata.hasPrompt || targetMetadata.hasConfig {
			// keeper 已有活跃会话：放弃 loser 的会话键，不能把两个会话拼接。
			candidateStore.clearSessionMetadataLocked(pair[0])
			changed = true
			continue
		}
		if migrateSessionMetadataRecordLocked(candidateStore, pair[0], pair[1]) {
			changed = true
		}
	}

	if changed {
		if err := s.saveStateLocked(candidate); err != nil {
			return fmt.Errorf("persist duplicate subscription merge: %w", err)
		}
		s.state = candidate
		s.syncResidentSizesLocked()
	}

	if err := s.mergeMessageFilesLocked(loserID, keeperID); err != nil {
		return fmt.Errorf("merge subscription message files: %w", err)
	}
	if err := s.mergeSubscriptionWorkdirLocked(loserID, keeperID); err != nil {
		return fmt.Errorf("merge subscription workdir: %w", err)
	}
	return nil
}

// mergeMessageFilesLocked 合并双方的消息文件。keeper 不存在时直接改名接管；
// 双方都存在时按消息 ID 去重合并并按时间排序，sync cursor 取较大值。调用方
// 持有 Store.mu。
func (s *Store) mergeMessageFilesLocked(loserID, keeperID string) error {
	loserPath := s.msgPath(loserID)
	keeperPath := s.msgPath(keeperID)
	if _, err := os.Stat(loserPath); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if _, err := os.Stat(keeperPath); errors.Is(err, os.ErrNotExist) {
		if err := os.Rename(loserPath, keeperPath); err != nil {
			return err
		}
		if cached, ok := s.msgLastTime[loserID]; ok {
			s.msgLastTime[keeperID] = cached
		}
		delete(s.msgLastTime, loserID)
		return nil
	} else if err != nil {
		return err
	}
	loserFile, err := s.loadMsgFile(loserID)
	if err != nil {
		return err
	}
	keeperFile, err := s.loadMsgFile(keeperID)
	if err != nil {
		return err
	}
	have := make(map[string]bool, len(keeperFile.Messages))
	for _, msg := range keeperFile.Messages {
		if msg.ID != "" {
			have[msg.ID] = true
		}
	}
	for _, msg := range loserFile.Messages {
		if msg.ID != "" && have[msg.ID] {
			continue
		}
		keeperFile.Messages = append(keeperFile.Messages, msg)
		if msg.ID != "" {
			have[msg.ID] = true
		}
	}
	sort.SliceStable(keeperFile.Messages, func(i, j int) bool {
		return keeperFile.Messages[i].CreateTimeUnixMilli < keeperFile.Messages[j].CreateTimeUnixMilli
	})
	if len(keeperFile.Messages) > maxStoredMessages {
		keeperFile.Messages = keeperFile.Messages[len(keeperFile.Messages)-maxStoredMessages:]
	}
	if loserFile.SyncCursor > keeperFile.SyncCursor {
		keeperFile.SyncCursor = loserFile.SyncCursor
	}
	if keeperFile.NextSequence < loserFile.NextSequence {
		keeperFile.NextSequence = loserFile.NextSequence
	}
	for id, seq := range loserFile.MessageSequence {
		if keeperFile.MessageSequence == nil {
			keeperFile.MessageSequence = map[string]uint64{}
		}
		if seq > keeperFile.MessageSequence[id] {
			keeperFile.MessageSequence[id] = seq
		}
	}
	if keeperFile.InitCursor == nil {
		keeperFile.InitCursor = loserFile.InitCursor
	}
	if err := s.saveMsgFile(keeperID, keeperFile); err != nil {
		return err
	}
	if err := os.Remove(loserPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	delete(s.msgLastTime, loserID)
	return nil
}

// mergeSubscriptionWorkdirLocked 在 keeper 没有工作目录时接管 loser 的；
// 双方都有时保留 keeper，loser 的目录留在磁盘由后续清理流程处理，不删除
// 用户数据。调用方持有 Store.mu。
func (s *Store) mergeSubscriptionWorkdirLocked(loserID, keeperID string) error {
	dir := filepath.Dir(s.path)
	loserPath := filepath.Join(dir, "subscriptions", loserID)
	keeperPath := filepath.Join(dir, "subscriptions", keeperID)
	if _, err := os.Stat(loserPath); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if _, err := os.Stat(keeperPath); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Rename(loserPath, keeperPath)
}

// MigrateExecutionSessionKeys 将旧格式 subscription:{id}:execution 的 key
// 迁移为新格式 execution:{workdir}。resolveWorkDir 将 subID 转为实际 workdir。
func (s *Store) MigrateExecutionSessionKeys(resolveWorkDir func(subID string) string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := cloneState(s.state)
	n := 0
	for k := range s.state.Sessions {
		if !strings.HasSuffix(k, ":execution") || !strings.HasPrefix(k, "subscription:") {
			continue
		}
		subID := strings.TrimPrefix(k, "subscription:")
		subID = strings.TrimSuffix(subID, ":execution")
		workDir := resolveWorkDir(subID)
		if workDir == "" {
			continue
		}
		newKey := "execution:" + filepath.Clean(workDir)
		migrateSessionMetadataRecordLocked(s, k, newKey)
		n++
	}
	if n > 0 {
		if err := s.saveLocked(); err != nil {
			s.state = before
			s.syncResidentSizesLocked()
			return 0, err
		}
		s.syncResidentSizesLocked()
	}
	return n, nil
}

// AdoptOrphanItems 认领 subscription_id 不在 activeIDs 中的孤儿 items。
// 对每个孤儿 item，用 deriveID(item.Source) 派生确定性 ID，
// 如果该 ID 在 activeIDs 中则更新 item 的 subscription_id。
func (s *Store) AdoptOrphanItems(activeIDs map[string]bool, deriveID func(dingconfig.SourceConfig) string) (SubscriptionMigrationStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats := SubscriptionMigrationStats{}
	// Orphans are typically old rounds; archived ones must be resident first.
	if err := s.rehydrateAllSummariesLocked(); err != nil {
		return stats, fmt.Errorf("rehydrate archived rounds before orphan adoption: %w", err)
	}
	candidate := cloneState(s.state)
	for _, item := range candidate.Inbox {
		if item.TalkID != "" {
			continue
		} // Temporary owners are not orphan YAML subscriptions.
		if activeIDs[item.SubscriptionID] {
			continue
		}
		if _, isChat := standChatScopeStand(item.SubscriptionID); isChat {
			continue // Stand 对话的范围不在 config.yaml 里，它的轮次不是哪个对话走失的
		}
		if item.Message.Platform != "" && item.Message.Platform != "dingtalkdws" {
			continue
		}
		newID := deriveID(item.Source)
		if !activeIDs[newID] {
			continue
		}
		item.SubscriptionID = newID
		stats.Migrated++
	}
	if stats.Migrated > 0 {
		var err error
		if s.migrationSave != nil {
			err = s.migrationSave(candidate)
		} else {
			err = s.saveStateLocked(candidate)
		}
		if err != nil {
			stats.Errors++
			return stats, fmt.Errorf("save adopted orphan items: %w", err)
		}
		s.state = candidate
		s.syncResidentSizesLocked()
	}
	return stats, nil
}

// ItemForEvent 找由某一行事件开出的轮次（见 InboxItem.EventID）；只看还在内存里的轮次，
// 没有返回 nil。事件重新交付只发生在重放窗口内，那时它开出的轮次还没有移出内存。
func (s *Store) ItemForEvent(eventID int64) *InboxItem {
	if eventID <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range s.state.Inbox {
		if item.EventID == eventID {
			cp := *item
			return &cp
		}
	}
	return nil
}

// ListInbox returns the memory-resident rounds sorted by CreatedAt desc.
// Terminal rounds evicted under the retention policy (issue #688576) are
// deliberately absent; they stay in the SQLite archive and are visible through
// ListInboxIncludingArchived. Engine-side scans want exactly this hot set:
// evicted rounds are terminal and older than the retention window, so they
// cannot participate in recovery, dedup or delivery guards.
func (s *Store) ListInbox() []*InboxItem {
	return s.ListInboxFor(InboxReadPurposeUnspecified)
}

// ListInboxFor is ListInbox with a read-purpose tag for residency
// observability. The tag only classifies the read; behavior is identical.
func (s *Store) ListInboxFor(purpose string) []*InboxItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := make([]*InboxItem, 0, len(s.state.Inbox))
	for _, item := range s.state.Inbox {
		cp := *item
		items = append(items, &cp)
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].CreatedAt.After(items[j].CreatedAt)
	})
	s.countListReadLocked(purpose, items)
	return items
}

// ListInboxForSubscription returns only the memory-resident items belonging
// to subID, copied and sorted by CreatedAt desc. It avoids copying and sorting
// the entire inbox when a caller only needs one subscription's rounds, which
// matters once the global inbox grows large. Evicted terminal rounds are
// absent, as in ListInbox; use ListInboxForSubscriptionIncludingArchived for
// the full history.
func (s *Store) ListInboxForSubscription(subID string) []*InboxItem {
	return s.ListInboxForSubscriptionFor(subID, InboxReadPurposeUnspecified)
}

// ListInboxForSubscriptionFor is ListInboxForSubscription with a read-purpose
// tag for residency observability. The tag only classifies the read; behavior
// is identical.
func (s *Store) ListInboxForSubscriptionFor(subID, purpose string) []*InboxItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := make([]*InboxItem, 0)
	for _, item := range s.state.Inbox {
		if item == nil || item.SubscriptionID != subID {
			continue
		}
		cp := *item
		items = append(items, &cp)
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].CreatedAt.After(items[j].CreatedAt)
	})
	s.countListReadLocked(purpose, items)
	return items
}

// LastActiveAtBySubscription computes the latest activity time per
// subscription in a single pass over the inbox, without copying or sorting.
// It replaces the pattern of calling the copy-and-sort ListInbox once per
// subscription when rendering the subscriptions list.
func (s *Store) LastActiveAtBySubscription() map[string]time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.countPurposeReadLocked(InboxReadPurposeAggregate)
	out := make(map[string]time.Time)
	for _, item := range s.state.Inbox {
		if item == nil {
			continue
		}
		candidate := item.UpdatedAt
		if item.SentAt != nil && item.SentAt.After(candidate) {
			candidate = *item.SentAt
		}
		for _, msg := range item.AllMessages() {
			if msg.CreateTimeUnixMilli > 0 {
				if t := time.UnixMilli(msg.CreateTimeUnixMilli); t.After(candidate) {
					candidate = t
				}
			}
		}
		if existing, ok := out[item.SubscriptionID]; !ok || candidate.After(existing) {
			out[item.SubscriptionID] = candidate
		}
	}
	for _, summary := range s.inboxSummaries {
		if existing, ok := out[summary.SubscriptionID]; !ok || summary.ActivityAt.After(existing) {
			out[summary.SubscriptionID] = summary.ActivityAt
		}
	}
	return out
}

// HasDirectSendSince reports whether the subscription has any console
// DirectSend item (Direct=true with SentAt at/after since). It scans under the
// store lock without copying or sorting the inbox and early-returns on the
// first match: O(n) in time over the inbox but O(1) allocations, unlike
// ListInbox which copies and sorts every item (used on the owner-reply guard's
// pre-send path).
func (s *Store) HasDirectSendSince(subID string, since time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.countPurposeReadLocked(InboxReadPurposeAggregate)
	for _, item := range s.state.Inbox {
		if item.SubscriptionID != subID || !item.Direct || item.SentAt == nil {
			continue
		}
		if !item.SentAt.Before(since) {
			return true
		}
	}
	for _, summary := range s.inboxSummaries {
		if summary.SubscriptionID != subID || !summary.Direct || summary.SentAt == nil {
			continue
		}
		if !summary.SentAt.Before(since) {
			return true
		}
	}
	return false
}

func (s *Store) Snapshot() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return *cloneState(s.state)
}

// ── Message Store ──────────────────────────────────────────────────────
// 每个 subscription 一个独立 JSON 文件，持久化拉到的消息，
// 避免每次页面查看都重新从 DWS CLI 拉取。

const maxStoredMessages = 5000

type messageFile struct {
	HistoryRoute    string                `json:"history_route,omitempty"`
	HistoryCoverage []HistoryRange        `json:"history_coverage,omitempty"`
	SyncCursor      int64                 `json:"sync_cursor"`
	InitCursor      *MemoryInitCursor     `json:"init_cursor,omitempty"`
	NextSequence    uint64                `json:"next_sequence,omitempty"`
	MessageSequence map[string]uint64     `json:"message_sequence,omitempty"`
	Messages        []platformapi.Message `json:"messages"`
}

// MemoryInitCursor 记录 init-memory 历史回填的断点：NextSince 是下次续拉的
// 起点（已拉到的最新消息时间），Since 是本轮 init 的原始窗口起点，用于判断
// 续拉请求是否仍是同一次初始化。
type MemoryInitCursor struct {
	Since     string `json:"since"`
	NextSince string `json:"next_since"`
}

type sequencedMessage struct {
	Sequence uint64
	Message  platformapi.Message
}

func (s *Store) msgPath(subID string) string {
	return filepath.Join(filepath.Dir(s.path), "messages", subID+".json")
}

func (s *Store) loadMsgFile(subID string) (*messageFile, error) {
	data, err := os.ReadFile(s.msgPath(subID))
	if err != nil {
		if os.IsNotExist(err) {
			return &messageFile{}, nil
		}
		return &messageFile{}, fmt.Errorf("read message store: %w", err)
	}
	var mf messageFile
	if err := json.Unmarshal(data, &mf); err != nil {
		return &messageFile{}, fmt.Errorf("decode message store: %w", err)
	}
	return &mf, nil
}

func (s *Store) saveMsgFile(subID string, mf *messageFile) error {
	// At capacity, conservatively invalidate coverage older than retained messages.
	if len(mf.Messages) >= maxStoredMessages {
		oldest := mf.Messages[0].CreateTimeUnixMilli
		var ranges []HistoryRange
		for _, r := range mf.HistoryCoverage {
			if r.Start <= oldest {
				r.Start = oldest + 1
			}
			if oldest > 0 && r.Start <= r.End {
				ranges = append(ranges, r)
			}
		}
		mf.HistoryCoverage = ranges
	}
	p := s.msgPath(subID)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(mf)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		return err
	}
	s.msgLastTime[subID] = computeLastMessageTime(mf)
	return nil
}

// computeLastMessageTime returns the newest usable timestamp in a message
// file. Callers hold Store.mu.
func computeLastMessageTime(mf *messageFile) time.Time {
	for i := len(mf.Messages) - 1; i >= 0; i-- {
		msg := mf.Messages[i]
		if msg.CreateTimeUnixMilli > 0 {
			return time.UnixMilli(msg.CreateTimeUnixMilli)
		}
		if raw := strings.TrimSpace(msg.CreateTime); raw != "" {
			if t, err := time.ParseInLocation("2006-01-02 15:04:05", raw, time.Local); err == nil {
				return t
			}
			if t, err := time.Parse(time.RFC3339, raw); err == nil {
				return t
			}
		}
	}
	return time.Time{}
}

// SyncCursor 返回指定订阅已同步到的最新消息时间戳（unix milli）。
func (s *Store) SyncCursor(subID string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	mf, _ := s.loadMsgFile(subID)
	return mf.SyncCursor
}

// SetSyncCursor 更新同步游标。
func (s *Store) SetSyncCursor(subID string, ts int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	mf, _ := s.loadMsgFile(subID)
	mf.SyncCursor = ts
	return s.saveMsgFile(subID, mf)
}

// InitCursor 返回 init-memory 历史回填断点；没有进行中的回填时为 nil。
func (s *Store) InitCursor(subID string) *MemoryInitCursor {
	s.mu.Lock()
	defer s.mu.Unlock()
	mf, _ := s.loadMsgFile(subID)
	if mf.InitCursor == nil {
		return nil
	}
	cursor := *mf.InitCursor
	return &cursor
}

// SetInitCursor 持久化或清除（cursor == nil）init-memory 回填断点。
func (s *Store) SetInitCursor(subID string, cursor *MemoryInitCursor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	mf, _ := s.loadMsgFile(subID)
	if cursor == nil {
		if mf.InitCursor == nil {
			return nil
		}
		mf.InitCursor = nil
	} else {
		clone := *cursor
		mf.InitCursor = &clone
	}
	return s.saveMsgFile(subID, mf)
}

// HasMessages 检查本地是否已有该订阅的消息缓存。
func (s *Store) HasMessages(subID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	mf, _ := s.loadMsgFile(subID)
	return len(mf.Messages) > 0
}

// LastMessageTime 返回本地消息仓库中该订阅最新消息时间。缓存命中时不再读取
// 和反序列化整个消息文件；缓存未命中时从文件派生并保存结果。
func (s *Store) LastMessageTime(subID string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cached, ok := s.msgLastTime[subID]; ok {
		return cached
	}
	mf, _ := s.loadMsgFile(subID)
	last := computeLastMessageTime(mf)
	s.msgLastTime[subID] = last
	return last
}

// PersistMessages atomically appends messages and advances the local sync
// cursor. It is used by the profile collector so the profile ingest cursor is
// never advanced before the routed subscription batch is durable.
func (s *Store) PersistMessages(subID string, msgs []platformapi.Message, syncCursor int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.persistMessagesLocked(subID, msgs, syncCursor, "", nil)
}

func (s *Store) persistMessagesLocked(subID string, msgs []platformapi.Message, syncCursor int64, route string, coverage *HistoryRange) (int, error) {
	mf, err := s.loadMsgFile(subID)
	if err != nil {
		return 0, err
	}
	coverageChanged := route != ""
	if coverageChanged {
		if mf.HistoryRoute != route {
			mf.HistoryCoverage = nil
			mf.HistoryRoute = route
		}
		if coverage != nil {
			mf.HistoryCoverage = mergeHistoryRanges(append(mf.HistoryCoverage, *coverage))
		}
	}
	sequenceChanged := ensureMessageSequences(mf)

	existing := make(map[string]bool, len(mf.Messages))
	for _, m := range mf.Messages {
		existing[m.ID] = true
	}
	added := 0
	for _, m := range msgs {
		if !cleanupMessageAllowed(s.cleanupCutoffs[subID], m) {
			continue
		}
		if m.ID == "" || existing[m.ID] {
			continue
		}
		existing[m.ID] = true
		mf.NextSequence++
		mf.MessageSequence[m.ID] = mf.NextSequence
		mf.Messages = append(mf.Messages, m)
		added++
	}
	cursorChanged := syncCursor > mf.SyncCursor
	if cursorChanged {
		mf.SyncCursor = syncCursor
	}
	if added == 0 && !cursorChanged && !sequenceChanged && !coverageChanged {
		return 0, nil
	}
	sort.Slice(mf.Messages, func(i, j int) bool {
		return mf.Messages[i].CreateTimeUnixMilli < mf.Messages[j].CreateTimeUnixMilli
	})
	if len(mf.Messages) > maxStoredMessages {
		pinned := s.talkMessagePinsLocked(subID, msgs)
		cutoff := len(mf.Messages) - maxStoredMessages
		kept := make([]platformapi.Message, 0, maxStoredMessages+len(pinned))
		for i, msg := range mf.Messages {
			if i >= cutoff || pinned[msg.ID] {
				kept = append(kept, msg)
			}
		}
		mf.Messages = kept
	}
	pruneMessageSequences(mf)
	if err := s.saveMsgFile(subID, mf); err != nil {
		return 0, err
	}
	return added, nil
}

// LoadMessagesAfterSequence returns the oldest locally retained messages whose
// ingest sequence is greater than after. The sequence is assigned when a
// message is first persisted, independently of its business timestamp, so a
// late message with an old timestamp remains visible to Dream.
func (s *Store) LoadMessagesAfterSequence(subID string, after uint64, limit int) ([]sequencedMessage, uint64, error) {
	if limit <= 0 {
		return nil, after, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	mf, _ := s.loadMsgFile(subID)
	if ensureMessageSequences(mf) {
		if err := s.saveMsgFile(subID, mf); err != nil {
			return nil, after, err
		}
	}
	if after > mf.NextSequence {
		return nil, mf.NextSequence, fmt.Errorf("dream message cursor ahead of store: committed sequence %d, latest retained sequence %d", after, mf.NextSequence)
	}
	if len(mf.Messages) == 0 {
		if after < mf.NextSequence {
			return nil, mf.NextSequence, fmt.Errorf("dream message cursor gap: committed sequence %d, no messages retained through sequence %d", after, mf.NextSequence)
		}
		return nil, mf.NextSequence, nil
	}

	out := make([]sequencedMessage, 0, len(mf.Messages))
	for _, msg := range mf.Messages {
		seq := mf.MessageSequence[msg.ID]
		if seq == 0 {
			continue
		}
		if seq > after {
			out = append(out, sequencedMessage{Sequence: seq, Message: msg})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Sequence < out[j].Sequence })
	nextRetained := uint64(0)
	if len(out) > 0 {
		nextRetained = out[0].Sequence
	}
	if after < mf.NextSequence && nextRetained != after+1 {
		return nil, mf.NextSequence, fmt.Errorf("dream message cursor gap: committed sequence %d, next retained sequence %d", after, nextRetained)
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, mf.NextSequence, nil
}

func ensureMessageSequences(mf *messageFile) bool {
	changed := false
	if mf.MessageSequence == nil {
		mf.MessageSequence = map[string]uint64{}
		changed = true
	}
	for _, seq := range mf.MessageSequence {
		if seq > mf.NextSequence {
			mf.NextSequence = seq
			changed = true
		}
	}
	for _, msg := range mf.Messages {
		if msg.ID == "" || mf.MessageSequence[msg.ID] != 0 {
			continue
		}
		mf.NextSequence++
		mf.MessageSequence[msg.ID] = mf.NextSequence
		changed = true
	}
	return changed
}

func pruneMessageSequences(mf *messageFile) {
	retained := make(map[string]struct{}, len(mf.Messages))
	for _, msg := range mf.Messages {
		if msg.ID != "" {
			retained[msg.ID] = struct{}{}
		}
	}
	for id := range mf.MessageSequence {
		if _, ok := retained[id]; !ok {
			delete(mf.MessageSequence, id)
		}
	}
}

// AppendMessagesPersisted 追加消息到本地仓库，只有落盘成功才返回新增条数。
func (s *Store) AppendMessagesPersisted(subID string, msgs []platformapi.Message) (int, error) {
	if len(msgs) == 0 {
		return 0, nil
	}
	return s.PersistMessages(subID, msgs, 0)
}

// AppendMessages keeps the existing best-effort API for non-ingest callers.
func (s *Store) AppendMessages(subID string, msgs []platformapi.Message) int {
	added, _ := s.AppendMessagesPersisted(subID, msgs)
	return added
}

func (s *Store) UpdateMessages(subID string, msgs []platformapi.Message) error {
	if len(msgs) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	mf, _ := s.loadMsgFile(subID)
	byID := make(map[string]platformapi.Message, len(msgs))
	for _, msg := range msgs {
		if msg.ID != "" && cleanupMessageAllowed(s.cleanupCutoffs[subID], msg) {
			byID[msg.ID] = msg
		}
	}
	changed := false
	for i, msg := range mf.Messages {
		updated, ok := byID[msg.ID]
		if !ok {
			continue
		}
		// Skip messages that are semantically identical so a read-path refresh
		// with unchanged content does not rewrite the whole file (and bump its
		// mtime). json.Marshal is deterministic (map keys sorted), so equal
		// content yields equal bytes; any real field/attachment change differs.
		if messageJSONEqual(msg, updated) {
			continue
		}
		mf.Messages[i] = updated
		changed = true
	}
	if !changed {
		return nil
	}
	return s.saveMsgFile(subID, mf)
}

func messageJSONEqual(a, b platformapi.Message) bool {
	ab, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bb, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return string(ab) == string(bb)
}

// StoredMessages 返回本地仓库里已持久化的那些消息副本，按消息 ID 索引。
// 重新 ingest 的路径拿到的是平台原始报文，需要用它回填附件等
// 只存在于本地副本上的元数据。
//
// 这里刻意做成批量入口：loadMsgFile 没有缓存，每次调用都是整文件读取加
// 全量 JSON 解析（上限 maxStoredMessages 条），而且发生在 s.mu 之下。
// 逐条查询会把这个成本乘上批次大小并串行化整个 store，与同一段 ingest
// 里 MessagesInInbox 的批量口径保持一致。
func (s *Store) StoredMessages(subID string, msgIDs []string) map[string]platformapi.Message {
	wanted := make(map[string]struct{}, len(msgIDs))
	for _, id := range msgIDs {
		if id != "" {
			wanted[id] = struct{}{}
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	mf, _ := s.loadMsgFile(subID)
	out := make(map[string]platformapi.Message, len(wanted))
	for _, msg := range mf.Messages {
		if _, ok := wanted[msg.ID]; !ok {
			continue
		}
		if _, seen := out[msg.ID]; seen {
			continue
		}
		out[msg.ID] = msg
		if len(out) == len(wanted) {
			break
		}
	}
	return out
}

// LoadMessages 从本地仓库读取消息。
// before > 0 时只返回时间戳 < before 的消息（向上翻页）；
// after > 0 时只返回时间戳 > after 的消息；
// before == 0 && after == 0 时返回最新的 limit 条。
func (s *Store) LoadMessages(subID string, before, after int64, limit int) []platformapi.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	mf, _ := s.loadMsgFile(subID)
	if len(mf.Messages) == 0 {
		return nil
	}
	msgs := mf.Messages
	if after > 0 {
		start := sort.Search(len(msgs), func(i int) bool {
			return msgs[i].CreateTimeUnixMilli > after
		})
		msgs = msgs[start:]
	}
	if before > 0 {
		end := sort.Search(len(msgs), func(i int) bool {
			return msgs[i].CreateTimeUnixMilli >= before
		})
		msgs = msgs[:end]
	}
	if len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	out := make([]platformapi.Message, len(msgs))
	copy(out, msgs)
	return out
}
