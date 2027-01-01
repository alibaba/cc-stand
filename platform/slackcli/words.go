package slackcli

import (
	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

// Slack's own text can hold credentials, so only codes that are known here
// become a detail. The client offers to make an app on an id "slack.app.".
var (
	signIn       = owner.Say("slack.sign_in", "Slack needs your permission. Authorize it in Connections, or check your personal token and its permissions.")
	otherAccount = owner.Say("slack.other_account", "This Slack sign-in belongs to another workspace or person. Sign in again with the right account.")
	unreadable   = owner.Say("slack.unreadable", "Slack’s answer could not be read. Check your proxy, then try again.")
	later        = owner.Say("slack.later", "Slack has a problem of its own. Try again later.")
	authFailed   = owner.Say("slack.auth_failed", "Slack did not finish the sign-in. Check the app settings, then start again.")
	noPermission = owner.Say("slack.permissions", "Slack permissions are missing. Review them in Connections.")
	noUpload     = owner.Say("slack.upload_permission", "Turn on “Uploading files” in Connections → Slack → Details → Review permissions.")
	noAccess     = owner.Say("slack.no_access", "Slack no longer lets you post in this conversation.")
	noSocketMode = owner.Say("slack.socket_mode", "Socket Mode is off for this Slack app. Turn it on in the app’s settings at Slack.")
	otherApp     = owner.Say("slack.other_app", "This token belongs to another Slack app. Create one in the app that this workspace uses.")
	cliExpired   = owner.Say("slack.app.session", "The saved Slack sign-in on this Mac has expired. Create the app in the browser instead.")

	NotStored   = owner.Say("slack.not_stored", "This Slack account could not be stored. Check disk space and permissions, then try again.")
	TeamMissing = owner.Say("slack.team_missing", "Choose a Slack workspace or enter its team ID.")
)

func unreachable(err error) owner.Said {
	code := networkCode(err)
	if code == "proxy_connection_error" {
		return p.ProxyBlocked.With(code)
	}
	return owner.Say("slack.silent", "Slack did not answer. Check your network, proxy or VPN.").With(code)
}
