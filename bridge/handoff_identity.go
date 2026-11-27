package bridge

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	handoffIdentityFileName  = "handoff-identities.json"
	handoffIdentityLockName  = "handoff-identities.lock"
	handoffIdentityPrefix    = "hid_"
	handoffIdentityRandLen   = 16
	handoffIdentityLockWait  = 2 * time.Second
	handoffStableKeyMaxRunes = 128
)

// ErrHandoffStableKeyConflict means this stable key already names a different
// task text. The stored request id is left unchanged and is not returned, so the
// second card for one object cannot become a second submission.
//
// The wording is the operator-visible steer: the caller usually cannot reproduce
// the first card's text (that is why the fingerprint differs), so "retry with the
// original title" would be a dead end. What the Proxy must do instead is report
// that this object was already handed off and check the peer by business key.
var ErrHandoffStableKeyConflict = errors.New("该业务键已绑定另一份任务正文：此对象此前已取过提交标识，不换键补交、不改写已存标识；需要核对时用对端 CLI 按该业务键查工作项")

// ErrHandoffStableKeyInvalid marks a key that fails the shape rules. Callers
// classify with errors.Is, never by matching message text.
var ErrHandoffStableKeyInvalid = errors.New("handoff identity: stable key is invalid")

type handoffIdentityFile struct {
	Records map[string]handoffIdentityRecord `json:"records"`
	// StableRecords is a separate key space. Legacy Records keys stay
	// subscription|item|fingerprint and are never rewritten into this map.
	StableRecords map[string]handoffIdentityRecord `json:"stable_records,omitempty"`
}

// handoffIdentityRecord is only a duplicate-submit guard. It is not a task
// progress table: no peer status, no polling cursor, no state machine.
type handoffIdentityRecord struct {
	Identity        string    `json:"identity"`
	SubscriptionID  string    `json:"subscription_id"`
	ItemID          string    `json:"item_id"`
	TaskFingerprint string    `json:"task_fingerprint"`
	CreatedAt       time.Time `json:"created_at"`
}

// EnsureHandoffIdentity returns the durable identity for one delegated task.
// The first call persists it; later calls with the same (subscription, item,
// task text) reuse it. Callers must not let the model overwrite the value.
func EnsureHandoffIdentity(dataDir, subscriptionID, itemID, task string) (string, error) {
	dataDir = strings.TrimSpace(dataDir)
	subscriptionID = strings.TrimSpace(subscriptionID)
	itemID = strings.TrimSpace(itemID)
	task = strings.TrimSpace(task)
	if dataDir == "" {
		return "", fmt.Errorf("handoff identity: data dir is empty")
	}
	if subscriptionID == "" || itemID == "" || task == "" {
		return "", fmt.Errorf("handoff identity: subscription, item and task are required")
	}

	key := handoffIdentityKey(subscriptionID, itemID, task)
	var identity string
	err := withHandoffIdentityLock(dataDir, func() error {
		store, err := loadHandoffIdentityFile(dataDir)
		if err != nil {
			return err
		}
		if rec, ok := store.Records[key]; ok {
			if id := strings.TrimSpace(rec.Identity); id != "" {
				identity = id
				return nil
			}
		}
		id, err := newHandoffIdentity()
		if err != nil {
			return err
		}
		if store.Records == nil {
			store.Records = map[string]handoffIdentityRecord{}
		}
		store.Records[key] = handoffIdentityRecord{
			Identity:        id,
			SubscriptionID:  subscriptionID,
			ItemID:          itemID,
			TaskFingerprint: handoffTaskFingerprint(task),
			CreatedAt:       time.Now().UTC(),
		}
		if err := saveHandoffIdentityFile(dataDir, store); err != nil {
			return err
		}
		identity = id
		return nil
	})
	if err != nil {
		return "", err
	}
	return identity, nil
}

// EnsureStableHandoffIdentity returns one request id for (subscription, stableKey)
// across items, turns, and process restarts. The first task text is stored as
// a fingerprint. A later call with a different text fails closed and does not
// mint or return an id, because the peer treats that as idempotency_conflict.
func EnsureStableHandoffIdentity(dataDir, subscriptionID, stableKey, task string) (string, error) {
	dataDir = strings.TrimSpace(dataDir)
	subscriptionID = strings.TrimSpace(subscriptionID)
	task = strings.TrimSpace(task)
	key, err := NormalizeHandoffStableKey(stableKey)
	if err != nil {
		return "", err
	}
	if dataDir == "" {
		return "", fmt.Errorf("handoff identity: data dir is empty")
	}
	if subscriptionID == "" || task == "" {
		return "", fmt.Errorf("handoff identity: subscription and task are required")
	}
	storeKey := subscriptionID + "|" + key
	fingerprint := handoffTaskFingerprint(task)
	var identity string
	err = withHandoffIdentityLock(dataDir, func() error {
		store, err := loadHandoffIdentityFile(dataDir)
		if err != nil {
			return err
		}
		if rec, ok := store.StableRecords[storeKey]; ok {
			if strings.TrimSpace(rec.TaskFingerprint) != fingerprint {
				return ErrHandoffStableKeyConflict
			}
			id := strings.TrimSpace(rec.Identity)
			if id == "" {
				return fmt.Errorf("handoff identity: stable key %q has an empty request id", key)
			}
			identity = id
			return nil
		}
		id, err := newHandoffIdentity()
		if err != nil {
			return err
		}
		if store.StableRecords == nil {
			store.StableRecords = map[string]handoffIdentityRecord{}
		}
		store.StableRecords[storeKey] = handoffIdentityRecord{
			Identity:        id,
			SubscriptionID:  subscriptionID,
			TaskFingerprint: fingerprint,
			CreatedAt:       time.Now().UTC(),
		}
		if err := saveHandoffIdentityFile(dataDir, store); err != nil {
			return err
		}
		identity = id
		return nil
	})
	if err != nil {
		return "", err
	}
	return identity, nil
}

// NormalizeHandoffStableKey trims surrounding space and rejects a blank,
// over-long, or out-of-charset key. Case is preserved. A blank value is an
// error, not a request to use the legacy item key.
func NormalizeHandoffStableKey(raw string) (string, error) {
	key := strings.TrimSpace(raw)
	if key == "" {
		return "", fmt.Errorf("%w: empty", ErrHandoffStableKeyInvalid)
	}
	if utf8.RuneCountInString(key) > handoffStableKeyMaxRunes {
		return "", fmt.Errorf("%w: exceeds %d characters", ErrHandoffStableKeyInvalid, handoffStableKeyMaxRunes)
	}
	for i, r := range key {
		if handoffStableKeyRune(r, i == 0) {
			continue
		}
		if i == 0 && handoffStableKeyRune(r, false) {
			// The character is legal, it just cannot open the key. `-mr-1` and
			// `.mr-1` land here; blaming the charset would send the operator
			// looking at every character instead of the first one.
			return "", fmt.Errorf("%w: must start with a letter or digit, got %q", ErrHandoffStableKeyInvalid, string(r))
		}
		return "", fmt.Errorf("%w: contains %q, only letters, digits and . _ : @ / - are allowed", ErrHandoffStableKeyInvalid, string(r))
	}
	return key, nil
}

func handoffStableKeyRune(r rune, first bool) bool {
	switch {
	case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		return true
	case first:
		return false
	}
	switch r {
	case '.', '_', ':', '@', '/', '-':
		return true
	default:
		return false
	}
}

func handoffIdentityKey(subscriptionID, itemID, task string) string {
	return strings.Join([]string{
		strings.TrimSpace(subscriptionID),
		strings.TrimSpace(itemID),
		handoffTaskFingerprint(task),
	}, "|")
}

func handoffTaskFingerprint(task string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(task)))
	return hex.EncodeToString(sum[:16])
}

func newHandoffIdentity() (string, error) {
	buf := make([]byte, handoffIdentityRandLen)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("handoff identity: generate: %w", err)
	}
	return handoffIdentityPrefix + hex.EncodeToString(buf), nil
}

func handoffIdentityPath(dataDir string) string {
	return filepath.Join(dataDir, handoffIdentityFileName)
}

func handoffIdentityLockPath(dataDir string) string {
	return filepath.Join(dataDir, handoffIdentityLockName)
}

func loadHandoffIdentityFile(dataDir string) (handoffIdentityFile, error) {
	path := handoffIdentityPath(dataDir)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return handoffIdentityFile{Records: map[string]handoffIdentityRecord{}}, nil
	}
	if err != nil {
		return handoffIdentityFile{}, fmt.Errorf("handoff identity: read: %w", err)
	}
	var store handoffIdentityFile
	if err := json.Unmarshal(data, &store); err != nil {
		return handoffIdentityFile{}, fmt.Errorf("handoff identity: parse: %w", err)
	}
	if store.Records == nil {
		store.Records = map[string]handoffIdentityRecord{}
	}
	return store, nil
}

func saveHandoffIdentityFile(dataDir string, store handoffIdentityFile) error {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return fmt.Errorf("handoff identity: mkdir: %w", err)
	}
	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return fmt.Errorf("handoff identity: encode: %w", err)
	}
	tmp, err := os.CreateTemp(dataDir, "handoff-identities-*.tmp")
	if err != nil {
		return fmt.Errorf("handoff identity: temp: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("handoff identity: write: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("handoff identity: close: %w", err)
	}
	if err := os.Rename(tmpName, handoffIdentityPath(dataDir)); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("handoff identity: rename: %w", err)
	}
	return nil
}

func withHandoffIdentityLock(dataDir string, fn func() error) error {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return fmt.Errorf("handoff identity: mkdir: %w", err)
	}
	lock, err := os.OpenFile(handoffIdentityLockPath(dataDir), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("handoff identity: lock file: %w", err)
	}
	defer lock.Close()
	deadline := time.Now().Add(handoffIdentityLockWait)
	for {
		lockErr := lockFileExclusiveNonblock(lock)
		if lockErr == nil {
			defer unlockFile(lock)
			return fn()
		}
		if !handoffIdentityLockBusy(lockErr) || time.Now().After(deadline) {
			return fmt.Errorf("handoff identity: lock: %w", lockErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
