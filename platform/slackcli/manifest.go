package slackcli

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

// Only fixed codes, local text and recognized manifest paths may reach the UI.
// Slack's message, response_metadata and HTTP errors may contain credentials.
type ManifestError struct {
	Stage, Code, Field string
	Said               owner.Said
}

func manifestError(stage, code, field string, why owner.Said) *ManifestError {
	return &ManifestError{stage, code, field, why.With("Slack app " + stage + ": " + code + " " + field)}
}

func (e *ManifestError) Error() string { return e.Said.Text }
func (e *ManifestError) Unwrap() error { return e.Said }

var (
	unsure      = owner.Say("slack.unsure", "Slack did not say whether the app was changed. Look at your apps on the Slack website before you try again.")
	badManifest = owner.Say("slack.manifest", "Slack did not accept the app’s settings. Review the manifest, the redirect URL and the permissions under Advanced.")
)

var manifestField = regexp.MustCompile(`^/(?:display_information(?:/(?:name|description))?|oauth_config(?:/pkce_enabled|/redirect_urls(?:/[0-9]{1,2})?|/scopes(?:/(?:user|bot)(?:/[0-9]{1,2})?)?)?)$`)

func manifestRejection(stage, code, pointer string, status int) *ManifestError {
	why, field := unsure, ""
	if stage == "validation" {
		why = later
	}
	switch code {
	case "invalid_manifest", "invalid_arguments", "invalid_arg_name", "invalid_json", "invalid_form_data", "invalid_array_arg", "invalid_post_type", "invalid_charset", "missing_argument", "missing_post_type", "dynamic_client_registration_invalid_redirect_uri":
		if manifestField.MatchString(pointer) {
			field = pointer
		}
		switch {
		case strings.HasPrefix(field, "/oauth_config/scopes"):
			why = owner.Say("slack.manifest_scopes", "Slack did not accept the permissions. Turn off the optional ones under Advanced, then try again.")
		case strings.HasPrefix(field, "/oauth_config/redirect_urls"):
			why = owner.Say("slack.manifest_redirect", "Slack did not accept the redirect URL. Check the exact address shown under Advanced and turn on PKCE.")
		case strings.HasPrefix(field, "/settings"):
			why = owner.Say("slack.manifest_events", "Slack did not accept the event settings. Check Socket Mode and Event Subscriptions for this app in Slack.")
		case field == "/oauth_config/pkce_enabled":
			why = owner.Say("slack.manifest_pkce", "Slack did not accept the PKCE setting. Check it for this app in Slack, then try again.")
		default:
			why = badManifest
		}
	case "token_expired", "token_revoked", "invalid_auth", "not_authed", "account_inactive", "invalid_token":
		why = cliExpired
	case "restricted_action", "enterprise_is_restricted", "no_permission", "not_in_team", "invalid_team_id", "ekm_access_denied", "feature_not_enabled", "team_access_not_granted", "access_denied", "app_creation_disabled", "app_approval_request_eligible", "app_approval_request_pending", "app_approval_request_denied", "not_allowed", "org_login_required":
		why = owner.Say("slack.admin_needed", "This workspace does not let you make an app. Ask a Slack admin to allow it, or enter an approved app under Advanced.")
	case "managed_app_limit_reached":
		why = owner.Say("slack.too_many_apps", "This workspace has reached its limit of apps. Ask a Slack admin, or enter an existing app under Advanced.")
	case "two_factor_setup_required":
		why = owner.Say("slack.app.two_factor", "Slack asks for two-factor authentication first. Set it up in Slack, then create the app in the browser.")
	case "missing_scope", "not_allowed_token_type", "invalid_token_type":
		why = owner.Say("slack.app.token", "This token may not make an app. Create the app in the browser instead.")
	case "invalid_app", "invalid_manager_app", "app_not_found", "invalid_app_id", "not_authed_for_app":
		why = owner.Say("slack.saved_app", "Slack no longer lets you change the saved app. Check your access to it in Slack before you create another.")
	case "ratelimited", "rate_limited":
		why = p.SlowDown
	case "accesslimited", "invalid_ip":
		why = owner.Say("slack.network_rules", "Slack does not accept this network. Check the network rules of the workspace, and your proxy.")
	case "failed_creating_app", "failed_adding_collaborator", "failed_datastore_operation", "internal_error", "service_unavailable", "fatal_error", "request_timeout":
	default:
		code = fmt.Sprintf("HTTP %d", status)
		if status == 200 {
			code = "unrecognized_error"
		}
		if status == 429 {
			why = p.SlowDown
		}
	}
	return manifestError(stage, code, field, why)
}

func networkCode(err error) string {
	var op *net.OpError
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var timeout net.Error
	code := "connection_error"
	switch {
	case errors.Is(err, context.Canceled):
		code = "canceled"
	case errors.As(err, &timeout) && timeout.Timeout():
		code = "timeout"
	case errors.As(err, &op) && op.Op == "proxyconnect", errors.Is(err, errRefusedProxy):
		code = "proxy_connection_error"
	case errors.As(err, &dns):
		code = "dns_error"
	case errors.As(err, &cert):
		code = "tls_certificate_error"
	}
	return code
}

func manifestNetworkError(stage string, err error) *ManifestError {
	why := unreachable(err)
	if stage != "validation" {
		why = unsure
	}
	return manifestError(stage, networkCode(err), "", why)
}

type manifestResult struct {
	OK          bool
	Error       string
	Errors      []struct{ Pointer string }
	ID          string `json:"app_id"`
	Credentials struct {
		Client string `json:"client_id"`
		Secret string `json:"client_secret"`
	}
}

// Use the same JSON object as Slack CLI for validation and the mutation.
// Never retry an ambiguous create or follow a redirect with a bearer token.
func (a *Adapter) manifestRequest(ctx context.Context, method, token string, payload []byte) (manifestResult, error) {
	stage := map[string]string{"validate": "validation", "create": "creation", "update": "update"}[method]
	var result manifestResult
	if stage == "" {
		return result, badManifest
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://slack.com/api/apps.manifest."+method, bytes.NewReader(payload))
	if err != nil {
		return result, manifestNetworkError(stage, err)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+token)
	client := http.Client{Transport: a.transport, Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return result, manifestNetworkError(stage, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return result, manifestNetworkError(stage, err)
	}
	if json.Unmarshal(raw, &result) != nil || resp.StatusCode != http.StatusOK || !result.OK {
		pointer := ""
		if len(result.Errors) > 0 {
			pointer = result.Errors[0].Pointer
		}
		if resp.StatusCode == 200 && result.Error == "" {
			return manifestResult{}, manifestError(stage, "invalid_response", "", unsure)
		}
		return manifestResult{}, manifestRejection(stage, result.Error, pointer, resp.StatusCode)
	}
	return result, nil
}
