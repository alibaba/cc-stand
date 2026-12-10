// Package distribution carries the one build-level identity that separates the
// public (OSS) build from the internal build. It is a plain package variable
// replaced at link time (`-ldflags "-X github.com/alibaba/cc-stand/internal/distribution.Distribution=..."`)
// so both main and bridge can read it without an import cycle through main.
//
// Every user-facing default that differs between the two builds (update
// manifest host, homepage) is selected here. Runtime env overrides keep their
// existing precedence and are applied by the callers, not by this package.
package distribution

import "strings"

const (
	// OSS is the public build: no internal endpoints, public release channels.
	OSS = "oss"
	// Internal is the original in-company build.
	Internal = "internal"
)

// DefaultRepoSlug is the public GitHub repository (owner/name).
const DefaultRepoSlug = "alibaba/cc-stand"

// DefaultPublicSite is the homepage published in the OSS build.
const DefaultPublicSite = "https://github.com/" + DefaultRepoSlug

// DefaultIssueRepo is the public tracker that `cc-stand issue` points at.
const DefaultIssueRepo = DefaultRepoSlug

// DefaultUpdateManifestURL is the OSS update channel: the latest GitHub
// Release's manifest asset.
const DefaultUpdateManifestURL = "https://github.com/" + DefaultRepoSlug + "/releases/latest/download/latest.json"

// IssuesURL returns the public issue tracker landing page.
func IssuesURL() string { return DefaultPublicSite + "/issues" }

// Distribution defaults to OSS so plain `go install github.com/alibaba/cc-stand/cmd/cc-stand@...`
// and `go build ./cmd/cc-stand` always behave as the public build without extra ldflags.
var Distribution = OSS

// The public source carries NO internal endpoints. Any optional downstream overlay
// file (build tag !ccstand_oss) may override these vars in init(); without one,
// they resolve to the public values.
var (
	internalSite        = DefaultPublicSite
	internalManifestURL = DefaultUpdateManifestURL
)

// ID returns the effective distribution, normalising empty or unknown values
// to OSS.
func ID() string {
	switch strings.ToLower(strings.TrimSpace(Distribution)) {
	case Internal:
		return Internal
	case "", OSS:
		return OSS
	default:
		return OSS
	}
}

// IsOSS reports whether this binary is the public build.
func IsOSS() bool { return ID() == OSS }

// BaseURL returns the release/pages base for this build: the overlay-injected
// internal site in the internal build, the public GitHub site in the OSS build.
func BaseURL() string {
	if IsOSS() {
		return DefaultPublicSite
	}
	return internalSite
}

// UpdateManifestURL returns the update manifest for this build.
func UpdateManifestURL() string {
	if IsOSS() {
		return DefaultUpdateManifestURL
	}
	return internalManifestURL
}

// ReplyDisclaimerText returns the built-in AI-send disclaimer for this build.
func ReplyDisclaimerText() string {
	return "来自 [cc-stand](" + BaseURL() + ")"
}
