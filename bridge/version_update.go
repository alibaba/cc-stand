package bridge

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"github.com/alibaba/cc-stand/internal/semver"
	"compress/gzip"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type versionUpdateResponse struct {
	CurrentVersion   string `json:"current_version"`
	LatestVersion    string `json:"latest_version"`
	InstalledVersion string `json:"installed_version,omitempty"`
	Restarting       bool   `json:"restarting"`
	Message          string `json:"message"`
}

type versionUpdateRequest struct {
	UpdateToken string `json:"update_token"`
}

// pendingUpdate records an in-app update whose restart has not been confirmed
// yet. It survives the process handover, so whichever process ends up serving
// (the new binary, or an incumbent that kept the port while the successor
// exited with code 3) can report whether the update actually took effect
// (issue #694432).
type pendingUpdate struct {
	ExpectedVersion string    `json:"expected_version"`
	RequestedAt     time.Time `json:"requested_at"`
}

// pendingUpdateConfirmGrace is how long /api/status reports a pending update
// as still restarting before flipping it to unconfirmed. The successor waits
// ~0.6s before binding and supervisors may back off, so a short grace avoids
// flashing 更新未生效 during a healthy restart.
var pendingUpdateConfirmGrace = 60 * time.Second

var updatePendingFileName = "update-pending.json"

var (
	currentExecutablePath = resolveCurrentExecutablePath
	installUpdateBinary   = replaceExecutableBinary
	startUpdatedServer    = startDelayedServerRestart
	exitProcess           = func() { os.Exit(0) }
)

func (s *Server) handleVersionUpdate(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	if err := s.requireInAppUpdate(); err != nil {
		return nil, err
	}
	var body versionUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.UpdateToken) == "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "请先检查最新版本，再执行更新。"}
	}
	if !s.claimVersionUpdate() {
		return nil, httpError{status: http.StatusConflict, msg: "已有更新正在进行，请等待服务重启。"}
	}
	releaseClaim := true
	defer func() {
		if releaseClaim {
			s.releaseVersionUpdate()
		}
	}()
	manifest, manifestURL, err := fetchReleaseManifest(r.Context(), s.buildInfo.Version)
	if err != nil {
		return nil, err
	}
	current := strings.TrimSpace(s.buildInfo.Version)
	latest := strings.TrimSpace(manifest.Version)
	hasUpdate, _ := versionHasUpdate(current, latest)
	if !hasUpdate {
		return versionUpdateResponse{
			CurrentVersion:   current,
			LatestVersion:    latest,
			InstalledVersion: current,
			Restarting:       false,
			Message:          "already up to date",
		}, nil
	}
	download := downloadForHost(manifest)
	if download.URL == "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "no update package for current platform"}
	}
	if !validReleaseSHA256(download.SHA256) {
		return nil, httpError{status: http.StatusBadRequest, msg: "发布清单缺少当前平台更新包的有效 SHA256，已拒绝下载。"}
	}
	distribution := s.runtimeDistribution()
	expectedToken := s.versionUpdateToken(manifest, manifestURL, download, distribution)
	providedToken := strings.TrimSpace(body.UpdateToken)
	if len(providedToken) != len(expectedToken) || subtle.ConstantTimeCompare([]byte(providedToken), []byte(expectedToken)) != 1 {
		return nil, httpError{status: http.StatusConflict, msg: "版本或运行方式已变化，请重新检查后再更新。"}
	}
	archive, err := downloadUpdateArchive(download.URL)
	if err != nil {
		return nil, err
	}
	if err := verifySHA256(archive, download.SHA256); err != nil {
		return nil, err
	}
	binary, err := extractCCStandBinary(archive, download.URL)
	if err != nil {
		return nil, err
	}
	// Ownership may change while the package is downloading. Re-resolve before
	// the first local write so a launcher cutover cannot inherit stale update
	// authority from the beginning of the request.
	if err := s.requireInAppUpdate(); err != nil {
		return nil, err
	}
	execPath, err := currentExecutablePath()
	if err != nil {
		return nil, err
	}
	if err := installUpdateBinary(execPath, binary); err != nil {
		return nil, err
	}
	// Persist the expected restart before spawning the successor: if the new
	// process gives up (exit code 3) or never becomes healthy, whichever
	// process keeps serving must be able to report 更新未生效 (issue #694432).
	if err := s.writeUpdatePending(pendingUpdate{ExpectedVersion: latest, RequestedAt: time.Now()}); err != nil {
		slog.Warn("update: failed to record pending update marker", "error", err)
	}
	args := s.restartArgs()
	if err := startUpdatedServer(execPath, args); err != nil {
		return nil, err
	}
	// A successful apply owns the server until process exit; retaining the
	// claim closes the short window before the delayed restart terminates us.
	releaseClaim = false
	s.stopDaemonForProcessExit()
	exit := exitProcess
	go func() {
		time.Sleep(200 * time.Millisecond)
		exit()
	}()
	return versionUpdateResponse{
		CurrentVersion:   current,
		LatestVersion:    latest,
		InstalledVersion: latest,
		Restarting:       true,
		Message:          "update installed; restarting",
	}, nil
}

func (s *Server) claimVersionUpdate() bool {
	s.versionUpdateMu.Lock()
	defer s.versionUpdateMu.Unlock()
	if s.versionUpdating {
		return false
	}
	s.versionUpdating = true
	return true
}

func (s *Server) releaseVersionUpdate() {
	s.versionUpdateMu.Lock()
	s.versionUpdating = false
	s.versionUpdateMu.Unlock()
}

func (s *Server) requireInAppUpdate() error {
	policy := s.runtimeDistribution().UpdatePolicy()
	if policy.CanApply {
		return nil
	}
	message := strings.TrimSpace(policy.Guidance)
	if message == "" {
		message = "当前运行方式不支持在页面内更新。"
	}
	return httpError{status: http.StatusConflict, msg: message}
}

func downloadUpdateArchive(rawURL string) ([]byte, error) {
	client := &http.Client{
		Timeout: 5 * time.Minute,
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			return nil
		},
	}
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "cc-stand-updater")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download update: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("download update: package returned %s", resp.Status)
	}
	return io.ReadAll(resp.Body)
}

func verifySHA256(data []byte, expected string) error {
	expected = strings.TrimSpace(expected)
	if !validReleaseSHA256(expected) {
		return fmt.Errorf("download update: missing or invalid sha256")
	}
	sum := sha256.Sum256(data)
	actual := hex.EncodeToString(sum[:])
	if !strings.EqualFold(actual, expected) {
		return fmt.Errorf("download update: sha256 mismatch")
	}
	return nil
}

func extractCCStandBinary(archive []byte, rawURL string) ([]byte, error) {
	if strings.HasSuffix(strings.ToLower(rawURL), ".zip") {
		return extractCCStandBinaryFromZip(archive)
	}
	return extractCCStandBinaryFromTarGz(archive)
}

func extractCCStandBinaryFromTarGz(data []byte) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("read update gzip: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read update tar: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if isCCStandBinaryName(filepath.Base(hdr.Name)) {
			return io.ReadAll(tr)
		}
	}
	return nil, fmt.Errorf("cc-stand binary not found in update package")
}

func extractCCStandBinaryFromZip(data []byte) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("read update zip: %w", err)
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !isCCStandBinaryName(filepath.Base(f.Name)) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		return io.ReadAll(rc)
	}
	return nil, fmt.Errorf("cc-stand binary not found in update package")
}

func isCCStandBinaryName(name string) bool {
	return name == "cc-stand" ||
		name == "cc-stand.exe" ||
		strings.HasPrefix(name, "cc-stand-") ||
		strings.HasPrefix(name, "cc-stand_")
}

func resolveCurrentExecutablePath() (string, error) {
	execPath, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("get executable path: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(execPath); err == nil {
		execPath = resolved
	}
	if strings.HasSuffix(execPath, ".old") {
		execPath = strings.TrimSuffix(execPath, ".old")
	}
	return execPath, nil
}

func replaceExecutableBinary(execPath string, binary []byte) error {
	if runtime.GOOS == "windows" {
		return fmt.Errorf("in-app update is not supported on Windows")
	}
	dir := filepath.Dir(execPath)
	tmp, err := os.CreateTemp(dir, ".cc-stand-update-*")
	if err != nil {
		return fmt.Errorf("create update temp file: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(binary); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write update temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close update temp file: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("chmod update binary: %w", err)
	}

	backupPath := execPath + ".old"
	_ = os.Remove(backupPath)
	if err := os.Rename(execPath, backupPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("backup current binary: %w", err)
	}
	if err := os.Rename(tmpPath, execPath); err != nil {
		if restoreErr := os.Rename(backupPath, execPath); restoreErr != nil {
			slog.Error("update: failed to restore old binary", "error", restoreErr)
		}
		return fmt.Errorf("install update binary: %w", err)
	}
	slog.Info("cc-stand binary updated", "path", execPath)
	return nil
}

func (s *Server) restartArgs() []string {
	args := []string{"server"}
	if strings.TrimSpace(s.configPath) != "" {
		args = append(args, "--config", s.configPath)
	}
	if addr := s.serverAddr(); strings.TrimSpace(addr) != "" {
		args = append(args, "--addr", addr)
	}
	args = append(args, "--start-daemon")
	return args
}

func startDelayedServerRestart(execPath string, args []string) error {
	if runtime.GOOS == "windows" {
		return fmt.Errorf("in-app update restart is not supported on Windows")
	}
	shellArgs := append([]string{"-c", `sleep 0.6; exec "$@"`, "cc-stand-restart", execPath}, args...)
	cmd := exec.Command("/bin/sh", shellArgs...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	return cmd.Start()
}

func (s *Server) stopDaemonForProcessExit() {
	s.daemonMu.Lock()
	cancel := s.daemonCancel
	s.daemonCancel = nil
	s.daemonRunning = false
	s.daemonHealth.Store(false)
	s.daemonMu.Unlock()
	if cancel != nil {
		cancel()
	}
	_ = os.Remove(filepath.Join(s.config.Runtime.DataDir, "daemon.pid"))
}

func (s *Server) updatePendingPath() string {
	return filepath.Join(s.config.Runtime.DataDir, updatePendingFileName)
}

func (s *Server) writeUpdatePending(p pendingUpdate) error {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := os.WriteFile(s.updatePendingPath(), data, 0o644); err != nil {
		return fmt.Errorf("write update pending marker: %w", err)
	}
	return nil
}

// updatePendingStatus reconciles the pending-update marker against the version
// this process actually runs. A running core version at or above the expected
// one confirms the update and clears the marker; otherwise the marker is
// reported so the console can surface 更新未生效. Returns nil when nothing is
// pending.
func (s *Server) updatePendingStatus() map[string]any {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	path := s.updatePendingPath()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var p pendingUpdate
	if err := json.Unmarshal(data, &p); err != nil || strings.TrimSpace(p.ExpectedVersion) == "" {
		_ = os.Remove(path)
		return nil
	}
	if updateConfirmed(s.buildInfo.Version, p.ExpectedVersion) {
		_ = os.Remove(path)
		return nil
	}
	return map[string]any{
		"expected_version": p.ExpectedVersion,
		"requested_at":     p.RequestedAt,
		"confirmed":        false,
		"unconfirmed":      time.Since(p.RequestedAt) >= pendingUpdateConfirmGrace,
	}
}

// updateConfirmed reports whether the running version is at least the expected
// update target, comparing core version numbers only: a suffixed build on the
// same or higher core is the local variant of that core and counts as having
// taken effect.
func updateConfirmed(running, expected string) bool {
	rv, ok := semver.Parse(running)
	if !ok {
		return false
	}
	ev, ok := semver.Parse(expected)
	if !ok {
		return false
	}
	return !coreLess(rv.Main, ev.Main)
}
