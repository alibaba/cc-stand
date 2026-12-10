package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

const (
	dreamTransientMaxAttempts = 3
	dreamTransientRetryBase   = 5 * time.Minute
	dreamResourceCooldownBase = 30 * time.Minute
	dreamResourceCooldownMax  = 4 * time.Hour
	dreamResourceStateFile    = "dream-resource-state.json"
	dreamMinimumFreeBytes     = uint64(512 << 20)
)

type DreamFailureClass string

const (
	DreamFailureTransient     DreamFailureClass = "transient"
	DreamFailureInvalidOutput DreamFailureClass = "invalid_output"
	DreamFailureDeterministic DreamFailureClass = "deterministic"
	DreamFailureResource      DreamFailureClass = "resource"
	DreamFailureUnknown       DreamFailureClass = "unknown"
)

type DreamCircuitState string

const (
	DreamCircuitClosed           DreamCircuitState = "closed"
	DreamCircuitRetryWait        DreamCircuitState = "retry_wait"
	DreamCircuitOpen             DreamCircuitState = "open"
	DreamCircuitResourceCooldown DreamCircuitState = "resource_cooldown"
)

// DreamResourceStatus is process-global Dream protection state. It is kept in
// data_dir so a daemon restart cannot turn one resource failure into another
// all-subscription launch storm. The shape is intentionally stable for the
// later control-plane status work.
type DreamResourceStatus struct {
	CircuitState        DreamCircuitState `json:"circuit_state"`
	FailureClass        DreamFailureClass `json:"failure_class,omitempty"`
	ConsecutiveFailures int               `json:"consecutive_failures,omitempty"`
	OpenedAt            string            `json:"opened_at,omitempty"`
	CooldownUntil       string            `json:"cooldown_until,omitempty"`
	RecoveredAt         string            `json:"recovered_at,omitempty"`
	Reason              string            `json:"reason,omitempty"`
	HealthSignal        string            `json:"health_signal,omitempty"`
}

type DreamBackendStatus struct {
	SubscriptionID      string              `json:"subscription_id"`
	LastRunDate         string              `json:"last_run_date,omitempty"`
	LastRunAt           string              `json:"last_run_at,omitempty"`
	LastRunStatus       DreamRunStatus      `json:"last_run_status,omitempty"`
	LastError           string              `json:"last_error,omitempty"`
	LastFailureClass    DreamFailureClass   `json:"last_failure_class,omitempty"`
	FailureAttempts     int                 `json:"failure_attempts,omitempty"`
	NextRetryAt         string              `json:"next_retry_at,omitempty"`
	CircuitState        DreamCircuitState   `json:"circuit_state"`
	CircuitReason       string              `json:"circuit_reason,omitempty"`
	CommittedMessageSeq uint64              `json:"committed_message_seq"`
	Resource            DreamResourceStatus `json:"resource"`
}

type dreamFailureError struct {
	class          DreamFailureClass
	circuitBlocked bool
	err            error
}

func (e *dreamFailureError) Error() string { return e.err.Error() }
func (e *dreamFailureError) Unwrap() error { return e.err }

func newDreamFailure(class DreamFailureClass, err error) error {
	if err == nil {
		err = errors.New("dream failed")
	}
	return &dreamFailureError{class: class, err: err}
}

func newDreamCircuitBlock(class DreamFailureClass, err error) error {
	return &dreamFailureError{class: class, circuitBlocked: true, err: err}
}

func dreamFailureClass(err error) DreamFailureClass {
	if err == nil {
		return ""
	}
	var classified *dreamFailureError
	if errors.As(err, &classified) {
		return classified.class
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return DreamFailureTransient
	}
	if errors.Is(err, context.Canceled) {
		return DreamFailureUnknown
	}
	var netErr net.Error
	if errors.As(err, &netErr) && (netErr.Timeout() || netErr.Temporary()) {
		return DreamFailureTransient
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if exitErr.ExitCode() == 137 || exitErr.ExitCode() == 9 {
			return DreamFailureResource
		}
		if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() && status.Signal() == syscall.SIGKILL {
			return DreamFailureResource
		}
	}

	// Some CLI backends still expose only stderr text. Keep this fallback to a
	// small set of stable machine codes and exit markers; do not infer from
	// arbitrary prose.
	upper := strings.ToUpper(err.Error())
	if containsDreamErrorCode(upper,
		"RATE_LIMIT_EXCEEDED", "RATE_LIMIT_ERROR", "HTTP 429", "STATUS 429",
		"ECONNRESET", "ECONNREFUSED", "ETIMEDOUT", "EAI_AGAIN",
		"HTTP 500", "HTTP 502", "HTTP 503", "HTTP 504",
	) {
		return DreamFailureTransient
	}
	if containsDreamErrorCode(upper,
		"OOMKILLED", "OUT OF MEMORY", "CANNOT ALLOCATE MEMORY", "EXIT STATUS 137", "SIGNAL: KILLED",
	) {
		return DreamFailureResource
	}
	if containsDreamErrorCode(upper,
		"UNAUTHORIZED", "FORBIDDEN", "AUTHENTICATION_ERROR", "INVALID API KEY",
		"UNKNOWN OPTION", "UNKNOWN FLAG", "EXECUTABLE FILE NOT FOUND", "NO SUCH FILE OR DIRECTORY",
	) {
		return DreamFailureDeterministic
	}
	return DreamFailureUnknown
}

func containsDreamErrorCode(value string, codes ...string) bool {
	for _, code := range codes {
		if strings.Contains(value, code) {
			return true
		}
	}
	return false
}

func dreamFailureWasCircuitBlock(err error) bool {
	var classified *dreamFailureError
	return errors.As(err, &classified) && classified.circuitBlocked
}

func (e *Engine) acquireDreamAgent(ctx context.Context) (func(), error) {
	select {
	case e.dreamAgentGate <- struct{}{}:
		return func() { <-e.dreamAgentGate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *Engine) currentDreamTime() time.Time {
	if e.dreamNow != nil {
		return e.dreamNow()
	}
	return time.Now()
}

func (e *Engine) dreamAgentFingerprint(sub dingconfig.SubscriptionConfig) string {
	e.pollMu.RLock()
	agentCfg, err := e.effectiveAgentConfig(sub, "proxy")
	e.pollMu.RUnlock()
	if err != nil {
		agentCfg = sub.Proxy
		agentCfg.Type = firstNonEmpty(agentCfg.Type, sub.ProxyAgent, "unconfigured")
	}
	payload, err := json.Marshal(agentCfg)
	if err != nil {
		payload = []byte(agentCfg.Type)
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func clearDreamFailureState(state *dreamState) {
	state.LastFailureClass = ""
	state.FailureAttempts = 0
	state.NextRetryAt = ""
	state.CircuitState = DreamCircuitClosed
	state.CircuitReason = ""
	state.FailureFingerprint = ""
}

func updateDreamFailureState(state *dreamState, class DreamFailureClass, fingerprint, summary string, now time.Time, resourceCooldown string) {
	if state.LastFailureClass != class || state.FailureFingerprint != fingerprint {
		state.FailureAttempts = 0
	}
	state.LastFailureClass = class
	state.FailureFingerprint = fingerprint
	state.FailureAttempts++
	state.NextRetryAt = ""
	state.CircuitReason = summary

	switch class {
	case DreamFailureTransient:
		if state.FailureAttempts < dreamTransientMaxAttempts {
			delay := dreamTransientRetryBase << (state.FailureAttempts - 1)
			state.NextRetryAt = now.Add(delay).Format(time.RFC3339)
			state.CircuitState = DreamCircuitRetryWait
			return
		}
		state.CircuitState = DreamCircuitOpen
	case DreamFailureResource:
		state.CircuitState = DreamCircuitResourceCooldown
		state.NextRetryAt = resourceCooldown
	case DreamFailureInvalidOutput, DreamFailureDeterministic, DreamFailureUnknown:
		state.CircuitState = DreamCircuitOpen
	default:
		state.CircuitState = DreamCircuitOpen
	}
}

func normalizeLegacyDreamFailureState(state *dreamState, fingerprint string) bool {
	if state.LastRunStatus == "" || dreamRunSucceeded(state.LastRunStatus) || state.LastFailureClass != "" {
		return false
	}
	state.LastFailureClass = DreamFailureUnknown
	state.FailureAttempts = 1
	state.CircuitState = DreamCircuitOpen
	state.CircuitReason = "legacy non-success Dream state migrated fail-closed"
	state.FailureFingerprint = fingerprint
	state.NextRetryAt = ""
	return true
}

func scheduledDreamRunDue(state dreamState, dateKey, fingerprint string, now time.Time) bool {
	if state.FailureFingerprint != "" && state.FailureFingerprint != fingerprint {
		return true
	}
	if state.CircuitState == DreamCircuitOpen {
		return false
	}
	if state.CircuitState == DreamCircuitRetryWait || state.CircuitState == DreamCircuitResourceCooldown {
		next, err := time.Parse(time.RFC3339, state.NextRetryAt)
		return err == nil && !now.Before(next)
	}
	if state.LastRunDate != dateKey {
		return true
	}
	return !dreamRunSucceeded(state.LastRunStatus) && state.LastRunStatus == ""
}

func (e *Engine) dreamResourceReady() error {
	e.dreamResourceMu.Lock()
	defer e.dreamResourceMu.Unlock()

	dataDir := e.runtimeConfigSnapshot().DataDir
	state, err := readDreamResourceStatus(dataDir)
	if err != nil {
		return newDreamCircuitBlock(DreamFailureUnknown, fmt.Errorf("read Dream resource circuit: %w", err))
	}
	now := e.currentDreamTime()
	if state.CircuitState == DreamCircuitResourceCooldown {
		until, parseErr := time.Parse(time.RFC3339, state.CooldownUntil)
		if parseErr != nil || now.Before(until) {
			return newDreamCircuitBlock(DreamFailureResource, fmt.Errorf("Dream resource circuit open until %s", state.CooldownUntil))
		}
	}

	probe := e.dreamResourceProbe
	if probe == nil {
		probe = defaultDreamResourceProbe
	}
	healthy, signal := probe()
	if !healthy {
		state = openDreamResourceStatus(state, now, "resource pressure before Dream start", signal)
		if err := writeDreamResourceStatus(dataDir, state); err != nil {
			return newDreamCircuitBlock(DreamFailureResource, fmt.Errorf("persist Dream resource circuit: %w", err))
		}
		return newDreamCircuitBlock(DreamFailureResource, errors.New("Dream resource pressure guard is open"))
	}
	if state.CircuitState == DreamCircuitResourceCooldown {
		state.CircuitState = DreamCircuitClosed
		state.FailureClass = ""
		state.CooldownUntil = ""
		state.RecoveredAt = now.Format(time.RFC3339)
		state.Reason = ""
		state.HealthSignal = signal
		if err := writeDreamResourceStatus(dataDir, state); err != nil {
			return newDreamCircuitBlock(DreamFailureResource, fmt.Errorf("persist Dream resource recovery: %w", err))
		}
	}
	return nil
}

func (e *Engine) tripDreamResourceCircuit(runErr error) error {
	e.dreamResourceMu.Lock()
	defer e.dreamResourceMu.Unlock()

	dataDir := e.runtimeConfigSnapshot().DataDir
	state, err := readDreamResourceStatus(dataDir)
	if err != nil {
		return err
	}
	now := e.currentDreamTime()
	state = openDreamResourceStatus(state, now, runErr.Error(), "agent process/resource failure")
	return writeDreamResourceStatus(dataDir, state)
}

func openDreamResourceStatus(state DreamResourceStatus, now time.Time, reason, signal string) DreamResourceStatus {
	if state.CircuitState != DreamCircuitResourceCooldown {
		state.ConsecutiveFailures = 0
	}
	if state.ConsecutiveFailures < 1 {
		state.ConsecutiveFailures = 1
	} else if state.ConsecutiveFailures < 4 {
		state.ConsecutiveFailures++
	} else {
		state.ConsecutiveFailures = 4
	}
	delay := dreamResourceCooldownBase << (state.ConsecutiveFailures - 1)
	state.CircuitState = DreamCircuitResourceCooldown
	state.FailureClass = DreamFailureResource
	state.OpenedAt = now.Format(time.RFC3339)
	state.CooldownUntil = now.Add(delay).Format(time.RFC3339)
	state.RecoveredAt = ""
	state.Reason = reason
	state.HealthSignal = signal
	return state
}

func readDreamResourceStatus(dataDir string) (DreamResourceStatus, error) {
	data, err := os.ReadFile(filepath.Join(dataDir, dreamResourceStateFile))
	if os.IsNotExist(err) {
		return DreamResourceStatus{CircuitState: DreamCircuitClosed}, nil
	}
	if err != nil {
		return DreamResourceStatus{}, err
	}
	var state DreamResourceStatus
	if err := json.Unmarshal(data, &state); err != nil {
		return DreamResourceStatus{}, err
	}
	if state.CircuitState == "" {
		state.CircuitState = DreamCircuitClosed
	}
	return state, nil
}

func writeDreamResourceStatus(dataDir string, state DreamResourceStatus) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return writeTextAtomic(filepath.Join(dataDir, dreamResourceStateFile), string(data)+"\n")
}

func (e *Engine) DreamBackendStatus(subID string) (*DreamBackendStatus, error) {
	sub, runtimeConfig, ok := e.memorySubscriptionSnapshot(subID)
	if !ok {
		return nil, fmt.Errorf("subscription %q not found", subID)
	}
	dreamLock := e.dreamLock(sub.ID)
	dreamLock.Lock()
	defer dreamLock.Unlock()
	state, err := readDreamState(ProxyWorkDir(runtimeConfig.DataDir, sub.ID))
	if err != nil {
		return nil, err
	}
	resource, err := readDreamResourceStatus(runtimeConfig.DataDir)
	if err != nil {
		return nil, err
	}
	circuit := state.CircuitState
	if circuit == "" {
		circuit = DreamCircuitClosed
	}
	return &DreamBackendStatus{
		SubscriptionID:      sub.ID,
		LastRunDate:         state.LastRunDate,
		LastRunAt:           state.LastRunAt,
		LastRunStatus:       state.LastRunStatus,
		LastError:           state.LastError,
		LastFailureClass:    state.LastFailureClass,
		FailureAttempts:     state.FailureAttempts,
		NextRetryAt:         state.NextRetryAt,
		CircuitState:        circuit,
		CircuitReason:       state.CircuitReason,
		CommittedMessageSeq: state.CommittedMessageSeq,
		Resource:            resource,
	}, nil
}

// defaultDreamResourceProbe uses Linux cgroup memory headroom when available,
// which is the reliable signal in the production sandbox. Other platforms
// still get the hard single-agent bound and resource-kill circuit, but do not
// pretend to know host memory pressure.
func defaultDreamResourceProbe() (bool, string) {
	if runtime.GOOS != "linux" {
		return true, "host memory pressure signal unavailable on " + runtime.GOOS
	}
	for _, paths := range [][2]string{
		{"/sys/fs/cgroup/memory.current", "/sys/fs/cgroup/memory.max"},
		{"/sys/fs/cgroup/memory/memory.usage_in_bytes", "/sys/fs/cgroup/memory/memory.limit_in_bytes"},
	} {
		used, usedErr := readUintFile(paths[0])
		limit, limitErr := readUintFile(paths[1])
		if usedErr != nil || limitErr != nil || limit == 0 || limit > 1<<62 {
			continue
		}
		if used >= limit || limit-used < dreamMinimumFreeBytes {
			return false, fmt.Sprintf("cgroup memory headroom %d bytes", maxUint64(limit, used)-used)
		}
		return true, fmt.Sprintf("cgroup memory headroom %d bytes", limit-used)
	}
	return true, "linux cgroup memory limit unavailable"
}

func readUintFile(path string) (uint64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	raw := strings.TrimSpace(string(data))
	if raw == "max" {
		return 0, errors.New("unbounded")
	}
	return strconv.ParseUint(raw, 10, 64)
}

func maxUint64(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}
