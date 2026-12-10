package bridge

import (
	"github.com/alibaba/cc-stand/internal/distribution"
	"github.com/alibaba/cc-stand/internal/semver"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"runtime"

	"strings"
	"time"
)

type releaseManifest struct {
	Version   string            `json:"version"`
	Commit    string            `json:"commit,omitempty"`
	PubDate   string            `json:"pub_date,omitempty"`
	Notes     string            `json:"notes,omitempty"`
	Downloads map[string]string `json:"downloads,omitempty"`
	Files     []releaseFile     `json:"files,omitempty"`
}

type releaseFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	URL    string `json:"url"`
}

type versionCheckResponse struct {
	CurrentVersion string `json:"current_version"`
	CurrentCommit  string `json:"current_commit,omitempty"`
	LatestVersion  string `json:"latest_version"`
	LatestCommit   string `json:"latest_commit,omitempty"`
	PubDate        string `json:"pub_date,omitempty"`
	Notes          string `json:"notes,omitempty"`
	DownloadURL    string `json:"download_url,omitempty"`
	ManifestURL    string `json:"manifest_url"`
	HasUpdate      bool   `json:"has_update"`
	Reason         string `json:"reason,omitempty"`
	UpdateAction   string `json:"update_action"`
	CanApplyUpdate bool   `json:"can_apply_update"`
	UpdateGuidance string `json:"update_guidance,omitempty"`
	RuntimeOwner   string `json:"runtime_owner"`
	WebSource      string `json:"web_source"`
	UpdateToken    string `json:"update_token,omitempty"`
}

func (s *Server) handleVersionCheck(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	manifest, manifestURL, err := fetchReleaseManifest(r.Context(), s.buildInfo.Version)
	if err != nil {
		return nil, err
	}
	current := strings.TrimSpace(s.buildInfo.Version)
	hasUpdate, reason := versionHasUpdate(current, manifest.Version)
	download := downloadForHost(manifest)
	distribution := s.runtimeDistribution()
	policy := distribution.UpdatePolicy()
	info := distribution.Info()
	canApply := policy.CanApply && download.URL != "" && validReleaseSHA256(download.SHA256)
	if hasUpdate && policy.CanApply && download.URL != "" && !validReleaseSHA256(download.SHA256) {
		policy.Guidance = "更新包缺少有效 SHA256 校验值，已禁止页面内更新。"
		if reason == "" {
			reason = "release package is missing a valid SHA256; refusing in-app update"
		}
	}
	downloadURL := ""
	updateToken := ""
	if canApply {
		downloadURL = download.URL
		if hasUpdate {
			updateToken = s.versionUpdateToken(manifest, manifestURL, download, distribution)
		}
	}
	return versionCheckResponse{
		CurrentVersion: current,
		CurrentCommit:  strings.TrimSpace(s.buildInfo.Commit),
		LatestVersion:  strings.TrimSpace(manifest.Version),
		LatestCommit:   strings.TrimSpace(manifest.Commit),
		PubDate:        strings.TrimSpace(manifest.PubDate),
		Notes:          strings.TrimSpace(manifest.Notes),
		DownloadURL:    downloadURL,
		ManifestURL:    manifestURL,
		HasUpdate:      hasUpdate,
		Reason:         reason,
		UpdateAction:   policy.Action,
		CanApplyUpdate: canApply,
		UpdateGuidance: policy.Guidance,
		RuntimeOwner:   info.Owner,
		WebSource:      info.WebSource,
		UpdateToken:    updateToken,
	}, nil
}

func (s *Server) versionUpdateToken(manifest releaseManifest, manifestURL string, download releaseDownload, distribution RuntimeDistribution) string {
	info := distribution.Info()
	policy := distribution.UpdatePolicy()
	parts := []string{
		"github.com/alibaba/cc-stand/update-plan-v1",
		strings.TrimSpace(s.buildInfo.Version),
		strings.TrimSpace(s.buildInfo.Commit),
		strings.TrimSpace(manifest.Version),
		strings.TrimSpace(manifest.Commit),
		strings.TrimSpace(manifestURL),
		strings.TrimSpace(download.URL),
		strings.TrimSpace(download.SHA256),
		info.Owner,
		info.WebSource,
		policy.Action,
	}
	mac := hmac.New(sha256.New, s.updateTokenKey)
	_, _ = mac.Write([]byte(strings.Join(parts, "\x00")))
	return fmt.Sprintf("v1.%x", mac.Sum(nil))
}

func fetchReleaseManifest(ctx context.Context, currentVersion string) (releaseManifest, string, error) {
	manifestURL := updateManifestURL()
	client := http.Client{Timeout: 8 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return releaseManifest{}, "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "cc-stand/"+strings.TrimPrefix(currentVersion, "v"))
	resp, err := client.Do(req)
	if err != nil {
		return releaseManifest{}, "", fmt.Errorf("check latest version: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return releaseManifest{}, "", fmt.Errorf("check latest version: manifest returned %s", resp.Status)
	}
	var manifest releaseManifest
	if err := json.NewDecoder(resp.Body).Decode(&manifest); err != nil {
		return releaseManifest{}, "", fmt.Errorf("check latest version: decode manifest: %w", err)
	}
	if strings.TrimSpace(manifest.Version) == "" {
		return releaseManifest{}, "", fmt.Errorf("check latest version: manifest missing version")
	}
	return manifest, manifestURL, nil
}

func updateManifestURL() string {
	if v := strings.TrimSpace(os.Getenv("CC_STAND_UPDATE_MANIFEST_URL")); v != "" {
		return v
	}
	return distribution.UpdateManifestURL()
}

type releaseDownload struct {
	URL    string
	SHA256 string
}

func validReleaseSHA256(raw string) bool {
	raw = strings.TrimSpace(raw)
	if len(raw) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(raw)
	return err == nil
}

func downloadForHost(manifest releaseManifest) releaseDownload {
	if len(manifest.Downloads) == 0 {
		return releaseDownload{}
	}
	goos := runtime.GOOS
	if goos == "windows" {
		goos = "windows"
	}
	key := goos + "-" + runtime.GOARCH
	rawURL := strings.TrimSpace(manifest.Downloads[key])
	if rawURL == "" {
		return releaseDownload{}
	}
	out := releaseDownload{URL: rawURL}
	for _, file := range manifest.Files {
		if strings.TrimSpace(file.URL) == rawURL {
			out.SHA256 = strings.TrimSpace(file.SHA256)
			break
		}
	}
	return out
}

func versionHasUpdate(current, latest string) (bool, string) {
	current = strings.TrimSpace(current)
	latest = strings.TrimSpace(latest)
	// The update target must be a pure numeric release. A suffixed build is a
	// local variant of its core version and is never offered as an update
	// target (issue #694432).
	lv, okLatest := semver.Parse(latest)
	if !okLatest {
		return false, "latest version is not a valid semver release; refusing update"
	}
	if len(lv.Pre) > 0 {
		return false, "latest build carries a version suffix; suffixed builds are not update targets"
	}
	if current == "" || current == "dev" {
		return true, "current version is a development build"
	}
	cv, okCurrent := semver.Parse(current)
	if !okCurrent {
		return false, "current version is not comparable with release manifest; refusing update"
	}
	// Only a strictly higher core version is an update. Comparing core numbers
	// alone also means a locally suffixed build (e.g. 2.3.3-hijackfix) is a
	// local variant of its core: it never rolls back to the same-core official
	// release (issue #692878) and only moves forward on a higher core.
	if coreLess(cv.Main, lv.Main) {
		return true, ""
	}
	if cv.Main == lv.Main && len(cv.Pre) > 0 {
		return false, "current build carries a local version suffix; refusing to roll back to the same core release"
	}
	return false, ""
}

func coreLess(a, b [3]int) bool {
	for i := 0; i < 3; i++ {
		if a[i] < b[i] {
			return true
		}
		if a[i] > b[i] {
			return false
		}
	}
	return false
}

func compareSemver(a, b string) (int, bool) { return semver.Compare(a, b) }
